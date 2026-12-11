package library

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nullism/bqb"

	"github.com/abs3ntdev/spine/internal/model"
)

var nonSlugRe = regexp.MustCompile(`[^a-z0-9]+`)

// Slugify converts a shelf name into a URL-safe slug.
func Slugify(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	s = nonSlugRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if s == "" {
		return "shelf"
	}
	return s
}

// ListShelves returns all shelves owned by userID plus all shared shelves, with book counts.
func (s *Service) ListShelves(ctx context.Context, userID uuid.UUID) ([]model.Shelf, error) {
	q, args, err := bqb.New(
		`SELECT sh.id, sh.owner_user_id, sh.name, sh.slug, sh.is_shared,
		        COUNT(sb.book_id)::INT AS book_count, sh.created_at
		 FROM shelves sh
		 LEFT JOIN shelf_books sb ON sb.shelf_id = sh.id
		 WHERE sh.owner_user_id = ? OR sh.is_shared = TRUE
		 GROUP BY sh.id
		 ORDER BY sh.owner_user_id = ? DESC, LOWER(sh.name) ASC`,
		userID, userID,
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build list shelves query: %w", err)
	}

	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list shelves: %w", err)
	}
	defer rows.Close()

	shelves := make([]model.Shelf, 0)
	for rows.Next() {
		var sh model.Shelf
		if err := rows.Scan(
			&sh.ID, &sh.OwnerUserID, &sh.Name, &sh.Slug, &sh.IsShared, &sh.BookCount, &sh.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan shelf: %w", err)
		}
		shelves = append(shelves, sh)
	}
	return shelves, rows.Err()
}

// GetShelf returns a shelf visible to userID (owned by userID or shared).
func (s *Service) GetShelf(ctx context.Context, userID, shelfID uuid.UUID) (*model.Shelf, error) {
	q, args, err := bqb.New(
		`SELECT sh.id, sh.owner_user_id, sh.name, sh.slug, sh.is_shared,
		        (SELECT COUNT(*)::INT FROM shelf_books sb WHERE sb.shelf_id = sh.id) AS book_count,
		        sh.created_at
		 FROM shelves sh
		 WHERE sh.id = ? AND (sh.owner_user_id = ? OR sh.is_shared = TRUE)`,
		shelfID, userID,
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build get shelf query: %w", err)
	}

	var sh model.Shelf
	err = s.pool.QueryRow(ctx, q, args...).Scan(
		&sh.ID, &sh.OwnerUserID, &sh.Name, &sh.Slug, &sh.IsShared, &sh.BookCount, &sh.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrShelfNotFound
		}
		return nil, fmt.Errorf("get shelf: %w", err)
	}
	return &sh, nil
}

// CreateShelf creates a new shelf for userID.
func (s *Service) CreateShelf(ctx context.Context, userID uuid.UUID, name string, isShared bool) (*model.Shelf, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("shelf name is required")
	}

	baseSlug := Slugify(name)
	slug := baseSlug

	for attempt := 0; attempt < 5; attempt++ {
		if attempt > 0 {
			slug = fmt.Sprintf("%s-%d", baseSlug, attempt+1)
		}
		q, args, err := bqb.New(
			`INSERT INTO shelves (owner_user_id, name, slug, is_shared)
			 VALUES (?, ?, ?, ?)
			 RETURNING id, owner_user_id, name, slug, is_shared, created_at`,
			userID, name, slug, isShared,
		).ToPgsql()
		if err != nil {
			return nil, fmt.Errorf("build create shelf query: %w", err)
		}

		var sh model.Shelf
		err = s.pool.QueryRow(ctx, q, args...).Scan(
			&sh.ID, &sh.OwnerUserID, &sh.Name, &sh.Slug, &sh.IsShared, &sh.CreatedAt,
		)
		if err == nil {
			return &sh, nil
		}
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			continue
		}
		return nil, fmt.Errorf("create shelf: %w", err)
	}

	return nil, errors.New("could not allocate unique shelf slug")
}

