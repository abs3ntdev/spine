package hardcover

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/abs3ntdev/spine/internal/model"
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
								"id": 901,
								"position": 1,
								"series": {"id": "70", "name": "Dune Chronicles", "slug": "dune-chronicles"}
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
	wantSeries := []model.SeriesMembership{{
		Name: "Dune Chronicles", Position: new(1.0), HardcoverID: new(int64(70)),
		Identifier: "https://hardcover.app/series/dune-chronicles", Featured: true, Primary: true,
	}}
	if !reflect.DeepEqual(b0.Series, wantSeries) {
		t.Errorf("unexpected featured series: %+v", b0.Series)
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
	if len(b1.Series) != 1 || b1.Series[0].HardcoverID != nil {
		t.Errorf("expected a membership without an ID, got %+v", b1.Series)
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

func TestGetBookGreatChange(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checkMembershipQuery(t, r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":{"books_by_pk":{
			"id":1118100, "featured_book_series_id":185174,
			"book_series":[
				{"id":185175,"position":0,"featured":true,
				 "series":{"id":2839,"name":"The Age of Madness","slug":"the-age-of-madness"}},
				{"id":185174,"position":11,"featured":true,
				 "series":{"id":6014,"name":"First Law World","slug":"first-law-world"}}
			]
		}}}`)
	}))
	defer srv.Close()
	client := NewClient(srv.URL, "test-token", nil)
	want := []model.SeriesMembership{
		{
			Name: "First Law World", Position: new(11.0), HardcoverID: new(int64(6014)),
			Identifier: "https://hardcover.app/series/first-law-world", Featured: true, Primary: true,
		},
		{
			Name: "The Age of Madness", Position: new(0.0), HardcoverID: new(int64(2839)),
			Identifier: "https://hardcover.app/series/the-age-of-madness", Featured: true,
		},
	}
	for range 2 {
		book, err := client.GetBook(t.Context(), "", 1118100)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(book.Series, want) {
			t.Fatalf("unexpected memberships: %+v", book.Series)
		}
		if book.SeriesName == nil || *book.SeriesName != "First Law World" {
			t.Fatalf("unexpected primary series: %v", book.SeriesName)
		}
		if book.SeriesIndex == nil || *book.SeriesIndex != 11 {
			t.Fatalf("unexpected primary index: %v", book.SeriesIndex)
		}
		// Neither the memberships nor their legacy fields may alias the cache.
		*book.SeriesName = "changed"
		*book.SeriesIndex = 99
		*book.Series[1].Position = 1
		*book.Series[0].HardcoverID = 1
		book.Series[0].Primary = false
	}
}

func checkMembershipQuery(t *testing.T, r *http.Request) {
	t.Helper()
	var body struct{ Query string }
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		t.Error(err)
		return
	}
	query := strings.Join(strings.Fields(body.Query), " ")
	for _, field := range []string{
		"featured_book_series_id",
		"book_series { id position featured series { id name slug }",
	} {
		if !strings.Contains(query, field) {
			t.Errorf("missing %q in query: %s", field, query)
		}
	}
}

func TestSearchBooksFallbackMemberships(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if calls.Add(1) == 1 {
			_, _ = io.WriteString(w, `{"data":{"search":{"results":{"hits":[]}}}}`)
			return
		}
		checkMembershipQuery(t, r)
		_, _ = io.WriteString(w, `{"data":{"books":[
			{"id":1,"featured_book_series_id":"42","book_series":[
				{"id":12,"featured":true,"position":3,"series":{"id":42,"name":"Wrong"}},
				{"id":42,"position":"0","series":{"id":15,"name":"Zero"}}
			]},
			{"id":2,"featured_book_series_id":999,"book_series":[
				{"position":1,"series":{"name":"Other"}},
				{"featured":true,"position":null,"series":{"name":"Unknown"}}
			]},
			{"id":3,"book_series":[
				{"featured":true,"position":null,"series":{"name":"Anthology"}},
				{"featured":true,"position":0,"series":{"name":"Collection"}},
				{"position":"2.5","series":{"name":"Fractional"}}
			]}
		]}}`)
	}))
	defer srv.Close()
	client := NewClient(srv.URL, "test-token", nil)
	books, err := client.SearchBooks(
		t.Context(),
		"",
		"series",
		10,
	)
	if err != nil || len(books) != 3 {
		t.Fatalf("fallback search: got %d books, err %v", len(books), err)
	}
	want := []model.SeriesMembership{
		{Name: "Zero", Position: new(0.0), HardcoverID: new(int64(15)), Primary: true},
		{Name: "Unknown", Featured: true, Primary: true},
		{Name: "Fractional", Position: new(2.5), Primary: true},
	}
	for i, primary := range want {
		book := books[i]
		if len(book.Series) == 0 || !reflect.DeepEqual(book.Series[0], primary) {
			t.Errorf("book %d: wrong primary in %+v", book.ID, book.Series)
		}
		if !reflect.DeepEqual(book.SeriesName, &primary.Name) || !reflect.DeepEqual(book.SeriesIndex, primary.Position) {
			t.Errorf("book %d: inconsistent legacy series fields", book.ID)
		}
	}
}

func TestSeriesFallbackIndependentOfRowOrder(t *testing.T) {
	const a = `{"position":2,"series":{"name":"Cycle","slug":"second-cycle"}}`
	const b = `{"position":1,"series":{"name":"Cycle","slug":"first-cycle"}}`
	books, err := parseFallbackBooksResponse(json.RawMessage(`{"books":[
		{"book_series":[` + a + `,` + b + `]},
		{"book_series":[` + b + `,` + a + `]}
	]}`))
	if err != nil || len(books) != 2 {
		t.Fatalf("got %d books, err %v", len(books), err)
	}
	if len(books[0].Series) != 2 || !reflect.DeepEqual(books[0].Series, books[1].Series) {
		t.Fatalf("row order changed the primary: %+v vs %+v", books[0].Series, books[1].Series)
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

func TestPushProgress_WantToReadSkipsUserBookRead(t *testing.T) {
	var (
		mu      sync.Mutex
		queries []string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode graphql request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		queries = append(queries, body.Query)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(body.Query, "insert_user_book(") {
			obj, _ := body.Variables["object"].(map[string]any)
			if gotStatus, _ := obj["status_id"].(float64); int(gotStatus) != StatusWantToRead {
				t.Errorf("expected status_id %d for 1%% progress, got %v", StatusWantToRead, obj["status_id"])
			}
			_, _ = w.Write([]byte(`{"data":{"insert_user_book":{"id":900,"error":"","user_book":{"id":900,"status_id":1,"user_book_reads":[{"id":55}]}}}}`))
			return
		}
		t.Errorf("unexpected mutation called for Want-to-Read progress: %s", body.Query)
		_, _ = w.Write([]byte(`{"data":{}}`))
	}))
	defer srv.Close()

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := NewClient(srv.URL, "test-token", log)

	pages := 320
	if err := client.PushProgress(context.Background(), "user-token", 1234, nil, 0.01, &pages, nil); err != nil {
		t.Fatalf("PushProgress(0.01) failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(queries) != 1 {
		t.Fatalf("expected exactly 1 GraphQL call (insert_user_book only), got %d: %v", len(queries), queries)
	}
	for _, q := range queries {
		if strings.Contains(q, "insert_user_book_read") || strings.Contains(q, "update_user_book_read") {
			t.Fatalf("Want-to-Read progress must not call insert_user_book_read or update_user_book_read, got: %s", q)
		}
	}
}

func TestPushProgress_UpdateNullUserBookReadFallsBackToInsert(t *testing.T) {
	type recordedReq struct {
		Query     string
		Variables map[string]any
	}

	var (
		mu       sync.Mutex
		recorded []recordedReq
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode graphql request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		recorded = append(recorded, recordedReq{Query: body.Query, Variables: body.Variables})
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(body.Query, "insert_user_book("):
			_, _ = w.Write([]byte(`{"data":{"insert_user_book":{"id":901,"error":"","user_book":{"id":901,"status_id":2,"user_book_reads":[{"id":77}]}}}}`))
		case strings.Contains(body.Query, "update_user_book_read("):
			if !strings.Contains(body.Query, "user_book_read") {
				t.Errorf("update_user_book_read mutation must select user_book_read { id }: %s", body.Query)
			}
			// Simulate concurrently deleted read row returning null user_book_read.
			_, _ = w.Write([]byte(`{"data":{"update_user_book_read":{"id":null,"error":null,"user_book_read":null}}}`))
		case strings.Contains(body.Query, "insert_user_book_read("):
			_, _ = w.Write([]byte(`{"data":{"insert_user_book_read":{"id":88,"error":null}}}`))
		default:
			t.Errorf("unexpected GraphQL query: %s", body.Query)
			_, _ = w.Write([]byte(`{"data":{}}`))
		}
	}))
	defer srv.Close()

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := NewClient(srv.URL, "test-token", log)

	push := func(pct float64, pages *int, finishedOn *time.Time) []recordedReq {
		t.Helper()
		if err := client.PushProgress(t.Context(), "user-token", 1235, nil, pct, pages, finishedOn); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		defer mu.Unlock()
		got := recorded
		recorded = []recordedReq{}
		if len(got) != 3 {
			t.Fatalf("expected upsert, update, fallback insert; got %d calls", len(got))
		}
		return got
	}

	pages := 300
	expectedToday := time.Now().Format(time.DateOnly)
	reqs := push(0.50, &pages, nil)
	if !strings.Contains(reqs[0].Query, "insert_user_book(") {
		t.Errorf("req[0] expected insert_user_book, got: %s", reqs[0].Query)
	}
	if !strings.Contains(reqs[1].Query, "update_user_book_read(") {
		t.Errorf("req[1] expected update_user_book_read, got: %s", reqs[1].Query)
	}
	if !strings.Contains(reqs[2].Query, "insert_user_book_read(") {
		t.Errorf("req[2] expected fallback insert_user_book_read, got: %s", reqs[2].Query)
	}
	readInput, ok := reqs[2].Variables["read"].(map[string]any)
	if !ok {
		t.Fatalf("expected read variable map on fallback insert, got %#v", reqs[2].Variables)
	}
	if gotPages, _ := readInput["progress_pages"].(float64); int(gotPages) != 150 {
		t.Errorf("expected progress_pages 150 on fallback insert, got %v", readInput["progress_pages"])
	}
	if gotStarted, _ := readInput["started_at"].(string); gotStarted != expectedToday {
		t.Errorf("expected local started_at %q on fallback insert, got %q", expectedToday, gotStarted)
	}

	// A date is still known even if the edition has no page count.
	day := time.Date(2025, 1, 2, 0, 0, 0, 0, time.FixedZone("", 14*3600))
	backfill := push(1, nil, &day)
	for i, key := range []string{"object", "read"} {
		input, _ := backfill[i+1].Variables[key].(map[string]any)
		if len(input) != 1 || input["finished_at"] != "2025-01-02" {
			t.Errorf("%s: expected only the reader's finish day, got %v", key, input)
		}
	}
}

func TestPushProgress_UpdateExistingReadSucceedsWithoutFallback(t *testing.T) {
	var (
		mu      sync.Mutex
		queries []string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Query string `json:"query"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode graphql request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		queries = append(queries, body.Query)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(body.Query, "insert_user_book("):
			_, _ = w.Write([]byte(`{"data":{"insert_user_book":{"id":902,"error":"","user_book":{"id":902,"status_id":2,"user_book_reads":[{"id":78}]}}}}`))
		case strings.Contains(body.Query, "update_user_book_read("):
			_, _ = w.Write([]byte(`{"data":{"update_user_book_read":{"id":78,"error":null,"user_book_read":{"id":78}}}}`))
		default:
			t.Errorf("unexpected GraphQL query: %s", body.Query)
			_, _ = w.Write([]byte(`{"data":{}}`))
		}
	}))
	defer srv.Close()

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := NewClient(srv.URL, "test-token", log)

	pages := 200
	if err := client.PushProgress(context.Background(), "user-token", 1236, nil, 0.40, &pages, nil); err != nil {
		t.Fatalf("PushProgress(0.40) failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(queries) != 2 {
		t.Fatalf("expected exactly 2 GraphQL calls (insert_user_book + update_user_book_read), got %d", len(queries))
	}
}

