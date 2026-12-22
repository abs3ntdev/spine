package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nullism/bqb"

	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/jobs"
	"github.com/abs3ntdev/spine/internal/library"
	"github.com/abs3ntdev/spine/internal/model"
)

func (s *Server) handleListBooks(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	q := r.URL.Query()

	filter := library.ListBooksFilter{
		UserID: user.ID,
		Query:  q.Get("q"),
		Series: q.Get("series"),
		Status: q.Get("status"),
		Sort:   q.Get("sort"),
	}
	if rawUnmatched := strings.ToLower(strings.TrimSpace(q.Get("unmatched"))); rawUnmatched == "true" || rawUnmatched == "1" {
		filter.Unmatched = true
	}
	if rawShelf := strings.TrimSpace(q.Get("shelf_id")); rawShelf != "" {
		id, err := uuid.Parse(rawShelf)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid shelf_id")
			return
		}
		filter.ShelfID = &id
	}
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		if v, err := strconv.Atoi(rawLimit); err == nil {
			filter.Limit = v
		}
	}
	if rawOffset := strings.TrimSpace(q.Get("offset")); rawOffset != "" {
		if v, err := strconv.Atoi(rawOffset); err == nil {
			filter.Offset = v
		}
	}

	res, err := s.library.ListBooks(r.Context(), filter)
	if err != nil {
		s.log.Error("list books", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to list books")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"books": res.Items,
		"total": res.Total,
	})
}

func (s *Server) handleUploadBook(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())

	// Limit upload to 200 MiB
	r.Body = http.MaxBytesReader(w, r.Body, 200<<20)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid multipart form: %v", err))
		return
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, "file field is required")
		return
	}
	defer file.Close()

	if !strings.EqualFold(filepath.Ext(header.Filename), ".epub") {
		writeError(w, http.StatusBadRequest, "only .epub files are supported")
		return
	}

	if err := os.MkdirAll(s.cfg.CacheDir, 0o755); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to prepare upload directory")
		return
	}
	tmpFile, err := os.CreateTemp(s.cfg.CacheDir, "upload-*.epub")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to create temp upload file")
		return
	}
	tmpPath := tmpFile.Name()
	defer os.Remove(tmpPath)

	if _, err := io.Copy(tmpFile, file); err != nil {
		_ = tmpFile.Close()
		writeError(w, http.StatusInternalServerError, "failed to save uploaded file")
		return
	}
	if err := tmpFile.Close(); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to close uploaded file")
		return
	}

	var shelfID *uuid.UUID
	if rawShelf := strings.TrimSpace(r.FormValue("shelf_id")); rawShelf != "" {
		id, err := uuid.Parse(rawShelf)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid shelf_id")
			return
		}
		shelfID = &id
	}

	var hcBook *model.HardcoverBook
	var hcEditionID *int64
	if rawEd := strings.TrimSpace(r.FormValue("hardcover_edition_id")); rawEd != "" {
		if id, err := strconv.ParseInt(rawEd, 10, 64); err == nil && id > 0 {
			hcEditionID = &id
		}
	}
	if rawHC := strings.TrimSpace(r.FormValue("hardcover_id")); rawHC != "" {
		hcID, err := strconv.ParseInt(rawHC, 10, 64)
		if err != nil || hcID <= 0 {
			writeError(w, http.StatusBadRequest, "invalid hardcover_id")
			return
		}
		if s.hardcover != nil {
			tok, _ := s.auth.DecryptHardcoverToken(user)
			fetched, hcErr := s.hardcover.GetBook(r.Context(), tok, hcID)
			if hcErr != nil {
				s.log.Warn("hardcover fetch during upload failed", "hardcover_id", hcID, "error", hcErr)
			} else {
				hcBook = fetched
			}
		}
	}

	userID := user.ID
	detail, err := s.library.ImportEPUB(r.Context(), library.ImportParams{
		SourcePath:         tmpPath,
		OriginalFilename:   header.Filename,
		UploadedBy:         &userID,
		ShelfID:            shelfID,
		HardcoverBook:      hcBook,
		HardcoverEditionID: hcEditionID,
	})
	if err != nil {
		var dupErr *library.DuplicateBookError
		if errors.As(err, &dupErr) {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":   dupErr.Error(),
				"book_id": dupErr.ExistingBookID,
			})
			return
		}
		if errors.Is(err, library.ErrDuplicateHardcoverBook) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		if errors.Is(err, library.ErrInvalidEPUB) {
			writeError(w, http.StatusUnprocessableEntity, library.ErrInvalidEPUB.Error())
			return
		}
		if errors.Is(err, library.ErrShelfNotFound) {
			writeError(w, http.StatusNotFound, library.ErrShelfNotFound.Error())
			return
		}
		s.log.Error("import uploaded epub", "filename", header.Filename, "error", err)
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("failed to import book: %v", err))
		return
	}

	if err := jobs.EnqueueOptimizePicco(r.Context(), s.river, detail.Book.ID); err != nil {
		s.log.Warn("enqueue optimize_picco after upload failed", "book_id", detail.Book.ID, "error", err)
	}

	writeJSON(w, http.StatusCreated, detail)
}

