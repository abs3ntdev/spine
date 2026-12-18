//go:build integration

package integration_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/abs3ntdev/spine/internal/api"
	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/crypto"
	"github.com/abs3ntdev/spine/internal/epub"
	"github.com/abs3ntdev/spine/internal/hardcover"
	"github.com/abs3ntdev/spine/internal/kosync"
	"github.com/abs3ntdev/spine/internal/library"
	"github.com/abs3ntdev/spine/internal/model"
)

func TestRefreshSeriesOnly(t *testing.T) {
	s := newStorageFixture(t)
	ctx := t.Context()
	const password = "reader-secret"
	a := auth.NewService(s.pool, crypto.NewBox("series-refresh-test-key"), s.cfg.Auth, nil)
	user, err := a.CreateUser(ctx, auth.CreateUserParams{Username: "reader", Password: password})
	require.NoError(t, err)
	session, _, err := a.CreateSession(ctx, user.ID)
	require.NoError(t, err)

	book, err := s.ImportEPUB(ctx, library.ImportParams{
		SourcePath: storageEPUB(t, 1), Title: "A Little Hatred", Description: "Local notes",
		HardcoverID: new(int64(42)), HardcoverEditionID: new(int64(43)),
		SeriesName: new("First Law World"), SeriesIndex: new(8.0),
	})
	require.NoError(t, err)
	id := book.Book.ID
	_, err = s.EnsurePiccoVariant(ctx, id)
	require.NoError(t, err)
	_, err = s.SetManualProgress(ctx, user.ID, id, 0.42, model.ProgressStatusReading)
	require.NoError(t, err)
	before, err := s.UpdateBook(ctx, user.ID, id, library.UpdateBookParams{
		LockedFields: &[]string{"title", "series", "cover"},
	})
	require.NoError(t, err)
	require.Contains(t, before.Book.LockedFields, "series")
	require.Len(t, before.Files, 2)
	oldHashes := []string{epub.FilenameMD5(book.Files[0].FileName)}
	for _, file := range before.Files {
		hash, err := epub.PartialMD5(file.FilePath)
		require.NoError(t, err)
		require.NotContains(t, oldHashes, hash, "fixture must exercise distinct device hashes")
		oldHashes = append(oldHashes, hash)
	}

	// Use a fresh client for each response: Hardcover caches books by ID.
	refresh := func(series string, status int) *httptest.ResponseRecorder {
		t.Helper()
		hc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var query struct{ Variables struct{ ID int } }
			if err := json.NewDecoder(r.Body).Decode(&query); err != nil || query.Variables.ID != 42 {
				t.Errorf("expected linked Hardcover book 42, got %+v (%v)", query, err)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"data":{"books_by_pk":{"id":42,"title":"Remote title","description":"Remote notes",
				"default_ebook_edition_id":99,"featured_book_series_id":2,"book_series":%s}}}`, series)
		}))
		defer hc.Close()
		client := hardcover.NewClient(hc.URL, "test", nil)
		router := api.NewServer(api.ServerParams{
			Config: s.cfg, Pool: s.pool, Auth: a, Library: library.NewService(s.pool, s.cfg, client, nil),
		}).Router()
		body := strings.NewReader(`{"refresh_series_only":true}`)
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/books/"+id.String(), body)
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: session})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, status, rec.Code, rec.Body.String())
		return rec
	}

	refresh(`[]`, http.StatusUnprocessableEntity)
	unchanged, err := s.GetBookDetail(ctx, user.ID, id)
	require.NoError(t, err)
	require.Equal(t, before, unchanged)

	resp := refresh(`[
		{"id":1,"position":8,"series":{"id":6014,"name":"First Law World"}},
		{"id":2,"position":1,"series":{"id":2839,"name":"The Age of Madness"}}
	]`, http.StatusOK)
	// Compare persisted timestamps directly: JSON loses the database's time zone location.
	got, err := s.GetBookDetail(ctx, user.ID, id)
	require.NoError(t, err)
	payload, err := json.Marshal(got)
	require.NoError(t, err)
	require.JSONEq(t, string(payload), resp.Body.String())
	want := before.Book
	want.Series = []model.SeriesMembership{
		{Name: "The Age of Madness", Position: new(1.0), HardcoverID: new(int64(2839)), Primary: true},
		{Name: "First Law World", Position: new(8.0), HardcoverID: new(int64(6014))},
	}
	want.SeriesName, want.SeriesIndex = new("The Age of Madness"), new(1.0)
	want.LockedFields = []string{"title", "cover"}
	want.MetadataRev++
	want.UpdatedAt = got.Book.UpdatedAt
	require.Equal(t, want, got.Book)
	require.Equal(t, before.ReadingProgress, got.ReadingProgress)

	want.Series[0].Identifier = "urn:hardcover:series:2839"
	want.Series[1].Identifier = "urn:hardcover:series:6014"
	for _, variant := range []string{model.VariantStandard, model.VariantPicco} {
		file, err := s.GetBookFile(ctx, id, variant)
		require.NoError(t, err)
		meta, err := epub.ParseMetadata(file.FilePath)
		require.NoError(t, err)
		require.Equal(t, want.Series, meta.Series, variant)
	}

	sync := kosync.NewHandler(s.pool, a, nil, nil).Routes()
	for _, hash := range oldHashes {
		req := httptest.NewRequest(http.MethodGet, "/syncs/progress/"+hash, nil)
		req.Header.Set("x-auth-user", user.Username)
		req.Header.Set("x-auth-key", auth.MD5Hex(password))
		rec := httptest.NewRecorder()
		sync.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
		var progress struct{ Percentage float64 }
		decodeJSON(t, rec.Body, &progress)
		require.Equal(t, 0.42, progress.Percentage, hash)
	}
}