func checkVolumeFilters(t *testing.T, query string) {
	t.Helper()
	for _, want := range []string{
		"distinct_on: position",
		"order_by: [{position: asc}, {book: {users_count: desc}}]",
		"canonical_id: {_is_null: true}",
		"is_partial_book: {_eq: false}",
		"compilation: {_eq: false}",
	} {
		if !strings.Contains(query, want) {
			t.Errorf("query missing expected Hardcover filter %q: %s", want, query)
		}
	}
}

func TestGetSeriesByID(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		var body struct {
			Query     string
			Variables struct{ ID int64 }
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if !strings.Contains(body.Query, "series_by_pk(id: $id)") {
			t.Errorf("expected exact series lookup: %s", body.Query)
		}
		checkVolumeFilters(t, body.Query)
		w.Header().Set("Content-Type", "application/json")
		switch body.Variables.ID {
		case 2839:
			_, _ = io.WriteString(w, `{"data":{"series_by_pk":{
				"id":2839,"name":"The Age of Madness","book_series":[
					{"position":0,"book":{"id":1118100,"title":"Great Change"}},
					{"position":null,"book":{"id":555,"title":"Unnumbered"}}
				]
			}}}`)
		case 9999:
			_, _ = io.WriteString(w, `{"data":{"series_by_pk":null}}`)
		default:
			t.Errorf("unexpected lookup for series %d", body.Variables.ID)
		}
	}))
	defer srv.Close()
	client := NewClient(srv.URL, "test-token", nil)
	for range 2 {
		info, err := client.GetSeriesByID(t.Context(), "", 2839)
		if err != nil {
			t.Fatal(err)
		}
		if info.ID != 2839 || len(info.Books) != 2 {
			t.Fatalf("unexpected series: %+v", info)
		}
		if info.Books[0].HardcoverID != 1118100 || info.Books[1].Position != nil {
			t.Fatalf("unexpected volumes: %+v", info.Books)
		}
		if p := info.Books[0].Position; p == nil || *p != 0 {
			t.Fatalf("expected volume zero, got %v", p)
		}
		*info.Books[0].Position = 99
	}
	if hits.Load() != 1 {
		t.Fatal("expected repeated ID lookup to use the cache")
	}
	if _, err := client.GetSeriesByID(t.Context(), "", 9999); !errors.Is(err, ErrSeriesNotFound) {
		t.Fatalf("expected ErrSeriesNotFound, got %v", err)
	}
}

