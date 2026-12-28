//go:build integration

package integration_test

import (
	"fmt"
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

func TestCrossInkDocuments(t *testing.T) {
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
	handler := kosync.NewHandler(
		pool,
		svc,
		log,
		nil,
	)
	router := api.NewServer(api.ServerParams{
		Config: cfg, Pool: pool, Auth: svc, Log: log, KOSync: handler,
	}).Router()
	for _, name := range []string{"alice", "bob"} {
		_, err := svc.CreateUser(ctx, auth.CreateUserParams{Username: name, Password: name + "-secret"})
		require.NoError(t, err)
	}
	const (
		doc       = "abcdef0123456789abcdef0123456789"
		other     = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		item      = `{"document":"` + doc + `","filename":"Book.epub","title":"Book","authors":"Author"}`
		upload    = `{"items":[` + item + `]}`
		v1        = "/api/v1/"
		documents = v1 + "documents"
		library   = v1 + "progress?include_history=1"
		feed      = v1 + "progress/changes"
		goals     = v1 + "account/reading-goals"
	)
	var user string
	request := func(path, body string, status int) string {
		t.Helper()
		method := "GET"
		if body != "" {
			method = "PUT"
		}
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if user != "" {
			r.Header.Set("x-auth-user", user)
			r.Header.Set("x-auth-key", auth.MD5Hex(user+"-secret"))
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, r)
		require.Equal(t, status, rec.Code)
		return rec.Body.String()
	}
	type object = map[string]any
	get := func(path string) object {
		t.Helper()
		var result object
		decodeJSON(t, strings.NewReader(request(path, "", 200)), &result)
		return result
	}
	first := func(path, key string) object {
		t.Helper()
		rows := get(path)[key].([]any)
		require.Len(t, rows, 1)
		return rows[0].(object)
	}
	put := func(body string, count int) {
		t.Helper()
		before := time.Now().Unix()
		raw := request(documents, body, 200)
		require.Less(t, len(raw), 256)
		ack := map[string]int64{}
		decodeJSON(t, strings.NewReader(raw), &ack)
		require.GreaterOrEqual(t, ack["until"], before)
		require.LessOrEqual(t, ack["until"], time.Now().Unix())
		require.Equal(t, int64(count), ack["accepted"])
	}

	user = "alice"
	today := time.Now().UTC().Truncate(24 * time.Hour)
	counter := fmt.Sprintf(`{"device_id":"ink","items":[{"document":"%s","completed":true,"finished_date":%d}]}`,
		doc, today.Unix())
	request(v1+"stats/books", counter, 200)
	put(upload, 1)
	put(upload, 1)
	put(`{"items":[`+item+`,{"document":"`+strings.ToUpper(doc)+`","filename":"New.epub"},
		{"document":"`+other+`","filename":"Other.epub"}]}`, 3)
	require.Empty(t, get("/syncs/progress/"+doc))
	require.Empty(t, get(feed)["changes"])
	require.Empty(t, get(v1 + "progress")["items"])
	finished := first(library, "items")
	require.Subset(t, finished, object{
		"document": doc, "title": "Book", "author": "Author", "filename": "New.epub",
		"history_only": true, "status": "finished", "progress": nil, "percentage": nil,
	})
	require.Subset(t, first(v1+"stats/activity", "books"), object{"document": doc, "title": "Book", "completed": true})
	request(fmt.Sprintf("%s/%d", goals, today.Year()), `{"target":10}`, 200)
	require.Equal(t, object{"document": doc, "title": "Book"}, first(goals, "recent_finished"))

	user = "bob"
	request(v1+"stats/books", counter, 200)
	private := first(library, "items")
	for _, key := range []string{"title", "author", "filename"} {
		require.Nil(t, private[key])
	}
	put(`{"items":[{"document":"`+doc+`","filename":"Private.epub"}]}`, 1)
	require.Equal(t, "Private.epub", first(v1+"stats/activity", "books")["title"])
	user = "alice"
	require.Equal(t, finished, first(library, "items"))

	user = ""
	request(documents, upload, 401)
	user = "alice"
	// Reject the entire batch, even if the first item would change the display name.
	const change = `{"document":"` + doc + `","filename":"Wrong.epub","title":"Wrong"}`
	for _, bad := range []string{
		`{"items":[]}`, upload + `{}`, upload + strings.Repeat(" ", 1<<20),
		`{"items":[` + strings.Repeat(item+",", 50) + item + `]}`,
		`{"items":[` + change + `,{"document":"bad","filename":"File.epub"}]}`,
		`{"items":[{"document":"` + strings.Repeat("g", 32) + `","filename":"Book.epub"}]}`,
		`{"items":[{"document":"` + doc + `","filename":"` + strings.Repeat("a", 513) + `"}]}`,
		`{"items":[{"document":"` + doc + `","filename":" "}]}`,
		`{"items":[{"document":"` + doc + `","filename":"x","authors":42}]}`,
		`{"items":[{"document":"` + doc + `","filename":"x","title":"a\u0000b"}]}`,
	} {
		request(documents, bad, 403)
	}
	require.Equal(t, finished, first(library, "items"))

	// A sideload's real position and change cursor must survive hint updates.
	request("/syncs/progress", `{"document":"`+other+`","percentage":0.4,"progress":"/p","device_id":"ink"}`, 200)
	position := get("/syncs/progress/" + other)
	changes := get(feed)
	require.Len(t, changes["changes"], 1)
	require.Equal(t, "Other.epub", first(v1+"progress", "items")["filename"])
	put(`{"items":[{"document":"`+other+`","filename":"Other.epub","title":"Now named"}]}`, 1)
	require.Equal(t, "Now named", first(v1+"progress", "items")["title"])
	require.Equal(t, position, get("/syncs/progress/"+other))
	require.Equal(t, changes, get(feed))

	// Once linked, the catalog wins even over subsequent device uploads.
	_, err := pool.Exec(ctx, `WITH book AS (
		INSERT INTO books(title,sort_title,authors_text) VALUES ('Catalog','Catalog','Writer') RETURNING id
	), hashes AS (
		INSERT INTO book_hashes(kosync_hash,book_id,kind,variant,metadata_rev)
		SELECT $1,id,'partial_md5','standard',1 FROM book
	) INSERT INTO book_files(book_id,variant,file_path,file_name,size_bytes,sha256,metadata_rev)
		SELECT id,'standard','/catalog.epub','catalog.epub',100,'sha',1 FROM book`, doc)
	require.NoError(t, err)
	put(upload, 1)
	require.Equal(t, "Catalog", first(goals, "recent_finished")["title"])
	user = "bob"
	require.Subset(t, first(library, "items"), object{
		"title": "Catalog", "author": "Writer", "filename": "catalog.epub",
	})
}
