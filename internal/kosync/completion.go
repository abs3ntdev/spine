package kosync

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// applyPageCompletion runs under the caller's book lock. Only the transaction
// that changes status should notify Hardcover, and only after commit.
func applyPageCompletion(ctx context.Context, tx pgx.Tx, userID, bookID uuid.UUID, modifiedDay time.Time) (bool, error) {
	// Day precision cannot order a manual edit or restart against a mark
	// on the same day. Give manual edits priority and allow an accepted
	// position that day only if the reader ended up near the end. Smoothed
	// echoes only refresh the position cache and never count as moves. Use the
	// next local midnight, not 24 hours, for strictly newer activity.
	after := modifiedDay.AddDate(0, 0, 1)
	// A summary can arrive before any history. Only synthesize a position
	// for a missing row; never move an existing position or its clock.
	tag, err := tx.Exec(
		ctx,
		`WITH history AS (
		    SELECT min(started_at) AS first_at, max(started_at) AS last_at
		    FROM koreader_page_stats WHERE user_id=$1 AND book_id=$2
		    UNION ALL
		    SELECT min(started_at), max(started_at)
		    FROM reading_sessions WHERE user_id=$1 AND book_id=$2
		 ), dates AS (
		    SELECT COALESCE(min(first_at), $4) AS started, GREATEST(min(first_at), $4) AS finished
		    FROM history HAVING max(last_at) IS NULL OR max(last_at) < $5
		 ), events AS (
		    SELECT id, document_hash, percentage, created_at FROM progress_events
		    WHERE user_id=$1 AND accepted AND NOT smoothed AND created_at >= $4
		      AND (book_id=$2 OR (book_id IS NULL AND lower(document_hash) IN (
		          SELECT lower(kosync_hash) FROM book_hashes WHERE book_id=$2)))
		 )
		 INSERT INTO reading_progress AS rp (user_id, book_id, percentage, device, device_id,
		    status, started_at, finished_at, updated_at, koreader_finished_on, koreader_finished_at)
		 SELECT $1, $2, 1, 'KOReader', $3, 'finished', started, finished, LEAST(finished, now()), $7, finished
		 FROM dates
		 WHERE NOT EXISTS (SELECT FROM events WHERE document_hash='manual' OR created_at >= $5)
		   AND NOT COALESCE((SELECT percentage < $6 FROM events ORDER BY created_at DESC, id DESC LIMIT 1), false)
		 ON CONFLICT (user_id, book_id) DO UPDATE SET
		    status='finished', started_at=LEAST(rp.started_at, EXCLUDED.started_at),
		    finished_at=GREATEST(rp.started_at, EXCLUDED.finished_at),
		    koreader_finished_on=EXCLUDED.koreader_finished_on,
		    koreader_finished_at=GREATEST(rp.started_at, EXCLUDED.finished_at)
		 WHERE rp.status <> 'finished' AND rp.updated_at < $5`,
		userID,
		bookID,
		koReaderHistoryDevice,
		modifiedDay,
		after,
		nearEndThreshold,
		modifiedDay.Format(time.DateOnly),
	)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}
