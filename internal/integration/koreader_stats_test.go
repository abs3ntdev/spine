//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/kosync"
	"github.com/abs3ntdev/spine/internal/library"
	"github.com/abs3ntdev/spine/internal/model"
)

func TestKOReaderStats(t *testing.T) {
	ctx := t.Context()
	pool := accessPool(t)
	svc := auth.NewService(pool, nil, config.AuthConfig{}, nil)
	user, err := svc.CreateInitialAdmin(ctx, auth.CreateUserParams{Username: "reader", Password: "reader-pass"})
	require.NoError(t, err)
	lib := library.NewService(pool, &config.Config{}, nil, nil)
	notifications := map[uuid.UUID][]float64{}
	hook := func(ctx context.Context, reader *model.User, id uuid.UUID, pct float64) {
		require.Equal(t, user.ID, reader.ID)
		if pct == 1 {
			// A different connection must already see the new status.
			progress, err := lib.GetReadingProgress(ctx, reader.ID, id)
			require.NoError(t, err)
			require.NotNil(t, progress)
			require.Equal(t, "finished", progress.Status)
		}
		notifications[id] = append(notifications[id], pct)
	}
	router := kosync.NewHandler(pool, svc, nil, hook).Routes()
	const endpoint = "/api/v1/stats/koreader"
	type object = map[string]any
	request := func(t *testing.T, method, path string, payload object, want int) string {
		t.Helper()
		body, err := json.Marshal(payload)
		require.NoError(t, err)
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-auth-user", "reader")
		req.Header.Set("x-auth-key", auth.MD5Hex("reader-pass"))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, want, w.Code, w.Body.String())
		return w.Body.String()
	}
	post := func(t *testing.T, payload object, want int) string {
		t.Helper()
		return request(t, http.MethodPost, endpoint, payload, want)
	}
	book := func(t *testing.T, hashes ...string) uuid.UUID {
		t.Helper()
		var id uuid.UUID
		err := pool.QueryRow(ctx, `INSERT INTO books(title,sort_title) VALUES ('My title','title') RETURNING id`).Scan(&id)
		require.NoError(t, err)
		for _, hash := range hashes {
			_, err := pool.Exec(ctx, `INSERT INTO book_hashes(book_id,kosync_hash,kind,variant,metadata_rev)
				VALUES ($1,$2,'partial_md5','standard',1)`, id, hash)
			require.NoError(t, err)
		}
		return id
	}
	// The clocks fall back at 06:00 UTC on November 2nd in New York.
	start := time.Date(2025, time.November, 2, 5, 30, 0, 0, time.UTC).Unix()
	page := func(at int64, seconds int) object {
		return object{"start_time": at, "duration": seconds, "page": 90, "total_pages": 90}
	}
	payload := func(doc string) object {
		return object{
			"version": 1, "timezone": "America/New_York",
			"book":  object{"md5": doc, "title": "A book", "authors": "An author"},
			"pages": []object{page(start, 30)},
		}
	}
	complete := object{"status": "complete", "modified": "2025-11-02"}

	t.Run("device authentication and atomic validation", func(t *testing.T) {
		doc := strings.Repeat("a", 32)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, endpoint, nil))
		require.Equal(t, http.StatusUnauthorized, w.Code)
		for _, bad := range []object{
			{"version": 2}, {"timezone": "Not/AZone"}, {"timezone": "Local"}, {"timezone": ""},
			{"summary": nil}, {"summary": object{"status": "complete", "modified": "2025-02-29"}},
			{"summary": object{"status": "complete", "modified": "2099-12-31"}},
			{"book": object{"md5": "../bad", "title": "title", "authors": nil}},
			{"book": object{"md5": doc, "title": strings.Repeat("x", 4097), "authors": nil}},
			{"pages": []object{}}, {"pages": []object{page(start, 1), page(start+60, 86401)}},
			{"pages": []object{page(time.Now().Unix()+600, 1)}},
			{"pages": []object{{"start_time": start, "total_pages": 1, "duration": 30}}},
			{"pages": []object{{"start_time": start, "page": 1, "total_pages": 1, "duration": 1.5}}},
		} {
			p := payload(doc)
			for k, v := range bad {
				p[k] = v
			}
			post(t, p, 400)
		}
		var n int
		require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM reading_sessions WHERE document_hash=$1`, doc).Scan(&n))
		require.Zero(t, n)
	})

	t.Run("history merges aliases, grows once and preserves a real position", func(t *testing.T) {
		doc, alias := strings.Repeat("b", 32), strings.Repeat("c", 32)
		id := book(t, doc, alias)
		_, err := pool.Exec(ctx, `INSERT INTO reading_progress(user_id,book_id,percentage,device_id,progress_locator,
			position_json,status,updated_at) VALUES ($1,$2,0.45,'reader','/body/p[1]','{"page":17}',
			'reading','2025-11-03 04:30Z')`, user.ID, id)
		require.NoError(t, err)
		p := payload(doc)
		p["pages"] = []object{page(start, 30), page(start, 10), page(start+3600, 60)}
		want := fmt.Sprintf(`{"version":1,"document":"%s","accepted":3,"records":2}`, doc)
		require.JSONEq(t, want, post(t, p, 200))
		p = payload(alias)
		p["pages"] = []object{page(start, 40)}
		p["summary"] = object{"status": "abandoned", "modified": "2025-11-02"}
		post(t, p, 200)
		var status string
		require.NoError(t, pool.QueryRow(ctx, `SELECT status FROM reading_progress WHERE book_id=$1`, id).Scan(&status))
		require.Equal(t, "reading", status)
		p["summary"] = complete
		post(t, p, 200)
		p["summary"] = object{"status": "complete", "modified": "2025-12-01"}
		post(t, p, 200)
		post(t, payload(doc), 200)
		require.Equal(t, []float64{1}, notifications[id])
		var valid bool
		err = pool.QueryRow(ctx, `SELECT count(*)=2 AND sum(seconds)=100
			AND array_agg(utc_offset_minutes ORDER BY started_at)=ARRAY[-240,-300]
			AND bool_and(ended_at=started_at+seconds*interval '1 second')
			FROM reading_sessions WHERE book_id=$1 AND user_id=$2`, id, user.ID).Scan(&valid)
		require.NoError(t, err)
		require.True(t, valid)
		err = pool.QueryRow(ctx, `SELECT status='finished' AND finished_at=to_timestamp($2)
			AND device_id='reader' AND percentage=0.45 AND progress_locator='/body/p[1]'
			AND position_json='{"page":17}' AND updated_at='2025-11-03 04:30Z'
			FROM reading_progress WHERE book_id=$1`, id, start).Scan(&valid)
		require.NoError(t, err)
		require.True(t, valid)
	})

	t.Run("manual changes and accepted rereads after local midnight win", func(t *testing.T) {
		doc := strings.Repeat("d", 32)
		id := book(t, doc)
		_, err := lib.SetManualProgress(ctx, user.ID, id, 0, "unread")
		require.NoError(t, err)
		p := payload(doc)
		p["summary"] = complete
		post(t, p, 200)
		progress, err := lib.GetReadingProgress(ctx, user.ID, id)
		require.NoError(t, err)
		require.Equal(t, "unread", progress.Status)
		for i, accepted := range []bool{true, false} {
			doc := strings.Repeat([]string{"e", "f"}[i], 32)
			id := book(t, doc)
			_, err := pool.Exec(ctx, `INSERT INTO progress_events(user_id,book_id,document_hash,percentage,accepted,created_at)
				VALUES ($1,$2,$3,0.1,$4,'2025-11-03 05:00Z')`, user.ID, id, doc, accepted)
			require.NoError(t, err)
			p := payload(doc)
			// 23:30 in New York is already the next day in UTC. The first
			// session advances finished_at, but not the reader's completion day.
			p["pages"] = []object{page(start+23*3600, 30)}
			p["summary"] = complete
			post(t, p, 200)
			progress, err := lib.GetReadingProgress(ctx, user.ID, id)
			require.NoError(t, err)
			if accepted {
				require.Nil(t, progress)
				require.Empty(t, notifications[id])
			} else {
				require.NotNil(t, progress)
				require.Equal(t, "finished", progress.Status)
				var day time.Time
				err := pool.QueryRow(ctx, `SELECT koreader_finished_on FROM reading_progress
					WHERE book_id=$1 AND koreader_finished_at=finished_at`, id).Scan(&day)
				require.NoError(t, err)
				require.Equal(t, "2025-11-02", day.Format(time.DateOnly))
				require.Equal(t, []float64{1}, notifications[id])
			}
		}
	})

	t.Run("newer page activity survives stale companion history", func(t *testing.T) {
		doc := strings.Repeat("5", 32)
		id := book(t, doc)
		request(t, http.MethodPost, endpoint+"/pages", object{
			"document": doc, "device_id": "reader", "pages": []object{{
				"start_time": start + 86400, "page": 2, "total_pages": 90, "duration": 3, "utc_offset_minutes": -300,
			}},
		}, 200)
		p := payload(doc)
		p["summary"] = complete
		post(t, p, 200)
		progress, err := lib.GetReadingProgress(ctx, user.ID, id)
		require.NoError(t, err)
		require.Nil(t, progress)
		require.Empty(t, notifications[id])
	})

	t.Run("same-day manual choice wins even late on a 25-hour day", func(t *testing.T) {
		doc := strings.Repeat("3", 32)
		id := book(t, doc)
		_, err := lib.SetManualProgress(ctx, user.ID, id, 0, "unread")
		require.NoError(t, err)
		for _, q := range []string{
			`UPDATE reading_progress SET updated_at='2025-11-03 04:30Z' WHERE book_id=$1`,
			`UPDATE progress_events SET created_at='2025-11-03 04:30Z' WHERE book_id=$1`,
		} {
			_, err := pool.Exec(ctx, q, id)
			require.NoError(t, err)
		}
		p := payload(doc)
		p["summary"] = complete
		post(t, p, 200)
		progress, err := lib.GetReadingProgress(ctx, user.ID, id)
		require.NoError(t, err)
		require.Equal(t, "unread", progress.Status)
		require.Empty(t, notifications[id])
		p["summary"] = object{"status": "complete", "modified": "2025-11-03"}
		post(t, p, 200)
		require.Equal(t, []float64{1}, notifications[id])
	})

	t.Run("near-end position sync keeps completion but restart beats replay", func(t *testing.T) {
		doc := strings.Repeat("4", 32)
		id := book(t, doc)
		put := func(pct float64, locator string) {
			t.Helper()
			request(t, http.MethodPut, "/syncs/progress", object{
				"document": doc, "percentage": pct, "progress": locator, "device_id": "reader",
			}, 200)
		}
		put(0.94, "/body/p[1]")
		p := payload(doc)
		p["timezone"] = "UTC"
		p["summary"] = object{"status": "complete", "modified": time.Now().UTC().Format(time.DateOnly)}
		post(t, p, 200)
		before, err := lib.GetReadingProgress(ctx, user.ID, id)
		require.NoError(t, err)
		require.Equal(t, "finished", before.Status)
		require.Equal(t, 0.94, before.Percentage)
		require.Equal(t, "/body/p[1]", before.ProgressLocator)
		put(0.94, "/body/p[2]")
		after, err := lib.GetReadingProgress(ctx, user.ID, id)
		require.NoError(t, err)
		require.Equal(t, "finished", after.Status)
		require.Equal(t, before.FinishedAt, after.FinishedAt)
		require.Equal(t, "/body/p[2]", after.ProgressLocator)
		require.Equal(t, []float64{0.94, 1}, notifications[id])
		put(0.12, "/body/p[3]")
		post(t, p, 200)
		restarted, err := lib.GetReadingProgress(ctx, user.ID, id)
		require.NoError(t, err)
		require.Equal(t, "reading", restarted.Status)
		require.Nil(t, restarted.FinishedAt)
		require.Equal(t, []float64{0.94, 1, 0.12}, notifications[id])
	})

	t.Run("unknown book remains linkable and its history survives retry", func(t *testing.T) {
		doc := strings.Repeat("1", 32)
		p := payload(doc)
		post(t, p, 200)
		p["summary"] = complete
		post(t, p, 200)
		var valid bool
		err := pool.QueryRow(ctx, `SELECT count(*)=1 AND bool_and(s.book_id IS NULL AND s.seconds=30
			AND u.title_hint='A book' AND u.authors_hint='An author' AND u.percentage=1)
			FROM reading_sessions s JOIN unlinked_kosync_progress u USING(user_id,document_hash)
			WHERE s.user_id=$1 AND s.document_hash=$2`, user.ID, doc).Scan(&valid)
		require.NoError(t, err)
		require.True(t, valid)
	})

	t.Run("case-insensitive sideload match keeps a device position", func(t *testing.T) {
		doc := strings.Repeat("a1", 16)
		_, err := pool.Exec(ctx, `INSERT INTO unlinked_kosync_progress
			(user_id,document_hash,percentage,device_id,title_hint,progress_locator,updated_at)
			VALUES ($1,upper($2),0.4,'koreader-history','Original','/body/p[2]','2025-10-01 00:00Z')`, user.ID, doc)
		require.NoError(t, err)
		p := payload(doc)
		p["summary"] = complete
		post(t, p, 200)
		var valid bool
		err = pool.QueryRow(ctx, `SELECT count(*)=1 AND bool_and(percentage=0.4 AND title_hint='Original'
			AND authors_hint='An author' AND updated_at='2025-10-01 00:00Z' AND progress_locator='/body/p[2]')
			FROM unlinked_kosync_progress WHERE lower(document_hash)=$1`, doc).Scan(&valid)
		require.NoError(t, err)
		require.True(t, valid)
	})

	t.Run("limit applies to the merged book, not just each request", func(t *testing.T) {
		doc := strings.Repeat("2", 32)
		p := payload(doc)
		pages := make([]object, 20000)
		for i := range pages {
			pages[i] = page(start+int64(i), 1)
		}
		p["pages"] = append(pages, pages[0])
		post(t, p, 400)
		p["pages"] = pages
		post(t, p, 200)
		post(t, p, 200)
		p["pages"] = []object{page(start, 99), page(start+20000, 1)}
		post(t, p, 400)
		var seconds int
		err := pool.QueryRow(ctx, `SELECT sum(seconds) FROM reading_sessions WHERE document_hash=$1`, doc).Scan(&seconds)
		require.NoError(t, err)
		require.Equal(t, 20000, seconds)
	})
}
