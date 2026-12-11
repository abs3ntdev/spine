package kosync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nullism/bqb"

	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/db"
	"github.com/abs3ntdev/spine/internal/epub"
	"github.com/abs3ntdev/spine/internal/library"
	"github.com/abs3ntdev/spine/internal/model"
)

// ProgressHook is called after an accepted reading progress update for a cataloged book.
type ProgressHook func(ctx context.Context, user *model.User, bookID uuid.UUID, percentage float64)

type Handler struct {
	pool              *pgxpool.Pool
	auth              *auth.Service
	log               *slog.Logger
	onProgressUpdated ProgressHook
	domCache          *epub.DOMCache
}

func NewHandler(
	pool *pgxpool.Pool,
	authSvc *auth.Service,
	log *slog.Logger,
	onProgressUpdated ProgressHook,
	domCaches ...*epub.DOMCache,
) *Handler {
	if log == nil {
		log = slog.Default()
	}
	var cache *epub.DOMCache
	for _, c := range domCaches {
		if c != nil {
			cache = c
			break
		}
	}
	if cache == nil {
		cache = epub.NewDOMCache(32)
	}
	return &Handler{
		pool:              pool,
		auth:              authSvc,
		log:               log.With("component", "kosync"),
		onProgressUpdated: onProgressUpdated,
		domCache:          cache,
	}
}

// Routes returns a standalone chi.Router for /kosync and /crosspoint mount prefixes.
func (h *Handler) Routes() chi.Router {
	r := chi.NewRouter()
	h.MountRoot(r)
	r.Group(func(r chi.Router) {
		r.Use(h.requireKOSyncAuth)
		r.Get("/api/v1/clippings/{document}", h.handleGetClippings)
		r.Put("/api/v1/clippings/{document}", h.handlePutClippings)
		r.Get("/api/v1/bookmarks/{document}", h.handleGetBookmarks)
		r.Put("/api/v1/bookmarks/{document}", h.handlePutBookmarks)
		r.Put("/api/v1/stats/sessions", h.handlePutSessions)
		r.Post("/api/v1/koreader/sync/batch", h.handleKOReaderSyncBatch)
		r.Post("/api/v1/koreader/sync/{document}", h.handleKOReaderSync)
	})
	return r
}

// MountRoot registers the root-level KOSync / CrossPoint progress & auth endpoints on r.
func (h *Handler) MountRoot(r chi.Router) {
	r.Post("/users/create", h.handleCreateUser)
	r.Group(func(r chi.Router) {
		r.Use(h.requireKOSyncAuth)
		r.Get("/users/auth", h.handleAuth)
		r.Put("/syncs/progress", h.handlePutProgress)
		r.Get("/syncs/progress/{document}", h.handleGetProgress)
	})
}

// MountAPIV1 registers device-authenticated CrossPoint Sync v2 and KOReader plugin
// endpoints inside the /api/v1 route group.
func (h *Handler) MountAPIV1(r chi.Router) {
	r.Group(func(r chi.Router) {
		r.Use(h.requireKOSyncAuth)
		r.Get("/clippings/{document}", h.handleGetClippings)
		r.Put("/clippings/{document}", h.handlePutClippings)
		r.Get("/bookmarks/{document}", h.handleGetBookmarks)
		r.Put("/bookmarks/{document}", h.handlePutBookmarks)
		r.Put("/stats/sessions", h.handlePutSessions)

		r.Post("/koreader/sync/batch", h.handleKOReaderSyncBatch)
		r.Post("/koreader/sync/{document}", h.handleKOReaderSync)
		r.Get("/koreader/users/auth", h.handleAuth)
		r.Put("/koreader/syncs/progress", h.handlePutProgress)
		r.Get("/koreader/syncs/progress/{document}", h.handleGetProgress)
	})
}

// RequireAuth enforces KOSync x-auth-user / x-auth-key device authentication
// and stores the authenticated *model.User in the request context.
func (h *Handler) RequireAuth(next http.Handler) http.Handler {
	return h.requireKOSyncAuth(next)
}

func (h *Handler) requireKOSyncAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.auth == nil {
			writeErrorEnvelope(w, http.StatusUnauthorized, CodeUnauthorized, "Unauthorized")
			return
		}
		username := r.Header.Get("x-auth-user")
		key := r.Header.Get("x-auth-key")
		user, err := h.auth.AuthenticateKOSync(r.Context(), username, key)
		if err != nil {
			writeErrorEnvelope(w, http.StatusUnauthorized, CodeUnauthorized, "Unauthorized")
			return
		}
		next.ServeHTTP(w, r.WithContext(auth.ContextWithUser(r.Context(), user)))
	})
}

