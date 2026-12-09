package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nullism/bqb"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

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
	return river.InsertOpts{
		MaxAttempts: 5,
		UniqueOpts: river.UniqueOpts{
			ByArgs:   true,
			ByPeriod: 2 * time.Minute,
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
		return nil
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
	if w.deps.QBit == nil || !w.deps.QBit.Configured() {
		return w.markDownloadFailed(ctx, job.Args.DownloadID, "qBittorrent is not configured")
	}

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
	}

	torrent, err := w.findTorrent(ctx, dl.QBitHash, job.Args.Tag)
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

	if len(candidates) != 1 || (candidates[0].Format != "epub" && candidates[0].Format != "kepub") {
		msg := "no EPUB files found in completed download"
		if len(candidates) > 1 {
			msg = fmt.Sprintf("found %d candidate files; manual selection required", len(candidates))
		} else if len(candidates) == 1 {
			msg = fmt.Sprintf("download contains non-EPUB format (%s); manual review required", candidates[0].Format)
		}
		return w.markDownloadNeedsReview(ctx, dl.ID, candidates, msg)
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
		SourcePath:         candidates[0].Path,
		OriginalFilename:   candidates[0].Name,
		UploadedBy:         dl.RequestedBy,
		ShelfID:            dl.TargetShelfID,
		HardcoverBook:      hcBook,
		HardcoverEditionID: dl.HardcoverEditionID,
	})
	if err != nil {
		return w.markDownloadFailed(ctx, dl.ID, fmt.Sprintf("import epub: %v", err))
	}

	if err := w.markDownloadCompleted(ctx, dl.ID, detail.Book.ID, candidates); err != nil {
		return err
	}

	if err := os.RemoveAll(extractDir); err != nil {
		w.deps.Log.Warn("failed to remove extract directory after import",
			"download_id", dl.ID, "dir", extractDir, "error", err)
	}

	if client := river.ClientFromContext[pgx.Tx](ctx); client != nil {
		if err := EnqueueOptimizePicco(ctx, client, detail.Book.ID); err != nil {
			w.deps.Log.Warn("enqueue optimize_picco after download import failed", "book_id", detail.Book.ID, "error", err)
		}
	}

	return nil
}

func (w *monitorDownloadWorker) findTorrent(ctx context.Context, hash, tag string) (*acquisition.TorrentInfo, error) {
	if hash != "" {
		ti, err := w.deps.QBit.GetByHash(ctx, hash)
		if err == nil && ti != nil {
			return ti, nil
		}
		if err != nil && !errors.Is(err, acquisition.ErrTorrentNotFound) {
			return nil, err
		}
	}
	if tag != "" {
		list, err := w.deps.QBit.ListByTag(ctx, tag)
		if err != nil {
			return nil, err
		}
		if len(list) > 0 {
			ti := list[0]
			return &ti, nil
		}
	}
	return nil, nil
}

func (w *monitorDownloadWorker) loadDownload(ctx context.Context, id uuid.UUID) (*model.Download, error) {
	q, args, err := bqb.New(
		`SELECT id, requested_by, hardcover_id, hardcover_edition_id, hardcover_title,
		        release_title, indexer_name, prowlarr_guid, download_url, qbit_hash,
		        target_shelf_id, status, progress, candidate_files, book_id, error_message,
		        created_at, updated_at
		 FROM downloads WHERE id = ?`,
		id,
	).ToPgsql()
	if err != nil {
		return nil, err
	}
	var (
		dl        model.Download
		candsJSON []byte
	)
	err = w.deps.Pool.QueryRow(ctx, q, args...).Scan(
		&dl.ID, &dl.RequestedBy, &dl.HardcoverID, &dl.HardcoverEditionID, &dl.HardcoverTitle,
		&dl.ReleaseTitle, &dl.IndexerName, &dl.ProwlarrGUID, &dl.DownloadURL, &dl.QBitHash,
		&dl.TargetShelfID, &dl.Status, &dl.Progress, &candsJSON, &dl.BookID, &dl.ErrorMessage,
		&dl.CreatedAt, &dl.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	if len(candsJSON) > 0 {
		_ = json.Unmarshal(candsJSON, &dl.CandidateFiles)
	}
	return &dl, nil
}

func (w *monitorDownloadWorker) updateDownloadProgress(ctx context.Context, id uuid.UUID, hash, status string, progress float64) error {
	q, args, err := bqb.New(
		`UPDATE downloads SET qbit_hash = ?, status = ?, progress = ?, updated_at = NOW() WHERE id = ?`,
		hash, status, progress, id,
	).ToPgsql()
	if err != nil {
		return err
	}
	_, err = w.deps.Pool.Exec(ctx, q, args...)
	return err
}

func (w *monitorDownloadWorker) markDownloadCompleted(ctx context.Context, id, bookID uuid.UUID, candidates []model.CandidateFile) error {
	candsJSON, err := json.Marshal(candidates)
	if err != nil {
		return err
	}
	q, args, err := bqb.New(
		`UPDATE downloads
		 SET status = ?, progress = 1.0, book_id = ?, candidate_files = ?, error_message = '', updated_at = NOW()
		 WHERE id = ?`,
		model.DownloadStatusCompleted, bookID, candsJSON, id,
	).ToPgsql()
	if err != nil {
		return err
	}
	_, err = w.deps.Pool.Exec(ctx, q, args...)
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
	if token == "" {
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

	pct := job.Args.Percentage
	if rp, err := w.deps.Library.GetReadingProgress(ctx, user.ID, book.ID); err == nil && rp != nil {
		pct = rp.Percentage
	}

	if err := w.deps.Hardcover.PushProgress(ctx, token, *book.HardcoverID, book.HardcoverEditionID, pct, book.PageCount); err != nil {
		return fmt.Errorf("push hardcover progress: %w", err)
	}
	return nil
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
	if w.deps.Config != nil && w.deps.Config.CacheDir != "" {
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
