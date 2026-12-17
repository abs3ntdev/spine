-- +goose Up
-- Older audit rows cannot reliably distinguish layout echoes from moves.
ALTER TABLE progress_events ADD COLUMN smoothed BOOLEAN NOT NULL DEFAULT FALSE;

-- +goose Down
ALTER TABLE progress_events DROP COLUMN smoothed;
