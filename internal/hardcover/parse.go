package hardcover

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/abs3ntdev/spine/internal/model"
)

const (
	StatusWantToRead       = 1
	StatusCurrentlyReading = 2
	StatusRead             = 3
)

// formatBearerToken normalizes an API token into an "Authorization: Bearer <token>" header value.
func formatBearerToken(token string) string {
	t := strings.TrimSpace(token)
	if t == "" || strings.EqualFold(t, "bearer") {
		return ""
	}
	if len(t) >= 7 && strings.EqualFold(t[:7], "bearer ") {
		t = strings.TrimSpace(t[7:])
	}
	if t == "" {
		return ""
	}
	return "Bearer " + t
}

// statusIDForProgress maps reading progress [0,1] to a Hardcover user_book status_id.
// >= 0.95 -> 3 (Read), > 0.02 -> 2 (Currently Reading), otherwise 1 (Want to Read).
func statusIDForProgress(percentage float64) int {
	switch {
	case percentage >= 0.95:
		return StatusRead
	case percentage > 0.02:
		return StatusCurrentlyReading
	default:
		return StatusWantToRead
	}
}

// computeProgressPages converts a reading percentage and page count into a clamped page number.
func computeProgressPages(percentage float64, pageCount int) int {
	if pageCount <= 0 {
		return 0
	}
	clamped := percentage
	if clamped < 0 {
		clamped = 0
	}
	if clamped > 1 {
		clamped = 1
	}
	pages := int(math.Round(clamped * float64(pageCount)))
	if pages > pageCount {
		pages = pageCount
	}
	return pages
}

// flexInt64 unmarshals either a JSON number or a quoted integer string.
type flexInt64 int64

func (f *flexInt64) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*f = 0
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		s = strings.TrimSpace(s)
		if s == "" {
			*f = 0
			return nil
		}
		v, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return err
		}
		*f = flexInt64(v)
		return nil
	}
	var num json.Number
	if err := json.Unmarshal(trimmed, &num); err != nil {
		return err
	}
	if v, err := num.Int64(); err == nil {
		*f = flexInt64(v)
		return nil
	}
	fv, err := num.Float64()
	if err != nil {
		return err
	}
	*f = flexInt64(int64(fv))
	return nil
}

// flexFloat64 unmarshals either a JSON number or a quoted float string.
type flexFloat64 float64

func (f *flexFloat64) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*f = 0
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		s = strings.TrimSpace(s)
		if s == "" {
			*f = 0
			return nil
		}
		v, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return err
		}
		*f = flexFloat64(v)
		return nil
	}
	var v float64
	if err := json.Unmarshal(trimmed, &v); err != nil {
		return err
	}
	*f = flexFloat64(v)
	return nil
}

// flexImageURL unmarshals either {"url": "..."} or a plain JSON string URL.
type flexImageURL string

func (u *flexImageURL) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*u = ""
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		*u = flexImageURL(strings.TrimSpace(s))
		return nil
	}
	var obj struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return err
	}
	*u = flexImageURL(strings.TrimSpace(obj.URL))
	return nil
}

type gqlError struct {
	Message string `json:"message"`
}

type gqlResponse struct {
	Data   json.RawMessage `json:"data"`
	Errors []gqlError      `json:"errors"`
}

type searchResponseData struct {
	Search struct {
		Results json.RawMessage `json:"results"`
	} `json:"search"`
}

type typesenseResults struct {
	Hits []struct {
		Document typesenseBookDoc `json:"document"`
	} `json:"hits"`
}

type typesenseBookDoc struct {
	ID               flexInt64         `json:"id"`
	Slug             string            `json:"slug"`
	Title            string            `json:"title"`
	Subtitle         string            `json:"subtitle"`
	AuthorNames      []string          `json:"author_names"`
	Description      string            `json:"description"`
	Image            flexImageURL      `json:"image"`
	ReleaseYear      *int              `json:"release_year"`
	ReleaseDate      string            `json:"release_date"`
	Pages            *int              `json:"pages"`
	DefaultEditionID *flexInt64        `json:"default_edition_id"`
	ISBNs            []string          `json:"isbns"`
	CachedTags       json.RawMessage   `json:"cached_tags"`
	FeaturedSeries   *rawBookSeries    `json:"featured_series"`
	Contributions    []rawContribution `json:"contributions"`
}

