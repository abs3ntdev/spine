-- +goose Up
-- Only pre-upgrade submissions used shortened UUIDs. Remember collisions even
-- if a completed download is later deleted: its torrent can outlive the row.
ALTER TABLE downloads ADD COLUMN qbit_tag_kind TEXT NOT NULL DEFAULT 'full'
    CHECK (qbit_tag_kind IN ('full', 'legacy', 'ambiguous'));

WITH legacy AS (
    SELECT id, count(*) OVER (PARTITION BY left(id::text, 12)) AS owners
    FROM downloads
)
UPDATE downloads d
SET qbit_tag_kind = CASE WHEN legacy.owners = 1 THEN 'legacy' ELSE 'ambiguous' END
FROM legacy WHERE d.id = legacy.id;

CREATE TABLE download_imports (
    download_id UUID NOT NULL REFERENCES downloads(id) ON DELETE CASCADE,
    candidate_path TEXT NOT NULL CHECK (candidate_path <> ''),
    book_id UUID NOT NULL REFERENCES books(id) ON DELETE CASCADE,
    PRIMARY KEY (download_id, candidate_path)
);
CREATE INDEX idx_download_imports_book ON download_imports (book_id);

-- +goose Down
DROP TABLE download_imports;
ALTER TABLE downloads DROP COLUMN qbit_tag_kind;
