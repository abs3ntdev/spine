package library

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nullism/bqb"

	"github.com/abs3ntdev/spine/internal/epub"
	"github.com/abs3ntdev/spine/internal/model"
)

// LockSyncHash serializes first writes even without a progress row. Take it
// before resolving the hash so a concurrent link cannot strand a new write.
func LockSyncHash(ctx context.Context, tx pgx.Tx, hash string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(lower($1), 0))`, hash)
	return err
}

// LockSyncBook orders all aliases of a book, including web edits and EPUB
// replacement (which updates books). Lock before reading state or calling
// nextval: a higher revision must not commit ahead of an invisible lower one.
func LockSyncBook(ctx context.Context, tx pgx.Tx, bookID uuid.UUID) error {
	_, err := tx.Exec(ctx, `SELECT id FROM books WHERE id=$1 FOR NO KEY UPDATE`, bookID)
	return err
}

func (s *Service) withBookSync(ctx context.Context, bookID uuid.UUID, write func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := LockSyncBook(ctx, tx, bookID); err != nil {
			return err
		}
		return write(tx)
	})
}

// ReanchorLinkedAnnotations runs under the link transaction's book lock. Use
// a savepoint so a failed best-effort reanchor doesn't abort the link.
func ReanchorLinkedAnnotations(ctx context.Context, tx pgx.Tx, userID, bookID uuid.UUID) error {
	return pgx.BeginFunc(ctx, tx, func(tx pgx.Tx) error {
		var path string
		err := tx.QueryRow(ctx, `SELECT file_path FROM book_files WHERE book_id=$1 AND variant='standard'`, bookID).Scan(&path)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		dom, err := epub.OpenBookDOM(path)
		if err != nil {
			return err
		}
		_, _, err = reanchorAnnotationsTx(ctx, tx, dom, bookID, &userID, true)
		return err
	})
}

const bookAnnotationSelectCols = `
	id, user_id, book_id, document_hash, clipping_id, revision, version, deleted,
	spine, start_page, end_page, pages, start_word, end_word, words, para,
	chapter, text, created_at_unix, layout_signature, start_offset, end_offset,
	ko_key, ko_datetime, ko_datetime_updated, pos0, pos1, drawer, color, note,
	pageno, unanchored, created_at, updated_at`

func scanBookAnnotation(row rowScanner) (model.Annotation, error) {
	var a model.Annotation
	err := row.Scan(
		&a.ID, &a.UserID, &a.BookID, &a.DocumentHash, &a.ClippingID, &a.Revision, &a.Version, &a.Deleted,
		&a.Spine, &a.StartPage, &a.EndPage, &a.Pages, &a.StartWord, &a.EndWord, &a.Words, &a.Para,
		&a.Chapter, &a.Text, &a.CreatedAtUnix, &a.LayoutSignature, &a.StartOffset, &a.EndOffset,
		&a.KOKey, &a.KODatetime, &a.KODatetimeUpdated, &a.Pos0, &a.Pos1, &a.Drawer, &a.Color, &a.Note,
		&a.PageNo, &a.Unanchored, &a.CreatedAt, &a.UpdatedAt,
	)
	return a, err
}

// ListBookAnnotations returns all live annotations/highlights for a user on a book.
func (s *Service) ListBookAnnotations(ctx context.Context, userID, bookID uuid.UUID) ([]model.Annotation, error) {
	if _, err := s.GetBook(ctx, bookID); err != nil {
		return nil, err
	}

	q, args, err := bqb.New(
		`SELECT `+bookAnnotationSelectCols+`
		 FROM annotations
		 WHERE user_id = ? AND book_id = ? AND deleted = FALSE
		 ORDER BY spine ASC, COALESCE(start_offset, 0) ASC, created_at ASC`,
		userID, bookID,
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build list book annotations query: %w", err)
	}

	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list book annotations: %w", err)
	}
	defer rows.Close()

	out := make([]model.Annotation, 0)
	for rows.Next() {
		a, err := scanBookAnnotation(rows)
		if err != nil {
			return nil, fmt.Errorf("scan book annotation: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// UpdateBookAnnotation updates note and/or color on a user's annotation, bumping version and revision.
func (s *Service) UpdateBookAnnotation(
	ctx context.Context,
	userID, bookID, annID uuid.UUID,
	note, color *string,
) (*model.Annotation, error) {
	nowDT := time.Now().UTC().Format("2006-01-02 15:04:05")
	q := bqb.New(`UPDATE annotations SET version = version + 1, revision = nextval('sync_revision_seq'), ko_datetime_updated = ?, updated_at = NOW()`, nowDT)
	if note != nil {
		q.Comma(`note = ?`, *note)
	}
	if color != nil {
		c := strings.TrimSpace(*color)
		if c == "" {
			c = "yellow"
		}
		q.Comma(`color = ?`, c)
	}
	q.Space(`WHERE id = ? AND user_id = ? AND book_id = ? AND deleted = FALSE RETURNING `+bookAnnotationSelectCols, annID, userID, bookID)

	sqlStr, args, err := q.ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build update annotation query: %w", err)
	}

	var a model.Annotation
	err = s.withBookSync(ctx, bookID, func(tx pgx.Tx) error {
		var scanErr error
		a, scanErr = scanBookAnnotation(tx.QueryRow(ctx, sqlStr, args...))
		return scanErr
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrAnnotationNotFound
		}
		return nil, fmt.Errorf("update annotation: %w", err)
	}
	return &a, nil
}

// DeleteBookAnnotation soft-deletes a user's annotation and bumps sync_revision_seq so devices remove it.
func (s *Service) DeleteBookAnnotation(ctx context.Context, userID, bookID, annID uuid.UUID) error {
	q, args, err := bqb.New(
		`UPDATE annotations
		 SET deleted = TRUE,
		     text = '',
		     chapter = '',
		     note = '',
		     version = version + 1,
		     revision = nextval('sync_revision_seq'),
		     updated_at = NOW()
		 WHERE id = ? AND user_id = ? AND book_id = ? AND deleted = FALSE`,
		annID, userID, bookID,
	).ToPgsql()
	if err != nil {
		return fmt.Errorf("build delete annotation query: %w", err)
	}
	return s.withBookSync(ctx, bookID, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, q, args...)
		if err != nil {
			return fmt.Errorf("delete annotation: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrAnnotationNotFound
		}
		return nil
	})
}

// ListBookBookmarks returns all live bookmarks for a user on a book.
func (s *Service) ListBookBookmarks(ctx context.Context, userID, bookID uuid.UUID) ([]model.Bookmark, error) {
	if _, err := s.GetBook(ctx, bookID); err != nil {
		return nil, err
	}

	q, args, err := bqb.New(
		`SELECT id, user_id, book_id, document_hash, bookmark_id, revision, deleted,
		        xpath, percentage, summary, si, pc, pp, name, vo, title,
		        ko_key, ko_datetime, created_at, updated_at
		 FROM bookmarks
		 WHERE user_id = ? AND book_id = ? AND deleted = FALSE
		 ORDER BY si ASC, percentage ASC, created_at ASC`,
		userID, bookID,
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build list book bookmarks query: %w", err)
	}

	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list book bookmarks: %w", err)
	}
	defer rows.Close()

	out := make([]model.Bookmark, 0)
	for rows.Next() {
		var b model.Bookmark
		if err := rows.Scan(
			&b.ID, &b.UserID, &b.BookID, &b.DocumentHash, &b.BookmarkID, &b.Revision, &b.Deleted,
			&b.XPath, &b.Percentage, &b.Summary, &b.SI, &b.PC, &b.PP, &b.Name, &b.VO, &b.Title,
			&b.KOKey, &b.KODatetime, &b.CreatedAt, &b.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan book bookmark: %w", err)
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// DeleteBookBookmark soft-deletes a user's bookmark and bumps sync_revision_seq so devices remove it.
func (s *Service) DeleteBookBookmark(ctx context.Context, userID, bookID, bmID uuid.UUID) error {
	q, args, err := bqb.New(
		`UPDATE bookmarks
		 SET deleted = TRUE,
		     xpath = '',
		     summary = '',
		     name = '',
		     title = '',
		     vo = NULL,
		     revision = nextval('sync_revision_seq'),
		     updated_at = NOW()
		 WHERE id = ? AND user_id = ? AND book_id = ? AND deleted = FALSE`,
		bmID, userID, bookID,
	).ToPgsql()
	if err != nil {
		return fmt.Errorf("build delete bookmark query: %w", err)
	}
	return s.withBookSync(ctx, bookID, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, q, args...)
		if err != nil {
			return fmt.Errorf("delete bookmark: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrBookmarkNotFound
		}
		return nil
	})
}

// ListBookSessions returns reading sessions and aggregate summary statistics for a user on a book.
func (s *Service) ListBookSessions(ctx context.Context, userID, bookID uuid.UUID) ([]model.ReadingSession, model.ReadingStatsSummary, error) {
	if _, err := s.GetBook(ctx, bookID); err != nil {
		return nil, model.ReadingStatsSummary{}, err
	}

	q, args, err := bqb.New(
		`SELECT id, user_id, book_id, document_hash, session_id, device_id,
		        started_at, ended_at, seconds, utc_offset_minutes, created_at
		 FROM reading_sessions
		 WHERE user_id = ? AND book_id = ?
		 ORDER BY started_at DESC, created_at DESC`,
		userID, bookID,
	).ToPgsql()
	if err != nil {
		return nil, model.ReadingStatsSummary{}, fmt.Errorf("build list book sessions query: %w", err)
	}

	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, model.ReadingStatsSummary{}, fmt.Errorf("list book sessions: %w", err)
	}
	defer rows.Close()

	sessions := make([]model.ReadingSession, 0)
	var summary model.ReadingStatsSummary
	for rows.Next() {
		var rs model.ReadingSession
		if err := rows.Scan(
			&rs.ID, &rs.UserID, &rs.BookID, &rs.DocumentHash, &rs.SessionID, &rs.DeviceID,
			&rs.StartedAt, &rs.EndedAt, &rs.Seconds, &rs.UTCOffsetMinutes, &rs.CreatedAt,
		); err != nil {
			return nil, model.ReadingStatsSummary{}, fmt.Errorf("scan reading session: %w", err)
		}
		sessions = append(sessions, rs)
		summary.TotalSeconds += rs.Seconds
		summary.SessionCount++
		if summary.LastSessionAt == nil || rs.EndedAt.After(*summary.LastSessionAt) {
			t := rs.EndedAt
			summary.LastSessionAt = &t
		}
	}
	if err := rows.Err(); err != nil {
		return nil, model.ReadingStatsSummary{}, err
	}
	if err := s.addPageStats(ctx, userID, bookID, &summary); err != nil {
		return nil, model.ReadingStatsSummary{}, fmt.Errorf("list book page timers: %w", err)
	}
	return sessions, summary, nil
}

func (s *Service) addPageStats(
	ctx context.Context,
	userID, bookID uuid.UUID,
	summary *model.ReadingStatsSummary,
) error {
	// KOReader's v1 history encoded hash:page:total:start in session IDs.
	// Collapse copies across devices, aliases and protocols by the same visit
	// key, preferring the native timer's offset when durations agree.
	rows, err := s.pool.Query(
		ctx,
		`WITH timers AS (
		    SELECT started_at, page, total_pages, duration, utc_offset_minutes, true AS native
		    FROM koreader_page_stats WHERE user_id=$1 AND book_id=$2
		    UNION ALL
		    SELECT started_at, split_part(session_id, ':', 2)::int, split_part(session_id, ':', 3)::int,
		           seconds, utc_offset_minutes, false
		    FROM reading_sessions WHERE user_id=$1 AND book_id=$2 AND seconds > 0
		      AND device_id='koreader-history' AND session_id ~ '^[a-f0-9]{32}:[0-9]{1,7}:[0-9]{1,7}:[0-9]+$'
		 )
		 SELECT DISTINCT ON (started_at, page, total_pages) started_at, duration, utc_offset_minutes
		 FROM timers ORDER BY started_at, page, total_pages, duration DESC, native DESC, utc_offset_minutes`,
		userID, bookID,
	)
	if err != nil {
		return err
	}
	defer rows.Close()

	days := make(map[int64]*model.DailyPageStats)
	dayAt := func(local int64) *model.DailyPageStats {
		midnight := local - local%86400
		if days[midnight] == nil {
			date := time.Unix(midnight, 0).UTC().Format(time.DateOnly)
			days[midnight] = &model.DailyPageStats{Date: date}
		}
		return days[midnight]
	}
	var coveredUntil int64
	for rows.Next() {
		var start time.Time
		var duration, minutes int64
		if err := rows.Scan(&start, &duration, &minutes); err != nil {
			return err
		}
		offset := minutes * 60
		dayAt(start.Unix()+offset).Pages++
		summary.PagesRead++

		// Union the intervals on the absolute clock before splitting the
		// uncovered time at local midnight. Even nested timers count visits.
		end := start.Unix() + duration
		for at := max(start.Unix(), coveredUntil); at < end; {
			local := at + offset
			seconds := min(end-at, 86400-local%86400)
			dayAt(local).Seconds += int(seconds)
			summary.PageSeconds += int(seconds)
			at += seconds
		}
		coveredUntil = max(coveredUntil, end)
	}
	summary.DailyPages = make([]model.DailyPageStats, 0, len(days))
	for _, date := range slices.Sorted(maps.Keys(days)) {
		summary.DailyPages = append(summary.DailyPages, *days[date])
	}
	return rows.Err()
}
