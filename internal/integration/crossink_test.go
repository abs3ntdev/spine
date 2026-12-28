//go:build integration

package integration_test

import (
	"bytes"
	"encoding/base64"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/kosync"
)

func TestCrossInkFullSyncAlongsideCrossPoint(t *testing.T) {
	pool := accessPool(t)
	log := slog.Default()
	svc := auth.NewService(
		pool,
		nil,
		config.AuthConfig{},
		log,
	)
	for _, name := range []string{"point", "ink"} {
		_, err := svc.CreateUser(t.Context(), auth.CreateUserParams{Username: name, Password: name + "-secret"})
		require.NoError(t, err)
	}
	router := kosync.NewHandler(
		pool,
		svc,
		log,
		nil,
	).Routes()
	request := func(user, path, body string) *bytes.Buffer {
		t.Helper()
		method := http.MethodGet
		if body != "" {
			method = http.MethodPut
		}
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("x-auth-user", user)
		r.Header.Set("x-auth-key", auth.MD5Hex(user+"-secret"))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %s", path, w.Body)
		}
		return w.Body
	}
	type obj = map[string]any
	get := func(user, path string) obj {
		t.Helper()
		reply := obj{}
		decodeJSON(t, request(user, path, ""), &reply)
		return reply
	}
	// CrossInk v2.1.0 StatsUploadClient reserves one byte of its 256-byte buffer for NUL.
	type receipt struct {
		Until    int64
		Accepted uint32
		Counters uint32   `json:"counter_ids"`
		Daily    uint32   `json:"accepted_daily"`
		Sessions []string `json:"accepted_session_ids"`
	}
	upload := func(path, body string) receipt {
		t.Helper()
		before := time.Now().Unix()
		reply := request("ink", path, body)
		require.Less(t, reply.Len(), 256)
		var ack receipt
		decodeJSON(t, reply, &ack)
		require.GreaterOrEqual(t, ack.Until, before)
		require.LessOrEqual(t, ack.Until, time.Now().Unix())
		return ack
	}

	const (
		doc     = "0123456789abcdef0123456789abcdef"
		device  = "crossink-aabbccddeeff"
		session = "ab1234567890abcdef1234567890abcd"
		stats   = "/api/v1/stats/"
		clips   = "/api/v1/clippings/" + doc
		changes = "/api/v1/progress/changes?since=0&limit=0&device=" + device
	)
	// A standard CrossPoint user has already synced this same document.
	request("point", "/syncs/progress", `{"document":"`+doc+`","percentage":0.75,"progress":"",
		"device":"BOOX Picco","device_id":"picco","position":{"pctQ":750000,"spine":2,"page":3,"pages":4}}`)
	request("point", stats+"books", `{"device_id":"picco","items":[{"document":"`+doc+`","seconds":300}]}`)
	require.Equal(t, "OK", get("ink", "/users/auth")["authorized"])
	require.Equal(t, 0.0, get("ink", stats+"summary")["seconds"])
	require.Subset(t, get("ink", changes), obj{"cursor": 0.0, "more": false, "changes": []any{}})

	// StatsUploadPayload sends totals alone, then repeats them with one independently keyed day.
	history := make([]byte, 92)
	history[0] = 1
	const buckets = `"tod":[120,0,0,0],"dow":[120,0,0,0,0,0,0]`
	totals := `{"device_id":"` + device + `","device":"CrossInk","v":5,"sessions":2,"seconds":120,"pages":6,
		"completed":0,"counter_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",` + buckets + `,"anchor_day":8766,
		"streak":1,"history_b64":"` + base64.StdEncoding.EncodeToString(history) + `"`
	const daily = `,"daily":[{"date":"2024-01-01","seconds":120,"counter_id":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}]}`
	const journal = `{"device_id":"` + device + `","items":[{"session_id":"` + session + `","document":"` + doc + `",
		"started_at":1704099600,"ended_at":1704099660,"seconds":60,"utc_offset_minutes":0,
		"start_progress_permille":null,"end_progress_permille":250}]}`
	const book = `{"device_id":"` + device + `","items":[{"document":"` + doc + `","v":5,"sessions":2,"seconds":120,
		"pages":6,"completed":false,"avg_fwd":20,"pace_n":6,"eta":360,"start_manual":false,"finish_manual":false,
		"start_date":1704067200,"finished_date":0,"counter_id":"cccccccccccccccccccccccccccccccc",` + buckets + `}]}`
	const progress = `{"items":[{"document":"` + doc + `","progress":"/body/DocFragment[1]/body/p[2].0",
		"percentage":0.25,"device":"CrossInk","device_id":"` + device + `","position":{"pctQ":250000,
		"spine":0,"page":1,"pages":4,"xpath":"/body/DocFragment[1]/body/p[2].0"}}]}`
	const clipping = `{"items":[{"id":"1234567890abcdef","spine":0,"start_page":1,"end_page":1,"pages":4,
		"start_word":1,"end_word":2,"words":20,"para":2,"chapter":"One","text":"two words",
		"created_at":1704099650,"layout_signature":42,"start_offset":10,"end_offset":19}]}`

	// Simulate a lost response. Retried uploads must still satisfy the firmware's acknowledgement checks.
	for range 2 {
		global := upload(stats+"counters/global", totals+`}`)
		require.Equal(t, uint32(1), global.Counters)
		day := upload(stats+"counters/global", totals+daily)
		require.Equal(t, uint32(1), day.Counters)
		require.Equal(t, uint32(1), day.Daily)
		require.Equal(t, []string{session}, upload(stats+"sessions", journal).Sessions)
		request("ink", "/api/v1/progress/batch", progress)
		books := upload(stats+"counters/books", book)
		require.Equal(t, uint32(1), books.Counters)
		require.Equal(t, uint32(1), books.Accepted)
		require.Equal(t, uint32(1), upload(clips, clipping).Accepted)
	}

	require.Subset(t, get("ink", stats+"summary"), obj{
		"seconds": 120.0, "sessions": 2.0, "pages": 6.0,
		"daily": []any{obj{"date": "2024-01-01", "seconds": 120.0, "minutes": 2.0}},
	})
	// Only the journal supplies per-book daily time. Lifetime counters could mask a lost or duplicated session.
	require.Subset(t, get("ink", stats+"books/"+doc)["combined"], obj{
		"seconds": 120.0, "avg_fwd": 20.0,
		"daily": []any{obj{"date": "2024-01-01", "seconds": 60.0}},
	})
	var head struct{ Cursor uint32 }
	decodeJSON(t, request("ink", changes, ""), &head)
	require.Positive(t, head.Cursor)
	require.Subset(t, get("ink", "/syncs/progress/"+doc), obj{"percentage": 0.25, "device_id": device})
	page := get("ink", clips+"?cursor=0&limit=1&format=reader")
	require.Subset(t, page, obj{"sync_version": 2.0, "document": doc, "more": false})
	require.Positive(t, page["cursor"])
	require.Len(t, page["items"], 1)
	require.Subset(t, page["items"].([]any)[0], obj{
		"id": "1234567890abcdef", "revision": page["cursor"], "deleted": 0.0, "text": "two words",
		"spine": 0.0, "start_page": 1.0, "end_page": 1.0, "pages": 4.0,
		"start_word": 1.0, "end_word": 2.0, "words": 20.0, "chapter": "One", "created_at": 1704099650.0,
		"start_offset": 10.0, "end_offset": 19.0,
	})
	require.Equal(t, 0.75, get("point", "/syncs/progress/"+doc)["percentage"])
	require.Subset(t, get("point", stats+"books/"+doc)["combined"], obj{"seconds": 300.0})
	require.Equal(t, []any{}, get("point", clips)["items"])
}
