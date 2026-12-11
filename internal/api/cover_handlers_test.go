package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/hardcover"
	"github.com/abs3ntdev/spine/internal/model"
)

func TestFetchRemoteCoverImage_SSRFRejection(t *testing.T) {
	var hitCount atomic.Int32
	loopbackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hitCount.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(makeTestPNG(t))
	}))
	defer loopbackSrv.Close()

	blockedCases := []struct {
		name    string
		rawURL  string
		wantErr error
	}{
		{"ipv4 loopback", "http://127.0.0.1/cover.jpg", errBlockedCoverAddress},
		{"ipv4 loopback with port", loopbackSrv.URL + "/cover.png", errBlockedCoverAddress},
		{"rfc1918 192.168", "http://192.168.0.229/cover.jpg", errBlockedCoverAddress},
		{"rfc1918 10.x", "http://10.0.0.1/cover.jpg", errBlockedCoverAddress},
		{"rfc1918 172.16", "http://172.16.0.1/cover.jpg", errBlockedCoverAddress},
		{"aws metadata link-local", "http://169.254.169.254/latest/meta-data/", errBlockedCoverAddress},
		{"cgnat tailscale", "http://100.64.0.1/cover.jpg", errBlockedCoverAddress},
		{"unspecified ipv4", "http://0.0.0.0/cover.jpg", errBlockedCoverAddress},
		{"ipv6 loopback", "http://[::1]/cover.jpg", errBlockedCoverAddress},
		{"ipv4-mapped ipv6 loopback", "http://[::ffff:127.0.0.1]/cover.jpg", errBlockedCoverAddress},
		{"ipv4-mapped ipv6 private 192.168", "http://[::ffff:192.168.0.229]/cover.jpg", errBlockedCoverAddress},
		{"ipv4-mapped ipv6 private 10.x", "http://[::ffff:10.0.0.1]/cover.jpg", errBlockedCoverAddress},
		{"ipv4-mapped ipv6 link-local", "http://[::ffff:169.254.169.254]/cover.jpg", errBlockedCoverAddress},
		{"ipv6 link-local", "http://[fe80::1]/cover.jpg", errBlockedCoverAddress},
		{"ipv6 unique local", "http://[fc00::1]/cover.jpg", errBlockedCoverAddress},
		{"ipv6 multicast", "http://[ff02::1]/cover.jpg", errBlockedCoverAddress},
		{"ipv6 unspecified", "http://[::]/cover.jpg", errBlockedCoverAddress},
		{"file scheme", "file:///etc/passwd", errInvalidCoverURL},
		{"ftp scheme", "ftp://example.com/cover.jpg", errInvalidCoverURL},
		{"data scheme", "data:image/png;base64,AAAA", errInvalidCoverURL},
		{"empty url", "", errInvalidCoverURL},
		{"missing host", "https:///cover.jpg", errInvalidCoverURL},
	}

	for _, tc := range blockedCases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := fetchRemoteCoverImage(context.Background(), tc.rawURL)
			if err == nil {
				t.Fatalf("expected error for %q, got nil", tc.rawURL)
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("fetchRemoteCoverImage(%q) error = %v, want errors.Is(_, %v)", tc.rawURL, err, tc.wantErr)
			}
		})
	}

	if got := hitCount.Load(); got != 0 {
		t.Fatalf("loopback server was hit %d times, expected 0", got)
	}
}

func TestIsBlockedIP(t *testing.T) {
	allowed := []string{
		"1.1.1.1",
		"8.8.8.8",
		"104.18.2.1",
		"2606:4700::1",
	}
	for _, raw := range allowed {
		ip := net.ParseIP(raw)
		if isBlockedIP(ip) {
			t.Fatalf("expected public IP %s to be allowed, but it was blocked", raw)
		}
	}

	blocked := []string{
		"127.0.0.1",
		"127.255.255.254",
		"10.0.0.1",
		"172.16.5.4",
		"192.168.0.229",
		"169.254.169.254",
		"224.0.0.1",
		"255.255.255.255",
		"0.0.0.0",
		"100.64.0.5",
		"::1",
		"::",
		"fe80::1",
		"fc00::1",
		"fd12:3456:789a::1",
		"ff02::1",
		"::ffff:127.0.0.1",
		"::ffff:192.168.0.229",
		"::ffff:10.0.0.1",
		"::ffff:169.254.169.254",
	}
	for _, raw := range blocked {
		ip := net.ParseIP(raw)
		if !isBlockedIP(ip) {
			t.Fatalf("expected IP %s to be blocked, but it was allowed", raw)
		}
	}
}

