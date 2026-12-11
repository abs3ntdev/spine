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
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/abs3ntdev/spine/internal/api"
	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/crypto"
	"github.com/abs3ntdev/spine/internal/db"
	"github.com/abs3ntdev/spine/internal/epub"
	"github.com/abs3ntdev/spine/internal/library"
	"github.com/abs3ntdev/spine/internal/model"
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
	for i, book := range books {
		file := book.Files[0]
		if file.FileName != "Writer - Same Title.epub" {
			t.Errorf("unexpected download name %q", file.FileName)
		}
		data, err := os.ReadFile(file.FilePath)
		if err != nil {
			t.Fatal(err)
		}
		chapter := extractXHTMLEntries(t, data)["OEBPS/text/ch1.xhtml"]
		if !bytes.Contains(chapter, fmt.Appendf(nil, "Edition %d", i)) {
			t.Errorf("edition %d overwritten: %s", i, chapter)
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