func (s *Server) handleGetBook(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	bookID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid book id")
		return
	}
	detail, err := s.library.GetBookDetail(r.Context(), user.ID, bookID)
	if err != nil {
		if errors.Is(err, library.ErrBookNotFound) {
			writeError(w, http.StatusNotFound, "book not found")
			return
		}
		s.log.Error("get book detail", "book_id", bookID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load book")
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

type updateBookRequest struct {
	Title                *string                   `json:"title"`
	Authors              *[]model.Author           `json:"authors"`
	Series               *[]model.SeriesMembership `json:"series"`
	SeriesName           *string                   `json:"series_name"`
	SeriesIndex          *float64                  `json:"series_index"`
	Description          *string                   `json:"description"`
	Tags                 *[]string                 `json:"tags"`
	ISBN13               *string                   `json:"isbn13"`
	PublishedYear        *int                      `json:"published_year"`
	PageCount            *int                      `json:"page_count"`
	HardcoverID          *int64                    `json:"hardcover_id"`
	HardcoverEditionID   *int64                    `json:"hardcover_edition_id"`
	LockedFields         *[]string                 `json:"locked_fields"`
	CoverURL             string                    `json:"cover_url"`
	RefreshFromHardcover bool                      `json:"refresh_from_hardcover"`
	RefreshSeriesOnly    bool                      `json:"refresh_series_only"`
}

func (s *Server) handleUpdateBook(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	bookID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid book id")
		return
	}

	rawBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, "failed to read request body")
		return
	}
	var req updateBookRequest
	if err := json.Unmarshal(rawBody, &req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid JSON: %v", err))
		return
	}

	// Pointer fields alone cannot distinguish an omitted key from explicit null.
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(rawBody, &rawMap); err != nil {
		writeError(w, http.StatusBadRequest, "invalid metadata object")
		return
	}
	isNull := func(key string) bool { return string(rawMap[key]) == "null" }
	if req.RefreshSeriesOnly && len(rawMap) != 1 {
		writeError(w, http.StatusBadRequest, "refresh_series_only must be sent without other fields")
		return
	}
	if isNull("refresh_series_only") {
		writeError(w, http.StatusBadRequest, "refresh_series_only must be a boolean")
		return
	}
	if isNull("series") {
		writeError(w, http.StatusBadRequest, "series must be an array; use [] to clear all memberships")
		return
	}
	clearSeries := isNull("series_name") || (req.SeriesName != nil && strings.TrimSpace(*req.SeriesName) == "")

	detail, err := s.library.UpdateBook(r.Context(), user.ID, bookID, library.UpdateBookParams{
		Title:                req.Title,
		Authors:              req.Authors,
		Series:               req.Series,
		SeriesName:           req.SeriesName,
		ClearSeries:          clearSeries,
		ClearSeriesIndex:     isNull("series_index"),
		ClearISBN13:          isNull("isbn13"),
		ClearPublishedYear:   isNull("published_year"),
		ClearPageCount:       isNull("page_count"),
		ClearHardcover:       isNull("hardcover_id"),
		ClearEdition:         isNull("hardcover_edition_id"),
		SeriesIndex:          req.SeriesIndex,
		Description:          req.Description,
		Tags:                 req.Tags,
		ISBN13:               req.ISBN13,
		PublishedYear:        req.PublishedYear,
		PageCount:            req.PageCount,
		HardcoverID:          req.HardcoverID,
		HardcoverEditionID:   req.HardcoverEditionID,
		LockedFields:         req.LockedFields,
		RefreshFromHardcover: req.RefreshFromHardcover,
		RefreshSeriesOnly:    req.RefreshSeriesOnly,
		HardcoverToken:       s.resolveHardcoverToken(user),
		CoverURL:             req.CoverURL,
	})
	if err != nil {
		switch {
		case errors.Is(err, library.ErrBookNotFound):
			writeError(w, http.StatusNotFound, "book not found")
		case errors.Is(err, library.ErrDuplicateHardcoverBook):
			writeError(w, http.StatusConflict, err.Error())
		case errors.Is(err, library.ErrInvalidSeries):
			writeError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, library.ErrNoSeries):
			writeError(w, http.StatusUnprocessableEntity, "No series available from Hardcover.")
		case errors.Is(err, library.ErrSeriesLookup):
			writeError(w, http.StatusBadGateway,
				"Hardcover series lookup failed. Check your API token or try again later.")
		default:
			s.log.Error("update book", "book_id", bookID, "error", err)
			writeError(w, http.StatusInternalServerError, fmt.Sprintf("failed to update book: %v", err))
		}
		return
	}

	if err := jobs.EnqueueOptimizePicco(r.Context(), s.river, bookID); err != nil {
		s.log.Warn("enqueue optimize_picco after update failed", "book_id", bookID, "error", err)
	}

	writeJSON(w, http.StatusOK, detail)
}

