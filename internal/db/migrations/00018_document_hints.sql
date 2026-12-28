-- +goose Up
-- A reader may upload a name without ever syncing a position.
CREATE TABLE document_hints (
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    document_hash TEXT NOT NULL,
    filename TEXT NOT NULL,
    title TEXT,
    authors TEXT,
    PRIMARY KEY (user_id, document_hash)
);

-- +goose Down
DROP TABLE document_hints;