func TestGetSeriesByBookID(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		var body struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode graphql request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		checkVolumeFilters(t, body.Query)

		w.Header().Set("Content-Type", "application/json")
		idVal, _ := body.Variables["id"].(float64)
		if int64(idVal) == 9999 {
			_, _ = w.Write([]byte(`{"data":{"books_by_pk":null}}`))
			return
		}
		_, _ = w.Write([]byte(`{
			"data": {
				"books_by_pk": {
					"id": 101,
					"book_series": [
						{
							"series": {
								"id": 500,
								"name": "The First Law",
								"slug": "the-first-law",
								"books_count": 3,
								"book_series": [
									{
										"position": 1,
										"book": {
											"id": 101,
											"title": "The Blade Itself",
											"release_year": 2006,
											"pages": 515,
											"image": {"url": "https://assets.hardcover.app/blade.jpg"},
											"contributions": [
												{"author": {"name": "Joe Abercrombie"}},
												{"author": {"name": "Joe Abercrombie"}}
											]
										}
									}
								]
							}
						},
						{
							"series": {
								"id": 501,
								"name": "First Law World",
								"slug": "first-law-world",
								"books_count": 10,
								"book_series": [
									{
										"position": 1,
										"book": {
											"id": 101,
											"title": "The Blade Itself",
											"release_year": 2006,
											"pages": 515,
											"image": {"url": "https://assets.hardcover.app/blade.jpg"},
											"contributions": [{"author": {"name": "Joe Abercrombie"}}]
										}
									},
									{
										"position": 6,
										"book": {
											"id": 106,
											"title": "Red Country",
											"release_year": 2012,
											"pages": 468,
											"image": {"url": "https://assets.hardcover.app/red-country.jpg"},
											"contributions": [{"author": {"name": "Joe Abercrombie"}}]
										}
									}
								]
							}
						}
					]
				}
			}
		}`))
	}))
	defer srv.Close()

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := NewClient(srv.URL, "test-token", log)

	info, err := client.GetSeriesByBookID(context.Background(), "", 101, "first law world")
	if err != nil {
		t.Fatalf("GetSeriesByBookID failed: %v", err)
	}
	if info.ID != 501 || info.Name != "First Law World" || info.Slug != "first-law-world" || info.BooksCount != 10 {
		t.Fatalf("unexpected series header: %+v", info)
	}
	if len(info.Books) != 2 {
		t.Fatalf("expected 2 books in series, got %d", len(info.Books))
	}
	if info.Books[1].HardcoverID != 106 || info.Books[1].Title != "Red Country" {
		t.Errorf("unexpected book[1]: %+v", info.Books[1])
	}
	if info.Books[1].Position == nil || *info.Books[1].Position != 6 {
		t.Errorf("expected position 6, got %v", info.Books[1].Position)
	}
	if info.Books[1].ReleaseYear == nil || *info.Books[1].ReleaseYear != 2012 {
		t.Errorf("expected release_year 2012, got %v", info.Books[1].ReleaseYear)
	}
	if info.Books[1].Pages == nil || *info.Books[1].Pages != 468 {
		t.Errorf("expected pages 468, got %v", info.Books[1].Pages)
	}
	if info.Books[1].CoverURL != "https://assets.hardcover.app/red-country.jpg" {
		t.Errorf("unexpected cover_url: %q", info.Books[1].CoverURL)
	}
	if len(info.Books[1].Authors) != 1 || info.Books[1].Authors[0] != "Joe Abercrombie" {
		t.Errorf("unexpected authors: %+v", info.Books[1].Authors)
	}

	// Mutating returned slice must not corrupt cached copy, and second call must hit cache.
	info.Books[0].Title = "Mutated"
	cachedInfo, err := client.GetSeriesByBookID(context.Background(), "", 101, "First Law World")
	if err != nil {
		t.Fatalf("second GetSeriesByBookID failed: %v", err)
	}
	if cachedInfo.Books[0].Title != "The Blade Itself" {
		t.Fatalf("cache was mutated: got %q", cachedInfo.Books[0].Title)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("expected 1 upstream GraphQL call due to cache, got %d", got)
	}

	// Unknown book returns ErrSeriesNotFound.
	if _, err := client.GetSeriesByBookID(context.Background(), "", 9999, ""); !errors.Is(err, ErrSeriesNotFound) {
		t.Fatalf("expected ErrSeriesNotFound for missing book, got %v", err)
	}
}

