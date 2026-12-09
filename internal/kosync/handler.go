package kosync

import (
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
	"github.com/abs3ntdev/spine/internal/model"
)

// ProgressHook is called after an accepted reading progress update for a cataloged book.
type ProgressHook func(ctx context.Context, user *model.User, bookID uuid.UUID, percentage float64)

type Handler struct {
	pool              *pgxpool.Pool
	auth              *auth.Service
	log               *slog.Logger
	onProgressUpdated ProgressHook
}

func NewHandler(pool *pgxpool.Pool, authSvc *auth.Service, log *slog.Logger, onProgressUpdated ProgressHook) *Handler {
	if log == nil {
		log = slog.Default()
	}
	return &Handler{
		pool:              pool,
		auth:              authSvc,
		log:               log.With("component", "kosync"),
		onProgressUpdated: onProgressUpdated,
	}
}

func (h *Handler) Routes() chi.Router {
	r := chi.NewRouter()
	r.Post("/users/create", h.handleCreateUser)
	r.Group(func(r chi.Router) {
		r.Use(h.requireKOSyncAuth)
		r.Get("/users/auth", h.handleAuth)
		r.Put("/syncs/progress", h.handlePutProgress)
		r.Get("/syncs/progress/{document}", h.handleGetProgress)
	})
	return r
}

func (h *Handler) requireKOSyncAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		username := r.Header.Get("x-auth-user")
		key := r.Header.Get("x-auth-key")
		user, err := h.auth.AuthenticateKOSync(r.Context(), username, key)
		if err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"message": "Unauthorized"})
			return
		}
		next.ServeHTTP(w, r.WithContext(auth.ContextWithUser(r.Context(), user)))
	})
}

func (h *Handler) handleCreateUser(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusForbidden, map[string]string{
		"message": "registration disabled; create users in Spine",
	})
}

func (h *Handler) handleAuth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"authorized": "OK"})
}

type putProgressRequest struct {
	Document   string  `json:"document"`
	Progress   string  `json:"progress"`
	Percentage float64 `json:"percentage"`
	Device     string  `json:"device"`
	DeviceID   string  `json:"device_id"`
}

type putProgressResponse struct {
	Document  string `json:"document"`
	Timestamp int64  `json:"timestamp"`
}

type getProgressResponse struct {
	Document   string  `json:"document"`
	Progress   string  `json:"progress"`
	Percentage float64 `json:"percentage"`
	Device     string  `json:"device"`
	DeviceID   string  `json:"device_id"`
	Timestamp  int64   `json:"timestamp"`
}

func (h *Handler) handlePutProgress(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"message": "Unauthorized"})
		return
	}

	var req putProgressRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": "invalid request body"})
		return
	}
	req.Document = strings.TrimSpace(req.Document)
	if req.Document == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": "document is required"})
		return
	}

	ctx := r.Context()
	now := time.Now().UTC()

	bookID, found, err := h.resolveBookID(ctx, req.Document)
	if err != nil {
		h.log.Error("resolve kosync document hash", "error", err, "document", req.Document)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}

	if found {
		ts, accepted, pct, err := h.applyBookProgress(ctx, user.ID, bookID, req, now)
		if err != nil {
			h.log.Error("apply book progress", "error", err, "book_id", bookID, "user_id", user.ID)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
			return
		}
		if accepted && h.onProgressUpdated != nil {
			h.onProgressUpdated(ctx, user, bookID, pct)
		}
		writeJSON(w, http.StatusOK, putProgressResponse{
			Document:  req.Document,
			Timestamp: ts.UTC().Unix(),
		})
		return
	}

	ts, err := h.applyUnlinkedProgress(ctx, user.ID, req, now)
	if err != nil {
		h.log.Error("apply unlinked kosync progress", "error", err, "document", req.Document, "user_id", user.ID)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}
	writeJSON(w, http.StatusOK, putProgressResponse{
		Document:  req.Document,
		Timestamp: ts.UTC().Unix(),
	})
}