func (h *Handler) handleCreateUser(w http.ResponseWriter, _ *http.Request) {
	writeErrorEnvelope(w, http.StatusForbidden, CodeRegistrationDisabled, "Registration disabled. Create users in Spine.")
}

func (h *Handler) handleAuth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"authorized": "OK"})
}

type putProgressRequest struct {
	Document   string          `json:"document"`
	Progress   string          `json:"progress"`
	Percentage float64         `json:"percentage"`
	Device     string          `json:"device"`
	DeviceID   string          `json:"device_id"`
	Timestamp  int64           `json:"timestamp,omitempty"`
	Position   json.RawMessage `json:"position,omitempty"`
	Metadata   json.RawMessage `json:"metadata,omitempty"`
}

type putProgressResponse struct {
	Document  string `json:"document"`
	Timestamp int64  `json:"timestamp"`
	Accepted  bool   `json:"accepted"`
}

type getProgressResponse struct {
	Document   string          `json:"document"`
	Progress   string          `json:"progress"`
	Percentage float64         `json:"percentage"`
	Device     string          `json:"device"`
	DeviceID   string          `json:"device_id"`
	Timestamp  int64           `json:"timestamp"`
	Position   json.RawMessage `json:"position,omitempty"`
}

func (h *Handler) handlePutProgress(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		writeErrorEnvelope(w, http.StatusUnauthorized, CodeUnauthorized, "Unauthorized")
		return
	}

	var req putProgressRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErrorEnvelope(w, http.StatusForbidden, CodeProtocolError, "Invalid request body")
		return
	}
	req.Document = strings.TrimSpace(req.Document)
	if err := ValidateDocument(req.Document); err != nil {
		writeErrorEnvelope(w, http.StatusForbidden, CodeDocumentError, err.Error())
		return
	}

	position := ParsePositionBytes(req.Position)
	hint := HintFromMetadataBytes(req.Metadata)

	// Use position.xpath when progress is empty.
	if strings.TrimSpace(req.Progress) == "" {
		if position != nil && position.XPath != "" {
			req.Progress = position.XPath
		} else if xp := ExtractPositionXPath(req.Position); xp != "" {
			req.Progress = xp
		}
	}

	var posJSON []byte
	if position != nil {
		if b, err := json.Marshal(position); err == nil {
			posJSON = b
		}
	}

	ctx := r.Context()
	tx, bookID, found, err := h.beginDocumentWrite(ctx, req.Document)
	if err != nil {
		h.log.Error("resolve kosync document hash", "error", err, "document", req.Document)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}

	defer tx.Rollback(ctx) //nolint:errcheck

	var decision ProgressDecision
	var canon *epub.CanonicalPosition
	var eventBookID *uuid.UUID
	if found {
		eventBookID = &bookID
		if dom := h.loadBookDOM(ctx, tx, bookID); dom != nil {
			if strings.TrimSpace(req.Progress) != "" {
				canon = epub.ResolveXPointerPosition(dom, req.Progress)
			}
			if canon == nil && position != nil {
				canon = epub.SynthesizeXPointerFromCrossPoint(
					dom,
					position.Spine,
					position.Anchor,
					position.Para,
					position.Page,
					position.Pages,
				)
				if canon != nil && canon.XPath != "" {
					req.Progress = canon.XPath
				}
			}
		}

		decision, err = applyBookProgress(ctx, tx, user.ID, bookID, req, canon, posJSON)
	} else {
		decision, err = applyUnlinkedProgress(ctx, tx, user.ID, req, posJSON, hint)
	}

	if err == nil && !decision.NoOp {
		err = insertProgressEvent(ctx, tx, user.ID, eventBookID, req, decision)
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		h.log.Error("apply kosync progress", "error", err, "document", req.Document, "user_id", user.ID)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}
	if found && decision.TriggerHardcover && h.onProgressUpdated != nil {
		hookPct := decision.Percentage
		if canon != nil && canon.TruePercentage > 0 {
			hookPct = ClampPercentage(canon.TruePercentage)
		}
		h.onProgressUpdated(ctx, user, bookID, hookPct)
	}
	writeJSON(w, http.StatusOK, putProgressResponse{
		Document:  req.Document,
		Timestamp: decision.Timestamp.Unix(),
		Accepted:  decision.Accepted,
	})
}

