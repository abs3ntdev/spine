-- +goose Up

CREATE INDEX IF NOT EXISTS idx_books_created_at_id ON books (created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_books_sort_title_id ON books (LOWER(sort_title), id);
CREATE INDEX IF NOT EXISTS idx_books_authors_sort_title ON books (LOWER(authors_text), LOWER(sort_title), id);
CREATE INDEX IF NOT EXISTS idx_books_unmatched_created ON books (created_at DESC, id DESC) WHERE hardcover_id IS NULL;
CREATE INDEX IF NOT EXISTS idx_reading_progress_user_status ON reading_progress (user_id, status, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_shelf_books_book_id ON shelf_books (book_id);
CREATE INDEX IF NOT EXISTS idx_progress_events_user_created ON progress_events (user_id, created_at DESC);

-- +goose Down

DROP INDEX IF EXISTS idx_progress_events_user_created;
DROP INDEX IF EXISTS idx_shelf_books_book_id;
DROP INDEX IF EXISTS idx_reading_progress_user_status;
DROP INDEX IF EXISTS idx_books_unmatched_created;
DROP INDEX IF EXISTS idx_books_authors_sort_title;
DROP INDEX IF EXISTS idx_books_sort_title_id;
DROP INDEX IF EXISTS idx_books_created_at_id;
