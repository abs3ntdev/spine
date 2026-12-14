//go:build integration

package integration_test

import (
	"encoding/xml"
	"maps"
	"mime"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/crypto"
	"github.com/abs3ntdev/spine/internal/epub"
	"github.com/abs3ntdev/spine/internal/library"
	"github.com/abs3ntdev/spine/internal/opds"
)

type catalogPage struct {
	Links   []atomLink `xml:"link"`
	Entries []struct {
		Title   string     `xml:"title"`
		Summary string     `xml:"summary"`
		Links   []atomLink `xml:"link"`
	} `xml:"entry"`
}

func (p catalogPage) href(rel string) string {
	for _, link := range p.Links {
		if link.Rel == rel {
			return link.Href
		}
	}
	return ""
}

func TestOPDSCompatibility(t *testing.T) {
	s := newStorageFixture(t)
	ctx := t.Context()
	const password = "opds-secret-123"
	a := auth.NewService(s.pool, crypto.NewBox("opds-integration-test-secret-key"), s.cfg.Auth, nil)
	user, err := a.CreateUser(ctx, auth.CreateUserParams{Username: "reader", Password: password})
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	router.Mount("/opds", opds.NewHandler(s.cfg, a, s.Service, nil).Routes())
	srv := httptest.NewServer(router)
	defer srv.Close()
	basic := srv.URL + "/opds"
	token := basic + "/t/" + user.OPDSToken
	picco := token + "/picco"

	getPage := func(t *testing.T, href string) catalogPage {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, href, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(href, token) {
			req.SetBasicAuth(user.Username, password)
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		assertStatus(t, resp, http.StatusOK)
		var page catalogPage
		if err := xml.NewDecoder(resp.Body).Decode(&page); err != nil {
			t.Fatal(err)
		}
		return page
	}
	for _, name := range []string{"Alpha", "Beta"} {
		if _, err := s.CreateShelf(ctx, user.ID, name, false); err != nil {
			t.Fatal(err)
		}
	}
	// The byte cutoff falls inside a multibyte rune, not between words.
	description := "A&" + strings.Repeat("海&", 2048)
	_, err = s.pool.Exec(ctx, `INSERT INTO books (title, sort_title, series_name, description)
		SELECT 'Novel ' || n, 'Novel ' || n, CASE WHEN n < 3 THEN 'Alpha' ELSE 'Beta' END, $1
		FROM generate_series(1, 21) n`, description)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, url string }{
		{name: "token Picco series", url: picco + "/series"},
		{name: "basic shelves", url: basic + "/shelves"},
		{name: "standard token shelves", url: token + "/shelves"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := getPage(t, tc.url+"?limit=1")
			if len(first.Entries) != 1 || first.Entries[0].Title != "Alpha" || first.href("previous") != "" {
				t.Fatalf("expected Alpha alone on first page, got %d entries", len(first.Entries))
			}
			if first.href("next") != tc.url+"?limit=1&page=2" {
				t.Fatal("next link lost the catalog path, page or limit")
			}
			second := getPage(t, first.href("next"))
			if len(second.Entries) != 1 || second.Entries[0].Title != "Beta" {
				t.Fatal("expected Beta alone on second page")
			}
			// The account also has starter shelves, but only two series.
			if strings.HasSuffix(tc.url, "/series") && second.href("next") != "" {
				t.Fatal("unexpected next link on final page")
			}
			if second.href("previous") != tc.url+"?limit=1" || second.href("self") != first.href("next") {
				t.Fatal("broken self or previous link")
			}
			if second.href("prev") != second.href("previous") {
				t.Error("missing or inconsistent prev link")
			}
			links := second.Entries[0].Links
			if len(links) == 0 || !strings.HasPrefix(links[0].Href, tc.url+"/") {
				t.Fatal("subsection left the catalog")
			}
		})
	}
	t.Run("acquisition limits", func(t *testing.T) {
		standard := getPage(t, token+"/all")
		if len(standard.Entries) != 21 {
			t.Fatal("standard page size changed")
		}
		if summary := standard.Entries[0].Summary; len(summary) > 2048 || !strings.HasPrefix(description, summary) {
			t.Error("standard summary was not bounded at a UTF-8 boundary")
		}
		for _, path := range []string{"/all", "/search?q=Novel&limit=200"} {
			page := getPage(t, picco+path)
			if len(page.Entries) == 0 || len(page.Entries) > 20 || page.href("next") == "" {
				t.Errorf("%s: expected a small Picco page and next link, got %d entries", path, len(page.Entries))
			}
			if strings.HasPrefix(path, "/search") && !strings.Contains(page.href("next"), "q=Novel") {
				t.Error("next link lost search terms")
			}
			for _, entry := range page.Entries {
				if len(entry.Summary) == 0 || len(entry.Summary) > 1024 || !strings.HasPrefix(description, entry.Summary) {
					t.Errorf("expected bounded UTF-8 summary, got %d bytes", len(entry.Summary))
					break
				}
			}
		}
	})
	t.Run("cached Picco download", func(t *testing.T) {
		book, err := s.ImportEPUB(ctx, library.ImportParams{SourcePath: storageEPUB(t, 1)})
		if err != nil {
			t.Fatal(err)
		}
		id := book.Book.ID
		title := strings.Repeat("海", 60)
		edited, err := s.UpdateBook(ctx, user.ID, id, library.UpdateBookParams{Title: &title})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.EnsurePiccoVariant(ctx, id); err != nil {
			t.Fatal(err)
		}
		// A historical import already owns the preferred shortened name.
		standard := edited.Files[0].FileName
		taken := epub.PiccoFilename(standard, 1)
		other, err := s.ImportEPUB(ctx, library.ImportParams{SourcePath: storageEPUB(t, 2), OriginalFilename: taken})
		if err != nil {
			t.Fatal(err)
		}
		before := s.snapshot(t)
		path := "/books/" + id.String() + "/download"
		downloadName := func(href string) string {
			t.Helper()
			resp := doReq(t, srv.Client(), http.MethodGet, href, nil, nil)
			defer resp.Body.Close()
			assertStatus(t, resp, http.StatusOK)
			_, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition"))
			if err != nil {
				t.Fatal(err)
			}
			return params["filename"]
		}
		name := downloadName(picco + path)
		stem, ok := strings.CutSuffix(name, ".epub")
		if !ok || len(stem) > 100 || !utf8.ValidString(name) || !strings.HasPrefix(stem, "Writer - 海") {
			t.Errorf("invalid CrossPoint name %q (%d stem bytes)", name, len(stem))
		}
		if got := downloadName(token + path + "?variant=picco"); got != name {
			t.Errorf("explicit variant changed name to %q", got)
		}
		if name == taken {
			t.Error("reused another book's historical download name")
		}
		s.checkFilenameOwner(t, taken, other.Book.ID)
		if got := downloadName(token + path); got != standard {
			t.Errorf("standard name changed to %q", got)
		}
		s.checkFilenameOwner(t, name, id)
		s.checkFilenameOwner(t, standard, id)
		s.checkFilenameOwner(t, book.Files[0].FileName, id)
		if !maps.Equal(before, s.snapshot(t)) {
			t.Error("download changed cached files")
		}
	})
}