// UpdateShelf updates a shelf's name and/or shared status. Only the owner or an admin may update.
func (s *Service) UpdateShelf(ctx context.Context, user *model.User, shelfID uuid.UUID, name *string, isShared *bool) (*model.Shelf, error) {
	sh, err := s.GetShelf(ctx, user.ID, shelfID)
	if err != nil {
		return nil, err
	}
	if sh.OwnerUserID != user.ID && user.Role != model.RoleAdmin {
		return nil, ErrForbidden
	}

	q := bqb.New(`UPDATE shelves SET`)
	first := true
	if name != nil {
		trimmed := strings.TrimSpace(*name)
		if trimmed != "" {
			if first {
				q.Space(`name = ?`, trimmed)
				first = false
			} else {
				q.Comma(`name = ?`, trimmed)
			}
			q.Comma(`slug = ?`, Slugify(trimmed))
		}
	}
	if isShared != nil {
		if first {
			q.Space(`is_shared = ?`, *isShared)
			first = false
		} else {
			q.Comma(`is_shared = ?`, *isShared)
		}
	}
	if first {
		return sh, nil
	}

	q.Space(`WHERE id = ?`, shelfID)
	q.Space(`RETURNING id, owner_user_id, name, slug, is_shared, created_at`)

	sqlStr, args, err := q.ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build update shelf query: %w", err)
	}

	var updated model.Shelf
	if err := s.pool.QueryRow(ctx, sqlStr, args...).Scan(
		&updated.ID, &updated.OwnerUserID, &updated.Name, &updated.Slug, &updated.IsShared, &updated.CreatedAt,
	); err != nil {
		return nil, fmt.Errorf("update shelf: %w", err)
	}
	updated.BookCount = sh.BookCount
	return &updated, nil
}

// DeleteShelf deletes a shelf owned by user (or any shelf if admin).
func (s *Service) DeleteShelf(ctx context.Context, user *model.User, shelfID uuid.UUID) error {
	sh, err := s.GetShelf(ctx, user.ID, shelfID)
	if err != nil {
		return err
	}
	if sh.OwnerUserID != user.ID && user.Role != model.RoleAdmin {
		return ErrForbidden
	}
	q, args, err := bqb.New(`DELETE FROM shelves WHERE id = ?`, shelfID).ToPgsql()
	if err != nil {
		return fmt.Errorf("build delete shelf query: %w", err)
	}
	_, err = s.pool.Exec(ctx, q, args...)
	if err != nil {
		return fmt.Errorf("delete shelf: %w", err)
	}
	return nil
}

// AddBookToShelf adds a book to a shelf visible to userID.
func (s *Service) AddBookToShelf(ctx context.Context, userID, shelfID, bookID uuid.UUID) error {
	if _, err := s.GetBook(ctx, bookID); err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		return addBookToShelfTx(ctx, tx, &userID, shelfID, bookID)
	})
}

func addBookToShelfTx(ctx context.Context, tx pgx.Tx, userID *uuid.UUID, shelfID, bookID uuid.UUID) error {
	if userID == nil || *userID == uuid.Nil {
		return ErrShelfNotFound
	}
	// Hold visibility through commit, even if the owner concurrently unshares the shelf.
	var id uuid.UUID
	err := tx.QueryRow(ctx, `SELECT id FROM shelves
		WHERE id = $1 AND (owner_user_id = $2 OR is_shared) FOR SHARE`, shelfID, *userID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrShelfNotFound
	}
	if err != nil {
		return fmt.Errorf("lock visible shelf: %w", err)
	}
	q, args, err := bqb.New(
		`INSERT INTO shelf_books (shelf_id, book_id, added_by)
		 VALUES (?, ?, ?)
		 ON CONFLICT (shelf_id, book_id) DO NOTHING`,
		id, bookID, *userID,
	).ToPgsql()
	if err != nil {
		return fmt.Errorf("build add book to shelf query: %w", err)
	}
	if _, err := tx.Exec(ctx, q, args...); err != nil {
		return fmt.Errorf("add book to shelf: %w", err)
	}
	return nil
}

// RemoveBookFromShelf removes a book from a shelf visible to userID.
func (s *Service) RemoveBookFromShelf(ctx context.Context, userID, shelfID, bookID uuid.UUID) error {
	if _, err := s.GetShelf(ctx, userID, shelfID); err != nil {
		return err
	}
	q, args, err := bqb.New(
		`DELETE FROM shelf_books WHERE shelf_id = ? AND book_id = ?`,
		shelfID, bookID,
	).ToPgsql()
	if err != nil {
		return fmt.Errorf("build remove book from shelf query: %w", err)
	}
	if _, err := s.pool.Exec(ctx, q, args...); err != nil {
		return fmt.Errorf("remove book from shelf: %w", err)
	}
	return nil
}
