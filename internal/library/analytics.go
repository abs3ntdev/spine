package library

import (
	"context"
	_ "embed"
	"fmt"
	"math"
	"time"

	"github.com/google/uuid"

	"github.com/abs3ntdev/spine/internal/model"
)

//go:embed analytics.sql
var activitySQL string

// GetReadingLog uses the viewer's calendar for today, syncs and finishes without a device date.
// Device activity retains its recorded local date even after travel.
func (s *Service) GetReadingLog(
	ctx context.Context, userID uuid.UUID, year int, now time.Time,
) (*model.ReadingLog, error) {
	books, err := s.finishedBooks(
		ctx,
		userID,
		year,
		now.Location().String(),
	)
	if err != nil {
		return nil, err
	}

	days, lifetime, err := s.readingDays(ctx, userID, now.Location())
	if err != nil {
		return nil, fmt.Errorf("reading activity: %w", err)
	}
	for i := range books {
		totals := lifetime[books[i].Book.ID]
		books[i].TotalSeconds = totals.Seconds
		books[i].SessionCount = totals.Sessions
	}
	analytics := summarizeDays(days, year, now)
	analytics.InProgress, err = s.readingEstimates(ctx, userID, lifetime)
	if err != nil {
		return nil, fmt.Errorf("reading estimates: %w", err)
	}
	return &model.ReadingLog{
		Year:          year,
		FinishedCount: len(books),
		TotalSeconds:  analytics.Year.Seconds,
		TotalSessions: analytics.Year.Sessions,
		Books:         books,
		Analytics:     analytics,
	}, nil
}

type calendarDay struct {
	date time.Time // civil date at UTC midnight, not an instant in the viewer's zone
	model.ReadingDay
}

func (s *Service) readingDays(
	ctx context.Context, userID uuid.UUID, zone *time.Location,
) ([]calendarDay, map[uuid.UUID]model.ReadingTotals, error) {
	rows, err := s.pool.Query(
		ctx,
		activitySQL,
		userID,
		zone.String(),
	)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	days := []calendarDay{}
	lifetime := make(map[uuid.UUID]model.ReadingTotals)
	for rows.Next() {
		var date time.Time
		var item model.ReadingActivity
		if err := rows.Scan(
			&date,
			&item.BookID,
			&item.Title,
			&item.DeviceID,
			&item.Seconds,
			&item.Sessions,
			&item.PageSeconds,
			&item.Pages,
		); err != nil {
			return nil, nil, err
		}
		if len(days) == 0 || !days[len(days)-1].date.Equal(date) {
			days = append(days, calendarDay{
				date:       date,
				ReadingDay: model.ReadingDay{Date: date.Format(time.DateOnly), Items: []model.ReadingActivity{}},
			})
		}
		day := &days[len(days)-1]
		day.Add(item.ReadingTotals)
		day.Items = append(day.Items, item)
		if item.BookID != nil {
			total := lifetime[*item.BookID]
			total.Add(item.ReadingTotals)
			lifetime[*item.BookID] = total
		}
	}
	return days, lifetime, rows.Err()
}

func summarizeDays(days []calendarDay, year int, now time.Time) model.ReadingAnalytics {
	a := model.ReadingAnalytics{
		Today:   now.Format(time.DateOnly),
		Days:    []model.ReadingDay{},
		Weeks:   make(map[string]model.ReadingTotals),
		Devices: make(map[string]model.ReadingTotals),
	}
	yesterday := now.AddDate(0, 0, -1).Format(time.DateOnly)
	var previous time.Time
	var run int
	for _, day := range days {
		if !day.date.Equal(previous.AddDate(0, 0, 1)) {
			run = 0
		}
		run++
		previous = day.date
		if day.Date == a.Today || day.Date == yesterday {
			a.Records.CurrentStreak = run
		}
		a.Records.LongestStreak = max(a.Records.LongestStreak, run)
		if day.Seconds > a.Records.BestSeconds {
			a.Records.BestDay, a.Records.BestSeconds = day.Date, day.Seconds
		}
		if day.Pages > a.Records.MostPages {
			a.Records.MostPagesDay, a.Records.MostPages = day.Date, day.Pages
		}

		daysSinceMonday := (int(day.date.Weekday()) + 6) % 7
		monday := day.date.AddDate(0, 0, -daysSinceMonday)
		if monday.Year() == year || monday.AddDate(0, 0, 6).Year() == year {
			key := monday.Format(time.DateOnly)
			total := a.Weeks[key]
			total.Add(day.ReadingTotals)
			a.Weeks[key] = total
		}
		if day.date.Year() != year {
			continue
		}
		a.Days = append(a.Days, day.ReadingDay)
		a.Year.Add(day.ReadingTotals)
		a.Months[day.date.Month()-1].Add(day.ReadingTotals)
		for _, item := range day.Items {
			total := a.Devices[item.DeviceID]
			total.Add(item.ReadingTotals)
			a.Devices[item.DeviceID] = total
		}
	}
	return a
}

func (s *Service) readingEstimates(
	ctx context.Context, userID uuid.UUID, lifetime map[uuid.UUID]model.ReadingTotals,
) ([]model.ReadingEstimate, error) {
	rows, err := s.pool.Query(ctx, `SELECT rp.book_id, b.title, rp.percentage
		FROM reading_progress rp JOIN books b ON b.id = rp.book_id
		WHERE rp.user_id = $1 AND rp.status = 'reading'
		ORDER BY rp.updated_at DESC, rp.book_id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	estimates := []model.ReadingEstimate{}
	for rows.Next() {
		var e model.ReadingEstimate
		if err := rows.Scan(&e.BookID, &e.Title, &e.Percentage); err != nil {
			return nil, err
		}
		total := lifetime[e.BookID]
		const minimumSeconds = 5 * 60
		e.Seconds, e.Source = total.Seconds, "sessions"
		if e.Seconds < minimumSeconds && total.PageSeconds > e.Seconds {
			e.Seconds, e.Source = total.PageSeconds, "page timers"
		}
		// Avoid extrapolating from a few page turns or Spine's default 5% restart.
		validPosition := e.Percentage > 0.05 && e.Percentage < 1
		if validPosition && e.Seconds >= minimumSeconds {
			remaining := math.Round(float64(e.Seconds) * (1 - e.Percentage) / e.Percentage)
			e.RemainingSeconds = new(max(1, int(remaining)))
		}
		estimates = append(estimates, e)
	}
	return estimates, rows.Err()
}
