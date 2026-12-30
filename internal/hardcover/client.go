package hardcover

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/abs3ntdev/spine/internal/model"
	"github.com/maypok86/otter/v2"
	"resty.dev/v3"
)

const (
	defaultEndpoint   = "https://api.hardcover.app/v1/graphql"
	defaultTimeout    = 20 * time.Second
	bookCacheTTL      = 10 * time.Minute
	searchCacheTTL    = 3 * time.Minute
	seriesCacheTTL    = 15 * time.Minute
	maxCoverBodyBytes = 20 << 20 // 20 MiB
)

var (
	ErrMissingToken   = errors.New("hardcover API token is not configured")
	ErrBookNotFound   = errors.New("hardcover book not found")
	ErrSeriesNotFound = errors.New("hardcover series not found")
)

// SeriesBookEntry represents a canonical book in a Hardcover series.
type SeriesBookEntry struct {
	HardcoverID int64    `json:"hardcover_id"`
	Position    *float64 `json:"position,omitempty"`
	Title       string   `json:"title"`
	Authors     []string `json:"authors"`
	ReleaseYear *int     `json:"release_year,omitempty"`
	Pages       *int     `json:"pages,omitempty"`
	CoverURL    string   `json:"cover_url"`
}

// SeriesInfo represents a Hardcover series and its canonical non-compilation entries.
type SeriesInfo struct {
	ID         int64             `json:"id"`
	Name       string            `json:"name"`
	Slug       string            `json:"slug"`
	BooksCount int               `json:"books_count"`
	Books      []SeriesBookEntry `json:"books"`
}

// Client talks to the Hardcover GraphQL API with short-TTL in-memory caching.
type Client struct {
	endpoint     string
	defaultToken string
	log          *slog.Logger
	http         *resty.Client
	bookCache    *otter.Cache[int64, model.HardcoverBook]
	searchCache  *otter.Cache[string, []model.HardcoverBook]
	seriesCache  *otter.Cache[string, SeriesInfo]
}

// NewClient creates a Hardcover API client backed by resty v3 and otter v2 caches.
func NewClient(endpoint, defaultToken string, log *slog.Logger) *Client {
	ep := strings.TrimSpace(endpoint)
	if ep == "" {
		ep = defaultEndpoint
	}
	if log == nil {
		log = slog.Default()
	}

	httpClient := resty.New().
		SetTimeout(defaultTimeout).
		SetHeader("User-Agent", "spine/1.0")

	bookCache := otter.Must(&otter.Options[int64, model.HardcoverBook]{
		MaximumSize:      500,
		ExpiryCalculator: otter.ExpiryWriting[int64, model.HardcoverBook](bookCacheTTL),
	})
	searchCache := otter.Must(&otter.Options[string, []model.HardcoverBook]{
		MaximumSize:      500,
		ExpiryCalculator: otter.ExpiryWriting[string, []model.HardcoverBook](searchCacheTTL),
	})
	seriesCache := otter.Must(&otter.Options[string, SeriesInfo]{
		MaximumSize:      500,
		ExpiryCalculator: otter.ExpiryWriting[string, SeriesInfo](seriesCacheTTL),
	})

	return &Client{
		endpoint:     ep,
		defaultToken: strings.TrimSpace(defaultToken),
		log:          log.With("component", "hardcover"),
		http:         httpClient,
		bookCache:    bookCache,
		searchCache:  searchCache,
		seriesCache:  seriesCache,
	}
}

