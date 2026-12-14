//go:build integration

package integration_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"

	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/kosync"
)

func TestCounterUploads(t *testing.T) {
	ctx := t.Context()
	pool := accessPool(t)
	svc := auth.NewService(pool, nil, config.AuthConfig{}, nil)
	reader, err := svc.CreateInitialAdmin(ctx, auth.CreateUserParams{Username: "reader", Password: "reader-pass"})
	require.NoError(t, err)
	_, err = svc.CreateUser(ctx, auth.CreateUserParams{Username: "other", Password: "other-pass"})
	require.NoError(t, err)
	router := chi.NewRouter()
	router.Route("/api/v1", kosync.NewHandler(pool, svc, nil, nil).MountAPIV1)

	const (
		zero   = "00000000000000000000000000000000"
		first  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		second = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		doc    = "0123456789abcdef0123456789abcdef"
	)
	type obj = map[string]any
	request := func(name, route string, payload obj) *httptest.ResponseRecorder {
		body, err := json.Marshal(payload)
		if err != nil {
			panic(err)
		}
		req := httptest.NewRequest(http.MethodPut, "/api/v1/stats/"+route, bytes.NewReader(body))
		if name != "" {
			req.Header.Set("x-auth-user", name)
			req.Header.Set("x-auth-key", auth.MD5Hex(name+"-pass"))
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	put := func(t *testing.T, route string, payload obj) map[string]int64 {
		t.Helper()
		before := time.Now().Unix()
		w := request("reader", route, payload)
		require.Equal(t, 200, w.Code, w.Body.String())
		var ack map[string]int64
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &ack))
		require.GreaterOrEqual(t, ack["until"], before)
		require.LessOrEqual(t, ack["until"], time.Now().Unix())
		if strings.HasPrefix(route, "counters/") {
			require.Equal(t, int64(1), ack["counter_ids"])
		}
		return ack
	}
	type snapshot struct {
		Sessions, Seconds, Pages, Completed, Streak int
		TOD, DOW                                    []int
		Start                                       int    `json:"start_date"`
		Finish                                      int    `json:"finished_date"`
		Pace                                        int    `json:"pace_n"`
		History                                     []byte `json:"history_b64"`
	}
	get := func(t *testing.T, device, document, id string) snapshot {
		t.Helper()
		var s snapshot
		err := pool.QueryRow(ctx, `SELECT stats FROM stats_counter_snapshots
			WHERE user_id=$1 AND device_id=$2 AND document_hash=$3 AND counter_id=$4`,
			reader.ID, device, document, id).Scan(&s)
		require.NoError(t, err)
		return s
	}
	day := func(id string, seconds int64) obj {
		return obj{"counter_id": id, "date": "2026-10-23", "seconds": seconds}
	}

	t.Run("auth and atomic validation", func(t *testing.T) {
		for _, route := range []string{"global", "books", "counters/global", "counters/books"} {
			require.Equal(t, 401, request("", route, obj{}).Code)
		}
		w := request("reader", "counters/global", obj{"device_id": "bad", "seconds": 123})
		require.Equal(t, 403, w.Code)
		require.Contains(t, w.Body.String(), `"code":2003`)
		w = request("reader", "global", obj{"device_id": "bad", "seconds": 1, "extra": strings.Repeat("x", 1<<20)})
		require.Equal(t, 403, w.Code)
		w = request("reader", "counters/books", obj{"device_id": "bad", "items": []obj{
			{"counter_id": first, "document": doc, "seconds": 2},
			{"counter_id": first, "document": "b", "seconds": 1, "daily": []obj{{"date": "2026-10-23", "seconds": 1}}},
		}})
		require.Equal(t, 403, w.Code)
		require.NotContains(t, w.Body.String(), "accepted")
		var count int
		require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM stats_counter_snapshots WHERE device_id='bad'`).Scan(&count))
		require.Zero(t, count)
	})

	t.Run("regressed global snapshot still grows buckets and anchored history", func(t *testing.T) {
		history := make([]byte, 92)
		history[0] = 1
		global := obj{"device_id": "cp", "device": "CrossInk", "counter_id": first, "v": 5,
			"sessions": 5, "seconds": 300, "pages": 8, "completed": 2, "streak": 7,
			"tod": []int{100, 200, 0, 0}, "dow": []int{100, 0, 0, 0, 0, 0, 200},
			"anchor_day": 9650, "history_b64": history, "daily": []obj{day(second, 300)}}
		ack := put(t, "counters/global", global)
		require.Equal(t, int64(1), ack["accepted_daily"])
		global["seconds"], global["completed"], global["anchor_day"] = 299, 0, 9652
		global["pages"], global["streak"] = 9, 1
		global["tod"], global["dow"] = []int{0, 299, 0, 0}, []int{0, 299, 0, 0, 0, 0, 0}
		put(t, "counters/global", global)
		put(t, "counters/global", global)
		history[0] = 5
		require.Equal(t, snapshot{Sessions: 5, Seconds: 300, Pages: 9, Completed: 2, Streak: 7,
			TOD: []int{100, 299, 0, 0}, DOW: []int{100, 299, 0, 0, 0, 0, 200}, History: history}, get(t, "cp", "", first))
	})

	t.Run("independent book and daily lifetimes with isolated replay", func(t *testing.T) {
		book := obj{"document": doc, "v": 5, "counter_id": first, "seconds": 100, "daily": []obj{day(first, 100)}}
		payload := obj{"device_id": "cp", "items": []obj{book, {"document": "other", "counter_id": first, "seconds": 4}}}
		for range 2 {
			ack := put(t, "counters/books", payload)
			require.Equal(t, int64(2), ack["accepted"])
			require.Equal(t, int64(1), ack["accepted_daily"])
		}
		book["counter_id"], book["seconds"] = second, 9
		put(t, "counters/books", payload) // reset totals only
		book["daily"] = []obj{day(first, 90), day(second, 7)}
		put(t, "counters/books", payload) // reset daily only
		book["daily"] = []obj{day(second, 8)}
		put(t, "counters/books", payload)
		require.Equal(t, 100, get(t, "cp", doc, first).Seconds)
		require.Equal(t, 9, get(t, "cp", doc, second).Seconds)
		require.Equal(t, 4, get(t, "cp", "other", first).Seconds)
		book["seconds"], book["daily"] = 500, []obj{day(second, kosync.U32Max)}
		require.Equal(t, 200, request("other", "counters/books", payload).Code)
		payload["device_id"] = "tablet"
		book["daily"] = []obj{day(first, 1), day(second, kosync.U32Max)}
		put(t, "counters/books", payload)
		require.Equal(t, 9, get(t, "cp", doc, second).Seconds)
		for device, want := range map[string]int64{"cp": 108, "tablet": kosync.U32Max} {
			var seconds int64
			err := pool.QueryRow(ctx, `SELECT seconds FROM stats_counter_daily_totals
				WHERE user_id=$1 AND device_id=$2 AND document_hash=$3 AND date='2026-10-23'`,
				reader.ID, device, doc).Scan(&seconds)
			require.NoError(t, err)
			require.Equal(t, want, seconds)
		}
	})

	t.Run("untagged history and explicit edits share the zero lifetime", func(t *testing.T) {
		put(t, "global", obj{"device_id": "old", "seconds": 10, "completed": 5})
		put(t, "global", obj{"device_id": "old", "seconds": 12, "completed": 0})
		require.Equal(t, 5, get(t, "old", "", zero).Completed)
		book := obj{"document": doc, "completed": true, "seconds": 0, "start_date": 10, "finished_date": 90}
		payload := obj{"device_id": "old", "items": []obj{book}}
		put(t, "books", payload)
		book["completed"], book["seconds"], book["pace_n"] = false, 20, 3
		book["start_date"], book["finished_date"] = 20, 0
		put(t, "books", payload)
		s := get(t, "old", doc, zero)
		require.Equal(t, []int{1, 10, 90, 3}, []int{s.Completed, s.Start, s.Finish, s.Pace})
		// Legacy firmware can record a later manual finish after resetting reading time.
		book["seconds"], book["start_date"], book["finished_date"] = 0, 5, 95
		put(t, "books", payload)
		s.Start, s.Finish = 5, 95
		require.Equal(t, s, get(t, "old", doc, zero))
		book["start_date"], book["finished_date"] = 20, 0
		book["counter_id"], book["seconds"], book["pace_n"] = zero, 19, 1
		put(t, "counters/books", payload)
		require.Equal(t, s, get(t, "old", doc, zero))
		book["seconds"] = 20
		put(t, "counters/books", payload)
		s = get(t, "old", doc, zero)
		require.Equal(t, []int{0, 20, 0, 1}, []int{s.Completed, s.Start, s.Finish, s.Pace})
	})

	t.Run("concurrent first uploads retain both high water marks", func(t *testing.T) {
		// Hold both requests before their first insert. Without serialization,
		// both would merge against an empty snapshot and one would be lost.
		tx, err := pool.Begin(ctx)
		require.NoError(t, err)
		defer tx.Rollback(ctx)
		_, err = tx.Exec(ctx, `LOCK TABLE stats_counter_snapshots IN SHARE MODE`)
		require.NoError(t, err)
		responses := make(chan *httptest.ResponseRecorder, 2)
		for i := range 2 {
			payload := obj{"device_id": "race", "counter_id": first, "seconds": 10 + i, "pages": 2 - i}
			go func() { responses <- request("reader", "counters/global", payload) }()
			require.Eventually(t, func() bool {
				var waiting int
				err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
					WHERE datname=current_database() AND wait_event_type='Lock'`).Scan(&waiting)
				return err == nil && waiting == i+1
			}, 5*time.Second, 10*time.Millisecond)
		}
		require.NoError(t, tx.Commit(ctx))
		for range 2 {
			w := <-responses
			require.Equal(t, 200, w.Code, w.Body.String())
		}
		s := get(t, "race", "", first)
		require.Equal(t, 11, s.Seconds)
		require.Equal(t, 2, s.Pages)
	})

	t.Run("failed day write rolls back snapshots without ack", func(t *testing.T) {
		_, err := pool.Exec(ctx, `ALTER TABLE stats_counter_days ADD CHECK (device_id <> 'fail')`)
		require.NoError(t, err)
		w := request("reader", "counters/global", obj{"device_id": "fail", "counter_id": first,
			"seconds": 45, "daily": []obj{day(first, 45)}})
		require.Equal(t, 500, w.Code)
		require.NotContains(t, w.Body.String(), "counter_ids")
		require.NotContains(t, w.Body.String(), "accepted")
		var count int
		err = pool.QueryRow(ctx, `SELECT count(*) FROM stats_counter_snapshots WHERE device_id='fail'`).Scan(&count)
		require.NoError(t, err)
		require.Zero(t, count)
	})
}
