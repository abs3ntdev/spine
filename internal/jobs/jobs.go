package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nullism/bqb"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"

	"github.com/abs3ntdev/spine/internal/acquisition"
	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/hardcover"
	"github.com/abs3ntdev/spine/internal/library"
	"github.com/abs3ntdev/spine/internal/model"
)

// Deps bundles dependencies required by background River workers.
type Deps struct {
	Config    *config.Config
	Pool      *pgxpool.Pool
	Auth      *auth.Service
	Library   *library.Service
	Hardcover *hardcover.Client
	QBit      *acquisition.QBitClient
	Log       *slog.Logger
}

// MonitorDownloadArgs polls qBittorrent for a tagged download and imports discovered EPUBs.
type MonitorDownloadArgs struct {
	DownloadID uuid.UUID `json:"download_id" river:"unique"`
	Tag        string    `json:"tag"`
}

func (MonitorDownloadArgs) Kind() string { return "monitor_download" }

func (MonitorDownloadArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{
		MaxAttempts: 10,
		UniqueOpts: river.UniqueOpts{
			ByArgs: true,
			ByState: []rivertype.JobState{
				rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning,
				rivertype.JobStateRetryable, rivertype.JobStateScheduled,
			},
		},
	}
}

// OptimizePiccoArgs builds the e-ink optimized EPUB variant for a book.
type OptimizePiccoArgs struct {
	BookID uuid.UUID `json:"book_id" river:"unique"`
}

func (OptimizePiccoArgs) Kind() string { return "optimize_picco" }

func (OptimizePiccoArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{
		MaxAttempts: 5,
		UniqueOpts: river.UniqueOpts{
			ByArgs: true,
		},
	}
}

// PushHardcoverProgressArgs syncs a user's reading progress to Hardcover,
// debounced per (user_id, book_id) via River's ByPeriod uniqueness.
type PushHardcoverProgressArgs struct {
	UserID     uuid.UUID `json:"user_id" river:"unique"`
	BookID     uuid.UUID `json:"book_id" river:"unique"`
	Percentage float64   `json:"percentage"`
}

func (PushHardcoverProgressArgs) Kind() string { return "push_hardcover_progress" }

func (PushHardcoverProgressArgs) InsertOpts() river.InsertOpts {
	// Run at the end of the window so an update during a push always gets
	// its own next window, rather than colliding with a completed job.
	const window = 2 * time.Minute
	return river.InsertOpts{
		// River's default backoff gives about four hours to ride out Hardcover or DNS outages.
		MaxAttempts: 10,
		ScheduledAt: time.Now().Truncate(window).Add(window),
		UniqueOpts: river.UniqueOpts{
			ByArgs:   true,
			ByPeriod: window,
		},
	}
}

// CleanupArgs periodically removes expired user sessions and stale extraction directories.
type CleanupArgs struct{}

func (CleanupArgs) Kind() string { return "cleanup" }

func (CleanupArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{
		MaxAttempts: 3,
	}
}

// NewClient constructs a River client with all Spine workers registered.
func NewClient(_ context.Context, pool *pgxpool.Pool, deps Deps) (*river.Client[pgx.Tx], error) {
	if deps.Log == nil {
		deps.Log = slog.Default()
	}
	log := deps.Log.With("component", "jobs")
	deps.Pool = pool
	deps.Log = log

	workers := river.NewWorkers()
	river.AddWorker(workers, &monitorDownloadWorker{deps: deps})
	river.AddWorker(workers, &recoverDownloadsWorker{deps: deps})
	river.AddWorker(workers, &optimizePiccoWorker{deps: deps})
	river.AddWorker(workers, &pushHardcoverProgressWorker{deps: deps})
	river.AddWorker(workers, &cleanupWorker{deps: deps})

	schema := ""
	if deps.Config != nil {
		schema = deps.Config.DatabaseSchema
	}

	return river.NewClient(riverpgxv5.New(pool), &river.Config{
		Schema: schema,
		Logger: log,
		Queues: map[string]river.QueueConfig{
			river.QueueDefault: {MaxWorkers: 10},
		},
		Workers: workers,
		PeriodicJobs: []*river.PeriodicJob{
			river.NewPeriodicJob(
				river.PeriodicInterval(5*time.Minute),
				func() (river.JobArgs, *river.InsertOpts) { return recoverDownloadsArgs{}, nil },
				&river.PeriodicJobOpts{RunOnStart: true},
			),
			river.NewPeriodicJob(
				river.PeriodicInterval(6*time.Hour),
				func() (river.JobArgs, *river.InsertOpts) {
					return CleanupArgs{}, nil
				},
				&river.PeriodicJobOpts{RunOnStart: true},
			),
		},
	})
}

