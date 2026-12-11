package api

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/hardcover"
	"github.com/abs3ntdev/spine/internal/model"
)

func TestParseSyncEventsParams(t *testing.T) {
	validBookID := uuid.New()

	t.Run("defaults without query params", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/sync/events", nil)
		bookID, limit, errMsg := parseSyncEventsParams(req)
		if errMsg != "" {
			t.Fatalf("unexpected errMsg: %q", errMsg)
		}
		if bookID != nil {
			t.Fatalf("expected nil bookID, got %v", bookID)
		}
		if limit != defaultSyncEventsLimit {
			t.Fatalf("expected default limit %d, got %d", defaultSyncEventsLimit, limit)
		}
	})

	t.Run("valid book_id and clamped limits", func(t *testing.T) {
		cases := []struct {
			rawLimit string
			want     int
		}{
			{"0", 1},
			{"-10", 1},
			{"1", 1},
			{"50", 50},
			{"100", 100},
			{"250", 100},
			{"not-an-int", defaultSyncEventsLimit},
		}
		for _, tc := range cases {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/sync/events?book_id="+validBookID.String()+"&limit="+tc.rawLimit, nil)
			bookID, limit, errMsg := parseSyncEventsParams(req)
			if errMsg != "" {
				t.Fatalf("limit=%q: unexpected errMsg: %q", tc.rawLimit, errMsg)
			}
			if bookID == nil || *bookID != validBookID {
				t.Fatalf("limit=%q: expected bookID %s, got %v", tc.rawLimit, validBookID, bookID)
			}
			if limit != tc.want {
				t.Fatalf("limit=%q: got %d, want %d", tc.rawLimit, limit, tc.want)
			}
		}
	})

	t.Run("invalid book_id rejected with 400", func(t *testing.T) {
		log := slog.New(slog.NewTextHandler(io.Discard, nil))
		srv := NewServer(ServerParams{Config: &config.Config{}, Log: log})

		req := httptest.NewRequest(http.MethodGet, "/api/v1/sync/events?book_id=not-a-uuid", nil)
		req = req.WithContext(auth.ContextWithUser(req.Context(), &model.User{ID: uuid.New(), Username: "alice"}))
		rec := httptest.NewRecorder()

		srv.handleListSyncEvents(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("got status %d, want 400 (body=%s)", rec.Code, rec.Body.String())
		}
	})
}