func (h *Handler) handleGetProgress(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		writeErrorEnvelope(w, http.StatusUnauthorized, CodeUnauthorized, "Unauthorized")
		return
	}

	doc := strings.TrimSpace(chi.URLParam(r, "document"))
	if err := ValidateDocument(doc); err != nil {
		writeErrorEnvelope(w, http.StatusForbidden, CodeDocumentError, err.Error())
		return
	}

	ctx := r.Context()
	bookID, found, err := h.resolveBookID(ctx, doc)
	if err != nil {
		h.log.Error("resolve kosync document hash", "error", err, "document", doc)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}

	if found {
		q, args, err := bqb.New(
			`SELECT percentage, progress_locator, device, device_id, updated_at, position_json
			 FROM reading_progress
			 WHERE user_id = ? AND book_id = ?`,
			user.ID, bookID,
		).ToPgsql()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
			return
		}
		var (
			pct       float64
			locator   string
			device    string
			deviceID  string
			updatedAt time.Time
			posJSON   []byte
		)
		err = h.pool.QueryRow(ctx, q, args...).Scan(&pct, &locator, &device, &deviceID, &updatedAt, &posJSON)
		if errors.Is(err, pgx.ErrNoRows) {
			writeJSON(w, http.StatusOK, map[string]any{})
			return
		}
		if err != nil {
			h.log.Error("query reading progress", "error", err, "book_id", bookID, "user_id", user.ID)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
			return
		}
		resp := getProgressResponse{
			Document:   doc,
			Progress:   locator,
			Percentage: pct,
			Device:     device,
			DeviceID:   deviceID,
			Timestamp:  updatedAt.UTC().Unix(),
		}
		if isNonNullJSON(posJSON) {
			resp.Position = json.RawMessage(posJSON)
		}
		writeJSON(w, http.StatusOK, resp)
		return
	}

	q, args, err := bqb.New(
		`SELECT percentage, progress_locator, device, device_id, updated_at, position_json
		 FROM unlinked_kosync_progress
		 WHERE user_id = ? AND LOWER(document_hash) = LOWER(?)
		 ORDER BY updated_at DESC
		 LIMIT 1`,
		user.ID, doc,
	).ToPgsql()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}
	var (
		pct       float64
		locator   string
		device    string
		deviceID  string
		updatedAt time.Time
		posJSON   []byte
	)
	err = h.pool.QueryRow(ctx, q, args...).Scan(&pct, &locator, &device, &deviceID, &updatedAt, &posJSON)
	if errors.Is(err, pgx.ErrNoRows) {
		writeJSON(w, http.StatusOK, map[string]any{})
		return
	}
	if err != nil {
		h.log.Error("query unlinked progress", "error", err, "document", doc, "user_id", user.ID)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}
	resp := getProgressResponse{
		Document:   doc,
		Progress:   locator,
		Percentage: pct,
		Device:     device,
		DeviceID:   deviceID,
		Timestamp:  updatedAt.UTC().Unix(),
	}
	if isNonNullJSON(posJSON) {
		resp.Position = json.RawMessage(posJSON)
	}
	writeJSON(w, http.StatusOK, resp)
}

type rowQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func (h *Handler) beginDocumentWrite(ctx context.Context, hash string) (pgx.Tx, uuid.UUID, bool, error) {
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		return nil, uuid.Nil, false, err
	}
	if err := library.LockSyncHash(ctx, tx, hash); err != nil {
		_ = tx.Rollback(ctx)
		return nil, uuid.Nil, false, err
	}
	bookID, found, err := resolveBookID(ctx, tx, hash)
	if err == nil && found {
		err = library.LockSyncBook(ctx, tx, bookID)
	}
	if err != nil {
		_ = tx.Rollback(ctx)
		return nil, uuid.Nil, false, err
	}
	return tx, bookID, found, nil
}

func (h *Handler) resolveBookID(ctx context.Context, hash string) (uuid.UUID, bool, error) {
	return resolveBookID(ctx, h.pool, hash)
}

