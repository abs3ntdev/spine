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
	"github.com/abs3ntdev/spine/internal/jobs"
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
		case model.ProgressStatusUnread, model.ProgressStatusReading, model.ProgressStatusFinished, model.ProgressStatusOnHold:
			out.Status = status
		default:
			return nil, errors.New("status must be one of unread, reading, finished, or on_hold")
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
		updated, err := s.library.SetBulkStatus(r.Context(), user.ID, parsed.BookIDs, parsed.Status)
		if err != nil {
			s.log.Error("bulk set status", "user_id", user.ID, "status", parsed.Status, "error", err)
			writeError(w, http.StatusInternalServerError, "failed to update reading status")
			return
		}
		affected = len(updated)
		for _, rp := range updated {
			if rp.HoldOnly {
				continue
			}
			err := jobs.EnqueuePushHardcoverProgress(r.Context(), s.river, user.ID, rp.BookID, rp.Percentage)
			if err != nil {
				s.log.Warn("enqueue push_hardcover_progress failed", "book_id", rp.BookID, "user_id", user.ID, "error", err)
			}
		}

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

	// Filter memberships in the join, not the WHERE clause: every library book
	// still counts as owned, even if it has no series or a different series.
	rows, err := s.pool.Query(
		r.Context(),
		`SELECT b.hardcover_id, b.title, se.book_id IS NOT NULL, se.hardcover_id
		 FROM books b
		 LEFT JOIN book_series_entries se ON se.book_id = b.id AND lower(btrim(se.name)) = lower($1)
		 ORDER BY se.position NULLS LAST, b.id`,
		name,
	)
	if err != nil {
		s.log.Error("query owned books for series missing", "series_name", name, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load library books")
		return
	}
	defer rows.Close()

	ownedByHCID := make(map[int64]struct{})
	ownedByNormTitle := make(map[string]struct{})
	var matchedBookHCID, matchedSeriesHCID int64

	for rows.Next() {
		var (
			hcID, seriesHCID *int64
			title            string
			matchesSeries    bool
		)
		if err := rows.Scan(&hcID, &title, &matchesSeries, &seriesHCID); err != nil {
			s.log.Error("scan owned book for series missing", "error", err)
			writeError(w, http.StatusInternalServerError, "failed to scan library books")
			return
		}
		if seriesHCID != nil && *seriesHCID > 0 {
			if matchedSeriesHCID != 0 && matchedSeriesHCID != *seriesHCID {
				writeError(w, http.StatusConflict, "multiple Hardcover series share this name")
				return
			}
			matchedSeriesHCID = *seriesHCID
		}
		if hcID != nil && *hcID > 0 {
			ownedByHCID[*hcID] = struct{}{}
			if matchesSeries && matchedBookHCID == 0 {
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
	// Only use book and name heuristics for memberships without a series ID.
	if matchedSeriesHCID == 0 && matchedBookHCID > 0 {
		info, lookupErr := s.hardcover.GetSeriesByBookID(
			r.Context(),
			token,
			matchedBookHCID,
			name,
		)
		if lookupErr != nil {
			if errors.Is(lookupErr, hardcover.ErrMissingToken) {
				writeError(w, http.StatusBadRequest, errHardcoverTokenRequiredForSeries)
				return
			}
			if !errors.Is(lookupErr, hardcover.ErrSeriesNotFound) {
				s.log.Warn("hardcover series lookup by book id failed; falling back to name",
					"hardcover_book_id", matchedBookHCID, "series_name", name, "error", lookupErr)
			}
		} else if info != nil && strings.EqualFold(strings.TrimSpace(info.Name), name) {
			seriesInfo = info
		}
	}

	if matchedSeriesHCID > 0 {
		seriesInfo, err = s.hardcover.GetSeriesByID(r.Context(), token, matchedSeriesHCID)
	} else if seriesInfo == nil {
		seriesInfo, err = s.hardcover.GetSeriesByName(r.Context(), token, name)
	}
	if err != nil {
		switch {
		case errors.Is(err, hardcover.ErrMissingToken):
			writeError(w, http.StatusBadRequest, errHardcoverTokenRequiredForSeries)
		case errors.Is(err, hardcover.ErrSeriesNotFound):
			writeError(w, http.StatusNotFound, "series not found on Hardcover")
		default:
			s.log.Warn("hardcover series lookup failed", "series_name", name, "series_id", matchedSeriesHCID, "error", err)
			writeError(w, http.StatusBadGateway, fmt.Sprintf("Hardcover series lookup failed: %v", err))
		}
		return
	}

	writeJSON(w, http.StatusOK, computeSeriesMissing(seriesInfo, name, ownedByHCID, ownedByNormTitle))
}
