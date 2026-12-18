package library

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/abs3ntdev/spine/internal/model"
)

type seriesQuerier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

func fetchBookSeries(
	ctx context.Context,
	q seriesQuerier,
	ids []uuid.UUID,
) (map[uuid.UUID][]model.SeriesMembership, error) {
	result := make(map[uuid.UUID][]model.SeriesMembership, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	for _, id := range ids {
		result[id] = []model.SeriesMembership{}
	}
	rows, err := q.Query(ctx, `
		SELECT book_id, name, position, hardcover_id, identifier, featured, is_primary
		FROM ordered_book_series_entries WHERE book_id = ANY($1)
		ORDER BY book_id, is_primary DESC, ordinal, name`, ids)
	if err != nil {
		return nil, fmt.Errorf("fetch book series: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var m model.SeriesMembership
		if err := rows.Scan(
			&id,
			&m.Name,
			&m.Position,
			&m.HardcoverID,
			&m.Identifier,
			&m.Featured,
			&m.Primary,
		); err != nil {
			return nil, fmt.Errorf("scan book series: %w", err)
		}
		result[id] = append(result[id], m)
	}
	return result, rows.Err()
}

func loadBookSeries(ctx context.Context, q seriesQuerier, book *model.Book) error {
	byBook, err := fetchBookSeries(ctx, q, []uuid.UUID{book.ID})
	if err != nil {
		return err
	}
	setBookSeries(book, byBook[book.ID])
	return nil
}

// Use a fresh statement after FOR UPDATE: a writer may have committed new
// memberships while this transaction was waiting for the book row lock.
func (s *Service) lockBookWithSeries(ctx context.Context, id uuid.UUID) (pgx.Tx, *model.Book, error) {
	tx, book, err := s.lockBook(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	if err := loadBookSeries(ctx, tx, book); err != nil {
		_ = tx.Rollback(ctx)
		return nil, nil, err
	}
	return tx, book, nil
}

// The caller owns the book row lock (or just inserted it) and updates the
// legacy projection in the same transaction as the file revision.
func replaceBookSeries(ctx context.Context, tx pgx.Tx, book *model.Book) error {
	if _, err := tx.Exec(ctx, `DELETE FROM book_series WHERE book_id = $1`, book.ID); err != nil {
		return fmt.Errorf("remove book series: %w", err)
	}
	if len(book.Series) == 0 {
		return nil
	}

	// Insert shared definitions in a consistent order across concurrent books.
	// The second statement can see a conflicting insert committed by another writer.
	const input = `WITH input AS (
		SELECT name, hardcover_id, coalesce(identifier, '') AS identifier,
		       position, coalesce(featured, false) AS featured, ordinality
		FROM ROWS FROM (jsonb_to_recordset($1::jsonb) AS (
			name text, hardcover_id bigint, identifier text, position double precision, featured boolean
		)) WITH ORDINALITY
	) `
	_, err := tx.Exec(ctx, input+`
		INSERT INTO series (name, hardcover_id, identifier)
		SELECT name, hardcover_id, identifier FROM input ORDER BY name, hardcover_id, identifier
		ON CONFLICT DO NOTHING`, book.Series)
	if err != nil {
		return fmt.Errorf("insert series: %w", err)
	}
	tag, err := tx.Exec(
		ctx,
		input+`INSERT INTO book_series (book_id, series_id, position, featured, is_primary, ordinal)
		SELECT $2, s.id, i.position, i.featured, i.ordinality = 1, i.ordinality
		FROM input i JOIN series s ON s.name = i.name AND s.identifier = i.identifier
		    AND s.hardcover_id IS NOT DISTINCT FROM i.hardcover_id`,
		book.Series,
		book.ID,
	)
	if err != nil {
		return fmt.Errorf("insert book series: %w", err)
	}
	if tag.RowsAffected() != int64(len(book.Series)) {
		return fmt.Errorf("stored %d of %d book series", tag.RowsAffected(), len(book.Series))
	}
	return nil
}
