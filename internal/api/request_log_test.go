package api

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-chi/chi/v5"
)

func TestRequestLogger(t *testing.T) {
	const progress, feed = "/kosync/syncs/progress", "/opds/t/{token}/recent"
	const download, search = "/api/v1/koreader/books/{id}/download", "/api/v1/acquire/search"
	tests := []struct {
		name, method, route string
		device, gone        bool
		status              int
		took                time.Duration
		warn                bool
	}{
		{name: "sync", method: "PUT", route: progress, device: true, status: 200},
		{name: "rejected sync", method: "PUT", route: progress, device: true, status: 400, warn: true},
		{name: "slow sync", method: "PUT", route: progress, device: true, status: 200, took: 2 * time.Second, warn: true},
		{name: "missing record", method: "GET", route: progress, device: true, status: 404},
		{name: "server error", method: "GET", route: search, status: 502, warn: true},
		{name: "client disconnected", method: "GET", route: search, status: 500, gone: true},
		{name: "web form error", method: "POST", route: search, status: 400},
		{name: "slow web search", method: "GET", route: search, status: 200, took: time.Minute},
		{name: "slow catalog", method: "GET", route: feed, status: 200, took: 2 * time.Second, warn: true},
		{name: "long download", method: "GET", route: download, device: true, status: 200, took: time.Minute},
		{name: "failed download", method: "GET", route: download, device: true, status: 500, warn: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var logs bytes.Buffer
				s := &Server{log: slog.New(slog.NewTextHandler(&logs, nil))} // default level: info
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()

				r := chi.NewRouter()
				r.Use(s.requestLogger)
				r.MethodFunc(tc.method, tc.route, func(w http.ResponseWriter, _ *http.Request) {
					time.Sleep(tc.took)
					if tc.gone {
						cancel()
					}
					w.WriteHeader(tc.status)
				})
				path := strings.NewReplacer("{token}", "secret-token", "{id}", "1").Replace(tc.route)
				req := httptest.NewRequestWithContext(ctx, tc.method, path, nil)
				if tc.device {
					req.Header.Set("X-Auth-User", "private-reader")
				}
				r.ServeHTTP(httptest.NewRecorder(), req)

				got := logs.String()
				if warned := strings.Contains(got, "level=WARN"); warned != tc.warn {
					t.Errorf("warned = %t, want %t: %q", warned, tc.warn, got)
				}
				if tc.warn && !strings.Contains(got, "path="+tc.route) {
					t.Errorf("missing route %q: %q", tc.route, got)
				}
				if strings.Contains(got, "secret-token") || strings.Contains(got, "private-reader") {
					t.Errorf("private value logged: %q", got)
				}
			})
		})
	}
}