func TestGetSeriesByName(t *testing.T) {
	var (
		mu       sync.Mutex
		patterns []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode graphql request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		pattern, _ := body.Variables["pattern"].(string)
		mu.Lock()
		patterns = append(patterns, pattern)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch pattern {
		case "Stormlight":
			// Simulate exact lookup returning empty so fallback "%Stormlight%" runs.
			_, _ = w.Write([]byte(`{"data":{"series":[]}}`))
		case "%Stormlight%":
			_, _ = w.Write([]byte(`{
				"data": {
					"series": [
						{
							"id": 777,
							"name": "The Stormlight Archive",
							"slug": "the-stormlight-archive",
							"books_count": 5,
							"book_series": [
								{
									"position": 1,
									"book": {
										"id": 201,
										"title": "The Way of Kings",
										"release_year": 2010,
										"pages": 1007,
										"image": {"url": "https://assets.hardcover.app/wok.jpg"},
										"contributions": [{"author": {"name": "Brandon Sanderson"}}]
									}
								},
								{
									"position": 2.5,
									"book": {
										"id": 202,
										"title": "Edgedancer",
										"release_year": 2016,
										"pages": 272,
										"image": {"url": "https://assets.hardcover.app/edgedancer.jpg"},
										"contributions": [{"author": {"name": "Brandon Sanderson"}}]
									}
								}
							]
						}
					]
				}
			}`))
		default:
			_, _ = w.Write([]byte(`{"data":{"series":[]}}`))
		}
	}))
	defer srv.Close()

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := NewClient(srv.URL, "test-token", log)

	info, err := client.GetSeriesByName(context.Background(), "", "Stormlight")
	if err != nil {
		t.Fatalf("GetSeriesByName failed: %v", err)
	}
	if info.ID != 777 || info.Name != "The Stormlight Archive" || len(info.Books) != 2 {
		t.Fatalf("unexpected series info: %+v", info)
	}
	if info.Books[1].Position == nil || *info.Books[1].Position != 2.5 {
		t.Errorf("expected fractional position 2.5, got %v", info.Books[1].Position)
	}

	// Second call with different case hits cache without extra GraphQL requests.
	if _, err := client.GetSeriesByName(context.Background(), "", "stormlight"); err != nil {
		t.Fatalf("cached GetSeriesByName failed: %v", err)
	}

	mu.Lock()
	gotPatterns := append([]string(nil), patterns...)
	mu.Unlock()
	if len(gotPatterns) != 2 || gotPatterns[0] != "Stormlight" || gotPatterns[1] != "%Stormlight%" {
		t.Fatalf("unexpected query patterns: %+v", gotPatterns)
	}

	// Non-existent series returns ErrSeriesNotFound.
	if _, err := client.GetSeriesByName(context.Background(), "", "No Such Series"); !errors.Is(err, ErrSeriesNotFound) {
		t.Fatalf("expected ErrSeriesNotFound, got %v", err)
	}
}