func resolveBookID(ctx context.Context, db rowQuerier, hash string) (uuid.UUID, bool, error) {
	q, args, err := bqb.New(
		`SELECT book_id FROM book_hashes WHERE kosync_hash = ? OR LOWER(kosync_hash) = LOWER(?) LIMIT 1`,
		hash, hash,
	).ToPgsql()
	if err != nil {
		return uuid.Nil, false, err
	}
	var bookID uuid.UUID
	err = db.QueryRow(ctx, q, args...).Scan(&bookID)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, false, nil
	}
	if err != nil {
		return uuid.Nil, false, err
	}
	return bookID, true, nil
}

func (h *Handler) loadBookDOM(ctx context.Context, db rowQuerier, bookID uuid.UUID) *epub.BookDOM {
	if h.domCache == nil {
		return nil
	}
	q, args, err := bqb.New(
		`SELECT file_path FROM book_files WHERE book_id = ? AND variant = ? LIMIT 1`,
		bookID, model.VariantStandard,
	).ToPgsql()
	if err != nil {
		return nil
	}
	var filePath string
	if err := db.QueryRow(ctx, q, args...).Scan(&filePath); err != nil {
		return nil
	}
	if strings.TrimSpace(filePath) == "" {
		return nil
	}
	dom, err := h.domCache.Get(filePath)
	if err != nil {
		h.log.Debug("load book DOM failed", "book_id", bookID, "path", filePath, "error", err)
		return nil
	}
	return dom
}

func applyBookProgress(
	ctx context.Context,
	tx pgx.Tx,
	userID, bookID uuid.UUID,
	req putProgressRequest,
	canon *epub.CanonicalPosition,
	posJSON []byte,
) (ProgressDecision, error) {
	q, args, err := bqb.New(
		`SELECT percentage, progress_locator, true_percentage, spine_index, char_offset, status, started_at, finished_at, updated_at
		 FROM reading_progress
		 WHERE user_id = ? AND book_id = ?
		 FOR UPDATE`,
		userID, bookID,
	).ToPgsql()
	if err != nil {
		return ProgressDecision{}, err
	}

	var existing *ExistingProgress
	var ex ExistingProgress
	err = tx.QueryRow(ctx, q, args...).Scan(
		&ex.Percentage, &ex.ProgressLocator, &ex.TruePercentage, &ex.SpineIndex, &ex.CharOffset,
		&ex.Status, &ex.StartedAt, &ex.FinishedAt, &ex.UpdatedAt,
	)
	if err == nil {
		existing = &ex
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return ProgressDecision{}, err
	}

	decision := EvaluateProgressWithTimestamp(existing, req.Percentage, req.Progress, canon, len(posJSON) > 0, req.Timestamp, time.Now())

	if decision.NoOp {
		return decision, nil
	}

	var nullablePosJSON any
	if len(posJSON) > 0 {
		nullablePosJSON = posJSON
	}

	if decision.PingPongSmoothed {
		// Cache CrossPoint position_json without moving progress_locator backward or re-triggering Hardcover.
		smQ, smArgs, err := bqb.New(
			`UPDATE reading_progress SET position_json = ? WHERE user_id = ? AND book_id = ?`,
			nullablePosJSON, userID, bookID,
		).ToPgsql()
		if err != nil {
			return ProgressDecision{}, err
		}
		if _, err := tx.Exec(ctx, smQ, smArgs...); err != nil {
			return ProgressDecision{}, err
		}
	} else if decision.Accepted {
		var (
			spineIndex     *int
			charOffset     *int
			truePct        *float64
			chapterTitle   string
			contextSnippet string
		)
		if canon != nil {
			si := canon.Spine
			co := canon.CharOffset
			tp := ClampPercentage(canon.TruePercentage)
			spineIndex = &si
			charOffset = &co
			truePct = &tp
			chapterTitle = canon.ChapterTitle
			contextSnippet = canon.ContextSnippet
		}

		upQ, upArgs, err := bqb.New(
			`INSERT INTO reading_progress (
				user_id, book_id, percentage, progress_locator, device, device_id,
				status, started_at, finished_at, updated_at,
				position_json, spine_index, char_offset, true_percentage, chapter_title, context_snippet
			 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT (user_id, book_id) DO UPDATE SET
			     percentage = EXCLUDED.percentage,
			     progress_locator = EXCLUDED.progress_locator,
			     device = EXCLUDED.device,
			     device_id = EXCLUDED.device_id,
			     status = EXCLUDED.status,
			     started_at = COALESCE(reading_progress.started_at, EXCLUDED.started_at),
			     finished_at = EXCLUDED.finished_at,
			     updated_at = EXCLUDED.updated_at,
			     position_json = EXCLUDED.position_json,
			     spine_index = EXCLUDED.spine_index,
			     char_offset = EXCLUDED.char_offset,
			     true_percentage = EXCLUDED.true_percentage,
			     chapter_title = EXCLUDED.chapter_title,
			     context_snippet = EXCLUDED.context_snippet`,
			userID, bookID, decision.Percentage, req.Progress, req.Device, req.DeviceID,
			decision.Status, decision.StartedAt, decision.FinishedAt, decision.Timestamp,
			nullablePosJSON, spineIndex, charOffset, truePct, chapterTitle, contextSnippet,
		).ToPgsql()
		if err != nil {
			return ProgressDecision{}, err
		}
		if _, err := tx.Exec(ctx, upQ, upArgs...); err != nil {
			return ProgressDecision{}, err
		}
	}

	return decision, nil
}