func (s *Server) handleDeleteBook(w http.ResponseWriter, r *http.Request) {
	bookID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid book id")
		return
	}
	if err := s.library.DeleteBook(r.Context(), bookID); err != nil {
		if errors.Is(err, library.ErrBookNotFound) {
			writeError(w, http.StatusNotFound, "book not found")
			return
		}
		s.log.Error("delete book", "book_id", bookID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to delete book")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleGetBookCover(w http.ResponseWriter, r *http.Request) {
	bookID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid book id")
		return
	}
	book, err := s.library.GetBook(r.Context(), bookID)
	if err != nil {
		if errors.Is(err, library.ErrBookNotFound) {
			writeError(w, http.StatusNotFound, "book not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to load book")
		return
	}
	coverPath := s.library.GetCoverFilePath(book)
	if coverPath == "" {
		writeError(w, http.StatusNotFound, "cover not found")
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=86400")
	http.ServeFile(w, r, coverPath)
}

const maxCoverUploadBytes = 10 << 20 // 10 MiB

func (s *Server) handleUploadBookCover(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	bookID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid book id")
		return
	}

	// Allow small multipart overhead above the 10 MiB file cap.
	r.Body = http.MaxBytesReader(w, r.Body, maxCoverUploadBytes+(1<<20))
	if err := r.ParseMultipartForm(maxCoverUploadBytes); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid multipart form: %v", err))
		return
	}

	file, _, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, "file field is required")
		return
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, maxCoverUploadBytes+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "failed to read cover file")
		return
	}
	if len(data) == 0 {
		writeError(w, http.StatusBadRequest, "cover image file is empty")
		return
	}
	if len(data) > maxCoverUploadBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "cover image exceeds 10 MiB limit")
		return
	}

	mimeType := strings.ToLower(strings.TrimSpace(strings.Split(http.DetectContentType(data), ";")[0]))
	switch mimeType {
	case "image/jpeg", "image/png", "image/webp":
	default:
		writeError(w, http.StatusBadRequest, "cover image must be JPEG, PNG, or WebP")
		return
	}

	detail, err := s.library.UpdateCover(r.Context(), user.ID, bookID, data, mimeType)
	if err != nil {
		if errors.Is(err, library.ErrBookNotFound) {
			writeError(w, http.StatusNotFound, "book not found")
			return
		}
		s.log.Error("upload book cover", "book_id", bookID, "error", err)
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("failed to update book cover: %v", err))
		return
	}

	if err := jobs.EnqueueOptimizePicco(r.Context(), s.river, bookID); err != nil {
		s.log.Warn("enqueue optimize_picco after cover upload failed", "book_id", bookID, "error", err)
	}

	writeJSON(w, http.StatusOK, detail)
}

