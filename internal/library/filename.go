package library

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/abs3ntdev/spine/internal/epub"
	"github.com/abs3ntdev/spine/internal/model"
)

func allocateFilename(ctx context.Context, tx pgx.Tx, book *model.Book, rev int) (string, error) {
	friendly := epub.SanitizeFilename(book.AuthorsText, book.Title)
	return reserveFilename(ctx, tx, book.ID, rev, func(n int) string {
		if n == 1 {
			return friendly
		}
		return epub.NumberedFilename(friendly, n)
	})
}

// ReservePiccoFilename reserves the name sent in Content-Disposition, including
// for cached files created before CrossPoint aliases were supported.
func (s *Service) ReservePiccoFilename(ctx context.Context, file *model.BookFile, safeName string) (string, error) {
	var name string
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		name, err = reserveFilename(ctx, tx, file.BookID, file.MetadataRev, func(n int) string {
			return epub.PiccoFilename(safeName, n)
		})
		return err
	})
	return name, err
}

// The hash primary key reserves current and historical names. All filename
// aliases share the standard namespace, so a short name can reuse its claim.
func reserveFilename(
	ctx context.Context,
	tx pgx.Tx,
	bookID uuid.UUID,
	rev int,
	candidate func(int) string,
) (string, error) {
	for n := 1; ; n++ {
		name := candidate(n)
		claimed, err := claimBookHashTx(
			ctx,
			tx,
			epub.FilenameMD5(name),
			bookID,
			model.HashKindFilenameMD5,
			model.VariantStandard,
			rev,
		)
		if err != nil {
			return "", err
		}
		if claimed {
			return name, nil
		}
	}
}