type rawContribution struct {
	Contribution string `json:"contribution"`
	Author       *struct {
		ID   flexInt64 `json:"id"`
		Name string    `json:"name"`
	} `json:"author"`
}

type rawBookSeries struct {
	ID       flexInt64    `json:"id"`
	Position *flexFloat64 `json:"position"`
	Featured bool         `json:"featured"`
	Series   *struct {
		ID   flexInt64 `json:"id"`
		Name string    `json:"name"`
		Slug string    `json:"slug"`
	} `json:"series"`
}

type rawEdition struct {
	ID            flexInt64 `json:"id"`
	Title         string    `json:"title"`
	ISBN13        string    `json:"isbn_13"`
	Pages         *int      `json:"pages"`
	ReleaseDate   string    `json:"release_date"`
	EditionFormat string    `json:"edition_format"`
	Language      *struct {
		Language string `json:"language"`
	} `json:"language"`
	Publisher *struct {
		Name string `json:"name"`
	} `json:"publisher"`
	Image flexImageURL `json:"image"`
}

type rawBook struct {
	ID                       flexInt64         `json:"id"`
	Slug                     string            `json:"slug"`
	Title                    string            `json:"title"`
	Subtitle                 string            `json:"subtitle"`
	Description              string            `json:"description"`
	ReleaseYear              *int              `json:"release_year"`
	ReleaseDate              string            `json:"release_date"`
	Pages                    *int              `json:"pages"`
	DefaultEditionID         *flexInt64        `json:"default_edition_id"`
	DefaultEbookEditionID    *flexInt64        `json:"default_ebook_edition_id"`
	DefaultPhysicalEditionID *flexInt64        `json:"default_physical_edition_id"`
	DefaultCoverEditionID    *flexInt64        `json:"default_cover_edition_id"`
	CachedTags               json.RawMessage   `json:"cached_tags"`
	Image                    flexImageURL      `json:"image"`
	Contributions            []rawContribution `json:"contributions"`
	FeaturedBookSeriesID     flexInt64         `json:"featured_book_series_id"`
	BookSeries               []rawBookSeries   `json:"book_series"`
	Editions                 []rawEdition      `json:"editions"`
}

type rawUserBookRead struct {
	ProgressPages *int   `json:"progress_pages"`
	StartedAt     string `json:"started_at"`
	FinishedAt    string `json:"finished_at"`
}

type rawUserBook struct {
	StatusID      int               `json:"status_id"`
	BookID        flexInt64         `json:"book_id"`
	EditionID     *flexInt64        `json:"edition_id"`
	DateAdded     string            `json:"date_added"`
	UserBookReads []rawUserBookRead `json:"user_book_reads"`
	Book          *rawBook          `json:"book"`
}

type rawMeEntry struct {
	Username  string        `json:"username"`
	UserBooks []rawUserBook `json:"user_books"`
}

func parseSearchResponse(data json.RawMessage) ([]model.HardcoverBook, error) {
	var resp searchResponseData
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, fmt.Errorf("decode search response: %w", err)
	}

	rawResults := bytes.TrimSpace(resp.Search.Results)
	if len(rawResults) == 0 || bytes.Equal(rawResults, []byte("null")) {
		return nil, nil
	}

	// Hardcover's search.results can occasionally be returned as a JSON-encoded string.
	if rawResults[0] == '"' {
		var unquoted string
		if err := json.Unmarshal(rawResults, &unquoted); err != nil {
			return nil, fmt.Errorf("unquote search results: %w", err)
		}
		rawResults = bytes.TrimSpace([]byte(unquoted))
	}

	var ts typesenseResults
	if err := json.Unmarshal(rawResults, &ts); err != nil {
		return nil, fmt.Errorf("decode typesense hits: %w", err)
	}

	books := make([]model.HardcoverBook, 0, len(ts.Hits))
	for _, hit := range ts.Hits {
		doc := hit.Document
		if doc.ID == 0 && strings.TrimSpace(doc.Title) == "" {
			continue
		}

		book := model.HardcoverBook{
			ID:          int64(doc.ID),
			Slug:        strings.TrimSpace(doc.Slug),
			Title:       strings.TrimSpace(doc.Title),
			Subtitle:    strings.TrimSpace(doc.Subtitle),
			Description: strings.TrimSpace(doc.Description),
			CoverURL:    string(doc.Image),
			Tags:        parseCachedTags(doc.CachedTags),
			ISBN13:      pickISBN13(doc.ISBNs),
		}

		if doc.Pages != nil && *doc.Pages > 0 {
			p := *doc.Pages
			book.PageCount = &p
		}
		if doc.ReleaseYear != nil && *doc.ReleaseYear > 0 {
			y := *doc.ReleaseYear
			book.PublishedYear = &y
		} else if y := parseReleaseYear(doc.ReleaseDate); y != nil {
			book.PublishedYear = y
		}
		if doc.DefaultEditionID != nil && *doc.DefaultEditionID > 0 {
			id := int64(*doc.DefaultEditionID)
			book.DefaultEditionID = &id
		}

		if len(doc.Contributions) > 0 {
			book.Authors = mapContributions(doc.Contributions)
		} else {
			for _, name := range doc.AuthorNames {
				name = strings.TrimSpace(name)
				if name != "" {
					book.Authors = append(book.Authors, model.Author{Name: name})
				}
			}
		}

		if doc.FeaturedSeries != nil {
			featured := *doc.FeaturedSeries
			featured.Featured = true
			setBookSeries(&book, []rawBookSeries{featured}, 0)
		}

		books = append(books, book)
	}

	return books, nil
}

