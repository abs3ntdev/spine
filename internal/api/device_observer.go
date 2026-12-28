package api

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"

	"github.com/abs3ntdev/spine/internal/auth"
)

// Allow only known product tokens and version syntax, never UA comments or arbitrary build names.
var readerAgent = regexp.MustCompile(`(?i)^(SpineSync-KOReader/|CrossPoint-ESP32-|CrossPoint/|KOReader/)v?` +
	`([0-9]{1,4}\.[0-9]{1,3}(?:\.[0-9]{1,4})?(?:-(?:slim|rc|dev|nightly|beta)[0-9]{0,4})?)(?:[+\s]|-dev-|$)`)

// CrossInk v2.1.0 identifies itself on OPDS. Discard hardware suffixes and never infer it from the shared FreeInk UA.
var crossInkAgent = regexp.MustCompile(`^CrossInk-ESP32-([0-9]{1,4}\.[0-9]{1,3}\.[0-9]{1,4})` +
	`(?:-(?:sticky|x4-pro|x4-classic|picco|eego_a4))?(?:\s|$)`)

func readerSoftware(ua string) (client, version string) {
	if ink := crossInkAgent.FindStringSubmatch(ua); ink != nil {
		return "CrossInk", strings.Clone(ink[1])
	}
	match := readerAgent.FindStringSubmatch(ua)
	if match == nil {
		return "", ""
	}
	switch strings.ToLower(match[1]) {
	case "spinesync-koreader/":
		client = "Spine plugin"
	case "koreader/":
		client = "KOReader"
	default:
		client = "CrossPoint"
	}
	return client, strings.Clone(match[2])
}

func readerKey(userID uuid.UUID, id string) string {
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 128 {
		return ""
	}
	digest := sha256.Sum256([]byte(userID.String() + ":" + id))
	return hex.EncodeToString(digest[:])
}

// The request logger's chi writer counts actual bytes, including sendfile. Wrap only
// downloads, preserving the fast path rather than teeing or buffering EPUB data.
type transferWriter struct {
	middleware.WrapResponseWriter
	prepared time.Time
	failed   bool
}

func (w *transferWriter) WriteHeader(status int) {
	if w.prepared.IsZero() && status >= 200 {
		w.prepared = time.Now()
	}
	w.WrapResponseWriter.WriteHeader(status)
}

func (w *transferWriter) Write(p []byte) (int, error) {
	if w.prepared.IsZero() {
		w.WriteHeader(http.StatusOK)
	}
	n, err := w.WrapResponseWriter.Write(p)
	w.failed = w.failed || err != nil || n != len(p)
	return n, err
}

func (w *transferWriter) ReadFrom(src io.Reader) (int64, error) {
	if w.prepared.IsZero() {
		w.WriteHeader(http.StatusOK)
	}
	n, err := io.Copy(w.WrapResponseWriter, src)
	w.failed = w.failed || err != nil
	return n, err
}

func (w *transferWriter) FlushError() error {
	return http.NewResponseController(w.WrapResponseWriter).Flush()
}

func (s *Server) observeDevice(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ww, ok := w.(middleware.WrapResponseWriter)
		user := auth.UserFromContext(r.Context())
		if !ok || user == nil {
			next.ServeHTTP(w, r)
			return
		}
		var transfer *transferWriter
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/download") {
			transfer = &transferWriter{WrapResponseWriter: ww}
			w = transfer
		}
		next.ServeHTTP(w, r)
		end := time.Now()
		route := chi.RouteContext(r.Context()).RoutePattern()
		// Catalog artwork can generate dozens of parallel requests per page.
		if strings.HasSuffix(route, "/cover") || strings.HasSuffix(route, "/thumbnail") {
			return
		}
		client, version := readerSoftware(r.UserAgent())
		key := readerKey(user.ID, r.Header.Get("X-Spine-Device-ID"))
		opds := route == "/opds" || strings.HasPrefix(route, "/opds/")
		if client == "" {
			switch {
			case opds:
				client = "OPDS"
			case strings.Contains(route, "/koreader/"):
				client = "KOReader API"
			default:
				client = "KOSync"
			}
		}
		// Older progress clients identify themselves only inside the payload.
		// Their decisions (including HTTP 200 guard rejections) come from progress_events.
		progress := strings.HasSuffix(route, "/syncs/progress") || strings.HasSuffix(route, "/progress/batch")
		if key == "" {
			if progress && version == "" {
				return
			}
			key = "group:" + client
		}
		sample := deviceSample{userID: user.ID, key: key, client: client, version: version, at: end}
		success := ww.Status() >= 200 && ww.Status() < 300 && r.Context().Err() == nil
		if success && !opds && isSyncExchange(route) {
			sample.synced = &end
		}
		if transfer != nil && strings.HasSuffix(route, "/books/{id}/download") {
			sample.download = transfer.result(r, start, end)
		}
		s.recordActivity(sample)
	})
}

func isSyncExchange(route string) bool {
	return strings.Contains(route, "/koreader/sync/") || strings.HasSuffix(route, "/syncs/progress/{document}") ||
		strings.HasSuffix(route, "/progress/changes") || strings.HasSuffix(route, "/clippings/{document}") ||
		strings.HasSuffix(route, "/bookmarks/{document}")
}

func (w *transferWriter) result(r *http.Request, start, end time.Time) *epubTransfer {
	t := &epubTransfer{
		Source: "KOReader", Status: w.Status(), ResponseBytes: int64(w.BytesWritten()),
		DurationUS: end.Sub(start).Microseconds(), PreparationUS: w.prepared.Sub(start).Microseconds(),
		Interrupted: w.failed || r.Context().Err() != nil,
	}
	if strings.HasPrefix(r.URL.Path, "/opds/") {
		t.Source = "OPDS"
	}
	if id, err := uuid.Parse(chi.URLParam(r, "id")); err == nil {
		t.BookID = &id
	}
	if t.Status == http.StatusOK || t.Status == http.StatusPartialContent {
		length, err := strconv.ParseInt(w.Header().Get("Content-Length"), 10, 64)
		t.Interrupted = t.Interrupted || (err == nil && length != t.ResponseBytes)
	}
	if value := r.Header.Get("Range"); value != "" {
		t.RangeRequested = true
		// Only retain a numeric offset, not the header, validator or URL.
		if spec, ok := strings.CutPrefix(value, "bytes="); ok && !strings.Contains(spec, ",") {
			first, _, dash := strings.Cut(spec, "-")
			if offset, err := strconv.ParseInt(first, 10, 64); dash && err == nil && offset >= 0 {
				t.RangeStart = &offset
			}
		}
	}
	return t
}
