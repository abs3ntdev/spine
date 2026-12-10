package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/kosync"
	"github.com/abs3ntdev/spine/internal/model"
)

func TestSanitizeKOReaderFilename(t *testing.T) {
	bookID := uuid.MustParse("0196a1b2-c3d4-7e5f-8901-23456789abcd")

	tests := []struct {
		name    string
		authors string
		title   string
		bookID  uuid.UUID
		want    string
	}{
		{
			name:    "author and title",
			authors: "Frank Herbert",
			title:   "Dune",
			bookID:  bookID,
			want:    "Frank Herbert - Dune.epub",
		},
		{
			name:    "title only without author",
			authors: "",
			title:   "Dune",
			bookID:  bookID,
			want:    "Dune.epub",
		},
		{
			name:    "strips existing epub extension case-insensitively",
			authors: "Frank Herbert",
			title:   "Dune.EPUB",
			bookID:  bookID,
			want:    "Frank Herbert - Dune.epub",
		},
		{
			name:    "strips FAT32 forbidden and control characters",
			authors: "Le/Guin\\:*?\"<>|\t\n",
			title:   "Left: Hand? Of* \"Darkness\"\x00\x7f",
			bookID:  bookID,
			want:    "Le Guin - Left Hand Of Darkness.epub",
		},
		{
			name:    "trims dots and whitespace",
			authors: "  ...  ",
			title:   "  ...Dune...  ",
			bookID:  bookID,
			want:    "Dune.epub",
		},
		{
			name:    "fallback when all characters stripped",
			authors: "///:::",
			title:   "???***",
			bookID:  bookID,
			want:    "book-0196a1b2.epub",
		},
		{
			name:    "fallback with nil uuid",
			authors: "",
			title:   "...",
			bookID:  uuid.Nil,
			want:    "book.epub",
		},
		{
			name:    "FAT32 reserved device name",
			authors: "",
			title:   "CON",
			bookID:  bookID,
			want:    "CON_.epub",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := sanitizeKOReaderFilename(tc.authors, tc.title, tc.bookID)
			if got != tc.want {
				t.Fatalf("sanitizeKOReaderFilename(%q, %q, %s) = %q, want %q", tc.authors, tc.title, tc.bookID, got, tc.want)
			}
		})
	}

	t.Run("caps length at 120 runes", func(t *testing.T) {
		longAuthor := strings.Repeat("Author ", 10)
		longTitle := strings.Repeat("VeryLongTitleWord ", 12) + "..."
		got := sanitizeKOReaderFilename(longAuthor, longTitle, bookID)
		if !strings.HasSuffix(got, ".epub") {
			t.Fatalf("expected .epub suffix, got %q", got)
		}
		if n := utf8.RuneCountInString(got); n > koReaderMaxFilenameLen {
			t.Fatalf("expected <= %d runes, got %d (%q)", koReaderMaxFilenameLen, n, got)
		}
		stem := strings.TrimSuffix(got, ".epub")
		if strings.HasSuffix(stem, ".") || strings.HasSuffix(stem, " ") {
			t.Fatalf("expected stem without trailing dot or space, got %q", stem)
		}
	})
}

func TestKOReaderLibraryRoutesUnauthorized(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	authSvc := auth.NewService(nil, nil, config.AuthConfig{}, log)
	koHandler := kosync.NewHandler(nil, authSvc, log, nil)
	srv := NewServer(ServerParams{
		Config: &config.Config{},
		Auth:   authSvc,
		KOSync: koHandler,
		Log:    log,
	})
	router := srv.Router()

	paths := []string{
		"/api/v1/koreader/shelves",
		"/api/v1/koreader/shelves/kobo",
		"/api/v1/koreader/books",
		"/api/v1/koreader/books/" + uuid.NewString() + "/download",
	}

	for _, p := range paths {
		t.Run(p, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, p, nil)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("GET %s without auth headers: got status %d, want %d (body=%s)", p, rec.Code, http.StatusUnauthorized, rec.Body.String())
			}
		})
	}
}

func TestKOReaderLibraryHandlersBadUUIDAndMissingContextUser(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := NewServer(ServerParams{
		Config: &config.Config{},
		Log:    log,
	})

	t.Run("download rejects invalid uuid", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/koreader/books/not-a-uuid/download", nil)
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("id", "not-a-uuid")
		ctx := context.WithValue(req.Context(), chi.RouteCtxKey, rctx)
		ctx = auth.ContextWithUser(ctx, &model.User{ID: uuid.New(), Username: "alice"})
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		srv.handleKOReaderDownloadBook(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("got status %d, want %d (body=%s)", rec.Code, http.StatusBadRequest, rec.Body.String())
		}
		var payload map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode error json: %v", err)
		}
		if payload["error"] == "" {
			t.Fatalf("expected non-empty error message, got %+v", payload)
		}
	})

	t.Run("handlers return 401 when user missing from context", func(t *testing.T) {
		handlers := []struct {
			name string
			fn   http.HandlerFunc
		}{
			{"list_shelves", srv.handleKOReaderListShelves},
			{"get_shelf", srv.handleKOReaderGetShelf},
			{"list_books", srv.handleKOReaderListBooks},
			{"download_book", srv.handleKOReaderDownloadBook},
		}
		for _, h := range handlers {
			t.Run(h.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/koreader/test", nil)
				rec := httptest.NewRecorder()
				h.fn(rec, req)
				if rec.Code != http.StatusUnauthorized {
					t.Fatalf("%s: got status %d, want %d", h.name, rec.Code, http.StatusUnauthorized)
				}
			})
		}
	})
}
