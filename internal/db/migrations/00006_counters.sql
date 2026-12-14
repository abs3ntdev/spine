-- +goose Up

-- The empty document is the device's global snapshot. Use the wire identity
-- even before a sideloaded document has a catalog entry.
CREATE TABLE stats_counter_snapshots (
    user_id       UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    device_id     TEXT NOT NULL,
    document_hash TEXT NOT NULL,
    book_id       UUID REFERENCES books(id) ON DELETE CASCADE,
    counter_id    TEXT NOT NULL CHECK (counter_id ~ '^[0-9a-f]{32}$'),
    stats         JSONB NOT NULL,
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, device_id, document_hash, counter_id)
);

-- Daily history resets independently, so this counter_id is NOT a foreign
-- key to the snapshot. Keep each lifetime intact even when the sum saturates.
CREATE TABLE stats_counter_days (
    user_id       UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    device_id     TEXT NOT NULL,
    document_hash TEXT NOT NULL,
    book_id       UUID REFERENCES books(id) ON DELETE CASCADE,
    counter_id    TEXT NOT NULL CHECK (counter_id ~ '^[0-9a-f]{32}$'),
    date          DATE NOT NULL,
    seconds       BIGINT NOT NULL CHECK (seconds BETWEEN 0 AND 4294967295),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, device_id, document_hash, counter_id, date)
);

CREATE VIEW stats_counter_daily_totals AS
    SELECT user_id, device_id, document_hash, date,
           LEAST(sum(seconds), 4294967295)::bigint AS seconds
    FROM stats_counter_days
    GROUP BY user_id, device_id, document_hash, date;

-- +goose Down

DROP VIEW stats_counter_daily_totals;
DROP TABLE stats_counter_days;
DROP TABLE stats_counter_snapshots;
