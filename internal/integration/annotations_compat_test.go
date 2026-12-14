//go:build integration

package integration_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/crypto"
	"github.com/abs3ntdev/spine/internal/kosync"
)

func TestAnnotationCompatibility(t *testing.T) {
	pool := accessPool(t)
	log := slog.Default()
	svc := auth.NewService(
		pool,
		crypto.NewBox("annotation-integration-test-key"),
		config.AuthConfig{},
		log,
	)
	_, err := svc.CreateInitialAdmin(t.Context(), auth.CreateUserParams{Username: "reader", Password: "reader-pass"})
	require.NoError(t, err)
	server := httptest.NewServer(kosync.NewHandler(pool, svc, log, nil).Routes())
	t.Cleanup(server.Close)
	headers := map[string]string{"x-auth-user": "reader", "x-auth-key": auth.MD5Hex("reader-pass")}
	type item = map[string]any
	type response struct {
		Accepted  int
		Cursor    int64
		More      bool
		Items     []item
		Bookmarks struct{ Upsert []item }
	}
	request := func(t *testing.T, method, path string, body item) response {
		t.Helper()
		url := server.URL + "/api/v1/" + path
		var res *http.Response
		if method == http.MethodGet {
			res = doReq(t, server.Client(), method, url, nil, headers)
		} else {
			res = doJSON(t, server.Client(), method, url, body, headers)
		}
		defer res.Body.Close()
		assertStatus(t, res, http.StatusOK)
		var out response
		decodeJSON(t, res.Body, &out)
		return out
	}
	put := func(t *testing.T, path string, items ...item) {
		t.Helper()
		ack := request(t, "PUT", path, item{"items": items})
		require.Equal(t, len(items), ack.Accepted)
	}
	get := func(t *testing.T, path string, cursor int64) response {
		t.Helper()
		return request(t, "GET", path+"?cursor="+strconv.FormatInt(cursor, 10), nil)
	}

	const koBookmark = "ko-bce15ad6c78dc8059bb7e350e05bdb0d"
	const koClipping = "ko-6f2aa9670ab19cc26eab49f15bc5b64a"
	const xpath = "/body/DocFragment[3]/body/p[12]/text().0"
	const firmwareID = "7280a89cac7f13fb"

	t.Run("companion PDF bookmark and deletion", func(t *testing.T) {
		const path = "bookmarks/0123456789abcdef0123456789abcdef"
		bookmark := item{"id": koBookmark, "xpath": "42", "percentage": 0.42, "summary": "Revisit this page"}
		put(t, path, bookmark)
		page := get(t, path, 0)
		require.Len(t, page.Items, 1)
		require.Equal(t, koBookmark, page.Items[0]["id"])
		require.Equal(t, "42", page.Items[0]["xpath"])
		require.NotContains(t, page.Items[0], "si")
		require.EqualValues(t, page.Cursor, page.Items[0]["revision"])
		require.Empty(t, request(t, "GET", path+"?format=reader", nil).Items)
		put(t, path, item{"id": koBookmark, "deleted": 1})
		delta := get(t, path, page.Cursor)
		require.Equal(t, []item{{"id": koBookmark, "deleted": float64(1), "revision": float64(delta.Cursor)}}, delta.Items)
	})

	t.Run("legacy bookmark updates retain label and visible offset", func(t *testing.T) {
		const path = "bookmarks/123456789abcdef0123456789abcdef0"
		bm := item{
			"id": firmwareID, "xpath": xpath, "percentage": 0.35, "summary": "The opening",
			"si": 3, "pc": 120, "pp": 42, "name": "Reference", "vo": 4294967295,
		}
		put(t, path, bm)
		delete(bm, "name")
		delete(bm, "vo")
		bm["percentage"] = 0.36
		put(t, path, bm)
		page := get(t, path, 0)
		require.Len(t, page.Items, 1)
		require.Equal(t, "Reference", page.Items[0]["name"])
		require.EqualValues(t, 4294967295, page.Items[0]["vo"])
		put(t, path, bm)
		require.Empty(t, get(t, path, page.Cursor).Items)
		bm["name"], bm["vo"] = "", 0
		put(t, path, bm)
		delta := get(t, path, page.Cursor)
		require.Len(t, delta.Items, 1)
		require.Equal(t, "", delta.Items[0]["name"])
		require.EqualValues(t, 0, delta.Items[0]["vo"])
		bm["vo"] = nil
		put(t, path, bm)
		cleared := get(t, path, delta.Cursor)
		require.Len(t, cleared.Items, 1)
		require.NotContains(t, cleared.Items[0], "vo")
	})

	t.Run("native KOReader note is longer than firmware label", func(t *testing.T) {
		const doc = "23456789abcdef0123456789abcdef01"
		title := strings.Repeat("An important paragraph. ", 7) + "Keep this ending."
		request(t, "POST", "koreader/sync/"+doc, item{"bookmarks": []item{{
			"datetime": "2026-04-02 08:30:15", "pos": xpath, "note": title,
		}}})
		put(t, "bookmarks/"+doc, item{"id": firmwareID, "xpath": xpath, "percentage": 0.35, "summary": "Opening"})
		sync := request(t, "POST", "koreader/sync/"+doc, item{})
		require.Len(t, sync.Bookmarks.Upsert, 1)
		require.Equal(t, title, sync.Bookmarks.Upsert[0]["note"])
	})

	t.Run("companion shortcut metadata edits and retries", func(t *testing.T) {
		const path = "clippings/0123456789abcdef0123456789abcdef"
		clip := item{
			"id": koClipping, "spine": 0, "chapter": "Part III", "text": "The river flowed.",
			"note": "Watch the tide", "color": "green",
		}
		put(t, path, clip)
		page := get(t, path, 0)
		require.Len(t, page.Items, 1)
		require.Subset(t, page.Items[0], item{"id": koClipping, "note": "Watch the tide", "color": "green"})
		require.NotContains(t, page.Items[0], "start_offset")
		clip["note"] = "Watch the tide again"
		delete(clip, "color")
		put(t, path, clip)
		edit := get(t, path, page.Cursor)
		require.Len(t, edit.Items, 1)
		require.Equal(t, clip["note"], edit.Items[0]["note"])
		require.Equal(t, "green", edit.Items[0]["color"])
		put(t, path, clip)
		require.Empty(t, get(t, path, edit.Cursor).Items)
		delete(clip, "note")
		clip["color"] = "red"
		put(t, path, clip)
		color := get(t, path, edit.Cursor)
		require.Len(t, color.Items, 1)
		require.Equal(t, "Watch the tide again", color.Items[0]["note"])
		require.Equal(t, "red", color.Items[0]["color"])
		clip["note"], clip["color"] = "", ""
		put(t, path, clip)
		cleared := get(t, path, color.Cursor)
		require.Len(t, cleared.Items, 1)
		require.Subset(t, cleared.Items[0], item{"note": "", "color": ""})
		put(t, path, item{"id": koClipping, "deleted": 1})
		put(t, path, clip)
		delta := get(t, path, cleared.Cursor)
		require.Equal(t, []item{{"id": koClipping, "deleted": float64(1), "revision": float64(delta.Cursor)}}, delta.Items)
	})

	t.Run("reader skips unlocated shortcuts before pagination", func(t *testing.T) {
		const path = "clippings/3456789abcdef0123456789abcdef012"
		put(t, path, item{"id": koClipping, "spine": 0, "text": "The river flowed.", "note": "", "color": ""})
		put(t, path, item{
			"id": "c0ffee0011223344", "spine": 7, "start_page": 12, "end_page": 13, "pages": 40,
			"start_word": 5, "end_word": 22, "words": 30, "created_at": 1752300000,
			"text": "So we beat on", "note": "Closing", "color": "blue",
		})
		page := request(t, "GET", path+"?cursor=0&limit=1&format=reader", nil)
		require.Len(t, page.Items, 1)
		require.Equal(t, "c0ffee0011223344", page.Items[0]["id"])
		require.NotContains(t, page.Items[0], "note")
		require.NotContains(t, page.Items[0], "color")
		require.False(t, page.More)
		put(t, path, page.Items[0])
		require.Empty(t, get(t, path, page.Cursor).Items)
		all := get(t, path, 0)
		require.Len(t, all.Items, 2)
		require.Subset(t, all.Items[1], item{"note": "Closing", "color": "blue"})
		clip := page.Items[0]
		clip["note"], clip["color"] = nil, nil
		put(t, path, clip)
		cleared := get(t, path, page.Cursor)
		require.Len(t, cleared.Items, 1)
		require.Subset(t, cleared.Items[0], item{"note": "", "color": ""})
	})
}
