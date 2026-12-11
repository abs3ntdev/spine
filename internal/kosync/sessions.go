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

// SessionClockDriftGraceSeconds is the maximum positive device clock skew
// tolerated before shifting incoming session timestamps back by the measured drift.
const SessionClockDriftGraceSeconds int64 = 60

// AdjustSessionClockDrift corrects session timestamps recorded while a reader's
// clock was running fast, using the device_time read from the same clock at upload.
func AdjustSessionClockDrift(startedAt, endedAt int64, deviceTime *int64, serverNow time.Time) (int64, int64) {
	if deviceTime == nil || *deviceTime <= 0 {
		return startedAt, endedAt
	}
	drift := *deviceTime - serverNow.UTC().Unix()
	if drift <= SessionClockDriftGraceSeconds {
		return startedAt, endedAt
	}
	adjStart := startedAt - drift
	adjEnd := endedAt - drift
	if adjStart <= 0 || adjEnd < adjStart {
		return startedAt, endedAt
	}
	return adjStart, adjEnd
}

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

	now := time.Now().UTC()
	accepted := make([]string, 0, len(batch.Items))
	for _, item := range batch.Items {
		bookIDPtr := resolved[item.Document]
		adjStart, adjEnd := AdjustSessionClockDrift(item.StartedAt, item.EndedAt, batch.DeviceTime, now)
		insQ, insArgs, err := bqb.New(
			`INSERT INTO reading_sessions (
				user_id, book_id, document_hash, session_id, device_id,
				started_at, ended_at, seconds, utc_offset_minutes
			 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT (user_id, session_id) DO UPDATE
			 SET ended_at = GREATEST(reading_sessions.ended_at, EXCLUDED.ended_at),
			     seconds  = GREATEST(reading_sessions.seconds, EXCLUDED.seconds),
			     book_id  = COALESCE(reading_sessions.book_id, EXCLUDED.book_id)
			 WHERE EXCLUDED.seconds > reading_sessions.seconds
			    OR EXCLUDED.ended_at > reading_sessions.ended_at
			    OR (reading_sessions.book_id IS NULL AND EXCLUDED.book_id IS NOT NULL)`,
			user.ID,
			db.NullUUID(bookIDPtr),
			item.Document,
			item.SessionID,
			batch.DeviceID,
			time.Unix(adjStart, 0).UTC(),
			time.Unix(adjEnd, 0).UTC(),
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
