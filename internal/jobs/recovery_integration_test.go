//go:build integration

package jobs

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/abs3ntdev/spine/internal/acquisition"
	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/crypto"
	"github.com/abs3ntdev/spine/internal/db"
	"github.com/abs3ntdev/spine/internal/hardcover"
	"github.com/abs3ntdev/spine/internal/library"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func workerDeps(t *testing.T) Deps {
	t.Helper()
	url := os.Getenv("TEST_POSTGRES_URL")
	if url == "" {
		t.Skip("TEST_POSTGRES_URL is required")
	}
	schema := "jobs_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	cfg := &config.Config{DatabaseSchema: schema, CacheDir: t.TempDir(), LibraryDir: t.TempDir()}
	pool, err := db.Open(t.Context(), url, schema)
	check(t, err)
	t.Cleanup(func() {
		defer pool.Close()
		_, err := pool.Exec(context.Background(), `DROP SCHEMA IF EXISTS `+pgx.Identifier{schema}.Sanitize()+` CASCADE`)
		check(t, err)
	})
	check(t, db.Migrate(t.Context(), pool, schema))
	return Deps{
		Config: cfg, Pool: pool, Log: slog.Default(),
		Library: library.NewService(pool, cfg, nil, nil),
		Auth:    auth.NewService(pool, crypto.NewBox("worker integration test secret key"), cfg.Auth, nil),
	}
}

func TestMonitorResumeAfterBookCommit(t *testing.T) {
	deps := workerDeps(t)
	ctx := t.Context()
	id := uuid.New()
	path := filepath.Join(t.TempDir(), "novel.epub")
	f, err := os.Create(path)
	check(t, err)
	zw := zip.NewWriter(f)
	writeEntry := func(name, content string) {
		t.Helper()
		entry, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
		check(t, err)
		_, err = fmt.Fprint(entry, content)
		check(t, err)
	}
	writeEntry("mimetype", "application/epub+zip")
	writeEntry("META-INF/container.xml", `<container><rootfiles>
		<rootfile full-path="book.opf" media-type="application/oebps-package+xml"/>
	</rootfiles></container>`)
	writeEntry("book.opf", `<package>
		<metadata><title>Novel</title></metadata>
		<manifest><item id="chapter" href="chapter.xhtml" media-type="application/xhtml+xml"/></manifest>
		<spine><itemref idref="chapter"/></spine>
	</package>`)
	writeEntry("chapter.xhtml", `<html xmlns="http://www.w3.org/1999/xhtml"><body><p>Novel</p></body></html>`)
	check(t, zw.Close())
	check(t, f.Close())
	qbit := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("tag") != "spine-"+id.String() {
			t.Error("wrong torrent tag")
		}
		fmt.Fprintf(w, `[{"hash":"pinned","progress":1,"content_path":%q}]`, path)
	}))
	defer qbit.Close()
	deps.QBit = acquisition.NewQBitClient(config.QBittorrentConfig{URL: qbit.URL}, nil)
	hc := httptest.NewServer(http.NotFoundHandler())
	defer hc.Close()
	deps.Hardcover = hardcover.NewClient(hc.URL, "test", nil)
	_, err = deps.Pool.Exec(ctx, `INSERT INTO downloads(id, release_title, status, hardcover_id, hardcover_edition_id)
		VALUES ($1, 'Novel', 'queued', 123, 456)`, id)
	check(t, err)
	_, err = deps.Pool.Exec(ctx, `ALTER TABLE downloads ADD CONSTRAINT block_finish CHECK (status <> 'completed')`)
	check(t, err)
	worker := monitorDownloadWorker{deps: deps}
	job := &river.Job[MonitorDownloadArgs]{Args: MonitorDownloadArgs{DownloadID: id}}
	if err := worker.Work(ctx, job); err == nil {
		t.Fatal("expected final status write to fail")
	}
	var committed uuid.UUID
	check(t, deps.Pool.QueryRow(ctx, `SELECT id FROM books WHERE hardcover_id=123 AND hardcover_edition_id=456`).Scan(&committed))
	_, err = deps.Pool.Exec(ctx, `ALTER TABLE downloads DROP CONSTRAINT block_finish`)
	check(t, err)
	check(t, os.Remove(path))
	qbit.Close()
	check(t, worker.Work(ctx, job))
	dl, err := worker.loadDownload(ctx, id)
	check(t, err)
	if dl.Status != "completed" || dl.BookID == nil || *dl.BookID != committed || dl.QBitHash != "pinned" {
		t.Fatalf("lost committed book: %+v", dl)
	}
}

