package library

import (
	"context"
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
		 RETURNING user_id, book_id, percentage, progress_locator, device, device_id, status, started_at, finished_at, updated_at`,
		userID, bookID, percentage, status, startedAt, finishedAt, now,
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build set manual progress query: %w", err)
	}

	var rp model.ReadingProgress
	if err := tx.QueryRow(ctx, q, args...).Scan(
		&rp.UserID, &rp.BookID, &rp.Percentage, &rp.ProgressLocator,
		&rp.Device, &rp.DeviceID, &rp.Status, &rp.StartedAt, &rp.FinishedAt, &rp.UpdatedAt,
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
		`SELECT user_id, book_id, percentage, progress_locator, device, device_id, status, started_at, finished_at, updated_at
		 FROM reading_progress WHERE user_id = ? AND book_id = ?`,
		userID, bookID,
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build get reading progress query: %w", err)
	}
	var rp model.ReadingProgress
	err = s.pool.QueryRow(ctx, q, args...).Scan(
		&rp.UserID, &rp.BookID, &rp.Percentage, &rp.ProgressLocator,
		&rp.Device, &rp.DeviceID, &rp.Status, &rp.StartedAt, &rp.FinishedAt, &rp.UpdatedAt,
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
