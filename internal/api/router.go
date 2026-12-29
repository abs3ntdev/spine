package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-playground/validator/v10"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/abs3ntdev/spine/internal/acquisition"
	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/hardcover"
	"github.com/abs3ntdev/spine/internal/kosync"
	"github.com/abs3ntdev/spine/internal/library"
	"github.com/abs3ntdev/spine/internal/opds"
	"github.com/abs3ntdev/spine/web"
)

// Server wires all HTTP routes (API, KOSync, OPDS, and embedded SPA).
type Server struct {
	cfg       *config.Config
	pool      *pgxpool.Pool
	auth      *auth.Service
	library   *library.Service
	hardcover *hardcover.Client
	prowlarr  *acquisition.ProwlarrClient
	qbit      *acquisition.QBitClient
	river     *river.Client[pgx.Tx]
	kosync    *kosync.Handler
	opds      *opds.Handler
	validate  *validator.Validate
	log       *slog.Logger
	activity  activityQueue

	// Unexported test hooks; zero values use production defaults.
	openLibraryBaseURL string
	openLibraryClient  *http.Client
	coverFetchFn       func(ctx context.Context, rawURL string) ([]byte, string, error)
}

type ServerParams struct {
	Config    *config.Config
	Pool      *pgxpool.Pool
	Auth      *auth.Service
	Library   *library.Service
	Hardcover *hardcover.Client
	Prowlarr  *acquisition.ProwlarrClient
	QBit      *acquisition.QBitClient
	River     *river.Client[pgx.Tx]
	KOSync    *kosync.Handler
	OPDS      *opds.Handler
	Log       *slog.Logger
}

func NewServer(p ServerParams) *Server {
	log := p.Log
	if log == nil {
		log = slog.Default()
	}
	return &Server{
		cfg:       p.Config,
		pool:      p.Pool,
		auth:      p.Auth,
		library:   p.Library,
		hardcover: p.Hardcover,
		prowlarr:  p.Prowlarr,
		qbit:      p.QBit,
		river:     p.River,
		kosync:    p.KOSync,
		opds:      p.OPDS,
		validate:  validator.New(validator.WithRequiredStructEnabled()),
		log:       log.With("component", "api"),
	}
}

