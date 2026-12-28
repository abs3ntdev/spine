//go:build integration

package integration_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/abs3ntdev/spine/internal/api"
	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/kosync"
)

func TestCompanionStreak(t *testing.T) {
	ctx := t.Context()
	pool := accessPool(t)
	cfg := &config.Config{}
	log := slog.Default()
	svc := auth.NewService(
		pool,
		nil,
		cfg.Auth,
		log,
	)
	h := kosync.NewHandler(
		pool,
		svc,
		log,
		nil,
	)
	router := api.NewServer(api.ServerParams{Config: cfg, Pool: pool, Log: log, Auth: svc, KOSync: h}).Router()
	alice, err := svc.CreateUser(ctx, auth.CreateUserParams{Username: "alice", Password: "alice-secret"})
	require.NoError(t, err)
	_, err = svc.CreateUser(ctx, auth.CreateUserParams{Username: "bob", Password: "bob-secret"})
	require.NoError(t, err)

	type obj = map[string]any
	user := "alice"
	request := func(method, path string, body obj) *httptest.ResponseRecorder {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			require.NoError(t, json.NewEncoder(&buf).Encode(body))
		}
		r := httptest.NewRequest(method, "/api/v1/stats/"+path, &buf)
		r.Header.Set("Content-Type", "application/json")
		if user != "" {
			r.Header.Set("x-auth-user", user)
			r.Header.Set("x-auth-key", auth.MD5Hex(user+"-secret"))
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, r)
		return rec
	}
	upload := func(method, path string, body obj) {
		t.Helper()
		rec := request(method, path, body)
		require.Equal(
			t,
			200,
			rec.Code,
			rec.Body.String(),
		)
	}
	const path = "streak?tz=300"
	today := time.Now().UTC().Add(-5 * time.Hour).Truncate(24 * time.Hour)
	epoch, err := time.Parse(time.DateOnly, "2000-01-01")
	require.NoError(t, err)
	anchor := int(today.Sub(epoch) / (24 * time.Hour))
	check := func(longest, current int, history []byte) {
		t.Helper()
		rec := request("GET", path, nil)
		require.Equal(t, 200, rec.Code)
		require.Contains(t, rec.Header().Get("Content-Type"), "application/json")
		require.Less(t, rec.Body.Len(), 256)
		want, err := json.Marshal(obj{
			"v": 1, "anchor_day": anchor, "streak": longest, "current_streak": current, "history_b64": history,
		})
		require.NoError(t, err)
		require.JSONEq(t, string(want), rec.Body.String())
	}

	// One old counter spans the 730-day cutoff. Only its newest day fits,
	// but all ten days count toward the record, not the reported lifetime field.
	old := make([]byte, 92)
	old[0], old[1] = 0xff, 0x03
	upload("PUT", "global", obj{
		"device_id": "a", "counter_id": strings.Repeat("1", 32), "seconds": 10, "streak": 999,
		"anchor_day": anchor - 729, "history_b64": old,
	})
	shifted := make([]byte, 92)
	shifted[0] = 0x61 // 2, 7 and 8 days ago
	upload("PUT", "global", obj{
		"device_id": "a", "seconds": 3, "anchor_day": anchor - 2, "history_b64": shifted,
	})
	want := make([]byte, 92)
	want[0], want[1], want[91] = 0x84, 1, 2
	check(10, 0, want)

	// A fast device clock still supplies yesterday. Future days and zero
	// seconds must not extend the run; overlapping evidence counts once.
	fast := make([]byte, 92)
	fast[0] = 0x17 // three future days and yesterday
	date := func(ago int) string { return today.AddDate(0, 0, -ago).Format(time.DateOnly) }
	upload("PUT", "global", obj{
		"device_id": "b", "seconds": 4, "anchor_day": anchor + 3, "history_b64": fast,
		"daily": []obj{
			{"date": date(3), "seconds": 1}, {"date": date(7), "seconds": 1},
			{"date": date(9), "seconds": 0}, {"date": date(-1), "seconds": 1},
		},
	})
	// At UTC-05 this sync falls four days ago. Sessions and page timers
	// supply the next two dates without any progress advances.
	doc := strings.Repeat("a", 32)
	_, err = pool.Exec(
		ctx,
		`INSERT INTO progress_events(user_id,document_hash,percentage,accepted,created_at)
		 VALUES ($1,$2,0.25,true,$3)`,
		alice.ID,
		doc,
		today.AddDate(0, 0, -3).Add(2*time.Hour),
	)
	require.NoError(t, err)
	start := today.AddDate(0, 0, -5).Unix()
	upload("PUT", "sessions", obj{"device_id": "c", "items": []obj{{
		"document": doc, "session_id": "one", "started_at": start, "ended_at": start + 60, "seconds": 60,
	}}})
	upload("POST", "koreader/pages", obj{"device_id": "d", "document": doc, "pages": []obj{{
		"page": 1, "total_pages": 50, "start_time": start - 86400, "duration": 20, "utc_offset_minutes": 0,
	}}})
	want[0] = 0xfe
	check(10, 8, want)
	upload("PUT", "global", obj{"device_id": "c", "seconds": 1, "daily": []obj{{"date": date(0), "seconds": 1}}})
	want[0] = 0xff
	check(10, 9, want)

	user = "bob"
	check(0, 0, make([]byte, 92))

	// The record can exceed a full bitmap, but current cannot. Neither a
	// future counter nor the six padding bits may extend the record.
	full := bytes.Repeat([]byte{0xff}, 92)
	upload("PUT", "global", obj{
		"device_id": "a", "seconds": 731, "anchor_day": anchor, "history_b64": full,
		"daily": []obj{{"date": date(730), "seconds": 1}, {"date": date(-1), "seconds": 1}},
	})
	full[91] = 3
	check(731, 730, full)

	user = ""
	require.Equal(t, 401, request("GET", path, nil).Code)
}
