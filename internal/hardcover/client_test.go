package hardcover

import (
	"encoding/json"
	"testing"
)

func TestFormatBearerToken(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"   ", ""},
		{"abc123", "Bearer abc123"},
		{"  abc123  ", "Bearer abc123"},
		{"Bearer abc123", "Bearer abc123"},
		{"bearer abc123", "Bearer abc123"},
		{"BEARER   xyz.jwt.token ", "Bearer xyz.jwt.token"},
		{"Bearer ", ""},
	}

	for _, tc := range tests {
		if got := formatBearerToken(tc.in); got != tc.want {
			t.Errorf("formatBearerToken(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestStatusIDForProgress(t *testing.T) {
	tests := []struct {
		pct  float64
		want int
	}{
		{0.0, StatusWantToRead},
		{0.01, StatusWantToRead},
		{0.02, StatusWantToRead},
		{0.021, StatusCurrentlyReading},
		{0.50, StatusCurrentlyReading},
		{0.949, StatusCurrentlyReading},
		{0.95, StatusRead},
		{0.99, StatusRead},
		{1.0, StatusRead},
	}

	for _, tc := range tests {
		if got := statusIDForProgress(tc.pct); got != tc.want {
			t.Errorf("statusIDForProgress(%v) = %d, want %d", tc.pct, got, tc.want)
		}
	}
}

func TestComputeProgressPages(t *testing.T) {
	tests := []struct {
		pct   float64
		pages int
		want  int
	}{
		{0.0, 400, 0},
		{0.25, 400, 100},
		{0.50, 301, 151},
		{1.0, 400, 400},
		{1.2, 400, 400},
		{-0.1, 400, 0},
		{0.5, 0, 0},
	}

	for _, tc := range tests {
		if got := computeProgressPages(tc.pct, tc.pages); got != tc.want {
			t.Errorf("computeProgressPages(%v, %d) = %d, want %d", tc.pct, tc.pages, got, tc.want)
		}
	}
}

func TestParseSearchResponse(t *testing.T) {
	raw := json.RawMessage(`{
		"search": {
			"results": {
				"hits": [
					{
						"document": {
							"id": "4242",
							"slug": "dune",
							"title": "Dune",
							"subtitle": "Book One",
							"author_names": ["Frank Herbert"],
							"description": "Desert planet Arrakis.",
							"image": {"url": "https://assets.hardcover.app/dune.jpg"},
							"release_year": 1965,
							"pages": 688,
							"default_edition_id": 9901,
							"isbns": ["0441172717", "978-0-441-17271-9"],
							"featured_series": {
								"position": 1,
								"series": {"name": "Dune Chronicles"}
							},
							"cached_tags": {
								"Genre": [{"tag": "Science Fiction"}, {"tag": "Classic"}],
								"Mood": [{"tag": "Epic"}]
							}
						}
					},
					{
						"document": {
							"id": 4243,
							"title": "Dune Messiah",
							"author_names": ["Frank Herbert"],
							"image": "https://assets.hardcover.app/messiah.jpg",
							"release_date": "1969-10-15",
							"featured_series": {
								"position": "2.0",
								"series": {"name": "Dune Chronicles"}
							},
							"cached_tags": ["Science Fiction", "science fiction", "Space Opera"]
						}
					}
				]
			}
		}
	}`)

	books, err := parseSearchResponse(raw)
	if err != nil {
		t.Fatalf("parseSearchResponse failed: %v", err)
	}
	if len(books) != 2 {
		t.Fatalf("expected 2 books, got %d", len(books))
	}

	b0 := books[0]
	if b0.ID != 4242 || b0.Title != "Dune" || b0.Slug != "dune" {
		t.Errorf("unexpected book[0] identity: %+v", b0)
	}
	if len(b0.Authors) != 1 || b0.Authors[0].Name != "Frank Herbert" {
		t.Errorf("unexpected authors: %+v", b0.Authors)
	}
	if b0.CoverURL != "https://assets.hardcover.app/dune.jpg" {
		t.Errorf("unexpected cover url: %q", b0.CoverURL)
	}
	if b0.ISBN13 != "9780441172719" {
		t.Errorf("expected isbn13 9780441172719, got %q", b0.ISBN13)
	}
	if b0.PublishedYear == nil || *b0.PublishedYear != 1965 {
		t.Errorf("unexpected published year: %v", b0.PublishedYear)
	}
	if b0.PageCount == nil || *b0.PageCount != 688 {
		t.Errorf("unexpected page count: %v", b0.PageCount)
	}
	if b0.DefaultEditionID == nil || *b0.DefaultEditionID != 9901 {
		t.Errorf("unexpected default edition id: %v", b0.DefaultEditionID)
	}
	if b0.SeriesName == nil || *b0.SeriesName != "Dune Chronicles" {
		t.Errorf("unexpected series name: %v", b0.SeriesName)
	}
	if b0.SeriesIndex == nil || *b0.SeriesIndex != 1 {
		t.Errorf("unexpected series index: %v", b0.SeriesIndex)
	}
	if len(b0.Tags) != 3 {
		t.Errorf("expected 3 tags, got %v", b0.Tags)
	}

	b1 := books[1]
	if b1.ID != 4243 || b1.CoverURL != "https://assets.hardcover.app/messiah.jpg" {
		t.Errorf("unexpected book[1]: %+v", b1)
	}
	if b1.PublishedYear == nil || *b1.PublishedYear != 1969 {
		t.Errorf("expected parsed release_date year 1969, got %v", b1.PublishedYear)
	}
	if b1.SeriesIndex == nil || *b1.SeriesIndex != 2 {
		t.Errorf("expected series index 2, got %v", b1.SeriesIndex)
	}
	if len(b1.Tags) != 2 {
		t.Errorf("expected deduplicated 2 tags, got %v", b1.Tags)
	}
}

func TestParseGetBookResponse(t *testing.T) {
	raw := json.RawMessage(`{
		"books_by_pk": {
			"id": 1001,
			"slug": "the-left-hand-of-darkness",
			"title": "The Left Hand of Darkness",
			"description": "Gethen, also known as Winter.",
			"release_year": 1969,
			"pages": 304,
			"default_edition_id": 5002,
			"image": {"url": "https://assets.hardcover.app/lhod.jpg"},
			"cached_tags": {"Genre": [{"tag": "Science Fiction"}]},
			"contributions": [
				{"contribution": "Author", "author": {"id": 77, "name": "Ursula K. Le Guin"}}
			],
			"book_series": [
				{"position": 4, "series": {"name": "Hainish Cycle"}}
			],
			"editions": [
				{
					"id": 5001,
					"title": "Hardcover Edition",
					"isbn_13": "9780441007318",
					"pages": 300,
					"release_date": "1987-05-01",
					"edition_format": "Hardcover",
					"language": {"language": "English"},
					"publisher": {"name": "Ace Books"},
					"image": {"url": "https://assets.hardcover.app/ed1.jpg"}
				},
				{
					"id": 5002,
					"title": "50th Anniversary Edition",
					"isbn_13": "978-0-441-47812-5",
					"pages": 336,
					"release_date": "2019-03-05",
					"edition_format": "Ebook",
					"language": {"language": "English"},
					"publisher": {"name": "Ace"},
					"image": {"url": "https://assets.hardcover.app/ed2.jpg"}
				}
			]
		}
	}`)

	book, err := parseGetBookResponse(raw)
	if err != nil {
		t.Fatalf("parseGetBookResponse failed: %v", err)
	}
	if book == nil {
		t.Fatal("expected non-nil book")
	}
	if book.ID != 1001 || book.Title != "The Left Hand of Darkness" {
		t.Errorf("unexpected book header: %+v", book)
	}
	if len(book.Authors) != 1 || book.Authors[0].Name != "Ursula K. Le Guin" || book.Authors[0].HardcoverID == nil || *book.Authors[0].HardcoverID != 77 {
		t.Errorf("unexpected authors: %+v", book.Authors)
	}
	if book.SeriesName == nil || *book.SeriesName != "Hainish Cycle" || book.SeriesIndex == nil || *book.SeriesIndex != 4 {
		t.Errorf("unexpected series: %v %v", book.SeriesName, book.SeriesIndex)
	}
	// Should pick default edition (5002) ISBN13.
	if book.ISBN13 != "9780441478125" {
		t.Errorf("expected default edition isbn13 9780441478125, got %q", book.ISBN13)
	}
	if len(book.Editions) != 2 {
		t.Fatalf("expected 2 editions, got %d", len(book.Editions))
	}
	ed2 := book.Editions[1]
	if ed2.ID != 5002 || ed2.Format != "Ebook" || ed2.Language != "English" || ed2.Publisher != "Ace" {
		t.Errorf("unexpected edition[1]: %+v", ed2)
	}
	if ed2.ReleaseYear == nil || *ed2.ReleaseYear != 2019 {
		t.Errorf("unexpected edition[1] release year: %v", ed2.ReleaseYear)
	}
}

func TestParseWantToReadAndCheckToken(t *testing.T) {
	wtrRaw := json.RawMessage(`{
		"me": [
			{
				"username": "reader1",
				"user_books": [
					{
						"status_id": 1,
						"edition_id": 888,
						"date_added": "2026-05-01T12:30:00Z",
						"book": {
							"id": 55,
							"title": "Hyperion",
							"contributions": [{"author": {"id": 12, "name": "Dan Simmons"}}]
						}
					}
				]
			}
		]
	}`)

	items, err := parseWantToReadResponse(wtrRaw)
	if err != nil {
		t.Fatalf("parseWantToReadResponse failed: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("expected 1 WTR item, got %d", len(items))
	}
	if items[0].Book.Title != "Hyperion" || items[0].StatusID != 1 {
		t.Errorf("unexpected WTR item: %+v", items[0])
	}
	if items[0].EditionID == nil || *items[0].EditionID != 888 {
		t.Errorf("unexpected edition id: %v", items[0].EditionID)
	}
	if items[0].AddedAt == nil || items[0].AddedAt.Year() != 2026 {
		t.Errorf("unexpected added_at: %v", items[0].AddedAt)
	}

	user, err := parseCheckTokenResponse(wtrRaw)
	if err != nil {
		t.Fatalf("parseCheckTokenResponse failed: %v", err)
	}
	if user != "reader1" {
		t.Errorf("got username %q, want reader1", user)
	}

	// Also verify object shape for `me`.
	objRaw := json.RawMessage(`{"me": {"username": "solo"}}`)
	user2, err := parseCheckTokenResponse(objRaw)
	if err != nil {
		t.Fatalf("parseCheckTokenResponse object shape failed: %v", err)
	}
	if user2 != "solo" {
		t.Errorf("got username %q, want solo", user2)
	}
}

func TestParseUserReadingStatesResponse(t *testing.T) {
	raw := json.RawMessage(`{
		"me": [
			{
				"user_books": [
					{
						"status_id": 2,
						"book_id": 101,
						"edition_id": 202,
						"user_book_reads": [
							{
								"progress_pages": 150,
								"started_at": "2026-04-01",
								"finished_at": null
							}
						],
						"book": { "pages": 300 }
					},
					{
						"status_id": 3,
						"book_id": "102",
						"edition_id": null,
						"user_book_reads": [
							{
								"progress_pages": 400,
								"started_at": "2026-03-01",
								"finished_at": "2026-03-15"
							}
						],
						"book": { "pages": 400 }
					}
				]
			}
		]
	}`)

	states, err := parseUserReadingStatesResponse(raw)
	if err != nil {
		t.Fatalf("parseUserReadingStatesResponse failed: %v", err)
	}
	if len(states) != 2 {
		t.Fatalf("expected 2 states, got %d", len(states))
	}

	s0 := states[0]
	if s0.BookID != 101 || s0.StatusID != StatusCurrentlyReading {
		t.Errorf("unexpected state[0]: %+v", s0)
	}
	if s0.EditionID == nil || *s0.EditionID != 202 {
		t.Errorf("unexpected state[0] edition_id: %v", s0.EditionID)
	}
	if s0.ProgressPages == nil || *s0.ProgressPages != 150 {
		t.Errorf("unexpected state[0] progress_pages: %v", s0.ProgressPages)
	}
	if s0.PageCount == nil || *s0.PageCount != 300 {
		t.Errorf("unexpected state[0] page_count: %v", s0.PageCount)
	}
	if s0.StartedAt == nil || s0.FinishedAt != nil {
		t.Errorf("unexpected state[0] timestamps: started=%v finished=%v", s0.StartedAt, s0.FinishedAt)
	}

	s1 := states[1]
	if s1.BookID != 102 || s1.StatusID != StatusRead {
		t.Errorf("unexpected state[1]: %+v", s1)
	}
	if s1.FinishedAt == nil || s1.FinishedAt.Day() != 15 {
		t.Errorf("unexpected state[1] finished_at: %v", s1.FinishedAt)
	}
}
