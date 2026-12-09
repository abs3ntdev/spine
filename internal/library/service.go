package library

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nullism/bqb"

	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/db"
	"github.com/abs3ntdev/spine/internal/epub"
	"github.com/abs3ntdev/spine/internal/hardcover"
	"github.com/abs3ntdev/spine/internal/model"
)

var (
	ErrBookNotFound           = errors.New("book not found")
	ErrShelfNotFound          = errors.New("shelf not found")
	ErrFileNotFound           = errors.New("book file not found")
	ErrDuplicateBook          = errors.New("book already exists in library")
	ErrDuplicateHardcoverBook = errors.New("book with this hardcover id already exists")
	ErrForbidden              = errors.New("forbidden")
)

// DuplicateBookError indicates that an imported EPUB matches an existing book in the library.
type DuplicateBookError struct {
	ExistingBookID uuid.UUID
	Reason         string
}

func (e *DuplicateBookError) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf("duplicate book (%s)", e.Reason)
	}
	return ErrDuplicateBook.Error()
}

func (e *DuplicateBookError) Unwrap() error {
	return ErrDuplicateBook
}

type Service struct {
	pool *pgxpool.Pool
	cfg  *config.Config
	hc   *hardcover.Client
	log  *slog.Logger
}

func NewService(pool *pgxpool.Pool, cfg *config.Config, hc *hardcover.Client, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{
		pool: pool,
		cfg:  cfg,
		hc:   hc,
		log:  log.With("component", "library"),
	}
}

// ListBooksFilter controls catalog filtering, sorting, and pagination.
type ListBooksFilter struct {
	UserID  uuid.UUID
	Query   string
	ShelfID *uuid.UUID
	Series  string
	Status  string
	Sort    string
	Limit   int
	Offset  int
}

type ListBooksResult struct {
	Items []model.BookDetail `json:"items"`
	Total int                `json:"total"`
}

// SeriesSummary summarizes a series in the library for a user.
type SeriesSummary struct {
	Name          string     `json:"name"`
	BookCount     int        `json:"book_count"`
	FinishedCount int        `json:"finished_count"`
	CoverBookID   *uuid.UUID `json:"cover_book_id,omitempty"`
}

// ImportParams configures importing an EPUB file into the managed library.
type ImportParams struct {
	SourcePath         string
	OriginalFilename   string
	UploadedBy         *uuid.UUID
	ShelfID            *uuid.UUID
	HardcoverBook      *model.HardcoverBook
	HardcoverEditionID *int64
	Title              string
	Authors            []model.Author
	Description        string
	SeriesName         *string
	SeriesIndex        *float64
	ISBN13             *string
	PublishedYear      *int
	PageCount          *int
	Tags               []string
}

// UpdateBookParams defines partial metadata updates for an existing book.
type UpdateBookParams struct {
	Title                *string
	Authors              *[]model.Author
	SeriesName           *string
	ClearSeries          bool
	SeriesIndex          *float64
	Description          *string
	Tags                 *[]string
	ISBN13               *string
	PublishedYear        *int
	PageCount            *int
	HardcoverID          *int64
	HardcoverEditionID   *int64
	RefreshFromHardcover bool
	HardcoverToken       string
	CoverURL             string
	CoverData            []byte
	CoverMIME            string
}

// ListBooks returns paginated books with per-user reading progress, files, and shelf IDs.
func (s *Service) ListBooks(ctx context.Context, f ListBooksFilter) (*ListBooksResult, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}

	where := bqb.Optional("WHERE")
	if q := strings.TrimSpace(f.Query); q != "" {
		where.And(`b.search_tsv @@ plainto_tsquery('simple', ?)`, q)
	}
	if f.ShelfID != nil {
		where.And(`EXISTS (SELECT 1 FROM shelf_books sb WHERE sb.book_id = b.id AND sb.shelf_id = ?)`, *f.ShelfID)
	}
	if series := strings.TrimSpace(f.Series); series != "" {
		where.And(`b.series_name = ?`, series)
	}
	switch strings.TrimSpace(f.Status) {
	case model.ProgressStatusUnread:
		where.And(`(rp.status IS NULL OR rp.status = ?)`, model.ProgressStatusUnread)
	case model.ProgressStatusReading, model.ProgressStatusFinished:
		where.And(`rp.status = ?`, strings.TrimSpace(f.Status))
	}

	countQ := bqb.New(
		`SELECT COUNT(*)
		 FROM books b
		 LEFT JOIN reading_progress rp ON rp.book_id = b.id AND rp.user_id = ?`,
		f.UserID,
	).Space(`?`, where)

	countSQL, countArgs, err := countQ.ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build count books query: %w", err)
	}
	var total int
	if err := s.pool.QueryRow(ctx, countSQL, countArgs...).Scan(&total); err != nil {
		return nil, fmt.Errorf("count books: %w", err)
	}

	orderClause := "ORDER BY b.created_at DESC, b.id DESC"
	switch strings.TrimSpace(f.Sort) {
	case "title":
		orderClause = "ORDER BY LOWER(b.sort_title) ASC, b.id ASC"
	case "author":
		orderClause = "ORDER BY LOWER(b.authors_text) ASC, LOWER(b.sort_title) ASC, b.id ASC"
	case "series":
		orderClause = "ORDER BY b.series_name ASC NULLS LAST, b.series_index ASC NULLS LAST, LOWER(b.sort_title) ASC, b.id ASC"
	case "progress":
		orderClause = "ORDER BY COALESCE(rp.updated_at, to_timestamp(0)) DESC, b.created_at DESC, b.id DESC"
	}

	listQ := bqb.New(
		`SELECT b.id, b.hardcover_id, b.hardcover_edition_id, b.title, b.sort_title,
		        b.authors, b.authors_text, b.series_name, b.series_index, b.description,
		        b.tags, b.isbn13, b.published_year, b.page_count, b.cover_path,
		        b.metadata_rev, b.created_at, b.updated_at,
		        rp.user_id, rp.percentage, rp.progress_locator, rp.device, rp.device_id,
		        rp.status, rp.started_at, rp.finished_at, rp.updated_at
		 FROM books b
		 LEFT JOIN reading_progress rp ON rp.book_id = b.id AND rp.user_id = ?`,
		f.UserID,
	).Space(`?`, where).Space(orderClause).Space(`LIMIT ? OFFSET ?`, limit, offset)

	listSQL, listArgs, err := listQ.ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build list books query: %w", err)
	}

	rows, err := s.pool.Query(ctx, listSQL, listArgs...)
	if err != nil {
		return nil, fmt.Errorf("list books: %w", err)
	}
	defer rows.Close()

	items := make([]model.BookDetail, 0)
	bookIDs := make([]uuid.UUID, 0)
	for rows.Next() {
		item, err := scanBookWithProgress(rows)
		if err != nil {
			return nil, fmt.Errorf("scan book row: %w", err)
		}
		items = append(items, item)
		bookIDs = append(bookIDs, item.Book.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate book rows: %w", err)
	}

	if len(bookIDs) > 0 {
		filesByBook, err := s.fetchFilesForBooks(ctx, bookIDs)
		if err != nil {
			return nil, err
		}
		shelvesByBook, err := s.fetchShelfIDsForBooks(ctx, f.UserID, bookIDs)
		if err != nil {
			return nil, err
		}
		for i := range items {
			id := items[i].Book.ID
			items[i].Files = filesByBook[id]
			if items[i].Files == nil {
				items[i].Files = []model.BookFile{}
			}
			items[i].ShelfIDs = shelvesByBook[id]
			if items[i].ShelfIDs == nil {
				items[i].ShelfIDs = []uuid.UUID{}
			}
		}
	}

	return &ListBooksResult{
		Items: items,
		Total: total,
	}, nil
}

