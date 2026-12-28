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
	r.Route("/api/v1", h.MountAPIV1)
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
		r.Get("/progress", h.handleCompanionProgress)
		r.Get("/clippings", h.handleCompanionClippings)
		r.Put("/documents", h.handlePutDocuments)
		r.Put("/documents/{document}/rating", h.handleCompanionRating)
		r.Put("/progress/batch", h.handlePutProgressBatch)
		r.Get("/progress/changes", h.handleGetProgressChanges)
		r.Get("/clippings/{document}", h.handleGetClippings)
		r.Put("/clippings/{document}", h.handlePutClippings)
		r.Patch("/clippings/{document}/{id}", h.handlePatchClipping)
		r.Get("/bookmarks/{document}", h.handleGetBookmarks)
		r.Put("/bookmarks/{document}", h.handlePutBookmarks)
		r.Put("/stats/sessions", h.handlePutSessions)
		r.Post("/stats/koreader", h.handleKOReaderStats)
		r.Post("/stats/koreader/pages", h.handlePageStats)
		h.mountCounters(r)
		h.mountCompanionStats(r)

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
		auth.ServeDevice(w, r.WithContext(auth.ContextWithUser(r.Context(), user)), next)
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
	Percentage *float64        `json:"percentage"`
	Device     string          `json:"device"`
	DeviceID   string          `json:"device_id"`
	Timestamp  int64           `json:"timestamp,omitempty"`
	Position   json.RawMessage `json:"position,omitempty"`
	Metadata   json.RawMessage `json:"metadata,omitempty"`

	position *RichPosition
	hint     *DocumentHint
}

func (req *putProgressRequest) prepare() {
	req.position = ParsePositionBytes(req.Position)
	req.hint = HintFromMetadataBytes(req.Metadata)
	if strings.TrimSpace(req.Progress) == "" {
		// A usable XPath may also accompany an incomplete rich position.
		if req.position != nil && req.position.XPath != "" {
			req.Progress = req.position.XPath
		} else if xp := ExtractPositionXPath(req.Position); xp != "" {
			req.Progress = xp
		}
	}
}

type progressReceipt struct {
	Document  string `json:"document"`
	Timestamp int64  `json:"timestamp"`
}

type putProgressResponse struct {
	progressReceipt
	Accepted bool `json:"accepted"`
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

	// Legacy single PUTs treat an omitted percentage as zero.
	if req.Percentage == nil {
		req.Percentage = new(float64)
	}
	req.prepare()
	results, err := h.writeProgress(r.Context(), user, []putProgressRequest{req})
	if err != nil {
		h.log.Error("apply kosync progress", "error", err, "document", req.Document, "user_id", user.ID)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}
	writeJSON(w, http.StatusOK, results[0])
}

func (h *Handler) applyProgress(
	ctx context.Context,
	tx pgx.Tx,
	userID uuid.UUID,
	bookID *uuid.UUID,
	req putProgressRequest,
) (ProgressDecision, error) {
	position := req.position
	var posJSON []byte
	if position != nil {
		if b, err := json.Marshal(position); err == nil {
			posJSON = b
		}
	}

	var err error
	var decision ProgressDecision
	var canon *epub.CanonicalPosition
	if bookID != nil {
		if dom := h.loadBookDOM(ctx, tx, *bookID); dom != nil {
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

		decision, err = applyBookProgress(ctx, tx, userID, *bookID, req, canon, posJSON)
	} else {
		decision, err = applyUnlinkedProgress(ctx, tx, userID, req, posJSON, req.hint)
	}

	if err == nil && !decision.NoOp {
		err = insertProgressEvent(ctx, tx, userID, bookID, req, decision)
	}
	if decision.TriggerHardcover && canon != nil && canon.TruePercentage > 0 {
		decision.Percentage = ClampPercentage(canon.TruePercentage)
	}
	return decision, err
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
		 ORDER BY updated_at DESC, document_hash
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
		`SELECT percentage, progress_locator, true_percentage, spine_index, char_offset, status, started_at, finished_at, updated_at,
		        GREATEST(progress_barrier_at, CASE WHEN status='on_hold' THEN koreader_held_until - interval '24 hours' END,
		            (SELECT max(created_at) FROM progress_events e WHERE e.user_id=rp.user_id AND e.book_id=rp.book_id
		             AND accepted AND document_hash='manual')),
		        device_id IN ('web','hardcover','koreader-history') AND progress_locator='',
		        device_id <> '' AND device_id <> ?,
		        EXISTS (SELECT FROM book_hashes h JOIN books b ON b.id=h.book_id
		                WHERE lower(h.kosync_hash)=lower(?) AND (h.book_id<>rp.book_id
		                    OR (h.metadata_rev>0 AND h.metadata_rev<>b.metadata_rev)))
		 FROM reading_progress rp
		 WHERE user_id = ? AND book_id = ?
		 FOR UPDATE`,
		req.DeviceID, req.Document, userID, bookID,
	).ToPgsql()
	if err != nil {
		return ProgressDecision{}, err
	}

	var existing *ExistingProgress
	var ex ExistingProgress
	err = tx.QueryRow(ctx, q, args...).Scan(
		&ex.Percentage, &ex.ProgressLocator, &ex.TruePercentage, &ex.SpineIndex, &ex.CharOffset,
		&ex.Status, &ex.StartedAt, &ex.FinishedAt, &ex.UpdatedAt, &ex.BarrierAt, &ex.SyntheticFinish,
		&ex.DifferentDevice, &ex.ConflictingHash,
	)
	if err == nil {
		existing = &ex
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return ProgressDecision{}, err
	}

	decision := EvaluateProgressWithTimestamp(existing, *req.Percentage, req.Progress, canon, len(posJSON) > 0, req.Timestamp, time.Now())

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
			     started_at = EXCLUDED.started_at,
			     progress_barrier_at = CASE WHEN ? THEN EXCLUDED.updated_at ELSE reading_progress.progress_barrier_at END,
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
			decision.NewBarrier,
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
		 ORDER BY updated_at DESC, document_hash LIMIT 1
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

	decision := EvaluateProgressWithTimestamp(existing, *req.Percentage, req.Progress, nil, len(posJSON) > 0, req.Timestamp, time.Now())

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
		`INSERT INTO progress_events (user_id, book_id, document_hash, device, device_id,
		    percentage, progress_locator, accepted, reject_reason, smoothed)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		userID,
		db.NullUUID(bookID),
		req.Document,
		req.Device,
		req.DeviceID,
		ClampPercentage(*req.Percentage),
		req.Progress,
		decision.Accepted,
		decision.RejectReason,
		decision.PingPongSmoothed,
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
