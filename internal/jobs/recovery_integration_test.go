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
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/riverqueue/river"

	"github.com/abs3ntdev/spine/internal/acquisition"
	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/crypto"
	"github.com/abs3ntdev/spine/internal/db"
	"github.com/abs3ntdev/spine/internal/hardcover"
	"github.com/abs3ntdev/spine/internal/kosync"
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

func TestMonitorTagUpgrade(t *testing.T) {
	id := uuid.MustParse("01950242-abc1-7000-8000-000000000001")
	other := uuid.MustParse("01950242-abc2-7000-8000-000000000002")
	const short = "spine-01950242-abc"
	full := "spine-" + id.String()
	legacy := `[{"hash":"old","tags":"books, spine-01950242-abc","progress":0.5}]`
	for _, tc := range []struct {
		name, savedTag, pin  string
		newRow, collision    bool
		query, response      string
		wantStatus, wantHash string
	}{
		{
			name: "persisted monitor", savedTag: short,
			query: "tag=" + short, response: legacy, wantStatus: "downloading", wantHash: "old",
		},
		{
			name:  "missing monitor",
			query: "tag=" + short, response: legacy, wantStatus: "downloading", wantHash: "old",
		},
		{
			name: "new row never tries old prefix", newRow: true, collision: true,
			query: "tag=" + full, response: `[]`, wantStatus: "queued",
		},
		{name: "new row with stale short job", newRow: true, savedTag: short, wantStatus: "failed"},
		{name: "foreign job tag", savedTag: "spine-01234567-abc", wantStatus: "failed"},
		{name: "prefix shared with completed download", collision: true, wantStatus: "failed"},
		{
			name: "missing pin never tries legacy tag", collision: true, pin: "pinned", savedTag: short,
			query: "hashes=pinned", response: `[]`, wantStatus: "queued", wantHash: "pinned",
		},
		{
			name: "hash already pinned by a different download", query: "tag=" + short, wantStatus: "failed",
			response: `[{"hash":"CLAIMED","tags":"spine-01950242-abc"}]`,
		},
		{
			name: "multiple old torrents", query: "tag=" + short, wantStatus: "failed",
			response: `[{"hash":"a","tags":"spine-01950242-abc"},{"hash":"b","tags":"spine-01950242-abc"}]`,
		},
		{
			name: "full tag shares prefix", query: "tag=" + short, wantStatus: "failed",
			response: `[{"hash":"other","tags":"spine-` + other.String() + `"}]`,
		},
		{
			name: "two spine tags", query: "tag=" + short, wantStatus: "failed",
			response: `[{"hash":"other","tags":"spine-01950242-abc, spine-` + other.String() + `"}]`,
		},
		{
			name: "unverified legacy tag", query: "tag=" + short, wantStatus: "failed",
			response: `[{"hash":"unknown"}]`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			deps := workerDeps(t)
			sqlDB := stdlib.OpenDBFromPool(deps.Pool)
			defer sqlDB.Close()
			check(t, goose.DownToContext(ctx, sqlDB, "migrations", 3))
			client, err := NewClient(ctx, deps.Pool, deps)
			check(t, err)
			insert := func(id uuid.UUID, status, hash string) {
				t.Helper()
				_, err := deps.Pool.Exec(
					ctx,
					`INSERT INTO downloads(id, release_title, status, qbit_hash, updated_at)
					 VALUES ($1, 'Novel', $2, $3, now() - interval '2 minutes')`,
					id,
					status,
					hash,
				)
				check(t, err)
			}
			insert(uuid.MustParse("01950242-def3-7000-8000-000000000003"), "completed", "claimed")
			if tc.collision {
				insert(other, "completed", "other")
			}
			if !tc.newRow {
				insert(id, "queued", tc.pin)
			}
			if tc.savedTag != "" {
				check(t, EnqueueMonitorDownload(ctx, client, id, tc.savedTag))
			}
			check(t, db.Migrate(ctx, deps.Pool, deps.Config.DatabaseSchema))
			if tc.newRow {
				insert(id, "queued", tc.pin)
			}
			recoverer := recoverDownloadsWorker{deps: deps}
			check(t, recoverer.recover(ctx, client))
			job := &river.Job[MonitorDownloadArgs]{}
			check(t, deps.Pool.QueryRow(ctx, `SELECT args FROM river_job WHERE kind='monitor_download'`).Scan(&job.Args))

			var requested atomic.Bool
			qbit := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if requested.Swap(true) || tc.query == "" {
					t.Errorf("unexpected poll: %s", r.URL)
				}
				if r.URL.Path != "/api/v2/torrents/info" || r.URL.RawQuery != tc.query {
					t.Errorf("unexpected request: %s", r.URL)
					fmt.Fprint(w, `[]`)
					return
				}
				fmt.Fprint(w, tc.response)
			}))
			defer qbit.Close()
			deps.QBit = acquisition.NewQBitClient(config.QBittorrentConfig{URL: qbit.URL}, nil)
			worker := monitorDownloadWorker{deps: deps}
			err = worker.Work(ctx, job)
			var snooze *river.JobSnoozeError
			if tc.wantStatus == "failed" {
				check(t, err)
			} else if !errors.As(err, &snooze) {
				t.Fatalf("expected monitor to snooze, got %v", err)
			}
			if tc.query != "" && !requested.Load() {
				t.Fatalf("missing request for %s", tc.query)
			}
			dl, err := worker.loadDownload(ctx, id)
			check(t, err)
			if dl.Status != tc.wantStatus || dl.QBitHash != tc.wantHash {
				t.Fatalf("got status %s, hash %q", dl.Status, dl.QBitHash)
			}
		})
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
	bookID := uuid.New()
	_, err = deps.Pool.Exec(ctx, `INSERT INTO books(id,title,sort_title,hardcover_id) VALUES ($1,'A','A',123)`, bookID)
	check(t, err)
	_, err = deps.Pool.Exec(ctx, `INSERT INTO book_hashes(book_id,kosync_hash,kind,variant,metadata_rev)
		VALUES ($1,repeat('a',32),'partial_md5','standard',1)`, bookID)
	check(t, err)
	_, err = deps.Pool.Exec(
		ctx,
		`INSERT INTO reading_progress(user_id,book_id,percentage,status,started_at,updated_at)
		 VALUES ($1,$2,0.94,'reading','2025-01-01 12:00Z','2025-01-01 13:00Z')`,
		user.ID,
		bookID,
	)
	check(t, err)
	statuses := make(chan int, 5)
	type readInput struct {
		Pages      int    `json:"progress_pages"`
		StartedAt  string `json:"started_at"`
		FinishedAt string `json:"finished_at"`
	}
	reads := make(chan readInput, 5)
	release := make(chan struct{})
	hc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			t.Error("push did not use reader's token")
		}
		var body struct {
			Variables struct {
				Object map[string]int
				Read   *readInput
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		if read := body.Variables.Read; read != nil {
			reads <- *read
			fmt.Fprint(w, `{"data":{"insert_user_book_read":{"id":2}}}`)
			return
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
		fmt.Fprint(w, `{"data":{"insert_user_book":{"id":1}}}`)
	}))
	defer hc.Close()
	deps.Hardcover = hardcover.NewClient(hc.URL, "metadata-token", nil)
	worker := pushHardcoverProgressWorker{deps: deps}
	job := &river.Job[PushHardcoverProgressArgs]{Args: PushHardcoverProgressArgs{UserID: user.ID, BookID: bookID}}
	// Never fall back to the server's metadata token for a personal mutation.
	check(t, worker.Work(ctx, job))
	if len(statuses) != 0 {
		t.Fatal("pushed without a user token")
	}
	_, err = deps.Auth.UpdateProfile(ctx, user.ID, auth.UpdateProfileParams{HardcoverToken: &token})
	check(t, err)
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
	// Both local midnight and the later started_at fall on Jan 1 in UTC.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/stats/koreader/pages", strings.NewReader(`{
		"device_id":"reader", "document":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "pages":[],
		"summary":{"status":"complete","modified":"2025-01-02","utc_offset_minutes":840}}`))
	req.Header.Set("x-auth-user", "reader")
	req.Header.Set("x-auth-key", auth.MD5Hex("password"))
	resp := httptest.NewRecorder()
	kosync.NewHandler(deps.Pool, deps.Auth, nil, nil).Routes().ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatal(resp.Body.String())
	}
	var snooze *river.JobSnoozeError
	err = worker.Work(ctx, job)
	close(release)
	if !errors.As(err, &snooze) {
		t.Fatalf("overlapping push not deferred: %v", err)
	}
	check(t, <-done)
	_, err = deps.Pool.Exec(ctx, `UPDATE books SET page_count=300 WHERE id=$1`, bookID)
	check(t, err)
	checkPush := func(status int, want readInput) {
		t.Helper()
		check(t, worker.Work(ctx, job))
		if len(statuses) != 1 || len(reads) != 1 {
			t.Fatalf("want one status and read, got %d and %d", len(statuses), len(reads))
		}
		if got := <-statuses; got != status {
			t.Errorf("pushed status %d, want %d", got, status)
		}
		if got := <-reads; got != want {
			t.Errorf("pushed read %+v, want %+v", got, want)
		}
	}
	checkPush(hardcover.StatusRead, readInput{Pages: 300, FinishedAt: "2025-01-02"})

	// A stale job must follow the restart and the next, ordinary finish.
	job.Args.Percentage = 1
	today := time.Now().Format(time.DateOnly)
	_, err = deps.Library.SetManualProgress(ctx, user.ID, bookID, 0.12, "reading")
	check(t, err)
	checkPush(hardcover.StatusCurrentlyReading, readInput{Pages: 36, StartedAt: today})
	_, err = deps.Library.SetManualProgress(ctx, user.ID, bookID, 1, "finished")
	check(t, err)
	checkPush(hardcover.StatusRead, readInput{Pages: 300, FinishedAt: today})
	// A late retry, or reopening the book, must keep the day it was finished.
	_, err = deps.Pool.Exec(ctx, `UPDATE reading_progress SET finished_at=$1`,
		time.Date(2025, 3, 4, 23, 50, 0, 0, time.Local))
	check(t, err)
	checkPush(hardcover.StatusRead, readInput{Pages: 300, FinishedAt: "2025-03-04"})
	_, err = deps.Pool.Exec(ctx, `UPDATE books SET page_count=NULL`)
	check(t, err)
	check(t, worker.Work(ctx, job))
	if status := <-statuses; status != hardcover.StatusRead || len(reads) != 0 {
		t.Errorf("without a page count: status %d and %d reads, want only a finished status", status, len(reads))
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