func parseFallbackBooksResponse(data json.RawMessage) ([]model.HardcoverBook, error) {
	var resp struct {
		Books []rawBook `json:"books"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, fmt.Errorf("decode fallback books response: %w", err)
	}
	books := make([]model.HardcoverBook, 0, len(resp.Books))
	for i := range resp.Books {
		books = append(books, mapRawBook(&resp.Books[i]))
	}
	return books, nil
}

func parseGetBookResponse(data json.RawMessage) (*model.HardcoverBook, error) {
	var resp struct {
		Book *rawBook `json:"books_by_pk"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, fmt.Errorf("decode get book response: %w", err)
	}
	if resp.Book == nil {
		return nil, nil
	}
	b := mapRawBook(resp.Book)
	return &b, nil
}

func parseMeEntries(data json.RawMessage) ([]rawMeEntry, error) {
	var wrapper struct {
		Me json.RawMessage `json:"me"`
	}
	if err := json.Unmarshal(data, &wrapper); err != nil {
		return nil, fmt.Errorf("decode me response: %w", err)
	}
	raw := bytes.TrimSpace(wrapper.Me)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, nil
	}
	if raw[0] == '[' {
		var list []rawMeEntry
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, fmt.Errorf("decode me array: %w", err)
		}
		return list, nil
	}
	var single rawMeEntry
	if err := json.Unmarshal(raw, &single); err != nil {
		return nil, fmt.Errorf("decode me object: %w", err)
	}
	return []rawMeEntry{single}, nil
}

func parseWantToReadResponse(data json.RawMessage) ([]model.HardcoverWTRItem, error) {
	entries, err := parseMeEntries(data)
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, nil
	}

	ubs := entries[0].UserBooks
	items := make([]model.HardcoverWTRItem, 0, len(ubs))
	for _, ub := range ubs {
		if ub.Book == nil {
			continue
		}
		item := model.HardcoverWTRItem{
			Book:     mapRawBook(ub.Book),
			StatusID: ub.StatusID,
			AddedAt:  parseHardcoverTime(ub.DateAdded),
		}
		if ub.EditionID != nil && *ub.EditionID > 0 {
			edID := int64(*ub.EditionID)
			item.EditionID = &edID
		}
		items = append(items, item)
	}
	return items, nil
}

func parseUserReadingStatesResponse(data json.RawMessage) ([]UserBookState, error) {
	entries, err := parseMeEntries(data)
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, nil
	}

	ubs := entries[0].UserBooks
	states := make([]UserBookState, 0, len(ubs))
	for _, ub := range ubs {
		bookID := int64(ub.BookID)
		if bookID <= 0 && ub.Book != nil {
			bookID = int64(ub.Book.ID)
		}
		if bookID <= 0 {
			continue
		}
		st := UserBookState{
			BookID:   bookID,
			StatusID: ub.StatusID,
		}
		if ub.EditionID != nil && *ub.EditionID > 0 {
			edID := int64(*ub.EditionID)
			st.EditionID = &edID
		}
		if ub.Book != nil && ub.Book.Pages != nil && *ub.Book.Pages > 0 {
			p := *ub.Book.Pages
			st.PageCount = &p
		}
		if len(ub.UserBookReads) > 0 {
			latest := ub.UserBookReads[0]
			if latest.ProgressPages != nil && *latest.ProgressPages >= 0 {
				pp := *latest.ProgressPages
				st.ProgressPages = &pp
			}
			st.StartedAt = parseHardcoverTime(latest.StartedAt)
			st.FinishedAt = parseHardcoverTime(latest.FinishedAt)
		}
		states = append(states, st)
	}
	return states, nil
}

