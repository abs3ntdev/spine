//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/abs3ntdev/spine/internal/api"
	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/crypto"
	"github.com/abs3ntdev/spine/internal/epub"
	"github.com/abs3ntdev/spine/internal/kosync"
	"github.com/abs3ntdev/spine/internal/library"
	"github.com/abs3ntdev/spine/internal/model"
	"github.com/abs3ntdev/spine/internal/opds"
	"github.com/abs3ntdev/spine/koplugin"
)

type interruptedResponse struct {
	*httptest.ResponseRecorder
	cancel context.CancelFunc
}

func (w interruptedResponse) Write(p []byte) (int, error) {
	w.cancel()
	n, _ := w.ResponseRecorder.Write(p[:min(len(p), 13)])
	return n, io.ErrClosedPipe
}

func TestDeviceActivity(t *testing.T) {
	s := newStorageFixture(t)
	ctx := t.Context()
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	a := auth.NewService(s.pool, crypto.NewBox("device-activity-test-secret-key"), s.cfg.Auth, log)
	const password = "device-password-123"
	account := func(name string) (*model.User, string) {
		user, err := a.CreateUser(ctx, auth.CreateUserParams{Username: name, Password: password})
		require.NoError(t, err)
		cookie, _, err := a.CreateSession(ctx, user.ID)
		require.NoError(t, err)
		return user, cookie
	}
	alice, aliceCookie := account("alice")
	bob, bobCookie := account("bob")
	router := api.NewServer(api.ServerParams{
		Config: s.cfg, Pool: s.pool, Library: s.Service, Auth: a, Log: log,
		KOSync: kosync.NewHandler(s.pool, a, log, nil),
		OPDS:   opds.NewHandler(s.cfg, a, s.Service, log),
	}).Router()
	book, err := s.ImportEPUB(ctx, library.ImportParams{SourcePath: storageEPUB(t, 1)})
	require.NoError(t, err)
	file := book.Files[0].FilePath
	data, err := os.ReadFile(file)
	require.NoError(t, err)
	hash, err := epub.PartialMD5(file)
	require.NoError(t, err)
	const deviceID = "private-serial-12345"
	const endpoint = "/api/v1/sync/activity"
	request := func(method, path, body string) *http.Request {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("x-auth-user", alice.Username)
		r.Header.Set("x-auth-key", auth.MD5Hex(password))
		r.Header.Set("X-Spine-Device-ID", deviceID)
		r.Header.Set("User-Agent", "SpineSync-KOReader/0.0.1 (sensitive-comment)")
		return r
	}
	serve := func(r *http.Request, code int) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		require.Equal(t, code, w.Code)
		return w
	}
	serve(request("GET", endpoint, ""), 401) // Device credentials are not web credentials.
	path := "/books/" + book.Book.ID.String() + "/download"
	ko := "/api/v1/koreader" + path
	invalid := request("GET", ko, "")
	invalid.Header.Set("x-auth-key", "wrong")
	serve(invalid, 401)
	for _, pct := range []string{"0.62", "0"} {
		body := fmt.Sprintf(`{"document":%q,"percentage":%s,"device":"Kobo Libra 2","device_id":%q}`, hash, pct, deviceID)
		resp := serve(request("PUT", "/api/v1/koreader/syncs/progress", body), 200)
		require.Contains(t, resp.Body.String(), fmt.Sprintf(`"accepted":%t`, pct != "0"))
	}
	// CrossInk identifies its firmware on OPDS, not on shared FreeInk sync requests.
	catalog := httptest.NewRequest("GET", "/opds/t/"+alice.OPDSToken+"/picco/", nil)
	catalog.Header.Set("User-Agent", "CrossInk-ESP32-2.1.0-picco (private-comment)")
	serve(catalog, 200)

	// Exercise the real HTTP/1 ReaderFrom path with token authentication.
	ts := httptest.NewServer(router)
	defer ts.Close()
	get, err := http.NewRequest("GET", ts.URL+"/opds/t/"+alice.OPDSToken+path+"?secret=query-private", nil)
	require.NoError(t, err)
	get.Header.Set("Range", "bytes=19-")
	get.Header.Set("User-Agent", "CrossPoint-ESP32-2.0.0")
	resp, err := ts.Client().Do(get)
	require.NoError(t, err)
	partial, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	require.NoError(t, err)
	require.Equal(t, 206, resp.StatusCode)
	require.Equal(t, data[19:], partial)

	restart := request("GET", ko, "")
	restart.Header.Set("Range", "bytes=47-")
	restart.Header.Set("If-Range", `"stale"`)
	require.Equal(t, data, serve(restart, 200).Body.Bytes())
	cancelCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cut := interruptedResponse{ResponseRecorder: httptest.NewRecorder(), cancel: cancel}
	router.ServeHTTP(cut, request("GET", ko, "").WithContext(cancelCtx))
	require.Equal(t, data[:13], cut.Body.Bytes())

	syncAuth := request("GET", "/users/auth", "")
	syncAuth.Header.Set("x-auth-user", bob.Username)
	syncAuth.Header.Del("X-Spine-Device-ID")
	syncAuth.Header.Set("User-Agent", "FreeInk-ESP32")
	serve(syncAuth, 200)

	// Cookie and device headers must not override the OPDS principal.
	basic := request("GET", "/opds"+path, "")
	basic.SetBasicAuth(bob.Username, password)
	basic.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: aliceCookie})
	basic.Header.Set("Range", "bytes=999999999-")
	basic.Header.Set("User-Agent", "PrivateAgent/1.2.3")
	serve(basic, 416)
	waitCount := func(n int) {
		t.Helper()
		require.Eventually(t, func() bool {
			var count int
			err := s.pool.QueryRow(ctx, `SELECT count(*) FROM epub_transfers`).Scan(&count)
			return err == nil && count == n
		}, 4*time.Second, 10*time.Millisecond)
	}
	waitCount(4)
	type item = map[string]any
	type dashboard struct {
		Plugin             string `json:"plugin_version"`
		Devices, Downloads []item
	}
	activity := func(cookie string) dashboard {
		t.Helper()
		r := httptest.NewRequest("GET", endpoint+"?user_id="+alice.ID.String(), nil)
		r.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: cookie})
		w := serve(r, 200)
		require.Contains(t, w.Header().Get("Cache-Control"), "no-store")
		var result dashboard
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
		return result
	}
	aliceView := activity(aliceCookie)
	require.Equal(t, koplugin.PluginVersion(), aliceView.Plugin)
	require.Len(t, aliceView.Devices, 3)
	reader, firmware := aliceView.Devices[0], aliceView.Devices[1]
	require.Equal(t, "Kobo Libra 2", reader["name"])
	require.Equal(t, true, reader["update_available"])
	require.Equal(t, "0.0.1", reader["version"])
	position := reader["position"].(item)
	require.Equal(t, 0.62, position["percentage"])
	require.Equal(t, book.Book.Title, position["book_title"])
	require.Equal(t, position["at"], reader["last_sync"])
	require.NotEqual(t, reader["last_sync"], reader["last_contact"])
	require.Contains(t, reader["rejections"].([]any)[0].(item)["reason"], "0%")
	require.Equal(t, "CrossPoint", firmware["client"])
	require.Equal(t, "2.0.0", firmware["version"])
	require.True(t, firmware["unidentified"].(bool))
	require.Nil(t, firmware["last_sync"])
	ink := aliceView.Devices[2]
	require.Equal(t, "CrossInk", ink["client"])
	require.Equal(t, "2.1.0", ink["version"])
	require.Equal(t, true, ink["unidentified"])
	require.Len(t, aliceView.Downloads, 3)
	interrupted, full, resumed := aliceView.Downloads[0], aliceView.Downloads[1], aliceView.Downloads[2]
	require.Equal(t, true, interrupted["interrupted"])
	require.Equal(t, float64(13), interrupted["response_bytes"])
	require.Equal(t, "KOReader", full["source"])
	require.Equal(t, float64(200), full["status"])
	require.Equal(t, float64(47), full["range_start"])
	require.Equal(t, reader["key"], full["device_key"])
	require.Equal(t, float64(len(data)), full["response_bytes"])
	require.Equal(t, "OPDS", resumed["source"])
	require.Equal(t, float64(206), resumed["status"])
	require.Equal(t, true, resumed["range_requested"])
	require.Equal(t, float64(19), resumed["range_start"])
	require.Equal(t, false, resumed["interrupted"])
	require.Equal(t, float64(len(partial)), resumed["response_bytes"])
	require.Positive(t, resumed["preparation_us"])
	require.GreaterOrEqual(t, resumed["duration_us"], resumed["preparation_us"])
	bobView := activity(bobCookie)
	require.Len(t, bobView.Devices, 2)
	require.Equal(t, "KOSync", bobView.Devices[1]["client"])
	require.Empty(t, bobView.Devices[1]["version"])
	require.Nil(t, bobView.Devices[0]["position"])
	require.Empty(t, bobView.Devices[0]["version"])
	require.NotEqual(t, reader["key"], bobView.Devices[0]["key"])
	require.Len(t, bobView.Downloads, 1)
	require.Equal(t, float64(416), bobView.Downloads[0]["status"])

	var stored string
	err = s.pool.QueryRow(ctx, `SELECT (SELECT json_agg(d)::text FROM device_activity d) ||
		(SELECT json_agg(t)::text FROM epub_transfers t)`).Scan(&stored)
	require.NoError(t, err)
	for _, secret := range []string{alice.OPDSToken, password, auth.MD5Hex(password), "query-private", "PrivateAgent",
		deviceID, "sensitive-comment", "private-comment", "CrossPoint-ESP32", "CrossInk-ESP32", "FreeInk-ESP32",
		"127.0.0.1", "/opds/t/" + alice.OPDSToken} {
		require.NotContains(t, stored+logs.String(), secret)
	}

	// A pull updates the successful sync, not the last accepted position.
	pull := request("GET", "/api/v1/koreader/syncs/progress/"+hash, "")
	pull.Header.Set("User-Agent", "SpineSync-KOReader/"+aliceView.Plugin)
	serve(pull, 200)
	require.Eventually(t, func() bool {
		var synced bool
		err := s.pool.QueryRow(ctx, `SELECT last_sync IS NOT NULL FROM device_activity
			WHERE user_id=$1 AND version=$2`, alice.ID, aliceView.Plugin).Scan(&synced)
		return err == nil && synced
	}, 4*time.Second, 10*time.Millisecond)
	updated := activity(aliceCookie).Devices[0]
	require.NotEqual(t, reader["last_sync"], updated["last_sync"])
	require.Equal(t, false, updated["update_available"])
	require.Equal(t, position, updated["position"])

	// A client rotating its ID on each request cannot grow the account's history indefinitely.
	for i := range 51 {
		r := request("GET", ko, "")
		r.Header.Set("X-Spine-Device-ID", fmt.Sprintf("device-%d", i))
		r.Header.Set("Range", fmt.Sprintf("bytes=%d-", i))
		serve(r, 206)
	}
	require.Eventually(t, func() bool {
		var last int
		err := s.pool.QueryRow(ctx, `SELECT range_start FROM epub_transfers WHERE user_id=$1
			ORDER BY recorded_at DESC LIMIT 1`, alice.ID).Scan(&last)
		return err == nil && last == 50
	}, 4*time.Second, 10*time.Millisecond)
	var contacts, transfers, first int
	err = s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM device_activity WHERE user_id=$1),
		count(*), min(range_start) FROM epub_transfers WHERE user_id=$1`, alice.ID).Scan(&contacts, &transfers, &first)
	require.NoError(t, err)
	require.Equal(t, 32, contacts)
	require.Equal(t, 50, transfers)
	require.Equal(t, 1, first)
	require.Len(t, activity(aliceCookie).Downloads, 20)
	require.Equal(t, bobView, activity(bobCookie))
}