func (s *Server) Router() chi.Router {
	r := chi.NewRouter()
	r.Use(middleware.RealIP)
	r.Use(middleware.Recoverer)
	r.Use(s.requestLogger)

	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	if s.kosync != nil {
		s.kosync.MountRoot(r)
		r.Mount("/kosync", s.kosync.Routes())
		r.Mount("/crosspoint", s.kosync.Routes())
	}
	if s.opds != nil {
		r.Mount("/opds", s.opds.Routes())
	}

	r.Route("/api/v1", func(r chi.Router) {
		// CrossPoint Sync v2 & KOReader plugin device-authenticated endpoints
		if s.kosync != nil {
			s.kosync.MountAPIV1(r)
			r.Group(func(r chi.Router) {
				r.Use(s.kosync.RequireAuth)
				r.Get("/koreader/shelves", s.handleKOReaderListShelves)
				r.Get("/koreader/shelves/{slug}", s.handleKOReaderGetShelf)
				r.Get("/koreader/books", s.handleKOReaderListBooks)
				r.Get("/koreader/books/{id}/download", s.handleKOReaderDownloadBook)
				r.Get("/koreader/plugin/version", s.handleKOReaderPluginVersion)
				r.Get("/koreader/plugin/files/{name}", s.handleKOReaderPluginFile)
			})
		}

		// Auth endpoints
		r.With(s.auth.OptionalUser).Get("/auth/status", s.handleAuthStatus)
		r.Post("/auth/setup", s.handleAuthSetup)
		r.Post("/auth/login", s.handleAuthLogin)
		r.Post("/auth/logout", s.handleAuthLogout)

		// Authenticated endpoints
		r.Group(func(r chi.Router) {
			r.Use(s.auth.RequireUser)

			// Me
			r.Get("/me", s.handleGetMe)
			r.Patch("/me", s.handleUpdateMe)
			r.Post("/me/opds-token/rotate", s.handleRotateOPDSToken)
			r.Get("/me/hardcover/status", s.handleHardcoverStatus)
			r.Post("/me/hardcover/import-status", s.handleHardcoverImportStatus)
			r.Get("/me/koplugin.zip", s.handleDownloadKOPlugin)
			r.Post("/me/koplugin.zip", s.handleDownloadKOPlugin)

			// Reading Log & Sync Events
			r.Get("/reading-log", s.handleGetReadingLog)
			r.Get("/sync/events", s.handleListSyncEvents)
			r.Get("/sync/activity", s.handleDeviceActivity)

			// Admin
			r.Route("/admin", func(r chi.Router) {
				r.Use(s.auth.RequireAdmin)
				r.Get("/users", s.handleAdminListUsers)
				r.Post("/users", s.handleAdminCreateUser)
				r.Delete("/users/{id}", s.handleAdminDeleteUser)
				r.Get("/health", s.handleAdminHealth)
				r.Get("/jobs", s.handleAdminListJobs)
				r.Post("/jobs/{id}/retry", s.handleAdminRetryJob)
			})

			// Books
			r.Get("/books", s.handleListBooks)
			r.Post("/books/upload", s.handleUploadBook)
			r.Post("/books/bulk", s.handleBulkBooks)
			r.Get("/books/{id}", s.handleGetBook)
			r.Patch("/books/{id}", s.handleUpdateBook)
			r.Delete("/books/{id}", s.handleDeleteBook)
			r.Get("/books/{id}/cover", s.handleGetBookCover)
			r.Post("/books/{id}/cover", s.handleUploadBookCover)
			r.Post("/books/{id}/cover/url", s.handleApplyBookCoverURL)
			r.Get("/books/{id}/covers/search", s.handleSearchBookCovers)
			r.Get("/books/{id}/download", s.handleDownloadBook)
			r.Post("/books/{id}/replace", s.handleReplaceBookEPUB)
			r.Post("/books/{id}/progress", s.handleUpdateBookProgress)
			r.Get("/books/{id}/progress/events", s.handleListBookProgressEvents)
			r.Get("/books/{id}/annotations", s.handleListBookAnnotations)
			r.Patch("/books/{id}/annotations/{annId}", s.handleUpdateBookAnnotation)
			r.Delete("/books/{id}/annotations/{annId}", s.handleDeleteBookAnnotation)
			r.Get("/books/{id}/bookmarks", s.handleListBookBookmarks)
			r.Delete("/books/{id}/bookmarks/{bmId}", s.handleDeleteBookBookmark)
			r.Get("/books/{id}/sessions", s.handleListBookSessions)

			// Unlinked KOSync Progress
			r.Get("/kosync/unlinked", s.handleListUnlinkedKOSync)
			r.Post("/kosync/unlinked/{hash}/link", s.handleLinkUnlinkedKOSync)
			r.Delete("/kosync/unlinked/{hash}", s.handleDeleteUnlinkedKOSync)

			// Series & Library Scan
			r.Get("/series", s.handleListSeries)
			r.Get("/series/missing", s.handleGetSeriesMissing)
			r.With(s.auth.RequireAdmin).Get("/series/refresh-candidates", s.handleSeriesRefreshCandidates)
			r.Post("/library/scan", s.handleLibraryScan)
			r.Post("/library/scan/import", s.handleLibraryScanImport)

			// Shelves
			r.Get("/shelves", s.handleListShelves)
			r.Post("/shelves", s.handleCreateShelf)
			r.Patch("/shelves/{id}", s.handleUpdateShelf)
			r.Delete("/shelves/{id}", s.handleDeleteShelf)
			r.Put("/shelves/{id}/books/{bookId}", s.handleAddBookToShelf)
			r.Delete("/shelves/{id}/books/{bookId}", s.handleRemoveBookFromShelf)

			// Hardcover
			r.Get("/hardcover/search", s.handleHardcoverSearch)
			r.Get("/hardcover/books/{id}", s.handleHardcoverGetBook)
			r.Get("/hardcover/wtr", s.handleHardcoverWTR)

			// Acquire
			r.Get("/acquire/status", s.handleAcquireStatus)
			r.Get("/acquire/search", s.handleAcquireSearch)
			r.Post("/acquire/download", s.handleAcquireDownload)
			r.Get("/acquire/downloads", s.handleAcquireListDownloads)
			r.Post("/acquire/downloads/{id}/import", s.handleAcquireImportDownload)
			r.Delete("/acquire/downloads/{id}", s.handleAcquireDeleteDownload)
		})
	})

	// Embedded SPA fallback
	r.NotFound(s.spaHandler())

	return r
}

const slowDeviceRequest = 2 * time.Second