func (s *Server) handleDownloadBook(w http.ResponseWriter, r *http.Request) {
	bookID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid book id")
		return
	}
	variant := strings.TrimSpace(r.URL.Query().Get("variant"))
	if variant == "" {
		variant = model.VariantStandard
	}
	bf, err := s.library.GetBookFile(r.Context(), bookID, variant)
	if err != nil {
		if errors.Is(err, library.ErrBookNotFound) || errors.Is(err, library.ErrFileNotFound) {
			writeError(w, http.StatusNotFound, "book file not found")
			return
		}
		s.log.Error("get book file for download", "book_id", bookID, "variant", variant, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to prepare book download")
		return
	}

	f, err := os.Open(bf.FilePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeError(w, http.StatusNotFound, "file missing on disk")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to open book file")
		return
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to stat book file")
		return
	}

	safeName := strings.ReplaceAll(filepath.Base(bf.FileName), `"`, "")
	w.Header().Set("Content-Type", "application/epub+zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, safeName))
	if bf.SHA256 != "" {
		w.Header().Set("ETag", fmt.Sprintf("%q", bf.SHA256))
	}
	http.ServeContent(w, r, safeName, fi.ModTime(), f)
}

func (s *Server) handleReplaceBookEPUB(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	bookID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid book id")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 200<<20)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid multipart form: %v", err))
		return
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, "file field is required")
		return
	}
	defer file.Close()

	if !strings.EqualFold(filepath.Ext(header.Filename), ".epub") {
		writeError(w, http.StatusBadRequest, "only .epub files are supported")
		return
	}

	if err := os.MkdirAll(s.cfg.CacheDir, 0o755); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to prepare upload directory")
		return
	}
	tmpFile, err := os.CreateTemp(s.cfg.CacheDir, "replace-*.epub")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to create temp upload file")
		return
	}
	tmpPath := tmpFile.Name()
	defer os.Remove(tmpPath)

	if _, err := io.Copy(tmpFile, file); err != nil {
		_ = tmpFile.Close()
		writeError(w, http.StatusInternalServerError, "failed to save uploaded file")
		return
	}
	if err := tmpFile.Close(); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to close uploaded file")
		return
	}

	res, err := s.library.ReplaceBookEPUB(r.Context(), user.ID, bookID, tmpPath, header.Filename)
	if err != nil {
		if errors.Is(err, library.ErrBookNotFound) || errors.Is(err, library.ErrFileNotFound) {
			writeError(w, http.StatusNotFound, "book not found")
			return
		}
		if errors.Is(err, library.ErrInvalidEPUB) {
			writeError(w, http.StatusUnprocessableEntity, library.ErrInvalidEPUB.Error())
			return
		}
		s.log.Error("replace book epub", "book_id", bookID, "filename", header.Filename, "error", err)
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("failed to replace book epub: %v", err))
		return
	}

	if err := jobs.EnqueueOptimizePicco(r.Context(), s.river, bookID); err != nil {
		s.log.Warn("enqueue optimize_picco after replace failed", "book_id", bookID, "error", err)
	}

	writeJSON(w, http.StatusOK, res)
}

type updateProgressRequest struct {
	Percentage float64 `json:"percentage" validate:"gte=0,lte=1"`
	Status     string  `json:"status" validate:"omitempty,oneof=unread reading finished on_hold"`
	Force      bool    `json:"force"`
}

func (s *Server) handleUpdateBookProgress(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	bookID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid book id")
		return
	}

	var req updateProgressRequest
	if !s.decodeAndValidate(w, r, &req) {
		return
	}

	rp, err := s.library.SetManualProgress(r.Context(), user.ID, bookID, req.Percentage, req.Status)
	if err != nil {
		if errors.Is(err, library.ErrBookNotFound) {
			writeError(w, http.StatusNotFound, "book not found")
			return
		}
		s.log.Error("set manual progress", "book_id", bookID, "user_id", user.ID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to update reading progress")
		return
	}

	if rp.HoldOnly {
		writeJSON(w, http.StatusOK, rp)
		return
	}
	if err := jobs.EnqueuePushHardcoverProgress(r.Context(), s.river, user.ID, bookID, rp.Percentage); err != nil {
		s.log.Warn("enqueue push_hardcover_progress failed", "book_id", bookID, "user_id", user.ID, "error", err)
	}

	writeJSON(w, http.StatusOK, rp)
}

