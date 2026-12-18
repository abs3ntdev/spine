-- +goose Up
-- The legacy primary projection must round-trip the same float64 as a membership.
ALTER TABLE books ALTER COLUMN series_index TYPE DOUBLE PRECISION;

-- Share identical series without letting an edit to one book rename another
-- book's series or attach an external ID to an unrelated namesake.
CREATE TABLE series (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name TEXT NOT NULL CHECK (btrim(name) <> ''),
    hardcover_id BIGINT CHECK (hardcover_id > 0),
    identifier TEXT NOT NULL DEFAULT '',
    UNIQUE NULLS NOT DISTINCT (name, hardcover_id, identifier)
);

CREATE TABLE book_series (
    book_id UUID NOT NULL REFERENCES books(id) ON DELETE CASCADE,
    series_id BIGINT NOT NULL REFERENCES series(id),
    position DOUBLE PRECISION CHECK (position > '-Infinity' AND position < 'Infinity'),
    featured BOOLEAN NOT NULL DEFAULT FALSE,
    is_primary BOOLEAN NOT NULL DEFAULT FALSE,
    ordinal INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (book_id, series_id)
);
CREATE UNIQUE INDEX book_series_primary ON book_series (book_id) WHERE is_primary;
CREATE INDEX book_series_volumes ON book_series (series_id, position, book_id);

INSERT INTO series (name)
SELECT DISTINCT btrim(series_name) FROM books WHERE btrim(series_name) <> '';

INSERT INTO book_series (book_id, series_id, position, is_primary)
SELECT b.id, s.id, b.series_index, TRUE
FROM books b JOIN series s ON s.name = btrim(b.series_name);

-- Keep input order for EPUB round trips. Legacy writers may still insert books
-- with just a primary projection; never mix it into a real membership list.
CREATE VIEW ordered_book_series_entries AS
SELECT bs.book_id, s.name, bs.position, s.hardcover_id, s.identifier, bs.featured, bs.is_primary, bs.ordinal
FROM book_series bs JOIN series s ON s.id = bs.series_id
UNION ALL
SELECT b.id, btrim(b.series_name), b.series_index, NULL::BIGINT, ''::TEXT, FALSE, TRUE, 0
FROM books b
WHERE btrim(b.series_name) <> ''
  AND NOT EXISTS (SELECT FROM book_series bs WHERE bs.book_id = b.id);

CREATE VIEW book_series_entries AS
SELECT book_id, name, position, hardcover_id, identifier, featured, is_primary
FROM ordered_book_series_entries;

-- +goose Down
DROP VIEW book_series_entries;
DROP VIEW ordered_book_series_entries;
DROP TABLE book_series;
DROP TABLE series;
ALTER TABLE books ALTER COLUMN series_index TYPE NUMERIC(6,2);
