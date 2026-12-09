package kosync

import (
	"io"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/nullism/bqb"

	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/db"
)

func (h *Handler) handlePutSessions(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		writeErrorEnvelope(w, http.StatusUnauthorized, CodeUnauthorized, "Unauthorized")
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2<<20))
	if err != nil {
		writeErrorEnvelope(w, http.StatusForbidden, CodeProtocolError, "Invalid sessions")
		return
	}

	batch, err := DecodeSessionBatch(body)
	if err != nil {
		writeErrorEnvelope(w, http.StatusForbidden, CodeProtocolError, err.Error())
		return
	}

	ctx := r.Context()
	resolved := make(map[string]*uuid.UUID, len(batch.Items))
	for _, item := range batch.Items {
		if _, seen := resolved[item.Document]; seen {
			continue
		}
		bookID, found, err := h.resolveBookID(ctx, item.Document)
		if err != nil {
			h.log.Error("resolve book for reading session", "document", item.Document, "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
			return
		}
		if found {
			idCopy := bookID
			resolved[item.Document] = &idCopy
		} else {
			resolved[item.Document] = nil
		}
	}

	tx, err := h.pool.Begin(ctx)
	if err != nil {
		h.log.Error("begin put sessions tx", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	accepted := make([]string, 0, len(batch.Items))
	for _, item := range batch.Items {
		bookIDPtr := resolved[item.Document]
		insQ, insArgs, err := bqb.New(
			`INSERT INTO reading_sessions (
				user_id, book_id, document_hash, session_id, device_id,
				started_at, ended_at, seconds, utc_offset_minutes
			 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT (user_id, session_id) DO NOTHING`,
			user.ID,
			db.NullUUID(bookIDPtr),
			item.Document,
			item.SessionID,
			batch.DeviceID,
			time.Unix(item.StartedAt, 0).UTC(),
			time.Unix(item.EndedAt, 0).UTC(),
			item.Seconds,
			item.UTCOffsetMinutes,
		).ToPgsql()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
			return
		}
		if _, err := tx.Exec(ctx, insQ, insArgs...); err != nil {
			h.log.Error("insert reading session", "session_id", item.SessionID, "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
			return
		}
		accepted = append(accepted, item.SessionID)
	}

	if err := tx.Commit(ctx); err != nil {
		h.log.Error("commit put sessions tx", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"accepted_session_ids": accepted,
	})
}