// EnqueueMonitorDownload schedules a download monitoring job.
func EnqueueMonitorDownload(ctx context.Context, client *river.Client[pgx.Tx], downloadID uuid.UUID, tag string) error {
	if client == nil {
		return errors.New("monitor queue unavailable")
	}
	_, err := client.Insert(ctx, MonitorDownloadArgs{
		DownloadID: downloadID,
		Tag:        tag,
	}, nil)
	return err
}

// EnqueueOptimizePicco schedules background Picco variant generation.
func EnqueueOptimizePicco(ctx context.Context, client *river.Client[pgx.Tx], bookID uuid.UUID) error {
	if client == nil {
		return nil
	}
	_, err := client.Insert(ctx, OptimizePiccoArgs{BookID: bookID}, nil)
	return err
}

// EnqueuePushHardcoverProgress schedules a debounced Hardcover reading progress push.
func EnqueuePushHardcoverProgress(ctx context.Context, client *river.Client[pgx.Tx], userID, bookID uuid.UUID, percentage float64) error {
	if client == nil {
		return nil
	}
	_, err := client.Insert(ctx, PushHardcoverProgressArgs{
		UserID:     userID,
		BookID:     bookID,
		Percentage: percentage,
	}, nil)
	return err
}

// --- Workers ---

type monitorDownloadWorker struct {
	river.WorkerDefaults[MonitorDownloadArgs]
	deps Deps
}

func (w *monitorDownloadWorker) Timeout(_ *river.Job[MonitorDownloadArgs]) time.Duration {
	return 5 * time.Minute
}

