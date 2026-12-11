//go:build integration

package integration_test

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/abs3ntdev/spine/internal/api"
	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/crypto"
	"github.com/abs3ntdev/spine/internal/db"
	"github.com/abs3ntdev/spine/internal/epub"
	"github.com/abs3ntdev/spine/internal/kosync"
	"github.com/abs3ntdev/spine/internal/library"
	"github.com/abs3ntdev/spine/internal/model"
	"github.com/abs3ntdev/spine/internal/opds"
)

type storageFixture struct {
	*library.Service
	pool *pgxpool.Pool
	cfg  *config.Config
	root string
}

func newStorageFixture(t *testing.T) storageFixture {
	t.Helper()
	admin := os.Getenv("TEST_POSTGRES_URL")
	if admin == "" {
		t.Skip("TEST_POSTGRES_URL is not set")
	}
	url, _ := createIsolatedDatabase(t, t.Context(), admin)
	pool, err := db.Open(t.Context(), url, "public")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := db.Migrate(t.Context(), pool, "public"); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	cfg := &config.Config{
		LibraryDir: filepath.Join(root, "library"),
		CoversDir:  filepath.Join(root, "covers"),
		CacheDir:   filepath.Join(root, "cache"),
		Auth:       config.AuthConfig{SessionTTLHours: 1},
	}
	return storageFixture{Service: library.NewService(pool, cfg, nil, nil), pool: pool, cfg: cfg, root: root}
}

func storageEPUB(t *testing.T, n int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "source.epub")
	chapters := map[string][]byte{
		"text/ch1.xhtml": fmt.Appendf(nil, "<html><body>Edition %d</body></html>", n),
		"text/ch2.xhtml": []byte("<html><body>End</body></html>"),
	}
	buildSyntheticEPUB(t, path, "Same Title", "Writer", makeColorPNG(t, 20+n, 24), chapters)
	return path
}