func parseCheckTokenResponse(data json.RawMessage) (string, error) {
	entries, err := parseMeEntries(data)
	if err != nil {
		return "", err
	}
	if len(entries) == 0 {
		return "", nil
	}
	return strings.TrimSpace(entries[0].Username), nil
}

func mapRawBook(rb *rawBook) model.HardcoverBook {
	book := model.HardcoverBook{
		ID:          int64(rb.ID),
		Slug:        strings.TrimSpace(rb.Slug),
		Title:       strings.TrimSpace(rb.Title),
		Subtitle:    strings.TrimSpace(rb.Subtitle),
		Description: strings.TrimSpace(rb.Description),
		Authors:     mapContributions(rb.Contributions),
		Tags:        parseCachedTags(rb.CachedTags),
		CoverURL:    string(rb.Image),
	}

	if rb.Pages != nil && *rb.Pages > 0 {
		p := *rb.Pages
		book.PageCount = &p
	}
	if rb.ReleaseYear != nil && *rb.ReleaseYear > 0 {
		y := *rb.ReleaseYear
		book.PublishedYear = &y
	} else if y := parseReleaseYear(rb.ReleaseDate); y != nil {
		book.PublishedYear = y
	}
	for _, candidate := range []*flexInt64{
		rb.DefaultEbookEditionID,
		rb.DefaultPhysicalEditionID,
		rb.DefaultCoverEditionID,
		rb.DefaultEditionID,
	} {
		if candidate != nil && *candidate > 0 {
			id := int64(*candidate)
			book.DefaultEditionID = &id
			break
		}
	}

	setBookSeries(&book, rb.BookSeries, rb.FeaturedBookSeriesID)

	if len(rb.Editions) > 0 {
		book.Editions = make([]model.HardcoverEdition, 0, len(rb.Editions))
		var defaultISBN, fallbackISBN string

		for _, re := range rb.Editions {
			ed := model.HardcoverEdition{
				ID:       int64(re.ID),
				Title:    strings.TrimSpace(re.Title),
				ISBN13:   cleanISBN13(re.ISBN13),
				Format:   strings.TrimSpace(re.EditionFormat),
				CoverURL: string(re.Image),
			}
			if re.Pages != nil && *re.Pages > 0 {
				p := *re.Pages
				ed.Pages = &p
			}
			if y := parseReleaseYear(re.ReleaseDate); y != nil {
				ed.ReleaseYear = y
			}
			if re.Language != nil {
				ed.Language = strings.TrimSpace(re.Language.Language)
			}
			if re.Publisher != nil {
				ed.Publisher = strings.TrimSpace(re.Publisher.Name)
			}

			if ed.ISBN13 != "" {
				if book.DefaultEditionID != nil && ed.ID == *book.DefaultEditionID {
					defaultISBN = ed.ISBN13
				}
				if fallbackISBN == "" {
					fallbackISBN = ed.ISBN13
				}
			}
			if book.CoverURL == "" && ed.CoverURL != "" {
				book.CoverURL = ed.CoverURL
			}
			book.Editions = append(book.Editions, ed)
		}

		if defaultISBN != "" {
			book.ISBN13 = defaultISBN
		} else {
			book.ISBN13 = fallbackISBN
		}
	}

	return book
}

