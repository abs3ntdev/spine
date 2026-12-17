//go:build integration

package integration_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/abs3ntdev/spine/internal/api"
	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/crypto"
	"github.com/abs3ntdev/spine/internal/library"
	"github.com/abs3ntdev/spine/internal/model"
)

func TestReadingAnalytics(t *testing.T) {
	ctx := t.Context()
	pool := accessPool(t)
	cfg := &config.Config{Auth: config.AuthConfig{SessionTTLHours: 1}}
	log := slog.Default()
	svc := auth.NewService(pool, crypto.NewBox("analytics-test-key"), cfg.Auth, log)
	lib := library.NewService(pool, cfg, nil, log)
	server := httptest.NewServer(api.NewServer(api.ServerParams{
		Config: cfg, Pool: pool, Auth: svc, Log: log, Library: lib,
	}).Router())
	t.Cleanup(server.Close)
	web := newCookieClient(t)
	setup := doJSON(
		t,
		web,
		http.MethodPost,
		server.URL+"/api/v1/auth/setup",
		map[string]string{"username": "reader", "display_name": "Reader", "password": "reader-password"},
		nil,
	)
	assertStatus(t, setup, 201)
	setup.Body.Close()
	user, err := svc.GetUserByUsername(ctx, "reader")
	require.NoError(t, err)
	other, err := svc.CreateUser(ctx, auth.CreateUserParams{Username: "other", Password: "other-password"})
	require.NoError(t, err)
	load := func(query string) model.ReadingLog {
		t.Helper()
		res := doReq(
			t,
			web,
			http.MethodGet,
			server.URL+"/api/v1/reading-log?"+query,
			nil,
			nil,
		)
		defer res.Body.Close()
		assertStatus(t, res, 200)
		var result model.ReadingLog
		decodeJSON(t, res.Body, &result)
		return result
	}
	empty := load("year=2025")
	require.Equal(t, []model.ReadingDay{}, empty.Analytics.Days)
	require.Equal(t, []model.ReadingEstimate{}, empty.Analytics.InProgress)
	require.Equal(t, map[string]model.ReadingTotals{}, empty.Analytics.Devices)

	seed := func(sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	finished, reading, sparse, pages := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	seed(`INSERT INTO books(id,title,sort_title) VALUES
		($1,'Done','Done'), ($2,'Open','Open'), ($3,'New','New'), ($4,'Pages','Pages')`,
		finished,
		reading,
		sparse,
		pages,
	)
	seed(`INSERT INTO reading_progress(user_id,book_id,status,percentage,finished_at,koreader_finished_at,koreader_finished_on)
		VALUES ($1,$3,'finished',1,'2024-12-31 18:30Z','2024-12-31 18:30Z','2025-01-01'),
		($1,$4,'reading',0.25,NULL,NULL,NULL), ($1,$5,'reading',0.5,NULL,NULL,NULL),
		($1,$6,'reading',0.5,NULL,NULL,NULL), ($2,$3,'reading',0.8,NULL,NULL,NULL),
		($2,$5,'finished',1,'2025-01-01',NULL,NULL)`,
		user.ID,
		other.ID,
		finished,
		reading,
		sparse,
		pages,
	)
	// 60 active seconds over two minutes, split across New Year at UTC+05:30.
	seed(`INSERT INTO reading_sessions(user_id,book_id,document_hash,device_id,session_id,
		started_at,ended_at,seconds,utc_offset_minutes) VALUES
		($1,$3,'a','ink','cross','2024-12-31 18:29Z','2024-12-31 18:31Z',60,330),
		($1,$3,'a','koreader-history',repeat('a',32)||':1:20:1735669790',
		 '2024-12-31 18:29:50Z','2024-12-31 18:30:10Z',20,330),
		($1,$4,'b','phone','read','2025-01-03 02:00Z','2025-01-03 02:10Z',600,-300),
		($1,NULL,'c','','unlinked','2025-02-01 02:00Z','2025-02-01 02:01Z',60,0),
		($2,$4,'b','other','read','2025-01-03 02:00Z','2025-01-03 02:30Z',1800,-300)`,
		user.ID,
		other.ID,
		finished,
		reading,
	)
	// Same visit via three sources, a nested visit, page-only history and
	// another reader with more time on the very same page.
	seed(`INSERT INTO koreader_page_stats(user_id,book_id,document_hash,device_id,
		page,total_pages,started_at,duration,utc_offset_minutes) VALUES
		($1,$3,'a','ink',1,20,'2024-12-31 18:29:50Z',20,330),
		($1,$3,'alias','copy',1,20,'2024-12-31 18:29:50Z',10,0),
		($1,$3,'a','ink',2,20,'2024-12-31 18:30Z',5,330),
		($1,$4,'b','phone',5,20,'2025-01-03 02:00Z',300,-300),
		($1,$5,'d','ink',3,20,'2025-01-03 08:00Z',360,0),
		($1,$5,'d','ink',4,20,'2025-01-03 08:05Z',60,0),
		($2,$3,'a','other',1,20,'2024-12-31 18:29:50Z',900,330)`,
		user.ID,
		other.ID,
		finished,
		reading,
		pages,
	)

	prev := load("year=2024")
	require.Empty(t, prev.Books)
	require.Equal(t, model.ReadingTotals{Seconds: 30, Sessions: 1, Pages: 1, PageSeconds: 10}, prev.Analytics.Year)
	got := load("year=2025")
	require.Len(t, got.Books, 1)
	require.Equal(t, "2025-01-01", got.Books[0].FinishedOn)
	require.Equal(t, 60, got.Books[0].TotalSeconds)
	require.Equal(t, 1, got.Books[0].SessionCount)
	require.Equal(t, 690, got.TotalSeconds)
	require.Equal(t, 2, got.TotalSessions)
	a := got.Analytics
	require.Len(t, a.Days, 4)
	require.Equal(t, "2025-01-01", a.Days[0].Date)
	require.Equal(t, model.ReadingTotals{Seconds: 30, Pages: 1, PageSeconds: 10}, a.Days[0].ReadingTotals)
	require.Equal(t, "2025-01-02", a.Days[1].Date)
	require.Equal(t, "Open", a.Days[1].Items[0].Title)
	require.Nil(t, a.Days[3].Items[0].BookID)
	require.Equal(t, model.ReadingTotals{Seconds: 630, Sessions: 1, Pages: 4, PageSeconds: 670}, a.Months[0])
	require.Equal(t, model.ReadingTotals{Seconds: 660, Sessions: 2, Pages: 5, PageSeconds: 680}, a.Weeks["2024-12-30"])
	require.Equal(t, map[string]model.ReadingTotals{
		"ink":   {Seconds: 30, Pages: 3, PageSeconds: 370},
		"phone": {Seconds: 600, Sessions: 1, Pages: 1, PageSeconds: 300},
		"":      {Seconds: 60, Sessions: 1},
	}, a.Devices)
	require.Equal(t, 4, a.Records.LongestStreak)
	require.Equal(t, "2025-01-02", a.Records.BestDay)
	require.Equal(t, 600, a.Records.BestSeconds)
	require.Equal(t, 2, a.Records.MostPages)
	require.Equal(t, "2025-01-03", a.Records.MostPagesDay)
	require.ElementsMatch(t, []model.ReadingEstimate{
		{BookID: reading, Title: "Open", Percentage: .25, Seconds: 600, Source: "sessions", RemainingSeconds: new(1800)},
		{BookID: sparse, Title: "New", Percentage: .5, Source: "sessions"},
		{BookID: pages, Title: "Pages", Percentage: .5, Seconds: 360, Source: "page timers", RemainingSeconds: new(360)},
	}, a.InProgress)

	// A manual change invalidates the old device date. The viewer's zone
	// now decides which year owns this finish, but not device activity.
	seed(`UPDATE reading_progress SET finished_at='2025-01-01 02:00Z' WHERE user_id=$1 AND book_id=$2`, user.ID, finished)
	local := load("year=2024&timezone=America%2FNew_York")
	require.Len(t, local.Books, 1)
	require.Equal(t, "2024-12-31", local.Books[0].FinishedOn)
	require.Equal(t, prev.Analytics.Year, local.Analytics.Year)

	for day, want := range map[string]int{"2025-01-03": 4, "2025-01-04": 4, "2025-01-05": 0} {
		now, err := time.Parse(time.DateOnly, day)
		require.NoError(t, err)
		result, err := lib.GetReadingLog(
			ctx,
			user.ID,
			2025,
			now,
		)
		require.NoError(t, err)
		require.Equal(t, want, result.Analytics.Records.CurrentStreak, day)
	}
}