func TestFetchRemoteCoverImage_ValidationAndPayloads(t *testing.T) {
	pngBytes := makeTestPNG(t)
	jpgBytes := makeTestJPEG(t)
	webpBytes := makeTestWebP()
	oversized := bytes.Repeat([]byte{0xFF}, maxCoverUploadBytes+1)

	var redirectSrv *httptest.Server
	redirectSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		case "/ok.jpg":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(jpgBytes)
		case "/ok.webp":
			w.Header().Set("Content-Type", "image/webp")
			_, _ = w.Write(webpBytes)
		case "/html":
			w.Header().Set("Content-Type", "image/jpeg") // lie in header; body is HTML
			_, _ = w.Write([]byte("<!DOCTYPE html><html><body>not an image</body></html>"))
		case "/empty":
			w.WriteHeader(http.StatusOK)
		case "/not-found":
			w.WriteHeader(http.StatusNotFound)
		case "/too-large":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(oversized)
		case "/redirect-loop":
			http.Redirect(w, r, redirectSrv.URL+"/redirect-loop", http.StatusFound)
		case "/redirect-2":
			http.Redirect(w, r, redirectSrv.URL+"/redirect-1", http.StatusFound)
		case "/redirect-1":
			http.Redirect(w, r, redirectSrv.URL+"/ok.png", http.StatusFound)
		case "/redirect-to-file":
			http.Redirect(w, r, "file:///etc/passwd", http.StatusFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer redirectSrv.Close()

	testClient := &http.Client{
		Transport: redirectSrv.Client().Transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > maxCoverFetchRedirects {
				return errTooManyRedirects
			}
			if _, err := validateRemoteCoverURL(req.URL.String(), false); err != nil {
				return err
			}
			return nil
		},
	}

	t.Run("valid png", func(t *testing.T) {
		data, mimeType, err := fetchRemoteCoverImageWithClient(context.Background(), testClient, redirectSrv.URL+"/ok.png", false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if mimeType != "image/png" {
			t.Fatalf("mime = %q, want image/png", mimeType)
		}
		if !bytes.Equal(data, pngBytes) {
			t.Fatalf("downloaded bytes differ from expected PNG")
		}
	})

	t.Run("valid jpeg", func(t *testing.T) {
		data, mimeType, err := fetchRemoteCoverImageWithClient(context.Background(), testClient, redirectSrv.URL+"/ok.jpg", false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if mimeType != "image/jpeg" {
			t.Fatalf("mime = %q, want image/jpeg", mimeType)
		}
		if !bytes.Equal(data, jpgBytes) {
			t.Fatalf("downloaded bytes differ from expected JPEG")
		}
	})

	t.Run("valid webp", func(t *testing.T) {
		data, mimeType, err := fetchRemoteCoverImageWithClient(context.Background(), testClient, redirectSrv.URL+"/ok.webp", false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if mimeType != "image/webp" {
			t.Fatalf("mime = %q, want image/webp", mimeType)
		}
		if !bytes.Equal(data, webpBytes) {
			t.Fatalf("downloaded bytes differ from expected WebP")
		}
	})

	t.Run("rejects invalid mime even when header lies", func(t *testing.T) {
		_, _, err := fetchRemoteCoverImageWithClient(context.Background(), testClient, redirectSrv.URL+"/html", false)
		if !errors.Is(err, errCoverUnsupportedMIME) {
			t.Fatalf("error = %v, want errCoverUnsupportedMIME", err)
		}
	})

	t.Run("rejects empty body", func(t *testing.T) {
		_, _, err := fetchRemoteCoverImageWithClient(context.Background(), testClient, redirectSrv.URL+"/empty", false)
		if !errors.Is(err, errCoverEmpty) {
			t.Fatalf("error = %v, want errCoverEmpty", err)
		}
	})

	t.Run("rejects non-200 status", func(t *testing.T) {
		_, _, err := fetchRemoteCoverImageWithClient(context.Background(), testClient, redirectSrv.URL+"/not-found", false)
		if !errors.Is(err, errCoverRemoteStatus) {
			t.Fatalf("error = %v, want errCoverRemoteStatus", err)
		}
	})

	t.Run("rejects oversized payload", func(t *testing.T) {
		_, _, err := fetchRemoteCoverImageWithClient(context.Background(), testClient, redirectSrv.URL+"/too-large", false)
		if !errors.Is(err, errCoverTooLarge) {
			t.Fatalf("error = %v, want errCoverTooLarge", err)
		}
	})

	t.Run("allows up to 3 redirects", func(t *testing.T) {
		_, mimeType, err := fetchRemoteCoverImageWithClient(context.Background(), testClient, redirectSrv.URL+"/redirect-2", false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if mimeType != "image/png" {
			t.Fatalf("mime = %q, want image/png", mimeType)
		}
	})

	t.Run("rejects redirect loop past max 3 redirects", func(t *testing.T) {
		_, _, err := fetchRemoteCoverImageWithClient(context.Background(), testClient, redirectSrv.URL+"/redirect-loop", false)
		if !errors.Is(err, errTooManyRedirects) {
			t.Fatalf("error = %v, want errTooManyRedirects", err)
		}
	})

	t.Run("rejects redirect to non-http scheme", func(t *testing.T) {
		_, _, err := fetchRemoteCoverImageWithClient(context.Background(), testClient, redirectSrv.URL+"/redirect-to-file", false)
		if !errors.Is(err, errInvalidCoverURL) {
			t.Fatalf("error = %v, want errInvalidCoverURL", err)
		}
	})
}

func TestOpenLibrarySearchAndDeduplication(t *testing.T) {
	var gotUA, gotQuery, gotLimit, gotFields string
	olSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search.json" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		gotUA = r.Header.Get("User-Agent")
		gotQuery = r.URL.Query().Get("q")
		gotLimit = r.URL.Query().Get("limit")
		gotFields = r.URL.Query().Get("fields")

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"docs": [
				{
					"title": "Red Country",
					"author_name": ["Joe Abercrombie", "Second Author"],
					"cover_i": 8234561,
					"first_publish_year": 2012
				},
				{
					"title": "No Cover Book",
					"author_name": ["Someone"],
					"cover_i": 0,
					"first_publish_year": 2015
				},
				{
					"title": "Red Country (No Year)",
					"author_name": ["Joe Abercrombie"],
					"cover_i": 8234562
				},
				{
					"title": "Duplicate Cover",
					"author_name": ["Joe Abercrombie"],
					"cover_i": 8234561,
					"first_publish_year": 2013
				}
			]
		}`))
	}))
	defer olSrv.Close()

	olCands, err := fetchOpenLibraryCovers(context.Background(), olSrv.Client(), olSrv.URL, "Red Country Joe Abercrombie")
	if err != nil {
		t.Fatalf("fetchOpenLibraryCovers failed: %v", err)
	}
	if gotUA != coverUserAgent {
		t.Fatalf("User-Agent = %q, want %q", gotUA, coverUserAgent)
	}
	if gotQuery != "Red Country Joe Abercrombie" {
		t.Fatalf("q = %q, want %q", gotQuery, "Red Country Joe Abercrombie")
	}
	if gotLimit != "15" {
		t.Fatalf("limit = %q, want 15", gotLimit)
	}
	if !strings.Contains(gotFields, "cover_i") || !strings.Contains(gotFields, "first_publish_year") {
		t.Fatalf("unexpected fields param: %q", gotFields)
	}
	if len(olCands) != 3 {
		t.Fatalf("expected 3 raw Open Library candidates (skipping cover_i=0), got %d: %+v", len(olCands), olCands)
	}
	if olCands[0].URL != "https://covers.openlibrary.org/b/id/8234561-L.jpg" ||
		olCands[0].Source != coverSourceOpenLibrary ||
		olCands[0].Label != "Open Library · 2012" ||
		olCands[0].Title != "Red Country" ||
		olCands[0].Author != "Joe Abercrombie" {
		t.Fatalf("unexpected first Open Library candidate: %+v", olCands[0])
	}
	if olCands[1].Label != "Open Library" {
		t.Fatalf("expected fallback label 'Open Library' when year missing, got %q", olCands[1].Label)
	}

	edID := int64(30412614)
	hcMatched := []coverCandidate{
		{
			URL:       "https://assets.hardcover.app/cover-1.jpg",
			Source:    coverSourceHardcover,
			Label:     "Ebook · 2012 · 464 pp",
			Title:     "Red Country",
			Author:    "Joe Abercrombie",
			EditionID: &edID,
		},
	}
	hcSearch := []coverCandidate{
		{
			URL:    "HTTPS://ASSETS.HARDCOVER.APP:443/cover-1.jpg#frag",
			Source: coverSourceHardcover,
			Label:  "Duplicate with uppercase host + default port",
		},
		{
			URL:    "https://assets.hardcover.app/cover-2.jpg",
			Source: coverSourceHardcover,
			Label:  "Hardcover · 2012",
		},
		{
			URL:    "javascript:alert(1)",
			Source: coverSourceHardcover,
			Label:  "Invalid scheme",
		},
	}

	merged := deduplicateCoverCandidates(hcMatched, hcSearch, olCands)
	if len(merged) != 4 {
		t.Fatalf("expected 4 deduplicated candidates, got %d: %+v", len(merged), merged)
	}
	// Order must be: Hardcover matched -> Hardcover search -> Open Library (deduped)
	wantURLs := []string{
		"https://assets.hardcover.app/cover-1.jpg",
		"https://assets.hardcover.app/cover-2.jpg",
		"https://covers.openlibrary.org/b/id/8234561-L.jpg",
		"https://covers.openlibrary.org/b/id/8234562-L.jpg",
	}
	for i, wantURL := range wantURLs {
		if merged[i].URL != wantURL {
			t.Fatalf("merged[%d].URL = %q, want %q", i, merged[i].URL, wantURL)
		}
	}
	if merged[0].EditionID == nil || *merged[0].EditionID != 30412614 {
		t.Fatalf("expected first candidate to preserve edition_id 30412614, got %+v", merged[0])
	}
}

func TestSearchHardcoverCovers_EditionsAndMissingToken(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("missing token behavior depends on explicit source", func(t *testing.T) {
		hcClient := hardcover.NewClient("https://example.invalid/graphql", "", log)
		srv := NewServer(ServerParams{
			Config:    &config.Config{},
			Hardcover: hcClient,
			Log:       log,
		})
		book := &model.Book{Title: "Red Country"}

		matched, searched, errs := srv.searchHardcoverCovers(context.Background(), "", book, "", "Red Country", false)
		if len(matched) != 0 || len(searched) != 0 || len(errs) != 0 {
			t.Fatalf("source=all without token should skip quietly; got matched=%d searched=%d errs=%v", len(matched), len(searched), errs)
		}

		matched, searched, errs = srv.searchHardcoverCovers(context.Background(), "", book, "", "Red Country", true)
		if len(matched) != 0 || len(searched) != 0 || len(errs) != 1 || errs[0] != "Hardcover token not configured" {
			t.Fatalf("source=hardcover without token should report missing token; got matched=%d searched=%d errs=%v", len(matched), len(searched), errs)
		}
	})

	t.Run("matched book returns primary + edition labels and triggers search when < 4 covers", func(t *testing.T) {
		var getBookCalls, searchCalls atomic.Int32
		hcSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var payload struct {
				Query string `json:"query"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			w.Header().Set("Content-Type", "application/json")
			if strings.Contains(payload.Query, "GetBook") {
				getBookCalls.Add(1)
				_, _ = w.Write([]byte(`{
					"data": {
						"books_by_pk": {
							"id": 999,
							"title": "Red Country",
							"release_year": 2012,
							"pages": 464,
							"image": {"url": "https://assets.hardcover.app/red-ebook.jpg"},
							"contributions": [{"author": {"id": 1, "name": "Joe Abercrombie"}}],
							"editions": [
								{
									"id": 30412614,
									"title": "Red Country",
									"pages": 464,
									"release_date": "2012-10-18",
									"edition_format": "Ebook",
									"image": {"url": "https://assets.hardcover.app/red-ebook.jpg"}
								},
								{
									"id": 30412615,
									"title": "Red Country",
									"image": {"url": "https://assets.hardcover.app/red-alt.jpg"}
								}
							]
						}
					}
				}`))
				return
			}
			searchCalls.Add(1)
			_, _ = w.Write([]byte(`{
				"data": {
					"search": {
						"results": {
							"hits": [
								{
									"document": {
										"id": 1001,
										"title": "Red Country Special",
										"author_names": ["Joe Abercrombie"],
										"release_year": 2013,
										"image": {"url": "https://assets.hardcover.app/red-special.jpg"}
									}
								}
							]
						}
					}
				}
			}`))
		}))
		defer hcSrv.Close()

		hcClient := hardcover.NewClient(hcSrv.URL, "test-token", log)
		srv := NewServer(ServerParams{
			Config:    &config.Config{},
			Hardcover: hcClient,
			Log:       log,
		})
		hcID := int64(999)
		book := &model.Book{
			Title:       "Red Country",
			HardcoverID: &hcID,
			Authors:     []model.Author{{Name: "Joe Abercrombie"}},
		}

		matched, searched, errs := srv.searchHardcoverCovers(context.Background(), "", book, "", "Red Country Joe Abercrombie", true)
		if len(errs) != 0 {
			t.Fatalf("unexpected errors: %v", errs)
		}
		if getBookCalls.Load() != 1 || searchCalls.Load() != 1 {
			t.Fatalf("expected 1 GetBook + 1 SearchBooks call, got get=%d search=%d", getBookCalls.Load(), searchCalls.Load())
		}
		if len(matched) != 2 {
			t.Fatalf("expected 2 matched edition covers, got %d: %+v", len(matched), matched)
		}
		if matched[0].Label != "Ebook · 2012 · 464 pp" || matched[0].EditionID == nil || *matched[0].EditionID != 30412614 {
			t.Fatalf("unexpected first matched edition: %+v", matched[0])
		}
		if matched[1].Label != "Hardcover edition" || matched[1].EditionID == nil || *matched[1].EditionID != 30412615 {
			t.Fatalf("unexpected second matched edition: %+v", matched[1])
		}
		if len(searched) != 1 || searched[0].URL != "https://assets.hardcover.app/red-special.jpg" {
			t.Fatalf("unexpected search candidates: %+v", searched)
		}
	})
}