func (w *monitorDownloadWorker) Work(ctx context.Context, job *river.Job[MonitorDownloadArgs]) error {
	dl, err := w.loadDownload(ctx, job.Args.DownloadID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return fmt.Errorf("load download %s: %w", job.Args.DownloadID, err)
	}

	switch dl.Status {
	case model.DownloadStatusCompleted, model.DownloadStatusFailed, model.DownloadStatusNeedsReview:
		return nil
	case model.DownloadStatusImporting:
		// A previous attempt may have committed the book but lost the final
		// status update. Neither the torrent nor its files need still exist.
		if len(dl.CandidateFiles) != 1 {
			break // Interrupted before discovery finished.
		}
		var bookID uuid.UUID
		err := w.deps.Pool.QueryRow(ctx, `SELECT book_id FROM download_imports
			WHERE download_id = $1 AND candidate_path = $2`, dl.ID, dl.CandidateFiles[0].Path).Scan(&bookID)
		if err == nil {
			return w.finishImport(ctx, dl.ID, bookID)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("load committed import: %w", err)
		}
	}

	if !w.deps.QBit.Configured() {
		return w.markDownloadFailed(ctx, dl.ID, "qBittorrent is not configured")
	}

	torrent, err := w.resolveTorrent(ctx, dl, job.Args.Tag)
	if errors.Is(err, acquisition.ErrTorrentMismatch) {
		return w.markDownloadFailed(ctx, dl.ID, err.Error())
	}
	if err != nil {
		return fmt.Errorf("query qbittorrent: %w", err)
	}
	if torrent == nil {
		if time.Since(dl.CreatedAt) > 10*time.Minute {
			return w.markDownloadFailed(ctx, dl.ID, "torrent did not appear in qBittorrent within 10 minutes")
		}
		return river.JobSnooze(5 * time.Second)
	}

	if isQBitErrorState(torrent.State) {
		return w.markDownloadFailed(ctx, dl.ID, fmt.Sprintf("qBittorrent reported error state: %s", torrent.State))
	}

	if !isQBitComplete(torrent) {
		if err := w.updateDownloadProgress(ctx, dl.ID, torrent.Hash, model.DownloadStatusDownloading, torrent.Progress); err != nil {
			return err
		}
		return river.JobSnooze(5 * time.Second)
	}

	// Torrent finished downloading — transition to importing.
	if err := w.updateDownloadProgress(ctx, dl.ID, torrent.Hash, model.DownloadStatusImporting, 1.0); err != nil {
		return err
	}

	remotePath := torrent.ContentPath
	if remotePath == "" {
		remotePath = filepath.Join(torrent.SavePath, torrent.Name)
	}
	localPath := w.deps.Config.MapQBitPath(remotePath)
	extractDir := filepath.Join(w.deps.Config.CacheDir, "extract", dl.ID.String())

	candidates, err := acquisition.DiscoverEPUBs(localPath, extractDir)
	if err != nil {
		return w.markDownloadFailed(ctx, dl.ID, fmt.Sprintf("discover epubs at %q: %v", localPath, err))
	}

	if len(candidates) != 1 || !acquisition.SupportedEPUB(candidates[0]) {
		msg := "no EPUB files found in completed download"
		if len(candidates) > 1 {
			msg = fmt.Sprintf("found %d candidate files; manual selection required", len(candidates))
		} else if len(candidates) == 1 {
			msg = fmt.Sprintf("download contains non-EPUB format (%s); manual review required", candidates[0].Format)
		}
		return w.markDownloadNeedsReview(ctx, dl.ID, candidates, msg)
	}

	if _, err := w.deps.Pool.Exec(ctx, `UPDATE downloads SET candidate_files = $1 WHERE id = $2`, candidates, dl.ID); err != nil {
		return fmt.Errorf("save automatic candidate: %w", err)
	}

	var hcBook *model.HardcoverBook
	if dl.HardcoverID != nil && w.deps.Hardcover != nil {
		var token string
		if dl.RequestedBy != nil && w.deps.Auth != nil {
			if u, uErr := w.deps.Auth.GetUserByID(ctx, *dl.RequestedBy); uErr == nil {
				token, _ = w.deps.Auth.DecryptHardcoverToken(u)
			}
		}
		fetched, hcErr := w.deps.Hardcover.GetBook(ctx, token, *dl.HardcoverID)
		if hcErr != nil {
			w.deps.Log.Warn("failed to fetch hardcover metadata during download import",
				"download_id", dl.ID, "hardcover_id", *dl.HardcoverID, "error", hcErr)
		} else {
			hcBook = fetched
		}
	}

	detail, err := w.deps.Library.ImportEPUB(ctx, library.ImportParams{
		DownloadID:         &dl.ID,
		HardcoverID:        dl.HardcoverID,
		SourcePath:         candidates[0].Path,
		OriginalFilename:   candidates[0].Name,
		UploadedBy:         dl.RequestedBy,
		ShelfID:            dl.TargetShelfID,
		HardcoverBook:      hcBook,
		HardcoverEditionID: dl.HardcoverEditionID,
	})
	if err != nil {
		var duplicate *library.DuplicateBookError
		if errors.As(err, &duplicate) || errors.Is(err, library.ErrDuplicateHardcoverBook) {
			return w.markDownloadFailed(ctx, dl.ID, err.Error())
		}
		return fmt.Errorf("import epub: %w", err)
	}
	return w.finishImport(ctx, dl.ID, detail.Book.ID)
}

func (w *monitorDownloadWorker) finishImport(ctx context.Context, id, bookID uuid.UUID) error {
	_, err := w.deps.Pool.Exec(ctx, `UPDATE downloads SET status = 'completed', progress = 1,
		book_id = $1, error_message = '', updated_at = NOW() WHERE id = $2 AND status = 'importing'`, bookID, id)
	if err != nil {
		return err
	}

	extractDir := filepath.Join(w.deps.Config.CacheDir, "extract", id.String())
	if err := os.RemoveAll(extractDir); err != nil {
		w.deps.Log.Warn("failed to remove extract directory after import",
			"download_id", id, "dir", extractDir, "error", err)
	}

	if client, err := river.ClientFromContextSafely[pgx.Tx](ctx); err == nil {
		if err := EnqueueOptimizePicco(ctx, client, bookID); err != nil {
			w.deps.Log.Warn("enqueue optimize_picco after download import failed", "book_id", bookID, "error", err)
		}
	}

	return nil
}

