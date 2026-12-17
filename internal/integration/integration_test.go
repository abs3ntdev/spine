//go:build integration

package integration_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"math"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/abs3ntdev/spine/internal/acquisition"
	"github.com/abs3ntdev/spine/internal/api"
	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/crypto"
	"github.com/abs3ntdev/spine/internal/db"
	"github.com/abs3ntdev/spine/internal/epub"
	"github.com/abs3ntdev/spine/internal/hardcover"
	"github.com/abs3ntdev/spine/internal/jobs"
	"github.com/abs3ntdev/spine/internal/kosync"
	"github.com/abs3ntdev/spine/internal/library"
	"github.com/abs3ntdev/spine/internal/model"
	"github.com/abs3ntdev/spine/internal/opds"
)

func TestEndToEndPostgres18(t *testing.T) {
	adminDBURL := strings.TrimSpace(os.Getenv("TEST_POSTGRES_URL"))
	if adminDBURL == "" {
		t.Skip("TEST_POSTGRES_URL is not set; skipping PostgreSQL 18 integration test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	// Create an isolated random database on the target PostgreSQL 18 server and drop it on cleanup.
	testDBURL, dbName := createIsolatedDatabase(t, ctx, adminDBURL)
	t.Logf("using isolated integration test database %q", dbName)

	dataDir := t.TempDir()
	cfg := &config.Config{
		ListenAddr:     ":0",
		DatabaseURL:    testDBURL,
		DatabaseSchema: "public",
		LibraryDir:     filepath.Join(dataDir, "library"),
		CoversDir:      filepath.Join(dataDir, "covers"),
		CacheDir:       filepath.Join(dataDir, "cache"),
		SecretKey:      "spine-integration-test-secret-key-32-bytes-min",
		Auth: config.AuthConfig{
			CookieSecure:    false, // httptest server uses plain HTTP
			SessionTTLHours: 24,
		},
		Hardcover: config.HardcoverConfig{
			Endpoint: "https://api.hardcover.app/v1/graphql",
		},
		QBittorrent: config.QBittorrentConfig{
			Category: "books",
		},
	}

	for _, dir := range []string{cfg.LibraryDir, cfg.CoversDir, cfg.CacheDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("create data dir %q: %v", dir, err)
		}
	}

	log := slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))

	// 1. Open pool and apply Goose + River migrations on PostgreSQL 18.
	pool, err := db.Open(ctx, cfg.DatabaseURL, cfg.DatabaseSchema)
	if err != nil {
		t.Fatalf("db.Open failed: %v", err)
	}
	t.Cleanup(pool.Close)

	if err := db.Migrate(ctx, pool, cfg.DatabaseSchema); err != nil {
		t.Fatalf("db.Migrate failed: %v", err)
	}

	box := crypto.NewBox(cfg.SecretKey)
	hcClient := hardcover.NewClient(cfg.Hardcover.Endpoint, cfg.Hardcover.DefaultToken, log)
	prowlarrClient := acquisition.NewProwlarrClient(cfg.Prowlarr, log)
	qbitClient := acquisition.NewQBitClient(cfg.QBittorrent, log)
	authSvc := auth.NewService(pool, box, cfg.Auth, log)
	libSvc := library.NewService(pool, cfg, hcClient, log)

	riverClient, err := jobs.NewClient(ctx, pool, jobs.Deps{
		Config:    cfg,
		Pool:      pool,
		Auth:      authSvc,
		Library:   libSvc,
		Hardcover: hcClient,
		QBit:      qbitClient,
		Log:       log,
	})
	if err != nil {
		t.Fatalf("jobs.NewClient failed: %v", err)
	}
	if err := riverClient.Start(ctx); err != nil {
		t.Fatalf("riverClient.Start failed: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer stopCancel()
		if err := riverClient.Stop(stopCtx); err != nil {
			t.Logf("riverClient.Stop warning: %v", err)
		}
	})

	kosyncHandler := kosync.NewHandler(pool, authSvc, log, nil)
	opdsHandler := opds.NewHandler(cfg, authSvc, libSvc, log)
	apiServer := api.NewServer(api.ServerParams{
		Config:    cfg,
		Pool:      pool,
		Auth:      authSvc,
		Library:   libSvc,
		Hardcover: hcClient,
		Prowlarr:  prowlarrClient,
		QBit:      qbitClient,
		River:     riverClient,
		KOSync:    kosyncHandler,
		OPDS:      opdsHandler,
		Log:       log,
	})

	ts := httptest.NewServer(apiServer.Router())
	t.Cleanup(ts.Close)
	cfg.PublicBaseURL = ts.URL

	adminClient := newCookieClient(t)
	spouseClient := newCookieClient(t)

	// 2. Verify /healthz returns 200 OK.
	t.Run("healthz", func(t *testing.T) {
		resp := doReq(t, adminClient, http.MethodGet, ts.URL+"/healthz", nil, nil)
		defer resp.Body.Close()
		assertStatus(t, resp, http.StatusOK)

		var payload map[string]string
		decodeJSON(t, resp.Body, &payload)
		if payload["status"] != "ok" {
			t.Fatalf("expected status=ok, got %+v", payload)
		}
	})

	// 3. Auth status -> setup admin -> GET /me -> create spouse -> login as spouse.
	type meResponse struct {
		User         *model.User `json:"user"`
		OPDSURL      string      `json:"opds_url"`
		OPDSPiccoURL string      `json:"opds_picco_url"`
		KOSyncURL    string      `json:"kosync_url"`
	}
	var adminMe meResponse

	t.Run("auth_setup_and_multiuser", func(t *testing.T) {
		// Initial status must require setup.
		resp := doReq(t, adminClient, http.MethodGet, ts.URL+"/api/v1/auth/status", nil, nil)
		defer resp.Body.Close()
		assertStatus(t, resp, http.StatusOK)

		var statusResp struct {
			NeedsSetup bool        `json:"needs_setup"`
			User       *model.User `json:"user"`
		}
		decodeJSON(t, resp.Body, &statusResp)
		if !statusResp.NeedsSetup {
			t.Fatalf("expected needs_setup=true on fresh database")
		}
		if statusResp.User != nil {
			t.Fatalf("expected user=nil before setup, got %+v", statusResp.User)
		}

		// Create initial admin account.
		setupResp := doJSON(t, adminClient, http.MethodPost, ts.URL+"/api/v1/auth/setup", map[string]any{
			"username":     "alice",
			"display_name": "Alice Admin",
			"password":     "alice-secret-123",
		}, nil)
		defer setupResp.Body.Close()
		assertStatus(t, setupResp, http.StatusCreated)

		// Verify /api/v1/me returns device URLs.
		meResp := doReq(t, adminClient, http.MethodGet, ts.URL+"/api/v1/me", nil, nil)
		defer meResp.Body.Close()
		assertStatus(t, meResp, http.StatusOK)
		decodeJSON(t, meResp.Body, &adminMe)

		if adminMe.User == nil || adminMe.User.Username != "alice" || adminMe.User.Role != model.RoleAdmin {
			t.Fatalf("unexpected admin /me user: %+v", adminMe.User)
		}
		if !strings.Contains(adminMe.OPDSURL, "/opds/t/") {
			t.Fatalf("expected opds_url to contain /opds/t/, got %q", adminMe.OPDSURL)
		}
		if !strings.Contains(adminMe.OPDSPiccoURL, "/opds/t/") || !strings.HasSuffix(adminMe.OPDSPiccoURL, "/picco") {
			t.Fatalf("expected opds_picco_url to end with /picco, got %q", adminMe.OPDSPiccoURL)
		}
		if !strings.HasSuffix(adminMe.KOSyncURL, "/kosync") {
			t.Fatalf("expected kosync_url to end with /kosync, got %q", adminMe.KOSyncURL)
		}

		// Create spouse account as admin.
		createUserResp := doJSON(t, adminClient, http.MethodPost, ts.URL+"/api/v1/admin/users", map[string]any{
			"username":     "bob",
			"display_name": "Bob Spouse",
			"password":     "bob-secret-123",
			"role":         model.RoleMember,
		}, nil)
		defer createUserResp.Body.Close()
		assertStatus(t, createUserResp, http.StatusCreated)

		// Login as spouse with separate cookie jar.
		loginResp := doJSON(t, spouseClient, http.MethodPost, ts.URL+"/api/v1/auth/login", map[string]any{
			"username": "bob",
			"password": "bob-secret-123",
		}, nil)
		defer loginResp.Body.Close()
		assertStatus(t, loginResp, http.StatusOK)

		spouseMeResp := doReq(t, spouseClient, http.MethodGet, ts.URL+"/api/v1/me", nil, nil)
		defer spouseMeResp.Body.Close()
		assertStatus(t, spouseMeResp, http.StatusOK)
		var spouseMe meResponse
		decodeJSON(t, spouseMeResp.Body, &spouseMe)
		if spouseMe.User == nil || spouseMe.User.Username != "bob" {
			t.Fatalf("unexpected spouse /me user: %+v", spouseMe.User)
		}
	})

	// 4. Build synthetic EPUB with 1200x1200 color PNG cover + 2 XHTML chapters, upload, and verify duplicate 409.
	ch1Bytes := []byte(`<?xml version="1.0" encoding="utf-8"?>
<html xmlns="http://www.w3.org/1999/xhtml"><head><title>Chapter 1</title></head><body><h1>Chapter One</h1><p>First chapter paragraph with a reference to the cover.</p></body></html>`)
	ch2Bytes := []byte(`<?xml version="1.0" encoding="utf-8"?>
<html xmlns="http://www.w3.org/1999/xhtml"><head><title>Chapter 2</title></head><body><h1>Chapter Two</h1><p>Second chapter paragraph for XPointer verification across devices.</p></body></html>`)

	srcEPUBPath := filepath.Join(t.TempDir(), "left-hand-of-spine.epub")
	buildSyntheticEPUB(t, srcEPUBPath, "The Left Hand of Spine", "Ursula K. Tester", makeColorPNG(t, 1200, 1200), map[string][]byte{
		"text/ch1.xhtml": ch1Bytes,
		"text/ch2.xhtml": ch2Bytes,
	})

	var uploadedDetail model.BookDetail

	t.Run("upload_epub_and_duplicate_conflict", func(t *testing.T) {
		resp := uploadEPUB(t, adminClient, ts.URL+"/api/v1/books/upload", srcEPUBPath, "left-hand-of-spine.epub")
		defer resp.Body.Close()
		assertStatus(t, resp, http.StatusCreated)
		decodeJSON(t, resp.Body, &uploadedDetail)

		if uploadedDetail.Book.ID == uuid.Nil {
			t.Fatalf("expected non-nil book ID")
		}
		if uploadedDetail.Book.Title != "The Left Hand of Spine" {
			t.Fatalf("expected title %q, got %q", "The Left Hand of Spine", uploadedDetail.Book.Title)
		}
		if len(uploadedDetail.Files) == 0 {
			t.Fatalf("expected at least 1 book file after upload")
		}

		// Re-uploading the exact same EPUB must return 409 Conflict.
		dupResp := uploadEPUB(t, adminClient, ts.URL+"/api/v1/books/upload", srcEPUBPath, "left-hand-of-spine.epub")
		defer dupResp.Body.Close()
		assertStatus(t, dupResp, http.StatusConflict)
	})

	// 5. Generate Picco variant, verify both OPDS feeds, and assert identical XHTML bytes across downloaded variants.
	var (
		stdPartialMD5   string
		piccoPartialMD5 string
	)

	t.Run("picco_variant_and_opds_feeds", func(t *testing.T) {
		stdFile, err := libSvc.GetBookFile(ctx, uploadedDetail.Book.ID, model.VariantStandard)
		if err != nil {
			t.Fatalf("GetBookFile(standard) failed: %v", err)
		}
		piccoFile, err := libSvc.EnsurePiccoVariant(ctx, uploadedDetail.Book.ID)
		if err != nil {
			t.Fatalf("EnsurePiccoVariant failed: %v", err)
		}
		if piccoFile.Variant != model.VariantPicco {
			t.Fatalf("expected picco variant, got %q", piccoFile.Variant)
		}

		// Verify standard and Picco OPDS root navigation feeds are valid Atom XML.
		stdRoot := fetchAtomFeed(t, adminClient, adminMe.OPDSURL)
		if stdRoot.Title == "" || len(stdRoot.Entries) == 0 {
			t.Fatalf("expected non-empty standard OPDS root feed, got %+v", stdRoot)
		}
		piccoRoot := fetchAtomFeed(t, adminClient, adminMe.OPDSPiccoURL)
		if piccoRoot.Title == "" || len(piccoRoot.Entries) == 0 {
			t.Fatalf("expected non-empty picco OPDS root feed, got %+v", piccoRoot)
		}

		// Follow acquisition feeds (/all) for both standard and Picco and confirm our book appears.
		stdFeed := fetchAtomFeed(t, adminClient, adminMe.OPDSURL+"/all")
		stdHref := findAcquisitionHref(t, stdFeed, uploadedDetail.Book.Title)

		piccoFeed := fetchAtomFeed(t, adminClient, adminMe.OPDSPiccoURL+"/all")
		piccoHref := findAcquisitionHref(t, piccoFeed, uploadedDetail.Book.Title)

		// Download both EPUBs through OPDS.
		stdBytes := downloadEPUB(t, adminClient, stdHref)
		piccoBytes := downloadEPUB(t, adminClient, piccoHref)

		if len(piccoBytes) >= len(stdBytes) {
			t.Fatalf("expected Picco EPUB (%d bytes) to be smaller than standard EPUB (%d bytes)", len(piccoBytes), len(stdBytes))
		}

		// Verify both downloaded EPUBs are valid zips with byte-for-byte identical XHTML entries.
		stdXHTML := extractXHTMLEntries(t, stdBytes)
		piccoXHTML := extractXHTMLEntries(t, piccoBytes)

		if len(stdXHTML) != 2 || len(piccoXHTML) != 2 {
			t.Fatalf("expected 2 XHTML entries in both variants, got std=%d picco=%d", len(stdXHTML), len(piccoXHTML))
		}
		for name, wantBytes := range stdXHTML {
			gotBytes, ok := piccoXHTML[name]
			if !ok {
				t.Fatalf("Picco EPUB missing XHTML entry %q", name)
			}
			if !bytes.Equal(wantBytes, gotBytes) {
				t.Fatalf("XHTML entry %q differs between standard and Picco EPUBs", name)
			}
		}

		stdPartialMD5, err = epub.PartialMD5(stdFile.FilePath)
		if err != nil {
			t.Fatalf("PartialMD5(standard) failed: %v", err)
		}
		piccoPartialMD5, err = epub.PartialMD5(piccoFile.FilePath)
		if err != nil {
			t.Fatalf("PartialMD5(picco) failed: %v", err)
		}
		if stdPartialMD5 == "" || piccoPartialMD5 == "" {
			t.Fatalf("expected non-empty partial MD5 hashes: std=%q picco=%q", stdPartialMD5, piccoPartialMD5)
		}
		if stdPartialMD5 == piccoPartialMD5 {
			t.Fatalf("expected standard and Picco EPUBs to have distinct partial MD5 hashes, both were %q", stdPartialMD5)
		}
	})

	// 6. Cross-device KOSync verification (Kobo standard <-> BOOX Picco, regression block, multi-user isolation).
	aliceKOSyncPass := "alice-kosync-device-pass"
	aliceKOSyncKey := auth.MD5Hex(aliceKOSyncPass)
	bobKOSyncKey := auth.MD5Hex("bob-secret-123")
	const targetXPointer = "/body/DocFragment[2]/body/p[1]/text().12"

	t.Run("cross_device_kosync_and_regression_guard", func(t *testing.T) {
		// User 1 sets KOSync password via PATCH /api/v1/me.
		patchResp := doJSON(t, adminClient, http.MethodPatch, ts.URL+"/api/v1/me", map[string]any{
			"kosync_password": aliceKOSyncPass,
		}, nil)
		defer patchResp.Body.Close()
		assertStatus(t, patchResp, http.StatusOK)

		aliceHeaders := map[string]string{
			"x-auth-user": "alice",
			"x-auth-key":  aliceKOSyncKey,
		}

		// Authenticate via GET /kosync/users/auth.
		authResp := doReq(t, http.DefaultClient, http.MethodGet, ts.URL+"/kosync/users/auth", nil, aliceHeaders)
		defer authResp.Body.Close()
		assertStatus(t, authResp, http.StatusOK)
		var authPayload map[string]string
		decodeJSON(t, authResp.Body, &authPayload)
		if authPayload["authorized"] != "OK" {
			t.Fatalf("expected authorized=OK, got %+v", authPayload)
		}

		// Push 0.42 + XPointer using the standard EPUB's partialMD5 (Kobo KOReader).
		putResp := doJSON(t, http.DefaultClient, http.MethodPut, ts.URL+"/kosync/syncs/progress", map[string]any{
			"document":   stdPartialMD5,
			"progress":   targetXPointer,
			"percentage": 0.42,
			"device":     "Kobo Libra 2",
			"device_id":  "kobo-libra-01",
		}, aliceHeaders)
		defer putResp.Body.Close()
		assertStatus(t, putResp, http.StatusOK)

		// Pull using the Picco-optimized EPUB's partialMD5 (BOOX Picco CrossPoint).
		getPiccoResp := doReq(t, http.DefaultClient, http.MethodGet, ts.URL+"/kosync/syncs/progress/"+piccoPartialMD5, nil, aliceHeaders)
		defer getPiccoResp.Body.Close()
		assertStatus(t, getPiccoResp, http.StatusOK)

		var progressResp struct {
			Document   string  `json:"document"`
			Progress   string  `json:"progress"`
			Percentage float64 `json:"percentage"`
			Device     string  `json:"device"`
			DeviceID   string  `json:"device_id"`
			Timestamp  int64   `json:"timestamp"`
		}
		decodeJSON(t, getPiccoResp.Body, &progressResp)
		if math.Abs(progressResp.Percentage-0.42) > 1e-9 {
			t.Fatalf("expected percentage 0.42 from Picco hash lookup, got %v", progressResp.Percentage)
		}
		if progressResp.Progress != targetXPointer {
			t.Fatalf("expected XPointer %q, got %q", targetXPointer, progressResp.Progress)
		}
		storedTS := progressResp.Timestamp

		// Re-pushing identical (progress, percentage) must short-circuit as a no-op with unchanged timestamp.
		time.Sleep(1100 * time.Millisecond)
		noopResp := doJSON(t, http.DefaultClient, http.MethodPut, ts.URL+"/kosync/syncs/progress", map[string]any{
			"document":   stdPartialMD5,
			"progress":   targetXPointer,
			"percentage": 0.42,
			"device":     "Kobo Libra 2",
			"device_id":  "kobo-libra-01",
		}, aliceHeaders)
		defer noopResp.Body.Close()
		assertStatus(t, noopResp, http.StatusOK)

		var noopPayload struct {
			Document  string `json:"document"`
			Timestamp int64  `json:"timestamp"`
		}
		decodeJSON(t, noopResp.Body, &noopPayload)
		if noopPayload.Timestamp != storedTS {
			t.Fatalf("expected no-op re-push to preserve timestamp %d, got %d", storedTS, noopPayload.Timestamp)
		}

		// Pushing an older position with timestamp = stored_ts - 120 must be rejected without overwriting progress.
		staleResp := doJSON(t, http.DefaultClient, http.MethodPut, ts.URL+"/kosync/syncs/progress", map[string]any{
			"document":   piccoPartialMD5,
			"progress":   "/body/DocFragment[1]/body/p[1]/text().5",
			"percentage": 0.20,
			"device":     "BOOX Picco",
			"device_id":  "picco-01",
			"timestamp":  storedTS - 120,
		}, aliceHeaders)
		defer staleResp.Body.Close()
		assertStatus(t, staleResp, http.StatusOK)

		var stalePayload struct {
			Document  string `json:"document"`
			Timestamp int64  `json:"timestamp"`
		}
		decodeJSON(t, staleResp.Body, &stalePayload)
		if stalePayload.Timestamp != storedTS {
			t.Fatalf("expected stale overwrite to return existing timestamp %d, got %d", storedTS, stalePayload.Timestamp)
		}

		afterStaleResp := doReq(t, http.DefaultClient, http.MethodGet, ts.URL+"/kosync/syncs/progress/"+piccoPartialMD5, nil, aliceHeaders)
		defer afterStaleResp.Body.Close()
		assertStatus(t, afterStaleResp, http.StatusOK)

		var afterStaleProgress struct {
			Progress   string  `json:"progress"`
			Percentage float64 `json:"percentage"`
			Timestamp  int64   `json:"timestamp"`
		}
		decodeJSON(t, afterStaleResp.Body, &afterStaleProgress)
		if math.Abs(afterStaleProgress.Percentage-0.42) > 1e-9 || afterStaleProgress.Progress != targetXPointer || afterStaleProgress.Timestamp != storedTS {
			t.Fatalf("expected stale overwrite to leave stored progress unchanged (0.42, %q, %d), got (%v, %q, %d)",
				targetXPointer, storedTS, afterStaleProgress.Percentage, afterStaleProgress.Progress, afterStaleProgress.Timestamp)
		}

		// Push accidental 0.0 regression from second device -> must be blocked.
		regressResp := doJSON(t, http.DefaultClient, http.MethodPut, ts.URL+"/kosync/syncs/progress", map[string]any{
			"document":   piccoPartialMD5,
			"progress":   "/body/DocFragment[1]/body/p[1]/text().0",
			"percentage": 0.0,
			"device":     "BOOX Picco",
			"device_id":  "picco-01",
		}, aliceHeaders)
		defer regressResp.Body.Close()
		assertStatus(t, regressResp, http.StatusOK)

		// Subsequent GET must still return 0.42 + original XPointer.
		afterRegressResp := doReq(t, http.DefaultClient, http.MethodGet, ts.URL+"/kosync/syncs/progress/"+piccoPartialMD5, nil, aliceHeaders)
		defer afterRegressResp.Body.Close()
		assertStatus(t, afterRegressResp, http.StatusOK)

		var afterProgress struct {
			Progress   string  `json:"progress"`
			Percentage float64 `json:"percentage"`
		}
		decodeJSON(t, afterRegressResp.Body, &afterProgress)
		if math.Abs(afterProgress.Percentage-0.42) > 1e-9 {
			t.Fatalf("expected regression to be blocked (percentage 0.42), got %v", afterProgress.Percentage)
		}
		if afterProgress.Progress != targetXPointer {
			t.Fatalf("expected XPointer to remain %q, got %q", targetXPointer, afterProgress.Progress)
		}

		// Progress events audit log must contain both the rejected regression and stale-timestamp events.
		eventsResp := doReq(t, adminClient, http.MethodGet, ts.URL+"/api/v1/books/"+uploadedDetail.Book.ID.String()+"/progress/events", nil, nil)
		defer eventsResp.Body.Close()
		assertStatus(t, eventsResp, http.StatusOK)

		var eventsPayload struct {
			Events []model.ProgressEvent `json:"events"`
		}
		decodeJSON(t, eventsResp.Body, &eventsPayload)
		foundRejected := false
		foundStaleRejected := false
		for _, ev := range eventsPayload.Events {
			if !ev.Accepted && ev.Percentage == 0.0 && ev.RejectReason != "" {
				foundRejected = true
			}
			if !ev.Accepted && ev.RejectReason == kosync.RejectReasonStaleTimestamp {
				foundStaleRejected = true
			}
		}
		if !foundRejected {
			t.Fatalf("expected a rejected 0.0 progress event in audit log, got %+v", eventsPayload.Events)
		}
		if !foundStaleRejected {
			t.Fatalf("expected a rejected stale-timestamp progress event (%q) in audit log, got %+v", kosync.RejectReasonStaleTimestamp, eventsPayload.Events)
		}

		// User 2 (spouse) pulling the same book must get {} (independent per-user progress).
		bobHeaders := map[string]string{
			"x-auth-user": "bob",
			"x-auth-key":  bobKOSyncKey,
		}
		bobResp := doReq(t, http.DefaultClient, http.MethodGet, ts.URL+"/kosync/syncs/progress/"+stdPartialMD5, nil, bobHeaders)
		defer bobResp.Body.Close()
		assertStatus(t, bobResp, http.StatusOK)

		var bobProgress map[string]any
		decodeJSON(t, bobResp.Body, &bobProgress)
		if len(bobProgress) != 0 {
			t.Fatalf("expected empty {} KOSync progress for spouse user, got %+v", bobProgress)
		}
	})

	// 7. Unlinked sideload KOSync -> Link to Book.
	t.Run("unlinked_sideload_kosync_and_link", func(t *testing.T) {
		unknownHash := "deadbeef0123456789abcdef01234567"
		aliceHeaders := map[string]string{
			"x-auth-user": "alice",
			"x-auth-key":  aliceKOSyncKey,
		}

		// Push progress for an unrecognized sideloaded EPUB hash.
		putResp := doJSON(t, http.DefaultClient, http.MethodPut, ts.URL+"/kosync/syncs/progress", map[string]any{
			"document":   unknownHash,
			"progress":   "/body/DocFragment[2]/body/p[1]/text().55",
			"percentage": 0.68,
			"device":     "Kobo Sideload",
			"device_id":  "kobo-libra-01",
		}, aliceHeaders)
		defer putResp.Body.Close()
		assertStatus(t, putResp, http.StatusOK)

		type unlinkedItem struct {
			DocumentHash    string  `json:"document_hash"`
			Percentage      float64 `json:"percentage"`
			ProgressLocator string  `json:"progress_locator"`
			Device          string  `json:"device"`
			DeviceID        string  `json:"device_id"`
		}
		type unlinkedListResp struct {
			Items []unlinkedItem `json:"items"`
		}

		// GET /api/v1/kosync/unlinked must list the unknown hash.
		listResp := doReq(t, adminClient, http.MethodGet, ts.URL+"/api/v1/kosync/unlinked", nil, nil)
		defer listResp.Body.Close()
		assertStatus(t, listResp, http.StatusOK)

		var before unlinkedListResp
		decodeJSON(t, listResp.Body, &before)
		found := false
		for _, it := range before.Items {
			if it.DocumentHash == unknownHash {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected unknown hash %q in GET /api/v1/kosync/unlinked, got %+v", unknownHash, before.Items)
		}

		// Link the unknown hash to our catalog book.
		linkResp := doJSON(t, adminClient, http.MethodPost, ts.URL+"/api/v1/kosync/unlinked/"+unknownHash+"/link", map[string]any{
			"book_id": uploadedDetail.Book.ID.String(),
		}, nil)
		defer linkResp.Body.Close()
		if linkResp.StatusCode < 200 || linkResp.StatusCode >= 300 {
			body, _ := io.ReadAll(linkResp.Body)
			t.Fatalf("expected 2xx from link unlinked kosync, got %d: %s", linkResp.StatusCode, string(body))
		}

		// Verify it disappears from GET /api/v1/kosync/unlinked.
		afterResp := doReq(t, adminClient, http.MethodGet, ts.URL+"/api/v1/kosync/unlinked", nil, nil)
		defer afterResp.Body.Close()
		assertStatus(t, afterResp, http.StatusOK)

		var after unlinkedListResp
		decodeJSON(t, afterResp.Body, &after)
		for _, it := range after.Items {
			if it.DocumentHash == unknownHash {
				t.Fatalf("expected hash %q to be removed from unlinked list after linking, still present: %+v", unknownHash, after.Items)
			}
		}
	})

	// 8. Admin Health & Jobs.
	t.Run("admin_health_and_jobs", func(t *testing.T) {
		healthResp := doReq(t, adminClient, http.MethodGet, ts.URL+"/api/v1/admin/health", nil, nil)
		defer healthResp.Body.Close()
		assertStatus(t, healthResp, http.StatusOK)

		var health struct {
			Database struct {
				OK      bool   `json:"ok"`
				Version string `json:"version"`
				Error   string `json:"error"`
			} `json:"database"`
		}
		decodeJSON(t, healthResp.Body, &health)
		if !health.Database.OK {
			t.Fatalf("expected admin health database.ok=true, got %+v", health.Database)
		}
		if !strings.Contains(health.Database.Version, "18") {
			t.Fatalf("expected PostgreSQL 18 version in admin health, got %q", health.Database.Version)
		}

		jobsResp := doReq(t, adminClient, http.MethodGet, ts.URL+"/api/v1/admin/jobs", nil, nil)
		defer jobsResp.Body.Close()
		assertStatus(t, jobsResp, http.StatusOK)

		var jobsPayload struct {
			Jobs []struct {
				ID    int64  `json:"id"`
				Kind  string `json:"kind"`
				State string `json:"state"`
			} `json:"jobs"`
		}
		decodeJSON(t, jobsResp.Body, &jobsPayload)
	})

	// 9. Native CrossPoint Sync v2, bidirectional KOReader sync, koplugin.zip, unmatched filter, locks, sessions, reading log, and Replace EPUB re-anchoring.
	t.Run("crosspoint_v2_koreader_bidirectional_and_features", func(t *testing.T) {
		adminHeaders := map[string]string{
			"x-auth-user": "alice",
			"x-auth-key":  aliceKOSyncKey,
		}

		// A. CrossPoint root PUT /syncs/progress with rich position (no progress string; spine synthesizes crengine XPointer).
		cpPut := doJSON(t, http.DefaultClient, http.MethodPut, ts.URL+"/syncs/progress", map[string]any{
			"document":   piccoPartialMD5,
			"progress":   "",
			"percentage": 0.55,
			"device":     "BOOX Picco",
			"device_id":  "picco-nightly-1",
			"position": map[string]any{
				"pctQ":  550000,
				"spine": 1,
				"page":  1,
				"pages": 2,
				"para":  1,
			},
		}, adminHeaders)
		defer cpPut.Body.Close()
		assertStatus(t, cpPut, http.StatusOK)

		type syncProgress struct {
			Progress   string         `json:"progress"`
			Percentage float64        `json:"percentage"`
			Position   map[string]any `json:"position"`
		}
		pullProgress := func() syncProgress {
			t.Helper()
			resp := doReq(
				t,
				http.DefaultClient,
				http.MethodGet,
				ts.URL+"/syncs/progress/"+stdPartialMD5,
				nil,
				adminHeaders,
			)
			defer resp.Body.Close()
			assertStatus(t, resp, http.StatusOK)
			var progress syncProgress
			decodeJSON(t, resp.Body, &progress)
			return progress
		}

		// Pulling via the standard hash restores both the rich position and synthesized XPointer.
		cpProg := pullProgress()
		if !strings.HasPrefix(cpProg.Progress, "/body/DocFragment[2]/") {
			t.Fatalf("expected synthesized crengine XPointer in chapter 2, got %q", cpProg.Progress)
		}
		if cpProg.Position == nil {
			t.Fatalf("expected CrossPoint rich position to be restored on pull")
		}

		// Book detail should expose canonical context_snippet and spine_index.
		bookResp := doReq(t, adminClient, http.MethodGet, ts.URL+"/api/v1/books/"+uploadedDetail.Book.ID.String(), nil, nil)
		defer bookResp.Body.Close()
		assertStatus(t, bookResp, http.StatusOK)
		var bookDetail model.BookDetail
		decodeJSON(t, bookResp.Body, &bookDetail)
		if bookDetail.ReadingProgress == nil || bookDetail.ReadingProgress.ContextSnippet == "" {
			t.Fatalf("expected canonical context_snippet on book detail, got %+v", bookDetail.ReadingProgress)
		}

		// B. CrossPoint PUT /api/v1/clippings/{piccoHash} -> KOReader POST /api/v1/koreader/sync/{stdHash} gets crengine pos0/pos1!
		clipPut := doJSON(t, http.DefaultClient, http.MethodPut, ts.URL+"/api/v1/clippings/"+piccoPartialMD5, map[string]any{
			"items": []map[string]any{
				{
					"id":               "cp-clip-1",
					"deleted":          0,
					"spine":            1,
					"start_page":       0,
					"end_page":         0,
					"pages":            1,
					"start_word":       0,
					"end_word":         4,
					"words":            8,
					"chapter":          "Chapter Two",
					"text":             "XPointer verification across devices",
					"created_at":       1700000100,
					"layout_signature": 42,
				},
			},
		}, adminHeaders)
		defer clipPut.Body.Close()
		assertStatus(t, clipPut, http.StatusOK)

		// KOReader pulls via POST /api/v1/koreader/sync/{stdHash} and simultaneously pushes its own highlight + bookmark.
		koSyncResp := doJSON(t, http.DefaultClient, http.MethodPost, ts.URL+"/api/v1/koreader/sync/"+stdPartialMD5, map[string]any{
			"device_id":             "kobo-libra-colour",
			"known_annotation_keys": []string{},
			"annotations": []map[string]any{
				{
					"key":      "ko-hl-key-1",
					"datetime": "2026-12-09 14:00:00",
					"pos0":     "/body/DocFragment[1]/body/p/text().0",
					"pos1":     "/body/DocFragment[1]/body/p/text().23",
					"text":     "First chapter paragraph",
					"note":     "Great opener",
					"color":    "green",
					"drawer":   "lighten",
					"chapter":  "Chapter One",
					"pageno":   1,
				},
			},
			"known_bookmark_keys": []string{},
			"bookmarks": []map[string]any{
				{
					"key":      "ko-bm-key-1",
					"datetime": "2026-12-09 14:05:00",
					"pos":      "/body/DocFragment[2]/body/p/text().0",
					"note":     "Key scene",
					"chapter":  "Chapter Two",
					"pageno":   2,
				},
			},
		}, adminHeaders)
		defer koSyncResp.Body.Close()
		assertStatus(t, koSyncResp, http.StatusOK)

		var koOut struct {
			Matched     bool `json:"matched"`
			Annotations struct {
				Upsert []struct {
					Pos0 string `json:"pos0"`
					Pos1 string `json:"pos1"`
					Text string `json:"text"`
				} `json:"upsert"`
			} `json:"annotations"`
		}
		decodeJSON(t, koSyncResp.Body, &koOut)
		if !koOut.Matched {
			t.Fatalf("expected KOReader sync matched=true")
		}
		foundCPInKO := false
		for _, a := range koOut.Annotations.Upsert {
			if strings.Contains(a.Text, "XPointer verification") && strings.HasPrefix(a.Pos0, "/body/DocFragment[2]/") && a.Pos1 != "" {
				foundCPInKO = true
			}
		}
		if !foundCPInKO {
			t.Fatalf("expected CrossPoint clipping converted to crengine pos0/pos1 in KOReader sync, got %+v", koOut.Annotations.Upsert)
		}

		// CrossPoint pulls clippings & bookmarks via v2 cursor pagination and receives the KOReader highlight with computed offsets!
		clipGet := doReq(t, http.DefaultClient, http.MethodGet, ts.URL+"/api/v1/clippings/"+piccoPartialMD5+"?cursor=0&limit=50", nil, adminHeaders)
		defer clipGet.Body.Close()
		assertStatus(t, clipGet, http.StatusOK)
		var clipPage struct {
			SyncVersion int `json:"sync_version"`
			Items       []struct {
				ID          string `json:"id"`
				Text        string `json:"text"`
				StartOffset *int64 `json:"start_offset"`
				EndOffset   *int64 `json:"end_offset"`
			} `json:"items"`
		}
		decodeJSON(t, clipGet.Body, &clipPage)
		if clipPage.SyncVersion != 2 {
			t.Fatalf("expected sync_version=2, got %d", clipPage.SyncVersion)
		}
		foundKOInCP := false
		for _, it := range clipPage.Items {
			if strings.Contains(it.Text, "First chapter paragraph") && it.StartOffset != nil && it.EndOffset != nil && *it.EndOffset > *it.StartOffset {
				foundKOInCP = true
			}
		}
		if !foundKOInCP {
			t.Fatalf("expected KOReader highlight converted to CrossPoint offsets, got %+v", clipPage.Items)
		}

		bmGet := doReq(t, http.DefaultClient, http.MethodGet, ts.URL+"/api/v1/bookmarks/"+piccoPartialMD5+"?cursor=0&limit=50", nil, adminHeaders)
		defer bmGet.Body.Close()
		assertStatus(t, bmGet, http.StatusOK)
		var bmPage struct {
			SyncVersion int `json:"sync_version"`
			Items       []struct {
				ID    string `json:"id"`
				XPath string `json:"xpath"`
				Name  string `json:"name"`
			} `json:"items"`
		}
		decodeJSON(t, bmGet.Body, &bmPage)
		if len(bmPage.Items) == 0 || bmPage.Items[0].XPath != "/body/DocFragment[2]/body/p/text().0" {
			t.Fatalf("expected KOReader bookmark in CrossPoint bookmarks page, got %+v", bmPage.Items)
		}

		// Batch sync-check across both standard and Picco hashes resolves matched progress + latest_revision > 0.
		batchResp := doJSON(t, http.DefaultClient, http.MethodPost, ts.URL+"/api/v1/koreader/sync/batch", map[string]any{
			"documents": []string{stdPartialMD5, piccoPartialMD5},
		}, adminHeaders)
		defer batchResp.Body.Close()
		assertStatus(t, batchResp, http.StatusOK)
		var batchOut struct {
			Books map[string]struct {
				Matched        bool    `json:"matched"`
				Progress       string  `json:"progress"`
				Percentage     float64 `json:"percentage"`
				Device         string  `json:"device"`
				DeviceID       string  `json:"device_id"`
				Timestamp      int64   `json:"timestamp"`
				LatestRevision int64   `json:"latest_revision"`
			} `json:"books"`
		}
		decodeJSON(t, batchResp.Body, &batchOut)
		for _, hash := range []string{stdPartialMD5, piccoPartialMD5} {
			entry, ok := batchOut.Books[hash]
			if !ok {
				t.Fatalf("expected hash %q in batch sync response, got %+v", hash, batchOut.Books)
			}
			if !entry.Matched {
				t.Fatalf("expected hash %q matched=true, got %+v", hash, entry)
			}
			if entry.Progress != cpProg.Progress || math.Abs(entry.Percentage-cpProg.Percentage) > 1e-6 {
				t.Fatalf("unexpected batch progress for %q: got (%q, %v), want (%q, %v)", hash, entry.Progress, entry.Percentage, cpProg.Progress, cpProg.Percentage)
			}
			if entry.LatestRevision <= 0 {
				t.Fatalf("expected latest_revision > 0 for %q, got %d", hash, entry.LatestRevision)
			}
		}

		// C. Reading Sessions (CrossPoint & KOReader shared endpoint) + Reading Log (#6).
		nowUnix := time.Now().UTC().Unix()
		sessPut := doJSON(t, http.DefaultClient, http.MethodPut, ts.URL+"/api/v1/stats/sessions", map[string]any{
			"device_id": "picco-nightly-1",
			"items": []map[string]any{
				{
					"session_id":         "cp-sess-001",
					"document":           piccoPartialMD5,
					"started_at":         nowUnix - 600,
					"ended_at":           nowUnix,
					"seconds":            600,
					"utc_offset_minutes": -480,
				},
			},
		}, adminHeaders)
		defer sessPut.Body.Close()
		assertStatus(t, sessPut, http.StatusOK)

		sessGet := doReq(t, adminClient, http.MethodGet, ts.URL+"/api/v1/books/"+uploadedDetail.Book.ID.String()+"/sessions", nil, nil)
		defer sessGet.Body.Close()
		assertStatus(t, sessGet, http.StatusOK)
		var sessOut struct {
			Summary model.ReadingStatsSummary `json:"summary"`
		}
		decodeJSON(t, sessGet.Body, &sessOut)
		if sessOut.Summary.TotalSeconds != 600 || sessOut.Summary.SessionCount != 1 {
			t.Fatalf("unexpected sessions summary: %+v", sessOut.Summary)
		}

		// Mark book finished and verify Reading Log (#6).
		finResp := doJSON(t, adminClient, http.MethodPost, ts.URL+"/api/v1/books/"+uploadedDetail.Book.ID.String()+"/progress", map[string]any{
			"percentage": 1.0,
			"status":     "finished",
		}, nil)
		defer finResp.Body.Close()
		assertStatus(t, finResp, http.StatusOK)

		// Marking the book finished must clear both the XPointer and the rich position.
		finished := pullProgress()
		if finished.Percentage != 1 {
			t.Fatalf("expected 100%% after manual finish, got %v", finished.Percentage)
		}
		if finished.Progress != "" || finished.Position != nil {
			t.Fatalf("manual finish left a stale device position: %+v", finished)
		}

		logResp := doReq(t, adminClient, http.MethodGet, fmt.Sprintf("%s/api/v1/reading-log?year=%d", ts.URL, time.Now().UTC().Year()), nil, nil)
		defer logResp.Body.Close()
		assertStatus(t, logResp, http.StatusOK)
		var rlog model.ReadingLog
		decodeJSON(t, logResp.Body, &rlog)
		if rlog.FinishedCount != 1 || rlog.TotalSeconds != 600 {
			t.Fatalf("unexpected reading log: %+v", rlog)
		}

		// Upload a session from a device whose clock is running 2h fast and verify server-side drift adjustment.
		driftNow := time.Now().UTC()
		driftNowUnix := driftNow.Unix()
		driftPut := doJSON(t, http.DefaultClient, http.MethodPut, ts.URL+"/api/v1/stats/sessions", map[string]any{
			"device_id":   "picco-nightly-1",
			"device_time": driftNowUnix + 7200,
			"items": []map[string]any{
				{
					"session_id":         "cp-sess-drift-001",
					"document":           piccoPartialMD5,
					"started_at":         driftNowUnix + 6600,
					"ended_at":           driftNowUnix + 6900,
					"seconds":            300,
					"utc_offset_minutes": -480,
				},
			},
		}, adminHeaders)
		defer driftPut.Body.Close()
		assertStatus(t, driftPut, http.StatusOK)

		var storedStart, storedEnd time.Time
		if err := pool.QueryRow(ctx, `SELECT started_at, ended_at FROM reading_sessions WHERE session_id = $1`, "cp-sess-drift-001").Scan(&storedStart, &storedEnd); err != nil {
			t.Fatalf("query drifted reading session: %v", err)
		}
		wantStart := time.Unix(driftNowUnix-600, 0).UTC()
		if diff := math.Abs(storedStart.UTC().Sub(wantStart).Seconds()); diff > 5 {
			t.Fatalf("expected drifted session started_at near %s (within 5s), got %s (diff=%.1fs)", wantStart, storedStart.UTC(), diff)
		}
		if storedStart.UTC().After(time.Now().UTC()) {
			t.Fatalf("expected drifted session started_at not to be in the future, got %s", storedStart.UTC())
		}
		if storedEnd.Sub(storedStart) != 300*time.Second {
			t.Fatalf("expected drifted session duration 300s, got %s", storedEnd.Sub(storedStart))
		}

		// Growing session upsert: re-uploading an existing session_id with larger seconds / later ended_at
		// updates the existing row in place, while a smaller re-upload never shrinks it.
		growStart := nowUnix - 2000
		growEnd1 := growStart + 218
		growEnd2 := growStart + 1400
		growEndSmall := growStart + 100

		growPut1 := doJSON(t, http.DefaultClient, http.MethodPut, ts.URL+"/api/v1/stats/sessions", map[string]any{
			"device_id": "kobo-libra-colour",
			"items": []map[string]any{
				{
					"session_id":         "ko-sess-grow-001",
					"document":           stdPartialMD5,
					"started_at":         growStart,
					"ended_at":           growEnd1,
					"seconds":            218,
					"utc_offset_minutes": -480,
				},
			},
		}, adminHeaders)
		defer growPut1.Body.Close()
		assertStatus(t, growPut1, http.StatusOK)

		growPut2 := doJSON(t, http.DefaultClient, http.MethodPut, ts.URL+"/api/v1/stats/sessions", map[string]any{
			"device_id": "kobo-libra-colour",
			"items": []map[string]any{
				{
					"session_id":         "ko-sess-grow-001",
					"document":           stdPartialMD5,
					"started_at":         growStart,
					"ended_at":           growEnd2,
					"seconds":            1400,
					"utc_offset_minutes": -480,
				},
			},
		}, adminHeaders)
		defer growPut2.Body.Close()
		assertStatus(t, growPut2, http.StatusOK)

		var growRowCount int
		var growSeconds int
		var growStoredEnd time.Time
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM reading_sessions WHERE session_id = $1`, "ko-sess-grow-001").Scan(&growRowCount); err != nil {
			t.Fatalf("count growing reading session: %v", err)
		}
		if growRowCount != 1 {
			t.Fatalf("expected 1 row for ko-sess-grow-001 after growth update, got %d", growRowCount)
		}
		if err := pool.QueryRow(ctx, `SELECT seconds, ended_at FROM reading_sessions WHERE session_id = $1`, "ko-sess-grow-001").Scan(&growSeconds, &growStoredEnd); err != nil {
			t.Fatalf("query growing reading session: %v", err)
		}
		wantGrowEnd2 := time.Unix(growEnd2, 0).UTC()
		if growSeconds != 1400 || !growStoredEnd.UTC().Equal(wantGrowEnd2) {
			t.Fatalf("expected grown session (seconds=1400, ended_at=%s), got (seconds=%d, ended_at=%s)", wantGrowEnd2, growSeconds, growStoredEnd.UTC())
		}

		// Re-uploading the same session_id with smaller seconds / earlier ended_at must not shrink the stored row.
		growPutShrink := doJSON(t, http.DefaultClient, http.MethodPut, ts.URL+"/api/v1/stats/sessions", map[string]any{
			"device_id": "kobo-libra-colour",
			"items": []map[string]any{
				{
					"session_id":         "ko-sess-grow-001",
					"document":           stdPartialMD5,
					"started_at":         growStart,
					"ended_at":           growEndSmall,
					"seconds":            100,
					"utc_offset_minutes": -480,
				},
			},
		}, adminHeaders)
		defer growPutShrink.Body.Close()
		assertStatus(t, growPutShrink, http.StatusOK)

		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM reading_sessions WHERE session_id = $1`, "ko-sess-grow-001").Scan(&growRowCount); err != nil {
			t.Fatalf("count reading session after smaller re-upload: %v", err)
		}
		if growRowCount != 1 {
			t.Fatalf("expected 1 row for ko-sess-grow-001 after smaller re-upload, got %d", growRowCount)
		}
		if err := pool.QueryRow(ctx, `SELECT seconds, ended_at FROM reading_sessions WHERE session_id = $1`, "ko-sess-grow-001").Scan(&growSeconds, &growStoredEnd); err != nil {
			t.Fatalf("query reading session after smaller re-upload: %v", err)
		}
		if growSeconds != 1400 || !growStoredEnd.UTC().Equal(wantGrowEnd2) {
			t.Fatalf("expected smaller re-upload not to shrink session (seconds=1400, ended_at=%s), got (seconds=%d, ended_at=%s)", wantGrowEnd2, growSeconds, growStoredEnd.UTC())
		}

		// D. Pre-configured spine.koplugin.zip download.
		zipResp := doReq(t, adminClient, http.MethodGet, ts.URL+"/api/v1/me/koplugin.zip", nil, nil)
		defer zipResp.Body.Close()
		assertStatus(t, zipResp, http.StatusOK)
		zipBytes, err := io.ReadAll(zipResp.Body)
		if err != nil {
			t.Fatalf("read koplugin.zip: %v", err)
		}
		zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
		if err != nil || len(zr.File) < 3 {
			t.Fatalf("expected valid koplugin.zip with >=3 entries, err=%v count=%d", err, len(zr.File))
		}

		// E. Unmatched filter (#3) + Metadata Field Locks (#5).
		unmResp := doReq(t, adminClient, http.MethodGet, ts.URL+"/api/v1/books?unmatched=true", nil, nil)
		defer unmResp.Body.Close()
		assertStatus(t, unmResp, http.StatusOK)
		var unmList struct {
			Total int `json:"total"`
		}
		decodeJSON(t, unmResp.Body, &unmList)
		if unmList.Total != 1 {
			t.Fatalf("expected 1 unmatched book, got %d", unmList.Total)
		}

		lockResp := doJSON(t, adminClient, http.MethodPatch, ts.URL+"/api/v1/books/"+uploadedDetail.Book.ID.String(), map[string]any{
			"locked_fields": []string{"title", "cover"},
		}, nil)
		defer lockResp.Body.Close()
		assertStatus(t, lockResp, http.StatusOK)
		var lockedDetail model.BookDetail
		decodeJSON(t, lockResp.Body, &lockedDetail)
		if len(lockedDetail.Book.LockedFields) != 2 {
			t.Fatalf("expected 2 locked_fields, got %+v", lockedDetail.Book.LockedFields)
		}

		// F. Sync a fresh KOReader position after the manual finish, which can clear device locators.
		const originalLocator = "/body/DocFragment[2]/body/p[1]/text().55"
		positionPut := doJSON(
			t,
			http.DefaultClient,
			http.MethodPut,
			ts.URL+"/syncs/progress",
			map[string]any{
				"document":   stdPartialMD5,
				"progress":   originalLocator,
				"percentage": 0.90,
				"device":     "Kobo Libra 2",
				"device_id":  "kobo-libra-01",
			},
			adminHeaders,
		)
		defer positionPut.Body.Close()
		assertStatus(t, positionPut, http.StatusOK)

		bookURL := ts.URL + "/api/v1/books/" + uploadedDetail.Book.ID.String()
		originalResp := doReq(t, adminClient, http.MethodGet, bookURL, nil, nil)
		defer originalResp.Body.Close()
		assertStatus(t, originalResp, http.StatusOK)
		var original model.BookDetail
		decodeJSON(t, originalResp.Body, &original)
		before := original.ReadingProgress
		if before == nil || before.ProgressLocator != originalLocator {
			t.Fatalf("position before replacement: want %s, got %+v", originalLocator, before)
		}
		if before.CharOffset == nil || *before.CharOffset != len("Chapter Two")+55 ||
			!strings.Contains(before.ContextSnippet, "Chapter TwoSecond chapter") {
			t.Fatalf("unexpected original EPUB position: %+v", before)
		}

		shiftedEPUB := filepath.Join(t.TempDir(), "left-hand-of-spine-v2.epub")
		buildSyntheticEPUB(t, shiftedEPUB, "The Left Hand of Spine", "Ursula K. Tester", makeColorPNG(t, 600, 600), map[string][]byte{
			"text/ch1.xhtml": []byte(`<?xml version="1.0" encoding="utf-8"?><html xmlns="http://www.w3.org/1999/xhtml"><body><h1>Chapter One</h1><p>Added epigraph shifting paragraphs down.</p><p>First chapter paragraph with a reference to the cover.</p></body></html>`),
			"text/ch2.xhtml": []byte(`<?xml version="1.0" encoding="utf-8"?><html xmlns="http://www.w3.org/1999/xhtml"><body><h1>Chapter Two</h1><p>New intro sentence.</p><p>Second chapter paragraph for XPointer verification across devices.</p></body></html>`),
		})
		replaceURL := bookURL + "/replace"
		const wantLocator = "/body/DocFragment[2]/body/p[2]/text().55"
		// Replacing with the same file again must not move the cursor back.
		for range 2 {
			repResp := uploadEPUB(t, adminClient, replaceURL, shiftedEPUB, filepath.Base(shiftedEPUB))
			assertStatus(t, repResp, http.StatusOK)
			var repOut library.ReplaceEPUBResult
			decodeJSON(t, repResp.Body, &repOut)
			repResp.Body.Close()
			if repOut.ReanchoredAnnotations < 2 || repOut.UnanchoredAnnotations != 0 {
				t.Fatalf("expected >=2 reanchored annotations and 0 unanchored after EPUB replacement, got %+v", repOut)
			}
			rp := repOut.Book.ReadingProgress
			if repOut.ReanchoredProgress != 1 || rp == nil || rp.ProgressLocator != wantLocator {
				t.Fatalf("reanchored %d progress rows, want %s, got %+v", repOut.ReanchoredProgress, wantLocator, rp)
			}
			if rp.CharOffset == nil || *rp.CharOffset != len("Chapter TwoNew intro sentence.")+55 ||
				!strings.Contains(rp.ContextSnippet, "sentence.Second chapter") {
				t.Fatalf("stale progress after replacement: %+v", rp)
			}
		}
		pull := doReq(t, http.DefaultClient, http.MethodGet, ts.URL+"/syncs/progress/"+stdPartialMD5, nil, adminHeaders)
		defer pull.Body.Close()
		assertStatus(t, pull, http.StatusOK)
		var synced struct {
			Progress string `json:"progress"`
		}
		decodeJSON(t, pull.Body, &synced)
		if synced.Progress != wantLocator {
			t.Fatalf("pull via historical hash: got %q, want %q", synced.Progress, wantLocator)
		}
	})

	// 10. Device-authenticated KOReader plugin library, shelves, search, and EPUB download endpoints.
	t.Run("koreader_plugin_library_shelves_and_download", func(t *testing.T) {
		aliceHeaders := map[string]string{
			"x-auth-user": "alice",
			"x-auth-key":  aliceKOSyncKey,
		}
		bobHeaders := map[string]string{
			"x-auth-user": "bob",
			"x-auth-key":  bobKOSyncKey,
		}

		// Restart reading manually without a device locator.
		progResp := doJSON(t, adminClient, http.MethodPost, ts.URL+"/api/v1/books/"+uploadedDetail.Book.ID.String()+"/progress", map[string]any{
			"percentage": 0.60,
			"status":     "reading",
		}, nil)
		defer progResp.Body.Close()
		assertStatus(t, progResp, http.StatusOK)
		var restarted model.ReadingProgress
		decodeJSON(t, progResp.Body, &restarted)
		if restarted.Status != model.ProgressStatusReading || math.Abs(restarted.Percentage-0.60) > 1e-6 {
			t.Fatalf("expected reading at 60%% after manual restart, got %+v", restarted)
		}
		if restarted.ProgressLocator != "" || restarted.FinishedAt != nil {
			t.Fatalf("manual restart retained a locator or finish time: %+v", restarted)
		}

		// Compute expected bytes and partial_md5 of the current (post-replace) standard EPUB on disk.
		currentStdFile, err := libSvc.GetBookFile(ctx, uploadedDetail.Book.ID, model.VariantStandard)
		if err != nil {
			t.Fatalf("GetBookFile(standard) failed: %v", err)
		}
		expectedEPUBBytes, err := os.ReadFile(currentStdFile.FilePath)
		if err != nil {
			t.Fatalf("read current standard EPUB: %v", err)
		}
		currentStdPartialMD5, err := epub.PartialMD5(currentStdFile.FilePath)
		if err != nil {
			t.Fatalf("PartialMD5(current standard) failed: %v", err)
		}

		// The replacement EPUB moved the original chapter-two paragraph to p[2].
		const shelfXPointer = "/body/DocFragment[2]/body/p[2]/text().12"
		push := doJSON(
			t,
			http.DefaultClient,
			http.MethodPut,
			ts.URL+"/kosync/syncs/progress",
			map[string]any{
				"document":   currentStdPartialMD5,
				"progress":   shelfXPointer,
				"percentage": 0.65,
				"device":     "Kobo Libra 2",
				"device_id":  "kobo-libra-01",
			},
			aliceHeaders,
		)
		defer push.Body.Close()
		assertStatus(t, push, http.StatusOK)
		var result struct {
			Accepted bool `json:"accepted"`
		}
		decodeJSON(t, push.Body, &result)
		if !result.Accepted {
			t.Fatal("KOSync rejected the new position for the replacement EPUB")
		}

		// Unauthorized requests must return 401.
		for _, unauthPath := range []string{
			"/api/v1/koreader/shelves",
			"/api/v1/koreader/shelves/kobo",
			"/api/v1/koreader/books",
			"/api/v1/koreader/books/" + uploadedDetail.Book.ID.String() + "/download",
			"/api/v1/koreader/plugin/version",
			"/api/v1/koreader/plugin/files/main.lua",
		} {
			uResp := doReq(t, http.DefaultClient, http.MethodGet, ts.URL+unauthPath, nil, nil)
			uResp.Body.Close()
			assertStatus(t, uResp, http.StatusUnauthorized)
		}

		type koShelf struct {
			ID        uuid.UUID `json:"id"`
			Name      string    `json:"name"`
			Slug      string    `json:"slug"`
			IsShared  bool      `json:"is_shared"`
			BookCount int       `json:"book_count"`
		}
		type koBook struct {
			ID             uuid.UUID `json:"id"`
			Title          string    `json:"title"`
			AuthorsText    string    `json:"authors_text"`
			SeriesName     string    `json:"series_name"`
			SeriesIndex    *float64  `json:"series_index,omitempty"`
			FileName       string    `json:"file_name"`
			SizeBytes      int64     `json:"size_bytes"`
			PartialMD5     string    `json:"partial_md5"`
			Status         string    `json:"status"`
			Progress       string    `json:"progress"`
			Percentage     float64   `json:"percentage"`
			Device         string    `json:"device"`
			Timestamp      int64     `json:"timestamp"`
			LatestRevision int64     `json:"latest_revision"`
		}

		// List shelves via device-authenticated endpoint and locate (or create) Kobo shelf.
		shelvesResp := doReq(t, http.DefaultClient, http.MethodGet, ts.URL+"/api/v1/koreader/shelves", nil, aliceHeaders)
		defer shelvesResp.Body.Close()
		assertStatus(t, shelvesResp, http.StatusOK)
		var shelvesOut struct {
			Shelves []koShelf `json:"shelves"`
		}
		decodeJSON(t, shelvesResp.Body, &shelvesOut)

		var koboShelfID uuid.UUID
		for _, sh := range shelvesOut.Shelves {
			if sh.Slug == "kobo" {
				koboShelfID = sh.ID
				break
			}
		}
		if koboShelfID == uuid.Nil {
			createShelfResp := doJSON(t, adminClient, http.MethodPost, ts.URL+"/api/v1/shelves", map[string]any{
				"name":      "Kobo",
				"is_shared": false,
			}, nil)
			defer createShelfResp.Body.Close()
			assertStatus(t, createShelfResp, http.StatusCreated)
			var created koShelf
			decodeJSON(t, createShelfResp.Body, &created)
			koboShelfID = created.ID
		}

		// Add imported test book to the Kobo shelf.
		addResp := doReq(t, adminClient, http.MethodPut, ts.URL+"/api/v1/shelves/"+koboShelfID.String()+"/books/"+uploadedDetail.Book.ID.String(), nil, nil)
		defer addResp.Body.Close()
		assertStatus(t, addResp, http.StatusNoContent)

		// Verify GET /api/v1/koreader/shelves reflects book_count=1 on Kobo shelf.
		shelvesResp2 := doReq(t, http.DefaultClient, http.MethodGet, ts.URL+"/api/v1/koreader/shelves", nil, aliceHeaders)
		defer shelvesResp2.Body.Close()
		assertStatus(t, shelvesResp2, http.StatusOK)
		var shelvesOut2 struct {
			Shelves []koShelf `json:"shelves"`
		}
		decodeJSON(t, shelvesResp2.Body, &shelvesOut2)
		foundKoboWithBook := false
		for _, sh := range shelvesOut2.Shelves {
			if sh.Slug == "kobo" && sh.BookCount == 1 {
				foundKoboWithBook = true
				break
			}
		}
		if !foundKoboWithBook {
			t.Fatalf("expected kobo shelf with book_count=1 in /api/v1/koreader/shelves, got %+v", shelvesOut2.Shelves)
		}

		// GET /api/v1/koreader/shelves/kobo returns shelf + enriched book metadata.
		koboResp := doReq(t, http.DefaultClient, http.MethodGet, ts.URL+"/api/v1/koreader/shelves/kobo", nil, aliceHeaders)
		defer koboResp.Body.Close()
		assertStatus(t, koboResp, http.StatusOK)
		var koboOut struct {
			Shelf koShelf  `json:"shelf"`
			Books []koBook `json:"books"`
		}
		decodeJSON(t, koboResp.Body, &koboOut)
		if koboOut.Shelf.Slug != "kobo" || koboOut.Shelf.BookCount != 1 {
			t.Fatalf("unexpected kobo shelf header: %+v", koboOut.Shelf)
		}
		if len(koboOut.Books) != 1 {
			t.Fatalf("expected 1 book on kobo shelf, got %d", len(koboOut.Books))
		}
		gotBook := koboOut.Books[0]
		if gotBook.ID != uploadedDetail.Book.ID {
			t.Fatalf("expected book id %s, got %s", uploadedDetail.Book.ID, gotBook.ID)
		}
		if gotBook.PartialMD5 != currentStdPartialMD5 {
			t.Fatalf("expected partial_md5 %q, got %q", currentStdPartialMD5, gotBook.PartialMD5)
		}
		wantFileName := "Ursula K. Tester - The Left Hand of Spine.epub"
		if gotBook.FileName != wantFileName {
			t.Fatalf("expected file_name %q, got %q", wantFileName, gotBook.FileName)
		}
		if gotBook.SizeBytes != int64(len(expectedEPUBBytes)) {
			t.Fatalf("expected size_bytes %d, got %d", len(expectedEPUBBytes), gotBook.SizeBytes)
		}
		if gotBook.Status != model.ProgressStatusReading {
			t.Fatalf("expected status reading, got %q", gotBook.Status)
		}
		if gotBook.Progress != shelfXPointer || gotBook.Device != "Kobo Libra 2" {
			t.Fatalf("expected Kobo Libra 2 at %q, got %+v", shelfXPointer, gotBook)
		}
		if math.Abs(gotBook.Percentage-0.65) > 1e-6 {
			t.Fatalf("expected percentage 0.65, got %v", gotBook.Percentage)
		}
		if gotBook.Timestamp <= 0 {
			t.Fatalf("expected positive timestamp, got %d", gotBook.Timestamp)
		}
		if gotBook.LatestRevision <= 0 {
			t.Fatalf("expected latest_revision > 0, got %d", gotBook.LatestRevision)
		}

		// Unknown shelf slug returns 404.
		missingShelfResp := doReq(t, http.DefaultClient, http.MethodGet, ts.URL+"/api/v1/koreader/shelves/does-not-exist", nil, aliceHeaders)
		missingShelfResp.Body.Close()
		assertStatus(t, missingShelfResp, http.StatusNotFound)

		// GET /api/v1/koreader/books?q=...
		searchResp := doReq(t, http.DefaultClient, http.MethodGet, ts.URL+"/api/v1/koreader/books?q="+url.QueryEscape("Left Hand"), nil, aliceHeaders)
		defer searchResp.Body.Close()
		assertStatus(t, searchResp, http.StatusOK)
		var searchOut struct {
			Books []koBook `json:"books"`
			Total int      `json:"total"`
		}
		decodeJSON(t, searchResp.Body, &searchOut)
		if searchOut.Total != 1 || len(searchOut.Books) != 1 || searchOut.Books[0].ID != uploadedDetail.Book.ID {
			t.Fatalf("unexpected /koreader/books?q= result: %+v", searchOut)
		}

		// GET /api/v1/koreader/books?status=reading
		readingResp := doReq(t, http.DefaultClient, http.MethodGet, ts.URL+"/api/v1/koreader/books?status=reading", nil, aliceHeaders)
		defer readingResp.Body.Close()
		assertStatus(t, readingResp, http.StatusOK)
		var readingOut struct {
			Books []koBook `json:"books"`
			Total int      `json:"total"`
		}
		decodeJSON(t, readingResp.Body, &readingOut)
		if readingOut.Total != 1 || len(readingOut.Books) != 1 || readingOut.Books[0].Status != model.ProgressStatusReading {
			t.Fatalf("unexpected /koreader/books?status=reading result for alice: %+v", readingOut)
		}

		// Bob has no reading progress on this book -> status=reading returns 0 books.
		bobReadingResp := doReq(t, http.DefaultClient, http.MethodGet, ts.URL+"/api/v1/koreader/books?status=reading", nil, bobHeaders)
		defer bobReadingResp.Body.Close()
		assertStatus(t, bobReadingResp, http.StatusOK)
		var bobReadingOut struct {
			Books []koBook `json:"books"`
			Total int      `json:"total"`
		}
		decodeJSON(t, bobReadingResp.Body, &bobReadingOut)
		if bobReadingOut.Total != 0 || len(bobReadingOut.Books) != 0 {
			t.Fatalf("expected 0 reading books for bob, got %+v", bobReadingOut)
		}

		// GET /api/v1/koreader/books/{id}/download returns exact EPUB bytes + headers.
		dlResp := doReq(t, http.DefaultClient, http.MethodGet, ts.URL+"/api/v1/koreader/books/"+uploadedDetail.Book.ID.String()+"/download", nil, aliceHeaders)
		defer dlResp.Body.Close()
		assertStatus(t, dlResp, http.StatusOK)
		if ct := dlResp.Header.Get("Content-Type"); !strings.Contains(ct, "application/epub+zip") {
			t.Fatalf("expected Content-Type application/epub+zip, got %q", ct)
		}
		if cd := dlResp.Header.Get("Content-Disposition"); !strings.Contains(cd, "attachment;") || !strings.Contains(cd, wantFileName) {
			t.Fatalf("expected Content-Disposition attachment with %q, got %q", wantFileName, cd)
		}
		wantETag := fmt.Sprintf(`"%x"`, sha256.Sum256(expectedEPUBBytes))
		if etag := dlResp.Header.Get("ETag"); etag != wantETag {
			t.Fatalf("expected ETag %q, got %q", wantETag, etag)
		}
		dlBytes, err := io.ReadAll(dlResp.Body)
		if err != nil {
			t.Fatalf("read downloaded EPUB bytes: %v", err)
		}
		if !bytes.Equal(dlBytes, expectedEPUBBytes) {
			t.Fatalf("downloaded EPUB bytes (%d) do not match standard EPUB on disk (%d)", len(dlBytes), len(expectedEPUBBytes))
		}

		// Invalid UUID -> 400; missing book -> 404.
		badIDResp := doReq(t, http.DefaultClient, http.MethodGet, ts.URL+"/api/v1/koreader/books/not-a-uuid/download", nil, aliceHeaders)
		badIDResp.Body.Close()
		assertStatus(t, badIDResp, http.StatusBadRequest)

		missingBookResp := doReq(t, http.DefaultClient, http.MethodGet, ts.URL+"/api/v1/koreader/books/"+uuid.NewString()+"/download", nil, aliceHeaders)
		missingBookResp.Body.Close()
		assertStatus(t, missingBookResp, http.StatusNotFound)

		// Device-authenticated OTA plugin version manifest & file downloads.
		verResp := doReq(t, http.DefaultClient, http.MethodGet, ts.URL+"/api/v1/koreader/plugin/version", nil, aliceHeaders)
		defer verResp.Body.Close()
		assertStatus(t, verResp, http.StatusOK)

		var verOut struct {
			Version string `json:"version"`
			Files   []struct {
				Name   string `json:"name"`
				Size   int    `json:"size"`
				SHA256 string `json:"sha256"`
			} `json:"files"`
		}
		decodeJSON(t, verResp.Body, &verOut)
		if verOut.Version == "" {
			t.Fatalf("expected non-empty plugin version")
		}
		if len(verOut.Files) != 3 {
			t.Fatalf("expected 3 updatable plugin files, got %d: %+v", len(verOut.Files), verOut.Files)
		}
		wantPluginFiles := map[string]struct {
			size   int
			sha256 string
		}{}
		for _, f := range verOut.Files {
			wantPluginFiles[f.Name] = struct {
				size   int
				sha256 string
			}{size: f.Size, sha256: f.SHA256}
		}
		for _, name := range []string{"_meta.lua", "main.lua", "README.md"} {
			entry, ok := wantPluginFiles[name]
			if !ok {
				t.Fatalf("plugin version manifest missing %q: %+v", name, verOut.Files)
			}
			if entry.size <= 0 || len(entry.sha256) != 64 {
				t.Fatalf("invalid plugin manifest entry for %q: %+v", name, entry)
			}
		}

		// GET /api/v1/koreader/plugin/files/main.lua matches X-Content-SHA256 and manifest.
		mainFileResp := doReq(t, http.DefaultClient, http.MethodGet, ts.URL+"/api/v1/koreader/plugin/files/main.lua", nil, aliceHeaders)
		defer mainFileResp.Body.Close()
		assertStatus(t, mainFileResp, http.StatusOK)
		mainBytes, err := io.ReadAll(mainFileResp.Body)
		if err != nil {
			t.Fatalf("read plugin main.lua: %v", err)
		}
		mainSum := sha256.Sum256(mainBytes)
		mainSHA256 := hex.EncodeToString(mainSum[:])
		if hdrHash := mainFileResp.Header.Get("X-Content-SHA256"); hdrHash != mainSHA256 {
			t.Fatalf("X-Content-SHA256 = %q, want body SHA-256 %q", hdrHash, mainSHA256)
		}
		if manifestMain := wantPluginFiles["main.lua"]; mainSHA256 != manifestMain.sha256 || len(mainBytes) != manifestMain.size {
			t.Fatalf("main.lua (%d bytes, %q) does not match manifest (%d bytes, %q)", len(mainBytes), mainSHA256, manifestMain.size, manifestMain.sha256)
		}

		// GET /api/v1/koreader/plugin/files/config.lua must return 404.
		cfgFileResp := doReq(t, http.DefaultClient, http.MethodGet, ts.URL+"/api/v1/koreader/plugin/files/config.lua", nil, aliceHeaders)
		cfgFileResp.Body.Close()
		assertStatus(t, cfgFileResp, http.StatusNotFound)
	})

	// 11. Cover Finder search & Apply Cover from URL SSRF protection.
	t.Run("cover_finder_and_apply_cover_url", func(t *testing.T) {
		bookID := uploadedDetail.Book.ID.String()

		// POST /api/v1/books/{id}/cover/url rejects loopback SSRF targets with 400.
		ssrfTargets := []string{
			ts.URL + "/healthz",
			"http://127.0.0.1:8080/cover.jpg",
		}
		for _, target := range ssrfTargets {
			resp := doJSON(t, adminClient, http.MethodPost, ts.URL+"/api/v1/books/"+bookID+"/cover/url", map[string]any{
				"url": target,
			}, nil)
			resp.Body.Close()
			assertStatus(t, resp, http.StatusBadRequest)
		}

		// POST /api/v1/books/{unknown}/cover/url returns 404.
		missingApplyResp := doJSON(t, adminClient, http.MethodPost, ts.URL+"/api/v1/books/"+uuid.NewString()+"/cover/url", map[string]any{
			"url": "https://example.com/cover.jpg",
		}, nil)
		missingApplyResp.Body.Close()
		assertStatus(t, missingApplyResp, http.StatusNotFound)

		// GET /api/v1/books/{id}/covers/search?source=hardcover returns valid JSON {candidates: [], errors: [...]}.
		searchResp := doReq(t, adminClient, http.MethodGet, ts.URL+"/api/v1/books/"+bookID+"/covers/search?source=hardcover", nil, nil)
		defer searchResp.Body.Close()
		assertStatus(t, searchResp, http.StatusOK)

		rawBody, err := io.ReadAll(searchResp.Body)
		if err != nil {
			t.Fatalf("read cover search body: %v", err)
		}
		if !bytes.Contains(rawBody, []byte(`"candidates":[]`)) {
			t.Fatalf("expected candidates to serialize as [], got: %s", string(rawBody))
		}
		var searchOut struct {
			Candidates []map[string]any `json:"candidates"`
			Errors     []string         `json:"errors"`
		}
		if err := json.Unmarshal(rawBody, &searchOut); err != nil {
			t.Fatalf("decode cover search JSON (%s): %v", string(rawBody), err)
		}
		if searchOut.Candidates == nil || len(searchOut.Candidates) != 0 {
			t.Fatalf("expected empty candidates slice, got %+v", searchOut.Candidates)
		}
		if len(searchOut.Errors) == 0 {
			t.Fatalf("expected non-empty errors when source=hardcover without token, got %+v", searchOut)
		}

		// GET /api/v1/books/{unknown}/covers/search?source=hardcover returns 404.
		missingSearchResp := doReq(t, adminClient, http.MethodGet, ts.URL+"/api/v1/books/"+uuid.NewString()+"/covers/search?source=hardcover", nil, nil)
		missingSearchResp.Body.Close()
		assertStatus(t, missingSearchResp, http.StatusNotFound)
	})

	// 12. Migration v3 scale indexes + QoL endpoints (sync events, bulk book actions, series missing).
	t.Run("scale_indexes_and_qol_endpoints", func(t *testing.T) {
		bookID := uploadedDetail.Book.ID

		// Verify key v3 scale indexes exist in pg_indexes.
		for _, idxName := range []string{
			"idx_books_created_at_id",
			"idx_books_sort_title_id",
			"idx_books_authors_sort_title",
			"idx_books_unmatched_created",
			"idx_reading_progress_user_status",
			"idx_shelf_books_book_id",
			"idx_progress_events_user_created",
		} {
			var count int
			if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM pg_indexes WHERE schemaname = 'public' AND indexname = $1`, idxName).Scan(&count); err != nil {
				t.Fatalf("check index %s: %v", idxName, err)
			}
			if count != 1 {
				t.Fatalf("expected index %s to exist after migration v3, got count=%d", idxName, count)
			}
		}

		// A. GET /api/v1/sync/events returns Alice's progress events and isolates Bob's.
		type syncEvent struct {
			ID              int64      `json:"id"`
			BookID          *uuid.UUID `json:"book_id"`
			BookTitle       string     `json:"book_title"`
			DocumentHash    string     `json:"document_hash"`
			Device          string     `json:"device"`
			DeviceID        string     `json:"device_id"`
			Percentage      float64    `json:"percentage"`
			ProgressLocator string     `json:"progress_locator"`
			Accepted        bool       `json:"accepted"`
			RejectReason    string     `json:"reject_reason"`
			CreatedAt       time.Time  `json:"created_at"`
		}
		type syncEventsOut struct {
			Events []syncEvent `json:"events"`
		}

		allEvResp := doReq(t, adminClient, http.MethodGet, ts.URL+"/api/v1/sync/events?limit=10", nil, nil)
		defer allEvResp.Body.Close()
		assertStatus(t, allEvResp, http.StatusOK)
		var aliceAll syncEventsOut
		decodeJSON(t, allEvResp.Body, &aliceAll)
		if len(aliceAll.Events) == 0 {
			t.Fatalf("expected non-empty sync events for alice")
		}
		if len(aliceAll.Events) > 10 {
			t.Fatalf("expected at most 10 events, got %d", len(aliceAll.Events))
		}

		bookEvResp := doReq(t, adminClient, http.MethodGet, ts.URL+"/api/v1/sync/events?book_id="+bookID.String(), nil, nil)
		defer bookEvResp.Body.Close()
		assertStatus(t, bookEvResp, http.StatusOK)
		var aliceBook syncEventsOut
		decodeJSON(t, bookEvResp.Body, &aliceBook)
		if len(aliceBook.Events) == 0 {
			t.Fatalf("expected sync events for alice filtered by book_id %s", bookID)
		}
		for _, ev := range aliceBook.Events {
			if ev.BookID == nil || *ev.BookID != bookID {
				t.Fatalf("expected every event book_id=%s, got %+v", bookID, ev)
			}
			if ev.BookTitle != uploadedDetail.Book.Title {
				t.Fatalf("expected book_title %q, got %q", uploadedDetail.Book.Title, ev.BookTitle)
			}
		}

		// Bob has no progress events -> must return 0 events and serialize as [].
		bobEvResp := doReq(t, spouseClient, http.MethodGet, ts.URL+"/api/v1/sync/events", nil, nil)
		defer bobEvResp.Body.Close()
		assertStatus(t, bobEvResp, http.StatusOK)
		bobRaw, err := io.ReadAll(bobEvResp.Body)
		if err != nil {
			t.Fatalf("read bob sync events: %v", err)
		}
		if !bytes.Contains(bobRaw, []byte(`"events":[]`)) {
			t.Fatalf("expected bob sync events to serialize as [], got: %s", string(bobRaw))
		}

		// Invalid book_id -> 400.
		badEvResp := doReq(t, adminClient, http.MethodGet, ts.URL+"/api/v1/sync/events?book_id=not-a-uuid", nil, nil)
		badEvResp.Body.Close()
		assertStatus(t, badEvResp, http.StatusBadRequest)

		// B. POST /api/v1/books/bulk: add_to_shelf, remove_from_shelf, set_status, and validation.
		createBulkShelf := doJSON(t, adminClient, http.MethodPost, ts.URL+"/api/v1/shelves", map[string]any{
			"name":      "Bulk Test Shelf",
			"is_shared": false,
		}, nil)
		defer createBulkShelf.Body.Close()
		assertStatus(t, createBulkShelf, http.StatusCreated)
		var bulkShelf model.Shelf
		decodeJSON(t, createBulkShelf.Body, &bulkShelf)

		// Invalid bulk requests return 400.
		for _, payload := range []map[string]any{
			{"book_ids": []string{}, "action": "delete"},
			{"book_ids": []string{"bad-uuid"}, "action": "delete"},
			{"book_ids": []string{bookID.String()}, "action": "unknown"},
			{"book_ids": []string{bookID.String()}, "action": "add_to_shelf"},
			{"book_ids": []string{bookID.String()}, "action": "set_status", "status": "bogus"},
		} {
			badBulk := doJSON(t, adminClient, http.MethodPost, ts.URL+"/api/v1/books/bulk", payload, nil)
			badBulk.Body.Close()
			assertStatus(t, badBulk, http.StatusBadRequest)
		}

		// Bob cannot bulk-add to Alice's private shelf -> 404.
		bobBulkShelf := doJSON(t, spouseClient, http.MethodPost, ts.URL+"/api/v1/books/bulk", map[string]any{
			"book_ids": []string{bookID.String()},
			"action":   "add_to_shelf",
			"shelf_id": bulkShelf.ID.String(),
		}, nil)
		bobBulkShelf.Body.Close()
		assertStatus(t, bobBulkShelf, http.StatusNotFound)

		// Alice bulk-adds book (with duplicate ID in payload) -> affected=1.
		addBulkResp := doJSON(t, adminClient, http.MethodPost, ts.URL+"/api/v1/books/bulk", map[string]any{
			"book_ids": []string{bookID.String(), bookID.String()},
			"action":   "add_to_shelf",
			"shelf_id": bulkShelf.ID.String(),
		}, nil)
		defer addBulkResp.Body.Close()
		assertStatus(t, addBulkResp, http.StatusOK)
		var addBulkOut struct {
			Affected int `json:"affected"`
		}
		decodeJSON(t, addBulkResp.Body, &addBulkOut)
		if addBulkOut.Affected != 1 {
			t.Fatalf("expected bulk add_to_shelf affected=1, got %d", addBulkOut.Affected)
		}

		// Verify book appears on bulkShelf.
		shelfBooksResp := doReq(t, adminClient, http.MethodGet, ts.URL+"/api/v1/books?shelf_id="+bulkShelf.ID.String(), nil, nil)
		defer shelfBooksResp.Body.Close()
		assertStatus(t, shelfBooksResp, http.StatusOK)
		var shelfBooksOut struct {
			Total int `json:"total"`
		}
		decodeJSON(t, shelfBooksResp.Body, &shelfBooksOut)
		if shelfBooksOut.Total != 1 {
			t.Fatalf("expected 1 book on bulk shelf after add_to_shelf, got %d", shelfBooksOut.Total)
		}

		// Bulk remove_from_shelf -> affected=1 and shelf is empty again.
		remBulkResp := doJSON(t, adminClient, http.MethodPost, ts.URL+"/api/v1/books/bulk", map[string]any{
			"book_ids": []string{bookID.String()},
			"action":   "remove_from_shelf",
			"shelf_id": bulkShelf.ID.String(),
		}, nil)
		defer remBulkResp.Body.Close()
		assertStatus(t, remBulkResp, http.StatusOK)
		var remBulkOut struct {
			Affected int `json:"affected"`
		}
		decodeJSON(t, remBulkResp.Body, &remBulkOut)
		if remBulkOut.Affected != 1 {
			t.Fatalf("expected bulk remove_from_shelf affected=1, got %d", remBulkOut.Affected)
		}

		shelfBooksAfter := doReq(t, adminClient, http.MethodGet, ts.URL+"/api/v1/books?shelf_id="+bulkShelf.ID.String(), nil, nil)
		defer shelfBooksAfter.Body.Close()
		assertStatus(t, shelfBooksAfter, http.StatusOK)
		var shelfBooksAfterOut struct {
			Total int `json:"total"`
		}
		decodeJSON(t, shelfBooksAfter.Body, &shelfBooksAfterOut)
		if shelfBooksAfterOut.Total != 0 {
			t.Fatalf("expected 0 books on bulk shelf after remove_from_shelf, got %d", shelfBooksAfterOut.Total)
		}

		// Bulk set_status: reading (preserves existing 0.65 percentage), then finished (1.0), then unread (0.0).
		setReadingResp := doJSON(t, adminClient, http.MethodPost, ts.URL+"/api/v1/books/bulk", map[string]any{
			"book_ids": []string{bookID.String()},
			"action":   "set_status",
			"status":   "reading",
		}, nil)
		defer setReadingResp.Body.Close()
		assertStatus(t, setReadingResp, http.StatusOK)
		var setReadingOut struct {
			Affected int `json:"affected"`
		}
		decodeJSON(t, setReadingResp.Body, &setReadingOut)
		if setReadingOut.Affected != 1 {
			t.Fatalf("expected bulk set_status(reading) affected=1, got %d", setReadingOut.Affected)
		}
		rpAfterReading, err := libSvc.GetReadingProgress(ctx, adminMe.User.ID, bookID)
		if err != nil || rpAfterReading == nil {
			t.Fatalf("GetReadingProgress after bulk reading failed: %v", err)
		}
		if rpAfterReading.Status != model.ProgressStatusReading || math.Abs(rpAfterReading.Percentage-0.65) > 1e-6 || rpAfterReading.FinishedAt != nil {
			t.Fatalf("expected bulk reading to preserve 0.65 and clear finished_at, got %+v", rpAfterReading)
		}

		setFinishedResp := doJSON(t, adminClient, http.MethodPost, ts.URL+"/api/v1/books/bulk", map[string]any{
			"book_ids": []string{bookID.String()},
			"action":   "set_status",
			"status":   "finished",
		}, nil)
		defer setFinishedResp.Body.Close()
		assertStatus(t, setFinishedResp, http.StatusOK)
		rpAfterFinished, err := libSvc.GetReadingProgress(ctx, adminMe.User.ID, bookID)
		if err != nil || rpAfterFinished == nil {
			t.Fatalf("GetReadingProgress after bulk finished failed: %v", err)
		}
		if rpAfterFinished.Status != model.ProgressStatusFinished || math.Abs(rpAfterFinished.Percentage-1.0) > 1e-6 || rpAfterFinished.FinishedAt == nil {
			t.Fatalf("expected bulk finished to set 1.0 and finished_at, got %+v", rpAfterFinished)
		}

		setUnreadResp := doJSON(t, adminClient, http.MethodPost, ts.URL+"/api/v1/books/bulk", map[string]any{
			"book_ids": []string{bookID.String()},
			"action":   "set_status",
			"status":   "unread",
		}, nil)
		defer setUnreadResp.Body.Close()
		assertStatus(t, setUnreadResp, http.StatusOK)
		rpAfterUnread, err := libSvc.GetReadingProgress(ctx, adminMe.User.ID, bookID)
		if err != nil || rpAfterUnread == nil {
			t.Fatalf("GetReadingProgress after bulk unread failed: %v", err)
		}
		if rpAfterUnread.Status != model.ProgressStatusUnread || rpAfterUnread.Percentage != 0 || rpAfterUnread.FinishedAt != nil {
			t.Fatalf("expected bulk unread to set 0 and clear finished_at, got %+v", rpAfterUnread)
		}

		// C. GET /api/v1/series/missing returns 400 when name is blank or Hardcover token is missing.
		blankSeriesResp := doReq(t, adminClient, http.MethodGet, ts.URL+"/api/v1/series/missing?name=", nil, nil)
		blankSeriesResp.Body.Close()
		assertStatus(t, blankSeriesResp, http.StatusBadRequest)

		noTokenSeriesResp := doReq(t, adminClient, http.MethodGet, ts.URL+"/api/v1/series/missing?name="+url.QueryEscape("First Law World"), nil, nil)
		noTokenSeriesResp.Body.Close()
		assertStatus(t, noTokenSeriesResp, http.StatusBadRequest)
	})

	t.Run("patch_nullable_metadata", func(t *testing.T) {
		endpoint := ts.URL + "/api/v1/books/" + uploadedDetail.Book.ID.String()
		patch := func(fields map[string]any) model.Book {
			t.Helper()
			resp := doJSON(t, adminClient, http.MethodPatch, endpoint, fields, nil)
			defer resp.Body.Close()
			assertStatus(t, resp, http.StatusOK)
			var detail model.BookDetail
			decodeJSON(t, resp.Body, &detail)
			return detail.Book
		}

		patch(map[string]any{
			"hardcover_id": 42, "hardcover_edition_id": 43,
			"series_name": "Cycle", "series_index": 1.5,
			"isbn13": "9781234567890", "published_year": 2001, "page_count": 300,
		})
		book := patch(map[string]any{"description": "Only change the description"})
		if book.HardcoverID == nil || *book.HardcoverID != 42 ||
			book.HardcoverEditionID == nil || *book.HardcoverEditionID != 43 ||
			book.SeriesIndex == nil || *book.SeriesIndex != 1.5 ||
			book.ISBN13 == nil || *book.ISBN13 != "9781234567890" ||
			book.PublishedYear == nil || *book.PublishedYear != 2001 ||
			book.PageCount == nil || *book.PageCount != 300 {
			t.Fatalf("omitted metadata not preserved: %+v", book)
		}

		book = patch(map[string]any{"hardcover_edition_id": nil})
		if book.HardcoverEditionID != nil || book.HardcoverID == nil {
			t.Error("clearing the edition should retain only the Hardcover book link")
		}
		patch(map[string]any{"hardcover_edition_id": 44})
		book = patch(map[string]any{
			"locked_fields": []string{"title"}, "hardcover_id": nil,
			"series_index": nil, "isbn13": nil, "published_year": nil, "page_count": nil,
		})
		if book.HardcoverID != nil || book.HardcoverEditionID != nil {
			t.Error("unlinking Hardcover should clear both IDs")
		}
		if book.SeriesIndex != nil || book.SeriesName == nil || *book.SeriesName != "Cycle" {
			t.Error("clearing the index should retain only the series name")
		}
		if book.ISBN13 != nil || book.PublishedYear != nil || book.PageCount != nil {
			t.Error("explicit null should clear ISBN, year and page count even alongside lock changes")
		}
	})
}

// --- Database isolation helper ---

func createIsolatedDatabase(t *testing.T, ctx context.Context, adminDBURL string) (string, string) {
	t.Helper()

	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatalf("generate random db suffix: %v", err)
	}
	dbName := "spine_int_" + hex.EncodeToString(suffix[:])

	adminConn, err := pgx.Connect(ctx, adminDBURL)
	if err != nil {
		t.Fatalf("connect to TEST_POSTGRES_URL: %v", err)
	}
	if _, err := adminConn.Exec(ctx, fmt.Sprintf("CREATE DATABASE %s", pgx.Identifier{dbName}.Sanitize())); err != nil {
		_ = adminConn.Close(ctx)
		t.Fatalf("create isolated test database %q: %v", dbName, err)
	}
	if err := adminConn.Close(ctx); err != nil {
		t.Fatalf("close admin pgx connection: %v", err)
	}

	t.Cleanup(func() {
		dropCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		conn, err := pgx.Connect(dropCtx, adminDBURL)
		if err != nil {
			t.Logf("cleanup reconnect to TEST_POSTGRES_URL failed: %v", err)
			return
		}
		defer conn.Close(dropCtx)

		_, _ = conn.Exec(dropCtx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, dbName)
		if _, err := conn.Exec(dropCtx, fmt.Sprintf("DROP DATABASE IF EXISTS %s", pgx.Identifier{dbName}.Sanitize())); err != nil {
			t.Logf("cleanup drop database %q failed: %v", dbName, err)
		}
	})

	parsed, err := url.Parse(adminDBURL)
	if err != nil {
		t.Fatalf("parse TEST_POSTGRES_URL: %v", err)
	}
	parsed.Path = "/" + dbName
	return parsed.String(), dbName
}

// --- HTTP test helpers ---

func newCookieClient(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("create cookie jar: %v", err)
	}
	return &http.Client{
		Jar:     jar,
		Timeout: 30 * time.Second,
	}
}

func doReq(t *testing.T, client *http.Client, method, targetURL string, body io.Reader, headers map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, targetURL, body)
	if err != nil {
		t.Fatalf("create %s %s request: %v", method, targetURL, err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("execute %s %s: %v", method, targetURL, err)
	}
	return resp
}

func doJSON(t *testing.T, client *http.Client, method, targetURL string, payload any, headers map[string]string) *http.Response {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal json for %s %s: %v", method, targetURL, err)
	}
	merged := map[string]string{"Content-Type": "application/json"}
	for k, v := range headers {
		merged[k] = v
	}
	return doReq(t, client, method, targetURL, bytes.NewReader(raw), merged)
}

func uploadEPUB(t *testing.T, client *http.Client, targetURL, filePath, filename string) *http.Response {
	t.Helper()
	data, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("read epub %q: %v", filePath, err)
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatalf("create multipart form file: %v", err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatalf("write multipart epub bytes: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart writer: %v", err)
	}
	return doReq(t, client, http.MethodPost, targetURL, &body, map[string]string{
		"Content-Type": mw.FormDataContentType(),
	})
}

func assertStatus(t *testing.T, resp *http.Response, want int) {
	t.Helper()
	if resp.StatusCode != want {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("unexpected HTTP status for %s %s: got %d, want %d; body=%s",
			resp.Request.Method, resp.Request.URL.String(), resp.StatusCode, want, string(body))
	}
}

func decodeJSON(t *testing.T, r io.Reader, dst any) {
	t.Helper()
	raw, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read JSON response body: %v", err)
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		t.Fatalf("decode JSON response (%s): %v", string(raw), err)
	}
}

// --- OPDS / Atom helpers ---

type atomFeed struct {
	XMLName xml.Name    `xml:"feed"`
	ID      string      `xml:"id"`
	Title   string      `xml:"title"`
	Entries []atomEntry `xml:"entry"`
}

type atomEntry struct {
	ID    string     `xml:"id"`
	Title string     `xml:"title"`
	Links []atomLink `xml:"link"`
}

type atomLink struct {
	Rel  string `xml:"rel,attr"`
	Href string `xml:"href,attr"`
	Type string `xml:"type,attr"`
}

func fetchAtomFeed(t *testing.T, client *http.Client, feedURL string) atomFeed {
	t.Helper()
	resp := doReq(t, client, http.MethodGet, feedURL, nil, nil)
	defer resp.Body.Close()
	assertStatus(t, resp, http.StatusOK)

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read OPDS feed %q: %v", feedURL, err)
	}
	var feed atomFeed
	if err := xml.Unmarshal(raw, &feed); err != nil {
		t.Fatalf("parse Atom XML from %q: %v\nbody:\n%s", feedURL, err, string(raw))
	}
	return feed
}

func findAcquisitionHref(t *testing.T, feed atomFeed, wantTitle string) string {
	t.Helper()
	for _, entry := range feed.Entries {
		if entry.Title != wantTitle {
			continue
		}
		for _, link := range entry.Links {
			if link.Rel == "http://opds-spec.org/acquisition" && link.Type == "application/epub+zip" && link.Href != "" {
				return link.Href
			}
		}
	}
	t.Fatalf("book %q with EPUB acquisition link not found in OPDS feed %q (%d entries)", wantTitle, feed.Title, len(feed.Entries))
	return ""
}

func downloadEPUB(t *testing.T, client *http.Client, downloadURL string) []byte {
	t.Helper()
	resp := doReq(t, client, http.MethodGet, downloadURL, nil, nil)
	defer resp.Body.Close()
	assertStatus(t, resp, http.StatusOK)

	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "application/epub+zip") {
		t.Fatalf("expected Content-Type application/epub+zip from %q, got %q", downloadURL, ct)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read EPUB download %q: %v", downloadURL, err)
	}
	if len(data) == 0 {
		t.Fatalf("empty EPUB download from %q", downloadURL)
	}
	return data
}

func extractXHTMLEntries(t *testing.T, epubBytes []byte) map[string][]byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(epubBytes), int64(len(epubBytes)))
	if err != nil {
		t.Fatalf("open downloaded EPUB as zip: %v", err)
	}
	out := make(map[string][]byte)
	for _, f := range zr.File {
		if !strings.HasSuffix(strings.ToLower(f.Name), ".xhtml") {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open zip entry %q: %v", f.Name, err)
		}
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatalf("read zip entry %q: %v", f.Name, err)
		}
		out[f.Name] = data
	}
	return out
}

// --- Synthetic EPUB builder ---

func buildSyntheticEPUB(t *testing.T, outPath, title, author string, coverPNG []byte, chapters map[string][]byte) {
	t.Helper()

	f, err := os.Create(outPath)
	if err != nil {
		t.Fatalf("create synthetic epub %q: %v", outPath, err)
	}
	defer f.Close()

	zw := zip.NewWriter(f)

	// 1. Stored mimetype entry (must be first per EPUB spec).
	mh := &zip.FileHeader{Name: "mimetype", Method: zip.Store}
	mw, err := zw.CreateHeader(mh)
	if err != nil {
		t.Fatalf("create mimetype entry: %v", err)
	}
	if _, err := mw.Write([]byte("application/epub+zip")); err != nil {
		t.Fatalf("write mimetype: %v", err)
	}

	// 2. META-INF/container.xml.
	writeZipEntry(t, zw, "META-INF/container.xml", []byte(`<?xml version="1.0" encoding="UTF-8"?>
<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles>
    <rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/>
  </rootfiles>
</container>`))

	// 3. OEBPS/content.opf with deterministic chapter order.
	chapterNames := []string{"text/ch1.xhtml", "text/ch2.xhtml"}
	var manifestBuf, spineBuf strings.Builder
	manifestBuf.WriteString(`    <item id="cover-img" href="images/cover.png" media-type="image/png" properties="cover-image"/>` + "\n")
	for i, name := range chapterNames {
		if _, ok := chapters[name]; !ok {
			t.Fatalf("missing chapter %q", name)
		}
		id := fmt.Sprintf("ch%d", i+1)
		manifestBuf.WriteString(fmt.Sprintf(`    <item id="%s" href="%s" media-type="application/xhtml+xml"/>`+"\n", id, name))
		spineBuf.WriteString(fmt.Sprintf(`    <itemref idref="%s"/>`+"\n", id))
	}

	opf := fmt.Sprintf(`<?xml version="1.0" encoding="utf-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="bookid">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    <dc:identifier id="bookid">urn:isbn:9780441478125</dc:identifier>
    <dc:title>%s</dc:title>
    <dc:creator>%s</dc:creator>
    <dc:description>Synthetic EPUB for Spine PostgreSQL 18 integration testing.</dc:description>
    <dc:language>en</dc:language>
    <meta name="cover" content="cover-img"/>
  </metadata>
  <manifest>
%s  </manifest>
  <spine>
%s  </spine>
</package>`, title, author, manifestBuf.String(), spineBuf.String())
	writeZipEntry(t, zw, "OEBPS/content.opf", []byte(opf))

	// 4. Write large color PNG cover before chapters so PartialMD5 samples overlap image bytes.
	writeZipEntry(t, zw, "OEBPS/images/cover.png", coverPNG)

	// 5. Write XHTML chapters.
	for _, name := range chapterNames {
		writeZipEntry(t, zw, "OEBPS/"+name, chapters[name])
	}

	if err := zw.Close(); err != nil {
		t.Fatalf("close synthetic epub zip: %v", err)
	}
}

func writeZipEntry(t *testing.T, zw *zip.Writer, name string, data []byte) {
	t.Helper()
	w, err := zw.Create(name)
	if err != nil {
		t.Fatalf("create zip entry %q: %v", name, err)
	}
	if _, err := w.Write(data); err != nil {
		t.Fatalf("write zip entry %q: %v", name, err)
	}
}

func makeColorPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{
				R: uint8((x*13 + y*7 + (x ^ y)) % 256),
				G: uint8((x*5 + y*23 + (x | y)) % 256),
				B: uint8((x*17 + y*11) % 256),
				A: 255,
			})
		}
	}
	var buf bytes.Buffer
	enc := &png.Encoder{CompressionLevel: png.NoCompression}
	if err := enc.Encode(&buf, img); err != nil {
		t.Fatalf("encode %dx%d PNG: %v", w, h, err)
	}
	return buf.Bytes()
}
