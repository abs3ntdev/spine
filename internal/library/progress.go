package library

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nullism/bqb"

	"github.com/abs3ntdev/spine/internal/model"
)

// SetManualProgress sets a user's reading progress explicitly from the web UI
// (bypassing the accidental-0% KOSync device guard since it is an explicit user action).
func (s *Service) SetManualProgress(
	ctx context.Context,
	userID, bookID uuid.UUID,
	percentage float64,
	explicitStatus string,
) (*model.ReadingProgress, error) {
	if _, err := s.GetBook(ctx, bookID); err != nil {
		return nil, err
	}

	if math.IsNaN(percentage) || percentage < 0 {
		percentage = 0
	}
	if percentage > 1 {
		percentage = 1
	}

	status := explicitStatus
	switch status {
	case model.ProgressStatusUnread:
		percentage = 0
	case model.ProgressStatusFinished:
		if percentage < 0.95 {
			percentage = 1.0
		}
	case model.ProgressStatusReading:
		// keep percentage as supplied
	default:
		switch {
		case percentage >= 0.95:
			status = model.ProgressStatusFinished
		case percentage > 0.01:
			status = model.ProgressStatusReading
		default:
			status = model.ProgressStatusUnread
		}
	}

	now := time.Now().UTC()
	var startedAt *time.Time
	var finishedAt *time.Time
	if status == model.ProgressStatusReading || status == model.ProgressStatusFinished {
		t := now
		startedAt = &t
	}
	if status == model.ProgressStatusFinished {
		t := now
		finishedAt = &t
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin set progress tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	q, args, err := bqb.New(
		`INSERT INTO reading_progress (user_id, book_id, percentage, progress_locator, device, device_id, status, started_at, finished_at, updated_at)
		 VALUES (?, ?, ?, '', 'Spine Web', 'web', ?, ?, ?, ?)
		 ON CONFLICT (user_id, book_id) DO UPDATE SET
		     percentage = EXCLUDED.percentage,
		     device = EXCLUDED.device,
		     device_id = EXCLUDED.device_id,
		     status = EXCLUDED.status,
		     started_at = CASE
		         WHEN EXCLUDED.status = 'unread' THEN NULL
		         ELSE COALESCE(reading_progress.started_at, EXCLUDED.started_at)
		     END,
		     finished_at = CASE
		         WHEN EXCLUDED.status = 'finished' THEN COALESCE(reading_progress.finished_at, EXCLUDED.finished_at)
		         ELSE NULL
		     END,
		     updated_at = EXCLUDED.updated_at
		 RETURNING user_id, book_id, percentage, progress_locator, device, device_id, status,
		           spine_index, char_offset, true_percentage, chapter_title, context_snippet,
		           started_at, finished_at, updated_at`,
		userID, bookID, percentage, status, startedAt, finishedAt, now,
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build set manual progress query: %w", err)
	}

	var rp model.ReadingProgress
	if err := tx.QueryRow(ctx, q, args...).Scan(
		&rp.UserID, &rp.BookID, &rp.Percentage, &rp.ProgressLocator,
		&rp.Device, &rp.DeviceID, &rp.Status,
		&rp.SpineIndex, &rp.CharOffset, &rp.TruePercentage, &rp.ChapterTitle, &rp.ContextSnippet,
		&rp.StartedAt, &rp.FinishedAt, &rp.UpdatedAt,
	); err != nil {
		return nil, fmt.Errorf("upsert manual progress: %w", err)
	}

	evQ, evArgs, err := bqb.New(
		`INSERT INTO progress_events (user_id, book_id, document_hash, device, device_id, percentage, progress_locator, accepted, reject_reason)
		 VALUES (?, ?, 'manual', 'Spine Web', 'web', ?, '', TRUE, '')`,
		userID, bookID, rp.Percentage,
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build manual progress event query: %w", err)
	}
	if _, err := tx.Exec(ctx, evQ, evArgs...); err != nil {
		return nil, fmt.Errorf("insert manual progress event: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit manual progress tx: %w", err)
	}
	return &rp, nil
}

// GetReadingProgress fetches a user's progress for a book, returning (nil, nil) if none exists.
func (s *Service) GetReadingProgress(ctx context.Context, userID, bookID uuid.UUID) (*model.ReadingProgress, error) {
	q, args, err := bqb.New(
		`SELECT user_id, book_id, percentage, progress_locator, device, device_id, status,
		        spine_index, char_offset, true_percentage, chapter_title, context_snippet,
		        started_at, finished_at, updated_at
		 FROM reading_progress WHERE user_id = ? AND book_id = ?`,
		userID, bookID,
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build get reading progress query: %w", err)
	}
	var rp model.ReadingProgress
	err = s.pool.QueryRow(ctx, q, args...).Scan(
		&rp.UserID, &rp.BookID, &rp.Percentage, &rp.ProgressLocator,
		&rp.Device, &rp.DeviceID, &rp.Status,
		&rp.SpineIndex, &rp.CharOffset, &rp.TruePercentage, &rp.ChapterTitle, &rp.ContextSnippet,
		&rp.StartedAt, &rp.FinishedAt, &rp.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get reading progress: %w", err)
	}
	return &rp, nil
}

// ListProgressEvents returns recent progress audit events for a user and book.
func (s *Service) ListProgressEvents(ctx context.Context, userID, bookID uuid.UUID, limit int) ([]model.ProgressEvent, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	q, args, err := bqb.New(
		`SELECT id, user_id, book_id, document_hash, device, device_id, percentage, progress_locator, accepted, reject_reason, created_at
		 FROM progress_events
		 WHERE user_id = ? AND book_id = ?
		 ORDER BY created_at DESC, id DESC
		 LIMIT ?`,
		userID, bookID, limit,
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build list progress events query: %w", err)
	}

	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list progress events: %w", err)
	}
	defer rows.Close()

	events := make([]model.ProgressEvent, 0)
	for rows.Next() {
		var ev model.ProgressEvent
		if err := rows.Scan(
			&ev.ID, &ev.UserID, &ev.BookID, &ev.DocumentHash, &ev.Device, &ev.DeviceID,
			&ev.Percentage, &ev.ProgressLocator, &ev.Accepted, &ev.RejectReason, &ev.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan progress event: %w", err)
		}
		events = append(events, ev)
	}
	return events, rows.Err()
}

