-- +goose Up

CREATE SEQUENCE IF NOT EXISTS sync_revision_seq;

-- Metadata field locks on books (protects custom cover/title/series/etc. on Hardcover refresh)
ALTER TABLE books
    ADD COLUMN locked_fields TEXT[] NOT NULL DEFAULT '{}';

-- Canonical EPUB position + CrossPoint RichPosition on reading_progress
ALTER TABLE reading_progress
    ADD COLUMN position_json JSONB,
    ADD COLUMN spine_index INT,
    ADD COLUMN char_offset INT,
    ADD COLUMN true_percentage DOUBLE PRECISION,
    ADD COLUMN chapter_title TEXT NOT NULL DEFAULT '',
    ADD COLUMN context_snippet TEXT NOT NULL DEFAULT '';

-- RichPosition + device metadata hints on unlinked sideload progress
ALTER TABLE unlinked_kosync_progress
    ADD COLUMN position_json JSONB,
    ADD COLUMN title_hint TEXT NOT NULL DEFAULT '',
    ADD COLUMN authors_hint TEXT NOT NULL DEFAULT '';

-- Canonical per-user highlights (CrossPoint clippings <-> KOReader annotations)
CREATE TABLE annotations (
    id                  UUID PRIMARY KEY DEFAULT uuidv7(),
    user_id             UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    book_id             UUID REFERENCES books(id) ON DELETE CASCADE,
    document_hash       TEXT NOT NULL,
    clipping_id         TEXT NOT NULL,
    revision            BIGINT NOT NULL DEFAULT nextval('sync_revision_seq'),
    version             INT NOT NULL DEFAULT 1,
    deleted             BOOLEAN NOT NULL DEFAULT FALSE,
    -- CrossPoint Sync v2 layout & chapter offset fields
    spine               INT NOT NULL DEFAULT 0,
    start_page          INT NOT NULL DEFAULT 0,
    end_page            INT NOT NULL DEFAULT 0,
    pages               INT NOT NULL DEFAULT 1,
    start_word          INT NOT NULL DEFAULT 0,
    end_word            INT NOT NULL DEFAULT 0,
    words               INT NOT NULL DEFAULT 0,
    para                INT,
    chapter             TEXT NOT NULL DEFAULT '',
    text                TEXT NOT NULL DEFAULT '',
    created_at_unix     BIGINT NOT NULL DEFAULT 0,
    layout_signature    BIGINT NOT NULL DEFAULT 0,
    start_offset        BIGINT,
    end_offset          BIGINT,
    -- KOReader / Spine canonical annotation fields
    ko_key              TEXT,
    ko_datetime         TEXT,
    ko_datetime_updated TEXT,
    pos0                TEXT NOT NULL DEFAULT '',
    pos1                TEXT NOT NULL DEFAULT '',
    drawer              TEXT NOT NULL DEFAULT 'lighten',
    color               TEXT NOT NULL DEFAULT 'yellow',
    note                TEXT NOT NULL DEFAULT '',
    pageno              INT,
    unanchored          BOOLEAN NOT NULL DEFAULT FALSE,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (user_id, document_hash, clipping_id)
);

CREATE INDEX idx_annotations_user_book_rev ON annotations (user_id, book_id, revision) WHERE book_id IS NOT NULL;
CREATE INDEX idx_annotations_user_doc_rev  ON annotations (user_id, document_hash, revision);
CREATE INDEX idx_annotations_user_book_ko  ON annotations (user_id, book_id, ko_key) WHERE ko_key IS NOT NULL;

-- Canonical per-user bookmarks (CrossPoint bookmarks <-> KOReader dogears)
CREATE TABLE bookmarks (
    id              UUID PRIMARY KEY DEFAULT uuidv7(),
    user_id         UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    book_id         UUID REFERENCES books(id) ON DELETE CASCADE,
    document_hash   TEXT NOT NULL,
    bookmark_id     TEXT NOT NULL,
    revision        BIGINT NOT NULL DEFAULT nextval('sync_revision_seq'),
    deleted         BOOLEAN NOT NULL DEFAULT FALSE,
    xpath           TEXT NOT NULL DEFAULT '',
    percentage      DOUBLE PRECISION NOT NULL DEFAULT 0,
    summary         TEXT NOT NULL DEFAULT '',
    si              INT NOT NULL DEFAULT 0,
    pc              INT NOT NULL DEFAULT 0,
    pp              INT NOT NULL DEFAULT 0,
    name            TEXT NOT NULL DEFAULT '',
    vo              BIGINT,
    title           TEXT NOT NULL DEFAULT '',
    ko_key          TEXT,
    ko_datetime     TEXT,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (user_id, document_hash, bookmark_id)
);

CREATE INDEX idx_bookmarks_user_book_rev ON bookmarks (user_id, book_id, revision) WHERE book_id IS NOT NULL;
CREATE INDEX idx_bookmarks_user_doc_rev  ON bookmarks (user_id, document_hash, revision);
CREATE INDEX idx_bookmarks_user_book_ko  ON bookmarks (user_id, book_id, ko_key) WHERE ko_key IS NOT NULL;

-- Deduplicated reading sessions (CrossPoint /api/v1/stats/sessions)
CREATE TABLE reading_sessions (
    id                 UUID PRIMARY KEY DEFAULT uuidv7(),
    user_id            UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    book_id            UUID REFERENCES books(id) ON DELETE SET NULL,
    document_hash      TEXT NOT NULL,
    session_id         TEXT NOT NULL,
    device_id          TEXT NOT NULL DEFAULT '',
    started_at         TIMESTAMPTZ NOT NULL,
    ended_at           TIMESTAMPTZ NOT NULL,
    seconds            INT NOT NULL DEFAULT 0,
    utc_offset_minutes INT NOT NULL DEFAULT 0,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (user_id, session_id)
);

CREATE INDEX idx_reading_sessions_user_book ON reading_sessions (user_id, book_id, started_at DESC);
CREATE INDEX idx_reading_sessions_user_doc  ON reading_sessions (user_id, document_hash);

-- Per-device exchange state for KOReader plugin annotation/bookmark ack tracking
CREATE TABLE koreader_exchange_acks (
    user_id        UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    device_id      TEXT NOT NULL,
    book_id        UUID NOT NULL REFERENCES books(id) ON DELETE CASCADE,
    kind           TEXT NOT NULL CHECK (kind IN ('annotation', 'bookmark')),
    item_id        UUID NOT NULL,
    synced_version INT NOT NULL DEFAULT 1,
    deleted_ack    BOOLEAN NOT NULL DEFAULT FALSE,
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (user_id, device_id, book_id, kind, item_id)
);

-- +goose Down

DROP TABLE IF EXISTS koreader_exchange_acks;
DROP TABLE IF EXISTS reading_sessions;
DROP TABLE IF EXISTS bookmarks;
DROP TABLE IF EXISTS annotations;

ALTER TABLE unlinked_kosync_progress
    DROP COLUMN IF EXISTS authors_hint,
    DROP COLUMN IF EXISTS title_hint,
    DROP COLUMN IF EXISTS position_json;

ALTER TABLE reading_progress
    DROP COLUMN IF EXISTS context_snippet,
    DROP COLUMN IF EXISTS chapter_title,
    DROP COLUMN IF EXISTS true_percentage,
    DROP COLUMN IF EXISTS char_offset,
    DROP COLUMN IF EXISTS spine_index,
    DROP COLUMN IF EXISTS position_json;

ALTER TABLE books
    DROP COLUMN IF EXISTS locked_fields;

DROP SEQUENCE IF EXISTS sync_revision_seq;
