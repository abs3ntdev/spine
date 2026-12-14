package library

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/abs3ntdev/spine/internal/model"
)

// OPDSSeries omits the per-user progress and cover aggregation of ListSeries.
type OPDSSeries struct {
	Name      string
	BookCount int
}

func (s *Service) ListOPDSSeries(ctx context.Context, limit, offset int) ([]OPDSSeries, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT series_name, count(*) FROM books
		WHERE series_name <> ''
		GROUP BY series_name
		ORDER BY lower(series_name), series_name
		LIMIT $1 OFFSET $2`, limit, offset)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[OPDSSeries])
}

// ListOPDSShelves pages visible shelves before counting their books. Shared
// shelves can have identical names, so use id to break ties between pages.
func (s *Service) ListOPDSShelves(ctx context.Context, userID uuid.UUID, limit, offset int) ([]model.Shelf, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT sh.id, sh.owner_user_id, sh.name, sh.slug, sh.is_shared,
		       (SELECT count(*) FROM shelf_books sb WHERE sb.shelf_id = sh.id), sh.created_at
		FROM shelves sh
		WHERE sh.owner_user_id = $1 OR sh.is_shared
		ORDER BY (sh.owner_user_id = $1) DESC, lower(sh.name), sh.id
		LIMIT $2 OFFSET $3`, userID, limit, offset)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[model.Shelf])
}
