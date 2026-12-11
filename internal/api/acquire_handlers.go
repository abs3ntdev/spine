package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nullism/bqb"

	"github.com/abs3ntdev/spine/internal/acquisition"
	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/db"
	"github.com/abs3ntdev/spine/internal/jobs"
	"github.com/abs3ntdev/spine/internal/library"
	"github.com/abs3ntdev/spine/internal/model"
)

// --- Hardcover endpoints ---

func (s *Server) handleHardcoverSearch(w http.ResponseWriter, r *http.Request) {
	if s.hardcover == nil {
		writeError(w, http.StatusServiceUnavailable, "Hardcover client not configured")
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeJSON(w, http.StatusOK, map[string]any{"books": []model.HardcoverBook{}})
		return
	}

	user := auth.UserFromContext(r.Context())
	token, _ := s.auth.DecryptHardcoverToken(user)

	books, err := s.hardcover.SearchBooks(r.Context(), token, q, 20)
	if err != nil {
		s.log.Warn("hardcover search failed", "query", q, "error", err)
		writeError(w, http.StatusBadGateway, fmt.Sprintf("Hardcover search failed: %v", err))
		return
	}

	if len(books) > 0 {
		ids := make([]int64, 0, len(books))
		for _, b := range books {
			ids = append(ids, b.ID)
		}
		if existing, err := s.library.FindBooksByHardcoverIDs(r.Context(), ids); err == nil {
			for i := range books {
				if libID, ok := existing[books[i].ID]; ok {
					books[i].InLibrary = true
					idCopy := libID
					books[i].LibraryBookID = &idCopy
				}
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{"books": books})
}

func (s *Server) handleHardcoverGetBook(w http.ResponseWriter, r *http.Request) {
	if s.hardcover == nil {
		writeError(w, http.StatusServiceUnavailable, "Hardcover client not configured")
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid hardcover book id")
		return
	}

	user := auth.UserFromContext(r.Context())
	token, _ := s.auth.DecryptHardcoverToken(user)

	book, err := s.hardcover.GetBook(r.Context(), token, id)
	if err != nil {
		s.log.Warn("hardcover get book failed", "hardcover_id", id, "error", err)
		writeError(w, http.StatusBadGateway, fmt.Sprintf("Hardcover lookup failed: %v", err))
		return
	}

	if existing, err := s.library.FindBooksByHardcoverIDs(r.Context(), []int64{book.ID}); err == nil {
		if libID, ok := existing[book.ID]; ok {
			book.InLibrary = true
			idCopy := libID
			book.LibraryBookID = &idCopy
		}
	}

	writeJSON(w, http.StatusOK, book)
}

func (s *Server) handleHardcoverWTR(w http.ResponseWriter, r *http.Request) {
	if s.hardcover == nil {
		writeError(w, http.StatusServiceUnavailable, "Hardcover client not configured")
		return
	}
	user := auth.UserFromContext(r.Context())
	token, err := s.auth.DecryptHardcoverToken(user)
	if err != nil || token == "" {
		writeError(w, http.StatusBadRequest, "connect your Hardcover API token in Settings first")
		return
	}

	items, err := s.hardcover.GetWantToRead(r.Context(), token, 100)
	if err != nil {
		s.log.Warn("hardcover get WTR failed", "user_id", user.ID, "error", err)
		writeError(w, http.StatusBadGateway, fmt.Sprintf("Hardcover Want-to-Read failed: %v", err))
		return
	}

	if len(items) > 0 {
		ids := make([]int64, 0, len(items))
		for _, it := range items {
			ids = append(ids, it.Book.ID)
		}
		if existing, err := s.library.FindBooksByHardcoverIDs(r.Context(), ids); err == nil {
			for i := range items {
				if libID, ok := existing[items[i].Book.ID]; ok {
					items[i].Book.InLibrary = true
					idCopy := libID
					items[i].Book.LibraryBookID = &idCopy
				}
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// --- Acquisition (Prowlarr + qBittorrent) endpoints ---

func (s *Server) handleAcquireStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{
		"prowlarr_configured": s.prowlarr != nil && s.prowlarr.Configured(),
		"qbit_configured":     s.qbit != nil && s.qbit.Configured(),
	})
}

func (s *Server) handleAcquireSearch(w http.ResponseWriter, r *http.Request) {
	if s.prowlarr == nil || !s.prowlarr.Configured() {
		writeError(w, http.StatusServiceUnavailable, "Prowlarr is not configured")
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeJSON(w, http.StatusOK, map[string]any{"releases": []model.ProwlarrRelease{}})
		return
	}

	releases, err := s.prowlarr.Search(r.Context(), q)
	if err != nil {
		s.log.Warn("prowlarr search failed", "query", q, "error", err)
		writeError(w, http.StatusBadGateway, fmt.Sprintf("Prowlarr search failed: %v", err))
		return
	}

	inLibrary := false
	if rawHC := strings.TrimSpace(r.URL.Query().Get("hardcover_id")); rawHC != "" {
		if hcID, err := strconv.ParseInt(rawHC, 10, 64); err == nil && hcID > 0 {
			if existing, err := s.library.FindBooksByHardcoverIDs(r.Context(), []int64{hcID}); err == nil {
				_, inLibrary = existing[hcID]
			}
		}
	}
	if inLibrary {
		for i := range releases {
			releases[i].InLibrary = true
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{"releases": releases})
}

type startDownloadRequest struct {
	ReleaseTitle       string  `json:"release_title" validate:"required"`
	IndexerName        string  `json:"indexer_name"`
	ProwlarrGUID       string  `json:"prowlarr_guid"`
	DownloadURL        string  `json:"download_url" validate:"required"`
	HardcoverID        *int64  `json:"hardcover_id"`
	HardcoverEditionID *int64  `json:"hardcover_edition_id"`
	HardcoverTitle     string  `json:"hardcover_title"`
	TargetShelfID      *string `json:"target_shelf_id"`
}

func (s *Server) handleAcquireDownload(w http.ResponseWriter, r *http.Request) {
	if s.qbit == nil || !s.qbit.Configured() {
		writeError(w, http.StatusServiceUnavailable, "qBittorrent is not configured")
		return
	}
	user := auth.UserFromContext(r.Context())

	var req startDownloadRequest
	if !s.decodeAndValidate(w, r, &req) {
		return
	}

	var targetShelfID *uuid.UUID
	if req.TargetShelfID != nil && strings.TrimSpace(*req.TargetShelfID) != "" {
		id, err := uuid.Parse(strings.TrimSpace(*req.TargetShelfID))
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid target_shelf_id")
			return
		}
		targetShelfID = &id
	}

	downloadID, err := uuid.NewV7()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to allocate download id")
		return
	}
	tag := acquisition.DownloadTag(downloadID)

	insQ, insArgs, err := bqb.New(
		`INSERT INTO downloads (
			id, requested_by, hardcover_id, hardcover_edition_id, hardcover_title,
			release_title, indexer_name, prowlarr_guid, download_url, target_shelf_id, status
		 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 RETURNING id, requested_by, hardcover_id, hardcover_edition_id, hardcover_title,
		           release_title, indexer_name, prowlarr_guid, download_url, qbit_hash,
		           target_shelf_id, status, progress, candidate_files, book_id, error_message,
		           created_at, updated_at`,
		downloadID, user.ID, req.HardcoverID, req.HardcoverEditionID, req.HardcoverTitle,
		req.ReleaseTitle, req.IndexerName, req.ProwlarrGUID, req.DownloadURL, db.NullUUID(targetShelfID),
		model.DownloadStatusQueued,
	).ToPgsql()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to build download insert query")
		return
	}

	dl, err := scanDownload(s.pool.QueryRow(r.Context(), insQ, insArgs...))
	if err != nil {
		s.log.Error("insert download record", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to create download record")
		return
	}

	var addErr error
	dlURL := strings.TrimSpace(req.DownloadURL)
	if strings.HasPrefix(strings.ToLower(dlURL), "magnet:") {
		addErr = s.qbit.AddURL(r.Context(), dlURL, s.cfg.QBittorrent.Category, tag)
	} else if s.prowlarr != nil && s.prowlarr.Configured() {
		torrentData, torrentFilename, magnetURL, dlErr := s.prowlarr.DownloadTorrent(r.Context(), dlURL)
		if dlErr != nil {
			addErr = fmt.Errorf("download torrent from prowlarr: %w", dlErr)
		} else if magnetURL != "" {
			addErr = s.qbit.AddURL(r.Context(), magnetURL, s.cfg.QBittorrent.Category, tag)
		} else {
			addErr = s.qbit.AddTorrentFile(r.Context(), torrentFilename, torrentData, s.cfg.QBittorrent.Category, tag)
		}
	} else {
		addErr = s.qbit.AddURL(r.Context(), dlURL, s.cfg.QBittorrent.Category, tag)
	}

	// The torrent may already be running even if the HTTP caller disconnected.
	finalize, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer cancel()
	if errors.Is(addErr, acquisition.ErrSubmissionUnknown) {
		s.log.Warn("checking uncertain torrent submission by tag", "download_id", dl.ID, "error", addErr)
	} else if addErr != nil {
		s.log.Error("qbittorrent add torrent failed", "download_id", dl.ID, "error", addErr)
		_, err := s.pool.Exec(finalize, `UPDATE downloads SET status = 'failed', error_message = $1,
			updated_at = NOW() WHERE id = $2 AND status = 'queued'`, addErr.Error(), dl.ID)
		if err != nil {
			s.log.Error("record submission failure", "download_id", dl.ID, "error", err)
		}
		writeError(w, http.StatusBadGateway, fmt.Sprintf("qBittorrent failed to add torrent: %v", addErr))
		return
	}

	if err := jobs.EnqueueMonitorDownload(finalize, s.river, dl.ID, tag); err != nil {
		// Recovery scans queued rows. Don't invite the caller to submit the torrent twice.
		s.log.Error("monitor deferred to recovery", "download_id", dl.ID, "error", err)
		writeJSON(w, http.StatusAccepted, dl)
		return
	}

	if addErr != nil {
		writeJSON(w, http.StatusAccepted, dl)
		return
	}
	writeJSON(w, http.StatusCreated, dl)
}

// Administrators may manage all downloads (including those of deleted users).
// Other users see only their own; inaccessible IDs behave as missing.
func (s *Server) handleAcquireListDownloads(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	q, args, err := bqb.New(
		`SELECT id, requested_by, hardcover_id, hardcover_edition_id, hardcover_title,
		        release_title, indexer_name, prowlarr_guid, download_url, qbit_hash,
		        target_shelf_id, status, progress, candidate_files, book_id, error_message,
		        created_at, updated_at
		 FROM downloads WHERE requested_by = ? OR ?
		 ORDER BY created_at DESC
		 LIMIT 100`,
		user.ID, user.Role == model.RoleAdmin,
	).ToPgsql()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to build list downloads query")
		return
	}

	rows, err := s.pool.Query(r.Context(), q, args...)
	if err != nil {
		s.log.Error("list downloads", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to list downloads")
		return
	}
	defer rows.Close()

	downloads := make([]model.Download, 0)
	for rows.Next() {
		dl, err := scanDownload(rows)
		if err != nil {
			s.log.Error("scan download", "error", err)
			writeError(w, http.StatusInternalServerError, "failed to scan download")
			return
		}
		downloads = append(downloads, *dl)
	}
	if err := rows.Err(); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read downloads")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"downloads": downloads})
}

type importDownloadSelection struct {
	Path               string  `json:"path" validate:"required"`
	HardcoverID        *int64  `json:"hardcover_id"`
	HardcoverEditionID *int64  `json:"hardcover_edition_id"`
	ShelfID            *string `json:"shelf_id"`
}

type importDownloadRequest struct {
	Selections []importDownloadSelection `json:"selections" validate:"required,min=1,dive"`
}

func (s *Server) handleAcquireImportDownload(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	downloadID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid download id")
		return
	}

	var req importDownloadRequest
	if !s.decodeAndValidate(w, r, &req) {
		return
	}

	selQ, selArgs, err := bqb.New(
		`SELECT id, requested_by, hardcover_id, hardcover_edition_id, hardcover_title,
		        release_title, indexer_name, prowlarr_guid, download_url, qbit_hash,
		        target_shelf_id, status, progress, candidate_files, book_id, error_message,
		        created_at, updated_at
		 FROM downloads WHERE id = ? AND (requested_by = ? OR ?)
		 FOR NO KEY UPDATE NOWAIT`,
		downloadID, user.ID, user.Role == model.RoleAdmin,
	).ToPgsql()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to build query")
		return
	}
	// Serialize reviews without blocking the key-share locks taken by the
	// independently committed candidate receipts' foreign keys.
	tx, err := s.pool.Begin(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to start review")
		return
	}
	defer tx.Rollback(r.Context()) //nolint:errcheck
	dl, err := scanDownload(tx.QueryRow(r.Context(), selQ, selArgs...))
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "55P03" {
			writeError(w, http.StatusConflict, "download is already being reviewed")
			return
		}
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "download not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to load download")
		return
	}

	if dl.Status != model.DownloadStatusNeedsReview {
		writeError(w, http.StatusConflict, "download does not need review")
		return
	}

	// Validate the entire request before importing its first file. Never clean
	// or normalize a caller's path into a match.
	allowed := make(map[string]bool, len(dl.CandidateFiles))
	for _, cf := range dl.CandidateFiles {
		allowed[cf.Path] = acquisition.SupportedEPUB(cf)
	}
	shelves := make([]*uuid.UUID, len(req.Selections))
	for i, sel := range req.Selections {
		if !allowed[sel.Path] {
			writeError(w, http.StatusBadRequest, "expected distinct EPUB candidates for this download")
			return
		}
		delete(allowed, sel.Path)
		if sel.ShelfID == nil {
			shelves[i] = dl.TargetShelfID
		} else if *sel.ShelfID != "" {
			id, err := uuid.Parse(strings.TrimSpace(*sel.ShelfID))
			if err != nil {
				writeError(w, http.StatusBadRequest, "invalid shelf_id")
				return
			}
			shelves[i] = &id
		}
	}

	hcTok, _ := s.auth.DecryptHardcoverToken(user)
	var firstBookID uuid.UUID
	for i, sel := range req.Selections {
		var bookID uuid.UUID
		err := tx.QueryRow(r.Context(), `SELECT book_id FROM download_imports
			WHERE download_id = $1 AND candidate_path = $2`, dl.ID, sel.Path).Scan(&bookID)
		if err == nil {
			if i == 0 {
				firstBookID = bookID
			}
			continue
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusInternalServerError, "failed to load prior imports")
			return
		}
		hcID := sel.HardcoverID
		hcEdID := sel.HardcoverEditionID
		if hcID == nil && len(req.Selections) == 1 {
			hcID = dl.HardcoverID
			if hcEdID == nil {
				hcEdID = dl.HardcoverEditionID
			}
		}

		var hcBook *model.HardcoverBook
		if hcID != nil && *hcID > 0 && s.hardcover != nil {
			fetched, hcErr := s.hardcover.GetBook(r.Context(), hcTok, *hcID)
			if hcErr != nil {
				s.log.Warn("hardcover fetch during manual download import failed", "hardcover_id", *hcID, "error", hcErr)
			} else {
				hcBook = fetched
			}
		}

		uid := user.ID
		detail, err := s.library.ImportEPUB(r.Context(), library.ImportParams{
			DownloadID:         &dl.ID,
			HardcoverID:        hcID,
			SourcePath:         sel.Path,
			OriginalFilename:   filepath.Base(sel.Path),
			UploadedBy:         &uid,
			ShelfID:            shelves[i],
			HardcoverBook:      hcBook,
			HardcoverEditionID: hcEdID,
		})
		if err != nil {
			s.log.Error("import selected candidate from download", "download_id", dl.ID, "path", sel.Path, "error", err)
			writeError(w, http.StatusInternalServerError, fmt.Sprintf("failed to import %s: %v", filepath.Base(sel.Path), err))
			return
		}
		if i == 0 {
			firstBookID = detail.Book.ID
		}
		if err := jobs.EnqueueOptimizePicco(r.Context(), s.river, detail.Book.ID); err != nil {
			s.log.Warn("enqueue optimize_picco after download selection import failed", "book_id", detail.Book.ID, "error", err)
		}
	}

	updQ, updArgs, err := bqb.New(
		`UPDATE downloads
		 SET status = ?, book_id = ?, error_message = '', updated_at = NOW()
		 WHERE id = ?
		 RETURNING id, requested_by, hardcover_id, hardcover_edition_id, hardcover_title,
		           release_title, indexer_name, prowlarr_guid, download_url, qbit_hash,
		           target_shelf_id, status, progress, candidate_files, book_id, error_message,
		           created_at, updated_at`,
		model.DownloadStatusCompleted, firstBookID, dl.ID,
	).ToPgsql()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to update download status")
		return
	}

	updated, err := scanDownload(tx.QueryRow(r.Context(), updQ, updArgs...))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load updated download")
		return
	}

	if err := tx.Commit(r.Context()); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to complete download")
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleAcquireDeleteDownload(w http.ResponseWriter, r *http.Request) {
	downloadID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid download id")
		return
	}
	user := auth.UserFromContext(r.Context())
	q, args, err := bqb.New(`DELETE FROM downloads WHERE id = ? AND (requested_by = ? OR ?)`,
		downloadID, user.ID, user.Role == model.RoleAdmin).ToPgsql()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to build delete query")
		return
	}
	tag, err := s.pool.Exec(r.Context(), q, args...)
	if err != nil {
		s.log.Error("delete download", "download_id", downloadID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to delete download")
		return
	}
	if tag.RowsAffected() == 0 {
		writeError(w, http.StatusNotFound, "download not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type downloadRowScanner interface {
	Scan(dest ...any) error
}

func scanDownload(row downloadRowScanner) (*model.Download, error) {
	var (
		dl        model.Download
		candsJSON []byte
	)
	if err := row.Scan(
		&dl.ID, &dl.RequestedBy, &dl.HardcoverID, &dl.HardcoverEditionID, &dl.HardcoverTitle,
		&dl.ReleaseTitle, &dl.IndexerName, &dl.ProwlarrGUID, &dl.DownloadURL, &dl.QBitHash,
		&dl.TargetShelfID, &dl.Status, &dl.Progress, &candsJSON, &dl.BookID, &dl.ErrorMessage,
		&dl.CreatedAt, &dl.UpdatedAt,
	); err != nil {
		return nil, err
	}
	if len(candsJSON) > 0 {
		if err := json.Unmarshal(candsJSON, &dl.CandidateFiles); err != nil {
			return nil, err
		}
	}
	if dl.CandidateFiles == nil {
		dl.CandidateFiles = []model.CandidateFile{}
	}
	return &dl, nil
}