// GetBook fetches a single book record without user-specific progress.
func (s *Service) GetBook(ctx context.Context, bookID uuid.UUID) (*model.Book, error) {
	q, args, err := bqb.New(
		`SELECT id, hardcover_id, hardcover_edition_id, title, sort_title,
		        authors, authors_text, series_name, series_index, description,
		        tags, isbn13, published_year, page_count, cover_path,
		        metadata_rev, created_at, updated_at
		 FROM books WHERE id = ?`,
		bookID,
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build get book query: %w", err)
	}
	b, err := scanBook(s.pool.QueryRow(ctx, q, args...))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrBookNotFound
		}
		return nil, fmt.Errorf("get book: %w", err)
	}
	return b, nil
}

// GetBookDetail fetches a book along with its files, the user's reading progress, and shelf memberships.
func (s *Service) GetBookDetail(ctx context.Context, userID, bookID uuid.UUID) (*model.BookDetail, error) {
	q, args, err := bqb.New(
		`SELECT b.id, b.hardcover_id, b.hardcover_edition_id, b.title, b.sort_title,
		        b.authors, b.authors_text, b.series_name, b.series_index, b.description,
		        b.tags, b.isbn13, b.published_year, b.page_count, b.cover_path,
		        b.metadata_rev, b.created_at, b.updated_at,
		        rp.user_id, rp.percentage, rp.progress_locator, rp.device, rp.device_id,
		        rp.status, rp.started_at, rp.finished_at, rp.updated_at
		 FROM books b
		 LEFT JOIN reading_progress rp ON rp.book_id = b.id AND rp.user_id = ?
		 WHERE b.id = ?`,
		userID, bookID,
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build get book detail query: %w", err)
	}

	detail, err := scanBookWithProgress(s.pool.QueryRow(ctx, q, args...))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrBookNotFound
		}
		return nil, fmt.Errorf("get book detail: %w", err)
	}

	filesByBook, err := s.fetchFilesForBooks(ctx, []uuid.UUID{bookID})
	if err != nil {
		return nil, err
	}
	detail.Files = filesByBook[bookID]
	if detail.Files == nil {
		detail.Files = []model.BookFile{}
	}

	shelvesByBook, err := s.fetchShelfIDsForBooks(ctx, userID, []uuid.UUID{bookID})
	if err != nil {
		return nil, err
	}
	detail.ShelfIDs = shelvesByBook[bookID]
	if detail.ShelfIDs == nil {
		detail.ShelfIDs = []uuid.UUID{}
	}

	return &detail, nil
}

// FindBooksByHardcoverIDs returns a map of hardcover_id -> book_id for books already in the library.
func (s *Service) FindBooksByHardcoverIDs(ctx context.Context, ids []int64) (map[int64]uuid.UUID, error) {
	result := make(map[int64]uuid.UUID)
	if len(ids) == 0 {
		return result, nil
	}
	q, args, err := bqb.New(
		`SELECT hardcover_id, id FROM books WHERE hardcover_id = ANY(?)`,
		pgtype.FlatArray[int64](ids),
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build lookup hardcover ids query: %w", err)
	}
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("lookup hardcover ids: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var hcID int64
		var bookID uuid.UUID
		if err := rows.Scan(&hcID, &bookID); err != nil {
			return nil, err
		}
		result[hcID] = bookID
	}
	return result, rows.Err()
}

