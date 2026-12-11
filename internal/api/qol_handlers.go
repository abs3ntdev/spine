package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/nullism/bqb"

	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/hardcover"
	"github.com/abs3ntdev/spine/internal/library"
	"github.com/abs3ntdev/spine/internal/model"
)

const (
	defaultSyncEventsLimit = 25
	maxSyncEventsLimit     = 100
	maxBulkBookIDs         = 200

	bulkActionAddToShelf      = "add_to_shelf"
	bulkActionRemoveFromShelf = "remove_from_shelf"
	bulkActionSetStatus       = "set_status"
	bulkActionDelete          = "delete"

	errHardcoverTokenRequiredForSeries = "Hardcover API token is required to check missing series books. Add your token in Settings."
)

// --- 1. GET /api/v1/sync/events ---

type syncEventItem struct {
	ID              int64      `json:"id"`
	BookID          *uuid.UUID `json:"book_id"`
	BookTitle       string     `json:"book_title"`
	DocumentHash    string     `json:"document_hash"`
	Device          string     `json:"device"`
	DeviceID        string     `json:"device_id"`
	Percentage      float64    `json:"percentage"`
	ProgressLocator string     `json:"progress_locator"`
	Accepted        bool       `json:"accepted"`
	RejectReason    string     `json:"reject_reason"`
	CreatedAt       time.Time  `json:"created_at"`
}

func parseSyncEventsParams(r *http.Request) (bookID *uuid.UUID, limit int, errMsg string) {
	q := r.URL.Query()
	if rawBookID := strings.TrimSpace(q.Get("book_id")); rawBookID != "" {
		parsed, err := uuid.Parse(rawBookID)
		if err != nil {
			return nil, 0, "invalid book_id"
		}
		bookID = &parsed
	}

	limit = defaultSyncEventsLimit
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		if v, err := strconv.Atoi(rawLimit); err == nil {
			limit = v
		}
	}
	if limit < 1 {
		limit = 1
	}
	if limit > maxSyncEventsLimit {
		limit = maxSyncEventsLimit
	}
	return bookID, limit, ""
}