func applyUnlinkedProgress(
	ctx context.Context,
	tx pgx.Tx,
	userID uuid.UUID,
	req putProgressRequest,
	posJSON []byte,
	hint *DocumentHint,
) (ProgressDecision, error) {
	q, args, err := bqb.New(
		`SELECT percentage, progress_locator, updated_at, document_hash
		 FROM unlinked_kosync_progress
		 WHERE user_id = ? AND LOWER(document_hash) = LOWER(?)
		 ORDER BY updated_at DESC LIMIT 1
		 FOR UPDATE`,
		userID, req.Document,
	).ToPgsql()
	if err != nil {
		return ProgressDecision{}, err
	}

	var existing *ExistingProgress
	var ex ExistingProgress
	err = tx.QueryRow(ctx, q, args...).Scan(&ex.Percentage, &ex.ProgressLocator, &ex.UpdatedAt, &req.Document)
	if err == nil {
		existing = &ex
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return ProgressDecision{}, err
	}

	decision := EvaluateProgressWithTimestamp(existing, req.Percentage, req.Progress, nil, len(posJSON) > 0, req.Timestamp, time.Now())

	if decision.NoOp {
		return decision, nil
	}

	var nullablePosJSON any
	if len(posJSON) > 0 {
		nullablePosJSON = posJSON
	}
	var titleHint, authorsHint string
	if hint != nil {
		titleHint = hint.Title
		authorsHint = hint.Authors
	}

	if decision.Accepted {
		upQ, upArgs, err := bqb.New(
			`INSERT INTO unlinked_kosync_progress (
				user_id, document_hash, percentage, progress_locator, device, device_id,
				position_json, title_hint, authors_hint, updated_at
			 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT (user_id, document_hash) DO UPDATE SET
			     percentage = EXCLUDED.percentage,
			     progress_locator = EXCLUDED.progress_locator,
			     device = EXCLUDED.device,
			     device_id = EXCLUDED.device_id,
			     position_json = EXCLUDED.position_json,
			     title_hint = CASE WHEN EXCLUDED.title_hint <> '' THEN EXCLUDED.title_hint ELSE unlinked_kosync_progress.title_hint END,
			     authors_hint = CASE WHEN EXCLUDED.authors_hint <> '' THEN EXCLUDED.authors_hint ELSE unlinked_kosync_progress.authors_hint END,
			     updated_at = EXCLUDED.updated_at`,
			userID, req.Document, decision.Percentage, req.Progress, req.Device, req.DeviceID,
			nullablePosJSON, titleHint, authorsHint, decision.Timestamp,
		).ToPgsql()
		if err != nil {
			return ProgressDecision{}, err
		}
		if _, err := tx.Exec(ctx, upQ, upArgs...); err != nil {
			return ProgressDecision{}, err
		}
	}

	return decision, nil
}

func insertProgressEvent(
	ctx context.Context,
	tx pgx.Tx,
	userID uuid.UUID,
	bookID *uuid.UUID,
	req putProgressRequest,
	decision ProgressDecision,
) error {
	evQ, evArgs, err := bqb.New(
		`INSERT INTO progress_events (user_id, book_id, document_hash, device, device_id, percentage, progress_locator, accepted, reject_reason)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		userID, db.NullUUID(bookID), req.Document, req.Device, req.DeviceID, ClampPercentage(req.Percentage), req.Progress, decision.Accepted, decision.RejectReason,
	).ToPgsql()
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, evQ, evArgs...)
	return err
}

func isNonNullJSON(raw []byte) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
