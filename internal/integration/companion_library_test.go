//go:build integration

package integration_test

import (
	"fmt"
	"log/slog"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/abs3ntdev/spine/internal/api"
	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/kosync"
)

func TestCompanionLibrary(t *testing.T) {
	ctx := t.Context()
	pool := accessPool(t)
	log := slog.Default()
	cfg := &config.Config{}
	svc := auth.NewService(pool, nil, cfg.Auth, log)
	router := api.NewServer(api.ServerParams{
		Config: cfg, Pool: pool, Auth: svc, Log: log, KOSync: kosync.NewHandler(pool, svc, log, nil),
	}).Router()
	create := func(name string) uuid.UUID {
		t.Helper()
		u, err := svc.CreateUser(ctx, auth.CreateUserParams{Username: name, Password: name + "-secret"})
		require.NoError(t, err)
		return u.ID
	}
	alice, bob := create("alice"), create("bob")
	var user string
	request := func(method, path, body string, status int) string {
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
		return rec.Body.String()
	}
	type item = map[string]any
	type page struct {
		Items []item
		Next  *string
	}
	get := func(path string) page {
		t.Helper()
		var p page
		decodeJSON(t, strings.NewReader(request("GET", path, "", 200)), &p)
		require.NotNil(t, p.Items)
		return p
	}
	const library = "progress?limit=500&include_history=1"
	const rate = "documents/ALIAS/rating"
	request("GET", library, "", 401)
	request("GET", "clippings", "", 401)
	request("PUT", rate, `{"rating":4}`, 401)
	user = "alice"
	for _, cursor := range []string{"", "123", "a:doc", "123:bad/hash"} {
		request("GET", library+"&cursor="+cursor, "", 403)
	}

	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	book, past := uuid.New(), uuid.New()
	exec(`INSERT INTO books(id,title,sort_title,authors_text,page_count) VALUES
		($1,'Current','Current','Author',350), ($2,'Past','Past','Writer',100)`, book, past)
	exec(`INSERT INTO book_hashes(kosync_hash,book_id,kind,variant,metadata_rev) VALUES
		('primary',$1,'partial_md5','standard',2), ('alias',$1,'partial_md5','picco',2),
		('history',$2,'partial_md5','standard',1)`, book, past)
	exec(`INSERT INTO reading_progress(user_id,book_id,percentage,progress_locator,device_id,position_json,updated_at)
		VALUES ($1,$2,0.4,'/p','reader','{"page":4,"pages":10}',to_timestamp(1700000000))`, alice, book)
	exec(`INSERT INTO unlinked_kosync_progress(user_id,document_hash,percentage,title_hint,updated_at) VALUES
		($1,'Side',0.7,'Sideload',to_timestamp(1700000000)), ($1,'side',0.1,'Old',to_timestamp(1600000000)),
		($1,'alias',0.2,'Old linked copy',to_timestamp(1600000000))`, alice)
	exec(`INSERT INTO reading_sessions(user_id,book_id,document_hash,session_id,started_at,ended_at) VALUES
		($1,$2,'history','s',to_timestamp(1600000000),to_timestamp(1600000100))`, alice, past)
	exec(`INSERT INTO stats_counter_snapshots(user_id,device_id,document_hash,counter_id,stats,updated_at)
		SELECT $1, d, 'done', repeat('a',32), '{"completed":1}', to_timestamp(1800000000)
		FROM unnest(ARRAY['one','two']) d`, alice)
	require.Len(t, get("progress").Items, 2)
	all := get(library)
	require.Len(t, all.Items, 4)
	for i, doc := range []string{"done", "primary", "Side", "history"} {
		require.Equal(t, doc, all.Items[i]["document"])
	}
	for _, row := range []item{all.Items[0], all.Items[3]} {
		require.Equal(t, true, row["history_only"])
		for _, key := range []string{"percentage", "progress", "device", "device_id"} {
			require.Contains(t, row, key)
			require.Nil(t, row[key])
		}
	}
	require.Equal(t, "finished", all.Items[0]["status"])
	require.Equal(t, "paused", all.Items[3]["status"])
	require.Equal(t, "Sideload", all.Items[2]["title"])
	require.Subset(t, all.Items[1], item{
		"title": "Current", "author": "Author", "aliases": []any{"alias"}, "page_count": 350.0,
		"page": 4.0, "pages": 10.0, "percentage": 0.4, "progress": "/p", "device_id": "reader", "history_only": false,
	})
	const two = "progress?limit=2&include_history=1"
	first := get(two)
	require.NotNil(t, first.Next)
	require.Equal(t, "1700000000:primary", *first.Next)
	last := get(two + "&cursor=" + url.QueryEscape(*first.Next))
	require.Nil(t, last.Next)
	require.Equal(t, all.Items, append(first.Items, last.Items...))

	for _, value := range []string{
		`{}`, `{"rating":"4"}`, `{"rating":0}`, `{"rating":5.1}`, `{"rating":1.001}`, `{"rating":null}{}`,
	} {
		request("PUT", rate, value, 403)
	}
	require.JSONEq(t, `{"document":"primary","user_rating":4.35}`, request("PUT", rate, `{"rating":4.35}`, 200))
	request("PUT", "documents/side/rating", `{"rating":0.5}`, 200)
	request("PUT", "clippings/alias", `{"items":[{"id":"one","spine":1,"text":"quote","created_at":100},
		{"id":"gone","deleted":1}]}`, 200)
	request("PUT", "clippings/side", `{"items":[{"id":"one","spine":2,"text":"second","created_at":200}]}`, 200)
	user = "bob"
	require.JSONEq(t, `{"items":[],"next":null}`, request("GET", library, "", 200))
	require.Empty(t, get("clippings").Items)
	exec(`INSERT INTO reading_progress(user_id,book_id,status) VALUES ($1,$2,'on_hold')`, bob, book)
	request("PUT", "documents/primary/rating", `{"rating":5}`, 200)
	request("PUT", "clippings/primary", `{"items":[{"id":"one","spine":1,"text":"private"}]}`, 200)
	require.Equal(t, "paused", get(library).Items[0]["status"])
	user = "alice"
	current := get(library)
	require.Equal(t, 4.35, current.Items[1]["user_rating"])
	require.Nil(t, current.Items[1]["rating"])
	require.Equal(t, 0.5, current.Items[2]["user_rating"])
	request("PUT", "documents/primary/rating", `{"rating":null}`, 200)
	require.Equal(t, all.Items[1], get(library).Items[1])
	clips := get("clippings").Items
	require.Len(t, clips, 2)
	require.Equal(t, "Side", clips[0]["document"])
	require.Equal(t, "primary", clips[1]["document"])
	require.Equal(t, "quote", clips[1]["text"])
	var edit item
	body := fmt.Sprintf(`{"note":"new","revision":%v}`, clips[1]["revision"])
	decodeJSON(t, strings.NewReader(request("PATCH", "clippings/primary/one", body, 200)), &edit)
	require.NotEqual(t, clips[1]["revision"], edit["revision"])
	require.Subset(t, get("clippings").Items[1], edit)
	user = "bob"
	require.Equal(t, 5.0, get(library).Items[0]["user_rating"])

	// A replacement EPUB changes the preferred hash, not the reader's rating.
	exec(`INSERT INTO book_hashes(kosync_hash,book_id,kind,variant,metadata_rev)
		VALUES ('replacement',$1,'partial_md5','standard',3)`, book)
	require.Subset(t, get(library).Items[0], item{"document": "replacement", "user_rating": 5.0})
	request("PUT", rate, `{"rating":null}`, 200)
	require.Nil(t, get(library).Items[0]["user_rating"])

	// The app follows progress cursors, but treats a full hub as a partial cache.
	exec(`INSERT INTO unlinked_kosync_progress(user_id,document_hash,updated_at)
		SELECT $1,'doc-'||n,to_timestamp(1600000000) FROM generate_series(1,500) n`, bob)
	full := get(library)
	require.Len(t, full.Items, 500)
	require.NotNil(t, full.Next)
	require.Len(t, get(library+"&cursor="+url.QueryEscape(*full.Next)).Items, 1)
	exec(`INSERT INTO annotations(user_id,document_hash,clipping_id,created_at_unix)
		SELECT $1,'doc-1',n,1600000000+n FROM generate_series(1,5000) n`, bob)
	hub := get("clippings").Items
	require.Len(t, hub, 5000)
	require.Equal(t, "2", hub[4999]["id"])
}