// ImportEPUB copies/bakes an EPUB into the managed library without mutating the source file,
// persists cover art, catalog metadata, file info, and KOSync hashes, and optionally adds it to a shelf.
func (s *Service) ImportEPUB(ctx context.Context, p ImportParams) (*model.BookDetail, error) {
	if strings.TrimSpace(p.SourcePath) == "" {
		return nil, errors.New("source path is required")
	}

	rawSHA256, err := epub.FileSHA256(p.SourcePath)
	if err != nil {
		return nil, fmt.Errorf("compute source sha256: %w", err)
	}
	rawPartialMD5, err := epub.PartialMD5(p.SourcePath)
	if err != nil {
		return nil, fmt.Errorf("compute source partial md5: %w", err)
	}

	var checkHCID *int64
	if p.HardcoverBook != nil && p.HardcoverBook.ID > 0 {
		id := p.HardcoverBook.ID
		checkHCID = &id
	}
	if dupErr, err := s.findDuplicateBook(ctx, rawSHA256, rawPartialMD5, checkHCID); err != nil {
		return nil, err
	} else if dupErr != nil {
		return nil, dupErr
	}

	parsed, err := epub.ParseMetadata(p.SourcePath)
	if err != nil {
		s.log.Warn("parse epub metadata failed; falling back to filename/overrides", "path", p.SourcePath, "error", err)
		parsed = &epub.Metadata{}
	}

	// Merge metadata: explicit params > HardcoverBook > parsed EPUB > filename fallback.
	var (
		title              = strings.TrimSpace(p.Title)
		authors            = p.Authors
		description        = strings.TrimSpace(p.Description)
		seriesName         = p.SeriesName
		seriesIndex        = p.SeriesIndex
		isbn13             = p.ISBN13
		publishedYear      = p.PublishedYear
		pageCount          = p.PageCount
		tags               = p.Tags
		hardcoverID        *int64
		hardcoverEditionID = p.HardcoverEditionID
		coverData          []byte
		coverMIME          string
	)

	if p.HardcoverBook != nil {
		hc := p.HardcoverBook
		idCopy := hc.ID
		hardcoverID = &idCopy
		if hardcoverEditionID == nil && hc.DefaultEditionID != nil {
			edCopy := *hc.DefaultEditionID
			hardcoverEditionID = &edCopy
		}
		if title == "" {
			title = strings.TrimSpace(hc.Title)
		}
		if len(authors) == 0 && len(hc.Authors) > 0 {
			authors = hc.Authors
		}
		if description == "" {
			description = strings.TrimSpace(hc.Description)
		}
		if seriesName == nil && hc.SeriesName != nil && strings.TrimSpace(*hc.SeriesName) != "" {
			sn := strings.TrimSpace(*hc.SeriesName)
			seriesName = &sn
		}
		if seriesIndex == nil && hc.SeriesIndex != nil {
			si := *hc.SeriesIndex
			seriesIndex = &si
		}
		if isbn13 == nil && strings.TrimSpace(hc.ISBN13) != "" {
			v := strings.TrimSpace(hc.ISBN13)
			isbn13 = &v
		}
		if publishedYear == nil && hc.PublishedYear != nil {
			v := *hc.PublishedYear
			publishedYear = &v
		}
		if pageCount == nil && hc.PageCount != nil {
			v := *hc.PageCount
			pageCount = &v
		}
		if len(tags) == 0 && len(hc.Tags) > 0 {
			tags = hc.Tags
		}
		if hc.CoverURL != "" && s.hc != nil {
			if data, mime, dlErr := s.hc.DownloadCover(ctx, hc.CoverURL); dlErr == nil && len(data) > 0 {
				coverData = data
				coverMIME = mime
			} else if dlErr != nil {
				s.log.Warn("download hardcover cover failed; falling back to epub cover", "url", hc.CoverURL, "error", dlErr)
			}
		}
	}

	if title == "" {
		title = strings.TrimSpace(parsed.Title)
	}
	if title == "" {
		base := p.OriginalFilename
		if base == "" {
			base = filepath.Base(p.SourcePath)
		}
		title = strings.TrimSuffix(filepath.Base(base), filepath.Ext(base))
	}
	if title == "" {
		title = "Untitled"
	}

	if len(authors) == 0 && len(parsed.Authors) > 0 {
		for _, name := range parsed.Authors {
			name = strings.TrimSpace(name)
			if name != "" {
				authors = append(authors, model.Author{Name: name})
			}
		}
	}
	if authors == nil {
		authors = []model.Author{}
	}
	if description == "" {
		description = strings.TrimSpace(parsed.Description)
	}
	if seriesName == nil && strings.TrimSpace(parsed.SeriesName) != "" {
		sn := strings.TrimSpace(parsed.SeriesName)
		seriesName = &sn
	}
	if seriesIndex == nil && parsed.SeriesIndex != nil {
		si := *parsed.SeriesIndex
		seriesIndex = &si
	}
	if isbn13 == nil && strings.TrimSpace(parsed.ISBN13) != "" {
		v := strings.TrimSpace(parsed.ISBN13)
		isbn13 = &v
	}
	if len(tags) == 0 && len(parsed.Tags) > 0 {
		tags = parsed.Tags
	}
	if tags == nil {
		tags = []string{}
	}
	if len(coverData) == 0 && len(parsed.CoverData) > 0 {
		coverData = parsed.CoverData
		coverMIME = parsed.CoverMIME
	}

	bookID, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("generate book uuid: %w", err)
	}

	authorsText := AuthorsText(authors)
	authorDir := SanitizeDirName(primaryAuthor(authors))
	destDir := filepath.Join(s.cfg.LibraryDir, authorDir)
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return nil, fmt.Errorf("create author directory: %w", err)
	}

	sanitizedFileName := ensureEPUBExt(epub.SanitizeFilename(authorsText, title))
	destPath := uniqueFilePath(destDir, sanitizedFileName, bookID)

	bakeMeta := buildEPUBMetadata(title, authors, description, seriesName, seriesIndex, isbn13, parsed.Language, tags, coverData, coverMIME)
	if err := epub.BakeMetadata(p.SourcePath, destPath, bakeMeta); err != nil {
		s.log.Warn("bake metadata failed; copying raw epub instead", "src", p.SourcePath, "error", err)
		if cpErr := copyFile(p.SourcePath, destPath); cpErr != nil {
			return nil, fmt.Errorf("copy epub into library: %w", cpErr)
		}
	}

	fileStat, err := os.Stat(destPath)
	if err != nil {
		_ = os.Remove(destPath)
		return nil, fmt.Errorf("stat managed epub: %w", err)
	}
	sha256Hex, err := epub.FileSHA256(destPath)
	if err != nil {
		_ = os.Remove(destPath)
		return nil, fmt.Errorf("compute managed sha256: %w", err)
	}
	bakedPartialMD5, err := epub.PartialMD5(destPath)
	if err != nil {
		_ = os.Remove(destPath)
		return nil, fmt.Errorf("compute managed partial md5: %w", err)
	}
	managedFileName := filepath.Base(destPath)
	managedFilenameMD5 := epub.FilenameMD5(managedFileName)

	var coverRelPath string
	if len(coverData) > 0 {
		if coverRelPath, err = s.saveCoverFile(bookID, coverData, coverMIME); err != nil {
			s.log.Warn("save cover image failed", "book_id", bookID, "error", err)
			coverRelPath = ""
		}
	}

	authorsJSON, err := json.Marshal(authors)
	if err != nil {
		_ = os.Remove(destPath)
		return nil, fmt.Errorf("marshal authors: %w", err)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		_ = os.Remove(destPath)
		return nil, fmt.Errorf("begin import tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	insertBookQ, insertBookArgs, err := bqb.New(
		`INSERT INTO books (
			id, hardcover_id, hardcover_edition_id, title, sort_title, authors, authors_text,
			series_name, series_index, description, tags, isbn13, published_year, page_count,
			cover_path, metadata_rev
		 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1)
		 RETURNING id, hardcover_id, hardcover_edition_id, title, sort_title,
		           authors, authors_text, series_name, series_index, description,
		           tags, isbn13, published_year, page_count, cover_path,
		           metadata_rev, created_at, updated_at`,
		bookID, hardcoverID, hardcoverEditionID, title, ComputeSortTitle(title), authorsJSON, authorsText,
		seriesName, seriesIndex, description, pgtype.FlatArray[string](tags), isbn13, publishedYear, pageCount,
		coverRelPath,
	).ToPgsql()
	if err != nil {
		_ = os.Remove(destPath)
		return nil, fmt.Errorf("build insert book query: %w", err)
	}

	book, err := scanBook(tx.QueryRow(ctx, insertBookQ, insertBookArgs...))
	if err != nil {
		_ = os.Remove(destPath)
		if coverRelPath != "" {
			_ = os.Remove(s.GetCoverFilePath(&model.Book{CoverPath: coverRelPath}))
		}
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			if hardcoverID != nil {
				if existing, lookupErr := s.FindBooksByHardcoverIDs(ctx, []int64{*hardcoverID}); lookupErr == nil {
					if existingID, ok := existing[*hardcoverID]; ok {
						return nil, &DuplicateBookError{
							ExistingBookID: existingID,
							Reason:         "hardcover book already in library",
						}
					}
				}
			}
			return nil, ErrDuplicateHardcoverBook
		}
		return nil, fmt.Errorf("insert book: %w", err)
	}

	insertFileQ, insertFileArgs, err := bqb.New(
		`INSERT INTO book_files (book_id, variant, file_path, file_name, size_bytes, sha256, metadata_rev)
		 VALUES (?, ?, ?, ?, ?, ?, 1)
		 RETURNING id, book_id, variant, file_path, file_name, size_bytes, sha256, metadata_rev, created_at`,
		book.ID, model.VariantStandard, destPath, managedFileName, fileStat.Size(), sha256Hex,
	).ToPgsql()
	if err != nil {
		_ = os.Remove(destPath)
		return nil, fmt.Errorf("build insert book_file query: %w", err)
	}

	var bf model.BookFile
	if err := tx.QueryRow(ctx, insertFileQ, insertFileArgs...).Scan(
		&bf.ID, &bf.BookID, &bf.Variant, &bf.FilePath, &bf.FileName,
		&bf.SizeBytes, &bf.SHA256, &bf.MetadataRev, &bf.CreatedAt,
	); err != nil {
		_ = os.Remove(destPath)
		return nil, fmt.Errorf("insert book_file: %w", err)
	}

	hashes := []struct {
		hash string
		kind string
		rev  int
	}{
		{hash: bakedPartialMD5, kind: model.HashKindPartialMD5, rev: 1},
		{hash: managedFilenameMD5, kind: model.HashKindFilenameMD5, rev: 1},
	}
	if rawPartialMD5 != "" && rawPartialMD5 != bakedPartialMD5 {
		hashes = append(hashes, struct {
			hash string
			kind string
			rev  int
		}{hash: rawPartialMD5, kind: model.HashKindPartialMD5, rev: 0})
	}
	if p.OriginalFilename != "" {
		origMD5 := epub.FilenameMD5(filepath.Base(p.OriginalFilename))
		if origMD5 != "" && origMD5 != managedFilenameMD5 {
			hashes = append(hashes, struct {
				hash string
				kind string
				rev  int
			}{hash: origMD5, kind: model.HashKindFilenameMD5, rev: 0})
		}
	}

	for _, h := range hashes {
		if err := insertBookHashTx(ctx, tx, h.hash, book.ID, h.kind, model.VariantStandard, h.rev); err != nil {
			_ = os.Remove(destPath)
			return nil, err
		}
	}

	shelfIDs := []uuid.UUID{}
	if p.ShelfID != nil {
		sbQ, sbArgs, err := bqb.New(
			`INSERT INTO shelf_books (shelf_id, book_id, added_by)
			 VALUES (?, ?, ?)
			 ON CONFLICT (shelf_id, book_id) DO NOTHING`,
			*p.ShelfID, book.ID, db.NullUUID(p.UploadedBy),
		).ToPgsql()
		if err != nil {
			_ = os.Remove(destPath)
			return nil, fmt.Errorf("build insert shelf_book query: %w", err)
		}
		if _, err := tx.Exec(ctx, sbQ, sbArgs...); err != nil {
			_ = os.Remove(destPath)
			return nil, fmt.Errorf("add imported book to shelf: %w", err)
		}
		shelfIDs = append(shelfIDs, *p.ShelfID)
	}

	if err := tx.Commit(ctx); err != nil {
		_ = os.Remove(destPath)
		return nil, fmt.Errorf("commit import tx: %w", err)
	}

	return &model.BookDetail{
		Book:     *book,
		Files:    []model.BookFile{bf},
		ShelfIDs: shelfIDs,
	}, nil
}

