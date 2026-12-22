-- +goose Up
-- Reader-local dates cannot be reconstructed from corrected timestamps.
ALTER TABLE reading_sessions ADD COLUMN daily_progress JSONB
    CHECK (jsonb_typeof(daily_progress) = 'array' AND jsonb_array_length(daily_progress) BETWEEN 1 AND 2);

-- +goose Down
ALTER TABLE reading_sessions DROP COLUMN daily_progress;
