//go:build integration

package integration_test

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/abs3ntdev/spine/internal/api"
	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/db"
	"github.com/abs3ntdev/spine/internal/library"
	"github.com/abs3ntdev/spine/internal/model"
	"github.com/abs3ntdev/spine/internal/opds"
)

func accessPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	adminURL := strings.TrimSpace(os.Getenv("TEST_POSTGRES_URL"))
	if adminURL == "" {
		t.Skip("TEST_POSTGRES_URL is not set")
	}
	url, _ := createIsolatedDatabase(t, t.Context(), adminURL)
	pool, err := db.Open(t.Context(), url, "public")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := db.Migrate(t.Context(), pool, "public"); err != nil {
		t.Fatal(err)
	}
	return pool
}

func TestAccessBootstrap(t *testing.T) {
	ctx := t.Context()
	pool := accessPool(t)
	cfg := config.AuthConfig{BootstrapUsername: "admin", BootstrapPassword: "change-me"}
	if err := auth.NewService(pool, nil, cfg, nil).EnsureBootstrapAdmin(ctx); err == nil {
		t.Error("accepted the previous example password")
	}
	cfg.BootstrapPassword = "real-bootstrap-secret"
	svc := auth.NewService(pool, nil, cfg, nil)
	if err := svc.EnsureBootstrapAdmin(ctx); err != nil {
		t.Fatal(err)
	}
	u, err := svc.AuthenticatePassword(ctx, cfg.BootstrapUsername, cfg.BootstrapPassword)
	if err != nil || u.Role != model.RoleAdmin {
		t.Fatalf("expected configured admin: %v", err)
	}
}

func TestAccessConcurrentSetup(t *testing.T) {
	ctx := t.Context()
	pool := accessPool(t)
	bootstrap := auth.NewService(pool, nil, config.AuthConfig{
		BootstrapUsername: "bootstrap", BootstrapPassword: "bootstrap-secret",
	}, nil)
	router := api.NewServer(api.ServerParams{Auth: auth.NewService(pool, nil, config.AuthConfig{}, nil)}).Router()
	start := make(chan struct{})
	results := make(chan int, 2)
	for _, name := range []string{"first", "second"} {
		go func() {
			body := strings.NewReader(`{"username":"` + name + `","password":"setup-secret"}`)
			r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/setup", body)
			w := httptest.NewRecorder()
			<-start
			router.ServeHTTP(w, r)
			results <- w.Code
		}()
	}
	close(start)
	if err := bootstrap.EnsureBootstrapAdmin(ctx); err != nil {
		t.Error(err)
	}
	var created int
	for range 2 {
		switch code := <-results; code {
		case http.StatusCreated:
			created++
		case http.StatusConflict:
		default:
			t.Errorf("unexpected setup status: %d", code)
		}
	}
	users, err := bootstrap.ListUsers(ctx)
	if err != nil || len(users) != 1 {
		t.Fatalf("expected one user, got %d: %v", len(users), err)
	}
	bootstrapWon := users[0].Username == "bootstrap"
	if users[0].Role != model.RoleAdmin || bootstrapWon != (created == 0) || created > 1 {
		t.Fatalf("unexpected winner %q with %d HTTP successes", users[0].Username, created)
	}
}

func TestAccessConcurrentIdentityClaims(t *testing.T) {
	pool := accessPool(t)
	ctx := t.Context()
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, params := range []auth.CreateUserParams{
		{Username: "claimed", KOSyncUsername: "device", Password: "web-secret"},
		{Username: "other", KOSyncUsername: "claimed", Password: "other-secret"},
	} {
		go func() {
			svc := auth.NewService(pool, nil, config.AuthConfig{}, nil)
			<-start
			_, err := svc.CreateUser(ctx, params)
			results <- err
		}()
	}
	close(start)
	var created int
	for range 2 {
		err := <-results
		if err == nil {
			created++
		} else if !errors.Is(err, auth.ErrUserExists) {
			t.Error(err)
		}
	}
	if created != 1 {
		t.Fatalf("expected one owner for the name, got %d", created)
	}
}