// UpdateBook updates a book's metadata (optionally re-matching from Hardcover),
// increments metadata_rev, re-bakes the managed EPUB, appends new hashes without removing
// historical hashes, and invalidates any stale picco variant.
func (s *Service) UpdateBook(ctx context.Context, userID, bookID uuid.UUID, p UpdateBookParams) (*model.BookDetail, error) {
	book, err := s.GetBook(ctx, bookID)
	if err != nil {
		return nil, err
	}

	stdFile, err := s.getBookFileRow(ctx, bookID, model.VariantStandard)
	if err != nil {
		return nil, err
	}

	var (
		coverData = p.CoverData
		coverMIME = p.CoverMIME
	)

	if len(coverData) == 0 && strings.TrimSpace(p.CoverURL) != "" && s.hc != nil {
		if data, mime, dlErr := s.hc.DownloadCover(ctx, strings.TrimSpace(p.CoverURL)); dlErr == nil && len(data) > 0 {
			coverData = data
			coverMIME = mime
		} else if dlErr != nil {
			s.log.Warn("download cover_url during update failed", "url", p.CoverURL, "error", dlErr)
		}
	}

	// Optional Hardcover re-match/refresh.
	if p.HardcoverID != nil {
		book.HardcoverID = p.HardcoverID
		if p.HardcoverEditionID != nil {
			book.HardcoverEditionID = p.HardcoverEditionID
		}
		if p.RefreshFromHardcover && s.hc != nil {
			hcBook, hcErr := s.hc.GetBook(ctx, p.HardcoverToken, *p.HardcoverID)
			if hcErr != nil {
				return nil, fmt.Errorf("fetch hardcover book %d: %w", *p.HardcoverID, hcErr)
			}
			if hcBook != nil {
				if p.Title == nil && strings.TrimSpace(hcBook.Title) != "" {
					book.Title = strings.TrimSpace(hcBook.Title)
				}
				if p.Authors == nil && len(hcBook.Authors) > 0 {
					book.Authors = hcBook.Authors
				}
				if p.Description == nil && strings.TrimSpace(hcBook.Description) != "" {
					book.Description = strings.TrimSpace(hcBook.Description)
				}
				if p.SeriesName == nil && !p.ClearSeries && hcBook.SeriesName != nil {
					book.SeriesName = hcBook.SeriesName
				}
				if p.SeriesIndex == nil && !p.ClearSeries && hcBook.SeriesIndex != nil {
					book.SeriesIndex = hcBook.SeriesIndex
				}
				if p.ISBN13 == nil && strings.TrimSpace(hcBook.ISBN13) != "" {
					v := strings.TrimSpace(hcBook.ISBN13)
					book.ISBN13 = &v
				}
				if p.PublishedYear == nil && hcBook.PublishedYear != nil {
					book.PublishedYear = hcBook.PublishedYear
				}
				if p.PageCount == nil && hcBook.PageCount != nil {
					book.PageCount = hcBook.PageCount
				}
				if p.Tags == nil && len(hcBook.Tags) > 0 {
					book.Tags = hcBook.Tags
				}
				if p.HardcoverEditionID == nil && hcBook.DefaultEditionID != nil {
					book.HardcoverEditionID = hcBook.DefaultEditionID
				}
				if len(coverData) == 0 && hcBook.CoverURL != "" {
					if data, mime, dlErr := s.hc.DownloadCover(ctx, hcBook.CoverURL); dlErr == nil && len(data) > 0 {
						coverData = data
						coverMIME = mime
					} else if dlErr != nil {
						s.log.Warn("download hardcover cover during update failed", "error", dlErr)
					}
				}
			}
		}
	} else if p.HardcoverEditionID != nil {
		book.HardcoverEditionID = p.HardcoverEditionID
	}

	if p.Title != nil && strings.TrimSpace(*p.Title) != "" {
		book.Title = strings.TrimSpace(*p.Title)
	}
	if p.Authors != nil {
		book.Authors = *p.Authors
	}
	if book.Authors == nil {
		book.Authors = []model.Author{}
	}
	if p.ClearSeries {
		book.SeriesName = nil
		book.SeriesIndex = nil
	} else {
		if p.SeriesName != nil {
			sn := strings.TrimSpace(*p.SeriesName)
			if sn == "" {
				book.SeriesName = nil
			} else {
				book.SeriesName = &sn
			}
		}
		if p.SeriesIndex != nil {
			book.SeriesIndex = p.SeriesIndex
		}
	}
	if p.Description != nil {
		book.Description = strings.TrimSpace(*p.Description)
	}
	if p.Tags != nil {
		book.Tags = *p.Tags
	}
	if book.Tags == nil {
		book.Tags = []string{}
	}
	if p.ISBN13 != nil {
		v := strings.TrimSpace(*p.ISBN13)
		if v == "" {
			book.ISBN13 = nil
		} else {
			book.ISBN13 = &v
		}
	}
	if p.PublishedYear != nil {
		book.PublishedYear = p.PublishedYear
	}
	if p.PageCount != nil {
		book.PageCount = p.PageCount
	}

	book.SortTitle = ComputeSortTitle(book.Title)
	book.AuthorsText = AuthorsText(book.Authors)
	newRev := book.MetadataRev + 1

	oldCoverPath := s.GetCoverFilePath(book)
	if len(coverData) > 0 {
		rel, err := s.saveCoverFile(book.ID, coverData, coverMIME)
		if err != nil {
			return nil, fmt.Errorf("save updated cover: %w", err)
		}
		if oldCoverPath != "" && oldCoverPath != s.GetCoverFilePath(&model.Book{CoverPath: rel}) {
			_ = os.Remove(oldCoverPath)
		}
		book.CoverPath = rel
	} else if book.CoverPath != "" {
		// Load existing cover bytes so re-baking retains the cover if needed.
		if data, err := os.ReadFile(oldCoverPath); err == nil && len(data) > 0 {
			coverData = data
			coverMIME = http.DetectContentType(data)
		}
	}

	// Re-bake managed EPUB into a temporary file, then place at canonical destination.
	authorDir := SanitizeDirName(primaryAuthor(book.Authors))
	destDir := filepath.Join(s.cfg.LibraryDir, authorDir)
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return nil, fmt.Errorf("create author directory: %w", err)
	}

	sanitizedFileName := ensureEPUBExt(epub.SanitizeFilename(book.AuthorsText, book.Title))
	destPath := filepath.Join(destDir, sanitizedFileName)
	if destPath != stdFile.FilePath {
		destPath = uniqueFilePath(destDir, sanitizedFileName, book.ID)
	}

	tmpPath := filepath.Join(destDir, fmt.Sprintf(".%s.rev%d.tmp.epub", book.ID, newRev))
	bakeMeta := buildEPUBMetadata(
		book.Title, book.Authors, book.Description,
		book.SeriesName, book.SeriesIndex, book.ISBN13, "", book.Tags,
		coverData, coverMIME,
	)
	if err := epub.BakeMetadata(stdFile.FilePath, tmpPath, bakeMeta); err != nil {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("re-bake epub metadata: %w", err)
	}

	if err := os.Rename(tmpPath, destPath); err != nil {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("replace managed epub: %w", err)
	}
	if destPath != stdFile.FilePath {
		_ = os.Remove(stdFile.FilePath)
	}

	fileStat, err := os.Stat(destPath)
	if err != nil {
		return nil, fmt.Errorf("stat rebaked epub: %w", err)
	}
	sha256Hex, err := epub.FileSHA256(destPath)
	if err != nil {
		return nil, fmt.Errorf("compute rebaked sha256: %w", err)
	}
	partialMD5, err := epub.PartialMD5(destPath)
	if err != nil {
		return nil, fmt.Errorf("compute rebaked partial md5: %w", err)
	}
	managedFileName := filepath.Base(destPath)
	filenameMD5 := epub.FilenameMD5(managedFileName)

	authorsJSON, err := json.Marshal(book.Authors)
	if err != nil {
		return nil, fmt.Errorf("marshal authors: %w", err)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin update book tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	updBookQ, updBookArgs, err := bqb.New(
		`UPDATE books SET
			hardcover_id = ?,
			hardcover_edition_id = ?,
			title = ?,
			sort_title = ?,
			authors = ?,
			authors_text = ?,
			series_name = ?,
			series_index = ?,
			description = ?,
			tags = ?,
			isbn13 = ?,
			published_year = ?,
			page_count = ?,
			cover_path = ?,
			metadata_rev = ?,
			updated_at = NOW()
		 WHERE id = ?`,
		book.HardcoverID, book.HardcoverEditionID, book.Title, book.SortTitle,
		authorsJSON, book.AuthorsText, book.SeriesName, book.SeriesIndex,
		book.Description, pgtype.FlatArray[string](book.Tags), book.ISBN13,
		book.PublishedYear, book.PageCount, book.CoverPath, newRev, book.ID,
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build update book query: %w", err)
	}
	if _, err := tx.Exec(ctx, updBookQ, updBookArgs...); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return nil, ErrDuplicateHardcoverBook
		}
		return nil, fmt.Errorf("update book: %w", err)
	}

	updFileQ, updFileArgs, err := bqb.New(
		`UPDATE book_files SET
			file_path = ?,
			file_name = ?,
			size_bytes = ?,
			sha256 = ?,
			metadata_rev = ?
		 WHERE book_id = ? AND variant = ?`,
		destPath, managedFileName, fileStat.Size(), sha256Hex, newRev, book.ID, model.VariantStandard,
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build update book_file query: %w", err)
	}
	if _, err := tx.Exec(ctx, updFileQ, updFileArgs...); err != nil {
		return nil, fmt.Errorf("update book_file: %w", err)
	}

	// Append new hashes without ever deleting historical hashes.
	if err := insertBookHashTx(ctx, tx, partialMD5, book.ID, model.HashKindPartialMD5, model.VariantStandard, newRev); err != nil {
		return nil, err
	}
	if err := insertBookHashTx(ctx, tx, filenameMD5, book.ID, model.HashKindFilenameMD5, model.VariantStandard, newRev); err != nil {
		return nil, err
	}

	// Delete stale picco variant row so it regenerates cleanly on next request or job.
	delPiccoQ, delPiccoArgs, err := bqb.New(
		`DELETE FROM book_files WHERE book_id = ? AND variant = ? RETURNING file_path`,
		book.ID, model.VariantPicco,
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build delete stale picco query: %w", err)
	}
	var stalePiccoPath string
	if err := tx.QueryRow(ctx, delPiccoQ, delPiccoArgs...).Scan(&stalePiccoPath); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("delete stale picco row: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit update book tx: %w", err)
	}

	if stalePiccoPath != "" {
		_ = os.Remove(stalePiccoPath)
	}

	return s.GetBookDetail(ctx, userID, bookID)
}