func setBookSeries(book *model.HardcoverBook, rows []rawBookSeries, featuredID flexInt64) {
	series := make([]model.SeriesMembership, 0, len(rows))
	primary := -1
	var featured, featuredCount, fallback int
	for _, row := range rows {
		if row.Series == nil || strings.TrimSpace(row.Series.Name) == "" {
			continue
		}
		m := model.SeriesMembership{Name: strings.TrimSpace(row.Series.Name), Featured: row.Featured}
		if row.Series.ID > 0 {
			m.HardcoverID = new(int64(row.Series.ID))
		}
		if slug := strings.TrimSpace(row.Series.Slug); slug != "" {
			m.Identifier = "https://hardcover.app/series/" + slug
		}
		if row.Position != nil {
			m.Position = new(float64(*row.Position))
		}

		// featured_book_series_id references the membership, not the nested series.
		i := len(series)
		if featuredID > 0 && row.ID == featuredID {
			primary = i
		}
		if row.Featured {
			featured = i
			featuredCount++
		}
		if i > 0 && preferSeries(m, series[fallback]) {
			fallback = i
		}
		series = append(series, m)
	}
	book.Series = series
	if len(series) == 0 {
		return
	}
	if primary < 0 {
		primary = fallback
		if featuredCount == 1 {
			primary = featured
		}
	}
	chosen := series[primary]
	copy(series[1:primary+1], series[:primary])
	series[0] = chosen
	series[0].Primary = true
	book.SeriesName = &series[0].Name
	book.SeriesIndex = series[0].Position
}

// Prefer a numbered volume, then break ties independently of GraphQL row order.
func preferSeries(a, b model.SeriesMembership) bool {
	aPositive := a.Position != nil && *a.Position > 0
	bPositive := b.Position != nil && *b.Position > 0
	if aPositive != bPositive {
		return aPositive
	}
	if a.Name != b.Name {
		return a.Name < b.Name
	}
	if (a.HardcoverID == nil) != (b.HardcoverID == nil) {
		return a.HardcoverID != nil
	}
	if a.HardcoverID != nil && *a.HardcoverID != *b.HardcoverID {
		return *a.HardcoverID < *b.HardcoverID
	}
	if a.Identifier != b.Identifier {
		return a.Identifier < b.Identifier
	}
	if (a.Position == nil) != (b.Position == nil) {
		return a.Position != nil
	}
	if a.Position != nil && *a.Position != *b.Position {
		return *a.Position < *b.Position
	}
	return a.Featured && !b.Featured
}

func mapContributions(contribs []rawContribution) []model.Author {
	if len(contribs) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(contribs))
	authors := make([]model.Author, 0, len(contribs))
	for _, c := range contribs {
		if c.Author == nil {
			continue
		}
		name := strings.TrimSpace(c.Author.Name)
		if name == "" {
			continue
		}
		role := strings.TrimSpace(c.Contribution)
		key := strings.ToLower(name) + "|" + strings.ToLower(role)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}

		a := model.Author{
			Name: name,
			Role: role,
		}
		if c.Author.ID > 0 {
			id := int64(c.Author.ID)
			a.HardcoverID = &id
		}
		authors = append(authors, a)
	}
	return authors
}

func parseCachedTags(raw json.RawMessage) []string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}

	seen := make(map[string]struct{})
	var tags []string
	addTag := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		lower := strings.ToLower(s)
		if _, exists := seen[lower]; exists {
			return
		}
		seen[lower] = struct{}{}
		tags = append(tags, s)
	}

	// Shape 1: {"Genre": [{"tag": "Fantasy", ...}], "Mood": [...]}
	if trimmed[0] == '{' {
		var grouped map[string][]json.RawMessage
		if err := json.Unmarshal(trimmed, &grouped); err == nil {
			keys := make([]string, 0, len(grouped))
			for k := range grouped {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				for _, item := range grouped[k] {
					extractTagValue(item, addTag)
				}
			}
			return tags
		}
	}

	// Shape 2: ["Fantasy", "Sci-Fi"] or [{"tag": "Fantasy"}]
	if trimmed[0] == '[' {
		var list []json.RawMessage
		if err := json.Unmarshal(trimmed, &list); err == nil {
			for _, item := range list {
				extractTagValue(item, addTag)
			}
			return tags
		}
	}

	return nil
}

func extractTagValue(item json.RawMessage, add func(string)) {
	t := bytes.TrimSpace(item)
	if len(t) == 0 {
		return
	}
	if t[0] == '"' {
		var s string
		if err := json.Unmarshal(t, &s); err == nil {
			add(s)
		}
		return
	}
	if t[0] == '{' {
		var obj struct {
			Tag  string `json:"tag"`
			Name string `json:"name"`
		}
		if err := json.Unmarshal(t, &obj); err == nil {
			if obj.Tag != "" {
				add(obj.Tag)
			} else if obj.Name != "" {
				add(obj.Name)
			}
		}
	}
}