// SearchBooks queries Hardcover for books matching query using Typesense search,
// falling back to a direct title _ilike query when needed.
func (c *Client) SearchBooks(ctx context.Context, token, query string, limit int) ([]model.HardcoverBook, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}

	cacheKey := fmt.Sprintf("%s|%d", strings.ToLower(q), limit)
	if cached, ok := c.searchCache.GetIfPresent(cacheKey); ok {
		return cloneBooks(cached), nil
	}

	const searchQuery = `
query SearchBooks($query: String!, $perPage: Int!) {
  search(query: $query, query_type: "Book", per_page: $perPage, page: 1) {
    results
  }
}`

	data, searchErr := c.doGraphQL(ctx, token, searchQuery, map[string]any{
		"query":   q,
		"perPage": limit,
	})

	var books []model.HardcoverBook
	if searchErr == nil {
		parsed, err := parseSearchResponse(data)
		if err != nil {
			searchErr = err
		} else {
			books = parsed
		}
	}

	if searchErr != nil || len(books) == 0 {
		if searchErr != nil {
			c.log.Debug("hardcover search query failed; trying fallback books query", "query", q, "error", searchErr)
		}
		fallbackBooks, fbErr := c.searchBooksFallback(ctx, token, q, limit)
		if fbErr == nil && len(fallbackBooks) > 0 {
			books = fallbackBooks
		} else if searchErr != nil && fbErr != nil {
			return nil, fmt.Errorf("hardcover search failed: %w (fallback: %v)", searchErr, fbErr)
		}
	}

	if len(books) > 0 {
		c.searchCache.Set(cacheKey, cloneBooks(books))
	}
	return cloneBooks(books), nil
}

const bookSeriesFields = `
    featured_book_series_id
    book_series {
      id
      position
      featured
      series { id name slug }
    }`

func (c *Client) searchBooksFallback(ctx context.Context, token, query string, limit int) ([]model.HardcoverBook, error) {
	const fallbackQuery = `
query FallbackSearchBooks($pattern: String!, $limit: Int!) {
  books(
    where: { title: { _ilike: $pattern }, canonical_id: { _is_null: true } }
    limit: $limit
    order_by: { users_count: desc }
  ) {
    id
    slug
    title
    subtitle
    description
    release_year
    release_date
    pages
    default_ebook_edition_id
    default_physical_edition_id
    default_cover_edition_id
    cached_tags
    image { url }
    contributions {
      contribution
      author { id name }
    }
    ` + bookSeriesFields + `
    editions(limit: 5) {
      id
      title
      isbn_13
      pages
      release_date
      edition_format
      language { language }
      publisher { name }
      image { url }
    }
  }
}`

	data, err := c.doGraphQL(ctx, token, fallbackQuery, map[string]any{
		"pattern": "%" + query + "%",
		"limit":   limit,
	})
	if err != nil {
		return nil, err
	}
	return parseFallbackBooksResponse(data)
}

// GetBook fetches full book metadata, contributions, series, tags, and editions from Hardcover.
func (c *Client) GetBook(ctx context.Context, token string, bookID int64) (*model.HardcoverBook, error) {
	if bookID <= 0 {
		return nil, fmt.Errorf("invalid hardcover book id: %d", bookID)
	}

	if cached, ok := c.bookCache.GetIfPresent(bookID); ok {
		copied := cloneBook(cached)
		return &copied, nil
	}

	const getBookQuery = `
query GetBook($id: Int!) {
  books_by_pk(id: $id) {
    id
    slug
    title
    subtitle
    description
    release_year
    release_date
    pages
    default_ebook_edition_id
    default_physical_edition_id
    default_cover_edition_id
    cached_tags
    image { url }
    contributions {
      contribution
      author {
        id
        name
      }
    }
    ` + bookSeriesFields + `
    editions(order_by: { users_count: desc_nulls_last }) {
      id
      title
      isbn_13
      pages
      release_date
      edition_format
      language {
        language
      }
      publisher {
        name
      }
      image {
        url
      }
    }
  }
}`

	data, err := c.doGraphQL(ctx, token, getBookQuery, map[string]any{
		"id": bookID,
	})
	if err != nil {
		return nil, err
	}

	book, err := parseGetBookResponse(data)
	if err != nil {
		return nil, err
	}
	if book == nil {
		return nil, ErrBookNotFound
	}

	c.bookCache.Set(bookID, cloneBook(*book))
	copied := cloneBook(*book)
	return &copied, nil
}

// All series lookups use the same canonical volume selection for missing books.
const seriesDetailFields = `
    id
    name
    slug
    books_count
    book_series(
      distinct_on: position
      order_by: [{position: asc}, {book: {users_count: desc}}]
      where: {
        book: {canonical_id: {_is_null: true}, is_partial_book: {_eq: false}},
        compilation: {_eq: false}
      }
    ) {
      position
      book {
        id
        title
        release_year
        pages
        image { url }
        contributions(limit: 3) {
          author { name }
        }
      }
    }`

