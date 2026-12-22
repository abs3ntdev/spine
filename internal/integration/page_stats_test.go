//go:build integration

package integration_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/abs3ntdev/spine/internal/api"
	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/crypto"
	"github.com/abs3ntdev/spine/internal/kosync"
	"github.com/abs3ntdev/spine/internal/library"
	"github.com/abs3ntdev/spine/internal/model"
)

func TestPageStats(t *testing.T) {
	ctx := t.Context()
	pool := accessPool(t)
	cfg := &config.Config{Auth: config.AuthConfig{SessionTTLHours: 1}}
	log := slog.Default()
	svc := auth.NewService(pool, crypto.NewBox("pages-integration-test-key"), cfg.Auth, log)
	lib := library.NewService(pool, cfg, nil, log)
	var notifications atomic.Int32
	hook := func(ctx context.Context, user *model.User, id uuid.UUID, pct float64) {
		progress, err := lib.GetReadingProgress(ctx, user.ID, id)
		if err != nil || progress == nil || (progress.Status == "finished") != (pct == 1) {
			t.Errorf("notification disagrees with committed progress: %+v, %v, %f", progress, err, pct)
		}
		notifications.Add(1)
	}
	server := httptest.NewServer(api.NewServer(api.ServerParams{
		Config: cfg, Pool: pool, Auth: svc, Log: log, Library: lib,
		KOSync: kosync.NewHandler(pool, svc, log, hook),
	}).Router())
	t.Cleanup(server.Close)
	web := newCookieClient(t)
	type object = map[string]any
	setup := doJSON(t, web, "POST", server.URL+"/api/v1/auth/setup", object{
		"username": "reader", "display_name": "Reader", "password": "reader-password",
	}, nil)
	assertStatus(t, setup, 201)
	setup.Body.Close()
	user, err := svc.GetUserByUsername(ctx, "reader")
	require.NoError(t, err)
	device := map[string]string{"x-auth-user": "reader", "x-auth-key": auth.MD5Hex("reader-password")}
	const path = "/api/v1/stats/koreader/pages"
	request := func(t *testing.T, method, endpoint string, body object, want int) string {
		t.Helper()
		resp := doJSON(t, server.Client(), method, server.URL+endpoint, body, device)
		defer resp.Body.Close()
		assertStatus(t, resp, want)
		raw, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return string(raw)
	}
	book := func(t *testing.T, hashes ...string) uuid.UUID {
		t.Helper()
		var id uuid.UUID
		err := pool.QueryRow(ctx, `INSERT INTO books(title,sort_title) VALUES ('Book','Book') RETURNING id`).Scan(&id)
		require.NoError(t, err)
		for _, hash := range hashes {
			_, err := pool.Exec(ctx, `INSERT INTO book_hashes(kosync_hash,book_id,kind,variant,metadata_rev)
				VALUES ($1,$2,'partial_md5','standard',1)`, hash, id)
			require.NoError(t, err)
		}
		return id
	}
	summary := func(t *testing.T, id uuid.UUID) model.ReadingStatsSummary {
		t.Helper()
		resp := doReq(t, web, "GET", server.URL+"/api/v1/books/"+id.String()+"/sessions", nil, nil)
		defer resp.Body.Close()
		assertStatus(t, resp, 200)
		var result struct{ Summary model.ReadingStatsSummary }
		decodeJSON(t, resp.Body, &result)
		return result.Summary
	}
	// Midnight at UTC+05:30 falls 10 seconds into the first visit.
	start := time.Date(2025, 1, 1, 18, 29, 50, 0, time.UTC).Unix()
	page := func(number int, at int64, seconds int) object {
		return object{"page": number, "total_pages": 90, "start_time": at, "duration": seconds, "utc_offset_minutes": 330}
	}
	payload := func(doc string, pages ...object) object {
		return object{"device_id": "device", "document": doc, "pages": pages}
	}
	complete := object{"status": "complete", "modified": "2025-01-01", "utc_offset_minutes": 330}

	t.Run("device authentication and atomic validation", func(t *testing.T) {
		doc := strings.Repeat("a", 32)
		id := book(t, doc)
		p := payload(doc, page(0, start, 1))
		for _, prefix := range []string{"", "/kosync", "/crosspoint"} {
			resp := doJSON(t, web, "POST", server.URL+prefix+path, p, nil)
			assertStatus(t, resp, 401)
			resp.Body.Close()
		}
		for _, invalid := range []object{
			{"document": strings.ToUpper(doc)}, {"document": "short"}, {"device_id": " "},
			{"device_id": strings.Repeat("x", 129)}, {"pages": []object{}}, {"pages": nil, "summary": complete},
			{"summary": nil}, {"summary": object{"status": "complete", "modified": "2025-01-02"}},
			{"summary": object{"status": "complete", "modified": "2025-02-29", "utc_offset_minutes": 0}},
			{"summary": object{"status": "reading", "modified": "2025-01-01", "utc_offset_minutes": 0}},
		} {
			bad := maps.Clone(p)
			maps.Copy(bad, invalid)
			request(t, "POST", path, bad, 400)
		}
		for _, invalid := range []object{
			{"start_time": 946684799}, {"duration": 0}, {"duration": 1.5}, {"duration": 86401},
			{"page": -1}, {"page": 91}, {"page": nil}, {"total_pages": 1000001}, {"total_pages": nil},
			{"utc_offset_minutes": -721}, {"utc_offset_minutes": 841}, {"utc_offset_minutes": nil},
		} {
			bad := page(0, start+1, 1)
			maps.Copy(bad, invalid)
			request(t, "POST", path, payload(doc, page(0, start, 1), bad), 400)
		}
		batch := make([]object, 501)
		for i := range batch {
			batch[i] = page(0, start+int64(i), 1)
		}
		request(t, "POST", path, payload(doc, batch...), 400)
		require.Equal(t, model.ReadingStatsSummary{DailyPages: []model.DailyPageStats{}}, summary(t, id))
		request(t, "POST", path, payload(doc, batch[:500]...), 200)
		require.Equal(t, 500, summary(t, id).PagesRead)
	})

	t.Run("precision grows across retries without adding session time", func(t *testing.T) {
		doc, alias := strings.Repeat("b", 32), strings.Repeat("c", 32)
		id := book(t, doc, alias)
		p := payload(doc, page(0, start, 15), page(0, start, 10), page(1, start+5, 2), page(2, start+20, 15))
		want := fmt.Sprintf(`{"document":%q,"accepted":4,"finished":false,"on_hold":false}`, doc)
		require.JSONEq(t, want, request(t, "POST", "/kosync"+path, p, 200))
		require.Equal(t, 30, summary(t, id).PageSeconds)
		request(t, "POST", path, payload(doc, page(0, start, 25)), 200)
		request(t, "POST", "/crosspoint"+path, p, 200)
		request(t, "POST", path, payload(alias, page(0, start, 5)), 200)
		_, err := svc.CreateUser(ctx, auth.CreateUserParams{Username: "other", Password: "other-password"})
		require.NoError(t, err)
		other := map[string]string{"x-auth-user": "other", "x-auth-key": auth.MD5Hex("other-password")}
		resp := doJSON(t, server.Client(), "POST", server.URL+path, payload(doc, page(0, start, 90)), other)
		assertStatus(t, resp, 200)
		resp.Body.Close()
		got := summary(t, id)
		require.Zero(t, got.SessionCount)
		require.Zero(t, got.TotalSeconds)
		require.Equal(t, 3, got.PagesRead)
		require.Equal(t, 35, got.PageSeconds)
		require.Equal(t, []model.DailyPageStats{
			{Date: "2025-01-01", Pages: 2, Seconds: 10}, {Date: "2025-01-02", Pages: 1, Seconds: 25},
		}, got.DailyPages)
		// The grouped session is the only source of measured time.
		grouped := object{"device_id": "device", "items": []object{{
			"session_id": "ko-grouped", "document": doc, "started_at": start, "ended_at": start + 35, "seconds": 30,
		}}}
		request(t, "PUT", "/api/v1/stats/sessions", grouped, 200)
		request(t, "PUT", "/api/v1/stats/sessions", grouped, 200)
		got = summary(t, id)
		require.Equal(t, 1, got.SessionCount)
		require.Equal(t, 30, got.TotalSeconds)
		require.Equal(t, 35, got.PageSeconds)
		// The old companion contributes one additional timed visit, not
		// the repeated first timer or a zero-duration page.
		request(t, "POST", "/api/v1/stats/koreader", object{
			"version": 1, "timezone": "Asia/Kolkata", "book": object{"md5": doc, "title": nil, "authors": nil},
			"pages": []object{page(0, start, 10), page(0, start+40, 4), page(5, start+50, 0)},
		}, 200)
		got = summary(t, id)
		require.Equal(t, 4, got.PagesRead)
		require.Equal(t, 39, got.PageSeconds)
	})

	t.Run("sideload links before completion, retries notify once, manual reset wins", func(t *testing.T) {
		doc := strings.Repeat("d", 32)
		id := book(t)
		p := payload(doc, page(0, start, 3))
		p["summary"] = complete
		want := fmt.Sprintf(`{"document":%q,"accepted":1,"finished":false,"on_hold":false}`, doc)
		require.JSONEq(t, want, request(t, "POST", path, p, 200))
		url := server.URL + "/api/v1/kosync/unlinked/" + strings.ToUpper(doc) + "/link"
		resp := doJSON(t, web, "POST", url, object{"book_id": id}, nil)
		defer resp.Body.Close()
		assertStatus(t, resp, 200)
		require.Equal(t, 3, summary(t, id).PageSeconds)
		require.Zero(t, notifications.Load())
		progress, err := lib.GetReadingProgress(ctx, user.ID, id)
		require.NoError(t, err)
		if progress != nil {
			require.NotEqual(t, "finished", progress.Status)
		}
		p["pages"] = []object{}
		for range 2 {
			want = fmt.Sprintf(`{"document":%q,"accepted":0,"finished":true,"on_hold":false}`, doc)
			require.JSONEq(t, want, request(t, "POST", path, p, 200))
		}
		require.Equal(t, int32(1), notifications.Load())
		_, err = lib.SetManualProgress(ctx, user.ID, id, 0, "unread")
		require.NoError(t, err)
		want = fmt.Sprintf(`{"document":%q,"accepted":0,"finished":false,"on_hold":false}`, doc)
		require.JSONEq(t, want, request(t, "POST", path, p, 200))
		require.Equal(t, int32(1), notifications.Load())
	})

	t.Run("hold preserves a position and cannot replay after a real turn", func(t *testing.T) {
		doc := strings.Repeat("2", 32)
		id := book(t, doc)
		push := func(pct float64, loc string) {
			request(t, "PUT", "/syncs/progress", object{"document": doc, "percentage": pct, "progress": loc}, 200)
		}
		push(0.42, "/saved")
		before, err := lib.GetReadingProgress(ctx, user.ID, id)
		require.NoError(t, err)
		count := notifications.Load()
		mark := func(status string, held bool) {
			t.Helper()
			p := object{"document": doc, "device_id": "reader", "pages": []object{}, "summary": object{
				"status": status, "modified": before.UpdatedAt.UTC().Format(time.DateOnly), "utc_offset_minutes": 0,
			}}
			want := fmt.Sprintf(`{"document":%q,"accepted":0,"finished":false,"on_hold":%t}`, doc, held)
			require.JSONEq(t, want, request(t, "POST", path, p, 200))
		}
		mark("abandoned", true)
		push(0.42, "/echo")
		push(0.21, "/behind")
		mark("complete", true)
		mark("on_hold", true)
		held, err := lib.GetReadingProgress(ctx, user.ID, id)
		require.NoError(t, err)
		before.Status = "on_hold"
		require.Equal(t, before, held)
		require.Equal(t, count, notifications.Load())
		push(0.48, "/next")
		mark("abandoned", false)
		after, err := lib.GetReadingProgress(ctx, user.ID, id)
		require.NoError(t, err)
		require.Equal(t, "reading", after.Status)
		require.Equal(t, "/next", after.ProgressLocator)
		require.Equal(t, count+1, notifications.Load())
		_, err = lib.SetManualProgress(ctx, user.ID, id, 0, "unread")
		require.NoError(t, err)
		mark("on_hold", false)
	})

	t.Run("only strictly later local page activity resumes a summary-only hold", func(t *testing.T) {
		doc := strings.Repeat("3", 32)
		id := book(t, doc)
		count := notifications.Load()
		p := payload(doc, page(1, start, 2))
		p["summary"] = object{"status": "on_hold", "modified": "2025-01-01", "utc_offset_minutes": 330}
		want := fmt.Sprintf(`{"document":%q,"accepted":1,"finished":false,"on_hold":true}`, doc)
		require.JSONEq(t, want, request(t, "POST", path, p, 200))
		want = fmt.Sprintf(`{"document":%q,"accepted":1,"finished":false,"on_hold":false}`, doc)
		require.JSONEq(t, want, request(t, "POST", path, payload(doc, page(2, start+10, 3)), 200))
		require.JSONEq(t, want, request(t, "POST", path, p, 200))
		got, err := lib.GetReadingProgress(ctx, user.ID, id)
		require.NoError(t, err)
		require.Equal(t, "reading", got.Status)
		require.Zero(t, got.Percentage)
		require.Nil(t, got.FinishedAt)
		require.Equal(t, count, notifications.Load())
	})

	for _, tc := range []struct {
		name     string
		hash     string
		stored   float64
		echo     float64
		manual   bool
		finished bool
	}{
		{name: "low echo cannot block a finish", hash: "e", stored: 0.91, echo: 0.89, finished: true},
		{name: "high echo cannot promote a lower position", hash: "f", stored: 0.12, echo: 0.91},
		{name: "same-day manual reading wins", hash: "1", stored: 0.91, echo: 0.92, manual: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := strings.Repeat(tc.hash, 32)
			id := book(t, doc)
			if tc.manual {
				_, err := lib.SetManualProgress(ctx, user.ID, id, 0.93, "reading")
				require.NoError(t, err)
			}
			_, err := pool.Exec(ctx, `INSERT INTO book_files
				(book_id,variant,file_path,file_name,size_bytes,sha256,metadata_rev)
				VALUES ($1,'standard',$2,'source.epub',1,'test',1)`, id, storageEPUB(t, 1))
			require.NoError(t, err)
			const locator = "/body/DocFragment[2]/body/text().2"
			const snapped = "/body/DocFragment[2]/body/text().1"
			request(t, "PUT", "/syncs/progress", object{
				"document": doc, "progress": locator, "percentage": tc.stored,
			}, 200)
			before, err := lib.GetReadingProgress(ctx, user.ID, id)
			require.NoError(t, err)
			require.Equal(t, "reading", before.Status)
			count := notifications.Load()
			request(t, "PUT", "/crosspoint/syncs/progress", object{
				"document": doc, "percentage": tc.echo,
				"position": object{"spine": 1, "page": 1, "pages": 3, "pctQ": int(tc.echo * 1e6), "xpath": snapped},
			}, 200)
			require.Equal(t, count, notifications.Load())
			events, err := lib.ListProgressEvents(ctx, user.ID, id, 2)
			require.NoError(t, err)
			require.Len(t, events, 2)
			require.True(t, events[0].Accepted)
			require.Empty(t, events[0].RejectReason)
			require.Equal(t, tc.echo, events[0].Percentage)
			require.Equal(t, snapped, events[0].ProgressLocator)

			p := object{"document": doc, "device_id": "reader", "pages": []object{}, "summary": object{
				"status": "complete", "modified": before.UpdatedAt.UTC().Format(time.DateOnly), "utc_offset_minutes": 0,
			}}
			want := fmt.Sprintf(`{"document":%q,"accepted":0,"finished":%t,"on_hold":false}`, doc, tc.finished)
			require.JSONEq(t, want, request(t, "POST", path, p, 200))
			after, err := lib.GetReadingProgress(ctx, user.ID, id)
			require.NoError(t, err)
			require.Equal(t, tc.finished, after.Status == "finished")
			require.Equal(t, before.UpdatedAt, after.UpdatedAt)
			require.Equal(t, locator, after.ProgressLocator)
			require.Equal(t, tc.stored, after.Percentage)
		})
	}
}
