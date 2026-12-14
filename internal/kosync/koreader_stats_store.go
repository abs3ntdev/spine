package kosync

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/abs3ntdev/spine/internal/library"
)

// The plugin sends a merged history, not a device identifier. Colons in the
// session IDs also keep them outside the firmware's writable ID grammar.
const koReaderHistoryDevice = "koreader-history"

func (h *koReaderHistory) store(ctx context.Context, tx pgx.Tx, userID uuid.UUID) (int, error) {
	// Same order as /stats/sessions, then serialize with links and web edits.
	if _, err := tx.Exec(ctx, `SELECT id FROM users WHERE id=$1 FOR NO KEY UPDATE`, userID); err != nil {
		return 0, err
	}
	if err := library.LockSyncHash(ctx, tx, h.document); err != nil {
		return 0, err
	}
	id, found, err := resolveBookID(ctx, tx, h.document)
	if err != nil {
		return 0, err
	}
	var bookID *uuid.UUID
	if found {
		if err := library.LockSyncBook(ctx, tx, id); err != nil {
			return 0, err
		}
		bookID = &id
	}
	if err := h.storePages(ctx, tx, userID, bookID); err != nil {
		return 0, err
	}
	var records int
	var first time.Time
	err = tx.QueryRow(
		ctx,
		`SELECT count(*), min(started_at) FROM reading_sessions
		 WHERE user_id=$1 AND device_id=$2 AND session_id LIKE '%:%'
		   AND (book_id=$3 OR document_hash=$4)`,
		userID, koReaderHistoryDevice, bookID, h.document,
	).Scan(&records, &first)
	if err != nil {
		return 0, err
	}
	if records > maxKOReaderPages {
		return 0, errKOReaderLimit
	}
	if !found {
		return records, h.storeSideload(ctx, tx, userID, first)
	}
	if !h.marked.IsZero() {
		err = h.finish(ctx, tx, userID, id, first)
	}
	return records, err
}

func (h *koReaderHistory) storePages(ctx context.Context, tx pgx.Tx, userID uuid.UUID, bookID *uuid.UUID) error {
	keys := make([]string, 0, len(h.pages))
	starts := make([]time.Time, 0, len(h.pages))
	seconds := make([]int32, 0, len(h.pages))
	offsets := make([]int32, 0, len(h.pages))
	for key, p := range h.pages {
		start := time.Unix(p.Start, 0).In(h.zone)
		_, offset := start.Zone()
		keys = append(keys, key)
		starts = append(starts, start)
		seconds = append(seconds, int32(*p.Duration))
		offsets = append(offsets, int32(offset/60))
	}
	// Each measurement is its own ledger row. Keep the original hash prefix
	// across aliases; retries only add new measurements or grow durations.
	_, err := tx.Exec(
		ctx,
		`INSERT INTO reading_sessions AS r (user_id, device_id, session_id, book_id, document_hash,
		    started_at, ended_at, seconds, utc_offset_minutes)
		 SELECT $1, $2, COALESCE(old.session_id, $4 || ':' || p.key), $3, $4,
		        p.start_at, p.start_at + p.duration * interval '1 second', p.duration, p.minutes
		 FROM unnest($5::text[], $6::timestamptz[], $7::int[], $8::int[]) AS p(key, start_at, duration, minutes)
		 LEFT JOIN reading_sessions old ON old.user_id=$1 AND old.device_id=$2
		   AND (old.book_id=$3 OR old.document_hash=$4)
		   AND old.session_id LIKE '%:%' AND substr(old.session_id, length(old.document_hash)+2)=p.key
		 WHERE old.id IS NULL OR old.seconds < p.duration OR (old.book_id IS NULL AND $3 IS NOT NULL)
		 ON CONFLICT (user_id, device_id, session_id) DO UPDATE SET
		    book_id=COALESCE(r.book_id, EXCLUDED.book_id), seconds=GREATEST(r.seconds, EXCLUDED.seconds),
		    ended_at=GREATEST(r.ended_at, EXCLUDED.ended_at)`,
		userID, koReaderHistoryDevice, bookID, h.document,
		keys, starts, seconds, offsets,
	)
	return err
}

func (h *koReaderHistory) finish(ctx context.Context, tx pgx.Tx, userID, bookID uuid.UUID, first time.Time) error {
	// A sidecar has day precision. Compare against the next local midnight
	// (not a fixed 24 hours), even if the first known page clamps the date.
	after := h.marked.AddDate(0, 0, 1)
	finished := h.marked
	if finished.Before(first) {
		finished = first
	}
	// Only an explicit complete mark can change status. Never advance the
	// position clock on an existing book or rewrite its device and locator.
	_, err := tx.Exec(
		ctx,
		`INSERT INTO reading_progress AS rp (user_id, book_id, percentage, device, device_id,
		    status, started_at, finished_at, updated_at)
		 SELECT $1, $2, 1, 'KOReader', $3, 'finished', $4, $5, LEAST($5, now())
		 WHERE NOT EXISTS (
		    SELECT 1 FROM progress_events WHERE user_id=$1 AND accepted AND created_at >= $6
		      AND (book_id=$2 OR (book_id IS NULL AND lower(document_hash)=$7))
		      AND (document_hash='manual' OR percentage < $8)
		 )
		 ON CONFLICT (user_id, book_id) DO UPDATE SET
		    status='finished', started_at=LEAST(rp.started_at, EXCLUDED.started_at),
		    finished_at=EXCLUDED.finished_at
		 WHERE rp.status <> 'finished' AND rp.updated_at < $6`,
		userID, bookID, koReaderHistoryDevice, first, finished,
		after, h.document, StatusFinishedThreshold,
	)
	return err
}

func (h *koReaderHistory) storeSideload(ctx context.Context, tx pgx.Tx, userID uuid.UUID, first time.Time) error {
	// Expose the hash to Spine's existing link flow, which backfills sessions.
	// Sideloads have no status column; only a history-only placeholder can
	// carry a Finished mark as 100%. Real positions always win.
	var pct float64
	at := first
	if !h.marked.IsZero() {
		pct = 1
		if h.marked.After(first) {
			at = h.marked
		}
	}
	_, err := tx.Exec(
		ctx,
		`INSERT INTO unlinked_kosync_progress AS u (user_id, document_hash, percentage,
		    device, device_id, updated_at, title_hint, authors_hint)
		 VALUES ($1, COALESCE((SELECT document_hash FROM unlinked_kosync_progress
		    WHERE user_id=$1 AND lower(document_hash)=$2 ORDER BY updated_at DESC LIMIT 1), $2),
		    $3, 'KOReader', $4, LEAST($5::timestamptz, now()), $6, $7)
		 ON CONFLICT (user_id, document_hash) DO UPDATE SET
		    title_hint=COALESCE(NULLIF(u.title_hint,''), EXCLUDED.title_hint),
		    authors_hint=COALESCE(NULLIF(u.authors_hint,''), EXCLUDED.authors_hint),
		    (percentage,updated_at)=(
		        SELECT p.percentage,p.updated_at FROM (SELECT (CASE
		            WHEN u.device_id=$4 AND u.percentage=0 AND u.progress_locator='' AND u.position_json IS NULL
		                 AND EXCLUDED.percentage=1 THEN EXCLUDED ELSE u END).*) AS p
		    )`,
		userID, h.document, pct, koReaderHistoryDevice, at,
		TruncateUTF8(h.title, HintMax), TruncateUTF8(h.authors, HintMax),
	)
	return err
}