func TestAccessOPDS(t *testing.T) {
	pool := accessPool(t)
	ctx := t.Context()
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	svc := auth.NewService(pool, nil, config.AuthConfig{}, log)
	admin, err := svc.CreateUser(ctx, auth.CreateUserParams{
		Username: "alice", Password: "web-secret", Role: model.RoleAdmin,
		KOSyncUsername: "reader", KOSyncPassword: "device-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	session, _, err := svc.CreateSession(ctx, admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	router := api.NewServer(api.ServerParams{
		Auth: svc, Log: log, OPDS: opds.NewHandler(nil, svc, nil, log),
	}).Router()
	request := func(method, path, body string, status int) string {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: session})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s: got %d, want %d", method, w.Code, status)
		}
		return w.Body.String()
	}
	const users = "/api/v1/admin/users"
	created := request(http.MethodPost, users, `{"username":"bob","password":"bob-secret"}`, http.StatusCreated)
	listed := request(http.MethodGet, users, "", http.StatusOK)
	for _, body := range []string{created, listed} {
		if !strings.Contains(body, `"bob"`) || strings.Contains(body, `"opds_token"`) {
			t.Error("expected admin user data without OPDS credentials")
		}
	}
	request(http.MethodGet, "/opds/t/"+admin.OPDSToken+"/picco", "", http.StatusOK)
	request(http.MethodGet, "/opds/t/bad-token/recent", "", http.StatusUnauthorized)
	if !strings.Contains(logs.String(), "/opds/") {
		t.Error("missing OPDS request logs")
	}
	if strings.Contains(logs.String(), admin.OPDSToken) || strings.Contains(logs.String(), "bad-token") {
		t.Error("request logs contain OPDS credentials")
	}

	basic := func(name, password string, status int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/opds/", nil)
		r.SetBasicAuth(name, password)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != status {
			t.Errorf("Basic auth for %q: got %d, want %d", name, w.Code, status)
		}
	}
	basic("alice", "web-secret", http.StatusOK)
	basic("reader", "device-secret", http.StatusOK)
	basic("reader", "web-secret", http.StatusUnauthorized)
	basic("alice", "device-secret", http.StatusUnauthorized)

	// Simulate a legacy cross-column collision without going through account creation.
	if _, err := pool.Exec(ctx, `UPDATE users SET kosync_username = 'alice' WHERE username = 'bob'`); err != nil {
		t.Fatal(err)
	}
	basic("alice", "web-secret", http.StatusUnauthorized)
	basic("alice", "bob-secret", http.StatusUnauthorized)
	basic("bob", "bob-secret", http.StatusOK)
	bob, err := svc.AuthenticateKOSync(ctx, "alice", auth.MD5Hex("bob-secret"))
	if err != nil || bob.Username != "bob" {
		t.Fatalf("legacy KOSync login: %v", err)
	}
	newAlias := "bob-reader"
	if _, err := svc.UpdateProfile(ctx, bob.ID, auth.UpdateProfileParams{KOSyncUsername: &newAlias}); err != nil {
		t.Fatal(err)
	}
	basic("alice", "web-secret", http.StatusOK)
	request(http.MethodPatch, "/api/v1/me", `{"kosync_username":" bob "}`, http.StatusConflict)
	for _, body := range []string{
		`{"username":"reader","kosync_username":"new-device","password":"new-secret"}`,
		`{"username":"new-user","kosync_username":"alice","password":"new-secret"}`,
	} {
		request(http.MethodPost, users, body, http.StatusConflict)
	}
}

