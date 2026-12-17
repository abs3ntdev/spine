//go:build integration

package integration_test

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/abs3ntdev/spine/internal/api"
	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/crypto"
	"github.com/abs3ntdev/spine/internal/kosync"
	"github.com/abs3ntdev/spine/internal/library"
	"github.com/abs3ntdev/spine/internal/model"
	"github.com/abs3ntdev/spine/internal/opds"
)

func TestEPUBDownloadValidators(t *testing.T) {
	s := newStorageFixture(t)
	ctx := t.Context()
	const password = "reader-secret-123"
	a := auth.NewService(s.pool, crypto.NewBox("storage-integration-test-secret-key"), s.cfg.Auth, nil)
	user, err := a.CreateUser(ctx, auth.CreateUserParams{Username: "reader", Password: password})
	if err != nil {
		t.Fatal(err)
	}
	session, _, err := a.CreateSession(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	router := api.NewServer(api.ServerParams{
		Config: s.cfg, Pool: s.pool, Library: s.Service, Auth: a,
		KOSync: kosync.NewHandler(s.pool, a, nil, nil),
		OPDS:   opds.NewHandler(s.cfg, a, s.Service, nil),
	}).Router()

	book, err := s.ImportEPUB(ctx, library.ImportParams{SourcePath: storageEPUB(t, 1)})
	if err != nil {
		t.Fatal(err)
	}
	id := book.Book.ID
	oldPicco, err := s.EnsurePiccoVariant(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	// A device may have a partial copy of either variant when the book is replaced.
	if _, err := s.ReplaceBookEPUB(ctx, user.ID, id, storageEPUB(t, 2), "replacement.epub"); err != nil {
		t.Fatal(err)
	}
	download := "/books/" + id.String() + "/download"
	feed := "/opds/t/" + user.OPDSToken
	for _, tc := range []struct{ name, path, variant string }{
		{name: "KOReader", path: "/api/v1/koreader" + download, variant: model.VariantStandard},
		{name: "OPDS", path: feed + download, variant: model.VariantStandard},
		{name: "OPDS Picco", path: feed + "/picco" + download, variant: model.VariantPicco},
		{name: "web", path: "/api/v1" + download, variant: model.VariantStandard},
		{name: "web Picco", path: "/api/v1" + download + "?variant=picco", variant: model.VariantPicco},
	} {
		t.Run(tc.name, func(t *testing.T) {
			get := func(headers map[string]string) *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodGet, tc.path, nil)
				req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: session})
				req.Header.Set("x-auth-user", user.Username)
				req.Header.Set("x-auth-key", auth.MD5Hex(password))
				for k, v := range headers {
					req.Header.Set(k, v)
				}
				w := httptest.NewRecorder()
				router.ServeHTTP(w, req)
				return w
			}
			full := get(nil)
			if full.Code != http.StatusOK {
				t.Fatalf("download: %d %s", full.Code, full.Body)
			}
			file, err := s.GetBookFile(ctx, id, tc.variant)
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(file.FilePath)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(full.Body.Bytes(), data) {
				t.Fatalf("download does not match managed %s file", tc.variant)
			}
			etag := fmt.Sprintf(`"%x"`, sha256.Sum256(data))
			if got := full.Header().Get("ETag"); got != etag {
				t.Fatalf("ETag = %q, want %q", got, etag)
			}

			cached := get(map[string]string{"If-None-Match": etag})
			if cached.Code != http.StatusNotModified || cached.Body.Len() != 0 {
				t.Errorf("If-None-Match: got %d and %d bytes", cached.Code, cached.Body.Len())
			}
			partial := get(map[string]string{"Range": "bytes=32-", "If-Range": etag})
			if partial.Code != http.StatusPartialContent || !bytes.Equal(partial.Body.Bytes(), data[32:]) {
				t.Errorf("matching If-Range: got %d and %d bytes", partial.Code, partial.Body.Len())
			}
			wantRange := fmt.Sprintf("bytes 32-%d/%d", len(data)-1, len(data))
			if partial.Header().Get("Content-Range") != wantRange || partial.Header().Get("ETag") != etag {
				t.Errorf("incorrect resume headers: %v", partial.Header())
			}
			old := book.Files[0].SHA256
			if tc.variant == model.VariantPicco {
				old = oldPicco.SHA256
			}
			restart := get(map[string]string{"Range": "bytes=32-", "If-Range": fmt.Sprintf("%q", old)})
			if restart.Code != http.StatusOK || !bytes.Equal(restart.Body.Bytes(), data) {
				t.Errorf("stale If-Range: got %d and %d bytes", restart.Code, restart.Body.Len())
			}
		})
	}
}