func pickISBN13(isbns []string) string {
	var fallback string
	for _, raw := range isbns {
		c := cleanISBN13(raw)
		if len(c) == 13 {
			if strings.HasPrefix(c, "978") || strings.HasPrefix(c, "979") {
				return c
			}
			if fallback == "" {
				fallback = c
			}
		}
	}
	return fallback
}

func cleanISBN13(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	s := b.String()
	if len(s) == 13 {
		return s
	}
	return strings.TrimSpace(raw)
}

func parseReleaseYear(dateStr string) *int {
	s := strings.TrimSpace(dateStr)
	if len(s) < 4 {
		return nil
	}
	y, err := strconv.Atoi(s[:4])
	if err != nil || y <= 0 {
		return nil
	}
	return &y
}

func parseHardcoverTime(raw string) *time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return &t
		}
	}
	return nil
}

func cloneBook(b model.HardcoverBook) model.HardcoverBook {
	out := b
	out.Series = slices.Clone(b.Series)
	for i, m := range out.Series {
		if m.HardcoverID != nil {
			out.Series[i].HardcoverID = new(*m.HardcoverID)
		}
		if m.Position != nil {
			out.Series[i].Position = new(*m.Position)
		}
	}
	if len(out.Series) > 0 {
		out.SeriesName = &out.Series[0].Name
		out.SeriesIndex = out.Series[0].Position
	}
	if b.Authors != nil {
		out.Authors = make([]model.Author, len(b.Authors))
		copy(out.Authors, b.Authors)
	}
	if b.Tags != nil {
		out.Tags = make([]string, len(b.Tags))
		copy(out.Tags, b.Tags)
	}
	if b.Editions != nil {
		out.Editions = make([]model.HardcoverEdition, len(b.Editions))
		copy(out.Editions, b.Editions)
	}
	return out
}

func cloneBooks(in []model.HardcoverBook) []model.HardcoverBook {
	if in == nil {
		return nil
	}
	out := make([]model.HardcoverBook, len(in))
	for i := range in {
		out[i] = cloneBook(in[i])
	}
	return out
}

type rawSeriesEntryBook struct {
	ID            flexInt64         `json:"id"`
	Title         string            `json:"title"`
	ReleaseYear   *int              `json:"release_year"`
	Pages         *int              `json:"pages"`
	Image         flexImageURL      `json:"image"`
	Contributions []rawContribution `json:"contributions"`
}

type rawSeriesEntry struct {
	Position *flexFloat64        `json:"position"`
	Book     *rawSeriesEntryBook `json:"book"`
}

type rawSeriesDetail struct {
	ID         flexInt64        `json:"id"`
	Name       string           `json:"name"`
	Slug       string           `json:"slug"`
	BooksCount int              `json:"books_count"`
	BookSeries []rawSeriesEntry `json:"book_series"`
}

func parseSeriesByBookIDResponse(data json.RawMessage, preferredSeriesName string) (*SeriesInfo, error) {
	var resp struct {
		Book *struct {
			ID         flexInt64 `json:"id"`
			BookSeries []struct {
				Series *rawSeriesDetail `json:"series"`
			} `json:"book_series"`
		} `json:"books_by_pk"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, fmt.Errorf("decode series by book id response: %w", err)
	}
	if resp.Book == nil || len(resp.Book.BookSeries) == 0 {
		return nil, nil
	}

	candidates := make([]*rawSeriesDetail, 0, len(resp.Book.BookSeries))
	for i := range resp.Book.BookSeries {
		if resp.Book.BookSeries[i].Series != nil {
			candidates = append(candidates, resp.Book.BookSeries[i].Series)
		}
	}
	chosen := selectBestSeries(candidates, preferredSeriesName)
	if chosen == nil {
		return nil, nil
	}
	info := mapRawSeriesDetail(chosen)
	return &info, nil
}

func parseSeriesByNameResponse(data json.RawMessage, preferredSeriesName string) (*SeriesInfo, error) {
	var resp struct {
		Series []rawSeriesDetail `json:"series"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, fmt.Errorf("decode series by name response: %w", err)
	}
	if len(resp.Series) == 0 {
		return nil, nil
	}

	candidates := make([]*rawSeriesDetail, 0, len(resp.Series))
	for i := range resp.Series {
		candidates = append(candidates, &resp.Series[i])
	}
	chosen := selectBestSeries(candidates, preferredSeriesName)
	if chosen == nil {
		return nil, nil
	}
	info := mapRawSeriesDetail(chosen)
	return &info, nil
}