func TestRecoverMissingAndDiscardedMonitorsAndCleanExtracts(t *testing.T) {
	deps := workerDeps(t)
	client, err := NewClient(t.Context(), deps.Pool, deps)
	check(t, err)
	ctx := t.Context()
	ids := map[string]uuid.UUID{}
	old := time.Now().Add(-48 * time.Hour)
	for _, status := range []string{"queued", "downloading", "importing", "needs_review", "completed", "failed"} {
		id := uuid.New()
		ids[status] = id
		_, err := deps.Pool.Exec(ctx, `INSERT INTO downloads(id, release_title, status, updated_at)
			VALUES ($1, 'Novel', $2, $3)`, id, status, old)
		check(t, err)
		dir := filepath.Join(deps.Config.CacheDir, "extract", id.String())
		check(t, os.MkdirAll(dir, 0o700))
		check(t, os.Chtimes(dir, old, old))
	}
	id := ids["importing"]
	check(t, EnqueueMonitorDownload(ctx, client, id, acquisition.DownloadTag(id)))
	_, err = deps.Pool.Exec(ctx, `UPDATE river_job SET state='discarded', finalized_at=now()`)
	check(t, err)
	recoverer := recoverDownloadsWorker{deps: deps}
	check(t, recoverer.recover(ctx, client))
	check(t, recoverer.recover(ctx, client))
	cleaner := cleanupWorker{deps: deps}
	check(t, cleaner.Work(ctx, nil))
	for status, id := range ids {
		var count int
		check(t, deps.Pool.QueryRow(ctx, `SELECT count(*) FROM river_job WHERE kind='monitor_download'
			AND state='available' AND args->>'tag'=$1`, "spine-"+id.String()).Scan(&count))
		terminal := status == "completed" || status == "failed"
		want := 1
		if terminal || status == "needs_review" {
			want = 0
		}
		if count != want {
			t.Errorf("%s: got %d monitors, want %d", status, count, want)
		}
		_, err := os.Stat(filepath.Join(deps.Config.CacheDir, "extract", id.String()))
		if terminal != errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: unexpected extract stat: %v", status, err)
		}
	}
}

func TestProgressPushSerializesAndFailsClosed(t *testing.T) {
	deps := workerDeps(t)
	ctx := t.Context()
	user, err := deps.Auth.CreateUser(ctx, auth.CreateUserParams{Username: "reader", Password: "password"})
	check(t, err)
	token := "test-token"
	_, err = deps.Auth.UpdateProfile(ctx, user.ID, auth.UpdateProfileParams{HardcoverToken: &token})
	check(t, err)
	bookID := uuid.New()
	_, err = deps.Pool.Exec(ctx, `INSERT INTO books(id,title,sort_title,hardcover_id) VALUES ($1,'A','A',123)`, bookID)
	check(t, err)
	_, err = deps.Pool.Exec(ctx, `INSERT INTO reading_progress(user_id,book_id,percentage) VALUES ($1,$2,0.5)`, user.ID, bookID)
	check(t, err)
	statuses := make(chan int, 5)
	release := make(chan struct{})
	hc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Variables struct {
				Object map[string]int
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		status := body.Variables.Object["status_id"]
		statuses <- status
		if status == hardcover.StatusCurrentlyReading {
			select {
			case <-release:
			case <-time.After(5 * time.Second):
				t.Error("overlapping read timed out")
			}
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"data":{"insert_user_book":{"id":1}}}`)
	}))
	defer hc.Close()
	deps.Hardcover = hardcover.NewClient(hc.URL, "", nil)
	worker := pushHardcoverProgressWorker{deps: deps}
	job := &river.Job[PushHardcoverProgressArgs]{Args: PushHardcoverProgressArgs{UserID: user.ID, BookID: bookID}}
	done := make(chan error, 1)
	go func() { done <- worker.Work(ctx, job) }()
	select {
	case status := <-statuses:
		if status != hardcover.StatusCurrentlyReading {
			t.Fatalf("pushed job payload instead of DB progress: %d", status)
		}
	case err := <-done:
		t.Fatalf("no push: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("no push")
	}
	_, err = deps.Pool.Exec(ctx, `UPDATE reading_progress SET percentage=1`)
	check(t, err)
	var snooze *river.JobSnoozeError
	err = worker.Work(ctx, job)
	close(release)
	if !errors.As(err, &snooze) {
		t.Fatalf("overlapping push not deferred: %v", err)
	}
	check(t, <-done)
	check(t, worker.Work(ctx, job))
	if len(statuses) != 1 || <-statuses != hardcover.StatusRead {
		t.Fatal("retry failed to push latest status")
	}
	_, err = deps.Pool.Exec(ctx, `DELETE FROM reading_progress`)
	check(t, err)
	check(t, worker.Work(ctx, job))
	_, err = deps.Pool.Exec(ctx, `ALTER TABLE reading_progress RENAME TO unavailable`)
	check(t, err)
	if err := worker.Work(ctx, job); err == nil || len(statuses) != 0 {
		t.Fatalf("missing progress or DB failure used payload: %v, pushes=%d", err, len(statuses))
	}
}