func (s *Server) handleListBookProgressEvents(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	bookID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid book id")
		return
	}
	events, err := s.library.ListProgressEvents(r.Context(), user.ID, bookID, 100)
	if err != nil {
		s.log.Error("list progress events", "book_id", bookID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load progress events")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

func (s *Server) handleListSeries(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	series, err := s.library.ListSeries(r.Context(), user.ID)
	if err != nil {
		s.log.Error("list series", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to list series")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"series": series})
}

func (s *Server) handleSeriesRefreshCandidates(w http.ResponseWriter, r *http.Request) {
	type candidate struct {
		ID    uuid.UUID `json:"id"`
		Title string    `json:"title"`
	}
	rows, err := s.pool.Query(r.Context(), `
		SELECT id, title FROM books WHERE hardcover_id > 0 ORDER BY lower(title), id`)
	if err != nil {
		s.log.Error("query series refresh candidates", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load series refresh candidates")
		return
	}
	books, err := pgx.CollectRows(rows, pgx.RowToStructByPos[candidate])
	if err != nil {
		s.log.Error("read series refresh candidates", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load series refresh candidates")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"books": books})
}

type libraryScanRequest struct {
	Dir string `json:"dir" validate:"required"`
}

func (s *Server) handleLibraryScan(w http.ResponseWriter, r *http.Request) {
	var req libraryScanRequest
	if !s.decodeAndValidate(w, r, &req) {
		return
	}
	candidates, err := s.library.ScanDirectory(r.Context(), req.Dir)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"candidates": candidates})
}

type scanImportItem struct {
	Path               string  `json:"path" validate:"required"`
	HardcoverID        *int64  `json:"hardcover_id"`
	HardcoverEditionID *int64  `json:"hardcover_edition_id"`
	ShelfID            *string `json:"shelf_id"`
}

type libraryScanImportRequest struct {
	Items []scanImportItem `json:"items" validate:"required,min=1,dive"`
}

func (s *Server) handleLibraryScanImport(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	var req libraryScanImportRequest
	if !s.decodeAndValidate(w, r, &req) {
		return
	}

	hcTok, _ := s.auth.DecryptHardcoverToken(user)
	importedBooks := make([]model.BookDetail, 0, len(req.Items))
	errs := make([]string, 0)

	for _, item := range req.Items {
		var shelfID *uuid.UUID
		if item.ShelfID != nil && strings.TrimSpace(*item.ShelfID) != "" {
			id, err := uuid.Parse(strings.TrimSpace(*item.ShelfID))
			if err != nil {
				errs = append(errs, fmt.Sprintf("%s: invalid shelf_id", item.Path))
				continue
			}
			shelfID = &id
		}

		var hcBook *model.HardcoverBook
		if item.HardcoverID != nil && *item.HardcoverID > 0 && s.hardcover != nil {
			fetched, err := s.hardcover.GetBook(r.Context(), hcTok, *item.HardcoverID)
			if err != nil {
				s.log.Warn("hardcover fetch during scan import failed", "hardcover_id", *item.HardcoverID, "error", err)
			} else {
				hcBook = fetched
			}
		}

		uid := user.ID
		detail, err := s.library.ImportEPUB(r.Context(), library.ImportParams{
			SourcePath:         item.Path,
			OriginalFilename:   filepath.Base(item.Path),
			UploadedBy:         &uid,
			ShelfID:            shelfID,
			HardcoverBook:      hcBook,
			HardcoverEditionID: item.HardcoverEditionID,
		})
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", filepath.Base(item.Path), err))
			continue
		}
		importedBooks = append(importedBooks, *detail)
		if err := jobs.EnqueueOptimizePicco(r.Context(), s.river, detail.Book.ID); err != nil {
			s.log.Warn("enqueue optimize_picco after scan import failed", "book_id", detail.Book.ID, "error", err)
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"imported": len(importedBooks),
		"books":    importedBooks,
		"errors":   errs,
	})
}

// --- Shelves ---

func (s *Server) handleListShelves(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	shelves, err := s.library.ListShelves(r.Context(), user.ID)
	if err != nil {
		s.log.Error("list shelves", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to list shelves")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"shelves": shelves})
}

type createShelfRequest struct {
	Name     string `json:"name" validate:"required,min=1,max=80"`
	IsShared bool   `json:"is_shared"`
}

func (s *Server) handleCreateShelf(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	var req createShelfRequest
	if !s.decodeAndValidate(w, r, &req) {
		return
	}
	sh, err := s.library.CreateShelf(r.Context(), user.ID, req.Name, req.IsShared)
	if err != nil {
		s.log.Error("create shelf", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to create shelf")
		return
	}
	writeJSON(w, http.StatusCreated, sh)
}

type updateShelfRequest struct {
	Name     *string `json:"name" validate:"omitempty,min=1,max=80"`
	IsShared *bool   `json:"is_shared"`
}

func (s *Server) handleUpdateShelf(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	shelfID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid shelf id")
		return
	}
	var req updateShelfRequest
	if !s.decodeAndValidate(w, r, &req) {
		return
	}
	sh, err := s.library.UpdateShelf(r.Context(), user, shelfID, req.Name, req.IsShared)
	if err != nil {
		switch {
		case errors.Is(err, library.ErrShelfNotFound):
			writeError(w, http.StatusNotFound, "shelf not found")
		case errors.Is(err, library.ErrForbidden):
			writeError(w, http.StatusForbidden, "forbidden")
		default:
			s.log.Error("update shelf", "shelf_id", shelfID, "error", err)
			writeError(w, http.StatusInternalServerError, "failed to update shelf")
		}
		return
	}
	writeJSON(w, http.StatusOK, sh)
}

func (s *Server) handleDeleteShelf(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	shelfID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid shelf id")
		return
	}
	if err := s.library.DeleteShelf(r.Context(), user, shelfID); err != nil {
		switch {
		case errors.Is(err, library.ErrShelfNotFound):
			writeError(w, http.StatusNotFound, "shelf not found")
		case errors.Is(err, library.ErrForbidden):
			writeError(w, http.StatusForbidden, "forbidden")
		default:
			s.log.Error("delete shelf", "shelf_id", shelfID, "error", err)
			writeError(w, http.StatusInternalServerError, "failed to delete shelf")
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAddBookToShelf(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	shelfID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid shelf id")
		return
	}
	bookID, err := uuid.Parse(chi.URLParam(r, "bookId"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid book id")
		return
	}
	if err := s.library.AddBookToShelf(r.Context(), user.ID, shelfID, bookID); err != nil {
		switch {
		case errors.Is(err, library.ErrShelfNotFound), errors.Is(err, library.ErrBookNotFound):
			writeError(w, http.StatusNotFound, err.Error())
		default:
			s.log.Error("add book to shelf", "shelf_id", shelfID, "book_id", bookID, "error", err)
			writeError(w, http.StatusInternalServerError, "failed to add book to shelf")
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRemoveBookFromShelf(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	shelfID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid shelf id")
		return
	}
	bookID, err := uuid.Parse(chi.URLParam(r, "bookId"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid book id")
		return
	}
	if err := s.library.RemoveBookFromShelf(r.Context(), user.ID, shelfID, bookID); err != nil {
		if errors.Is(err, library.ErrShelfNotFound) {
			writeError(w, http.StatusNotFound, "shelf not found")
			return
		}
		s.log.Error("remove book from shelf", "shelf_id", shelfID, "book_id", bookID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to remove book from shelf")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- Unlinked KOSync Progress ---

type unlinkedKOSyncItem struct {
	DocumentHash       string     `json:"document_hash"`
	Percentage         float64    `json:"percentage"`
	ProgressLocator    string     `json:"progress_locator"`
	Device             string     `json:"device"`
	DeviceID           string     `json:"device_id"`
	TitleHint          string     `json:"title_hint,omitempty"`
	AuthorsHint        string     `json:"authors_hint,omitempty"`
	SuggestedBookID    *uuid.UUID `json:"suggested_book_id,omitempty"`
	SuggestedBookTitle string     `json:"suggested_book_title,omitempty"`
	UpdatedAt          time.Time  `json:"updated_at"`
}

func (s *Server) handleListUnlinkedKOSync(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())

	q, args, err := bqb.New(
		`SELECT document_hash, percentage, progress_locator, device, device_id,
		        title_hint, authors_hint, updated_at
		 FROM unlinked_kosync_progress
		 WHERE user_id = ?
		 ORDER BY updated_at DESC`,
		user.ID,
	).ToPgsql()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to build unlinked kosync query")
		return
	}

	rows, err := s.pool.Query(r.Context(), q, args...)
	if err != nil {
		s.log.Error("list unlinked kosync progress", "user_id", user.ID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to list unlinked progress")
		return
	}

	items := make([]unlinkedKOSyncItem, 0)
	for rows.Next() {
		var item unlinkedKOSyncItem
		if err := rows.Scan(
			&item.DocumentHash,
			&item.Percentage,
			&item.ProgressLocator,
			&item.Device,
			&item.DeviceID,
			&item.TitleHint,
			&item.AuthorsHint,
			&item.UpdatedAt,
		); err != nil {
			rows.Close()
			s.log.Error("scan unlinked kosync progress", "error", err)
			writeError(w, http.StatusInternalServerError, "failed to scan unlinked progress")
			return
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		writeError(w, http.StatusInternalServerError, "failed to read unlinked progress")
		return
	}
	rows.Close()

	if err := s.suggestUnlinkedBooks(r.Context(), items); err != nil {
		s.log.Warn("skip unlinked book suggestions", "error", err)
	}

	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

type linkUnlinkedKOSyncRequest struct {
	BookID string `json:"book_id" validate:"required"`
}

func (s *Server) handleLinkUnlinkedKOSync(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	hash := strings.TrimSpace(chi.URLParam(r, "hash"))
	if hash == "" {
		writeError(w, http.StatusBadRequest, "document hash is required")
		return
	}

	var req linkUnlinkedKOSyncRequest
	if !s.decodeAndValidate(w, r, &req) {
		return
	}
	bookID, err := uuid.Parse(strings.TrimSpace(req.BookID))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid book_id")
		return
	}

	tx, err := s.pool.Begin(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to start transaction")
		return
	}
	defer tx.Rollback(r.Context()) //nolint:errcheck

	if err := library.LockSyncHash(r.Context(), tx, hash); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to lock document hash")
		return
	}
	if err := library.LockSyncBook(r.Context(), tx, bookID); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to lock book")
		return
	}

	// Read the current edition under the same lock as EPUB replacement.
	var book model.Book
	var path string
	err = tx.QueryRow(r.Context(), `SELECT b.id, b.title, b.authors_text, b.metadata_rev, COALESCE(f.file_path, '')
		FROM books b LEFT JOIN book_files f ON f.book_id=b.id AND f.variant='standard'
		WHERE b.id=$1`, bookID).Scan(&book.ID, &book.Title, &book.AuthorsText, &book.MetadataRev, &path)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "book not found")
		return
	}
	if err != nil {
		s.log.Error("load book for kosync link", "book_id", bookID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load book")
		return
	}

	selQ, selArgs, err := bqb.New(
		`SELECT percentage, progress_locator, device, device_id, position_json, updated_at, document_hash,
		        title_hint, authors_hint
		 FROM unlinked_kosync_progress
		 WHERE user_id = ? AND LOWER(document_hash) = LOWER(?)
		 ORDER BY updated_at DESC LIMIT 1 FOR UPDATE`,
		user.ID, hash,
	).ToPgsql()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to build unlinked lookup query")
		return
	}

	var unlinked unlinkedKOSyncItem
	var unlinkedPosJSON []byte
	err = tx.QueryRow(r.Context(), selQ, selArgs...).Scan(
		&unlinked.Percentage,
		&unlinked.ProgressLocator,
		&unlinked.Device,
		&unlinked.DeviceID,
		&unlinkedPosJSON,
		&unlinked.UpdatedAt,
		&hash,
		&unlinked.TitleHint,
		&unlinked.AuthorsHint,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "unlinked progress entry not found")
			return
		}
		s.log.Error("load unlinked kosync progress", "hash", hash, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load unlinked progress")
		return
	}

	hashQ, hashArgs, err := bqb.New(
		`INSERT INTO book_hashes (kosync_hash, book_id, kind, variant, metadata_rev)
		 SELECT LOWER(?), ?, ?, ?, 0
		 WHERE NOT EXISTS (SELECT FROM book_hashes WHERE LOWER(kosync_hash) = LOWER(?))
		 ON CONFLICT (kosync_hash) DO NOTHING`,
		hash, book.ID, model.HashKindPartialMD5, model.VariantStandard, hash,
	).ToPgsql()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to build book_hashes insert query")
		return
	}
	if _, err := tx.Exec(r.Context(), hashQ, hashArgs...); err != nil {
		s.log.Error("insert linked kosync hash", "hash", hash, "book_id", book.ID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to link document hash")
		return
	}

	// ON CONFLICT can wait for another transaction. Verify ownership in a
	// fresh snapshot, including legacy hashes stored with different casing.
	// Revision zero denotes raw uploads and manual aliases, not a known old revision.
	var ownsHash, differentRevision bool
	err = tx.QueryRow(r.Context(), `SELECT COALESCE(bool_and(book_id = $1), false),
		COALESCE(bool_or(metadata_rev > 0 AND metadata_rev <> $3), false)
		FROM book_hashes WHERE LOWER(kosync_hash) = LOWER($2)`,
		book.ID, hash, book.MetadataRev).Scan(&ownsHash, &differentRevision)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to verify document hash")
		return
	}
	if !ownsHash {
		writeError(w, http.StatusConflict, "document hash already belongs to another book")
		return
	}

	// Migrate progress into reading_progress if missing or ahead of existing progress.
	exQ, exArgs, err := bqb.New(
		`SELECT percentage FROM reading_progress WHERE user_id = ? AND book_id = ? FOR UPDATE`,
		user.ID, book.ID,
	).ToPgsql()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to build reading progress lookup")
		return
	}
	var existingPct float64
	exErr := tx.QueryRow(r.Context(), exQ, exArgs...).Scan(&existingPct)
	shouldMigrate := false
	if errors.Is(exErr, pgx.ErrNoRows) {
		shouldMigrate = true
	} else if exErr != nil {
		s.log.Error("check existing reading progress for kosync link", "book_id", book.ID, "error", exErr)
		writeError(w, http.StatusInternalServerError, "failed to check reading progress")
		return
	} else if unlinked.Percentage > existingPct {
		shouldMigrate = true
	}

	if shouldMigrate {
		// An explicit link chooses the book, not necessarily a compatible layout.
		if differentRevision || unlinked.positionConflicts(&book, path, unlinkedPosJSON) {
			unlinked.ProgressLocator = ""
			unlinkedPosJSON = nil
		}
		status := model.ProgressStatusUnread
		var startedAt, finishedAt *time.Time
		switch {
		case unlinked.Percentage >= 0.95:
			status = model.ProgressStatusFinished
			t := unlinked.UpdatedAt
			startedAt = &t
			finishedAt = &t
		case unlinked.Percentage > 0.01:
			status = model.ProgressStatusReading
			t := unlinked.UpdatedAt
			startedAt = &t
		}

		var nullablePosJSON any
		if len(unlinkedPosJSON) > 0 {
			nullablePosJSON = unlinkedPosJSON
		}

		upQ, upArgs, err := bqb.New(
			`INSERT INTO reading_progress (
				user_id, book_id, percentage, progress_locator, device, device_id,
				status, started_at, finished_at, position_json, updated_at
			 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT (user_id, book_id) DO UPDATE SET
				percentage = EXCLUDED.percentage,
				progress_locator = EXCLUDED.progress_locator,
				device = EXCLUDED.device,
				device_id = EXCLUDED.device_id,
				status = EXCLUDED.status,
				started_at = COALESCE(reading_progress.started_at, EXCLUDED.started_at),
				finished_at = COALESCE(reading_progress.finished_at, EXCLUDED.finished_at),
				position_json = EXCLUDED.position_json,
				spine_index = NULL, char_offset = NULL, true_percentage = NULL,
				chapter_title = '', context_snippet = '',
				updated_at = EXCLUDED.updated_at`,
			user.ID, book.ID, unlinked.Percentage, unlinked.ProgressLocator,
			unlinked.Device, unlinked.DeviceID, status, startedAt, finishedAt, nullablePosJSON, unlinked.UpdatedAt,
		).ToPgsql()
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to build progress migration query")
			return
		}
		if _, err := tx.Exec(r.Context(), upQ, upArgs...); err != nil {
			s.log.Error("migrate unlinked kosync progress", "book_id", book.ID, "error", err)
			writeError(w, http.StatusInternalServerError, "failed to migrate reading progress")
			return
		}
	}

	// The destination book's cursor may already be ahead of the sideloaded rows.
	backfillQueries := []string{
		`UPDATE annotations SET book_id = ?, revision = nextval('sync_revision_seq'), updated_at = NOW()
		 WHERE user_id = ? AND LOWER(document_hash) = LOWER(?) AND book_id IS NULL`,
		`UPDATE bookmarks SET book_id = ?, revision = nextval('sync_revision_seq'), updated_at = NOW()
		 WHERE user_id = ? AND LOWER(document_hash) = LOWER(?) AND book_id IS NULL`,
		`UPDATE reading_sessions SET book_id = ? WHERE user_id = ? AND LOWER(document_hash) = LOWER(?) AND book_id IS NULL`,
		`UPDATE koreader_page_stats SET book_id = ? WHERE user_id = ? AND document_hash = LOWER(?) AND book_id IS NULL`,
		`UPDATE stats_counter_snapshots SET book_id = ?
		 WHERE user_id = ? AND LOWER(document_hash) = LOWER(?) AND book_id IS NULL`,
		`UPDATE stats_counter_days SET book_id = ?
		 WHERE user_id = ? AND LOWER(document_hash) = LOWER(?) AND book_id IS NULL`,
	}
	for _, stmt := range backfillQueries {
		bfQ, bfArgs, qErr := bqb.New(stmt, book.ID, user.ID, hash).ToPgsql()
		if qErr != nil {
			writeError(w, http.StatusInternalServerError, "failed to build sync backfill query")
			return
		}
		if _, execErr := tx.Exec(r.Context(), bfQ, bfArgs...); execErr != nil {
			s.log.Error("backfill book_id for linked kosync hash", "hash", hash, "book_id", book.ID, "error", execErr)
			writeError(w, http.StatusInternalServerError, "failed to backfill linked sync data")
			return
		}
	}

	delQ, delArgs, err := bqb.New(
		`DELETE FROM unlinked_kosync_progress WHERE user_id = ? AND document_hash = ?`,
		user.ID, hash,
	).ToPgsql()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to build delete unlinked query")
		return
	}
	if _, err := tx.Exec(r.Context(), delQ, delArgs...); err != nil {
		s.log.Error("delete linked kosync row", "hash", hash, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to remove unlinked entry")
		return
	}

	if err := library.ReanchorLinkedAnnotations(r.Context(), tx, user.ID, book.ID); err != nil {
		s.log.Warn("reanchor annotations after kosync link failed", "book_id", book.ID, "error", err)
	}

	if err := tx.Commit(r.Context()); err != nil {
		s.log.Error("commit link unlinked kosync tx", "hash", hash, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to commit link")
		return
	}

	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleDeleteUnlinkedKOSync(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	hash := strings.TrimSpace(chi.URLParam(r, "hash"))
	if hash == "" {
		writeError(w, http.StatusBadRequest, "document hash is required")
		return
	}

	q, args, err := bqb.New(
		`DELETE FROM unlinked_kosync_progress WHERE user_id = ? AND document_hash = ?`,
		user.ID, hash,
	).ToPgsql()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to build delete unlinked query")
		return
	}

	tag, err := s.pool.Exec(r.Context(), q, args...)
	if err != nil {
		s.log.Error("delete unlinked kosync progress", "user_id", user.ID, "hash", hash, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to delete unlinked progress")
		return
	}
	if tag.RowsAffected() == 0 {
		writeError(w, http.StatusNotFound, "unlinked progress entry not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