func TestCoverHandlers_BoundaryValidation(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := NewServer(ServerParams{
		Config: &config.Config{},
		Log:    log,
	})

	withUserAndID := func(req *http.Request, id string) *http.Request {
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("id", id)
		ctx := context.WithValue(req.Context(), chi.RouteCtxKey, rctx)
		ctx = auth.ContextWithUser(ctx, &model.User{ID: uuid.New(), Username: "alice"})
		return req.WithContext(ctx)
	}

	t.Run("search rejects invalid uuid", func(t *testing.T) {
		req := withUserAndID(httptest.NewRequest(http.MethodGet, "/api/v1/books/bad/covers/search", nil), "bad")
		rec := httptest.NewRecorder()
		srv.handleSearchBookCovers(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("got status %d, want 400 (body=%s)", rec.Code, rec.Body.String())
		}
	})

	t.Run("search rejects invalid source param", func(t *testing.T) {
		id := uuid.NewString()
		req := withUserAndID(httptest.NewRequest(http.MethodGet, "/api/v1/books/"+id+"/covers/search?source=bogus", nil), id)
		rec := httptest.NewRecorder()
		srv.handleSearchBookCovers(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("got status %d, want 400 (body=%s)", rec.Code, rec.Body.String())
		}
	})

	t.Run("apply cover url rejects invalid uuid", func(t *testing.T) {
		req := withUserAndID(httptest.NewRequest(http.MethodPost, "/api/v1/books/bad/cover/url", strings.NewReader(`{"url":"https://example.com/a.jpg"}`)), "bad")
		rec := httptest.NewRecorder()
		srv.handleApplyBookCoverURL(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("got status %d, want 400 (body=%s)", rec.Code, rec.Body.String())
		}
	})

	t.Run("apply cover url rejects missing url", func(t *testing.T) {
		id := uuid.NewString()
		req := withUserAndID(httptest.NewRequest(http.MethodPost, "/api/v1/books/"+id+"/cover/url", strings.NewReader(`{}`)), id)
		rec := httptest.NewRecorder()
		srv.handleApplyBookCoverURL(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("got status %d, want 400 (body=%s)", rec.Code, rec.Body.String())
		}
	})

	t.Run("handlers return 401 when user missing from context", func(t *testing.T) {
		req1 := httptest.NewRequest(http.MethodGet, "/api/v1/books/"+uuid.NewString()+"/covers/search", nil)
		rec1 := httptest.NewRecorder()
		srv.handleSearchBookCovers(rec1, req1)
		if rec1.Code != http.StatusUnauthorized {
			t.Fatalf("search without user: got %d, want 401", rec1.Code)
		}

		req2 := httptest.NewRequest(http.MethodPost, "/api/v1/books/"+uuid.NewString()+"/cover/url", strings.NewReader(`{"url":"https://example.com/a.jpg"}`))
		rec2 := httptest.NewRecorder()
		srv.handleApplyBookCoverURL(rec2, req2)
		if rec2.Code != http.StatusUnauthorized {
			t.Fatalf("apply url without user: got %d, want 401", rec2.Code)
		}
	})
}

func makeTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Set(0, 0, color.RGBA{R: 200, G: 50, B: 50, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode test png: %v", err)
	}
	return buf.Bytes()
}

func makeTestJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Set(0, 0, color.RGBA{R: 50, G: 200, B: 50, A: 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatalf("encode test jpeg: %v", err)
	}
	return buf.Bytes()
}

func makeTestWebP() []byte {
	// Minimal RIFF/WEBP header recognized by http.DetectContentType as image/webp.
	return []byte{
		'R', 'I', 'F', 'F',
		0x14, 0x00, 0x00, 0x00,
		'W', 'E', 'B', 'P',
		'V', 'P', '8', ' ',
		0x08, 0x00, 0x00, 0x00,
		0x00, 0x00, 0x00, 0x00,
		0x00, 0x00, 0x00, 0x00,
	}
}
