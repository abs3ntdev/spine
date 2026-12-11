package library

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/abs3ntdev/spine/internal/epub"
	"github.com/abs3ntdev/spine/internal/model"
)

// Serialize all writers for one book, including Picco generation, before
// reading any revision or path. Use the same connection for all locked reads.
func (s *Service) lockBook(ctx context.Context, bookID uuid.UUID) (pgx.Tx, *model.Book, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("begin storage transaction: %w", err)
	}
	book, err := readBook(tx.QueryRow(ctx, selectBook+" FOR UPDATE", bookID))
	if err != nil {
		_ = tx.Rollback(ctx)
		return nil, nil, err
	}
	return tx, book, nil
}

// The database pointer is the publication boundary. Writers only touch files
// they reserved exclusively; a rollback never needs to restore live bytes.
type storageChange struct {
	s       *Service
	staged  []string
	retired []string
}

func (c *storageChange) create(dir, pattern string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return nil, err
	}
	c.staged = append(c.staged, f.Name())
	return f, nil
}

func (c *storageChange) discard() {
	for _, path := range c.staged {
		c.s.removeFile(path)
	}
}

func (c *storageChange) commit(ctx context.Context, tx pgx.Tx) error {
	if err := tx.Commit(ctx); err != nil {
		// A lost COMMIT response can mean the new paths are already live.
		// Only discard them on a definite rollback or server rejection.
		var pgErr *pgconn.PgError
		if !errors.Is(err, pgx.ErrTxCommitRollback) && !errors.As(err, &pgErr) && !pgconn.SafeToRetry(err) {
			c.staged = nil
		}
		return err
	}
	c.staged = nil
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	for _, path := range c.retired {
		if path != "" {
			c.s.removeUnreferenced(cleanupCtx, path)
		}
	}
	return nil
}

func (s *Service) removeFile(path string) {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		s.log.Warn("remove managed file", "path", path, "error", err)
	}
}

// Legacy rows can share a path after a filename collision. New writes never
// reuse those paths, so once the last reference is gone it is safe to unlink.
func (s *Service) removeUnreferenced(ctx context.Context, path string) {
	rel, err := filepath.Rel(s.cfg.CoversDir, path)
	if err != nil {
		rel = path
	}
	var used bool
	err = s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM book_files WHERE file_path = $1)
		OR EXISTS (SELECT FROM books WHERE cover_path IN ($1, $2))`, path, rel).Scan(&used)
	if err != nil {
		s.log.Warn("check managed file references", "path", path, "error", err)
		return
	}
	if !used {
		s.removeFile(path)
	}
}

func (c *storageChange) cover(bookID uuid.UUID, data []byte, mime string) (string, error) {
	if mime == "" {
		mime = http.DetectContentType(data)
	}
	f, err := c.create(c.s.cfg.CoversDir, bookID.String()+"-*"+CoverExtFromMIME(mime))
	if err != nil {
		return "", err
	}
	_, writeErr := f.Write(data)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return "", err
	}
	return filepath.Base(f.Name()), nil
}

// Both EPUB writers atomically rename their output over our own reservation.
func (c *storageChange) reserveEPUB(dir string, bookID uuid.UUID) (string, error) {
	f, err := c.create(dir, bookID.String()+"-*.epub")
	if err != nil {
		return "", err
	}
	return f.Name(), f.Close()
}

func (c *storageChange) bake(bookID uuid.UUID, src string, meta epub.Metadata) (string, error) {
	author := "Unknown Author"
	if len(meta.Authors) > 0 {
		author = meta.Authors[0]
	}
	dir := filepath.Join(c.s.cfg.LibraryDir, SanitizeDirName(author))
	dst, err := c.reserveEPUB(dir, bookID)
	if err != nil {
		return "", fmt.Errorf("reserve managed epub: %w", err)
	}
	if err := epub.BakeMetadata(src, dst, meta); err != nil {
		return "", epubInputError(err)
	}
	if err := validateEPUB(dst); err != nil {
		return "", epubInputError(err)
	}
	return dst, nil
}

func (c *storageChange) invalidatePicco(ctx context.Context, tx pgx.Tx, bookID uuid.UUID) error {
	var path string
	err := tx.QueryRow(ctx, `DELETE FROM book_files WHERE book_id = $1 AND variant = $2 RETURNING file_path`,
		bookID, model.VariantPicco).Scan(&path)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("delete stale picco row: %w", err)
	}
	c.retired = append(c.retired, path)
	return nil
}