func TestParseBulkBooksRequest(t *testing.T) {
	id1 := uuid.NewString()
	id2 := uuid.NewString()
	shelfID := uuid.NewString()

	t.Run("deduplicates valid book_ids and validates shelf action", func(t *testing.T) {
		parsed, err := parseBulkBooksRequest(bulkBooksRequest{
			BookIDs: []string{id1, id2, id1},
			Action:  bulkActionAddToShelf,
			ShelfID: shelfID,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(parsed.BookIDs) != 2 {
			t.Fatalf("expected 2 deduplicated book IDs, got %d", len(parsed.BookIDs))
		}
		if parsed.BookIDs[0].String() != id1 || parsed.BookIDs[1].String() != id2 {
			t.Fatalf("unexpected deduplicated order: %+v", parsed.BookIDs)
		}
		if parsed.ShelfID.String() != shelfID {
			t.Fatalf("unexpected shelfID: %s", parsed.ShelfID)
		}
	})

	t.Run("valid set_status and delete actions", func(t *testing.T) {
		for _, status := range []string{model.ProgressStatusUnread, model.ProgressStatusReading, model.ProgressStatusFinished} {
			parsed, err := parseBulkBooksRequest(bulkBooksRequest{
				BookIDs: []string{id1},
				Action:  bulkActionSetStatus,
				Status:  status,
			})
			if err != nil {
				t.Fatalf("status=%q: unexpected error: %v", status, err)
			}
			if parsed.Status != status {
				t.Fatalf("got status %q, want %q", parsed.Status, status)
			}
		}

		parsedDel, err := parseBulkBooksRequest(bulkBooksRequest{
			BookIDs: []string{id1},
			Action:  bulkActionDelete,
		})
		if err != nil {
			t.Fatalf("delete action: unexpected error: %v", err)
		}
		if parsedDel.Action != bulkActionDelete {
			t.Fatalf("got action %q, want delete", parsedDel.Action)
		}
	})

	t.Run("rejects invalid payloads", func(t *testing.T) {
		tooMany := make([]string, maxBulkBookIDs+1)
		for i := range tooMany {
			tooMany[i] = uuid.NewString()
		}

		invalidCases := []struct {
			name string
			req  bulkBooksRequest
		}{
			{"empty book_ids", bulkBooksRequest{BookIDs: []string{}, Action: bulkActionDelete}},
			{"too many book_ids", bulkBooksRequest{BookIDs: tooMany, Action: bulkActionDelete}},
			{"bad uuid in book_ids", bulkBooksRequest{BookIDs: []string{id1, "not-a-uuid"}, Action: bulkActionDelete}},
			{"unknown action", bulkBooksRequest{BookIDs: []string{id1}, Action: "explode"}},
			{"add_to_shelf missing shelf_id", bulkBooksRequest{BookIDs: []string{id1}, Action: bulkActionAddToShelf}},
			{"add_to_shelf invalid shelf_id", bulkBooksRequest{BookIDs: []string{id1}, Action: bulkActionAddToShelf, ShelfID: "bad"}},
			{"remove_from_shelf missing shelf_id", bulkBooksRequest{BookIDs: []string{id1}, Action: bulkActionRemoveFromShelf}},
			{"set_status missing status", bulkBooksRequest{BookIDs: []string{id1}, Action: bulkActionSetStatus}},
			{"set_status invalid status", bulkBooksRequest{BookIDs: []string{id1}, Action: bulkActionSetStatus, Status: "dnf"}},
		}

		for _, tc := range invalidCases {
			t.Run(tc.name, func(t *testing.T) {
				if _, err := parseBulkBooksRequest(tc.req); err == nil {
					t.Fatalf("expected validation error for %s, got nil", tc.name)
				}
			})
		}
	})

	t.Run("handler returns 400 on malformed or invalid body", func(t *testing.T) {
		log := slog.New(slog.NewTextHandler(io.Discard, nil))
		srv := NewServer(ServerParams{Config: &config.Config{}, Log: log})

		for _, body := range []string{"", "{bad json", `{"book_ids":[],"action":"delete"}`, `{"book_ids":["` + id1 + `"],"action":"unknown"}`} {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/books/bulk", strings.NewReader(body))
			req = req.WithContext(auth.ContextWithUser(req.Context(), &model.User{ID: uuid.New(), Username: "alice"}))
			rec := httptest.NewRecorder()
			srv.handleBulkBooks(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("body=%q: got status %d, want 400 (resp=%s)", body, rec.Code, rec.Body.String())
			}
		}
	})
}

func TestSeriesMissingNormalizationAndFiltering(t *testing.T) {
	t.Run("normalizeBookTitle", func(t *testing.T) {
		cases := []struct {
			in   string
			want string
		}{
			{"The Blade Itself", "the blade itself"},
			{"  The   Blade, Itself! ", "the blade itself"},
			{"Ender's Game", "enders game"},
			{"Ender\u2019s Game", "enders game"},
			{"Dune: Messiah", "dune messiah"},
			{"", ""},
			{"---", ""},
		}
		for _, tc := range cases {
			if got := normalizeBookTitle(tc.in); got != tc.want {
				t.Errorf("normalizeBookTitle(%q) = %q, want %q", tc.in, got, tc.want)
			}
		}
	})

	t.Run("computeSeriesMissing filters by hardcover_id and normalized title", func(t *testing.T) {
		pos1, pos2, pos3, pos4 := 1.0, 2.0, 3.0, 4.0
		info := &hardcover.SeriesInfo{
			ID:         1234,
			Name:       "First Law World",
			Slug:       "first-law-world",
			BooksCount: 4,
			Books: []hardcover.SeriesBookEntry{
				{HardcoverID: 101, Position: &pos1, Title: "The Blade Itself", Authors: []string{"Joe Abercrombie"}},
				{HardcoverID: 102, Position: &pos2, Title: "Before They Are Hanged", Authors: []string{"Joe Abercrombie"}},
				{HardcoverID: 103, Position: &pos3, Title: "Last Argument of Kings", Authors: []string{"Joe Abercrombie"}},
				{HardcoverID: 104, Position: &pos4, Title: "Best Served Cold", Authors: []string{"Joe Abercrombie"}},
			},
		}

		ownedByHCID := map[int64]struct{}{101: {}}
		ownedByNormTitle := map[string]struct{}{
			normalizeBookTitle("Before They Are Hanged!"): {},
		}

		res := computeSeriesMissing(info, "first law world", ownedByHCID, ownedByNormTitle)
		if res.SeriesName != "First Law World" || res.HardcoverSeriesID != 1234 {
			t.Fatalf("unexpected series header: %+v", res)
		}
		if res.TotalInSeries != 4 || res.OwnedCount != 2 || len(res.Missing) != 2 {
			t.Fatalf("expected total=4 owned=2 missing=2, got %+v", res)
		}
		if res.Missing[0].HardcoverID != 103 || res.Missing[1].HardcoverID != 104 {
			t.Fatalf("unexpected missing entries: %+v", res.Missing)
		}
	})

	t.Run("missing always serializes as empty JSON array when all owned", func(t *testing.T) {
		info := &hardcover.SeriesInfo{
			ID:   42,
			Name: "Complete Series",
			Books: []hardcover.SeriesBookEntry{
				{HardcoverID: 1, Title: "Book One"},
			},
		}
		res := computeSeriesMissing(info, "Complete Series", map[int64]struct{}{1: {}}, map[string]struct{}{})
		if res.OwnedCount != 1 || len(res.Missing) != 0 {
			t.Fatalf("unexpected result: %+v", res)
		}
		raw, err := json.Marshal(res)
		if err != nil {
			t.Fatalf("marshal response: %v", err)
		}
		if !bytes.Contains(raw, []byte(`"missing":[]`)) {
			t.Fatalf("expected missing to serialize as [], got: %s", string(raw))
		}
	})

	t.Run("handler rejects blank name or missing hardcover token with 400", func(t *testing.T) {
		log := slog.New(slog.NewTextHandler(io.Discard, nil))
		hcClient := hardcover.NewClient("https://example.invalid/graphql", "", log)
		srv := NewServer(ServerParams{
			Config:    &config.Config{},
			Hardcover: hcClient,
			Log:       log,
		})

		// Blank name -> 400
		reqBlank := httptest.NewRequest(http.MethodGet, "/api/v1/series/missing?name=%20%20%20", nil)
		reqBlank = reqBlank.WithContext(auth.ContextWithUser(reqBlank.Context(), &model.User{ID: uuid.New(), Username: "alice"}))
		recBlank := httptest.NewRecorder()
		srv.handleGetSeriesMissing(recBlank, reqBlank)
		if recBlank.Code != http.StatusBadRequest {
			t.Fatalf("blank name: got status %d, want 400 (body=%s)", recBlank.Code, recBlank.Body.String())
		}

		// Missing Hardcover token -> 400 with exact helpful message
		reqNoTok := httptest.NewRequest(http.MethodGet, "/api/v1/series/missing?name=First+Law", nil)
		reqNoTok = reqNoTok.WithContext(auth.ContextWithUser(reqNoTok.Context(), &model.User{ID: uuid.New(), Username: "alice"}))
		recNoTok := httptest.NewRecorder()
		srv.handleGetSeriesMissing(recNoTok, reqNoTok)
		if recNoTok.Code != http.StatusBadRequest {
			t.Fatalf("missing token: got status %d, want 400 (body=%s)", recNoTok.Code, recNoTok.Body.String())
		}
		var errPayload map[string]string
		if err := json.Unmarshal(recNoTok.Body.Bytes(), &errPayload); err != nil {
			t.Fatalf("decode error payload: %v", err)
		}
		if errPayload["error"] != errHardcoverTokenRequiredForSeries {
			t.Fatalf("unexpected error message: got %q, want %q", errPayload["error"], errHardcoverTokenRequiredForSeries)
		}
	})
}
