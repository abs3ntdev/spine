-- +goose Up

-- Keep a cursor index. The two existing position tables remain the source
-- of truth, including for manual changes, imports, and EPUB re-anchoring.
CREATE TABLE progress_feed (
    user_id UUID NOT NULL,
    book_id UUID,
    document_hash TEXT,
    revision BIGINT NOT NULL,
    merge_revision BIGINT NOT NULL DEFAULT 0,
    CHECK ((book_id IS NULL) <> (document_hash IS NULL)),
    UNIQUE NULLS NOT DISTINCT (user_id, book_id, document_hash)
);
CREATE INDEX progress_feed_page ON progress_feed (user_id, revision);
CREATE INDEX progress_feed_book ON progress_feed (book_id) WHERE book_id IS NOT NULL;
CREATE INDEX progress_hash_lookup ON book_hashes (lower(kosync_hash));
CREATE INDEX progress_sideload_lookup ON unlinked_kosync_progress (user_id, lower(document_hash), updated_at DESC);

-- A bare nextval() could commit revision N+1 while N is still invisible.
-- Serialize only the deferred index changes at commit, after the application
-- has taken its hash/book locks. Readers never wait on the counter.
CREATE TABLE progress_feed_clock (revision BIGINT NOT NULL);

-- +goose StatementBegin
CREATE FUNCTION index_progress_change() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    rev BIGINT;
    book UUID;
    doc TEXT;
BEGIN
    IF TG_OP = 'UPDATE' AND OLD IS NOT DISTINCT FROM NEW THEN
        RETURN NULL;
    END IF;
    UPDATE progress_feed_clock SET revision = revision + 1 RETURNING revision INTO rev;

    IF TG_TABLE_NAME = 'book_hashes' THEN
        -- Alias changes also affect users whose current position didn't move.
        -- Moving a hash between two books must not tie their page cursors.
        IF TG_OP = 'UPDATE' AND OLD.book_id <> NEW.book_id THEN
            UPDATE progress_feed SET revision = rev, merge_revision = rev WHERE book_id = OLD.book_id;
            UPDATE progress_feed_clock SET revision = revision + 1 RETURNING revision INTO rev;
        END IF;
        UPDATE progress_feed SET revision = rev, merge_revision = rev
        WHERE book_id = coalesce(NEW.book_id, OLD.book_id);
        RETURN NULL;
    END IF;

    IF TG_TABLE_NAME = 'reading_progress' THEN
        IF TG_OP = 'DELETE' THEN
            DELETE FROM progress_feed WHERE user_id = OLD.user_id AND book_id = OLD.book_id;
            RETURN NULL;
        END IF;
        book := NEW.book_id;
    ELSE
        IF TG_OP = 'DELETE' THEN
            DELETE FROM progress_feed WHERE user_id = OLD.user_id AND document_hash = OLD.document_hash;
            -- Linking ends with this delete, even if the sideload won and
            -- replaced the book's position, or the alias already existed.
            UPDATE progress_feed f SET revision = rev, merge_revision = rev
            FROM book_hashes h WHERE f.user_id = OLD.user_id AND f.book_id = h.book_id
              AND lower(h.kosync_hash) = lower(OLD.document_hash);
            RETURN NULL;
        END IF;
        doc := NEW.document_hash;
    END IF;

    INSERT INTO progress_feed (user_id, book_id, document_hash, revision)
    VALUES (NEW.user_id, book, doc, rev)
    ON CONFLICT (user_id, book_id, document_hash) DO UPDATE SET revision = EXCLUDED.revision;
    RETURN NULL;
END $$;
-- +goose StatementEnd

CREATE CONSTRAINT TRIGGER linked_progress_feed AFTER INSERT OR UPDATE OR DELETE ON reading_progress
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION index_progress_change();
CREATE CONSTRAINT TRIGGER unlinked_progress_feed AFTER INSERT OR UPDATE OR DELETE ON unlinked_kosync_progress
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION index_progress_change();
CREATE CONSTRAINT TRIGGER alias_progress_feed AFTER INSERT OR UPDATE OR DELETE ON book_hashes
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION index_progress_change();

INSERT INTO progress_feed (user_id, book_id, document_hash, revision)
SELECT user_id, book_id, document_hash, row_number() OVER (ORDER BY updated_at, user_id, book_id, document_hash)
FROM (
    SELECT user_id, book_id, NULL::text AS document_hash, updated_at FROM reading_progress
    UNION ALL
    SELECT user_id, NULL, document_hash, updated_at FROM unlinked_kosync_progress
) positions;
INSERT INTO progress_feed_clock SELECT count(*) FROM progress_feed;

-- +goose Down
DROP TRIGGER alias_progress_feed ON book_hashes;
DROP TRIGGER unlinked_progress_feed ON unlinked_kosync_progress;
DROP TRIGGER linked_progress_feed ON reading_progress;
DROP FUNCTION index_progress_change();
DROP TABLE progress_feed_clock, progress_feed;
DROP INDEX progress_hash_lookup, progress_sideload_lookup;
