//go:build integration

package integration_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"

	"github.com/abs3ntdev/spine/internal/acquisition"
	"github.com/abs3ntdev/spine/internal/api"
	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/crypto"
	"github.com/abs3ntdev/spine/internal/db"
	"github.com/abs3ntdev/spine/internal/hardcover"
	"github.com/abs3ntdev/spine/internal/library"
	"github.com/abs3ntdev/spine/internal/model"
)

func TestDownloadAccessAndReviewRetry(t *testing.T) {
	adminURL := os.Getenv("TEST_POSTGRES_URL")
	if adminURL == "" {
		t.Skip("TEST_POSTGRES_URL is required")
	}
	ctx := t.Context()
	url, _ := createIsolatedDatabase(t, ctx, adminURL)
	pool, err := db.Open(ctx, url, "public")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool, "public"); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	tags := make(chan string, 1)
	qbit := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.FormValue("urls") {
		case "magnet:?xt=rejected":
			_, _ = w.Write([]byte("Fails."))
			return
		case "magnet:?xt=uncertain":
			panic(http.ErrAbortHandler) // Lost response after reading the submission.
		}
		tags <- r.FormValue("tags")
	}))
	defer qbit.Close()
	hc := httptest.NewServer(http.NotFoundHandler())
	defer hc.Close()
	cfg := &config.Config{LibraryDir: t.TempDir(), CoversDir: t.TempDir(), CacheDir: t.TempDir()}
	authSvc := auth.NewService(pool, crypto.NewBox("acquisition test secret"), cfg.Auth, nil)
	server := api.NewServer(api.ServerParams{
		Config: cfg, Pool: pool, Auth: authSvc, Library: library.NewService(pool, cfg, nil, nil),
		QBit:      acquisition.NewQBitClient(config.QBittorrentConfig{URL: qbit.URL}, nil),
		Hardcover: hardcover.NewClient(hc.URL, "test", nil),
	})
	ts := httptest.NewServer(server.Router())
	defer ts.Close()
	base := ts.URL + "/api/v1/acquire/"
	user := func(name, role string) (uuid.UUID, map[string]string) {
		t.Helper()
		u, err := authSvc.CreateUser(ctx, auth.CreateUserParams{Username: name, Password: "secret", Role: role})
		if err != nil {
			t.Fatal(err)
		}
		sid, _, err := authSvc.CreateSession(ctx, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		return u.ID, map[string]string{"Cookie": auth.SessionCookieName + "=" + sid}
	}
	ownerID, owner := user("owner", model.RoleMember)
	_, stranger := user("other", model.RoleMember)
	_, admin := user("admin", model.RoleAdmin)
	shelfID := uuid.New()
	exec(`INSERT INTO shelves(id, owner_user_id, name, slug) VALUES ($1,$2,'Target','target')`, shelfID, ownerID)
	// No River client: a successful submission must stay queued for recovery.
	resp := doJSON(t, ts.Client(), "POST", base+"download", map[string]any{
		"release_title": "Set", "download_url": "magnet:?xt=test", "target_shelf_id": shelfID,
	}, owner)
	defer resp.Body.Close()
	assertStatus(t, resp, http.StatusAccepted)
	var dl model.Download
	decodeJSON(t, resp.Body, &dl)
	if dl.Status != "queued" || len(tags) != 1 || <-tags != "spine-"+dl.ID.String() {
		t.Fatal("missing durable queued download or wrong tag")
	}
	for _, tc := range []struct {
		auth map[string]string
		want int
	}{{owner, 1}, {stranger, 0}, {admin, 1}} {
		res := doReq(t, ts.Client(), "GET", base+"downloads", nil, tc.auth)
		assertStatus(t, res, http.StatusOK)
		var list struct{ Downloads []model.Download }
		decodeJSON(t, res.Body, &list)
		res.Body.Close()
		if len(list.Downloads) != tc.want {
			t.Fatalf("got %d visible downloads, want %d", len(list.Downloads), tc.want)
		}
	}
	resource := base + "downloads/" + dl.ID.String()
	type selection = map[string]any
	review := func(headers map[string]string, status int, files ...selection) {
		t.Helper()
		res := doJSON(t, ts.Client(), "POST", resource+"/import", map[string]any{"selections": files}, headers)
		defer res.Body.Close()
		assertStatus(t, res, status)
	}
	dir := t.TempDir()
	a, b := filepath.Join(dir, "A.epub"), filepath.Join(dir, "B.kepub.epub")
	makeBook := func(path, title string) {
		buildSyntheticEPUB(t, path, title, "Writer", makeColorPNG(t, 64, 64), map[string][]byte{
			"text/ch1.xhtml": []byte("<html>" + title + "</html>"), "text/ch2.xhtml": []byte("<html/>"),
		})
	}
	makeBook(a, "First")
	first := selection{"path": a, "shelf_id": "", "hardcover_id": 101, "hardcover_edition_id": 202}
	second := selection{"path": b}
	review(owner, http.StatusConflict, first)
	exec(`UPDATE downloads SET status='needs_review'`)
	review(owner, http.StatusBadRequest, first)
	exec(`UPDATE downloads SET candidate_files=$1`, []model.CandidateFile{
		{Path: a, Format: "epub"}, {Path: b, Format: "kepub"}, {Path: "C.pdf", Format: "pdf"},
	})
	review(stranger, http.StatusNotFound, first)
	res := doReq(t, ts.Client(), "DELETE", resource, nil, stranger)
	res.Body.Close()
	assertStatus(t, res, http.StatusNotFound)
	review(owner, http.StatusBadRequest, first, first)
	review(owner, http.StatusBadRequest, first, selection{"path": dir + "/./A.epub"})
	review(owner, http.StatusBadRequest, first, selection{"path": "C.pdf"})
	// Fail receipt persistence itself. The book must roll back with it.
	exec(`ALTER TABLE download_imports ADD CONSTRAINT reject_receipt CHECK (false)`)
	review(owner, http.StatusInternalServerError, first, second)
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM books`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("book committed without a receipt: %d, %v", count, err)
	}
	exec(`ALTER TABLE download_imports DROP CONSTRAINT reject_receipt`)
	review(owner, http.StatusInternalServerError, first, second) // B is still missing.
	if err := os.Remove(a); err != nil {
		t.Fatal(err)
	}
	makeBook(b, "Second")
	review(owner, http.StatusOK, first, second)
	review(owner, http.StatusConflict, first)
	var valid bool
	err = pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM books) = 2
		AND EXISTS (SELECT FROM downloads d JOIN books b ON b.id=d.book_id
			WHERE d.status='completed' AND b.hardcover_id=101 AND b.hardcover_edition_id=202)
		AND NOT EXISTS (SELECT FROM shelf_books sb JOIN books b ON sb.book_id=b.id WHERE b.hardcover_id=101)
		AND EXISTS (SELECT FROM shelf_books sb JOIN books b ON sb.book_id=b.id
			WHERE sb.shelf_id=$1 AND b.title='Second')`, shelfID).Scan(&valid)
	if err != nil || !valid {
		t.Fatalf("lost receipt, explicit IDs or shelf choice: %v", err)
	}
	res = doReq(t, ts.Client(), "DELETE", resource, nil, admin)
	res.Body.Close()
	assertStatus(t, res, http.StatusNoContent)

	for _, tc := range []struct {
		name   string
		code   int
		status string
	}{
		{name: "rejected", code: http.StatusBadGateway, status: "failed"},
		{name: "uncertain", code: http.StatusAccepted, status: "queued"},
	} {
		res := doJSON(t, ts.Client(), "POST", base+"download", map[string]any{
			"release_title": tc.name, "download_url": "magnet:?xt=" + tc.name,
		}, owner)
		assertStatus(t, res, tc.code)
		res.Body.Close()
		var status string
		err := pool.QueryRow(ctx, `SELECT status FROM downloads WHERE release_title=$1`, tc.name).Scan(&status)
		if err != nil || status != tc.status {
			t.Fatalf("%s submission: got %s, %v", tc.name, status, err)
		}
	}
}