// UpdateCover replaces a book's cover image, increments metadata_rev, re-bakes the managed EPUB,
// appends updated KOSync hashes, and removes any stale picco variant.
func (s *Service) UpdateCover(ctx context.Context, userID, bookID uuid.UUID, coverData []byte, coverMIME string) (*model.BookDetail, error) {
	if len(coverData) == 0 {
		return nil, errors.New("cover image data is empty")
	}
	return s.UpdateBook(ctx, userID, bookID, UpdateBookParams{
		CoverData: coverData,
		CoverMIME: coverMIME,
	})
}

func (s *Service) findDuplicateBook(ctx context.Context, sha256Hex, partialMD5 string, hardcoverID *int64) (*DuplicateBookError, error) {
	if sha256Hex != "" {
		q, args, err := bqb.New(`SELECT book_id FROM book_files WHERE sha256 = ? LIMIT 1`, sha256Hex).ToPgsql()
		if err != nil {
			return nil, fmt.Errorf("build duplicate sha256 query: %w", err)
		}
		var existingID uuid.UUID
		err = s.pool.QueryRow(ctx, q, args...).Scan(&existingID)
		if err == nil {
			return &DuplicateBookError{
				ExistingBookID: existingID,
				Reason:         "identical file already in library",
			}, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("check duplicate sha256: %w", err)
		}
	}

	if partialMD5 != "" {
		q, args, err := bqb.New(`SELECT book_id FROM book_hashes WHERE kosync_hash = ? LIMIT 1`, partialMD5).ToPgsql()
		if err != nil {
			return nil, fmt.Errorf("build duplicate kosync hash query: %w", err)
		}
		var existingID uuid.UUID
		err = s.pool.QueryRow(ctx, q, args...).Scan(&existingID)
		if err == nil {
			return &DuplicateBookError{
				ExistingBookID: existingID,
				Reason:         "matching ebook hash already in library",
			}, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("check duplicate kosync hash: %w", err)
		}
	}

	if hardcoverID != nil && *hardcoverID > 0 {
		q, args, err := bqb.New(`SELECT id FROM books WHERE hardcover_id = ? LIMIT 1`, *hardcoverID).ToPgsql()
		if err != nil {
			return nil, fmt.Errorf("build duplicate hardcover id query: %w", err)
		}
		var existingID uuid.UUID
		err = s.pool.QueryRow(ctx, q, args...).Scan(&existingID)
		if err == nil {
			return &DuplicateBookError{
				ExistingBookID: existingID,
				Reason:         "hardcover book already in library",
			}, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("check duplicate hardcover id: %w", err)
		}
	}

	return nil, nil
}