func (s storageFixture) snapshot(t *testing.T) map[string][32]byte {
	t.Helper()
	files := make(map[string][32]byte)
	err := filepath.WalkDir(s.root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		files[path] = sha256.Sum256(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestStorageSameTitle(t *testing.T) {
	s := newStorageFixture(t)
	ctx := t.Context()
	const count = 8
	var books [count]*model.BookDetail
	var sources [count]string
	for i := range sources {
		sources[i] = storageEPUB(t, i)
	}
	var wg sync.WaitGroup
	for i, path := range sources {
		wg.Go(func() {
			book, err := s.ImportEPUB(ctx, library.ImportParams{SourcePath: path})
			if err != nil {
				t.Error(err)
			}
			books[i] = book
		})
	}
	wg.Wait()
	if t.Failed() {
		t.FailNow()
	}
	names := make(map[string]bool)
	for i, book := range books {
		file := book.Files[0]
		names[file.FileName] = true
		s.checkFilenameOwner(t, file.FileName, book.Book.ID)
		data, err := os.ReadFile(file.FilePath)
		if err != nil {
			t.Fatal(err)
		}
		chapter := extractXHTMLEntries(t, data)["OEBPS/text/ch1.xhtml"]
		if !bytes.Contains(chapter, fmt.Appendf(nil, "Edition %d", i)) {
			t.Errorf("edition %d overwritten: %s", i, chapter)
		}
	}
	if len(names) != count || !names["Writer - Same Title.epub"] {
		t.Errorf("expected %d distinct names including the friendly name, got %v", count, names)
	}
}

func (s storageFixture) checkFilenameOwner(t *testing.T, name string, want uuid.UUID) {
	t.Helper()
	var owner uuid.UUID
	err := s.pool.QueryRow(t.Context(), `SELECT book_id FROM book_hashes
		WHERE kosync_hash=$1 AND kind='filename_md5' AND variant='standard'`, epub.FilenameMD5(name)).Scan(&owner)
	if err != nil || owner != want {
		t.Errorf("filename %q resolved to %s (%v), want %s", name, owner, err, want)
	}
}

func TestStorageFilenameHistory(t *testing.T) {
	s := newStorageFixture(t)
	ctx := t.Context()
	first, err := s.ImportEPUB(ctx, library.ImportParams{SourcePath: storageEPUB(t, 1)})
	if err != nil {
		t.Fatal(err)
	}
	oldName := first.Files[0].FileName
	title := strings.Repeat("海", 120)
	renamed, err := s.UpdateBook(ctx, uuid.Nil, first.Book.ID, library.UpdateBookParams{Title: &title})
	if err != nil {
		t.Fatal(err)
	}
	// No current file uses oldName, but a device can still sync under it.
	second, err := s.ImportEPUB(ctx, library.ImportParams{SourcePath: storageEPUB(t, 2), OriginalFilename: oldName})
	if err != nil {
		t.Fatal(err)
	}
	id := second.Book.ID
	edited, err := s.UpdateBook(ctx, uuid.Nil, id, library.UpdateBookParams{Title: &title})
	if err != nil {
		t.Fatal(err)
	}
	name := edited.Files[0].FileName
	replaced, err := s.ReplaceBookEPUB(ctx, uuid.Nil, id, storageEPUB(t, 3), oldName)
	if err != nil {
		t.Fatal(err)
	}
	if got := replaced.Book.Files[0].FileName; got != name {
		t.Errorf("replacement changed download name from %q to %q", name, got)
	}
	for _, n := range []string{renamed.Files[0].FileName, name} {
		tooLong := len(n) > 180 || utf8.RuneCountInString(n) > 120
		if tooLong || !utf8.ValidString(n) || !strings.HasSuffix(n, ".epub") {
			t.Errorf("invalid device filename (%d bytes): %q", len(n), n)
		}
	}
	s.checkFilenameOwner(t, oldName, first.Book.ID)
	s.checkFilenameOwner(t, renamed.Files[0].FileName, first.Book.ID)
	s.checkFilenameOwner(t, second.Files[0].FileName, id)
	s.checkFilenameOwner(t, name, id)
}

func TestStorageDownloadNames(t *testing.T) {
	s := newStorageFixture(t)
	ctx := t.Context()
	authSvc := auth.NewService(s.pool, crypto.NewBox("storage-integration-test-secret-key"), s.cfg.Auth, nil)
	user, err := authSvc.CreateUser(ctx, auth.CreateUserParams{Username: "reader", Password: "reader-secret-123"})
	if err != nil {
		t.Fatal(err)
	}
	session, _, err := authSvc.CreateSession(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	shelf, err := s.CreateShelf(ctx, user.ID, "Devices", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ImportEPUB(ctx, library.ImportParams{SourcePath: storageEPUB(t, 1)}); err != nil {
		t.Fatal(err)
	}
	book, err := s.ImportEPUB(ctx, library.ImportParams{
		SourcePath: storageEPUB(t, 2), ShelfID: &shelf.ID, UploadedBy: &user.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	id := book.Book.ID
	want := book.Files[0].FileName
	if want == "Writer - Same Title.epub" {
		t.Error("second book reused the first book's download name")
	}
	router := api.NewServer(api.ServerParams{
		Config: s.cfg, Pool: s.pool, Library: s.Service, Auth: authSvc,
		KOSync: kosync.NewHandler(s.pool, authSvc, nil, nil),
		OPDS:   opds.NewHandler(s.cfg, authSvc, s.Service, nil),
	}).Router()
	get := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: session})
		req.Header.Set("x-auth-user", user.Username)
		req.Header.Set("x-auth-key", auth.MD5Hex("reader-secret-123"))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body)
		}
		return rec
	}
	for _, path := range []string{"/api/v1/koreader/books", "/api/v1/koreader/shelves/devices"} {
		var list struct {
			Books []struct {
				ID       uuid.UUID `json:"id"`
				FileName string    `json:"file_name"`
			} `json:"books"`
		}
		decodeJSON(t, get(path).Body, &list)
		var found bool
		for _, item := range list.Books {
			if item.ID == id && item.FileName == want {
				found = true
			}
		}
		if !found {
			t.Errorf("%s missing book %s with file_name %q", path, id, want)
		}
	}
	download := "/books/" + id.String() + "/download"
	for _, path := range []string{
		"/api/v1" + download,
		"/api/v1/koreader" + download,
		"/opds/t/" + user.OPDSToken + download + "?variant=picco",
	} {
		_, params, err := mime.ParseMediaType(get(path).Header().Get("Content-Disposition"))
		if err != nil || params["filename"] != want {
			t.Errorf("%s: got filename %q (%v), want %q", path, params["filename"], err, want)
		}
	}
}

func TestStorageRollback(t *testing.T) {
	s := newStorageFixture(t)
	ctx := t.Context()
	first, err := s.ImportEPUB(ctx, library.ImportParams{
		SourcePath: storageEPUB(t, 1), HardcoverBook: &model.HardcoverBook{ID: 123},
	})
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.ImportEPUB(ctx, library.ImportParams{SourcePath: storageEPUB(t, 2)})
	if err != nil {
		t.Fatal(err)
	}
	id := second.Book.ID
	if _, err := s.EnsurePiccoVariant(ctx, id); err != nil {
		t.Fatal(err)
	}
	before := s.snapshot(t)
	t.Run("duplicate hardcover", func(t *testing.T) {
		title := "New title"
		_, err := s.UpdateBook(ctx, uuid.Nil, id, library.UpdateBookParams{
			Title: &title, HardcoverID: first.Book.HardcoverID,
			CoverData: makeColorPNG(t, 32, 32), CoverMIME: "image/png",
		})
		if !errors.Is(err, library.ErrDuplicateHardcoverBook) {
			t.Fatalf("expected hardcover conflict, got %v", err)
		}
		if !maps.Equal(before, s.snapshot(t)) {
			t.Error("rejected metadata update changed managed files")
		}
	})

	// Reject only at commit, after the new standard file, hashes and Picco invalidation.
	_, err = s.pool.Exec(ctx, `CREATE FUNCTION reject_revision() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'revision rejected'; END $$;
		CREATE CONSTRAINT TRIGGER reject_revision AFTER INSERT OR UPDATE ON books
		DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION reject_revision()`)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"import", "replacement", "cover"} {
		t.Run(op+" commit", func(t *testing.T) {
			before := s.snapshot(t)
			var err error
			switch op {
			case "import":
				_, err = s.ImportEPUB(ctx, library.ImportParams{SourcePath: storageEPUB(t, 4)})
			case "replacement":
				_, err = s.ReplaceBookEPUB(ctx, uuid.Nil, first.Book.ID, storageEPUB(t, 3), "new.epub")
			case "cover":
				_, err = s.UpdateCover(ctx, uuid.Nil, first.Book.ID, makeColorPNG(t, 48, 48), "image/png")
			}
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Message != "revision rejected" {
				t.Fatalf("expected deferred trigger failure, got %v", err)
			}
			if !maps.Equal(before, s.snapshot(t)) {
				t.Errorf("failed %s changed managed files", op)
			}
		})
	}
}

func TestStorageSharedLegacyPaths(t *testing.T) {
	s := newStorageFixture(t)
	ctx := t.Context()
	book, err := s.ImportEPUB(ctx, library.ImportParams{SourcePath: storageEPUB(t, 1)})
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.ImportEPUB(ctx, library.ImportParams{SourcePath: storageEPUB(t, 2)})
	if err != nil {
		t.Fatal(err)
	}
	// Reproduce catalog rows left by the old collision bug.
	_, err = s.pool.Exec(ctx, `UPDATE book_files SET file_path=$1 WHERE book_id=$2`, book.Files[0].FilePath, other.Book.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.pool.Exec(ctx, `UPDATE books SET cover_path=$1 WHERE id=$2`, book.Book.CoverPath, other.Book.ID)
	if err != nil {
		t.Fatal(err)
	}
	before := s.snapshot(t)
	if err := s.DeleteBook(ctx, other.Book.ID); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(before, s.snapshot(t)) {
		t.Fatal("deleting a book removed another book's files")
	}
}

func TestStorageConcurrentRevisions(t *testing.T) {
	s := newStorageFixture(t)
	ctx := t.Context()
	book, err := s.ImportEPUB(ctx, library.ImportParams{SourcePath: storageEPUB(t, 1)})
	if err != nil {
		t.Fatal(err)
	}
	id := book.Book.ID
	picco, err := s.EnsurePiccoVariant(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	oldHash, err := epub.PartialMD5(picco.FilePath)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			title := fmt.Sprintf("Revision %d", i)
			if _, err := s.UpdateBook(ctx, uuid.Nil, id, library.UpdateBookParams{Title: &title}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	current, err := s.GetBookDetail(ctx, uuid.Nil, id)
	if err != nil {
		t.Fatal(err)
	}
	if current.Book.MetadataRev != 5 || len(current.Files) != 1 || current.Files[0].MetadataRev != 5 {
		t.Fatalf("lost revision or stale Picco: %+v", current)
	}
	if len(s.snapshot(t)) != 2 {
		t.Error("expected only the current standard file and cover")
	}
	var owner uuid.UUID
	err = s.pool.QueryRow(ctx, `SELECT book_id FROM book_hashes WHERE kosync_hash=$1`, oldHash).Scan(&owner)
	if err != nil || owner != id {
		t.Fatalf("lost historical Picco hash: %v, %v", owner, err)
	}
}

func TestStorageInvalidUploads(t *testing.T) {
	s := newStorageFixture(t)
	book, err := s.ImportEPUB(t.Context(), library.ImportParams{SourcePath: storageEPUB(t, 1)})
	if err != nil {
		t.Fatal(err)
	}
	authSvc := auth.NewService(s.pool, crypto.NewBox("storage-integration-test-secret-key"), s.cfg.Auth, nil)
	server := api.NewServer(api.ServerParams{Config: s.cfg, Pool: s.pool, Library: s.Service, Auth: authSvc})
	ts := httptest.NewServer(server.Router())
	t.Cleanup(ts.Close)
	client := newCookieClient(t)
	setup := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/auth/setup", map[string]string{
		"username": "admin", "password": "admin-secret-123", "display_name": "Admin",
	}, nil)
	defer setup.Body.Close()
	assertStatus(t, setup, http.StatusCreated)

	cases := map[string][]byte{
		"not_zip":         []byte("not an archive"),
		"missing_chapter": invalidSpineEPUB(t, nil),
		"not_xhtml":       invalidSpineEPUB(t, []byte("not a chapter")),
	}
	for name, data := range cases {
		path := filepath.Join(t.TempDir(), "bad.epub")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		for _, endpoint := range []string{"upload", book.Book.ID.String() + "/replace"} {
			t.Run(name+"/"+endpoint, func(t *testing.T) {
				before := s.snapshot(t)
				resp := uploadEPUB(t, client, ts.URL+"/api/v1/books/"+endpoint, path, "bad.epub")
				defer resp.Body.Close()
				if resp.StatusCode != http.StatusBadRequest && resp.StatusCode != http.StatusUnprocessableEntity {
					t.Errorf("expected invalid EPUB rejection, got %s", resp.Status)
				}
				if !maps.Equal(before, s.snapshot(t)) {
					t.Error("invalid input changed storage")
				}
			})
		}
	}
}

func invalidSpineEPUB(t *testing.T, chapter []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	writeZipEntry(t, zw, "mimetype", []byte("application/epub+zip"))
	writeZipEntry(t, zw, "META-INF/container.xml", []byte(`<container><rootfiles>
		<rootfile full-path="content.opf"/></rootfiles></container>`))
	writeZipEntry(t, zw, "content.opf", []byte(`<package><metadata><title>Missing</title></metadata><manifest>
		<item id="ch" href="missing.xhtml" media-type="application/xhtml+xml"/>
		</manifest><spine><itemref idref="ch"/></spine></package>`))
	if len(chapter) != 0 {
		writeZipEntry(t, zw, "missing.xhtml", chapter)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
