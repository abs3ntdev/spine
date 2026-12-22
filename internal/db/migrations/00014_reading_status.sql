-- +goose Up
ALTER TABLE reading_progress
    DROP CONSTRAINT reading_progress_status_check,
    ADD CONSTRAINT reading_progress_status_check CHECK (status IN ('unread', 'reading', 'finished', 'on_hold')),
    -- Retain the reader's next midnight even after a resume, to reject a replayed summary.
    ADD COLUMN koreader_held_until TIMESTAMPTZ,
    -- Older offline positions must not cross a restart or resume.
    ADD COLUMN progress_barrier_at TIMESTAMPTZ;

CREATE INDEX progress_manual_edits ON progress_events (user_id, book_id, created_at DESC)
    WHERE accepted AND document_hash = 'manual';

-- +goose Down
DROP INDEX progress_manual_edits;
UPDATE reading_progress SET status = CASE WHEN percentage > 0.01 THEN 'reading' ELSE 'unread' END
WHERE status = 'on_hold';
SET CONSTRAINTS linked_progress_feed IMMEDIATE;
ALTER TABLE reading_progress
    DROP COLUMN progress_barrier_at,
    DROP COLUMN koreader_held_until,
    DROP CONSTRAINT reading_progress_status_check,
    ADD CONSTRAINT reading_progress_status_check CHECK (status IN ('unread', 'reading', 'finished'));
