//go:build integration

package integration_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"

	"github.com/abs3ntdev/spine/internal/api"
	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/crypto"
	"github.com/abs3ntdev/spine/internal/kosync"
	"github.com/abs3ntdev/spine/internal/library"
	"github.com/abs3ntdev/spine/internal/model"
)

func TestProgressCompatibility(t *testing.T) {
	ctx := t.Context()
	pool := accessPool(t)
	cfg := &config.Config{Auth: config.AuthConfig{SessionTTLHours: 1}}
	log := slog.Default()
	svc := auth.NewService(pool, crypto.NewBox("progress-integration-test-key"), cfg.Auth, log)
	book := uuid.New()
	pushes := []float64{}
	hook := func(ctx context.Context, user *model.User, id uuid.UUID, pct float64) {
		// A separate connection must see both writes before the first hook runs.
		var committed bool
		err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM reading_progress WHERE user_id=$1 AND book_id=$2)
			AND EXISTS(SELECT FROM unlinked_kosync_progress WHERE user_id=$1 AND document_hash='Side')`,
			user.ID, id).Scan(&committed)
		require.NoError(t, err)
		require.True(t, committed)
		pushes = append(pushes, pct)
	}
	router := api.NewServer(api.ServerParams{
		Config: cfg, Pool: pool, Auth: svc, Log: log, Library: library.NewService(pool, cfg, nil, log),
		KOSync: kosync.NewHandler(pool, svc, log, hook),
	}).Router()
	var cookie *http.Cookie
	request := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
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
	setup := request("POST", "/api/v1/auth/setup", `{"username":"reader","display_name":"Reader","password":"reader-password"}`)
	require.Equal(t, 201, setup.Code, setup.Body.String())
	cookie = setup.Result().Cookies()[0]
	user, err := svc.GetUserByUsername(ctx, "reader")
	require.NoError(t, err)
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	exec(`INSERT INTO books(id,title,sort_title) VALUES ($1,'Book','Book')`, book)
	exec(`INSERT INTO book_hashes(kosync_hash,book_id,kind,variant,metadata_rev) VALUES
		('primary',$1,'partial_md5','standard',1),('alias',$1,'partial_md5','picco',1)`, book)

	const batch = "/api/v1/progress/batch"
	const changes = "/api/v1/progress/changes"
	type item = map[string]any
	type page struct {
		Cursor  int64
		More    bool
		Changes []item
	}
	get := func(since int64, query string) page {
		t.Helper()
		resp := request("GET", fmt.Sprintf("%s?since=%d%s", changes, since, query), "")
		require.Equal(t, 200, resp.Code, resp.Body.String())
		var p page
		decodeJSON(t, resp.Body, &p)
		require.NotNil(t, p.Changes)
		return p
	}
	put := func(path, body string) *httptest.ResponseRecorder {
		t.Helper()
		resp := request("PUT", path, body)
		require.Equal(t, 200, resp.Code, resp.Body.String())
		return resp
	}

	for _, tc := range []struct{ method, path string }{{"PUT", batch}, {"GET", changes}} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		require.Equal(t, 401, rec.Code, rec.Body.String())
	}
	const linked = `{"document":"ALIAS","percentage":0.6,"device":"Phone","device_id":"phone"}`
	const side = `{"document":"Side","percentage":0.4,"metadata":{"title":"Sideload"},
		"position":{"pctQ":400000,"spine":1,"page":4,"pages":10,"xpath":"/p"},"device_id":"tablet"}`
	for _, body := range []string{
		`{"items":[]}`, `{"items":[` + strings.Repeat(linked+",", 20) + linked + `]}`,
		`{"items":[` + linked + `,{"document":"bad/hash","percentage":0.1}]}`,
		`{"items":[` + linked + `,{"document":"x","percentage":1.01}]}`,
		`{"items":[` + linked + `,{"document":"x","percentage":0.1,"position":{"xpath":"bad\u0000"}}]}`,
		`{"items":[` + linked + `,{"document":"x"}]}`, `{"items":[` + linked + `]}{}`,
	} {
		resp := request("PUT", batch, body)
		require.Equal(t, 403, resp.Code, resp.Body.String())
		var envelope kosync.ErrorEnvelope
		decodeJSON(t, resp.Body, &envelope)
		require.Contains(t, []int{2003, 2004}, envelope.Code)
	}
	for _, query := range []string{"?since=-1", "?since=1.2", "?limit=51", "?limit=-1"} {
		require.Equal(t, 403, request("GET", changes+query, "").Code)
	}
	// Fail after the first item's SQL succeeds, not just during validation.
	exec(`ALTER TABLE progress_events ADD CONSTRAINT fail_second_item CHECK (document_hash <> 'Side')`)
	body := `{"items":[` + linked + `,` + side + `]}`
	require.Equal(t, 500, request("PUT", batch, body).Code)
	require.Empty(t, pushes)
	require.Empty(t, get(0, "").Changes)
	require.JSONEq(t, `{}`, request("GET", "/syncs/progress/primary", "").Body.String())
	exec(`ALTER TABLE progress_events DROP CONSTRAINT fail_second_item`)
	var ack struct {
		Accepted int
		Items    []struct {
			Document  string
			Timestamp int64
		}
	}
	decodeJSON(t, put("/crosspoint"+batch, body).Body, &ack)
	require.Equal(t, 2, ack.Accepted)
	require.Len(t, ack.Items, 2)
	require.Equal(t, "ALIAS", ack.Items[0].Document)
	require.Equal(t, "Side", ack.Items[1].Document)
	require.Positive(t, ack.Items[0].Timestamp)
	require.Equal(t, []float64{0.6}, pushes)
	var hint string
	require.NoError(t, pool.QueryRow(ctx, `SELECT title_hint FROM unlinked_kosync_progress`).Scan(&hint))
	require.Equal(t, "Sideload", hint)
	first := get(0, "&limit=1")
	require.True(t, first.More)
	require.Equal(t, []item{{"document": "primary", "aliases": []any{"alias"}, "percentage": 0.6,
		"device": "Phone", "device_id": "phone", "position": nil, "progress": "", "timestamp": float64(ack.Items[0].Timestamp)}}, first.Changes)
	last := get(first.Cursor, "")
	require.False(t, last.More)
	require.Len(t, last.Changes, 1)
	require.Equal(t, "/p", last.Changes[0]["progress"])
	require.Equal(t, float64(4), last.Changes[0]["position"].(item)["page"])
	require.Equal(t, []any{}, last.Changes[0]["aliases"])
	require.Equal(t, last, get(0, "&device=phone"))
	require.Equal(t, page{Cursor: last.Cursor, Changes: []item{}}, get(first.Cursor, "&device=tablet"))
	var head page
	decodeJSON(t, request("GET", "/kosync"+changes+"?limit=0", "").Body, &head)
	require.Equal(t, page{Cursor: last.Cursor, Changes: []item{}}, head)

	put("/kosync"+batch, `{"items":[`+linked+`,{"document":"primary","percentage":0},
		{"document":"side","percentage":0.8,"timestamp":1}]}`)
	require.Len(t, pushes, 1)
	require.Equal(t, head, get(last.Cursor, ""))
	var accepted, rejected int
	err = pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE accepted), count(*) FILTER (WHERE NOT accepted)
		FROM progress_events`).Scan(&accepted, &rejected)
	require.NoError(t, err)
	require.Equal(t, 2, accepted)
	require.Equal(t, 2, rejected)

	counters := request("PUT", "/kosync/api/v1/stats/books", `{"device_id":"phone","items":[
		{"document":"Side","seconds":60,"daily":[{"date":"2026-10-23","seconds":60}]}]}`)
	require.Equal(t, 200, counters.Code, counters.Body.String())
	link := request("POST", "/api/v1/kosync/unlinked/side/link", fmt.Sprintf(`{"book_id":%q}`, book))
	require.Equal(t, 200, link.Code, link.Body.String())
	var linkedCounters int
	err = pool.QueryRow(ctx, `SELECT count(*) FROM stats_counter_snapshots s
		JOIN stats_counter_days d USING (user_id, device_id, book_id, document_hash)
		WHERE s.user_id=$1 AND s.book_id=$2 AND d.seconds=60`, user.ID, book).Scan(&linkedCounters)
	require.NoError(t, err)
	require.Equal(t, 1, linkedCounters)
	merged := get(last.Cursor, "&device=phone")
	require.Len(t, merged.Changes, 1)
	require.ElementsMatch(t, []any{"alias", "side"}, merged.Changes[0]["aliases"])
	require.Equal(t, 0.6, merged.Changes[0]["percentage"])
	require.Len(t, get(0, "").Changes, 1)
	manual := request("POST", "/api/v1/books/"+book.String()+"/progress", `{"percentage":0.25}`)
	require.Equal(t, 200, manual.Code, manual.Body.String())
	web := get(merged.Cursor, "")
	require.Len(t, web.Changes, 1)
	require.Equal(t, "web", web.Changes[0]["device_id"])
	require.Equal(t, 0.25, web.Changes[0]["percentage"])
	require.Empty(t, get(merged.Cursor, "&device=web").Changes)

	for i, n := range []int{4200, 4200, 9000} {
		put("/syncs/progress", fmt.Sprintf(`{"document":"large%d","percentage":0.3,"progress":%q}`, i, strings.Repeat("x", n)))
	}
	cursor := web.Cursor
	for i := range 3 {
		p := get(cursor, "")
		require.Len(t, p.Changes, 1)
		require.Equal(t, fmt.Sprintf("large%d", i), p.Changes[0]["document"])
		require.Equal(t, i < 2, p.More)
		cursor = p.Cursor
	}

	// A position written first but committed last must not be skipped by a reader
	// that advances its cursor between the two commits.
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `INSERT INTO unlinked_kosync_progress(user_id,document_hash,updated_at)
		VALUES ($1,'late','2001-01-01')`, user.ID)
	require.NoError(t, err)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- request("PUT", "/syncs/progress", `{"document":"early","percentage":0.1}`) }()
	require.Eventually(t, func() bool {
		var blocked bool
		err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM pg_stat_activity WHERE datname=current_database()
			AND wait_event_type='Lock')`).Scan(&blocked)
		return err == nil && (blocked || len(done) > 0)
	}, 5*time.Second, 10*time.Millisecond)
	mid := get(cursor, "")
	require.NoError(t, tx.Commit(ctx))
	require.Equal(t, 200, (<-done).Code)
	seen := []string{}
	for _, ch := range append(mid.Changes, get(mid.Cursor, "").Changes...) {
		seen = append(seen, ch["document"].(string))
	}
	require.ElementsMatch(t, []string{"early", "late"}, seen)

	// Rebuild from data that predates the feed, including both storage paths.
	sqlDB := stdlib.OpenDBFromPool(pool)
	defer sqlDB.Close()
	require.NoError(t, goose.DownToContext(ctx, sqlDB, "migrations", 6))
	require.NoError(t, goose.UpContext(ctx, sqlDB, "migrations"))
	snapshot := get(0, "")
	require.GreaterOrEqual(t, len(snapshot.Changes), 2)
	require.Equal(t, "late", snapshot.Changes[0]["document"])
	require.Equal(t, "primary", snapshot.Changes[1]["document"])

	// Books can have web progress before an EPUB hash is available. They
	// shouldn't consume page slots or hide subsequent syncable positions.
	before := get(0, "&limit=0")
	other, err := svc.CreateUser(ctx, auth.CreateUserParams{Username: "other", Password: "other-password"})
	require.NoError(t, err)
	exec(`INSERT INTO reading_progress(user_id,book_id) VALUES ($1,$2)`, other.ID, book)
	exec(`INSERT INTO unlinked_kosync_progress(user_id,document_hash) VALUES ($1,'private')`, other.ID)
	exec(`WITH missing AS (INSERT INTO books(title,sort_title) VALUES ('PDF','PDF') RETURNING id)
		INSERT INTO reading_progress(user_id,book_id) SELECT $1,id FROM missing`, user.ID)
	exec(`INSERT INTO unlinked_kosync_progress(user_id,document_hash)
		SELECT $1, 'doc'||i FROM generate_series(1,21) i`, user.ID)
	second := get(before.Cursor, "")
	require.Len(t, second.Changes, 20)
	require.True(t, second.More)
	end := get(second.Cursor, "&limit=50")
	require.Len(t, end.Changes, 1)
	require.Equal(t, "doc21", end.Changes[0]["document"])
	require.False(t, end.More)
}