// DeleteBook deletes a book from the catalog and removes its managed EPUB/cache/cover files.
func (s *Service) DeleteBook(ctx context.Context, bookID uuid.UUID) error {
	book, err := s.GetBook(ctx, bookID)
	if err != nil {
		return err
	}

	filesByBook, err := s.fetchFilesForBooks(ctx, []uuid.UUID{bookID})
	if err != nil {
		return err
	}

	q, args, err := bqb.New(`DELETE FROM books WHERE id = ?`, bookID).ToPgsql()
	if err != nil {
		return fmt.Errorf("build delete book query: %w", err)
	}
	tag, err := s.pool.Exec(ctx, q, args...)
	if err != nil {
		return fmt.Errorf("delete book: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrBookNotFound
	}

	for _, f := range filesByBook[bookID] {
		if f.FilePath != "" {
			_ = os.Remove(f.FilePath)
		}
	}
	if coverPath := s.GetCoverFilePath(book); coverPath != "" {
		_ = os.Remove(coverPath)
	}
	return nil
}

// EnsurePiccoVariant ensures an up-to-date e-ink optimized EPUB variant exists in CacheDir,
// updates book_files, and appends its KOSync partial MD5 hash to book_hashes.
func (s *Service) EnsurePiccoVariant(ctx context.Context, bookID uuid.UUID) (*model.BookFile, error) {
	book, err := s.GetBook(ctx, bookID)
	if err != nil {
		return nil, err
	}

	existing, err := s.getBookFileRow(ctx, bookID, model.VariantPicco)
	if err == nil && existing.MetadataRev == book.MetadataRev {
		if _, statErr := os.Stat(existing.FilePath); statErr == nil {
			return existing, nil
		}
	} else if err != nil && !errors.Is(err, ErrFileNotFound) {
		return nil, err
	}

	stdFile, err := s.getBookFileRow(ctx, bookID, model.VariantStandard)
	if err != nil {
		return nil, err
	}

	if err := os.MkdirAll(s.cfg.CacheDir, 0o755); err != nil {
		return nil, fmt.Errorf("create cache dir: %w", err)
	}

	piccoPath := filepath.Join(s.cfg.CacheDir, fmt.Sprintf("%s_rev%d_picco.epub", book.ID, book.MetadataRev))
	tmpPath := piccoPath + ".tmp"
	if err := epub.OptimizeForPicco(stdFile.FilePath, tmpPath, 800); err != nil {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("optimize epub for picco: %w", err)
	}
	if err := os.Rename(tmpPath, piccoPath); err != nil {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("finalize picco epub: %w", err)
	}

	stat, err := os.Stat(piccoPath)
	if err != nil {
		return nil, fmt.Errorf("stat picco epub: %w", err)
	}
	sha256Hex, err := epub.FileSHA256(piccoPath)
	if err != nil {
		return nil, fmt.Errorf("compute picco sha256: %w", err)
	}
	partialMD5, err := epub.PartialMD5(piccoPath)
	if err != nil {
		return nil, fmt.Errorf("compute picco partial md5: %w", err)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin picco tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	upQ, upArgs, err := bqb.New(
		`INSERT INTO book_files (book_id, variant, file_path, file_name, size_bytes, sha256, metadata_rev)
		 VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (book_id, variant) DO UPDATE SET
		     file_path = EXCLUDED.file_path,
		     file_name = EXCLUDED.file_name,
		     size_bytes = EXCLUDED.size_bytes,
		     sha256 = EXCLUDED.sha256,
		     metadata_rev = EXCLUDED.metadata_rev
		 RETURNING id, book_id, variant, file_path, file_name, size_bytes, sha256, metadata_rev, created_at`,
		book.ID, model.VariantPicco, piccoPath, stdFile.FileName, stat.Size(), sha256Hex, book.MetadataRev,
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build upsert picco book_file query: %w", err)
	}

	var bf model.BookFile
	if err := tx.QueryRow(ctx, upQ, upArgs...).Scan(
		&bf.ID, &bf.BookID, &bf.Variant, &bf.FilePath, &bf.FileName,
		&bf.SizeBytes, &bf.SHA256, &bf.MetadataRev, &bf.CreatedAt,
	); err != nil {
		return nil, fmt.Errorf("upsert picco book_file: %w", err)
	}

	if err := insertBookHashTx(ctx, tx, partialMD5, book.ID, model.HashKindPartialMD5, model.VariantPicco, book.MetadataRev); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit picco tx: %w", err)
	}

	// Clean up previous revision picco file if path changed.
	if existing != nil && existing.FilePath != "" && existing.FilePath != piccoPath {
		_ = os.Remove(existing.FilePath)
	}

	return &bf, nil
}

// GetBookFile returns the requested book file variant, lazily building picco if needed.
func (s *Service) GetBookFile(ctx context.Context, bookID uuid.UUID, variant string) (*model.BookFile, error) {
	if strings.EqualFold(strings.TrimSpace(variant), model.VariantPicco) {
		return s.EnsurePiccoVariant(ctx, bookID)
	}
	return s.getBookFileRow(ctx, bookID, model.VariantStandard)
}

// GetCoverFilePath returns the absolute/resolved path to a book's cover image, or "" if none.
func (s *Service) GetCoverFilePath(book *model.Book) string {
	if book == nil || strings.TrimSpace(book.CoverPath) == "" {
		return ""
	}
	if filepath.IsAbs(book.CoverPath) {
		return book.CoverPath
	}
	return filepath.Join(s.cfg.CoversDir, book.CoverPath)
}

// ScanDirectory recursively scans a directory for EPUB files, parses metadata,
// computes hashes, and marks files already present in the Spine library.
func (s *Service) ScanDirectory(ctx context.Context, dir string) ([]model.ScanCandidate, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, errors.New("directory path is required")
	}
	info, err := os.Stat(dir)
	if err != nil {
		return nil, fmt.Errorf("stat directory: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("path %q is not a directory", dir)
	}

	var candidates []model.ScanCandidate
	shaSet := make([]string, 0)
	md5Set := make([]string, 0)

	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			s.log.Warn("scan directory entry error", "path", path, "error", walkErr)
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !strings.EqualFold(filepath.Ext(d.Name()), ".epub") {
			return nil
		}

		fi, err := d.Info()
		if err != nil {
			return nil
		}

		cand := model.ScanCandidate{
			Path:      path,
			FileName:  d.Name(),
			SizeBytes: fi.Size(),
			Authors:   []string{},
		}

		if meta, err := epub.ParseMetadata(path); err == nil && meta != nil {
			cand.Title = meta.Title
			if len(meta.Authors) > 0 {
				cand.Authors = meta.Authors
			}
			cand.ISBN13 = meta.ISBN13
			cand.Language = meta.Language
		}
		if cand.Title == "" {
			cand.Title = strings.TrimSuffix(d.Name(), filepath.Ext(d.Name()))
		}

		if sha, err := epub.FileSHA256(path); err == nil {
			cand.SHA256 = sha
			shaSet = append(shaSet, sha)
		}
		if pmd5, err := epub.PartialMD5(path); err == nil {
			cand.KOSyncHash = pmd5
			md5Set = append(md5Set, pmd5)
		}

		candidates = append(candidates, cand)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk directory: %w", err)
	}

	if len(candidates) == 0 {
		return []model.ScanCandidate{}, nil
	}

	bookBySHA := make(map[string]uuid.UUID)
	if len(shaSet) > 0 {
		q, args, err := bqb.New(
			`SELECT sha256, book_id FROM book_files WHERE sha256 = ANY(?)`,
			pgtype.FlatArray[string](shaSet),
		).ToPgsql()
		if err != nil {
			return nil, fmt.Errorf("build scan sha lookup query: %w", err)
		}
		rows, err := s.pool.Query(ctx, q, args...)
		if err != nil {
			return nil, fmt.Errorf("lookup existing sha256: %w", err)
		}
		for rows.Next() {
			var sha string
			var bookID uuid.UUID
			if err := rows.Scan(&sha, &bookID); err == nil {
				bookBySHA[sha] = bookID
			}
		}
		rows.Close()
	}

	bookByHash := make(map[string]uuid.UUID)
	if len(md5Set) > 0 {
		q, args, err := bqb.New(
			`SELECT kosync_hash, book_id FROM book_hashes WHERE kosync_hash = ANY(?)`,
			pgtype.FlatArray[string](md5Set),
		).ToPgsql()
		if err != nil {
			return nil, fmt.Errorf("build scan hash lookup query: %w", err)
		}
		rows, err := s.pool.Query(ctx, q, args...)
		if err != nil {
			return nil, fmt.Errorf("lookup existing kosync hashes: %w", err)
		}
		for rows.Next() {
			var h string
			var bookID uuid.UUID
			if err := rows.Scan(&h, &bookID); err == nil {
				bookByHash[h] = bookID
			}
		}
		rows.Close()
	}

	for i := range candidates {
		if id, ok := bookBySHA[candidates[i].SHA256]; ok {
			candidates[i].AlreadyImported = true
			idCopy := id
			candidates[i].BookID = &idCopy
		} else if id, ok := bookByHash[candidates[i].KOSyncHash]; ok {
			candidates[i].AlreadyImported = true
			idCopy := id
			candidates[i].BookID = &idCopy
		}
	}

	return candidates, nil
}