func (s *Server) handleListSyncEvents(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	bookID, limit, errMsg := parseSyncEventsParams(r)
	if errMsg != "" {
		writeError(w, http.StatusBadRequest, errMsg)
		return
	}

	qb := bqb.New(
		`SELECT pe.id, pe.book_id, COALESCE(b.title, '') AS book_title,
		        pe.document_hash, pe.device, pe.device_id,
		        pe.percentage, pe.progress_locator, pe.accepted, pe.reject_reason, pe.created_at
		 FROM progress_events pe
		 LEFT JOIN books b ON b.id = pe.book_id
		 WHERE pe.user_id = ?`,
		user.ID,
	)
	if bookID != nil {
		qb.Space(`AND pe.book_id = ?`, *bookID)
	}
	qb.Space(`ORDER BY pe.created_at DESC LIMIT ?`, limit)

	sqlStr, args, err := qb.ToPgsql()
	if err != nil {
		s.log.Error("build sync events query", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load sync events")
		return
	}

	rows, err := s.pool.Query(r.Context(), sqlStr, args...)
	if err != nil {
		s.log.Error("query sync events", "user_id", user.ID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load sync events")
		return
	}
	defer rows.Close()

	events := make([]syncEventItem, 0)
	for rows.Next() {
		var ev syncEventItem
		if err := rows.Scan(
			&ev.ID,
			&ev.BookID,
			&ev.BookTitle,
			&ev.DocumentHash,
			&ev.Device,
			&ev.DeviceID,
			&ev.Percentage,
			&ev.ProgressLocator,
			&ev.Accepted,
			&ev.RejectReason,
			&ev.CreatedAt,
		); err != nil {
			s.log.Error("scan sync event", "user_id", user.ID, "error", err)
			writeError(w, http.StatusInternalServerError, "failed to scan sync events")
			return
		}
		events = append(events, ev)
	}
	if err := rows.Err(); err != nil {
		s.log.Error("iterate sync events", "user_id", user.ID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to read sync events")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

// --- 2. POST /api/v1/books/bulk ---

type bulkBooksRequest struct {
	BookIDs []string `json:"book_ids"`
	Action  string   `json:"action"`
	ShelfID string   `json:"shelf_id"`
	Status  string   `json:"status"`
}

type parsedBulkBooksRequest struct {
	BookIDs []uuid.UUID
	Action  string
	ShelfID uuid.UUID
	Status  string
}

func parseBulkBooksRequest(req bulkBooksRequest) (*parsedBulkBooksRequest, error) {
	if len(req.BookIDs) == 0 {
		return nil, errors.New("book_ids must contain at least 1 book ID")
	}
	if len(req.BookIDs) > maxBulkBookIDs {
		return nil, fmt.Errorf("book_ids cannot exceed %d items", maxBulkBookIDs)
	}

	seen := make(map[uuid.UUID]struct{}, len(req.BookIDs))
	bookIDs := make([]uuid.UUID, 0, len(req.BookIDs))
	for _, raw := range req.BookIDs {
		id, err := uuid.Parse(strings.TrimSpace(raw))
		if err != nil {
			return nil, fmt.Errorf("invalid book_id %q", raw)
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		bookIDs = append(bookIDs, id)
	}

	action := strings.TrimSpace(req.Action)
	out := &parsedBulkBooksRequest{
		BookIDs: bookIDs,
		Action:  action,
	}

	switch action {
	case bulkActionAddToShelf, bulkActionRemoveFromShelf:
		rawShelf := strings.TrimSpace(req.ShelfID)
		if rawShelf == "" {
			return nil, errors.New("shelf_id is required for shelf bulk actions")
		}
		shelfID, err := uuid.Parse(rawShelf)
		if err != nil {
			return nil, errors.New("invalid shelf_id")
		}
		out.ShelfID = shelfID
	case bulkActionSetStatus:
		status := strings.TrimSpace(req.Status)
		switch status {
		case model.ProgressStatusUnread, model.ProgressStatusReading, model.ProgressStatusFinished:
			out.Status = status
		default:
			return nil, errors.New("status must be one of unread, reading, or finished")
		}
	case bulkActionDelete:
		// No extra fields required.
	default:
		return nil, errors.New("invalid action: must be add_to_shelf, remove_from_shelf, set_status, or delete")
	}

	return out, nil
}

func (s *Server) handleBulkBooks(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	var rawReq bulkBooksRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20))
	if err := dec.Decode(&rawReq); err != nil {
		if errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "request body is required")
			return
		}
		writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid JSON: %v", err))
		return
	}

	parsed, err := parseBulkBooksRequest(rawReq)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	var affected int
	switch parsed.Action {
	case bulkActionAddToShelf:
		for _, bookID := range parsed.BookIDs {
			if err := s.library.AddBookToShelf(r.Context(), user.ID, parsed.ShelfID, bookID); err != nil {
				switch {
				case errors.Is(err, library.ErrForbidden):
					writeError(w, http.StatusForbidden, "forbidden")
					return
				case errors.Is(err, library.ErrShelfNotFound):
					writeError(w, http.StatusNotFound, "shelf not found")
					return
				case errors.Is(err, library.ErrBookNotFound):
					continue
				default:
					s.log.Error("bulk add book to shelf", "shelf_id", parsed.ShelfID, "book_id", bookID, "error", err)
					writeError(w, http.StatusInternalServerError, "failed to add books to shelf")
					return
				}
			}
			affected++
		}

	case bulkActionRemoveFromShelf:
		for _, bookID := range parsed.BookIDs {
			if err := s.library.RemoveBookFromShelf(r.Context(), user.ID, parsed.ShelfID, bookID); err != nil {
				switch {
				case errors.Is(err, library.ErrForbidden):
					writeError(w, http.StatusForbidden, "forbidden")
					return
				case errors.Is(err, library.ErrShelfNotFound):
					writeError(w, http.StatusNotFound, "shelf not found")
					return
				default:
					s.log.Error("bulk remove book from shelf", "shelf_id", parsed.ShelfID, "book_id", bookID, "error", err)
					writeError(w, http.StatusInternalServerError, "failed to remove books from shelf")
					return
				}
			}
			affected++
		}

	case bulkActionSetStatus:
		var stmt string
		switch parsed.Status {
		case model.ProgressStatusFinished:
			stmt = `INSERT INTO reading_progress (
			            user_id, book_id, percentage, progress_locator, device, device_id,
			            status, started_at, finished_at, updated_at
			        )
			        SELECT ?, b.id, 1.0, '', 'Spine Web', 'web', 'finished', NOW(), NOW(), NOW()
			        FROM books b
			        WHERE b.id = ANY(?)
			        ON CONFLICT (user_id, book_id) DO UPDATE SET
			            percentage = 1.0,
			            status = 'finished',
			            started_at = COALESCE(reading_progress.started_at, NOW()),
			            finished_at = COALESCE(reading_progress.finished_at, NOW()),
			            updated_at = NOW()`
		case model.ProgressStatusUnread:
			stmt = `INSERT INTO reading_progress (
			            user_id, book_id, percentage, progress_locator, device, device_id,
			            status, started_at, finished_at, updated_at
			        )
			        SELECT ?, b.id, 0, '', 'Spine Web', 'web', 'unread', NULL, NULL, NOW()
			        FROM books b
			        WHERE b.id = ANY(?)
			        ON CONFLICT (user_id, book_id) DO UPDATE SET
			            percentage = 0,
			            status = 'unread',
			            started_at = NULL,
			            finished_at = NULL,
			            updated_at = NOW()`
		case model.ProgressStatusReading:
			stmt = `INSERT INTO reading_progress (
			            user_id, book_id, percentage, progress_locator, device, device_id,
			            status, started_at, finished_at, updated_at
			        )
			        SELECT ?, b.id, 0, '', 'Spine Web', 'web', 'reading', NOW(), NULL, NOW()
			        FROM books b
			        WHERE b.id = ANY(?)
			        ON CONFLICT (user_id, book_id) DO UPDATE SET
			            percentage = CASE WHEN reading_progress.percentage > 0 THEN reading_progress.percentage ELSE 0 END,
			            status = 'reading',
			            started_at = COALESCE(reading_progress.started_at, NOW()),
			            finished_at = NULL,
			            updated_at = NOW()`
		}

		sqlStr, args, err := bqb.New(stmt, user.ID, parsed.BookIDs).ToPgsql()
		if err != nil {
			s.log.Error("build bulk set status query", "error", err)
			writeError(w, http.StatusInternalServerError, "failed to update reading status")
			return
		}
		tag, err := s.pool.Exec(r.Context(), sqlStr, args...)
		if err != nil {
			s.log.Error("bulk set status", "user_id", user.ID, "status", parsed.Status, "error", err)
			writeError(w, http.StatusInternalServerError, "failed to update reading status")
			return
		}
		affected = int(tag.RowsAffected())

	case bulkActionDelete:
		for _, bookID := range parsed.BookIDs {
			if err := s.library.DeleteBook(r.Context(), bookID); err != nil {
				if errors.Is(err, library.ErrBookNotFound) {
					continue
				}
				s.log.Error("bulk delete book", "book_id", bookID, "error", err)
				writeError(w, http.StatusInternalServerError, "failed to delete books")
				return
			}
			affected++
		}
	}

	writeJSON(w, http.StatusOK, map[string]int{"affected": affected})
}

// --- 3. GET /api/v1/series/missing ---

type seriesMissingResponse struct {
	SeriesName        string                      `json:"series_name"`
	HardcoverSeriesID int64                       `json:"hardcover_series_id"`
	TotalInSeries     int                         `json:"total_in_series"`
	OwnedCount        int                         `json:"owned_count"`
	Missing           []hardcover.SeriesBookEntry `json:"missing"`
}

func normalizeBookTitle(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	lastSpace := true
	for _, r := range s {
		switch {
		case r == '\'' || r == '\u2019' || r == '\u2018' || r == '`':
			continue
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
			lastSpace = false
		default:
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
		}
	}
	return strings.TrimSpace(b.String())
}

func computeSeriesMissing(
	seriesInfo *hardcover.SeriesInfo,
	fallbackName string,
	ownedByHCID map[int64]struct{},
	ownedByNormTitle map[string]struct{},
) seriesMissingResponse {
	seriesName := strings.TrimSpace(fallbackName)
	var seriesID int64
	missing := make([]hardcover.SeriesBookEntry, 0)
	ownedCount := 0
	totalInSeries := 0

	if seriesInfo != nil {
		if trimmed := strings.TrimSpace(seriesInfo.Name); trimmed != "" {
			seriesName = trimmed
		}
		seriesID = seriesInfo.ID
		totalInSeries = len(seriesInfo.Books)
		for _, entry := range seriesInfo.Books {
			owned := false
			if entry.HardcoverID > 0 {
				if _, ok := ownedByHCID[entry.HardcoverID]; ok {
					owned = true
				}
			}
			if !owned {
				if norm := normalizeBookTitle(entry.Title); norm != "" {
					if _, ok := ownedByNormTitle[norm]; ok {
						owned = true
					}
				}
			}
			if owned {
				ownedCount++
				continue
			}
			if entry.Authors == nil {
				entry.Authors = []string{}
			}
			missing = append(missing, entry)
		}
	}

	return seriesMissingResponse{
		SeriesName:        seriesName,
		HardcoverSeriesID: seriesID,
		TotalInSeries:     totalInSeries,
		OwnedCount:        ownedCount,
		Missing:           missing,
	}
}

func (s *Server) handleGetSeriesMissing(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		writeError(w, http.StatusBadRequest, "series name is required")
		return
	}

	token := s.resolveHardcoverToken(user)
	if s.hardcover == nil || !s.hardcover.HasToken(token) {
		writeError(w, http.StatusBadRequest, errHardcoverTokenRequiredForSeries)
		return
	}

	rows, err := s.pool.Query(
		r.Context(),
		`SELECT hardcover_id, title, series_name FROM books ORDER BY series_index ASC NULLS LAST, id ASC`,
	)
	if err != nil {
		s.log.Error("query owned books for series missing", "series_name", name, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load library books")
		return
	}
	defer rows.Close()

	ownedByHCID := make(map[int64]struct{})
	ownedByNormTitle := make(map[string]struct{})
	var matchedBookHCID int64

	for rows.Next() {
		var (
			hcID       *int64
			title      string
			seriesName *string
		)
		if err := rows.Scan(&hcID, &title, &seriesName); err != nil {
			s.log.Error("scan owned book for series missing", "error", err)
			writeError(w, http.StatusInternalServerError, "failed to scan library books")
			return
		}
		if hcID != nil && *hcID > 0 {
			ownedByHCID[*hcID] = struct{}{}
			if matchedBookHCID == 0 && seriesName != nil && strings.EqualFold(strings.TrimSpace(*seriesName), name) {
				matchedBookHCID = *hcID
			}
		}
		if norm := normalizeBookTitle(title); norm != "" {
			ownedByNormTitle[norm] = struct{}{}
		}
	}
	if err := rows.Err(); err != nil {
		s.log.Error("iterate owned books for series missing", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to read library books")
		return
	}

	var seriesInfo *hardcover.SeriesInfo
	if matchedBookHCID > 0 {
		info, lookupErr := s.hardcover.GetSeriesByBookID(r.Context(), token, matchedBookHCID, name)
		if lookupErr != nil {
			if errors.Is(lookupErr, hardcover.ErrMissingToken) {
				writeError(w, http.StatusBadRequest, errHardcoverTokenRequiredForSeries)
				return
			}
			if !errors.Is(lookupErr, hardcover.ErrSeriesNotFound) {
				s.log.Warn("hardcover series lookup by book id failed; falling back to name",
					"hardcover_book_id", matchedBookHCID, "series_name", name, "error", lookupErr)
			}
		} else {
			seriesInfo = info
		}
	}

	if seriesInfo == nil {
		info, lookupErr := s.hardcover.GetSeriesByName(r.Context(), token, name)
		if lookupErr != nil {
			if errors.Is(lookupErr, hardcover.ErrMissingToken) {
				writeError(w, http.StatusBadRequest, errHardcoverTokenRequiredForSeries)
				return
			}
			if errors.Is(lookupErr, hardcover.ErrSeriesNotFound) {
				writeError(w, http.StatusNotFound, "series not found on Hardcover")
				return
			}
			s.log.Warn("hardcover series lookup by name failed", "series_name", name, "error", lookupErr)
			writeError(w, http.StatusBadGateway, fmt.Sprintf("Hardcover series lookup failed: %v", lookupErr))
			return
		}
		seriesInfo = info
	}

	writeJSON(w, http.StatusOK, computeSeriesMissing(seriesInfo, name, ownedByHCID, ownedByNormTitle))
}
