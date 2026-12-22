//go:build integration

package integration_test

import (
	"encoding/base64"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/abs3ntdev/spine/internal/api"
	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/kosync"
)

func TestCompanionStats(t *testing.T) {
	ctx := t.Context()
	pool := accessPool(t)
	cfg := &config.Config{}
	log := slog.Default()
	svc := auth.NewService(pool, nil, cfg.Auth, log)
	router := api.NewServer(api.ServerParams{Config: cfg, Pool: pool, Log: log, Auth: svc, KOSync: kosync.NewHandler(pool, svc, log, nil)}).Router()
	create := func(name string) uuid.UUID {
		t.Helper()
		u, err := svc.CreateUser(ctx, auth.CreateUserParams{Username: name, Password: name + "-secret"})
		require.NoError(t, err)
		return u.ID
	}
	alice := create("alice")
	create("bob")
	var user string
	request := func(method, path, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "/api/v1/"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if user != "" {
			r.Header.Set("x-auth-user", user)
			r.Header.Set("x-auth-key", auth.MD5Hex(user+"-secret"))
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, r)
		require.Equal(t, status, rec.Code, rec.Body.String())
		return rec
	}
	type obj = map[string]any
	get := func(path string) obj {
		t.Helper()
		var v obj
		decodeJSON(t, request("GET", path, "", 200).Body, &v)
		return v
	}
	const (
		doc       = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		alias     = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		bookStats = "stats/books/" + alias
		goals     = "account/reading-goals"
		export    = "stats/sessions/export"
	)
	for _, path := range []string{"stats/summary", "stats/activity", bookStats, export, goals} {
		request("GET", path, "", 401)
	}
	request("PUT", goals+"/2023", `{"target":5}`, 401)
	request("DELETE", goals+"/2023", "", 401)
	user = "alice"
	request("GET", "stats/books/bad:doc", "", 403)
	for _, invalid := range []string{`{"target":"5"}`, `{"target":0}`, `{"target":3.5}`, `{"target":10001}`, `{} {}`} {
		request("PUT", goals+"/2023", invalid, 400)
	}
	request("PUT", goals+"/1999", `{"target":1}`, 400)
	request("DELETE", goals+"/02023", "", 400)
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	id := uuid.New()
	exec(`INSERT INTO books(id,title,sort_title,page_count) VALUES ($1,'Novel','Novel',100)`, id)
	exec(`INSERT INTO book_hashes(kosync_hash,book_id,kind,variant,metadata_rev) VALUES
		($1,$3,'partial_md5','standard',2),($2,$3,'partial_md5','picco',1)`, doc, alias, id)
	// 60 active seconds over two minutes straddling Sunday/Monday at UTC-01.
	request("PUT", "stats/sessions", `{"device_id":"a","items":[{"document":"`+doc+`","session_id":"one",
		"started_at":1704070740,"ended_at":1704070860,"seconds":60,"utc_offset_minutes":-60}]}`, 200)
	history := make([]byte, 92)
	history[0] = 1
	for i, device := range []string{"a", "b"} {
		request("PUT", "stats/global", fmt.Sprintf(`{"device_id":"%s","device":"Reader","seconds":40,
			"sessions":1,"pages":3,"completed":1,"anchor_day":%d,"history_b64":"%s",
			"daily":[{"date":"2023-12-31","seconds":40}]}`, device, 9000+i, base64.StdEncoding.EncodeToString(history)), 200)
	}
	summary := get("stats/summary")
	require.Subset(t, summary, obj{"seconds": 110.0, "sessions": 2.0, "pages": 6.0, "completed": 2.0,
		"anchor_day": 9001.0, "streak": 2.0, "current_streak": 2.0})
	require.Equal(t, []any{0.0, 0.0, 30.0, 30.0}, summary["tod"])
	require.Equal(t, []any{30.0, 0.0, 0.0, 0.0, 0.0, 0.0, 30.0}, summary["dow"])
	require.Equal(t, []any{obj{"date": "2023-12-31", "seconds": 80.0, "minutes": 80.0 / 60},
		obj{"date": "2024-01-01", "seconds": 30.0, "minutes": 0.5}}, summary["daily"])
	request("PUT", "stats/books", `{"device_id":"a","items":[{"document":"`+alias+`","seconds":40,"avg_fwd":2,"pace_n":3,
		"daily":[{"date":"2023-12-31","seconds":90}]},{"document":"`+doc+`","seconds":10,"avg_fwd":10,"pace_n":1}]}`, 200)
	stats := get(bookStats)
	require.Len(t, stats["devices"], 2)
	require.Subset(t, stats["combined"], obj{"seconds": 60.0, "sessions": 1.0, "avg_fwd": 4.0, "completed": false,
		"daily": []any{obj{"date": "2023-12-31", "seconds": 90.0}, obj{"date": "2024-01-01", "seconds": 30.0}}})
	require.Equal(t, []any{"2023-12-31", "2024-01-01"}, get("stats/activity?tz=-840")["reading_days"])
	exec(`INSERT INTO progress_events(user_id,book_id,document_hash,percentage,accepted,created_at) VALUES
		($1,$2,$3,0.2,true,'2023-12-29 18:00Z'),($1,$2,$4,0.4,true,'2023-12-31 00:30Z'),
		($1,$2,$3,1.0,false,'2023-12-31 02:00Z'),($1,$2,$4,0.99,true,'2024-01-01 00:15Z')`, alice, id, doc, alias)
	activity := get("stats/activity?tz=60")
	require.Equal(t, 99.0, activity["pages_total"])
	require.Equal(t, []any{"2023-12-29", "2023-12-30", "2023-12-31", "2024-01-01"}, activity["reading_days"])
	require.Len(t, activity["books"], 1)
	require.Subset(t, activity["books"].([]any)[0], obj{"document": doc, "completed": true, "days_to_finish": 3.0})
	days := activity["days"].([]any)
	require.Len(t, days, 3)
	require.Subset(t, days[0], obj{"pages": 0.0, "syncs": 1.0})
	require.Subset(t, days[1], obj{"pages": 20.0, "syncs": 1.0})
	require.Subset(t, days[2], obj{"pages": 59.0, "syncs": 1.0})
	require.Equal(t, get("stats/activity"), get("stats/activity?tz=841"))
	rec := request("GET", export+"?tz=60", "", 200)
	require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	require.Equal(t, `attachment; filename="reading_sessions.jsonl"`, rec.Header().Get("Content-Disposition"))
	require.Equal(t, "application/x-ndjson; charset=utf-8", rec.Header().Get("Content-Type"))
	lines := strings.Split(rec.Body.String(), "\n")
	require.Len(t, lines, 4)
	require.JSONEq(t, `{"doc":"`+doc+`","title":"Novel","start":1703937540,"secs":1500,"tz":1,"from":2000,"to":4000}`, lines[0])
	require.JSONEq(t, `{"doc":"`+doc+`","title":"Novel","start":1704023940,"secs":30,"tz":1,"from":0,"to":0}`, lines[1])
	require.JSONEq(t, `{"doc":"`+doc+`","title":"Novel","start":1704070740,"secs":60,"tz":-60,"from":0,"to":0}`, lines[2])
	// Device dates must not cross into the previous year even west of UTC.
	request("PUT", "stats/books", `{"device_id":"a","items":[{"document":"offline","completed":true,"finished_date":1704067200}]}`, 200)
	request("PUT", goals+"/2024", `{"target":1}`, 200)
	request("PUT", goals+"/2024", `{"target":12}`, 200)
	request("PUT", goals+"/2023", `{"target":8}`, 200)
	require.Equal(t, []any{obj{"year": 2023.0, "target": 8.0, "completed": 1.0}, obj{"year": 2024.0, "target": 12.0, "completed": 1.0}}, get(goals + "?tz=60")["goals"])
	require.Equal(t, 2.0, get(goals)["goals"].([]any)[1].(obj)["completed"])

	// The 30-50% measured interval overlaps both the 20-40 and 40-99% syncs.
	// Its recorded date stays fixed while the later sync moves with the viewer.
	request("PUT", "stats/sessions", `{"device_id":"c","items":[{"document":"`+alias+`","session_id":"two",
		"started_at":1703955600,"ended_at":1703956200,"seconds":600,
		"start_progress_permille":300,"end_progress_permille":500}]}`, 200)
	days = get("stats/activity?tz=60")["days"].([]any)
	require.Subset(t, days[1], obj{"day": "2023-12-30", "pages": 30.0})
	require.Subset(t, days[2], obj{"day": "2023-12-31", "pages": 49.0})
	days = get("stats/activity?tz=-330")["days"].([]any)
	require.Subset(t, days[1], obj{"day": "2023-12-30", "pages": 20.0, "syncs": 0.0})
	require.Subset(t, days[2], obj{"day": "2023-12-31", "pages": 10.0})
	require.Subset(t, days[3], obj{"day": "2024-01-01", "pages": 49.0})

	// A KOReader history completion needs no progress sync. Exclude future dates.
	recentID := uuid.New()
	exec(`INSERT INTO books(id,title,sort_title) VALUES ($1,'Recent','Recent')`, recentID)
	exec(`INSERT INTO book_hashes(kosync_hash,book_id,kind,variant,metadata_rev)
		VALUES ('recent',$1,'partial_md5','standard',1)`, recentID)
	exec(`INSERT INTO reading_progress(user_id,book_id,status,finished_at,koreader_finished_at,koreader_finished_on)
		VALUES ($1,$2,'finished','2021-01-01','2021-01-01',(now() AT TIME ZONE 'UTC')::date)`, alice, recentID)
	request("PUT", "stats/books", `{"device_id":"a","items":[{"document":"future","completed":true,"finished_date":4102444800}]}`, 200)
	require.Equal(t, []any{obj{"document": "recent", "title": "Recent"}}, get(goals)["recent_finished"])
	user = "bob"
	require.Empty(t, get(goals)["goals"])
	require.Empty(t, get("stats/summary")["devices"])
	require.JSONEq(t, `{"books":[],"days":[],"reading_days":[],"pages_total":0,"page_counts_pending":0}`,
		request("GET", "stats/activity", "", 200).Body.String())
	require.Equal(t, 0.0, get(bookStats)["combined"].(obj)["seconds"])
	require.Empty(t, request("GET", export, "", 200).Body.String())
	request("DELETE", goals+"/2023", "", 200)
	user = "alice"
	require.Len(t, get(goals)["goals"], 2)
	request("DELETE", goals+"/2023", "", 200)
	require.JSONEq(t, fmt.Sprintf(`{"year":%d,"goals":[]}`, time.Now().UTC().Year()), request("DELETE", goals+"/2024", "", 200).Body.String())
}