// ListSeries returns grouped series summaries with per-user finished counts and cover book IDs.
func (s *Service) ListSeries(ctx context.Context, userID uuid.UUID) ([]SeriesSummary, error) {
	q, args, err := bqb.New(
		`SELECT
			b.series_name,
			COUNT(*)::INT AS book_count,
			COUNT(*) FILTER (WHERE rp.status = ?)::INT AS finished_count,
			(ARRAY_AGG(b.id ORDER BY b.series_index ASC NULLS LAST, b.created_at ASC))[1] AS cover_book_id
		 FROM books b
		 LEFT JOIN reading_progress rp ON rp.book_id = b.id AND rp.user_id = ?
		 WHERE b.series_name IS NOT NULL AND b.series_name <> ''
		 GROUP BY b.series_name
		 ORDER BY LOWER(b.series_name) ASC`,
		model.ProgressStatusFinished, userID,
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build list series query: %w", err)
	}

	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list series: %w", err)
	}
	defer rows.Close()

	series := make([]SeriesSummary, 0)
	for rows.Next() {
		var item SeriesSummary
		if err := rows.Scan(&item.Name, &item.BookCount, &item.FinishedCount, &item.CoverBookID); err != nil {
			return nil, fmt.Errorf("scan series summary: %w", err)
		}
		series = append(series, item)
	}
	return series, rows.Err()
}

func (s *Service) getBookFileRow(ctx context.Context, bookID uuid.UUID, variant string) (*model.BookFile, error) {
	q, args, err := bqb.New(
		`SELECT id, book_id, variant, file_path, file_name, size_bytes, sha256, metadata_rev, created_at
		 FROM book_files WHERE book_id = ? AND variant = ?`,
		bookID, variant,
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build get book_file query: %w", err)
	}
	var bf model.BookFile
	err = s.pool.QueryRow(ctx, q, args...).Scan(
		&bf.ID, &bf.BookID, &bf.Variant, &bf.FilePath, &bf.FileName,
		&bf.SizeBytes, &bf.SHA256, &bf.MetadataRev, &bf.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrFileNotFound
		}
		return nil, fmt.Errorf("get book_file: %w", err)
	}
	return &bf, nil
}

func (s *Service) fetchFilesForBooks(ctx context.Context, bookIDs []uuid.UUID) (map[uuid.UUID][]model.BookFile, error) {
	res := make(map[uuid.UUID][]model.BookFile, len(bookIDs))
	q, args, err := bqb.New(
		`SELECT id, book_id, variant, file_path, file_name, size_bytes, sha256, metadata_rev, created_at
		 FROM book_files
		 WHERE book_id = ANY(?)
		 ORDER BY variant ASC`,
		pgtype.FlatArray[uuid.UUID](bookIDs),
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build fetch book files query: %w", err)
	}
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("fetch book files: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var bf model.BookFile
		if err := rows.Scan(
			&bf.ID, &bf.BookID, &bf.Variant, &bf.FilePath, &bf.FileName,
			&bf.SizeBytes, &bf.SHA256, &bf.MetadataRev, &bf.CreatedAt,
		); err != nil {
			return nil, err
		}
		res[bf.BookID] = append(res[bf.BookID], bf)
	}
	return res, rows.Err()
}

func (s *Service) fetchShelfIDsForBooks(ctx context.Context, userID uuid.UUID, bookIDs []uuid.UUID) (map[uuid.UUID][]uuid.UUID, error) {
	res := make(map[uuid.UUID][]uuid.UUID, len(bookIDs))
	q, args, err := bqb.New(
		`SELECT sb.book_id, sb.shelf_id
		 FROM shelf_books sb
		 JOIN shelves sh ON sh.id = sb.shelf_id
		 WHERE sb.book_id = ANY(?) AND (sh.owner_user_id = ? OR sh.is_shared = TRUE)`,
		pgtype.FlatArray[uuid.UUID](bookIDs), userID,
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build fetch shelf ids query: %w", err)
	}
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("fetch shelf ids: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var bookID, shelfID uuid.UUID
		if err := rows.Scan(&bookID, &shelfID); err != nil {
			return nil, err
		}
		res[bookID] = append(res[bookID], shelfID)
	}
	return res, rows.Err()
}