// GetSeriesByID looks up a series by its Hardcover series ID, not a book_series row ID.
func (c *Client) GetSeriesByID(ctx context.Context, token string, seriesID int64) (*SeriesInfo, error) {
	if seriesID <= 0 {
		return nil, fmt.Errorf("invalid hardcover series id: %d", seriesID)
	}
	cacheKey := fmt.Sprintf("id:%d", seriesID)
	if cached, ok := c.seriesCache.GetIfPresent(cacheKey); ok {
		copied := cloneSeriesInfo(cached)
		return &copied, nil
	}

	const query = `
query GetSeriesByID($id: Int!) {
  series_by_pk(id: $id) {` + seriesDetailFields + `
  }
}`
	data, err := c.doGraphQL(
		ctx,
		token,
		query,
		map[string]any{"id": seriesID},
	)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Series *rawSeriesDetail `json:"series_by_pk"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, fmt.Errorf("decode series by id response: %w", err)
	}
	if resp.Series == nil || int64(resp.Series.ID) != seriesID {
		return nil, ErrSeriesNotFound
	}
	info := mapRawSeriesDetail(resp.Series)
	c.seriesCache.Set(cacheKey, cloneSeriesInfo(info))
	return &info, nil
}

// GetSeriesByBookID resolves a Hardcover series starting from a known book ID,
// preferring the series matching preferredSeriesName when a book belongs to multiple series.
func (c *Client) GetSeriesByBookID(ctx context.Context, token string, bookID int64, preferredSeriesName string) (*SeriesInfo, error) {
	if bookID <= 0 {
		return nil, fmt.Errorf("invalid hardcover book id: %d", bookID)
	}

	pref := strings.TrimSpace(preferredSeriesName)
	cacheKey := fmt.Sprintf("book:%d:%s", bookID, strings.ToLower(pref))
	if cached, ok := c.seriesCache.GetIfPresent(cacheKey); ok {
		copied := cloneSeriesInfo(cached)
		return &copied, nil
	}

	const query = `
query GetSeriesByBookID($id: Int!) {
  books_by_pk(id: $id) {
    id
    book_series {
      series {` + seriesDetailFields + `
      }
    }
  }
}`

	data, err := c.doGraphQL(ctx, token, query, map[string]any{
		"id": bookID,
	})
	if err != nil {
		return nil, err
	}

	info, err := parseSeriesByBookIDResponse(data, pref)
	if err != nil {
		return nil, err
	}
	if info == nil {
		return nil, ErrSeriesNotFound
	}

	c.seriesCache.Set(cacheKey, cloneSeriesInfo(*info))
	copied := cloneSeriesInfo(*info)
	return &copied, nil
}

// GetSeriesByName looks up a Hardcover series by name (exact case-insensitive match first,
// falling back to substring match) and returns its canonical non-compilation books.
func (c *Client) GetSeriesByName(ctx context.Context, token, name string) (*SeriesInfo, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return nil, ErrSeriesNotFound
	}

	cacheKey := fmt.Sprintf("name:%s", strings.ToLower(trimmed))
	if cached, ok := c.seriesCache.GetIfPresent(cacheKey); ok {
		copied := cloneSeriesInfo(cached)
		return &copied, nil
	}

	info, err := c.querySeriesByPattern(ctx, token, trimmed, trimmed)
	if err != nil {
		return nil, err
	}
	if info == nil {
		info, err = c.querySeriesByPattern(ctx, token, "%"+trimmed+"%", trimmed)
		if err != nil {
			return nil, err
		}
	}
	if info == nil {
		return nil, ErrSeriesNotFound
	}

	c.seriesCache.Set(cacheKey, cloneSeriesInfo(*info))
	copied := cloneSeriesInfo(*info)
	return &copied, nil
}

func (c *Client) querySeriesByPattern(ctx context.Context, token, pattern, preferredName string) (*SeriesInfo, error) {
	const query = `
query GetSeriesByName($pattern: String!) {
  series(
    where: { name: { _ilike: $pattern } }
    order_by: { books_count: desc_nulls_last }
    limit: 5
  ) {` + seriesDetailFields + `
  }
}`

	data, err := c.doGraphQL(ctx, token, query, map[string]any{
		"pattern": pattern,
	})
	if err != nil {
		return nil, err
	}
	return parseSeriesByNameResponse(data, preferredName)
}

// GetWantToRead returns the user's Hardcover Want-to-Read shelf (status_id = 1).
func (c *Client) GetWantToRead(ctx context.Context, userToken string, limit int) ([]model.HardcoverWTRItem, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}

	const wtrQuery = `
query GetWantToRead($limit: Int!) {
  me {
    user_books(
      where: { status_id: { _eq: 1 } }
      order_by: { date_added: desc }
      limit: $limit
    ) {
      status_id
      edition_id
      date_added
      book {
        id
        slug
        title
        subtitle
        description
        release_year
        release_date
        pages
        default_ebook_edition_id
        default_physical_edition_id
        default_cover_edition_id
        cached_tags
        image { url }
        contributions {
          contribution
          author { id name }
        }
        ` + bookSeriesFields + `
        editions(limit: 5) {
          id
          title
          isbn_13
          pages
          release_date
          edition_format
          language { language }
          publisher { name }
          image { url }
        }
      }
    }
  }
}`

	data, err := c.doGraphQL(ctx, userToken, wtrQuery, map[string]any{
		"limit": limit,
	})
	if err != nil {
		return nil, err
	}
	return parseWantToReadResponse(data)
}

// UserBookState represents a user's reading status and progress for a book on Hardcover.
type UserBookState struct {
	BookID        int64
	EditionID     *int64
	StatusID      int
	ProgressPages *int
	PageCount     *int
	StartedAt     *time.Time
	FinishedAt    *time.Time
}

// GetUserReadingStates returns the user's Currently Reading (2) and Read (3) books from Hardcover.
func (c *Client) GetUserReadingStates(ctx context.Context, userToken string) ([]UserBookState, error) {
	const statesQuery = `
query GetUserReadingStates {
  me {
    user_books(where: { status_id: { _in: [2, 3] } }, limit: 500) {
      status_id
      book_id
      edition_id
      user_book_reads(order_by: { id: desc }, limit: 1) {
        progress_pages
        started_at
        finished_at
      }
      book {
        pages
      }
    }
  }
}`

	data, err := c.doGraphQL(ctx, userToken, statesQuery, nil)
	if err != nil {
		return nil, err
	}
	return parseUserReadingStatesResponse(data)
}

// PushProgress upserts the user's reading status on Hardcover and updates page progress
// in user_book_reads when pageCount is positive. finishedOn is an optional
// reader-local calendar date for an explicit finish, not an instant.
func (c *Client) PushProgress(
	ctx context.Context,
	userToken string,
	bookID int64,
	editionID *int64,
	percentage float64,
	pageCount *int,
	finishedOn *time.Time,
) error {
	if bookID <= 0 {
		return fmt.Errorf("invalid hardcover book id: %d", bookID)
	}

	statusID := statusIDForProgress(percentage)
	obj := map[string]any{
		"book_id":   bookID,
		"status_id": statusID,
	}
	if editionID != nil && *editionID > 0 {
		obj["edition_id"] = *editionID
	}

	const upsertUserBookMutation = `
mutation UpsertUserBook($object: UserBookCreateInput!) {
  insert_user_book(object: $object) {
    id
    error
    user_book {
      id
      status_id
      user_book_reads(order_by: { id: desc }, limit: 1) {
        id
      }
    }
  }
}`

	data, err := c.doGraphQL(ctx, userToken, upsertUserBookMutation, map[string]any{
		"object": obj,
	})
	if err != nil {
		return fmt.Errorf("upsert hardcover user_book: %w", err)
	}

	var upsertResp struct {
		InsertUserBook *struct {
			ID       flexInt64 `json:"id"`
			Error    string    `json:"error"`
			UserBook *struct {
				ID            flexInt64 `json:"id"`
				StatusID      int       `json:"status_id"`
				UserBookReads []struct {
					ID flexInt64 `json:"id"`
				} `json:"user_book_reads"`
			} `json:"user_book"`
		} `json:"insert_user_book"`
	}
	if err := json.Unmarshal(data, &upsertResp); err != nil {
		return fmt.Errorf("decode insert_user_book response: %w", err)
	}
	if upsertResp.InsertUserBook != nil && strings.TrimSpace(upsertResp.InsertUserBook.Error) != "" {
		return fmt.Errorf("hardcover insert_user_book error: %s", upsertResp.InsertUserBook.Error)
	}

	// Never create or update a user_book_read row for Want-to-Read (<= 2%):
	// briefly opening a book should not leave a ghost 0-page read on Hardcover.
	if statusID == StatusWantToRead {
		return nil
	}

	explicitFinish := statusID == StatusRead && finishedOn != nil
	hasPages := pageCount != nil && *pageCount > 0
	if !hasPages && !explicitFinish {
		return nil
	}

	var userBookID int64
	var existingReadID int64
	if upsertResp.InsertUserBook != nil {
		userBookID = int64(upsertResp.InsertUserBook.ID)
		if upsertResp.InsertUserBook.UserBook != nil {
			if upsertResp.InsertUserBook.UserBook.ID > 0 {
				userBookID = int64(upsertResp.InsertUserBook.UserBook.ID)
			}
			if len(upsertResp.InsertUserBook.UserBook.UserBookReads) > 0 {
				existingReadID = int64(upsertResp.InsertUserBook.UserBook.UserBookReads[0].ID)
			}
		}
	}
	if userBookID <= 0 {
		return nil
	}

	readObj := map[string]any{}
	if hasPages {
		readObj["progress_pages"] = computeProgressPages(percentage, *pageCount)
	}
	if editionID != nil && *editionID > 0 {
		readObj["edition_id"] = *editionID
	}
	today := time.Now().Format(time.DateOnly)
	if explicitFinish {
		readObj["finished_at"] = finishedOn.Format(time.DateOnly)
	} else if statusID == StatusRead {
		readObj["finished_at"] = today
	}

	if existingReadID > 0 {
		const updateReadMutation = `
mutation UpdateUserBookRead($id: Int!, $object: DatesReadInput!) {
  update_user_book_read(id: $id, object: $object) {
    id
    error
    user_book_read {
      id
    }
  }
}`
		updateData, err := c.doGraphQL(ctx, userToken, updateReadMutation, map[string]any{
			"id":     existingReadID,
			"object": readObj,
		})
		if err != nil {
			return fmt.Errorf("update hardcover user_book_read: %w", err)
		}

		var updateResp struct {
			UpdateUserBookRead *struct {
				ID           flexInt64 `json:"id"`
				Error        string    `json:"error"`
				UserBookRead *struct {
					ID flexInt64 `json:"id"`
				} `json:"user_book_read"`
			} `json:"update_user_book_read"`
		}
		if err := json.Unmarshal(updateData, &updateResp); err != nil {
			return fmt.Errorf("decode update_user_book_read response: %w", err)
		}
		if updateResp.UpdateUserBookRead != nil && strings.TrimSpace(updateResp.UpdateUserBookRead.Error) != "" {
			return fmt.Errorf("hardcover update_user_book_read error: %s", updateResp.UpdateUserBookRead.Error)
		}
		if updateResp.UpdateUserBookRead != nil && updateResp.UpdateUserBookRead.UserBookRead != nil {
			return nil
		}
		c.log.Warn("hardcover update_user_book_read returned null user_book_read; falling back to insert",
			"book_id", bookID, "user_book_id", userBookID, "read_id", existingReadID)
	}

	// The start day is unknown, and today can be after the finish.
	if !explicitFinish || readObj["finished_at"] == today {
		readObj["started_at"] = today
	}
	const insertReadMutation = `
mutation InsertUserBookRead($userBookId: Int!, $read: DatesReadInput!) {
  insert_user_book_read(user_book_id: $userBookId, user_book_read: $read) {
    id
    error
  }
}`
	insertData, err := c.doGraphQL(ctx, userToken, insertReadMutation, map[string]any{
		"userBookId": userBookID,
		"read":       readObj,
	})
	if err != nil {
		return fmt.Errorf("insert hardcover user_book_read: %w", err)
	}
	var insertResp struct {
		InsertUserBookRead *struct {
			ID    flexInt64 `json:"id"`
			Error string    `json:"error"`
		} `json:"insert_user_book_read"`
	}
	if len(insertData) > 0 {
		if err := json.Unmarshal(insertData, &insertResp); err != nil {
			return fmt.Errorf("decode insert_user_book_read response: %w", err)
		}
		if insertResp.InsertUserBookRead != nil && strings.TrimSpace(insertResp.InsertUserBookRead.Error) != "" {
			return fmt.Errorf("hardcover insert_user_book_read error: %s", insertResp.InsertUserBookRead.Error)
		}
	}
	return nil
}

// HasToken reports whether tokenOverride or the client's default token is configured.
func (c *Client) HasToken(tokenOverride string) bool {
	if c == nil {
		return false
	}
	if formatBearerToken(tokenOverride) != "" {
		return true
	}
	return formatBearerToken(c.defaultToken) != ""
}

// CheckToken verifies a Hardcover token and returns the authenticated username.
func (c *Client) CheckToken(ctx context.Context, token string) (string, error) {
	const meQuery = `query CheckToken { me { username } }`

	data, err := c.doGraphQL(ctx, token, meQuery, nil)
	if err != nil {
		return "", err
	}
	username, err := parseCheckTokenResponse(data)
	if err != nil {
		return "", err
	}
	if username == "" {
		return "", errors.New("hardcover token did not resolve to a user")
	}
	return username, nil
}

// DownloadCover fetches cover image bytes from coverURL and detects its Content-Type.
func (c *Client) DownloadCover(ctx context.Context, coverURL string) ([]byte, string, error) {
	rawURL := strings.TrimSpace(coverURL)
	if rawURL == "" {
		return nil, "", errors.New("cover URL is empty")
	}
	parsedURL, err := url.Parse(rawURL)
	if err != nil || (parsedURL.Scheme != "http" && parsedURL.Scheme != "https") {
		return nil, "", fmt.Errorf("invalid cover URL %q", rawURL)
	}

	resp, err := c.http.R().
		SetContext(ctx).
		SetResponseBodyLimit(maxCoverBodyBytes).
		Get(rawURL)
	if err != nil {
		return nil, "", fmt.Errorf("download cover: %w", err)
	}
	if resp.IsStatusFailure() {
		return nil, "", fmt.Errorf("download cover HTTP %d", resp.StatusCode())
	}

	data := resp.Bytes()
	if len(data) == 0 {
		return nil, "", errors.New("downloaded cover is empty")
	}

	mime := detectCoverMIME(data, resp.Header().Get("Content-Type"))
	return data, mime, nil
}

func (c *Client) doGraphQL(ctx context.Context, tokenOverride, query string, variables map[string]any) (json.RawMessage, error) {
	tok := strings.TrimSpace(tokenOverride)
	if tok == "" {
		tok = c.defaultToken
	}
	bearer := formatBearerToken(tok)
	if bearer == "" {
		return nil, ErrMissingToken
	}

	payload := map[string]any{
		"query": query,
	}
	if len(variables) > 0 {
		payload["variables"] = variables
	}

	var gqlResp gqlResponse
	resp, err := c.http.R().
		SetContext(ctx).
		SetHeader("Authorization", bearer).
		SetHeader("Content-Type", "application/json").
		SetBody(payload).
		SetResult(&gqlResp).
		Post(c.endpoint)
	if err != nil {
		return nil, fmt.Errorf("hardcover graphql request: %w", err)
	}
	if resp.IsStatusFailure() {
		return nil, fmt.Errorf("hardcover graphql HTTP %d: %s", resp.StatusCode(), strings.TrimSpace(resp.String()))
	}
	if len(gqlResp.Errors) > 0 {
		msgs := make([]string, 0, len(gqlResp.Errors))
		for _, ge := range gqlResp.Errors {
			if ge.Message != "" {
				msgs = append(msgs, ge.Message)
			}
		}
		return nil, fmt.Errorf("hardcover graphql error: %s", strings.Join(msgs, "; "))
	}

	return gqlResp.Data, nil
}

func detectCoverMIME(data []byte, headerCT string) string {
	detected := strings.ToLower(strings.TrimSpace(strings.Split(http.DetectContentType(data), ";")[0]))
	switch detected {
	case "image/jpeg", "image/png", "image/webp":
		return detected
	}

	hct := strings.ToLower(strings.TrimSpace(strings.Split(headerCT, ";")[0]))
	switch hct {
	case "image/jpg":
		return "image/jpeg"
	case "image/jpeg", "image/png", "image/webp":
		return hct
	}

	if strings.HasPrefix(detected, "image/") {
		return detected
	}
	return "image/jpeg"
}