func selectBestSeries(candidates []*rawSeriesDetail, preferredName string) *rawSeriesDetail {
	if len(candidates) == 0 {
		return nil
	}
	pref := strings.TrimSpace(preferredName)
	if pref != "" {
		// 1. Exact case-insensitive match with books.
		for _, c := range candidates {
			if strings.EqualFold(strings.TrimSpace(c.Name), pref) && len(c.BookSeries) > 0 {
				return c
			}
		}
		// 2. Exact case-insensitive match even if books list is empty.
		for _, c := range candidates {
			if strings.EqualFold(strings.TrimSpace(c.Name), pref) {
				return c
			}
		}
		// 3. Substring match with books.
		lowerPref := strings.ToLower(pref)
		for _, c := range candidates {
			lowerName := strings.ToLower(strings.TrimSpace(c.Name))
			if lowerName != "" && (strings.Contains(lowerName, lowerPref) || strings.Contains(lowerPref, lowerName)) && len(c.BookSeries) > 0 {
				return c
			}
		}
	}
	// 4. First candidate with non-empty books.
	for _, c := range candidates {
		if len(c.BookSeries) > 0 {
			return c
		}
	}
	return candidates[0]
}

func mapRawSeriesDetail(rs *rawSeriesDetail) SeriesInfo {
	books := make([]SeriesBookEntry, 0, len(rs.BookSeries))
	seenBookIDs := make(map[int64]struct{}, len(rs.BookSeries))

	for _, entry := range rs.BookSeries {
		if entry.Book == nil {
			continue
		}
		id := int64(entry.Book.ID)
		title := strings.TrimSpace(entry.Book.Title)
		if id <= 0 && title == "" {
			continue
		}
		if id > 0 {
			if _, dup := seenBookIDs[id]; dup {
				continue
			}
			seenBookIDs[id] = struct{}{}
		}

		authors := make([]string, 0, len(entry.Book.Contributions))
		seenAuthors := make(map[string]struct{}, len(entry.Book.Contributions))
		for _, c := range entry.Book.Contributions {
			if c.Author == nil {
				continue
			}
			name := strings.TrimSpace(c.Author.Name)
			if name == "" {
				continue
			}
			key := strings.ToLower(name)
			if _, dup := seenAuthors[key]; dup {
				continue
			}
			seenAuthors[key] = struct{}{}
			authors = append(authors, name)
		}

		item := SeriesBookEntry{
			HardcoverID: id,
			Title:       title,
			Authors:     authors,
			CoverURL:    string(entry.Book.Image),
		}
		if entry.Position != nil {
			pos := float64(*entry.Position)
			item.Position = &pos
		}
		if entry.Book.ReleaseYear != nil && *entry.Book.ReleaseYear > 0 {
			y := *entry.Book.ReleaseYear
			item.ReleaseYear = &y
		}
		if entry.Book.Pages != nil && *entry.Book.Pages > 0 {
			p := *entry.Book.Pages
			item.Pages = &p
		}

		books = append(books, item)
	}

	booksCount := rs.BooksCount
	if booksCount <= 0 {
		booksCount = len(books)
	}

	return SeriesInfo{
		ID:         int64(rs.ID),
		Name:       strings.TrimSpace(rs.Name),
		Slug:       strings.TrimSpace(rs.Slug),
		BooksCount: booksCount,
		Books:      books,
	}
}

func cloneSeriesInfo(s SeriesInfo) SeriesInfo {
	out := s
	if s.Books != nil {
		out.Books = make([]SeriesBookEntry, len(s.Books))
		for i, b := range s.Books {
			copied := b
			if b.Position != nil {
				p := *b.Position
				copied.Position = &p
			}
			if b.ReleaseYear != nil {
				y := *b.ReleaseYear
				copied.ReleaseYear = &y
			}
			if b.Pages != nil {
				pg := *b.Pages
				copied.Pages = &pg
			}
			if b.Authors != nil {
				copied.Authors = make([]string, len(b.Authors))
				copy(copied.Authors, b.Authors)
			}
			out.Books[i] = copied
		}
	}
	return out
}
