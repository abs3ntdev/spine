package library

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nullism/bqb"

	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/epub"
	"github.com/abs3ntdev/spine/internal/hardcover"
	"github.com/abs3ntdev/spine/internal/model"
)

var (
	ErrBookNotFound           = errors.New("book not found")
	ErrShelfNotFound          = errors.New("shelf not found")
	ErrFileNotFound           = errors.New("book file not found")
	ErrAnnotationNotFound     = errors.New("annotation not found")
	ErrBookmarkNotFound       = errors.New("bookmark not found")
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
	UserID    uuid.UUID
	Query     string
	ShelfID   *uuid.UUID
	Series    string
	Status    string
	Unmatched bool
	Sort      string
	Limit     int
	Offset    int

	// NextInSeries limits the result to one successor per completed series position.
	NextInSeries bool
}

type ListBooksResult struct {
	Items []model.BookDetail `json:"items"`
	Total int                `json:"total"`
}

// SeriesSummary summarizes a series in the library for a user.
type SeriesSummary struct {
	Name          string     `json:"name"`
	HardcoverID   *int64     `json:"hardcover_id,omitempty"`
	BookCount     int        `json:"book_count"`
	FinishedCount int        `json:"finished_count"`
	CoverBookID   *uuid.UUID `json:"cover_book_id,omitempty"`
}

// ImportParams configures importing an EPUB file into the managed library.
type ImportParams struct {
	DownloadID         *uuid.UUID // When set, record the original SourcePath in the book transaction.
	HardcoverID        *int64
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
	Series               *[]model.SeriesMembership
	SeriesName           *string
	ClearSeries          bool
	ClearSeriesIndex     bool
	ClearISBN13          bool
	ClearPublishedYear   bool
	ClearPageCount       bool
	ClearHardcover       bool
	ClearEdition         bool
	SeriesIndex          *float64
	Description          *string
	Tags                 *[]string
	ISBN13               *string
	PublishedYear        *int
	PageCount            *int
	HardcoverID          *int64
	HardcoverEditionID   *int64
	LockedFields         *[]string
	RefreshFromHardcover bool
	RefreshSeriesOnly    bool
	HardcoverToken       string
	CoverURL             string
	CoverData            []byte
	CoverMIME            string
}

// allowedLockedFields enumerates valid metadata lock field keys.
var allowedLockedFields = map[string]struct{}{
	"title":          {},
	"authors":        {},
	"series":         {},
	"description":    {},
	"tags":           {},
	"cover":          {},
	"isbn13":         {},
	"published_year": {},
	"page_count":     {},
}

// NormalizeLockedFields filters and deduplicates locked field names to allowed values.
func NormalizeLockedFields(fields []string) []string {
	out := make([]string, 0, len(fields))
	seen := make(map[string]struct{}, len(fields))
	for _, f := range fields {
		key := strings.ToLower(strings.TrimSpace(f))
		if _, ok := allowedLockedFields[key]; !ok {
			continue
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, key)
	}
	return out
}

// ReplaceEPUBResult summarizes an EPUB replacement and automatic re-anchoring pass.
type ReplaceEPUBResult struct {
	Book                  *model.BookDetail `json:"book"`
	ReanchoredProgress    int               `json:"reanchored_progress"`
	ReanchoredAnnotations int               `json:"reanchored_annotations"`
	UnanchoredAnnotations int               `json:"unanchored_annotations"`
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

	from := bqb.New(`FROM books b
		LEFT JOIN reading_progress rp ON rp.book_id = b.id AND rp.user_id = ?`, f.UserID)
	where := bqb.Optional("WHERE")
	if q := strings.TrimSpace(f.Query); q != "" {
		// The generated vector covers title, author and primary series. Keep
		// mixed queries (e.g. author + secondary series) working as well.
		where.And(`(b.search_tsv @@ plainto_tsquery('simple', ?) OR EXISTS (
			SELECT 1 FROM book_series_entries se
			WHERE se.book_id = b.id AND NOT se.is_primary
			  AND (b.search_tsv || to_tsvector('simple', se.name)) @@ plainto_tsquery('simple', ?)
		))`, q, q)
	}
	if f.ShelfID != nil {
		where.And(`EXISTS (
			SELECT 1 FROM shelf_books sb JOIN shelves sh ON sh.id = sb.shelf_id
			WHERE sb.book_id = b.id AND sh.id = ? AND (sh.owner_user_id = ? OR sh.is_shared)
		)`, *f.ShelfID, f.UserID)
	}
	series := strings.TrimSpace(f.Series)
	if series != "" {
		from.Space(`JOIN book_series_entries selected ON selected.book_id = b.id AND selected.name = ?`, series)
	}
	if f.NextInSeries {
		from.Space(nextInSeriesJoin, f.UserID)
	}
	switch strings.TrimSpace(f.Status) {
	case model.ProgressStatusUnread:
		where.And(`(rp.status IS NULL OR rp.status = ?)`, model.ProgressStatusUnread)
	case model.ProgressStatusReading, model.ProgressStatusFinished:
		where.And(`rp.status = ?`, strings.TrimSpace(f.Status))
	}
	if f.Unmatched {
		where.And(`b.hardcover_id IS NULL`)
	}

	countQ := bqb.New(`SELECT COUNT(*) ? ?`, from, where)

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
		switch {
		case series != "":
			orderClause = "ORDER BY selected.position NULLS LAST, LOWER(b.sort_title), b.id"
		case f.NextInSeries:
			orderClause = "ORDER BY recommendation.name, b.id"
		default:
			orderClause = "ORDER BY b.series_name NULLS LAST, b.series_index NULLS LAST, LOWER(b.sort_title), b.id"
		}
	case "progress":
		orderClause = "ORDER BY COALESCE(rp.updated_at, to_timestamp(0)) DESC, b.created_at DESC, b.id DESC"
	case "finished":
		orderClause = "ORDER BY COALESCE(rp.finished_at, rp.updated_at) DESC NULLS LAST, b.id DESC"
	}

	listQ := bqb.New(
		`SELECT b.id, b.hardcover_id, b.hardcover_edition_id, b.title, b.sort_title,
		        b.authors, b.authors_text, b.series_name, b.series_index, b.description,
		        b.tags, b.isbn13, b.published_year, b.page_count, b.cover_path,
		        b.locked_fields, b.metadata_rev, b.created_at, b.updated_at,
		        rp.user_id, rp.percentage, rp.progress_locator, rp.device, rp.device_id,
		        rp.status, rp.spine_index, rp.char_offset, rp.true_percentage,
		        rp.chapter_title, rp.context_snippet, rp.started_at, rp.finished_at, rp.updated_at
		 ? ?`,
		from, where,
	).Space(orderClause).Space(`LIMIT ? OFFSET ?`, limit, offset)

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
		seriesByBook, err := fetchBookSeries(ctx, s.pool, bookIDs)
		if err != nil {
			return nil, err
		}
		for i := range items {
			id := items[i].Book.ID
			items[i].Book.Series = seriesByBook[id]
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
	book, err := readBook(s.pool.QueryRow(ctx, selectBook, bookID))
	if err != nil {
		return nil, err
	}
	if err := loadBookSeries(ctx, s.pool, book); err != nil {
		return nil, err
	}
	return book, nil
}

