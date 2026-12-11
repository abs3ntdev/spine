-- +goose Up
CREATE TABLE download_imports (
    download_id UUID NOT NULL REFERENCES downloads(id) ON DELETE CASCADE,
    candidate_path TEXT NOT NULL CHECK (candidate_path <> ''),
    book_id UUID NOT NULL REFERENCES books(id) ON DELETE CASCADE,
    PRIMARY KEY (download_id, candidate_path)
);
CREATE INDEX idx_download_imports_book ON download_imports (book_id);

-- +goose Down
DROP TABLE download_imports;