func (s *Service) saveCoverFile(bookID uuid.UUID, data []byte, mime string) (string, error) {
	if err := os.MkdirAll(s.cfg.CoversDir, 0o755); err != nil {
		return "", fmt.Errorf("create covers dir: %w", err)
	}
	if mime == "" {
		mime = http.DetectContentType(data)
	}
	fileName := bookID.String() + CoverExtFromMIME(mime)
	fullPath := filepath.Join(s.cfg.CoversDir, fileName)
	if err := os.WriteFile(fullPath, data, 0o644); err != nil {
		return "", fmt.Errorf("write cover file: %w", err)
	}
	return fileName, nil
}

func insertBookHashTx(ctx context.Context, tx pgx.Tx, hash string, bookID uuid.UUID, kind, variant string, rev int) error {
	if strings.TrimSpace(hash) == "" {
		return nil
	}
	q, args, err := bqb.New(
		`INSERT INTO book_hashes (kosync_hash, book_id, kind, variant, metadata_rev)
		 VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT (kosync_hash) DO NOTHING`,
		hash, bookID, kind, variant, rev,
	).ToPgsql()
	if err != nil {
		return fmt.Errorf("build insert book_hash query: %w", err)
	}
	if _, err := tx.Exec(ctx, q, args...); err != nil {
		return fmt.Errorf("insert book_hash: %w", err)
	}
	return nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanBook(row rowScanner) (*model.Book, error) {
	var (
		b           model.Book
		authorsJSON []byte
	)
	if err := row.Scan(
		&b.ID, &b.HardcoverID, &b.HardcoverEditionID, &b.Title, &b.SortTitle,
		&authorsJSON, &b.AuthorsText, &b.SeriesName, &b.SeriesIndex, &b.Description,
		&b.Tags, &b.ISBN13, &b.PublishedYear, &b.PageCount, &b.CoverPath,
		&b.MetadataRev, &b.CreatedAt, &b.UpdatedAt,
	); err != nil {
		return nil, err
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
	return &b, nil
}

func scanBookWithProgress(row rowScanner) (model.BookDetail, error) {
	var (
		b           model.Book
		authorsJSON []byte
		rpUserID    *uuid.UUID
		rpPct       *float64
		rpLocator   *string
		rpDevice    *string
		rpDeviceID  *string
		rpStatus    *string
		rpStarted   *time.Time
		rpFinished  *time.Time
		rpUpdated   *time.Time
	)
	if err := row.Scan(
		&b.ID, &b.HardcoverID, &b.HardcoverEditionID, &b.Title, &b.SortTitle,
		&authorsJSON, &b.AuthorsText, &b.SeriesName, &b.SeriesIndex, &b.Description,
		&b.Tags, &b.ISBN13, &b.PublishedYear, &b.PageCount, &b.CoverPath,
		&b.MetadataRev, &b.CreatedAt, &b.UpdatedAt,
		&rpUserID, &rpPct, &rpLocator, &rpDevice, &rpDeviceID,
		&rpStatus, &rpStarted, &rpFinished, &rpUpdated,
	); err != nil {
		return model.BookDetail{}, err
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

	detail := model.BookDetail{
		Book:     b,
		Files:    []model.BookFile{},
		ShelfIDs: []uuid.UUID{},
	}
	if rpUserID != nil && rpPct != nil && rpStatus != nil && rpUpdated != nil {
		rp := &model.ReadingProgress{
			UserID:     *rpUserID,
			BookID:     b.ID,
			Percentage: *rpPct,
			Status:     *rpStatus,
			StartedAt:  rpStarted,
			FinishedAt: rpFinished,
			UpdatedAt:  *rpUpdated,
		}
		if rpLocator != nil {
			rp.ProgressLocator = *rpLocator
		}
		if rpDevice != nil {
			rp.Device = *rpDevice
		}
		if rpDeviceID != nil {
			rp.DeviceID = *rpDeviceID
		}
		detail.ReadingProgress = rp
	}
	return detail, nil
}

// ComputeSortTitle strips leading English articles for natural catalog sorting.
func ComputeSortTitle(title string) string {
	t := strings.TrimSpace(title)
	lower := strings.ToLower(t)
	for _, prefix := range []string{"the ", "an ", "a "} {
		if strings.HasPrefix(lower, prefix) && len(t) > len(prefix) {
			return strings.TrimSpace(t[len(prefix):])
		}
	}
	return t
}

// AuthorsText renders a comma-separated list of author names.
func AuthorsText(authors []model.Author) string {
	names := make([]string, 0, len(authors))
	for _, a := range authors {
		if n := strings.TrimSpace(a.Name); n != "" {
			names = append(names, n)
		}
	}
	return strings.Join(names, ", ")
}

func primaryAuthor(authors []model.Author) string {
	for _, a := range authors {
		if n := strings.TrimSpace(a.Name); n != "" {
			return n
		}
	}
	return "Unknown Author"
}

var unsafeDirRe = regexp.MustCompile(`[<>:"/\\|?*\x00-\x1f]+`)

// SanitizeDirName produces a filesystem-safe single directory name segment.
func SanitizeDirName(s string) string {
	s = strings.TrimSpace(unsafeDirRe.ReplaceAllString(s, ""))
	s = strings.Trim(s, ". ")
	if s == "" || s == "." || s == ".." {
		return "Unknown Author"
	}
	if len(s) > 100 {
		s = strings.TrimSpace(s[:100])
	}
	return s
}

// CoverExtFromMIME maps common cover image MIME types to file extensions.
func CoverExtFromMIME(mime string) string {
	mime = strings.ToLower(strings.TrimSpace(mime))
	switch {
	case strings.Contains(mime, "png"):
		return ".png"
	case strings.Contains(mime, "webp"):
		return ".webp"
	case strings.Contains(mime, "gif"):
		return ".gif"
	default:
		return ".jpg"
	}
}

func ensureEPUBExt(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return "book.epub"
	}
	if !strings.EqualFold(filepath.Ext(name), ".epub") {
		return name + ".epub"
	}
	return name
}

func uniqueFilePath(dir, fileName string, bookID uuid.UUID) string {
	candidate := filepath.Join(dir, fileName)
	if _, err := os.Stat(candidate); errors.Is(err, os.ErrNotExist) {
		return candidate
	}
	ext := filepath.Ext(fileName)
	base := strings.TrimSuffix(fileName, ext)
	shortID := bookID.String()[:8]
	return filepath.Join(dir, fmt.Sprintf("%s (%s)%s", base, shortID, ext))
}

func buildEPUBMetadata(
	title string,
	authors []model.Author,
	description string,
	seriesName *string,
	seriesIndex *float64,
	isbn13 *string,
	language string,
	tags []string,
	coverData []byte,
	coverMIME string,
) epub.Metadata {
	authorNames := make([]string, 0, len(authors))
	for _, a := range authors {
		if n := strings.TrimSpace(a.Name); n != "" {
			authorNames = append(authorNames, n)
		}
	}
	meta := epub.Metadata{
		Title:       title,
		Authors:     authorNames,
		Description: description,
		SeriesIndex: seriesIndex,
		Language:    language,
		Tags:        tags,
		CoverData:   coverData,
		CoverMIME:   coverMIME,
	}
	if seriesName != nil {
		meta.SeriesName = *seriesName
	}
	if isbn13 != nil {
		meta.ISBN13 = *isbn13
	}
	return meta
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	return out.Close()
}