func (h *Handler) handleGetProgress(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"message": "Unauthorized"})
		return
	}

	doc := strings.TrimSpace(chi.URLParam(r, "document"))
	if doc == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": "document is required"})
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
			`SELECT percentage, progress_locator, device, device_id, updated_at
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
		)
		err = h.pool.QueryRow(ctx, q, args...).Scan(&pct, &locator, &device, &deviceID, &updatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			writeJSON(w, http.StatusOK, map[string]any{})
			return
		}
		if err != nil {
			h.log.Error("query reading progress", "error", err, "book_id", bookID, "user_id", user.ID)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
			return
		}
		writeJSON(w, http.StatusOK, getProgressResponse{
			Document:   doc,
			Progress:   locator,
			Percentage: pct,
			Device:     device,
			DeviceID:   deviceID,
			Timestamp:  updatedAt.UTC().Unix(),
		})
		return
	}

	q, args, err := bqb.New(
		`SELECT percentage, progress_locator, device, device_id, updated_at
		 FROM unlinked_kosync_progress
		 WHERE user_id = ? AND document_hash = ?`,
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
	)
	err = h.pool.QueryRow(ctx, q, args...).Scan(&pct, &locator, &device, &deviceID, &updatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		writeJSON(w, http.StatusOK, map[string]any{})
		return
	}
	if err != nil {
		h.log.Error("query unlinked progress", "error", err, "document", doc, "user_id", user.ID)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}
	writeJSON(w, http.StatusOK, getProgressResponse{
		Document:   doc,
		Progress:   locator,
		Percentage: pct,
		Device:     device,
		DeviceID:   deviceID,
		Timestamp:  updatedAt.UTC().Unix(),
	})
}

func (h *Handler) resolveBookID(ctx context.Context, hash string) (uuid.UUID, bool, error) {
	q, args, err := bqb.New(`SELECT book_id FROM book_hashes WHERE kosync_hash = ?`, hash).ToPgsql()
	if err != nil {
		return uuid.Nil, false, err
	}
	var bookID uuid.UUID
	err = h.pool.QueryRow(ctx, q, args...).Scan(&bookID)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, false, nil
	}
	if err != nil {
		return uuid.Nil, false, err
	}
	return bookID, true, nil
}

func (h *Handler) applyBookProgress(
	ctx context.Context,
	userID, bookID uuid.UUID,
	req putProgressRequest,
	now time.Time,
) (time.Time, bool, float64, error) {
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		return time.Time{}, false, 0, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	q, args, err := bqb.New(
		`SELECT percentage, status, started_at, finished_at, updated_at
		 FROM reading_progress
		 WHERE user_id = ? AND book_id = ?
		 FOR UPDATE`,
		userID, bookID,
	).ToPgsql()
	if err != nil {
		return time.Time{}, false, 0, err
	}

	var existing *ExistingProgress
	var ex ExistingProgress
	err = tx.QueryRow(ctx, q, args...).Scan(&ex.Percentage, &ex.Status, &ex.StartedAt, &ex.FinishedAt, &ex.UpdatedAt)
	if err == nil {
		existing = &ex
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, 0, err
	}

	decision := EvaluateProgressUpdate(existing, req.Percentage, now)

	if decision.Accepted {
		upQ, upArgs, err := bqb.New(
			`INSERT INTO reading_progress (user_id, book_id, percentage, progress_locator, device, device_id, status, started_at, finished_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT (user_id, book_id) DO UPDATE SET
			     percentage = EXCLUDED.percentage,
			     progress_locator = EXCLUDED.progress_locator,
			     device = EXCLUDED.device,
			     device_id = EXCLUDED.device_id,
			     status = EXCLUDED.status,
			     started_at = COALESCE(reading_progress.started_at, EXCLUDED.started_at),
			     finished_at = EXCLUDED.finished_at,
			     updated_at = EXCLUDED.updated_at`,
			userID, bookID, decision.Percentage, req.Progress, req.Device, req.DeviceID,
			decision.Status, decision.StartedAt, decision.FinishedAt, decision.Timestamp,
		).ToPgsql()
		if err != nil {
			return time.Time{}, false, 0, err
		}
		if _, err := tx.Exec(ctx, upQ, upArgs...); err != nil {
			return time.Time{}, false, 0, err
		}
	}

	if err := insertProgressEvent(ctx, tx, userID, &bookID, req, decision); err != nil {
		return time.Time{}, false, 0, err
	}

	if err := tx.Commit(ctx); err != nil {
		return time.Time{}, false, 0, err
	}
	return decision.Timestamp, decision.Accepted, decision.Percentage, nil
}

func (h *Handler) applyUnlinkedProgress(
	ctx context.Context,
	userID uuid.UUID,
	req putProgressRequest,
	now time.Time,
) (time.Time, error) {
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		return time.Time{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	q, args, err := bqb.New(
		`SELECT percentage, updated_at
		 FROM unlinked_kosync_progress
		 WHERE user_id = ? AND document_hash = ?
		 FOR UPDATE`,
		userID, req.Document,
	).ToPgsql()
	if err != nil {
		return time.Time{}, err
	}

	var existing *ExistingProgress
	var ex ExistingProgress
	err = tx.QueryRow(ctx, q, args...).Scan(&ex.Percentage, &ex.UpdatedAt)
	if err == nil {
		existing = &ex
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, err
	}

	decision := EvaluateProgressUpdate(existing, req.Percentage, now)

	if decision.Accepted {
		upQ, upArgs, err := bqb.New(
			`INSERT INTO unlinked_kosync_progress (user_id, document_hash, percentage, progress_locator, device, device_id, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT (user_id, document_hash) DO UPDATE SET
			     percentage = EXCLUDED.percentage,
			     progress_locator = EXCLUDED.progress_locator,
			     device = EXCLUDED.device,
			     device_id = EXCLUDED.device_id,
			     updated_at = EXCLUDED.updated_at`,
			userID, req.Document, decision.Percentage, req.Progress, req.Device, req.DeviceID, decision.Timestamp,
		).ToPgsql()
		if err != nil {
			return time.Time{}, err
		}
		if _, err := tx.Exec(ctx, upQ, upArgs...); err != nil {
			return time.Time{}, err
		}
	}

	if err := insertProgressEvent(ctx, tx, userID, nil, req, decision); err != nil {
		return time.Time{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return time.Time{}, err
	}
	return decision.Timestamp, nil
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

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
