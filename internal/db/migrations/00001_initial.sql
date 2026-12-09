-- +goose Up

CREATE TABLE users (
    id UUID PRIMARY KEY DEFAULT uuidv7(),
    username TEXT UNIQUE NOT NULL,
    display_name TEXT NOT NULL,
    password_hash TEXT NOT NULL,
    role TEXT NOT NULL CHECK (role IN ('admin', 'member')),
    kosync_username TEXT UNIQUE NOT NULL,
    kosync_key_hash TEXT NOT NULL,
    opds_token TEXT UNIQUE NOT NULL,
    hardcover_token_enc BYTEA,
    hardcover_token_updated_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE sessions (
    id TEXT PRIMARY KEY,
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    expires_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE books (
    id UUID PRIMARY KEY DEFAULT uuidv7(),
    hardcover_id BIGINT UNIQUE,
    hardcover_edition_id BIGINT,
    title TEXT NOT NULL,
    sort_title TEXT NOT NULL,
    authors JSONB NOT NULL DEFAULT '[]'::jsonb,
    authors_text TEXT NOT NULL DEFAULT '',
    series_name TEXT,
    series_index NUMERIC(6,2),
    description TEXT NOT NULL DEFAULT '',
    tags TEXT[] NOT NULL DEFAULT '{}',
    isbn13 TEXT,
    published_year INT,
    page_count INT,
    cover_path TEXT NOT NULL DEFAULT '',
    metadata_rev INT NOT NULL DEFAULT 1,
    search_tsv TSVECTOR GENERATED ALWAYS AS (
        to_tsvector(
            'simple',
            coalesce(title, '') || ' ' || coalesce(authors_text, '') || ' ' || coalesce(series_name, '')
        )
    ) STORED,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE book_files (
    id UUID PRIMARY KEY DEFAULT uuidv7(),
    book_id UUID NOT NULL REFERENCES books(id) ON DELETE CASCADE,
    variant TEXT NOT NULL CHECK (variant IN ('standard', 'picco')),
    file_path TEXT NOT NULL,
    file_name TEXT NOT NULL,
    size_bytes BIGINT NOT NULL,
    sha256 TEXT NOT NULL,
    metadata_rev INT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (book_id, variant)
);

CREATE TABLE book_hashes (
    kosync_hash TEXT PRIMARY KEY,
    book_id UUID NOT NULL REFERENCES books(id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK (kind IN ('partial_md5', 'filename_md5')),
    variant TEXT NOT NULL,
    metadata_rev INT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE shelves (
    id UUID PRIMARY KEY DEFAULT uuidv7(),
    owner_user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    slug TEXT NOT NULL,
    is_shared BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (owner_user_id, slug)
);

CREATE TABLE shelf_books (
    shelf_id UUID NOT NULL REFERENCES shelves(id) ON DELETE CASCADE,
    book_id UUID NOT NULL REFERENCES books(id) ON DELETE CASCADE,
    added_by UUID REFERENCES users(id) ON DELETE SET NULL,
    added_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (shelf_id, book_id)
);

CREATE TABLE reading_progress (
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    book_id UUID NOT NULL REFERENCES books(id) ON DELETE CASCADE,
    percentage DOUBLE PRECISION NOT NULL DEFAULT 0,
    progress_locator TEXT NOT NULL DEFAULT '',
    device TEXT NOT NULL DEFAULT '',
    device_id TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'unread' CHECK (status IN ('unread', 'reading', 'finished')),
    started_at TIMESTAMPTZ,
    finished_at TIMESTAMPTZ,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (user_id, book_id)
);

CREATE TABLE unlinked_kosync_progress (
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    document_hash TEXT NOT NULL,
    percentage DOUBLE PRECISION NOT NULL DEFAULT 0,
    progress_locator TEXT NOT NULL DEFAULT '',
    device TEXT NOT NULL DEFAULT '',
    device_id TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (user_id, document_hash)
);

CREATE TABLE progress_events (
    id BIGSERIAL PRIMARY KEY,
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    book_id UUID REFERENCES books(id) ON DELETE SET NULL,
    document_hash TEXT NOT NULL,
    device TEXT NOT NULL DEFAULT '',
    device_id TEXT NOT NULL DEFAULT '',
    percentage DOUBLE PRECISION NOT NULL,
    progress_locator TEXT NOT NULL DEFAULT '',
    accepted BOOLEAN NOT NULL,
    reject_reason TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE downloads (
    id UUID PRIMARY KEY DEFAULT uuidv7(),
    requested_by UUID REFERENCES users(id) ON DELETE SET NULL,
    hardcover_id BIGINT,
    hardcover_edition_id BIGINT,
    hardcover_title TEXT NOT NULL DEFAULT '',
    release_title TEXT NOT NULL,
    indexer_name TEXT NOT NULL DEFAULT '',
    prowlarr_guid TEXT NOT NULL DEFAULT '',
    download_url TEXT NOT NULL DEFAULT '',
    qbit_hash TEXT NOT NULL DEFAULT '',
    target_shelf_id UUID REFERENCES shelves(id) ON DELETE SET NULL,
    status TEXT NOT NULL CHECK (status IN ('queued', 'downloading', 'importing', 'needs_review', 'completed', 'failed')),
    progress DOUBLE PRECISION NOT NULL DEFAULT 0,
    candidate_files JSONB NOT NULL DEFAULT '[]'::jsonb,
    book_id UUID REFERENCES books(id) ON DELETE SET NULL,
    error_message TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_sessions_user_id ON sessions (user_id);
CREATE INDEX idx_sessions_expires_at ON sessions (expires_at);
CREATE INDEX idx_books_search_tsv ON books USING GIN (search_tsv);
CREATE INDEX idx_books_series_name ON books (series_name);
CREATE INDEX idx_book_hashes_book_id ON book_hashes (book_id);
CREATE INDEX idx_reading_progress_user_updated ON reading_progress (user_id, updated_at DESC);
CREATE INDEX idx_progress_events_user_book_created ON progress_events (user_id, book_id, created_at DESC);
CREATE INDEX idx_downloads_status ON downloads (status);
CREATE INDEX idx_downloads_qbit_hash ON downloads (qbit_hash);

-- +goose Down

DROP TABLE IF EXISTS downloads;
DROP TABLE IF EXISTS progress_events;
DROP TABLE IF EXISTS unlinked_kosync_progress;
DROP TABLE IF EXISTS reading_progress;
DROP TABLE IF EXISTS shelf_books;
DROP TABLE IF EXISTS shelves;
DROP TABLE IF EXISTS book_hashes;
DROP TABLE IF EXISTS book_files;
DROP TABLE IF EXISTS books;
DROP TABLE IF EXISTS sessions;
DROP TABLE IF EXISTS users;