func (w *monitorDownloadWorker) resolveTorrent(
	ctx context.Context,
	dl *monitoredDownload,
	tag string,
) (*acquisition.TorrentInfo, error) {
	if dl.QBitHash != "" {
		return w.findTorrent(ctx, dl.QBitHash, "")
	}
	expected := monitorTag(dl.ID, dl.tagKind)
	if tag == "" {
		tag = expected
	}
	if tag == "" || tag != expected {
		return nil, acquisition.ErrTorrentMismatch
	}

	torrent, err := w.findTorrent(ctx, "", tag)
	if err != nil || torrent == nil {
		return nil, err
	}
	if dl.tagKind != "legacy" {
		return torrent, nil
	}

	// ListByTag checks exact membership when tags are present. A short tag
	// needs positive evidence and no competing Spine tag or hash owner.
	if torrent.Tags == nil {
		return nil, acquisition.ErrTorrentMismatch
	}
	for raw := range strings.SplitSeq(*torrent.Tags, ",") {
		other := strings.TrimSpace(raw)
		if strings.HasPrefix(other, "spine-") && other != tag {
			return nil, acquisition.ErrTorrentMismatch
		}
	}
	var claimed bool
	err = w.deps.Pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT FROM downloads WHERE lower(qbit_hash) = lower($1) AND id <> $2
	)`, torrent.Hash, dl.ID).Scan(&claimed)
	if err != nil {
		return nil, fmt.Errorf("check legacy torrent ownership: %w", err)
	}
	if claimed {
		return nil, acquisition.ErrTorrentMismatch
	}
	return torrent, nil
}

func (w *monitorDownloadWorker) findTorrent(ctx context.Context, hash, tag string) (*acquisition.TorrentInfo, error) {
	if hash != "" {
		ti, err := w.deps.QBit.GetByHash(ctx, hash)
		if errors.Is(err, acquisition.ErrTorrentNotFound) {
			return nil, nil // Never fall back to a tag once pinned.
		}
		return ti, err
	}
	if tag != "" {
		list, err := w.deps.QBit.ListByTag(ctx, tag)
		if err != nil {
			return nil, err
		}
		if len(list) > 1 || (len(list) == 1 && strings.TrimSpace(list[0].Hash) == "") {
			return nil, acquisition.ErrTorrentMismatch
		}
		if len(list) == 1 {
			return &list[0], nil
		}
	}
	return nil, nil
}

type monitoredDownload struct {
	model.Download
	tagKind string
}

func (w *monitorDownloadWorker) loadDownload(ctx context.Context, id uuid.UUID) (*monitoredDownload, error) {
	q, args, err := bqb.New(
		`SELECT id, requested_by, hardcover_id, hardcover_edition_id, hardcover_title,
		        release_title, indexer_name, prowlarr_guid, download_url, qbit_hash,
		        target_shelf_id, status, progress, candidate_files, book_id, error_message,
		        created_at, updated_at, qbit_tag_kind
		 FROM downloads WHERE id = ?`,
		id,
	).ToPgsql()
	if err != nil {
		return nil, err
	}
	var (
		dl        monitoredDownload
		candsJSON []byte
	)
	err = w.deps.Pool.QueryRow(ctx, q, args...).Scan(
		&dl.ID, &dl.RequestedBy, &dl.HardcoverID, &dl.HardcoverEditionID, &dl.HardcoverTitle,
		&dl.ReleaseTitle, &dl.IndexerName, &dl.ProwlarrGUID, &dl.DownloadURL, &dl.QBitHash,
		&dl.TargetShelfID, &dl.Status, &dl.Progress, &candsJSON, &dl.BookID, &dl.ErrorMessage,
		&dl.CreatedAt, &dl.UpdatedAt, &dl.tagKind,
	)
	if err != nil {
		return nil, err
	}
	if len(candsJSON) > 0 {
		if err := json.Unmarshal(candsJSON, &dl.CandidateFiles); err != nil {
			return nil, err
		}
	}
	return &dl, nil
}

func (w *monitorDownloadWorker) updateDownloadProgress(ctx context.Context, id uuid.UUID, hash, status string, progress float64) error {
	q, args, err := bqb.New(
		`UPDATE downloads SET qbit_hash = ?, status = ?, progress = ?, updated_at = NOW()
		 WHERE id = ? AND (qbit_hash = '' OR lower(qbit_hash) = lower(?))
		 AND status IN ('queued', 'downloading', 'importing')`,
		hash, status, progress, id, hash,
	).ToPgsql()
	if err != nil {
		return err
	}
	result, err := w.deps.Pool.Exec(ctx, q, args...)
	if err == nil && result.RowsAffected() == 0 {
		return errors.New("download status or hash changed during polling")
	}
	return err
}

func (w *monitorDownloadWorker) markDownloadNeedsReview(ctx context.Context, id uuid.UUID, candidates []model.CandidateFile, msg string) error {
	if candidates == nil {
		candidates = []model.CandidateFile{}
	}
	candsJSON, err := json.Marshal(candidates)
	if err != nil {
		return err
	}
	q, args, err := bqb.New(
		`UPDATE downloads
		 SET status = ?, progress = 1.0, candidate_files = ?, error_message = ?, updated_at = NOW()
		 WHERE id = ?`,
		model.DownloadStatusNeedsReview, candsJSON, msg, id,
	).ToPgsql()
	if err != nil {
		return err
	}
	_, err = w.deps.Pool.Exec(ctx, q, args...)
	return err
}

func (w *monitorDownloadWorker) markDownloadFailed(ctx context.Context, id uuid.UUID, msg string) error {
	q, args, err := bqb.New(
		`UPDATE downloads SET status = ?, error_message = ?, updated_at = NOW() WHERE id = ?`,
		model.DownloadStatusFailed, msg, id,
	).ToPgsql()
	if err != nil {
		return err
	}
	_, err = w.deps.Pool.Exec(ctx, q, args...)
	return err
}

func isQBitErrorState(state string) bool {
	switch state {
	case "error", "missingFiles":
		return true
	default:
		return false
	}
}

func isQBitComplete(ti *acquisition.TorrentInfo) bool {
	if ti.Progress >= 0.9999 {
		switch ti.State {
		case "moving", "checkingDL", "allocating":
			return false
		default:
			return true
		}
	}
	return false
}

type optimizePiccoWorker struct {
	river.WorkerDefaults[OptimizePiccoArgs]
	deps Deps
}

func (w *optimizePiccoWorker) Timeout(_ *river.Job[OptimizePiccoArgs]) time.Duration {
	return 5 * time.Minute
}

func (w *optimizePiccoWorker) Work(ctx context.Context, job *river.Job[OptimizePiccoArgs]) error {
	_, err := w.deps.Library.EnsurePiccoVariant(ctx, job.Args.BookID)
	if err != nil {
		if errors.Is(err, library.ErrBookNotFound) || errors.Is(err, library.ErrFileNotFound) {
			return nil
		}
		return err
	}
	return nil
}

type pushHardcoverProgressWorker struct {
	river.WorkerDefaults[PushHardcoverProgressArgs]
	deps Deps
}

func (w *pushHardcoverProgressWorker) Work(ctx context.Context, job *river.Job[PushHardcoverProgressArgs]) error {
	if w.deps.Hardcover == nil {
		return nil
	}

	user, err := w.deps.Auth.GetUserByID(ctx, job.Args.UserID)
	if err != nil {
		if errors.Is(err, auth.ErrUserNotFound) {
			return nil
		}
		return fmt.Errorf("load user %s: %w", job.Args.UserID, err)
	}

	token, err := w.deps.Auth.DecryptHardcoverToken(user)
	if err != nil {
		return fmt.Errorf("decrypt hardcover token for user %s: %w", user.ID, err)
	}
	if strings.TrimSpace(token) == "" {
		return nil
	}

	book, err := w.deps.Library.GetBook(ctx, job.Args.BookID)
	if err != nil {
		if errors.Is(err, library.ErrBookNotFound) {
			return nil
		}
		return fmt.Errorf("load book %s: %w", job.Args.BookID, err)
	}
	if book.HardcoverID == nil {
		return nil
	}

	// Different debounce windows (or retries) can overlap across processes.
	// Serialize the read and remote write, not local progress edits. Never use
	// the queued percentage: even a newer job can carry an older snapshot.
	tx, err := w.deps.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	key := "hardcover:" + user.ID.String() + ":" + book.ID.String()
	var acquired bool
	err = tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended($1, 0))`, key).Scan(&acquired)
	if err != nil {
		return fmt.Errorf("lock hardcover progress: %w", err)
	}
	if !acquired {
		return river.JobSnooze(time.Second)
	}
	// The client derives both Read and progress_pages from this fraction.
	// A finished book can still have a real device position short of 100%.
	var pct float64
	// A restart and subsequent finish must not inherit an earlier backfill.
	var finishedAt, finishedOn *time.Time
	err = tx.QueryRow(
		ctx,
		`SELECT CASE WHEN status='finished' THEN 1 ELSE percentage END,
		        CASE WHEN status='finished' THEN finished_at END,
		        CASE WHEN status='finished' AND finished_at=koreader_finished_at THEN koreader_finished_on END
		 FROM reading_progress WHERE user_id=$1 AND book_id=$2`,
		user.ID,
		book.ID,
	).Scan(&pct, &finishedAt, &finishedOn)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load hardcover progress: %w", err)
	}
	// Without a page count only a backfill touches the reads: progress pushes
	// never opened one for a reread, so this would overwrite the previous read.
	if finishedOn == nil && finishedAt != nil && book.PageCount != nil && *book.PageCount > 0 {
		day := finishDay(*finishedAt, time.Local)
		finishedOn = &day
	}

	if err := w.deps.Hardcover.PushProgress(
		ctx,
		token,
		*book.HardcoverID,
		book.HardcoverEditionID,
		pct,
		book.PageCount,
		finishedOn,
	); err != nil {
		return fmt.Errorf("push hardcover progress: %w", err)
	}
	return nil
}