// requestLogLevel surfaces requests worth investigating at the default log level.
// Web requests can wait on Hardcover or Prowlarr, and downloads on the reader's
// Wi-Fi, so only other device requests count as slow.
func requestLogLevel(r *http.Request, route string, status int, took time.Duration) slog.Level {
	sync := r.Header.Get("X-Auth-User") != ""
	device := sync || strings.HasPrefix(route, "/opds")
	write := r.Method != http.MethodGet && r.Method != http.MethodHead
	switch {
	case status >= http.StatusInternalServerError && r.Context().Err() == nil, // not a client disconnect
		sync && write && status >= http.StatusBadRequest && status < http.StatusInternalServerError,
		device && took >= slowDeviceRequest && !strings.HasSuffix(route, "/download"):
		return slog.LevelWarn
	}
	return slog.LevelDebug
}

func (s *Server) requestLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
		catalog := r.URL.Path == "/opds" || strings.HasPrefix(r.URL.Path, "/opds/")
		if s.pool != nil && (catalog || r.Header.Get("X-Auth-User") != "") {
			r = r.WithContext(auth.WithDeviceMiddleware(r.Context(), s.observeDevice))
		}
		next.ServeHTTP(ww, r)
		status := ww.Status()
		if status == 0 {
			status = http.StatusOK
		}
		// Log the route pattern: raw OPDS paths contain access tokens.
		route, took := chi.RouteContext(r.Context()).RoutePattern(), time.Since(start)
		s.log.Log(r.Context(), requestLogLevel(r, route, status, took), "http request",
			"method", r.Method,
			"path", route,
			"status", status,
			"duration_ms", took.Milliseconds(),
		)
	})
}

func (s *Server) spaHandler() http.HandlerFunc {
	distFS, err := fs.Sub(web.DistFS, "dist")
	if err != nil {
		s.log.Warn("embedded web dist fs unavailable", "error", err)
		return func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "web UI not built", http.StatusNotFound)
		}
	}
	fileServer := http.FileServer(http.FS(distFS))

	return func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") ||
			strings.HasPrefix(r.URL.Path, "/kosync/") ||
			strings.HasPrefix(r.URL.Path, "/crosspoint/") ||
			strings.HasPrefix(r.URL.Path, "/opds/") {
			writeError(w, http.StatusNotFound, "not found")
			return
		}

		cleanPath := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if cleanPath != "" {
			if f, err := distFS.Open(cleanPath); err == nil {
				stat, statErr := f.Stat()
				_ = f.Close()
				if statErr == nil && !stat.IsDir() {
					if strings.HasPrefix(cleanPath, "assets/") {
						w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
					}
					fileServer.ServeHTTP(w, r)
					return
				}
			}
		}

		// SPA fallback to index.html
		indexFile, err := distFS.Open("index.html")
		if err != nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		defer indexFile.Close()
		data, err := io.ReadAll(indexFile)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	}
}

func (s *Server) baseURL(r *http.Request) string {
	if s.cfg != nil && strings.TrimSpace(s.cfg.PublicBaseURL) != "" {
		return strings.TrimRight(strings.TrimSpace(s.cfg.PublicBaseURL), "/")
	}
	scheme := "http"
	if proto := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); proto != "" {
		if first, _, ok := strings.Cut(proto, ","); ok {
			scheme = strings.TrimSpace(first)
		} else {
			scheme = proto
		}
	} else if r.TLS != nil {
		scheme = "https"
	}
	host := strings.TrimSpace(r.Header.Get("X-Forwarded-Host"))
	if host != "" {
		if first, _, ok := strings.Cut(host, ","); ok {
			host = strings.TrimSpace(first)
		}
	}
	if host == "" {
		host = r.Host
	}
	return fmt.Sprintf("%s://%s", scheme, host)
}

func (s *Server) decodeAndValidate(w http.ResponseWriter, r *http.Request, dst any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20))
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "request body is required")
			return false
		}
		writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid JSON: %v", err))
		return false
	}
	if err := s.validate.Struct(dst); err != nil {
		writeError(w, http.StatusBadRequest, formatValidationError(err))
		return false
	}
	return true
}

func formatValidationError(err error) string {
	var ve validator.ValidationErrors
	if errors.As(err, &ve) && len(ve) > 0 {
		fe := ve[0]
		return fmt.Sprintf("invalid field %s (%s)", fe.Field(), fe.Tag())
	}
	return err.Error()
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