const selectBook = `SELECT id, hardcover_id, hardcover_edition_id, title, sort_title,
        authors, authors_text, series_name, series_index, description,
        tags, isbn13, published_year, page_count, cover_path,
        locked_fields, metadata_rev, created_at, updated_at
 FROM books WHERE id = $1`

func readBook(row pgx.Row) (*model.Book, error) {
	b, err := scanBook(row)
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
		        b.locked_fields, b.metadata_rev, b.created_at, b.updated_at,
		        rp.user_id, rp.percentage, rp.progress_locator, rp.device, rp.device_id,
		        rp.status, rp.spine_index, rp.char_offset, rp.true_percentage,
		        rp.chapter_title, rp.context_snippet, rp.started_at, rp.finished_at, rp.updated_at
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

	if err := loadBookSeries(ctx, s.pool, &detail.Book); err != nil {
		return nil, err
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

	parsed, err := readEPUBMetadata(p.SourcePath)
	if err != nil {
		return nil, err
	}
	rawSHA256, err := epub.FileSHA256(p.SourcePath)
	if err != nil {
		return nil, fmt.Errorf("compute source sha256: %w", err)
	}
	rawPartialMD5, err := epub.PartialMD5(p.SourcePath)
	if err != nil {
		return nil, fmt.Errorf("compute source partial md5: %w", err)
	}

	hardcoverID := p.HardcoverID
	if hardcoverID == nil && p.HardcoverBook != nil && p.HardcoverBook.ID > 0 {
		hardcoverID = &p.HardcoverBook.ID
	}
	if dupErr, err := s.findDuplicateBook(ctx, rawSHA256, rawPartialMD5, hardcoverID); err != nil {
		return nil, err
	} else if dupErr != nil {
		return nil, dupErr
	}

	// Merge metadata: explicit params > HardcoverBook > parsed EPUB > filename fallback.
	series, err := importSeries(p, parsed)
	if err != nil {
		return nil, err
	}
	var (
		title              = strings.TrimSpace(p.Title)
		authors            = p.Authors
		description        = strings.TrimSpace(p.Description)
		isbn13             = p.ISBN13
		publishedYear      = p.PublishedYear
		pageCount          = p.PageCount
		tags               = p.Tags
		hardcoverEditionID = p.HardcoverEditionID
		coverData          []byte
		coverMIME          string
	)

	if p.HardcoverBook != nil {
		hc := p.HardcoverBook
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
	change := storageChange{s: s}
	defer change.discard()
	bakeMeta := buildEPUBMetadata(
		title,
		authors,
		description,
		series,
		isbn13,
		parsed.Language,
		tags,
		coverData,
		coverMIME,
	)
	destPath, err := change.bake(bookID, p.SourcePath, bakeMeta)
	if err != nil {
		return nil, err
	}

	fileStat, err := os.Stat(destPath)
	if err != nil {
		return nil, fmt.Errorf("stat managed epub: %w", err)
	}
	sha256Hex, err := epub.FileSHA256(destPath)
	if err != nil {
		return nil, fmt.Errorf("compute managed sha256: %w", err)
	}
	bakedPartialMD5, err := epub.PartialMD5(destPath)
	if err != nil {
		return nil, fmt.Errorf("compute managed partial md5: %w", err)
	}

	var coverRelPath string
	if len(coverData) > 0 {
		if coverRelPath, err = change.cover(bookID, coverData, coverMIME); err != nil {
			return nil, fmt.Errorf("save cover image: %w", err)
		}
	}

	authorsJSON, err := json.Marshal(authors)
	if err != nil {
		return nil, fmt.Errorf("marshal authors: %w", err)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin import tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	seriesName, seriesIndex := primarySeries(series)
	insertBookQ, insertBookArgs, err := bqb.New(
		`INSERT INTO books (
			id, hardcover_id, hardcover_edition_id, title, sort_title, authors, authors_text,
			series_name, series_index, description, tags, isbn13, published_year, page_count,
			cover_path, metadata_rev
		 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1)
		 RETURNING id, hardcover_id, hardcover_edition_id, title, sort_title,
		           authors, authors_text, series_name, series_index, description,
		           tags, isbn13, published_year, page_count, cover_path,
		           locked_fields, metadata_rev, created_at, updated_at`,
		bookID, hardcoverID, hardcoverEditionID, title, ComputeSortTitle(title), authorsJSON, authorsText,
		seriesName, seriesIndex, description, pgtype.FlatArray[string](tags), isbn13, publishedYear, pageCount,
		coverRelPath,
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build insert book query: %w", err)
	}

	book, err := scanBook(tx.QueryRow(ctx, insertBookQ, insertBookArgs...))
	if err != nil {
		_ = tx.Rollback(ctx) // Release the connection before looking up the conflict.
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

	book.Series = series
	if err := replaceBookSeries(ctx, tx, book); err != nil {
		return nil, err
	}
	managedFileName, err := allocateFilename(ctx, tx, book, 1)
	if err != nil {
		return nil, err
	}
	insertFileQ, insertFileArgs, err := bqb.New(
		`INSERT INTO book_files (book_id, variant, file_path, file_name, size_bytes, sha256, metadata_rev)
		 VALUES (?, ?, ?, ?, ?, ?, 1)
		 RETURNING id, book_id, variant, file_path, file_name, size_bytes, sha256, metadata_rev, created_at`,
		book.ID, model.VariantStandard, destPath, managedFileName, fileStat.Size(), sha256Hex,
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build insert book_file query: %w", err)
	}

	var bf model.BookFile
	if err := tx.QueryRow(ctx, insertFileQ, insertFileArgs...).Scan(
		&bf.ID, &bf.BookID, &bf.Variant, &bf.FilePath, &bf.FileName,
		&bf.SizeBytes, &bf.SHA256, &bf.MetadataRev, &bf.CreatedAt,
	); err != nil {
		return nil, fmt.Errorf("insert book_file: %w", err)
	}

	hashes := []struct {
		hash string
		kind string
		rev  int
	}{
		{hash: bakedPartialMD5, kind: model.HashKindPartialMD5, rev: 1},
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
		if origMD5 != "" && origMD5 != epub.FilenameMD5(managedFileName) {
			hashes = append(hashes, struct {
				hash string
				kind string
				rev  int
			}{hash: origMD5, kind: model.HashKindFilenameMD5, rev: 0})
		}
	}

	for _, h := range hashes {
		if err := insertBookHashTx(ctx, tx, h.hash, book.ID, h.kind, model.VariantStandard, h.rev); err != nil {
			return nil, err
		}
	}

	shelfIDs := []uuid.UUID{}
	if p.ShelfID != nil {
		if err := addBookToShelfTx(ctx, tx, p.UploadedBy, *p.ShelfID, book.ID); err != nil {
			return nil, fmt.Errorf("add imported book to shelf: %w", err)
		}
		shelfIDs = append(shelfIDs, *p.ShelfID)
	}

	if p.DownloadID != nil {
		_, err := tx.Exec(ctx, `INSERT INTO download_imports (download_id, candidate_path, book_id)
			VALUES ($1, $2, $3)`, *p.DownloadID, p.SourcePath, book.ID)
		if err != nil {
			return nil, fmt.Errorf("record download import: %w", err)
		}
	}

	if err := change.commit(ctx, tx); err != nil {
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
	tx, book, err := s.lockBookWithSeries(ctx, bookID)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	originalSeries := book.Series
	if p.RefreshSeriesOnly {
		series, err := s.refreshSeries(ctx, book, p.HardcoverToken)
		if err != nil {
			return nil, err
		}
		// Ignore unrelated edits, including any proposed change of Hardcover ID.
		p = UpdateBookParams{RefreshSeriesOnly: true}
		setBookSeries(book, series)
		book.LockedFields = slices.DeleteFunc(book.LockedFields, func(key string) bool { return key == "series" })
	} else {
		// Reject invalid edits before touching files or requesting remote metadata.
		series, err := p.updatedSeries(book.Series)
		if err != nil {
			return nil, err
		}
		setBookSeries(book, series)
	}

	// Apply metadata field lock updates first so Hardcover refresh respects them immediately.
	if p.LockedFields != nil {
		book.LockedFields = NormalizeLockedFields(*p.LockedFields)
	}
	if book.LockedFields == nil {
		book.LockedFields = []string{}
	}

	// Fast path: when only locked_fields changed, persist without re-baking the EPUB.
	onlyLocks := p.LockedFields != nil && p.Series == nil &&
		!p.ClearSeriesIndex && !p.ClearISBN13 && !p.ClearPublishedYear && !p.ClearPageCount &&
		!p.ClearHardcover && !p.ClearEdition &&
		p.Title == nil && p.Authors == nil && p.SeriesName == nil && !p.ClearSeries &&
		p.SeriesIndex == nil && p.Description == nil && p.Tags == nil &&
		p.ISBN13 == nil && p.PublishedYear == nil && p.PageCount == nil &&
		p.HardcoverID == nil && p.HardcoverEditionID == nil &&
		!p.RefreshFromHardcover && strings.TrimSpace(p.CoverURL) == "" && len(p.CoverData) == 0
	if onlyLocks || (p.RefreshSeriesOnly && sameSeries(originalSeries, book.Series)) {
		_, execErr := tx.Exec(
			ctx,
			`UPDATE books SET locked_fields = $1, updated_at = NOW()
			 WHERE id = $2 AND locked_fields IS DISTINCT FROM $1`,
			book.LockedFields,
			book.ID,
		)
		if execErr != nil {
			return nil, fmt.Errorf("update locked_fields: %w", execErr)
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, fmt.Errorf("commit locked_fields: %w", err)
		}
		return s.GetBookDetail(ctx, userID, bookID)
	}

	stdFile, err := getBookFileRow(ctx, tx, bookID, model.VariantStandard)
	if err != nil {
		return nil, err
	}
	locked := make(map[string]bool, len(book.LockedFields))
	for _, lf := range book.LockedFields {
		locked[lf] = true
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

	// Optional Hardcover re-match/refresh (respecting locked_fields).
	if p.ClearHardcover {
		book.HardcoverID = nil
		book.HardcoverEditionID = nil
	} else {
		if p.HardcoverID != nil {
			book.HardcoverID = p.HardcoverID
		}
		if p.RefreshFromHardcover && book.HardcoverID != nil && s.hc != nil {
			hcBook, hcErr := s.hc.GetBook(ctx, p.HardcoverToken, *book.HardcoverID)
			if hcErr != nil {
				return nil, fmt.Errorf("fetch hardcover book %d: %w", *book.HardcoverID, hcErr)
			}
			if hcBook != nil {
				if !locked["title"] && p.Title == nil && strings.TrimSpace(hcBook.Title) != "" {
					book.Title = strings.TrimSpace(hcBook.Title)
				}
				if !locked["authors"] && p.Authors == nil && len(hcBook.Authors) > 0 {
					book.Authors = hcBook.Authors
				}
				if !locked["description"] && p.Description == nil && strings.TrimSpace(hcBook.Description) != "" {
					book.Description = strings.TrimSpace(hcBook.Description)
				}
				explicitSeries := p.Series != nil || p.SeriesName != nil || p.ClearSeries
				if !locked["series"] && !explicitSeries {
					series, err := normalizeSeries(hardcoverSeries(hcBook))
					if err == nil && len(series) > 0 {
						if p.SeriesIndex != nil || p.ClearSeriesIndex {
							series[0].Position = p.SeriesIndex
						}
						setBookSeries(book, series)
					}
				}
				if !locked["isbn13"] && p.ISBN13 == nil && strings.TrimSpace(hcBook.ISBN13) != "" {
					v := strings.TrimSpace(hcBook.ISBN13)
					book.ISBN13 = &v
				}
				if !locked["published_year"] && p.PublishedYear == nil && hcBook.PublishedYear != nil {
					book.PublishedYear = hcBook.PublishedYear
				}
				if !locked["page_count"] && p.PageCount == nil && hcBook.PageCount != nil {
					book.PageCount = hcBook.PageCount
				}
				if !locked["tags"] && p.Tags == nil && len(hcBook.Tags) > 0 {
					book.Tags = hcBook.Tags
				}
				if p.HardcoverEditionID == nil && hcBook.DefaultEditionID != nil {
					book.HardcoverEditionID = hcBook.DefaultEditionID
				}
				if !locked["cover"] && len(coverData) == 0 && hcBook.CoverURL != "" {
					if data, mime, dlErr := s.hc.DownloadCover(ctx, hcBook.CoverURL); dlErr == nil && len(data) > 0 {
						coverData = data
						coverMIME = mime
					} else if dlErr != nil {
						s.log.Warn("download hardcover cover during update failed", "error", dlErr)
					}
				}
			}
		}
	}
	if !p.ClearHardcover && (p.HardcoverEditionID != nil || p.ClearEdition) {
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
	if p.Description != nil {
		book.Description = strings.TrimSpace(*p.Description)
	}
	if p.Tags != nil {
		book.Tags = *p.Tags
	}
	if book.Tags == nil {
		book.Tags = []string{}
	}
	if p.ClearISBN13 {
		book.ISBN13 = nil
	} else if p.ISBN13 != nil {
		v := strings.TrimSpace(*p.ISBN13)
		if v == "" {
			book.ISBN13 = nil
		} else {
			book.ISBN13 = &v
		}
	}
	if p.PublishedYear != nil || p.ClearPublishedYear {
		book.PublishedYear = p.PublishedYear
	}
	if p.PageCount != nil || p.ClearPageCount {
		book.PageCount = p.PageCount
	}

	if !p.RefreshSeriesOnly {
		book.SortTitle = ComputeSortTitle(book.Title)
		book.AuthorsText = AuthorsText(book.Authors)
	}
	newRev := book.MetadataRev + 1

	change := storageChange{s: s, retired: []string{stdFile.FilePath}}
	defer change.discard()
	oldCoverPath := s.GetCoverFilePath(book)
	if len(coverData) > 0 {
		rel, err := change.cover(book.ID, coverData, coverMIME)
		if err != nil {
			return nil, fmt.Errorf("save updated cover: %w", err)
		}
		change.retired = append(change.retired, oldCoverPath)
		book.CoverPath = rel
	} else if book.CoverPath != "" {
		// Load existing cover bytes so re-baking retains the cover if needed.
		if data, err := os.ReadFile(oldCoverPath); err == nil && len(data) > 0 {
			coverData = data
			coverMIME = http.DetectContentType(data)
		}
	}

	bakeMeta := buildEPUBMetadata(
		book.Title,
		book.Authors,
		book.Description,
		book.Series,
		book.ISBN13,
		"",
		book.Tags,
		coverData,
		coverMIME,
	)
	destPath, err := change.bake(bookID, stdFile.FilePath, bakeMeta)
	if err != nil {
		return nil, fmt.Errorf("re-bake epub metadata: %w", err)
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

	book.MetadataRev = newRev
	if err := updateBookMetadataTx(ctx, tx, book, p.RefreshSeriesOnly); err != nil {
		return nil, err
	}
	if !sameSeries(originalSeries, book.Series) {
		if err := replaceBookSeries(ctx, tx, book); err != nil {
			return nil, err
		}
	}

	managedFileName, err := allocateFilename(ctx, tx, book, newRev)
	if err != nil {
		return nil, err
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

	if err := change.invalidatePicco(ctx, tx, bookID); err != nil {
		return nil, err
	}
	if err := change.commit(ctx, tx); err != nil {
		return nil, fmt.Errorf("commit update book tx: %w", err)
	}

	return s.GetBookDetail(ctx, userID, bookID)
}

func updateBookMetadataTx(ctx context.Context, tx pgx.Tx, book *model.Book, seriesOnly bool) error {
	if seriesOnly {
		_, err := tx.Exec(
			ctx,
			`UPDATE books SET series_name = $1, series_index = $2, locked_fields = $3,
			 metadata_rev = $4, updated_at = NOW() WHERE id = $5`,
			book.SeriesName,
			book.SeriesIndex,
			book.LockedFields,
			book.MetadataRev,
			book.ID,
		)
		if err != nil {
			return fmt.Errorf("update book series: %w", err)
		}
		return nil
	}
	authorsJSON, err := json.Marshal(book.Authors)
	if err != nil {
		return fmt.Errorf("marshal authors: %w", err)
	}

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
			locked_fields = ?,
			metadata_rev = ?,
			updated_at = NOW()
		 WHERE id = ?`,
		book.HardcoverID, book.HardcoverEditionID, book.Title, book.SortTitle,
		authorsJSON, book.AuthorsText, book.SeriesName, book.SeriesIndex,
		book.Description, pgtype.FlatArray[string](book.Tags), book.ISBN13,
		book.PublishedYear, book.PageCount, book.CoverPath,
		pgtype.FlatArray[string](book.LockedFields), book.MetadataRev, book.ID,
	).ToPgsql()
	if err != nil {
		return fmt.Errorf("build update book query: %w", err)
	}
	if _, err := tx.Exec(ctx, updBookQ, updBookArgs...); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return ErrDuplicateHardcoverBook
		}
		return fmt.Errorf("update book: %w", err)
	}
	return nil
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

// ReplaceBookEPUB replaces the managed EPUB file for an existing catalog entry while preserving
// its metadata, cover, and historical KOSync hashes, then automatically re-anchors all users'
// reading progress (via context snippets) and live annotations (via quote text) to the new EPUB.
func (s *Service) ReplaceBookEPUB(
	ctx context.Context,
	userID, bookID uuid.UUID,
	srcPath, origFilename string,
) (*ReplaceEPUBResult, error) {
	if strings.TrimSpace(srcPath) == "" {
		return nil, errors.New("source path is required")
	}

	tx, book, err := s.lockBookWithSeries(ctx, bookID)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	stdFile, err := getBookFileRow(ctx, tx, bookID, model.VariantStandard)
	if err != nil {
		return nil, err
	}

	parsed, err := readEPUBMetadata(srcPath)
	if err != nil {
		return nil, err
	}
	rawPartialMD5, err := epub.PartialMD5(srcPath)
	if err != nil {
		return nil, fmt.Errorf("compute replacement partial md5: %w", err)
	}

	var coverData []byte
	var coverMIME string
	if coverPath := s.GetCoverFilePath(book); coverPath != "" {
		if data, err := os.ReadFile(coverPath); err == nil && len(data) > 0 {
			coverData = data
			coverMIME = http.DetectContentType(data)
		}
	}

	newRev := book.MetadataRev + 1
	change := storageChange{s: s, retired: []string{stdFile.FilePath}}
	defer change.discard()
	bakeMeta := buildEPUBMetadata(
		book.Title,
		book.Authors,
		book.Description,
		book.Series,
		book.ISBN13,
		parsed.Language,
		book.Tags,
		coverData,
		coverMIME,
	)
	// Capture the original snippet windows before retiring the previous revision.
	// An unreadable original still permits verified locators or legacy text search.
	oldDOM, _ := epub.OpenBookDOM(stdFile.FilePath)
	destPath, err := change.bake(bookID, srcPath, bakeMeta)
	if err != nil {
		return nil, fmt.Errorf("bake replacement epub: %w", err)
	}

	fileStat, err := os.Stat(destPath)
	if err != nil {
		return nil, fmt.Errorf("stat replaced epub: %w", err)
	}
	sha256Hex, err := epub.FileSHA256(destPath)
	if err != nil {
		return nil, fmt.Errorf("compute replaced sha256: %w", err)
	}
	bakedPartialMD5, err := epub.PartialMD5(destPath)
	if err != nil {
		return nil, fmt.Errorf("compute replaced partial md5: %w", err)
	}

	newDOM, err := epub.OpenBookDOM(destPath)
	if err != nil {
		return nil, epubInputError(err)
	}

	updBookQ, updBookArgs, err := bqb.New(
		`UPDATE books SET metadata_rev = ?, updated_at = NOW() WHERE id = ?`,
		newRev, book.ID,
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build update book rev query: %w", err)
	}
	if _, err := tx.Exec(ctx, updBookQ, updBookArgs...); err != nil {
		return nil, fmt.Errorf("update book rev: %w", err)
	}

	managedFileName, err := allocateFilename(ctx, tx, book, newRev)
	if err != nil {
		return nil, err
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
		return nil, fmt.Errorf("build update replaced book_file query: %w", err)
	}
	if _, err := tx.Exec(ctx, updFileQ, updFileArgs...); err != nil {
		return nil, fmt.Errorf("update replaced book_file: %w", err)
	}

	// Append new hashes without ever deleting historical hashes.
	if err := insertBookHashTx(ctx, tx, bakedPartialMD5, book.ID, model.HashKindPartialMD5, model.VariantStandard, newRev); err != nil {
		return nil, err
	}
	if rawPartialMD5 != "" && rawPartialMD5 != bakedPartialMD5 {
		if err := insertBookHashTx(ctx, tx, rawPartialMD5, book.ID, model.HashKindPartialMD5, model.VariantStandard, 0); err != nil {
			return nil, err
		}
	}
	if origFilename != "" {
		origMD5 := epub.FilenameMD5(filepath.Base(origFilename))
		if origMD5 != "" && origMD5 != epub.FilenameMD5(managedFileName) {
			if err := insertBookHashTx(ctx, tx, origMD5, book.ID, model.HashKindFilenameMD5, model.VariantStandard, 0); err != nil {
				return nil, err
			}
		}
	}

	if err := change.invalidatePicco(ctx, tx, bookID); err != nil {
		return nil, err
	}

	reanchoredProgress := 0
	reanchoredAnnotations := 0
	unanchoredAnnotations := 0

	if newDOM != nil {
		// Re-anchor every user's reading_progress on this book using stored context_snippet.
		rpQ, rpArgs, err := bqb.New(
			`SELECT user_id, context_snippet, progress_locator, spine_index, char_offset
			 FROM reading_progress
			 WHERE book_id = ? AND context_snippet <> ''`,
			book.ID,
		).ToPgsql()
		if err != nil {
			return nil, fmt.Errorf("build reanchor progress query: %w", err)
		}
		type rpRow struct {
			userID uuid.UUID
			anchor epub.ProgressAnchor
		}
		rpRows, err := tx.Query(ctx, rpQ, rpArgs...)
		if err != nil {
			return nil, fmt.Errorf("query reading progress for reanchor: %w", err)
		}
		var progressTargets []rpRow
		for rpRows.Next() {
			var r rpRow
			a := &r.anchor
			if scanErr := rpRows.Scan(&r.userID, &a.Snippet, &a.Locator, &a.Spine, &a.CharOffset); scanErr != nil {
				rpRows.Close()
				return nil, fmt.Errorf("scan reading progress for reanchor: %w", scanErr)
			}
			progressTargets = append(progressTargets, r)
		}
		if err := rpRows.Err(); err != nil {
			rpRows.Close()
			return nil, err
		}
		rpRows.Close()

		for _, target := range progressTargets {
			canon := epub.ReanchorProgress(oldDOM, newDOM, target.anchor)
			if canon == nil {
				continue
			}
			updRPQ, updRPArgs, err := bqb.New(
				`UPDATE reading_progress
				 SET progress_locator = ?,
				     spine_index = ?,
				     char_offset = ?,
				     true_percentage = ?,
				     chapter_title = ?,
				     context_snippet = ?,
				     position_json = NULL,
				     updated_at = NOW()
				 WHERE user_id = ? AND book_id = ?`,
				canon.XPath, canon.Spine, canon.CharOffset, canon.TruePercentage, canon.ChapterTitle, canon.ContextSnippet,
				target.userID, book.ID,
			).ToPgsql()
			if err != nil {
				return nil, fmt.Errorf("build update reanchored progress query: %w", err)
			}
			if _, err := tx.Exec(ctx, updRPQ, updRPArgs...); err != nil {
				return nil, fmt.Errorf("update reanchored progress: %w", err)
			}
			reanchoredProgress++
		}

		// Re-anchor every live annotation on this book by quote text.
		reanchoredAnnotations, unanchoredAnnotations, err = reanchorAnnotationsTx(ctx, tx, newDOM, book.ID, nil, false)
		if err != nil {
			return nil, err
		}
	}

	if err := change.commit(ctx, tx); err != nil {
		return nil, fmt.Errorf("commit replace epub tx: %w", err)
	}

	detail, err := s.GetBookDetail(ctx, userID, bookID)
	if err != nil {
		return nil, err
	}

	return &ReplaceEPUBResult{
		Book:                  detail,
		ReanchoredProgress:    reanchoredProgress,
		ReanchoredAnnotations: reanchoredAnnotations,
		UnanchoredAnnotations: unanchoredAnnotations,
	}, nil
}

// ReanchorUserBookAnnotations attempts to anchor any unanchored annotations for a user and book
// against the book's standard EPUB DOM (e.g., after linking an unlinked document hash).
func (s *Service) ReanchorUserBookAnnotations(ctx context.Context, userID, bookID uuid.UUID) (int, error) {
	stdFile, err := s.getBookFileRow(ctx, bookID, model.VariantStandard)
	if err != nil {
		return 0, nil
	}
	dom, err := epub.OpenBookDOM(stdFile.FilePath)
	if err != nil || dom == nil {
		return 0, nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	reanchored, _, err := reanchorAnnotationsTx(ctx, tx, dom, bookID, &userID, true)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return reanchored, nil
}

func reanchorAnnotationsTx(
	ctx context.Context,
	tx pgx.Tx,
	dom *epub.BookDOM,
	bookID uuid.UUID,
	onlyUserID *uuid.UUID,
	onlyUnanchored bool,
) (int, int, error) {
	q := bqb.New(
		`SELECT id, spine, text, ko_datetime, pos0, pos1
		 FROM annotations
		 WHERE book_id = ? AND deleted = FALSE AND text <> ''`,
		bookID,
	)
	if onlyUserID != nil {
		q.Space(`AND user_id = ?`, *onlyUserID)
	}
	if onlyUnanchored {
		q.Space(`AND (unanchored = TRUE OR pos0 = '')`)
	}
	sqlStr, args, err := q.ToPgsql()
	if err != nil {
		return 0, 0, fmt.Errorf("build reanchor annotations query: %w", err)
	}

	type annRow struct {
		id         uuid.UUID
		spine      int
		text       string
		koDatetime *string
		loc        epub.XPointerRange
	}
	rows, err := tx.Query(ctx, sqlStr, args...)
	if err != nil {
		return 0, 0, fmt.Errorf("query annotations for reanchor: %w", err)
	}
	var targets []annRow
	for rows.Next() {
		var r annRow
		if scanErr := rows.Scan(&r.id, &r.spine, &r.text, &r.koDatetime, &r.loc.Pos0, &r.loc.Pos1); scanErr != nil {
			rows.Close()
			return 0, 0, fmt.Errorf("scan annotation for reanchor: %w", scanErr)
		}
		targets = append(targets, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, 0, err
	}
	rows.Close()

	reanchored := 0
	unanchored := 0

	for _, target := range targets {
		xpRange := epub.ReanchorAnnotation(dom, target.loc, target.text)
		matchedSpine := target.spine

		if xpRange == nil || xpRange.Pos0 == "" {
			updQ, updArgs, qErr := bqb.New(
				`UPDATE annotations SET unanchored = TRUE, updated_at = NOW() WHERE id = ?`,
				target.id,
			).ToPgsql()
			if qErr != nil {
				return 0, 0, qErr
			}
			if _, execErr := tx.Exec(ctx, updQ, updArgs...); execErr != nil {
				return 0, 0, execErr
			}
			unanchored++
			continue
		}

		var startOff, endOff *int64
		if offsets := epub.XPointersToOffsets(dom, xpRange.Pos0, xpRange.Pos1, target.text); offsets != nil {
			matchedSpine = offsets.Spine
			so := int64(offsets.Start)
			eo := int64(offsets.End)
			startOff = &so
			endOff = &eo
		}

		var koKey *string
		if target.koDatetime != nil && *target.koDatetime != "" {
			sum := md5.Sum([]byte(*target.koDatetime + "|" + xpRange.Pos0))
			k := hex.EncodeToString(sum[:])
			koKey = &k
		}

		updQ, updArgs, qErr := bqb.New(
			`UPDATE annotations
			 SET spine = ?,
			     start_offset = ?,
			     end_offset = ?,
			     pos0 = ?,
			     pos1 = ?,
			     ko_key = COALESCE(?, ko_key),
			     unanchored = FALSE,
			     version = version + 1,
			     revision = nextval('sync_revision_seq'),
			     updated_at = NOW()
			 WHERE id = ?`,
			matchedSpine, startOff, endOff, xpRange.Pos0, xpRange.Pos1, koKey, target.id,
		).ToPgsql()
		if qErr != nil {
			return 0, 0, qErr
		}
		if _, execErr := tx.Exec(ctx, updQ, updArgs...); execErr != nil {
			return 0, 0, execErr
		}
		reanchored++
	}

	return reanchored, unanchored, nil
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
	tx, book, err := s.lockBook(ctx, bookID)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	rows, err := tx.Query(ctx, `SELECT file_path FROM book_files WHERE book_id = $1`, bookID)
	if err != nil {
		return err
	}
	paths, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	change := storageChange{s: s, retired: append(paths, s.GetCoverFilePath(book))}
	tag, err := tx.Exec(ctx, `DELETE FROM books WHERE id = $1`, bookID)
	if err != nil {
		return fmt.Errorf("delete book: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrBookNotFound
	}

	return change.commit(ctx, tx)
}

// EnsurePiccoVariant ensures an up-to-date e-ink optimized EPUB variant exists in CacheDir,
// updates book_files, and appends its KOSync partial MD5 hash to book_hashes.
func (s *Service) EnsurePiccoVariant(ctx context.Context, bookID uuid.UUID) (*model.BookFile, error) {
	tx, book, err := s.lockBook(ctx, bookID)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	existing, err := getBookFileRow(ctx, tx, bookID, model.VariantPicco)
	if err == nil && existing.MetadataRev == book.MetadataRev {
		if _, statErr := os.Stat(existing.FilePath); statErr == nil {
			return existing, nil
		}
	} else if err != nil && !errors.Is(err, ErrFileNotFound) {
		return nil, err
	}

	stdFile, err := getBookFileRow(ctx, tx, bookID, model.VariantStandard)
	if err != nil {
		return nil, err
	}

	change := storageChange{s: s}
	defer change.discard()
	if existing != nil {
		change.retired = append(change.retired, existing.FilePath)
	}
	piccoPath, err := change.reserveEPUB(s.cfg.CacheDir, bookID)
	if err != nil {
		return nil, fmt.Errorf("reserve picco epub: %w", err)
	}
	if err := epub.OptimizeForPicco(stdFile.FilePath, piccoPath, 800); err != nil {
		return nil, fmt.Errorf("optimize epub for picco: %w", err)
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

	if err := change.commit(ctx, tx); err != nil {
		return nil, fmt.Errorf("commit picco tx: %w", err)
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
			se.name,
			CASE WHEN MIN(se.hardcover_id) = MAX(se.hardcover_id) THEN MIN(se.hardcover_id) END,
			COUNT(*)::INT AS book_count,
			COUNT(*) FILTER (WHERE rp.status = ?)::INT AS finished_count,
			(ARRAY_AGG(b.id ORDER BY se.position NULLS LAST, b.created_at, b.id))[1] AS cover_book_id
		 FROM book_series_entries se
		 JOIN books b ON b.id = se.book_id
		 LEFT JOIN reading_progress rp ON rp.book_id = b.id AND rp.user_id = ?
		 GROUP BY se.name
		 ORDER BY LOWER(se.name), se.name`,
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
		if err := rows.Scan(
			&item.Name,
			&item.HardcoverID,
			&item.BookCount,
			&item.FinishedCount,
			&item.CoverBookID,
		); err != nil {
			return nil, fmt.Errorf("scan series summary: %w", err)
		}
		series = append(series, item)
	}
	return series, rows.Err()
}

func (s *Service) getBookFileRow(ctx context.Context, bookID uuid.UUID, variant string) (*model.BookFile, error) {
	return getBookFileRow(ctx, s.pool, bookID, variant)
}

type rowQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func getBookFileRow(ctx context.Context, qx rowQuerier, bookID uuid.UUID, variant string) (*model.BookFile, error) {
	q, args, err := bqb.New(
		`SELECT id, book_id, variant, file_path, file_name, size_bytes, sha256, metadata_rev, created_at
		 FROM book_files WHERE book_id = ? AND variant = ?`,
		bookID, variant,
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build get book_file query: %w", err)
	}
	var bf model.BookFile
	err = qx.QueryRow(ctx, q, args...).Scan(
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

func insertBookHashTx(ctx context.Context, tx pgx.Tx, hash string, bookID uuid.UUID, kind, variant string, rev int) error {
	_, err := claimBookHashTx(ctx, tx, hash, bookID, kind, variant, rev)
	return err
}

func claimBookHashTx(
	ctx context.Context,
	tx pgx.Tx,
	hash string,
	bookID uuid.UUID,
	kind, variant string,
	rev int,
) (bool, error) {
	if strings.TrimSpace(hash) == "" {
		return false, nil
	}
	q, args, err := bqb.New(
		`INSERT INTO book_hashes (kosync_hash, book_id, kind, variant, metadata_rev)
		 VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT (kosync_hash) DO UPDATE
		 SET metadata_rev = GREATEST(book_hashes.metadata_rev, EXCLUDED.metadata_rev)
		 WHERE book_hashes.book_id = EXCLUDED.book_id
		   AND book_hashes.kind = EXCLUDED.kind
		   AND book_hashes.variant = EXCLUDED.variant`,
		hash, bookID, kind, variant, rev,
	).ToPgsql()
	if err != nil {
		return false, fmt.Errorf("build insert book_hash query: %w", err)
	}
	tag, err := tx.Exec(ctx, q, args...)
	if err != nil {
		return false, fmt.Errorf("insert book_hash: %w", err)
	}
	return tag.RowsAffected() == 1, nil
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
		&b.LockedFields, &b.MetadataRev, &b.CreatedAt, &b.UpdatedAt,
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
	if b.LockedFields == nil {
		b.LockedFields = []string{}
	}
	return &b, nil
}

func scanBookWithProgress(row rowScanner) (model.BookDetail, error) {
	var (
		b                model.Book
		authorsJSON      []byte
		rpUserID         *uuid.UUID
		rpPct            *float64
		rpLocator        *string
		rpDevice         *string
		rpDeviceID       *string
		rpStatus         *string
		rpSpineIndex     *int
		rpCharOffset     *int
		rpTruePct        *float64
		rpChapterTitle   *string
		rpContextSnippet *string
		rpStarted        *time.Time
		rpFinished       *time.Time
		rpUpdated        *time.Time
	)
	if err := row.Scan(
		&b.ID, &b.HardcoverID, &b.HardcoverEditionID, &b.Title, &b.SortTitle,
		&authorsJSON, &b.AuthorsText, &b.SeriesName, &b.SeriesIndex, &b.Description,
		&b.Tags, &b.ISBN13, &b.PublishedYear, &b.PageCount, &b.CoverPath,
		&b.LockedFields, &b.MetadataRev, &b.CreatedAt, &b.UpdatedAt,
		&rpUserID, &rpPct, &rpLocator, &rpDevice, &rpDeviceID,
		&rpStatus, &rpSpineIndex, &rpCharOffset, &rpTruePct,
		&rpChapterTitle, &rpContextSnippet, &rpStarted, &rpFinished, &rpUpdated,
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
	if b.LockedFields == nil {
		b.LockedFields = []string{}
	}

	detail := model.BookDetail{
		Book:     b,
		Files:    []model.BookFile{},
		ShelfIDs: []uuid.UUID{},
	}
	if rpUserID != nil && rpPct != nil && rpStatus != nil && rpUpdated != nil {
		rp := &model.ReadingProgress{
			UserID:         *rpUserID,
			BookID:         b.ID,
			Percentage:     *rpPct,
			Status:         *rpStatus,
			SpineIndex:     rpSpineIndex,
			CharOffset:     rpCharOffset,
			TruePercentage: rpTruePct,
			StartedAt:      rpStarted,
			FinishedAt:     rpFinished,
			UpdatedAt:      *rpUpdated,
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
		if rpChapterTitle != nil {
			rp.ChapterTitle = *rpChapterTitle
		}
		if rpContextSnippet != nil {
			rp.ContextSnippet = *rpContextSnippet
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

func buildEPUBMetadata(
	title string,
	authors []model.Author,
	description string,
	series []model.SeriesMembership,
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
		Series:      series,
		Language:    language,
		Tags:        tags,
		CoverData:   coverData,
		CoverMIME:   coverMIME,
	}
	if len(series) > 0 {
		meta.SeriesName = series[0].Name
		meta.SeriesIndex = series[0].Position
	}
	if isbn13 != nil {
		meta.ISBN13 = *isbn13
	}
	return meta
}
