package kosync

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/abs3ntdev/spine/internal/auth"
)

const maxKOReaderPages = 20_000

var errKOReaderLimit = errors.New("KOReader history exceeds 20,000 page records for this book.")

type koReaderStatsRequest struct {
	Version int `json:"version"`
	Book    struct {
		MD5     string          `json:"md5"`
		Title   json.RawMessage `json:"title"`
		Authors json.RawMessage `json:"authors"`
	} `json:"book"`
	Timezone string          `json:"timezone"`
	Pages    []koReaderPage  `json:"pages"`
	Summary  json.RawMessage `json:"summary"`
}

type koReaderPage struct {
	// Both zero-based pages and zero-duration records are valid in v1.
	Page     *int  `json:"page"`
	Total    int   `json:"total_pages"`
	Start    int64 `json:"start_time"`
	Duration *int  `json:"duration"`
}

type koReaderHistory struct {
	document       string
	title, authors string
	zone           *time.Location
	marked         time.Time
	pages          map[string]koReaderPage
}

func (h *Handler) handleKOReaderStats(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := auth.UserFromContext(ctx)
	if user == nil {
		writeErrorEnvelope(w, http.StatusUnauthorized, CodeUnauthorized, "Unauthorized")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
	var req koReaderStatsRequest
	if _, large := errors.AsType[*http.MaxBytesError](err); large {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"message": "History exceeds 4 MiB."})
		return
	}
	if err != nil || json.Unmarshal(body, &req) != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": "Invalid JSON."})
		return
	}
	history, err := req.history()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": err.Error()})
		return
	}
	var records int
	var completed *uuid.UUID
	err = pgx.BeginFunc(ctx, h.pool, func(tx pgx.Tx) error {
		var storeErr error
		records, completed, storeErr = history.store(ctx, tx, user.ID)
		return storeErr
	})
	if errors.Is(err, errKOReaderLimit) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": err.Error()})
		return
	}
	if err != nil {
		h.log.Error("store KOReader history", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}
	if completed != nil && h.onProgressUpdated != nil {
		h.onProgressUpdated(ctx, user, *completed, 1)
	}
	// The plugin checks accepted against the submitted array, not new or unique records.
	writeJSON(w, http.StatusOK, map[string]any{
		"version": 1, "document": history.document, "accepted": len(req.Pages), "records": records,
	})
}

// The v1 string limits count UTF-16 code units. Metadata may be explicitly null.
func koReaderText(raw json.RawMessage, dest *string, limit int) bool {
	if json.Unmarshal(raw, dest) != nil || strings.ContainsRune(*dest, 0) {
		return false
	}
	for _, r := range *dest {
		limit -= utf16.RuneLen(r)
	}
	return limit >= 0
}

func (req *koReaderStatsRequest) history() (*koReaderHistory, error) {
	doc := req.Book.MD5
	validHash := SessionDocRe.MatchString(doc) && strings.ToLower(doc) == doc
	validCount := len(req.Pages) > 0 && len(req.Pages) <= maxKOReaderPages
	if req.Version != 1 || !validHash || !validCount {
		return nil, errors.New("Send a book and 1–20,000 page records (version 1).")
	}
	h := &koReaderHistory{document: doc, pages: make(map[string]koReaderPage, len(req.Pages))}
	if !koReaderText(req.Book.Title, &h.title, 4096) || !koReaderText(req.Book.Authors, &h.authors, 4096) {
		return nil, errors.New("Invalid book title or authors.")
	}
	// LoadLocation treats empty and Local as server settings, not reader zones.
	if req.Timezone == "" || req.Timezone == "Local" || len(req.Timezone) > 100 {
		return nil, errors.New("Choose a valid time zone.")
	}
	zone, err := time.LoadLocation(req.Timezone)
	if err != nil {
		return nil, errors.New("Choose a valid time zone.")
	}
	h.zone = zone
	if req.Summary != nil {
		var summary struct {
			Status   json.RawMessage `json:"status"`
			Modified string          `json:"modified"`
		}
		var status string
		if json.Unmarshal(req.Summary, &summary) != nil || !isNonNullJSON(summary.Status) {
			return nil, errors.New("Invalid book status.")
		}
		if !koReaderText(summary.Status, &status, 20) {
			return nil, errors.New("Invalid book status.")
		}
		day, err := time.ParseInLocation(time.DateOnly, summary.Modified, zone)
		if err != nil || !strings.HasPrefix(summary.Modified, "20") || day.After(time.Now()) {
			return nil, errors.New("Invalid status date.")
		}
		if status == "complete" {
			h.marked = day
		}
	}
	latest := time.Now().Unix() + 300
	for _, p := range req.Pages {
		validPage := p.Page != nil && *p.Page >= 0 && *p.Page <= p.Total
		validTotal := p.Total >= 1 && p.Total <= 1_000_000
		validTime := p.Start >= 946684800 && p.Start <= latest
		validDuration := p.Duration != nil && *p.Duration >= 0 && *p.Duration <= 86400
		if !validPage || !validTotal || !validTime || !validDuration {
			return nil, errors.New("Invalid page history. Nothing was synced for this book.")
		}
		key := fmt.Sprintf("%d:%d:%d", *p.Page, p.Total, p.Start)
		if old, ok := h.pages[key]; !ok || *p.Duration > *old.Duration {
			h.pages[key] = p
		}
	}
	return h, nil
}
