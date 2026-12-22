-- +goose Up
-- A sideload can be rated before it is linked. A later clear must also
-- supersede any ratings stored under the book's earlier hashes.
CREATE TABLE document_ratings (
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    document_hash TEXT NOT NULL,
    rating NUMERIC(3,2) CHECK (rating BETWEEN 0.5 AND 5),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (user_id, document_hash)
);

-- +goose Down
DROP TABLE document_ratings;
