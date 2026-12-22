//go:build integration

package integration_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"

	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/crypto"
	"github.com/abs3ntdev/spine/internal/db"
	"github.com/abs3ntdev/spine/internal/kosync"
)

func TestMeasuredSessions(t *testing.T) {
	adminURL := os.Getenv("TEST_POSTGRES_URL")
	if adminURL == "" {
		t.Skip("TEST_POSTGRES_URL is not set")
	}
	ctx := t.Context()
	url, _ := createIsolatedDatabase(t, ctx, adminURL)
	pool, err := db.Open(ctx, url, "public")
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	// Exercise the upgrade with an existing row, including the legacy empty device.
	sqlDB := stdlib.OpenDBFromPool(pool)
	goose.SetBaseFS(db.MigrationsFS)
	require.NoError(t, goose.SetDialect("postgres"))
	require.NoError(t, goose.UpToContext(ctx, sqlDB, "migrations", 4))
	require.NoError(t, sqlDB.Close())
	log := slog.Default()
	svc := auth.NewService(
		pool,
		crypto.NewBox("session-integration-test-key"),
		config.AuthConfig{},
		log,
	)
	user, err := svc.CreateInitialAdmin(ctx, auth.CreateUserParams{Username: "reader", Password: "reader-pass"})
	require.NoError(t, err)
	const doc = "0123456789abcdef0123456789abcdef"
	const other = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	now := time.Now().Unix()
	_, err = pool.Exec(ctx, `INSERT INTO reading_sessions(user_id, document_hash, session_id, started_at, ended_at, seconds)
		VALUES ($1, $2, 'legacy', to_timestamp($3), to_timestamp($4), 30)`, user.ID, doc, now-3000, now-2970)
	require.NoError(t, err)
	require.NoError(t, db.Migrate(ctx, pool, "public"))
	router := kosync.NewHandler(pool, svc, log, nil).Routes()
	type item = map[string]any
	session := func(id string, start, seconds int64) item {
		return item{"session_id": id, "document": doc, "started_at": start, "ended_at": start + seconds, "seconds": seconds}
	}
	request := func(payload item) *httptest.ResponseRecorder {
		body, err := json.Marshal(payload)
		if err != nil {
			panic(err)
		}
		req := httptest.NewRequest(http.MethodPut, "/api/v1/stats/sessions", bytes.NewReader(body))
		req.Header.Set("x-auth-user", "reader")
		req.Header.Set("x-auth-key", auth.MD5Hex("reader-pass"))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	type refusal struct {
		ID     string `json:"session_id"`
		Reason string `json:"reason"`
	}
	type result struct {
		Until    int64     `json:"until"`
		Accepted []string  `json:"accepted_session_ids"`
		Refused  []refusal `json:"refused"`
	}
	put := func(t *testing.T, payload item) result {
		t.Helper()
		rec := request(payload)
		require.Equal(t, 200, rec.Code, rec.Body.String())
		var got result
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
		return got
	}
	type stored struct {
		Document            string
		Start, End, Seconds int64
	}
	get := func(t *testing.T, device, id string) stored {
		t.Helper()
		var row stored
		err := pool.QueryRow(ctx, `SELECT document_hash, extract(epoch FROM started_at)::bigint,
			extract(epoch FROM ended_at)::bigint, seconds FROM reading_sessions
			WHERE user_id=$1 AND device_id=$2 AND session_id=$3`, user.ID, device, id).
			Scan(&row.Document, &row.Start, &row.End, &row.Seconds)
		require.NoError(t, err)
		return row
	}
	count := func(t *testing.T, device string) int {
		t.Helper()
		var n int
		require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM reading_sessions WHERE device_id=$1`, device).Scan(&n))
		return n
	}

	t.Run("device scoped IDs survive upgrade", func(t *testing.T) {
		put(t, item{"device_id": "new", "items": []item{session("legacy", now-1000, 60)}})
		require.Equal(t, stored{Document: doc, Start: now - 3000, End: now - 2970, Seconds: 30}, get(t, "", "legacy"))
		require.Equal(t, int64(60), get(t, "new", "legacy").Seconds)
	})

	t.Run("daily metadata cannot discard time or overwrite newer bounds", func(t *testing.T) {
		start := time.Date(2024, 2, 29, 23, 59, 30, 0, time.UTC).Unix()
		day := item{"date": "2024-02-29", "start_progress_permille": 0, "end_progress_permille": 1000}
		next := item{"date": "2024-03-01", "start_progress_permille": 300, "end_progress_permille": 200}
		items := []item{}
		for id, raw := range map[string]any{
			"object": day, "duplicate": []item{day, day},
			"tooMany":     []item{day, next, {"date": "2024-03-02", "start_progress_permille": 0, "end_progress_permille": 1}},
			"invalidDate": []item{day, {"date": "2024-02-30", "start_progress_permille": 0, "end_progress_permille": 1}},
			"missing":     []item{{"date": "2024-02-29", "end_progress_permille": 1}},
			"negative":    []item{{"date": "2024-02-29", "start_progress_permille": -1, "end_progress_permille": 0}},
			"large":       []item{{"date": "2024-02-29", "start_progress_permille": 0, "end_progress_permille": 1001}},
			"fraction":    []item{{"date": "2024-02-29", "start_progress_permille": 1.5, "end_progress_permille": 2}},
			"exclusive":   []item{next}, "valid": []item{next, day},
		} {
			s := session(id, start, 30)
			s["daily_progress"] = raw
			items = append(items, s)
		}
		legacy := session("midnight", start, 60)
		legacy["start_progress_permille"], legacy["end_progress_permille"] = 0, 1000
		items = append(items, legacy)
		got := put(t, item{"device_id": "metadata", "items": items})
		require.Empty(t, got.Refused)
		require.Len(t, got.Accepted, len(items))
		var seconds int
		var progress string
		err := pool.QueryRow(ctx, `SELECT sum(seconds), jsonb_object_agg(session_id,daily_progress)
			FILTER (WHERE daily_progress IS NOT NULL) FROM reading_sessions WHERE device_id='metadata'`).Scan(&seconds, &progress)
		require.NoError(t, err)
		require.Equal(t, 30*len(items)+30, seconds)
		require.JSONEq(t, `{"valid":[{"date":"2024-02-29","start_progress_permille":0,"end_progress_permille":1000}]}`, progress)

		grown := session("valid", start, 60)
		grown["daily_progress"] = []item{next}
		stale := session("valid", start, 30)
		stale["daily_progress"] = []item{day}
		got = put(t, item{"device_id": "metadata", "items": []item{grown, stale, session("valid", start, 70)}})
		require.Equal(t, []string{"valid"}, got.Accepted)
		err = pool.QueryRow(ctx, `SELECT seconds, daily_progress FROM reading_sessions
			WHERE device_id='metadata' AND session_id='valid'`).Scan(&seconds, &progress)
		require.NoError(t, err)
		require.Equal(t, 70, seconds)
		require.JSONEq(t, `[{"date":"2024-03-01","start_progress_permille":300,"end_progress_permille":200}]`, progress)
	})

	t.Run("permanent refusals drain only their IDs", func(t *testing.T) {
		long := strings.Repeat("a", 63) + "_"
		badSpan := session("span", now-700000, 604801)
		tooActive := session("active", now-600, 60)
		tooActive["seconds"] = 61
		fraction := session("float", now-500, 60)
		fraction["started_at"] = 100.5
		got := put(t, item{"device_id": "mixed", "items": []any{
			session("bad.id", now+5000, 30), session("tiny", now+6000, 9), session("late", now+90000, 20),
			badSpan, tooActive, fraction, nil, session(long+"a", now, 10), session(long, now-60, 10),
		}})
		require.Equal(t, []string{"bad.id", "tiny", "late", "span", "active", "float", long + "a", long}, got.Accepted)
		require.Equal(t, []refusal{
			{ID: "bad.id", Reason: "invalid"}, {ID: "tiny", Reason: "invalid"}, {ID: "late", Reason: "future"},
			{ID: "span", Reason: "invalid"}, {ID: "active", Reason: "invalid"}, {ID: "float", Reason: "invalid"},
			{ID: "", Reason: "invalid"}, {ID: long + "a", Reason: "invalid"},
		}, got.Refused)
		require.Equal(t, 1, count(t, "mixed"))
		require.Equal(t, now-60, get(t, "mixed", long).Start)
	})

	t.Run("only eligible ends move the batch", func(t *testing.T) {
		put(t, item{"device_id": "cp", "items": []item{session("a", now-300, 20), session("b", now-90000, 20)}})
		wrongBook := session("a", now+3000, 60)
		wrongBook["document"] = other
		seed := session("seed", now+5000, 30)
		seed["utc_offset_minutes"] = 1
		got := put(t, item{"device_id": "cp", "device_time": now + 120, "items": []item{
			wrongBook, session("b", now+4000, 60), seed, session("c", now-600, 60), session("d", now+300, 60),
		}})
		require.Equal(t, []refusal{{ID: "a", Reason: "conflict"}, {ID: "b", Reason: "conflict"}}, got.Refused)
		require.Equal(t, []string{"a", "b", "seed", "c", "d"}, got.Accepted)
		require.Equal(t, 4, count(t, "cp"))
		require.Equal(t, now-280, get(t, "cp", "a").End)
		require.Equal(t, now-89980, get(t, "cp", "b").End)
		require.GreaterOrEqual(t, got.Until, now)
		require.LessOrEqual(t, got.Until, time.Now().Unix())
		require.Equal(t, got.Until, get(t, "cp", "d").End)
		require.Equal(t, got.Until-960, get(t, "cp", "c").Start)
	})

	t.Run("restore before correction", func(t *testing.T) {
		got := put(t, item{"device_id": "restore", "device_time": now + 7200, "items": []item{
			session("restored", now-3000, 30), session("past", now-1200, 60),
		}})
		require.Equal(t, 1, count(t, "restore"))
		require.Equal(t, got.Until-8400, get(t, "restore", "past").Start)
		require.Equal(t, []string{"restored", "past"}, got.Accepted)
		require.Equal(t, []refusal{}, got.Refused)

		// Reinstalling can change session IDs without changing the device ID.
		reimport := session("reimported", got.Until-8400, 60)
		reimport["start_progress_permille"], reimport["end_progress_permille"] = 0, 1000
		ack := put(t, item{"device_id": "restore", "device_time": now + 7200, "items": []item{reimport}})
		require.Equal(t, []string{"reimported"}, ack.Accepted)
		require.Empty(t, ack.Refused)
		require.Equal(t, 1, count(t, "restore"))
	})

	t.Run("shifted checkpoints grow once within now", func(t *testing.T) {
		checkpoint := func(start, seconds int64) result {
			return put(t, item{"device_id": "ko", "items": []item{session("ko-abc-1", start, seconds)}})
		}
		checkpoint(now-90, 30)
		got := checkpoint(now+3600, 240)
		row := get(t, "ko", "ko-abc-1")
		require.LessOrEqual(t, row.End, time.Now().Unix())
		require.Equal(t, stored{Document: doc, Start: got.Until - 240, End: got.Until, Seconds: 240}, row)
		checkpoint(now+3600, 240)
		checkpoint(now+7200, 60)
		require.Equal(t, row, get(t, "ko", "ko-abc-1"))
	})

	t.Run("concurrent first uploads cannot change the winning book", func(t *testing.T) {
		// Hold inserts until both requests overlap, with neither row visible yet.
		tx, err := pool.Begin(ctx)
		require.NoError(t, err)
		defer tx.Rollback(ctx)
		_, err = tx.Exec(ctx, `LOCK TABLE reading_sessions IN SHARE MODE`)
		require.NoError(t, err)
		responses := make(chan *httptest.ResponseRecorder, 2)
		for i, hash := range []string{doc, other} {
			s := session("race", now-2000, 30+int64(i)*60)
			s["document"] = hash
			go func() { responses <- request(item{"device_id": "race", "items": []item{s}}) }()
			require.Eventually(t, func() bool {
				var waiting int
				err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
					WHERE datname=current_database() AND wait_event_type='Lock'`).Scan(&waiting)
				return err == nil && waiting == i+1
			}, 5*time.Second, 10*time.Millisecond)
		}
		require.NoError(t, tx.Commit(ctx))
		refused := []refusal{}
		for range 2 {
			rec := <-responses
			require.Equal(t, 200, rec.Code, rec.Body.String())
			var got result
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
			require.Equal(t, []string{"race"}, got.Accepted)
			refused = append(refused, got.Refused...)
		}
		require.Equal(t, []refusal{{ID: "race", Reason: "conflict"}}, refused)
		require.Equal(t, int64(30), get(t, "race", "race").Seconds)
	})
	t.Run("storage failure rolls back without acknowledgment", func(t *testing.T) {
		_, err := pool.Exec(ctx, `ALTER TABLE reading_sessions ADD CHECK (session_id <> 'fail')`)
		require.NoError(t, err)
		rec := request(item{"device_id": "rollback", "items": []item{session("ok", now-400, 10), session("fail", now-300, 10)}})
		require.Equal(t, 500, rec.Code)
		require.NotContains(t, rec.Body.String(), "accepted_session_ids")
		require.Zero(t, count(t, "rollback"))
	})
}
