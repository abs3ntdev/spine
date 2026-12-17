-- +goose Up
-- Page timers describe visits, not additional measured reading sessions.
CREATE TABLE koreader_page_stats (
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    book_id UUID REFERENCES books(id) ON DELETE SET NULL,
    document_hash TEXT NOT NULL,
    device_id TEXT NOT NULL,
    page INT NOT NULL,
    total_pages INT NOT NULL,
    started_at TIMESTAMPTZ NOT NULL,
    duration INT NOT NULL CHECK (duration BETWEEN 1 AND 86400),
    utc_offset_minutes INT NOT NULL CHECK (utc_offset_minutes BETWEEN -720 AND 840),
    CHECK (page BETWEEN 0 AND total_pages AND total_pages <= 1000000),
    PRIMARY KEY (user_id, document_hash, device_id, started_at, page, total_pages)
);
CREATE INDEX koreader_page_stats_book ON koreader_page_stats (user_id, book_id, started_at);

-- The reader's calendar day belongs only to this specific finished_at.
ALTER TABLE reading_progress
    ADD COLUMN koreader_finished_on DATE,
    ADD COLUMN koreader_finished_at TIMESTAMPTZ;

-- +goose Down
ALTER TABLE reading_progress
    DROP COLUMN koreader_finished_on,
    DROP COLUMN koreader_finished_at;
DROP TABLE koreader_page_stats;
