package kosync

import (
	"context"
	"io"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/library"
)

const (
	maxSessionLead    = 86400
	seedOffsetMinutes = 1 // CrossPoint marks estimated history from a stats export.
)

type sessionRefusal struct {
	SessionID string `json:"session_id"`
	Reason    string `json:"reason"`
}

type sessionResult struct {
	Until    int64            `json:"until"`
	Accepted []string         `json:"accepted_session_ids"`
	Refused  []sessionRefusal `json:"refused"`
}

func (h *Handler) handlePutSessions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := auth.UserFromContext(ctx)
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

	var result sessionResult
	err = pgx.BeginFunc(ctx, h.pool, func(tx pgx.Tx) error {
		// Serialize even first inserts and cross-device restores. A row lock on
		// reading_sessions alone cannot protect an ID that doesn't exist yet.
		if _, err := tx.Exec(ctx, `SELECT id FROM users WHERE id=$1 FOR NO KEY UPDATE`, user.ID); err != nil {
			return err
		}
		result = sessionResult{Until: time.Now().Unix(), Accepted: []string{}, Refused: []sessionRefusal{}}
		return batch.store(
			ctx,
			tx,
			user.ID,
			&result,
		)
	})
	if err != nil {
		h.log.Error("store reading sessions", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// A reader rebuilding its log can assign new IDs and omit gaps between active
// intervals. Match the exported fields on the original clock, before correction.
type sessionMeasurement struct {
	document string
	start    int64
	seconds  int
}

func (s IncomingSession) measurement() sessionMeasurement {
	return sessionMeasurement{document: s.Document, start: s.StartedAt, seconds: s.Seconds}
}

type sessionHistory struct {
	books    map[string]*uuid.UUID
	held     map[string]IncomingSession
	restored map[sessionMeasurement]bool
}

func (b *IncomingSessionBatch) loadHistory(
	ctx context.Context,
	tx pgx.Tx,
	userID uuid.UUID,
	now int64,
) (*sessionHistory, error) {
	ids := make([]string, 0, len(b.Items))
	starts := make([]time.Time, 0, len(b.Items))
	books := make(map[string]*uuid.UUID)
	for _, s := range b.Items {
		if s.invalid || s.EndedAt > now+maxSessionLead {
			continue
		}
		ids = append(ids, s.SessionID)
		starts = append(starts, time.Unix(s.StartedAt, 0))
		books[s.Document] = nil
	}
	// Match the hash-linking lock order; different batches may list the same
	// documents in opposite orders.
	docs := slices.Sorted(maps.Keys(books))
	for _, doc := range docs {
		if err := library.LockSyncHash(ctx, tx, doc); err != nil {
			return nil, err
		}
		id, found, err := resolveBookID(ctx, tx, doc)
		if err != nil {
			return nil, err
		}
		if found {
			books[doc] = &id
		}
	}

	rows, err := tx.Query(
		ctx,
		`SELECT device_id, session_id, document_hash, started_at, ended_at, seconds, daily_progress
		FROM reading_sessions WHERE user_id=$1 AND (
		    (device_id=$2 AND session_id=ANY($3)) OR
		    (document_hash=ANY($4) AND started_at=ANY($5))
		) FOR UPDATE`,
		userID,
		b.DeviceID,
		ids,
		docs,
		starts,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	held := make(map[string]IncomingSession)
	restored := make(map[sessionMeasurement]bool)
	for rows.Next() {
		var s IncomingSession
		var device string
		var start, end time.Time
		if err := rows.Scan(
			&device,
			&s.SessionID,
			&s.Document,
			&start,
			&end,
			&s.Seconds,
			&s.DailyProgress,
		); err != nil {
			return nil, err
		}
		s.StartedAt, s.EndedAt = start.Unix(), end.Unix()
		if device == b.DeviceID {
			held[s.SessionID] = s
		}
		// Even this device may restore a session under a new ID. classify
		// checks the original ID first so its checkpoints can still grow.
		restored[s.measurement()] = true
	}
	return &sessionHistory{books: books, held: held, restored: restored}, rows.Err()
}

func (b *IncomingSessionBatch) store(
	ctx context.Context,
	tx pgx.Tx,
	userID uuid.UUID,
	result *sessionResult,
) error {
	history, err := b.loadHistory(
		ctx,
		tx,
		userID,
		result.Until,
	)
	if err != nil {
		return err
	}

	eligible := b.classify(history, result)
	var latest int64
	for _, s := range eligible {
		latest = max(latest, s.EndedAt)
	}
	lead := sessionClockLead(latest, b.DeviceTime, result.Until)
	for _, s := range eligible {
		s.StartedAt -= lead
		s.EndedAt -= lead
		if old, exists := history.held[s.SessionID]; exists {
			s = old.grow(s, result.Until)
		}
		history.held[s.SessionID] = s
		_, err := tx.Exec(
			ctx,
			`INSERT INTO reading_sessions AS r (
			user_id, device_id, session_id, document_hash, book_id, started_at, ended_at, seconds,
			utc_offset_minutes, daily_progress
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
		ON CONFLICT (user_id, device_id, session_id) DO UPDATE
		SET started_at=EXCLUDED.started_at, ended_at=EXCLUDED.ended_at, seconds=EXCLUDED.seconds,
		    book_id=COALESCE(r.book_id, EXCLUDED.book_id), daily_progress=EXCLUDED.daily_progress
		WHERE r.seconds < EXCLUDED.seconds OR r.ended_at <> EXCLUDED.ended_at
		   OR (r.daily_progress IS NULL AND EXCLUDED.daily_progress IS NOT NULL)
		   OR (r.book_id IS NULL AND EXCLUDED.book_id IS NOT NULL)`,
			userID,
			b.DeviceID,
			s.SessionID,
			s.Document,
			history.books[s.Document],
			time.Unix(s.StartedAt, 0),
			time.Unix(s.EndedAt, 0),
			s.Seconds,
			s.UTCOffsetMinutes,
			s.DailyProgress,
		)
		if err != nil {
			return err
		}
	}
	return nil
}

func (b *IncomingSessionBatch) classify(history *sessionHistory, result *sessionResult) []IncomingSession {
	// The first eligible occurrence also owns the ID within this batch.
	owners := maps.Clone(history.held)
	eligible := make([]IncomingSession, 0, len(b.Items))
	for _, s := range b.Items {
		if s.SessionID != "" && !slices.Contains(result.Accepted, s.SessionID) {
			result.Accepted = append(result.Accepted, s.SessionID)
		}
		old, exists := owners[s.SessionID]
		var reason string
		switch {
		case s.invalid:
			reason = "invalid"
		case s.EndedAt > result.Until+maxSessionLead:
			reason = "future"
		case s.UTCOffsetMinutes == seedOffsetMinutes:
			continue
		case exists && old.conflicts(s):
			reason = "conflict"
		case !exists && history.restored[s.measurement()]:
			continue
		default:
			if !exists {
				owners[s.SessionID] = s
			}
			eligible = append(eligible, s)
			continue
		}
		result.Refused = append(result.Refused, sessionRefusal{SessionID: s.SessionID, Reason: reason})
	}
	return eligible
}

func (old IncomingSession) conflicts(s IncomingSession) bool {
	delta := s.StartedAt - old.StartedAt
	outsideWindow := delta < -maxSessionLead || delta > maxSessionLead
	return old.Document != s.Document || outsideWindow
}

func sessionClockLead(latest int64, deviceTime *int64, now int64) int64 {
	lead := max(0, latest-now)
	if deviceTime != nil {
		if reported := *deviceTime - now; reported >= 60 && reported <= maxSessionLead {
			lead = max(lead, reported)
		}
	}
	return lead
}

// Anchor elapsed time to the first checkpoint, not the latest clock correction.
// If active reading won't fit before now, move the start back just enough.
func (old IncomingSession) grow(s IncomingSession, now int64) IncomingSession {
	// A retry can supply missing bounds, but only a longer checkpoint can
	// replace them. Missing or invalid bounds never erase a previous sample.
	fill := s.Seconds == old.Seconds && len(old.DailyProgress) == 0
	if len(s.DailyProgress) > 0 && (fill || s.Seconds > old.Seconds) {
		old.DailyProgress = s.DailyProgress
	}

	// With different clock corrections only additional active time proves
	// growth. Replaying a capped checkpoint must not extend its idle gaps.
	if s.StartedAt == old.StartedAt || s.Seconds > old.Seconds {
		span := s.EndedAt - s.StartedAt
		old.EndedAt = max(old.EndedAt, old.StartedAt+span)
	}
	old.Seconds = max(old.Seconds, s.Seconds)
	old.EndedAt = min(now, old.EndedAt)
	old.StartedAt = min(old.StartedAt, old.EndedAt-int64(old.Seconds))
	return old
}
