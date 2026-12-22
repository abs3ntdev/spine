//go:build integration

package integration_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/abs3ntdev/spine/internal/api"
	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/crypto"
	"github.com/abs3ntdev/spine/internal/db"
	"github.com/abs3ntdev/spine/internal/hardcover"
	"github.com/abs3ntdev/spine/internal/jobs"
	"github.com/abs3ntdev/spine/internal/kosync"
	"github.com/abs3ntdev/spine/internal/library"
)

func TestSyncState(t *testing.T) {
	adminURL := os.Getenv("TEST_POSTGRES_URL")
	if adminURL == "" {
		t.Skip("TEST_POSTGRES_URL is not set")
	}
	ctx := t.Context()
	url, _ := createIsolatedDatabase(t, ctx, adminURL)
	pool, err := db.Open(ctx, url, "public")
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	require.NoError(t, db.Migrate(ctx, pool, "public"))

	hc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"data":{"me":[{"user_books":[{"book_id":42,"status_id":3}]}]}}`)
	}))
	t.Cleanup(hc.Close)
	log := slog.Default()
	cfg := &config.Config{DatabaseSchema: "public", Auth: config.AuthConfig{SessionTTLHours: 1}}
	authSvc := auth.NewService(pool, crypto.NewBox("sync-state-integration-secret-key"), cfg.Auth, log)
	hcClient := hardcover.NewClient(hc.URL, "", log)
	// Keep workers stopped so we can inspect exactly what got enqueued.
	queue, err := jobs.NewClient(ctx, pool, jobs.Deps{Config: cfg})
	require.NoError(t, err)
	router := api.NewServer(api.ServerParams{
		Config: cfg, Pool: pool, Auth: authSvc, Log: log, River: queue, Hardcover: hcClient,
		Library: library.NewService(pool, cfg, hcClient, log),
		KOSync:  kosync.NewHandler(pool, authSvc, log, nil),
	}).Router()

	var cookie *http.Cookie
	request := func(method, path string, payload any) *httptest.ResponseRecorder {
		body, err := json.Marshal(payload)
		if err != nil {
			panic(err)
		}
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-auth-user", "reader")
		req.Header.Set("x-auth-key", auth.MD5Hex("reader-password"))
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	setup := request("POST", "/api/v1/auth/setup", map[string]string{
		"username": "reader", "display_name": "Reader", "password": "reader-password",
	})
	require.Equal(t, 201, setup.Code, setup.Body.String())
	cookie = setup.Result().Cookies()[0]
	user, err := authSvc.GetUserByUsername(ctx, "reader")
	require.NoError(t, err)
	exec := func(t *testing.T, sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	book := func(t *testing.T, hash string) uuid.UUID {
		t.Helper()
		id := uuid.New()
		exec(t, `INSERT INTO books(id,title,sort_title) VALUES ($1,$2,$2)`, id, hash)
		exec(t, `INSERT INTO book_hashes(kosync_hash,book_id,kind,variant,metadata_rev)
			VALUES ($1,$2,'partial_md5','standard',1)`, hash, id)
		return id
	}

	for _, action := range []string{"manual", "manual reading", "bulk", "import"} {
		t.Run(action, func(t *testing.T) {
			id := book(t, action)
			exec(t, `INSERT INTO reading_progress (user_id,book_id,progress_locator,position_json,
				spine_index,char_offset,true_percentage,chapter_title,context_snippet,device_id)
				VALUES ($1,$2,'old','{"xpath":"old"}',1,23,0.7,'title','snippet','tablet')`, user.ID, id)
			device, status := "web", "finished"
			var resp *httptest.ResponseRecorder
			switch action {
			case "manual":
				resp = request("POST", "/api/v1/books/"+id.String()+"/progress", map[string]any{"percentage": 1})
			case "manual reading":
				status = "reading"
				exec(t, `UPDATE reading_progress SET status='reading', percentage=0.7 WHERE book_id=$1`, id)
				resp = request("POST", "/api/v1/books/"+id.String()+"/progress", map[string]any{
					"status": status, "percentage": 0.25,
				})
			case "bulk":
				resp = request("POST", "/api/v1/books/bulk", map[string]any{
					"action": "set_status", "status": "finished", "book_ids": []uuid.UUID{id, id, uuid.New()},
				})
				require.JSONEq(t, `{"affected":1}`, resp.Body.String())
			case "import":
				device = "hardcover"
				exec(t, `UPDATE books SET hardcover_id=42 WHERE id=$1`, id)
				patch := request("PATCH", "/api/v1/me", map[string]string{"hardcover_token": "test-token"})
				require.Equal(t, 200, patch.Code, patch.Body.String())
				resp = request("POST", "/api/v1/me/hardcover/import-status", nil)
			}
			require.Equal(t, 200, resp.Code, resp.Body.String())
			var cleared bool
			err := pool.QueryRow(ctx, `SELECT progress_locator='' AND position_json IS NULL
				AND spine_index IS NULL AND char_offset IS NULL AND true_percentage IS NULL
				AND chapter_title='' AND context_snippet='' AND status=$3 AND device_id=$2
				FROM reading_progress WHERE book_id=$1`, id, device, status).Scan(&cleared)
			require.NoError(t, err)
			require.True(t, cleared)
		})
	}

	t.Run("manual and bulk hold preserve rich positions through resume", func(t *testing.T) {
		id := book(t, "hold")
		exec(t, `INSERT INTO reading_progress(user_id,book_id,status,percentage,started_at,progress_locator,
			position_json,device,device_id,spine_index,char_offset,true_percentage,chapter_title,context_snippet)
			VALUES ($1,$2,'reading',0.96,now(),'/p','{"xpath":"/p"}','Kobo','tablet',1,23,0.4,'c','snippet')`, user.ID, id)
		for i, status := range []string{"on_hold", "reading", "on_hold", "reading"} {
			var resp *httptest.ResponseRecorder
			if i == 0 || i == 3 {
				// Clients may include a default or rounded percentage when toggling status.
				resp = request("POST", "/api/v1/books/"+id.String()+"/progress", map[string]any{
					"status": status, "percentage": 0.05,
				})
			} else {
				resp = request("POST", "/api/v1/books/bulk", map[string]any{
					"action": "set_status", "status": status, "book_ids": []uuid.UUID{id},
				})
			}
			require.Equal(t, 200, resp.Code, resp.Body.String())
			var preserved bool
			err := pool.QueryRow(ctx, `SELECT status=$2 AND percentage=0.96 AND finished_at IS NULL
				AND progress_locator='/p' AND position_json='{"xpath":"/p"}' AND device='Kobo' AND device_id='tablet'
				AND spine_index=1 AND char_offset=23 AND true_percentage=0.4 AND chapter_title='c' AND context_snippet='snippet'
				FROM reading_progress WHERE book_id=$1`, id, status).Scan(&preserved)
			require.NoError(t, err)
			require.True(t, preserved)
			var jobs int
			err = pool.QueryRow(ctx, `SELECT count(*) FROM river_job WHERE kind='push_hardcover_progress'
				AND (args->>'book_id')::uuid=$1`, id).Scan(&jobs)
			require.NoError(t, err)
			require.Zero(t, jobs)
		}
	})

	t.Run("offline batch through alias cannot cross reset or reread", func(t *testing.T) {
		id := book(t, "online")
		exec(t, `INSERT INTO book_hashes(kosync_hash,book_id,kind,variant,metadata_rev)
			VALUES ('offline',$1,'partial_md5','picco',1)`, id)
		push := func(pct float64) {
			t.Helper()
			resp := request("PUT", "/syncs/progress", map[string]any{"document": "online", "percentage": pct})
			require.Equal(t, 200, resp.Code, resp.Body.String())
			var ack struct{ Accepted bool }
			decodeJSON(t, resp.Body, &ack)
			require.True(t, ack.Accepted)
		}
		batch := func(want float64) {
			t.Helper()
			resp := request("PUT", "/api/v1/progress/batch", map[string]any{"items": []map[string]any{{
				"document": "OFFLINE", "percentage": 0.7, "timestamp": time.Now().Unix() - 120,
			}}})
			require.Equal(t, 200, resp.Code, resp.Body.String())
			var pct float64
			err := pool.QueryRow(ctx, `SELECT percentage FROM reading_progress
				WHERE book_id=$1 AND status='reading'`, id).Scan(&pct)
			require.NoError(t, err)
			require.Equal(t, want, pct)
		}
		push(0.35)
		batch(0.7)
		push(0.98)
		push(0.12)
		batch(0.12)
		// A different book has no earlier restart to mask the manual barrier.
		id = book(t, "manual-reset")
		exec(t, `UPDATE book_hashes SET book_id=$1 WHERE kosync_hash IN ('online','offline')`, id)
		resp := request("POST", "/api/v1/books/"+id.String()+"/progress", map[string]any{"status": "unread"})
		require.Equal(t, 200, resp.Code, resp.Body.String())
		push(0.15)
		batch(0.15)
	})

	t.Run("bulk reading", func(t *testing.T) {
		id := book(t, "restart")
		high, low := book(t, "near-end"), book(t, "first-page")
		exec(t, `INSERT INTO reading_progress(user_id,book_id,percentage,status,started_at,finished_at,
			progress_locator,position_json,device,device_id,spine_index,char_offset,
			true_percentage,chapter_title,context_snippet)
			SELECT $1, book_id, pct, status, now(), CASE WHEN status='finished' THEN now() END,
			       '/p','{"xpath":"/p"}','Kobo','tablet',1,23,0.7,'title','snippet'
			FROM (VALUES ($2::uuid,0.96,'finished'), ($3::uuid,0.96,'reading'), ($4::uuid,0.005,'reading'))
			AS books(book_id,pct,status)`, user.ID, id, high, low)
		position := func(bookID uuid.UUID) string {
			t.Helper()
			var state string
			err := pool.QueryRow(ctx, `SELECT (to_jsonb(rp) - 'updated_at')::text
				FROM reading_progress rp WHERE user_id=$1 AND book_id=$2`, user.ID, bookID).Scan(&state)
			require.NoError(t, err)
			return state
		}
		beforeHigh, beforeLow := position(high), position(low)
		resp := request("POST", "/api/v1/books/bulk", map[string]any{
			"action": "set_status", "status": "reading", "book_ids": []uuid.UUID{id, id, high, low},
		})
		require.Equal(t, 200, resp.Code, resp.Body.String())
		require.JSONEq(t, `{"affected":3}`, resp.Body.String())
		require.JSONEq(t, beforeHigh, position(high))
		require.JSONEq(t, beforeLow, position(low))
		var pct float64
		err := pool.QueryRow(ctx, `SELECT percentage FROM reading_progress
			WHERE book_id=$1 AND status='reading' AND finished_at IS NULL AND device_id='web'
			AND progress_locator='' AND position_json IS NULL AND spine_index IS NULL AND char_offset IS NULL
			AND true_percentage IS NULL AND chapter_title='' AND context_snippet=''`, id).Scan(&pct)
		require.NoError(t, err)
		require.Equal(t, 0.05, pct)
		for _, bookID := range []uuid.UUID{id, high, low} {
			var events, pushes int
			err = pool.QueryRow(ctx, `SELECT
				(SELECT count(*) FROM progress_events e WHERE e.book_id=rp.book_id AND e.accepted
				 AND e.percentage=rp.percentage AND e.progress_locator=rp.progress_locator),
				(SELECT count(*) FROM river_job WHERE kind='push_hardcover_progress'
				 AND (args->>'book_id')::uuid=rp.book_id AND (args->>'percentage')::float8=rp.percentage)
				FROM reading_progress rp WHERE book_id=$1`, bookID).Scan(&events, &pushes)
			require.NoError(t, err)
			require.Equal(t, 1, events)
			require.Equal(t, 1, pushes)
		}
	})

	// Hold the first request after its write but before commit. Wait for actual
	// PostgreSQL lock waits, rather than assuming a delay is long enough.
	overlap := func(t *testing.T, gate string, first, second func() *httptest.ResponseRecorder) []*httptest.ResponseRecorder {
		t.Helper()
		tx, err := pool.Begin(ctx)
		require.NoError(t, err)
		defer tx.Rollback(ctx)
		_, err = tx.Exec(ctx, gate)
		require.NoError(t, err)
		responses := make([]*httptest.ResponseRecorder, 2)
		done := make(chan struct{}, 2)
		for i, run := range []func() *httptest.ResponseRecorder{first, second} {
			go func() {
				responses[i] = run()
				done <- struct{}{}
			}()
			require.Eventually(t, func() bool {
				var waiting int
				err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
					WHERE datname=current_database() AND wait_event_type='Lock'`).Scan(&waiting)
				return err == nil && waiting+len(done) >= i+1
			}, 5*time.Second, 10*time.Millisecond)
		}
		require.Zero(t, len(done), "a later write committed while the earlier revision was still invisible")
		require.NoError(t, tx.Commit(ctx))
		for range responses {
			<-done
		}
		return responses
	}
	for _, doc := range []string{"linked", "sideload"} {
		t.Run("first pushes "+doc, func(t *testing.T) {
			alias := "SideLoad"
			if doc == "linked" {
				id := book(t, doc)
				alias = "picco"
				exec(t, `INSERT INTO book_hashes(kosync_hash,book_id,kind,variant,metadata_rev)
					VALUES ($1,$2,'partial_md5','picco',1)`, alias, id)
			}
			put := func(hash string, pct float64) *httptest.ResponseRecorder {
				return request("PUT", "/syncs/progress", map[string]any{"document": hash, "percentage": pct})
			}
			responses := overlap(t, `LOCK TABLE progress_events IN SHARE MODE`,
				func() *httptest.ResponseRecorder { return put(doc, 0.6) },
				func() *httptest.ResponseRecorder { return put(alias, 0) })
			get := request("GET", "/syncs/progress/"+doc, nil)
			var progress map[string]any
			decodeJSON(t, get.Body, &progress)
			require.Equal(t, 0.6, progress["percentage"])
			for i, resp := range responses {
				require.Equal(t, 200, resp.Code, resp.Body.String())
				var result map[string]any
				decodeJSON(t, resp.Body, &result)
				require.Equal(t, progress["timestamp"], result["timestamp"])
				require.Equal(t, i == 0, result["accepted"])
			}
			var noop map[string]any
			decodeJSON(t, put(doc, 0.6).Body, &noop)
			require.Equal(t, true, noop["accepted"])
		})
	}

	bookmark := map[string]any{"items": []any{map[string]any{"id": "0123456789abcdef", "xpath": "/p", "percentage": 0.4}}}
	t.Run("tombstone replay", func(t *testing.T) {
		path := "/api/v1/bookmarks/replay"
		deleted := map[string]any{"items": []any{map[string]any{"id": "0123456789abcdef", "deleted": 1}}}
		for _, body := range []any{bookmark, deleted, bookmark} {
			resp := request("PUT", path, body)
			require.Equal(t, 200, resp.Code, resp.Body.String())
		}
		var page struct{ Items []map[string]any }
		decodeJSON(t, request("GET", path, nil).Body, &page)
		require.Len(t, page.Items, 1)
		require.Equal(t, float64(1), page.Items[0]["deleted"])
	})

	t.Run("web delete cannot overtake device revision", func(t *testing.T) {
		id := book(t, "cursor")
		bmID := uuid.New()
		exec(t, `INSERT INTO bookmarks(id,user_id,book_id,document_hash,bookmark_id)
			VALUES ($1,$2,$3,'cursor','1111111111111111')`, bmID, user.ID, id)
		exec(t, `CREATE FUNCTION pause_insert() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN PERFORM pg_advisory_xact_lock(1234); RETURN NEW; END $$;
			CREATE TRIGGER pause_insert AFTER INSERT ON bookmarks FOR EACH ROW EXECUTE FUNCTION pause_insert()`)
		responses := overlap(t, `SELECT pg_advisory_xact_lock(1234)`,
			func() *httptest.ResponseRecorder { return request("PUT", "/api/v1/bookmarks/cursor", bookmark) },
			func() *httptest.ResponseRecorder {
				return request("DELETE", "/api/v1/books/"+id.String()+"/bookmarks/"+bmID.String(), nil)
			})
		for _, resp := range responses {
			require.Equal(t, 2, resp.Code/100, resp.Body.String())
		}
		var page struct{ Items []map[string]any }
		decodeJSON(t, request("GET", "/api/v1/bookmarks/cursor", nil).Body, &page)
		require.Len(t, page.Items, 2)
		require.Equal(t, "0123456789abcdef", page.Items[0]["id"])
		require.Equal(t, float64(1), page.Items[1]["deleted"])
	})

	t.Run("conflicting hash", func(t *testing.T) {
		resp := request("PUT", "/syncs/progress", map[string]any{"document": "Conflict", "percentage": 0.6})
		require.Equal(t, 200, resp.Code)
		book(t, "conflict")
		other := book(t, "other")
		link := request("POST", "/api/v1/kosync/unlinked/Conflict/link", map[string]any{"book_id": other})
		require.Equal(t, 409, link.Code, link.Body.String())
		var intact bool
		err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM unlinked_kosync_progress WHERE lower(document_hash)='conflict')
			AND NOT EXISTS(SELECT FROM reading_progress WHERE book_id=$1)`, other).Scan(&intact)
		require.NoError(t, err)
		require.True(t, intact)
	})
}