// GetReadingLog returns books finished by userID in the given calendar year along with
// per-book and overall reading session totals for that year.
func (s *Service) GetReadingLog(ctx context.Context, userID uuid.UUID, year int) (*model.ReadingLog, error) {
	if year <= 0 {
		year = time.Now().UTC().Year()
	}

	booksQ, booksArgs, err := bqb.New(
		`SELECT b.id, b.hardcover_id, b.hardcover_edition_id, b.title, b.sort_title,
		        b.authors, b.authors_text, b.series_name, b.series_index, b.description,
		        b.tags, b.isbn13, b.published_year, b.page_count, b.cover_path,
		        b.locked_fields, b.metadata_rev, b.created_at, b.updated_at,
		        rp.user_id, rp.percentage, rp.progress_locator, rp.device, rp.device_id,
		        rp.status, rp.spine_index, rp.char_offset, rp.true_percentage,
		        rp.chapter_title, rp.context_snippet, rp.started_at, rp.finished_at, rp.updated_at,
		        COALESCE(rs.total_seconds, 0)::INT AS total_seconds,
		        COALESCE(rs.session_count, 0)::INT AS session_count
		 FROM reading_progress rp
		 JOIN books b ON b.id = rp.book_id
		 LEFT JOIN (
		     SELECT book_id, SUM(seconds) AS total_seconds, COUNT(*) AS session_count
		     FROM reading_sessions
		     WHERE user_id = ? AND book_id IS NOT NULL
		     GROUP BY book_id
		 ) rs ON rs.book_id = b.id
		 WHERE rp.user_id = ?
		   AND rp.status = ?
		   AND EXTRACT(YEAR FROM COALESCE(rp.finished_at, rp.updated_at)) = ?
		 ORDER BY COALESCE(rp.finished_at, rp.updated_at) DESC, b.id DESC`,
		userID, userID, model.ProgressStatusFinished, year,
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build reading log books query: %w", err)
	}

	rows, err := s.pool.Query(ctx, booksQ, booksArgs...)
	if err != nil {
		return nil, fmt.Errorf("query reading log books: %w", err)
	}
	defer rows.Close()

	books := make([]model.ReadingLogBook, 0)
	for rows.Next() {
		var (
			b           model.Book
			authorsJSON []byte
			rp          model.ReadingProgress
			item        model.ReadingLogBook
		)
		if err := rows.Scan(
			&b.ID, &b.HardcoverID, &b.HardcoverEditionID, &b.Title, &b.SortTitle,
			&authorsJSON, &b.AuthorsText, &b.SeriesName, &b.SeriesIndex, &b.Description,
			&b.Tags, &b.ISBN13, &b.PublishedYear, &b.PageCount, &b.CoverPath,
			&b.LockedFields, &b.MetadataRev, &b.CreatedAt, &b.UpdatedAt,
			&rp.UserID, &rp.Percentage, &rp.ProgressLocator, &rp.Device, &rp.DeviceID,
			&rp.Status, &rp.SpineIndex, &rp.CharOffset, &rp.TruePercentage,
			&rp.ChapterTitle, &rp.ContextSnippet, &rp.StartedAt, &rp.FinishedAt, &rp.UpdatedAt,
			&item.TotalSeconds, &item.SessionCount,
		); err != nil {
			return nil, fmt.Errorf("scan reading log row: %w", err)
		}
		if len(authorsJSON) > 0 {
			if err := json.Unmarshal(authorsJSON, &b.Authors); err != nil {
				b.Authors = []model.Author{}
			}
		}
		if b.Authors == nil {
			b.Authors = []model.Author{}
		}
		if b.Tags == nil {
			b.Tags = []string{}
		}
		if b.LockedFields == nil {
			b.LockedFields = []string{}
		}
		rp.BookID = b.ID
		item.Book = b
		item.ReadingProgress = rp
		books = append(books, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate reading log rows: %w", err)
	}

	totQ, totArgs, err := bqb.New(
		`SELECT COALESCE(SUM(seconds), 0)::INT, COUNT(*)::INT
		 FROM reading_sessions
		 WHERE user_id = ?
		   AND EXTRACT(YEAR FROM started_at) = ?`,
		userID, year,
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build reading log totals query: %w", err)
	}

	var totalSeconds, totalSessions int
	if err := s.pool.QueryRow(ctx, totQ, totArgs...).Scan(&totalSeconds, &totalSessions); err != nil {
		return nil, fmt.Errorf("query reading log totals: %w", err)
	}

	return &model.ReadingLog{
		Year:          year,
		FinishedCount: len(books),
		TotalSeconds:  totalSeconds,
		TotalSessions: totalSessions,
		Books:         books,
	}, nil
}
