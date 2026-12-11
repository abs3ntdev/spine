package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/kosync"
	"github.com/abs3ntdev/spine/internal/model"
	"github.com/abs3ntdev/spine/koplugin"
)

func TestKOReaderPluginRoutesUnauthorized(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	authSvc := auth.NewService(nil, nil, config.AuthConfig{}, log)
	koHandler := kosync.NewHandler(nil, authSvc, log, nil)
	srv := NewServer(ServerParams{
		Config: &config.Config{},
		Auth:   authSvc,
		KOSync: koHandler,
		Log:    log,
	})
	router := srv.Router()

	paths := []string{
		"/api/v1/koreader/plugin/version",
		"/api/v1/koreader/plugin/files/main.lua",
	}

	for _, p := range paths {
		t.Run(p, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, p, nil)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("GET %s without auth headers: got status %d, want %d (body=%s)", p, rec.Code, http.StatusUnauthorized, rec.Body.String())
			}
		})
	}
}

func TestKOReaderPluginHandlers(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := NewServer(ServerParams{
		Config: &config.Config{},
		Log:    log,
	})
	testUser := &model.User{ID: uuid.New(), Username: "alice"}

	t.Run("handlers return 401 when user missing from context", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			fn   http.HandlerFunc
		}{
			{"version", srv.handleKOReaderPluginVersion},
			{"file", srv.handleKOReaderPluginFile},
		} {
			t.Run(tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/koreader/plugin/test", nil)
				rec := httptest.NewRecorder()
				tc.fn(rec, req)
				if rec.Code != http.StatusUnauthorized {
					t.Fatalf("%s: got status %d, want %d", tc.name, rec.Code, http.StatusUnauthorized)
				}
			})
		}
	})

	var manifestFiles map[string]struct {
		Size   int
		SHA256 string
	}

	t.Run("GET /plugin/version returns 200 with version and whitelisted files", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/koreader/plugin/version", nil)
		req = req.WithContext(auth.ContextWithUser(req.Context(), testUser))
		rec := httptest.NewRecorder()

		srv.handleKOReaderPluginVersion(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("got status %d, want %d (body=%s)", rec.Code, http.StatusOK, rec.Body.String())
		}

		var payload struct {
			Version string `json:"version"`
			Files   []struct {
				Name   string `json:"name"`
				Size   int    `json:"size"`
				SHA256 string `json:"sha256"`
			} `json:"files"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode version response: %v (body=%s)", err, rec.Body.String())
		}
		if payload.Version == "" || payload.Version != koplugin.PluginVersion() {
			t.Fatalf("version = %q, want %q", payload.Version, koplugin.PluginVersion())
		}
		if len(payload.Files) != 3 {
			t.Fatalf("expected 3 plugin files, got %d: %+v", len(payload.Files), payload.Files)
		}

		manifestFiles = make(map[string]struct {
			Size   int
			SHA256 string
		}, len(payload.Files))
		for _, f := range payload.Files {
			if f.Size <= 0 || len(f.SHA256) != 64 {
				t.Fatalf("invalid file entry: %+v", f)
			}
			manifestFiles[f.Name] = struct {
				Size   int
				SHA256 string
			}{Size: f.Size, SHA256: f.SHA256}
		}
		for _, wantName := range []string{"_meta.lua", "main.lua", "README.md"} {
			if _, ok := manifestFiles[wantName]; !ok {
				t.Fatalf("manifest missing expected file %q", wantName)
			}
		}
		if _, ok := manifestFiles["config.lua"]; ok {
			t.Fatalf("manifest must not include config.lua")
		}
	})

	callFileHandler := func(name string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/koreader/plugin/files/"+name, nil)
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("name", name)
		ctx := context.WithValue(req.Context(), chi.RouteCtxKey, rctx)
		ctx = auth.ContextWithUser(ctx, testUser)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		srv.handleKOReaderPluginFile(rec, req)
		return rec
	}

	t.Run("GET /plugin/files/main.lua returns 200 with matching X-Content-SHA256", func(t *testing.T) {
		rec := callFileHandler("main.lua")
		if rec.Code != http.StatusOK {
			t.Fatalf("got status %d, want %d (body=%s)", rec.Code, http.StatusOK, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); ct != "text/plain; charset=utf-8" {
			t.Fatalf("Content-Type = %q, want %q", ct, "text/plain; charset=utf-8")
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("Cache-Control = %q, want %q", cc, "no-store")
		}
		body := rec.Body.Bytes()
		if cl := rec.Header().Get("Content-Length"); cl != strconv.Itoa(len(body)) {
			t.Fatalf("Content-Length = %q, want %q", cl, strconv.Itoa(len(body)))
		}
		sum := sha256.Sum256(body)
		bodyHash := hex.EncodeToString(sum[:])
		headerHash := rec.Header().Get("X-Content-SHA256")
		if headerHash != bodyHash {
			t.Fatalf("X-Content-SHA256 = %q, does not match body SHA-256 %q", headerHash, bodyHash)
		}
		if entry, ok := manifestFiles["main.lua"]; ok {
			if headerHash != entry.SHA256 || len(body) != entry.Size {
				t.Fatalf("main.lua mismatch with manifest: got (%d, %q), manifest (%d, %q)", len(body), headerHash, entry.Size, entry.SHA256)
			}
		}
	})

	for _, rejected := range []string{"config.lua", "doesnotexist.lua", "../embed.go"} {
		t.Run("GET /plugin/files/"+rejected+" returns 404", func(t *testing.T) {
			rec := callFileHandler(rejected)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("GET /plugin/files/%s: got status %d, want %d (body=%s)", rejected, rec.Code, http.StatusNotFound, rec.Body.String())
			}
			var payload map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
				t.Fatalf("decode error json: %v (body=%s)", err, rec.Body.String())
			}
			if payload["error"] != "plugin file not found" {
				t.Fatalf("error = %q, want %q", payload["error"], "plugin file not found")
			}
		})
	}
}
