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

	"github.com/abs3ntdev/spine/internal/api"
	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/crypto"
	"github.com/abs3ntdev/spine/internal/kosync"
	"github.com/abs3ntdev/spine/internal/library"
	"github.com/abs3ntdev/spine/internal/model"
)

func TestAnnotationCompatibility(t *testing.T) {
	pool := accessPool(t)
	log := slog.Default()
	cfg := &config.Config{Auth: config.AuthConfig{SessionTTLHours: 1}}
	svc := auth.NewService(pool, crypto.NewBox("annotation-integration-test-key"), cfg.Auth, log)
	server := httptest.NewServer(api.NewServer(api.ServerParams{
		Config: cfg, Pool: pool, Auth: svc, Log: log,
		Library: library.NewService(pool, cfg, nil, log),
		KOSync:  kosync.NewHandler(pool, svc, log, nil),
	}).Router())
	t.Cleanup(server.Close)
	web := newCookieClient(t)
	setup := doJSON(t, web, "POST", server.URL+"/api/v1/auth/setup", map[string]string{
		"username": "reader", "display_name": "Reader", "password": "reader-pass",
	}, nil)
	assertStatus(t, setup, 201)
	setup.Body.Close()
	headers := map[string]string{"x-auth-user": "reader", "x-auth-key": auth.MD5Hex("reader-pass")}
	type item = map[string]any
	type response struct {
		Accepted  int
		Cursor    int64
		More      bool
		Items     []item
		Bookmarks struct {
			Upsert []item
			Delete []string
		}
		Annotations struct{ Upsert []item }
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

	link := func(t *testing.T, docs ...string) string {
		t.Helper()
		var id string
		err := pool.QueryRow(t.Context(), `INSERT INTO books(title,sort_title) VALUES ('Book','Book') RETURNING id::text`).Scan(&id)
		require.NoError(t, err)
		for _, doc := range docs {
			_, err := pool.Exec(t.Context(), `INSERT INTO book_hashes(kosync_hash,book_id,kind,variant,metadata_rev)
				VALUES ($1,$2,'partial_md5','standard',1)`, doc, id)
			require.NoError(t, err)
		}
		return server.URL + "/api/v1/books/" + id + "/annotations"
	}
	webGet := func(t *testing.T, url string) model.Annotation {
		t.Helper()
		res := doReq(t, web, "GET", url, nil, nil)
		defer res.Body.Close()
		assertStatus(t, res, 200)
		var result struct{ Annotations []model.Annotation }
		decodeJSON(t, res.Body, &result)
		require.Len(t, result.Annotations, 1)
		return result.Annotations[0]
	}
	webPatch := func(t *testing.T, url string, edit item, status int) model.Annotation {
		t.Helper()
		res := doJSON(t, web, "PATCH", url, edit, nil)
		defer res.Body.Close()
		assertStatus(t, res, status)
		var ann model.Annotation
		if status == 200 {
			decodeJSON(t, res.Body, &ann)
		}
		return ann
	}

	const koBookmark = "ko-bce15ad6c78dc8059bb7e350e05bdb0d"
	const koClipping = "ko-6f2aa9670ab19cc26eab49f15bc5b64a"
	const xpath = "/body/DocFragment[3]/body/p[12]/text().0"
	const firmwareID = "7280a89cac7f13fb"

	t.Run("web edits survive stale reader replay across aliases", func(t *testing.T) {
		url := link(t, "standard", "picco")
		clip := item{"id": firmwareID, "spine": 1, "text": "Quote", "note": "A", "color": "red"}
		put(t, "clippings/picco", clip)
		first := webGet(t, url)
		require.Equal(t, "A", first.Note)
		editURL := url + "/" + first.ID.String()
		edited := webPatch(t, editURL, item{"revision": first.Revision, "note": "B", "color": "blue"}, 200)
		require.Greater(t, edited.Revision, first.Revision)
		put(t, "clippings/STANDARD", clip)
		current := webGet(t, url)
		require.Equal(t, "B", current.Note)
		require.Equal(t, "blue", current.Color)
		require.Equal(t, edited.Revision, current.Revision)
		cleared := webPatch(t, editURL, item{"note": ""}, 200) // Legacy client.
		clip["start_page"] = 4
		put(t, "clippings/picco", clip)
		delta := get(t, "clippings/standard", cleared.Revision)
		require.Len(t, delta.Items, 1)
		require.Subset(t, delta.Items[0], item{"note": "", "start_page": float64(4)})
	})

	t.Run("web optimistic revision", func(t *testing.T) {
		url := link(t, "optimistic")
		clip := item{"id": firmwareID, "spine": 1, "text": "Quote"}
		put(t, "clippings/optimistic", clip)
		first := webGet(t, url)
		editURL := url + "/" + first.ID.String()
		updated := webPatch(t, editURL, item{"revision": first.Revision, "note": "", "color": "blue"}, 200)
		webPatch(t, editURL, item{"revision": first.Revision, "color": "red"}, 409)
		require.Equal(t, updated, webGet(t, url))
		// A reader that omitted notes can later replay an old value. An
		// explicit web clear must win even if the stored note was empty.
		clip["note"] = "old"
		put(t, "clippings/optimistic", clip)
		require.Empty(t, webGet(t, url).Note)
	})

	t.Run("companion PATCH", func(t *testing.T) {
		url := link(t, "primary", "alternate")
		clip := item{"id": firmwareID, "spine": 1, "text": "Quote", "note": "A"}
		put(t, "clippings/primary", clip)
		original := webGet(t, url)
		endpoint := server.URL + "/api/v1/clippings/ALTERNATE/" + firmwareID
		patch := func(body item, credentials map[string]string, status int) item {
			t.Helper()
			res := doJSON(t, server.Client(), "PATCH", endpoint, body, credentials)
			defer res.Body.Close()
			assertStatus(t, res, status)
			var out item
			decodeJSON(t, res.Body, &out)
			return out
		}
		edit := item{"note": "B", "revision": original.Revision}
		patch(edit, nil, 401)
		_, err := svc.CreateUser(t.Context(), auth.CreateUserParams{Username: "other", Password: "other-pass"})
		require.NoError(t, err)
		other := map[string]string{"x-auth-user": "other", "x-auth-key": auth.MD5Hex("other-pass")}
		require.Equal(t, "Clipping not found", patch(edit, other, 404)["message"])
		for _, invalid := range []item{
			{"note": "B"}, {"revision": original.Revision}, {"note": nil, "revision": -1},
			{"note": 2, "revision": 1}, {"note": "B", "revision": 1.5}, {"note": "B", "revision": 1 << 53},
			{"note": strings.Repeat("é", 2049), "revision": original.Revision},
		} {
			require.Equal(t, "Invalid note or revision", patch(invalid, headers, 400)["message"])
		}
		out := patch(edit, headers, 200)
		put(t, "clippings/primary", clip)
		updated := webGet(t, url)
		require.Equal(t, "B", updated.Note)
		require.Greater(t, updated.Revision, original.Revision)
		require.Equal(t, original.Version+1, updated.Version)
		require.Equal(t, item{"note": "B", "revision": float64(updated.Revision)}, out)
		require.Equal(t, out, patch(out, headers, 200))
		require.Equal(t, "Clipping changed. Reload it and try again.", patch(edit, headers, 409)["message"])
		cleared := patch(item{"note": nil, "revision": updated.Revision}, headers, 200)
		require.Contains(t, cleared, "note")
		require.Nil(t, cleared["note"])
		require.Equal(t, cleared, patch(item{"note": "", "revision": cleared["revision"]}, headers, 200))
		put(t, "clippings/primary", clip)
		require.Empty(t, webGet(t, url).Note)
		put(t, "clippings/primary", item{"id": firmwareID, "deleted": 1})
		patch(edit, headers, 404)
	})

	t.Run("concurrent companion edits on an unlinked document", func(t *testing.T) {
		const path = "clippings/sideload"
		put(t, path, item{"id": firmwareID, "spine": 3, "text": "Unlinked"})
		revision := get(t, path, 0).Cursor
		statuses := make(chan int, 2)
		t.Run("same revision", func(t *testing.T) {
			for _, doc := range []string{"sideload", "SIDELOAD"} {
				t.Run(doc, func(t *testing.T) {
					t.Parallel()
					endpoint := server.URL + "/api/v1/clippings/" + doc + "/" + firmwareID
					res := doJSON(t, server.Client(), "PATCH", endpoint, item{"note": doc, "revision": revision}, headers)
					defer res.Body.Close()
					statuses <- res.StatusCode
				})
			}
		})
		close(statuses)
		require.ElementsMatch(t, []int{200, 409}, []int{<-statuses, <-statuses})
		delta := get(t, path, revision)
		require.Len(t, delta.Items, 1)
		require.Contains(t, []string{"sideload", "SIDELOAD"}, delta.Items[0]["note"])
	})

	t.Run("two KOReader devices keep full highlights and notes", func(t *testing.T) {
		url := link(t, "long")
		text, note := strings.Repeat("読", 2000), strings.Repeat("書", 2000)
		sync := func(device string, anns ...item) item {
			t.Helper()
			out := request(t, "POST", "koreader/sync/long", item{"device_id": device, "annotations": anns})
			require.Len(t, out.Annotations.Upsert, 1)
			return out.Annotations.Upsert[0]
		}
		sync("one", item{"datetime": "2026-04-02 08:30:15", "pos0": xpath, "pos1": xpath + "6", "text": text, "note": note})
		second := sync("two")
		require.Equal(t, text, second["text"])
		require.Equal(t, note, second["note"])
		second["text"], second["note"] = text[:4095], note[:4998]
		sync("two", second)
		page := get(t, "clippings/long", 0)
		require.Len(t, page.Items, 1)
		require.Equal(t, text[:4095], page.Items[0]["text"])
		require.Equal(t, note[:4095], page.Items[0]["note"])
		put(t, "clippings/long", page.Items[0])
		require.Empty(t, get(t, "clippings/long", page.Cursor).Items)
		current := webGet(t, url)
		require.Equal(t, text, current.Text)
		require.Equal(t, note, current.Note)
		longWebNote := strings.Repeat("note", 1500)
		webPatch(t, url+"/"+current.ID.String(), item{"note": longWebNote, "revision": current.Revision}, 200)
		fresh := sync("one", second)
		require.Equal(t, text, fresh["text"])
		require.Equal(t, longWebNote, fresh["note"])
		fresh["note"] = longWebNote[:5000]
		sync("one", fresh)
		require.Equal(t, longWebNote, sync("two")["note"])
		fresh["note"], fresh["datetime_updated"] = "shorter", "2099-01-01 12:00:00"
		sync("two", fresh)
		require.Equal(t, "shorter", sync("one")["note"])
	})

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

	t.Run("KOReader bookmark edits survive stale replay", func(t *testing.T) {
		const path = "koreader/sync/dogear"
		const created = "2026-04-02 08:30:15"
		const edited = "2026-04-02 09:00:00"
		bookURL := strings.TrimSuffix(link(t, "dogear"), "/annotations")
		sync := func(device string, bm item) item {
			t.Helper()
			out := request(t, "POST", path, item{"device_id": device, "bookmarks": []item{bm}})
			require.Len(t, out.Bookmarks.Upsert, 1)
			return out.Bookmarks.Upsert[0]
		}
		key := kosync.KOKey("2026-04-02 08:00:00", xpath) // Distinct from the creation-time fallback.
		first := item{
			"key": key, "datetime": created, "pos": xpath, "note": "Original", "datetime_updated": "2026-04-02 08:45:00",
		}
		stale := sync("two", first)
		require.Equal(t, key, stale["key"])
		latest := item{"key": key, "datetime": created, "pos": xpath, "note": "Revised", "datetime_updated": edited}
		sync("one", latest)
		page := get(t, "bookmarks/dogear", 0)
		require.Len(t, page.Items, 1)
		require.NotContains(t, page.Items[0], "datetime_updated")
		require.NotContains(t, page.Items[0], "ko_datetime_updated")

		// A stale sender needs the winning note in this response, not just on its next pull.
		require.Equal(t, latest, sync("two", stale))
		require.Equal(t, first["datetime_updated"], stale["datetime_updated"])
		stale["datetime_updated"] = edited
		require.Equal(t, latest, sync("two", stale))
		delete(stale, "datetime_updated")
		require.Equal(t, latest, sync("legacy", stale))
		require.Empty(t, get(t, "bookmarks/dogear", page.Cursor).Items)

		// A timestamp-only edit matched by position must keep the creation key and time.
		latest["datetime_updated"] = "2026-04-02 10:00:00"
		out := request(t, "POST", path, item{
			"known_bookmark_keys": []string{key},
			"bookmarks": []item{{
				"datetime": edited, "pos": xpath, "note": "Revised", "datetime_updated": latest["datetime_updated"],
			}},
		})
		require.Equal(t, []item{latest}, out.Bookmarks.Upsert)
		stale["datetime_updated"] = "2026-04-02 09:30:00"
		require.Equal(t, latest, sync("two", stale))

		// A stale position match must not delete the bookmark through its old fallback key.
		stale["datetime"], stale["key"] = edited, kosync.KOKey(edited, xpath)
		out = request(t, "POST", path, item{
			"device_id": "two", "bookmarks": []item{stale},
			"known_bookmark_keys": []string{kosync.KOKey(created, xpath)},
		})
		require.Empty(t, out.Bookmarks.Delete)
		require.Equal(t, []item{latest}, out.Bookmarks.Upsert)

		res := doReq(t, web, "GET", bookURL+"/bookmarks", nil, nil)
		defer res.Body.Close()
		assertStatus(t, res, 200)
		var listed struct{ Bookmarks []item }
		decodeJSON(t, res.Body, &listed)
		require.Len(t, listed.Bookmarks, 1)
		require.Subset(t, listed.Bookmarks[0], item{
			"ko_key": key, "ko_datetime": created, "ko_datetime_updated": latest["datetime_updated"],
		})

		request(t, "POST", path, item{"known_bookmark_keys": []string{key}})
		replay := request(t, "POST", path, item{"bookmarks": []item{latest}})
		require.Empty(t, replay.Bookmarks.Upsert)
		require.Equal(t, []string{key}, replay.Bookmarks.Delete)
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
		require.NotContains(t, sync.Bookmarks.Upsert[0], "datetime_updated")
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

	t.Run("clipping source order", func(t *testing.T) {
		const path = "clippings/ordered"
		const id = "c0ffee0011223355"
		first := item{"id": "ko-first", "spine": 0, "text": "First passage", "source_order": 1}
		second := item{"id": "ko-second", "spine": 0, "text": "Second passage", "source_order": 2}
		firmware := item{"id": id, "spine": 7, "text": "Firmware", "start_page": 12, "start_word": 5}
		put(t, path, first, second, firmware)

		byID := func(page response) map[string]item {
			clips := make(map[string]item, len(page.Items))
			for _, clip := range page.Items {
				clips[clip["id"].(string)] = clip
			}
			return clips
		}
		hub := byID(request(t, "GET", "clippings", nil))
		doc := get(t, path, 0)
		for _, clips := range []map[string]item{hub, byID(doc)} {
			require.Equal(t, 1.0, clips["ko-first"]["source_order"])
			require.Equal(t, 2.0, clips["ko-second"]["source_order"])
			require.Contains(t, clips[id], "source_order")
			require.Nil(t, clips[id]["source_order"])
		}
		require.Subset(t, hub[id], item{"start_page": 12.0, "start_word": 5.0})

		delete(first, "source_order")
		first["note"] = "Edited"
		firmware["source_order"] = 0
		put(t, path, first, firmware)
		edits := byID(get(t, path, doc.Cursor))
		require.Subset(t, edits["ko-first"], item{"note": "Edited", "source_order": 1.0})
		require.Equal(t, 0.0, edits[id]["source_order"])
		reader := byID(request(t, "GET", path+"?format=reader", nil))
		require.Contains(t, reader, id)
		require.NotContains(t, reader[id], "source_order")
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
