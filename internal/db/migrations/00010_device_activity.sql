-- +goose Up
-- Device keys are per-user digests or explicit, unidentified client groups.
CREATE TABLE device_activity (
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    device_key VARCHAR(64) NOT NULL,
    client VARCHAR(32) NOT NULL,
    version VARCHAR(40) NOT NULL,
    last_contact TIMESTAMPTZ NOT NULL,
    last_sync TIMESTAMPTZ,
    PRIMARY KEY (user_id, device_key)
);

CREATE TABLE epub_transfers (
    id BIGSERIAL PRIMARY KEY,
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    book_id UUID REFERENCES books(id) ON DELETE SET NULL,
    device_key VARCHAR(64) NOT NULL,
    source VARCHAR(16) NOT NULL,
    status INTEGER NOT NULL,
    response_bytes BIGINT NOT NULL,
    duration_us BIGINT NOT NULL,
    preparation_us BIGINT NOT NULL,
    range_requested BOOLEAN NOT NULL,
    range_start BIGINT,
    interrupted BOOLEAN NOT NULL,
    recorded_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX epub_transfers_recent ON epub_transfers (user_id, recorded_at DESC, id DESC);
CREATE INDEX epub_transfers_book ON epub_transfers (book_id);

-- +goose Down
DROP TABLE epub_transfers;
DROP TABLE device_activity;
