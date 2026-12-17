//go:build integration

package integration_test

import (
	"bytes"
	"encoding/xml"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"

	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/crypto"
	"github.com/abs3ntdev/spine/internal/library"
	"github.com/abs3ntdev/spine/internal/opds"
)

const catalogURL = "https://books.example/opds"

type catalogReader struct {
	router http.Handler
	prefix string
	basic  string
}

func (c catalogReader) get(t *testing.T, href string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, href, nil)
	if c.basic != "" {
		req.SetBasicAuth(c.basic, "personal-test-password")
	}
	rec := httptest.NewRecorder()
	c.router.ServeHTTP(rec, req)
	return rec
}

func (c catalogReader) page(t *testing.T, href string) catalogPage {
	t.Helper()
	rec := c.get(t, href)
	require.Equal(t, http.StatusOK, rec.Code)
	var page catalogPage
	require.NoError(t, xml.Unmarshal(rec.Body.Bytes(), &page))
	return page
}

func catalogLink(t *testing.T, links []atomLink, rel string) atomLink {
	t.Helper()
	for _, link := range links {
		if link.Rel == rel {
			return link
		}
	}
	t.Fatalf("missing %s link", rel)
	return atomLink{}
}

func TestOPDSPersonal(t *testing.T) {
	s := newStorageFixture(t)
	ctx := t.Context()
	a := auth.NewService(s.pool, crypto.NewBox("opds-integration-test-secret-key"), s.cfg.Auth, nil)
	alice, err := a.CreateUser(ctx, auth.CreateUserParams{Username: "alice", Password: "personal-test-password"})
	require.NoError(t, err)
	bob, err := a.CreateUser(ctx, auth.CreateUserParams{Username: "bob", Password: "personal-test-password"})
	require.NoError(t, err)
	router := chi.NewRouter()
	router.Mount("/opds", opds.NewHandler(s.cfg, a, s.Service, nil).Routes())
	standard := catalogReader{router: router, prefix: catalogURL + "/t/" + alice.OPDSToken}
	picco := catalogReader{router: router, prefix: standard.prefix + "/picco"}
	basic := catalogReader{router: router, prefix: catalogURL, basic: alice.Username}
	other := catalogReader{router: router, prefix: catalogURL + "/t/" + bob.OPDSToken}
	anonymous := catalogReader{router: router, prefix: catalogURL}

	// Alice has two finished volumes of A, a gap, then an explicitly unread
	// novella. B is in progress for Alice, but ready for Bob to start B2.
	_, err = s.pool.Exec(ctx, `INSERT INTO books (title, sort_title, series_name, series_index)
		SELECT title, title, series, n FROM (VALUES
			('A1','A',1), ('A2','A',2), ('A4.5','A',4.5), ('A5','A',5),
			('B1','B',1), ('B2','B',2), ('B3','B',3),
			('C1','C',1), ('C2','C',2), ('C2 reissue','C',2), ('C3','C',3), ('Solo',NULL,NULL)
		) AS volumes(title, series, n)`)
	require.NoError(t, err)
	_, err = s.pool.Exec(ctx, `INSERT INTO reading_progress (user_id, book_id, status, finished_at, updated_at)
		SELECT $1, id, status, finished::date, updated::date FROM books JOIN (VALUES
			('A1','finished','2025-01-01','2025-03-01'), ('A2','finished','2025-01-03','2025-01-03'),
			('A4.5','unread',NULL,'2025-01-03'), ('B1','finished','2025-01-02','2025-01-02'),
			('B2','reading',NULL,'2025-01-05'), ('C1','finished',NULL,'2025-01-04'),
			('Solo','reading',NULL,'2025-01-06')
		) AS history(title, status, finished, updated) USING (title)`, alice.ID)
	require.NoError(t, err)
	_, err = s.pool.Exec(ctx, `INSERT INTO reading_progress (user_id, book_id, status)
		SELECT $1, id, CASE WHEN title = 'B1' THEN 'finished' ELSE 'reading' END
		FROM books WHERE title IN ('B1','A4.5')`, bob.ID)
	require.NoError(t, err)

	t.Run("personal navigation and acquisitions", func(t *testing.T) {
		for _, reader := range []catalogReader{standard, picco, basic, other} {
			want := map[string][]string{
				"Continue Reading":  {"Solo", "B2"},
				"Recently Finished": {"C1", "A2", "B1", "A1"},
				"Next in Series":    {"A4.5", "C2"},
			}
			if reader == other {
				want = map[string][]string{
					"Continue Reading": {"A4.5"}, "Recently Finished": {"B1"}, "Next in Series": {"B2"},
				}
			}
			root := reader.page(t, reader.prefix+"/")
			for _, entry := range root.Entries {
				titles, ok := want[entry.Title]
				if !ok {
					continue
				}
				delete(want, entry.Title)
				link := catalogLink(t, entry.Links, "subsection")
				require.Contains(t, link.Type, "kind=acquisition")
				require.True(t, strings.HasPrefix(link.Href, reader.prefix+"/"))
				suffix := strings.TrimPrefix(link.Href, reader.prefix)
				denied := anonymous.get(t, catalogURL+suffix)
				require.Equal(t, http.StatusUnauthorized, denied.Code)
				page := reader.page(t, link.Href+"?user_id="+bob.ID.String())
				require.Equal(t, len(titles), len(page.Entries), entry.Title)
				for i, book := range page.Entries {
					require.Equal(t, titles[i], book.Title, entry.Title)
					download := catalogLink(t, book.Links, "http://opds-spec.org/acquisition")
					require.True(t, strings.HasPrefix(download.Href, reader.prefix+"/books/"))
					require.Equal(t, reader == picco, strings.HasSuffix(download.Href, "?variant=picco"))
				}
				if reader == picco {
					first := reader.page(t, link.Href+"?limit=1")
					require.Equal(t, 1, len(first.Entries))
					require.Equal(t, titles[0], first.Entries[0].Title)
					require.True(t, first.href("next") == link.Href+"?limit=1&page=2")
					second := reader.page(t, first.href("next"))
					require.Equal(t, 1, len(second.Entries))
					require.Equal(t, titles[1], second.Entries[0].Title)
					require.True(t, second.href("prev") == first.href("self"))
					require.Equal(t, len(titles) > 2, second.href("next") != "")
				}
			}
			require.Empty(t, want, "missing personal feeds")
		}
	})

	t.Run("thumbnail is independent of the full cover and refreshed on update", func(t *testing.T) {
		book, err := s.ImportEPUB(ctx, library.ImportParams{SourcePath: storageEPUB(t, 1)})
		require.NoError(t, err)
		update := func(width, height int) []byte {
			t.Helper()
			data := makeColorPNG(t, width, height)
			_, err := s.UpdateCover(ctx, alice.ID, book.Book.ID, data, "image/png")
			require.NoError(t, err)
			return data
		}
		original := update(600, 900)
		page := picco.page(t, picco.prefix+"/search?q=Same+Title")
		require.Equal(t, 1, len(page.Entries))
		links := page.Entries[0].Links
		full := catalogLink(t, links, "http://opds-spec.org/image")
		thumb := catalogLink(t, links, "http://opds-spec.org/image/thumbnail")
		require.True(t, full.Href != thumb.Href, "thumbnail reuses full cover")
		require.True(t, strings.HasPrefix(thumb.Href, picco.prefix+"/books/"))
		require.Equal(t, "image/png", full.Type)
		require.Equal(t, "image/jpeg", thumb.Type)
		cover := picco.get(t, full.Href)
		require.Equal(t, full.Type, cover.Header().Get("Content-Type"))
		require.True(t, bytes.Equal(original, cover.Body.Bytes()))
		load := func() []byte {
			t.Helper()
			resp := picco.get(t, thumb.Href)
			require.Equal(t, http.StatusOK, resp.Code)
			require.Equal(t, thumb.Type, resp.Header().Get("Content-Type"))
			require.Contains(t, resp.Header().Get("Cache-Control"), "private")
			require.Less(t, resp.Body.Len(), len(original)/5)
			return resp.Body.Bytes()
		}
		first := load()
		img, err := jpeg.Decode(bytes.NewReader(first))
		require.NoError(t, err)
		require.LessOrEqual(t, img.Bounds().Dy(), 256)
		require.InDelta(t, 2.0/3, float64(img.Bounds().Dx())/float64(img.Bounds().Dy()), 0.01)
		require.True(t, bytes.Equal(first, load()))
		path := strings.TrimPrefix(thumb.Href, picco.prefix)
		require.Equal(t, http.StatusUnauthorized, anonymous.get(t, catalogURL+path).Code)
		require.Equal(t, http.StatusUnauthorized, anonymous.get(t, catalogURL+"/t/invalid"+path).Code)
		require.True(t, bytes.Equal(first, basic.get(t, catalogURL+path).Body.Bytes()))
		update(900, 600)
		updated, err := jpeg.Decode(bytes.NewReader(load()))
		require.NoError(t, err)
		require.Greater(t, updated.Bounds().Dx(), updated.Bounds().Dy())

		// A valid but extremely wide image must fail closed, not return the
		// previous thumbnail or fall back to serving the original bytes.
		update(10_000, 1)
		rejected := picco.get(t, thumb.Href)
		require.Equal(t, http.StatusNotFound, rejected.Code)
		require.False(t, strings.Contains(rejected.Body.String(), alice.OPDSToken))
		require.False(t, strings.Contains(rejected.Body.String(), s.cfg.CoversDir))
	})
}
