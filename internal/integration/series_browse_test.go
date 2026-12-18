//go:build integration

package integration_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/abs3ntdev/spine/internal/api"
	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/crypto"
	"github.com/abs3ntdev/spine/internal/kosync"
	"github.com/abs3ntdev/spine/internal/library"
	"github.com/abs3ntdev/spine/internal/model"
	"github.com/abs3ntdev/spine/internal/opds"
)

func TestSeriesBrowse(t *testing.T) {
	s := newStorageFixture(t)
	ctx := t.Context()
	const password = "series-reader-secret"
	a := auth.NewService(s.pool, crypto.NewBox("series-integration-test-secret-key"), s.cfg.Auth, nil)
	alice, err := a.CreateUser(ctx, auth.CreateUserParams{Username: "alice", Password: password})
	require.NoError(t, err)
	bob, err := a.CreateUser(ctx, auth.CreateUserParams{Username: "bob", Password: password})
	require.NoError(t, err)
	session, _, err := a.CreateSession(ctx, alice.ID)
	require.NoError(t, err)
	router := api.NewServer(api.ServerParams{
		Config: s.cfg, Pool: s.pool, Library: s.Service, Auth: a,
		KOSync: kosync.NewHandler(s.pool, a, nil, nil),
		OPDS:   opds.NewHandler(s.cfg, a, s.Service, nil),
	}).Router()
	get := func(t *testing.T, path string, out any) {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/"+path, nil)
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: session})
		req.Header.Set("x-auth-user", alice.Username)
		req.Header.Set("x-auth-key", auth.MD5Hex(password))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
		decodeJSON(t, rec.Body, out)
	}

	edition := 0
	add := func(t *testing.T, title string, series ...model.SeriesMembership) uuid.UUID {
		t.Helper()
		edition++
		book, err := s.ImportEPUB(ctx, library.ImportParams{SourcePath: storageEPUB(t, edition), Title: title})
		require.NoError(t, err)
		id := book.Book.ID
		_, err = s.UpdateBook(ctx, alice.ID, id, library.UpdateBookParams{Series: &series})
		require.NoError(t, err)
		return id
	}
	volume := func(name string, position float64) model.SeriesMembership {
		return model.SeriesMembership{Name: name, Position: &position}
	}
	const arc = "Twilight Arc"
	start := volume(arc, 0)
	start.HardcoverID = new(int64(849))
	prologue := add(t, "Prologue", volume("Orbit", 7), start)
	passage := add(t, "Passage", volume("Orbit", 8), volume(arc, 0.5))
	arrival := add(t, "Arrival", volume("Dawn", 1), volume(arc, 2))
	appendix := add(t, "Appendix", volume("Dawn", 2), model.SeriesMembership{Name: arc})
	later := add(t, "Later", volume("Orbit", 9))

	// Alice is done with Orbit, but can still advance Twilight Arc. For Bob
	// the same next book qualifies via both series.
	_, err = s.pool.Exec(ctx, `INSERT INTO reading_progress (user_id, book_id, status) VALUES
		($1, $3, 'finished'), ($1, $4, 'finished'), ($2, $3, 'finished')`, alice.ID, bob.ID, prologue, later)
	require.NoError(t, err)

	t.Run("list keeps primary fields and sorts by the selected membership", func(t *testing.T) {
		var list struct {
			Total int                `json:"total"`
			Books []model.BookDetail `json:"books"`
		}
		get(t, "books?series=Twilight+Arc&sort=series&limit=2", &list)
		require.Equal(t, 4, list.Total)
		require.Len(t, list.Books, 2)
		first := list.Books[0]
		require.Equal(t, prologue, first.Book.ID)
		require.Equal(t, new("Orbit"), first.Book.SeriesName)
		require.Equal(t, new(7.0), first.Book.SeriesIndex)
		require.Equal(t, []model.SeriesMembership{
			{Name: "Orbit", Position: new(7.0), Primary: true}, start,
		}, first.Book.Series)
		require.NotNil(t, first.ReadingProgress)
		require.Equal(t, model.ProgressStatusFinished, first.ReadingProgress.Status)
		require.Equal(t, passage, list.Books[1].Book.ID)
		get(t, "books?series=Twilight+Arc&sort=series&offset=2", &list)
		require.Len(t, list.Books, 2)
		require.Equal(t, arrival, list.Books[0].Book.ID)
		require.Equal(t, appendix, list.Books[1].Book.ID)

		get(t, "books?q=passage+twilight", &list)
		require.Equal(t, 1, list.Total)
		require.Len(t, list.Books, 1)
		require.Equal(t, passage, list.Books[0].Book.ID)
	})

	t.Run("independent series totals and covers", func(t *testing.T) {
		var out struct {
			Series []library.SeriesSummary `json:"series"`
		}
		get(t, "series", &out)
		require.Len(t, out.Series, 3)
		require.Equal(t, 3, out.Series[1].BookCount)
		require.Equal(t, 2, out.Series[1].FinishedCount)
		secondary := out.Series[2]
		require.Equal(t, arc, secondary.Name)
		require.Equal(t, start.HardcoverID, secondary.HardcoverID)
		require.Equal(t, 4, secondary.BookCount)
		require.Equal(t, 1, secondary.FinishedCount)
		require.Equal(t, &prologue, secondary.CoverBookID)
	})

	t.Run("KOReader substring search", func(t *testing.T) {
		var out struct {
			Total int          `json:"total"`
			Books []model.Book `json:"books"`
		}
		get(t, "koreader/books?q=wili&status=finished", &out)
		require.Equal(t, 1, out.Total)
		require.Len(t, out.Books, 1)
		require.Equal(t, prologue, out.Books[0].ID)
		require.Equal(t, new("Orbit"), out.Books[0].SeriesName)
	})

	standard := catalogReader{router: router, prefix: catalogURL + "/t/" + alice.OPDSToken}
	picco := catalogReader{router: router, prefix: standard.prefix + "/picco"}
	for variant, reader := range map[string]catalogReader{"standard": standard, "picco": picco} {
		t.Run(variant+" OPDS search and series navigation", func(t *testing.T) {
			search := reader.page(t, reader.prefix+"/search?q=twilight")
			require.Len(t, search.Entries, 4)
			nav := reader.page(t, reader.prefix+"/series")
			require.Len(t, nav.Entries, 3)
			require.Equal(t, arc, nav.Entries[2].Title)
			books := reader.page(t, catalogLink(t, nav.Entries[2].Links, "subsection").Href)
			require.Len(t, books.Entries, 4)
			require.Equal(t, "Prologue", books.Entries[0].Title)
			require.Contains(t, books.Entries[0].Summary, "Twilight Arc #0\n")
			require.NotContains(t, books.Entries[0].Summary, "Orbit")
			require.Contains(t, books.Entries[1].Summary, "Twilight Arc #0.5")
		})
	}

	t.Run("successors are unique before paging and scoped to the reader", func(t *testing.T) {
		other := catalogReader{router: router, prefix: catalogURL + "/t/" + bob.OPDSToken}
		for _, reader := range []catalogReader{standard, picco, other} {
			page := reader.page(t, reader.prefix+"/next-in-series?limit=1")
			require.Len(t, page.Entries, 1)
			require.Equal(t, "Passage", page.Entries[0].Title)
			require.Contains(t, page.Entries[0].Summary, "Twilight Arc #0.5")
			require.Empty(t, page.href("next"))
		}
		// Even an unnumbered secondary membership blocks advancement while reading.
		_, err := s.pool.Exec(ctx, `INSERT INTO reading_progress (user_id, book_id, status)
			VALUES ($1, $2, 'reading')`, alice.ID, appendix)
		require.NoError(t, err)
		require.Empty(t, standard.page(t, standard.prefix+"/next-in-series").Entries)
		require.Len(t, other.page(t, other.prefix+"/next-in-series").Entries, 1)

		// Orbit's publication order would start a new subseries at book two.
		add(t, "Sequel", volume("Orbit", 10), volume("Duet", 2))
		add(t, "Overture", volume("Orbit", 11), volume("Duet", 1))
		page := standard.page(t, standard.prefix+"/next-in-series")
		require.Len(t, page.Entries, 1)
		require.Equal(t, "Overture", page.Entries[0].Title)
	})

	t.Run("First Law World advances past an unread subseries zero", func(t *testing.T) {
		user, err := a.CreateUser(ctx, auth.CreateUserParams{Username: "carol", Password: password})
		require.NoError(t, err)
		reader := catalogReader{router: router, prefix: catalogURL + "/t/" + user.OPDSToken}
		const world = "First Law World"
		const age = "Age of Madness"
		sharp := add(t, "Sharp Ends", volume(world, 7))
		hatred := add(t, "A Little Hatred", volume(world, 8), volume(age, 1))
		trouble := add(t, "The Trouble with Peace", volume(world, 9), volume(age, 2))
		wisdom := add(t, "The Wisdom of Crowds", volume(world, 10), volume(age, 3))
		add(t, "The Great Change", volume(world, 11), volume(age, 0))

		finishAndExpect := func(id uuid.UUID, next string) {
			t.Helper()
			_, err := s.pool.Exec(ctx, `INSERT INTO reading_progress (user_id, book_id, status)
				VALUES ($1, $2, 'finished')`, user.ID, id)
			require.NoError(t, err)
			page := reader.page(t, reader.prefix+"/next-in-series")
			require.Len(t, page.Entries, 1)
			require.Equal(t, next, page.Entries[0].Title)
		}
		finishAndExpect(sharp, "A Little Hatred")
		finishAndExpect(hatred, "The Trouble with Peace")
		finishAndExpect(trouble, "The Wisdom of Crowds")
		finishAndExpect(wisdom, "The Great Change")
	})
}
