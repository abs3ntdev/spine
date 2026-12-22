package library

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"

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
	if math.IsNaN(percentage) || percentage < 0 {
		percentage = 0
	}
	if percentage > 1 {
		percentage = 1
	}

	status := explicitStatus
	switch status {
	case model.ProgressStatusOnHold:
		// The upsert retains the position, if one exists.
	case model.ProgressStatusUnread:
		percentage = 0
	case model.ProgressStatusFinished:
		if percentage < 0.95 {
			percentage = 1.0
		}
	case model.ProgressStatusReading:
		if percentage == 1 {
			percentage = 0.05
		}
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

	updated, err := s.setWebProgress(ctx, userID, []uuid.UUID{bookID}, status, &percentage)
	if err != nil {
		return nil, err
	}
	if len(updated) == 0 {
		return nil, ErrBookNotFound
	}
	return &updated[0], nil
}

// SetBulkStatus changes only existing books, retaining in-progress percentages for reading.
func (s *Service) SetBulkStatus(
	ctx context.Context, userID uuid.UUID, bookIDs []uuid.UUID, status string,
) ([]model.ReadingProgress, error) {
	return s.setWebProgress(ctx, userID, bookIDs, status, nil)
}

// Lock books in stable order before writing progress. The event and the new
// percentage come from the same upsert, even when a bulk request skips IDs.
func (s *Service) setWebProgress(
	ctx context.Context, userID uuid.UUID, bookIDs []uuid.UUID, status string, percentage *float64,
) ([]model.ReadingProgress, error) {
	rows, err := s.pool.Query(ctx, `WITH changed AS (
		 INSERT INTO reading_progress (user_id, book_id, percentage, device, device_id, status, started_at, finished_at, updated_at)
		 SELECT $1, id, COALESCE($4::float8, CASE $3 WHEN 'finished' THEN 1 WHEN 'reading' THEN 0.05 ELSE 0 END),
		        'Spine Web', 'web', $3, CASE WHEN $3 <> 'unread' THEN now() END,
		        CASE WHEN $3 = 'finished' THEN now() END, clock_timestamp()
		 FROM books WHERE id = ANY($2) ORDER BY id FOR NO KEY UPDATE
		 ON CONFLICT (user_id, book_id) DO UPDATE SET
		     -- A pause or resume keeps the device's entire position. Explicit
		     -- moves while reading and restarts still replace stale locators.
		     (percentage, progress_locator, position_json, device, device_id,
		      spine_index, char_offset, true_percentage, chapter_title, context_snippet) = (
		         SELECT p.percentage, p.progress_locator, p.position_json, p.device, p.device_id,
		                p.spine_index, p.char_offset, p.true_percentage, p.chapter_title, p.context_snippet
		         FROM (SELECT (CASE
		             WHEN $3 = 'on_hold' THEN reading_progress
		             WHEN $3 = 'reading' AND reading_progress.status = 'on_hold' THEN reading_progress
		             WHEN $4 IS NULL AND $3 = 'reading' AND reading_progress.status = 'reading' THEN reading_progress
		             ELSE EXCLUDED END).*) AS p
		     ),
		     koreader_held_until = CASE WHEN $3 <> 'on_hold' THEN reading_progress.koreader_held_until END,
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
		           started_at, finished_at, updated_at,
		           new.status = 'on_hold' OR (new.status = 'reading' AND old.status IS NOT DISTINCT FROM 'on_hold') AS hold_only
		), logged AS (
		 INSERT INTO progress_events (user_id, book_id, document_hash, device, device_id,
		                              percentage, progress_locator, accepted, reject_reason)
		 SELECT user_id, book_id, 'manual', device, device_id, percentage, progress_locator, TRUE, '' FROM changed
		) SELECT * FROM changed`, userID, bookIDs, status, percentage)
	if err != nil {
		return nil, fmt.Errorf("set web progress: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[model.ReadingProgress])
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

func (s *Service) finishedBooks(
	ctx context.Context, userID uuid.UUID, year int, timezone string,
) ([]model.ReadingLogBook, error) {
	rows, err := s.pool.Query(
		ctx,
		`WITH finished AS (
		    SELECT *, COALESCE(
		        CASE WHEN finished_at = koreader_finished_at THEN koreader_finished_on END,
		        (COALESCE(finished_at, updated_at) AT TIME ZONE $2)::date
		    ) AS finished_on
		    FROM reading_progress WHERE user_id = $1 AND status = 'finished'
		 )
		 SELECT b.id, b.hardcover_id, b.hardcover_edition_id, b.title, b.sort_title,
		        b.authors, b.authors_text, b.series_name, b.series_index, b.description,
		        b.tags, b.isbn13, b.published_year, b.page_count, b.cover_path,
		        b.locked_fields, b.metadata_rev, b.created_at, b.updated_at,
		        rp.user_id, rp.percentage, rp.progress_locator, rp.device, rp.device_id,
		        rp.status, rp.spine_index, rp.char_offset, rp.true_percentage,
		        rp.chapter_title, rp.context_snippet, rp.started_at, rp.finished_at, rp.updated_at,
		        to_char(rp.finished_on, 'YYYY-MM-DD')
		 FROM finished rp
		 JOIN books b ON b.id = rp.book_id
		 WHERE EXTRACT(YEAR FROM rp.finished_on) = $3::int
		 ORDER BY rp.finished_on DESC, COALESCE(rp.finished_at, rp.updated_at) DESC, b.id DESC`,
		userID,
		timezone,
		year,
	)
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
			&item.FinishedOn,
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
	return books, nil
}
