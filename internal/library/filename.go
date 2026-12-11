package library

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/abs3ntdev/spine/internal/epub"
	"github.com/abs3ntdev/spine/internal/model"
)

// The hash primary key reserves both current and historical download names.
// Claim it in the file transaction: a concurrent writer must either commit its
// claim or roll back before we can tell whether to try the next name.
func allocateFilename(ctx context.Context, tx pgx.Tx, book *model.Book, rev int) (string, error) {
	friendly := epub.SanitizeFilename(book.AuthorsText, book.Title)
	name := friendly
	for n := 2; ; n++ {
		claimed, err := claimBookHashTx(
			ctx,
			tx,
			epub.FilenameMD5(name),
			book.ID,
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
		name = epub.NumberedFilename(friendly, n)
	}
}