// finishDay returns the calendar day of a finish in zone. Hardcover imports store
// a plain date as midnight UTC, which must not move to the day before.
func finishDay(at time.Time, zone *time.Location) time.Time {
	if utc := at.UTC(); utc.Equal(utc.Truncate(24 * time.Hour)) {
		return utc
	}
	return at.In(zone)
}

type cleanupWorker struct {
	river.WorkerDefaults[CleanupArgs]
	deps Deps
}

func (w *cleanupWorker) Work(ctx context.Context, _ *river.Job[CleanupArgs]) error {
	var expiredSessions int64
	if w.deps.Pool != nil {
		q, args, err := bqb.New(`DELETE FROM sessions WHERE expires_at < NOW()`).ToPgsql()
		if err != nil {
			return fmt.Errorf("build delete expired sessions query: %w", err)
		}
		tag, err := w.deps.Pool.Exec(ctx, q, args...)
		if err != nil {
			return fmt.Errorf("delete expired sessions: %w", err)
		}
		expiredSessions = tag.RowsAffected()
	}

	var removedExtractDirs int
	if w.deps.Pool != nil && w.deps.Config != nil && w.deps.Config.CacheDir != "" {
		extractRoot := filepath.Join(w.deps.Config.CacheDir, "extract")
		entries, err := os.ReadDir(extractRoot)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			w.deps.Log.Warn("cleanup: read extract dir failed", "dir", extractRoot, "error", err)
		} else {
			cutoff := time.Now().Add(-24 * time.Hour)
			for _, entry := range entries {
				if !entry.IsDir() {
					continue
				}
				info, infoErr := entry.Info()
				if infoErr != nil {
					continue
				}
				if info.ModTime().Before(cutoff) {
					if id, err := uuid.Parse(entry.Name()); err == nil {
						var pending bool
						err = w.deps.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM downloads
							WHERE id = $1 AND status NOT IN ('completed', 'failed'))`, id).Scan(&pending)
						if err != nil {
							return fmt.Errorf("check pending extraction: %w", err)
						}
						if pending {
							continue
						}
					}
					target := filepath.Join(extractRoot, entry.Name())
					if rmErr := os.RemoveAll(target); rmErr != nil {
						w.deps.Log.Warn("cleanup: remove stale extract dir failed", "dir", target, "error", rmErr)
					} else {
						removedExtractDirs++
					}
				}
			}
		}
	}

	w.deps.Log.Debug("periodic cleanup completed",
		"expired_sessions_deleted", expiredSessions,
		"stale_extract_dirs_removed", removedExtractDirs,
	)
	return nil
}