func TestAccessShelfImportAndFilter(t *testing.T) {
	ctx := t.Context()
	pool := accessPool(t)
	svc := auth.NewService(pool, nil, config.AuthConfig{}, nil)
	owner, err := svc.CreateUser(ctx, auth.CreateUserParams{Username: "owner", Password: "owner-secret"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := svc.CreateUser(ctx, auth.CreateUserParams{Username: "other", Password: "other-secret"})
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{LibraryDir: t.TempDir(), CoversDir: t.TempDir(), CacheDir: t.TempDir()}
	lib := library.NewService(pool, cfg, nil, nil)
	shelf, err := lib.CreateShelf(ctx, owner.ID, "Private", false)
	if err != nil {
		t.Fatal(err)
	}
	makeBook := func(t *testing.T, title string) string {
		t.Helper()
		src := filepath.Join(t.TempDir(), title+".epub")
		chapters := map[string][]byte{
			"text/ch1.xhtml": []byte(`<html xmlns="http://www.w3.org/1999/xhtml"><body><p>One</p></body></html>`),
			"text/ch2.xhtml": []byte(`<html xmlns="http://www.w3.org/1999/xhtml"><body><p>Two</p></body></html>`),
		}
		buildSyntheticEPUB(t, src, title, "Author", makeColorPNG(t, 64, 64), chapters)
		return src
	}
	importBook := func(title string, uploader *uuid.UUID) error {
		src := makeBook(t, title)
		// Workers have no session; the uploader is the only authority for shelf access.
		_, err := lib.ImportEPUB(ctx, library.ImportParams{SourcePath: src, UploadedBy: uploader, ShelfID: &shelf.ID})
		return err
	}
	if err := importBook("Denied", &other.ID); !errors.Is(err, library.ErrShelfNotFound) {
		t.Errorf("private shelf import: %v", err)
	}
	t.Run("private shelf upload", func(t *testing.T) {
		server := api.NewServer(api.ServerParams{Config: cfg, Pool: pool, Auth: svc, Library: lib})
		ts := httptest.NewServer(server.Router())
		defer ts.Close()
		client := newCookieClient(t)
		login := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/auth/login", map[string]string{
			"username": other.Username, "password": "other-secret",
		}, nil)
		defer login.Body.Close()
		assertStatus(t, login, http.StatusOK)

		target := ts.URL + "/api/v1/books/upload?shelf_id=" + shelf.ID.String()
		resp := uploadEPUB(t, client, target, makeBook(t, "Upload"), "upload.epub")
		defer resp.Body.Close()
		assertStatus(t, resp, http.StatusNotFound)
	})
	books, err := lib.ListBooks(ctx, library.ListBooksFilter{UserID: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	if books.Total != 0 {
		t.Errorf("denied import left %d books", books.Total)
	}
	if files, err := filepath.Glob(filepath.Join(cfg.LibraryDir, "*", "*.epub")); err != nil || len(files) != 0 {
		t.Errorf("denied import left managed EPUBs: %v, %v", files, err)
	}
	if files, err := os.ReadDir(cfg.CoversDir); err != nil || len(files) != 0 {
		t.Errorf("denied import left covers: %v, %v", files, err)
	}
	if err := importBook("Owned", &owner.ID); err != nil {
		t.Fatal(err)
	}
	check := func(userID uuid.UUID, want int) {
		t.Helper()
		result, err := lib.ListBooks(ctx, library.ListBooksFilter{UserID: userID, ShelfID: &shelf.ID})
		if err != nil {
			t.Fatal(err)
		}
		if result.Total != want || len(result.Items) != want {
			t.Errorf("shelf filter: total=%d items=%d, want %d", result.Total, len(result.Items), want)
		}
	}
	check(owner.ID, 1)
	check(other.ID, 0)
	shared := true
	if _, err := lib.UpdateShelf(ctx, owner, shelf.ID, nil, &shared); err != nil {
		t.Fatal(err)
	}
	if err := importBook("Anonymous", nil); !errors.Is(err, library.ErrShelfNotFound) {
		t.Errorf("missing uploader: %v", err)
	}
	if err := importBook("Shared", &other.ID); err != nil {
		t.Fatal(err)
	}
	check(other.ID, 2)
}
