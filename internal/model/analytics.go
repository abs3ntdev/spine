package model

import "github.com/google/uuid"

// ReadingTotals keeps the two clocks separate. Page timers can describe
// the same reading as sessions and must never be added to session seconds.
type ReadingTotals struct {
	Seconds     int `json:"seconds"`
	Sessions    int `json:"sessions"`
	PageSeconds int `json:"page_seconds"`
	Pages       int `json:"pages"`
}

func (t *ReadingTotals) Add(other ReadingTotals) {
	t.Seconds += other.Seconds
	t.Sessions += other.Sessions
	t.PageSeconds += other.PageSeconds
	t.Pages += other.Pages
}

type ReadingActivity struct {
	ReadingTotals
	DeviceID string     `json:"device_id"`
	BookID   *uuid.UUID `json:"book_id,omitempty"`
	Title    string     `json:"title"`
}

type ReadingDay struct {
	ReadingTotals
	Date  string            `json:"date"`
	Items []ReadingActivity `json:"items"`
}

type ReadingEstimate struct {
	BookID           uuid.UUID `json:"book_id"`
	Title            string    `json:"title"`
	Percentage       float64   `json:"percentage"`
	Seconds          int       `json:"seconds"`
	Source           string    `json:"source"`
	RemainingSeconds *int      `json:"remaining_seconds"`
}

type ReadingRecords struct {
	CurrentStreak int    `json:"current_streak"`
	LongestStreak int    `json:"longest_streak"`
	BestDay       string `json:"best_day"`
	BestSeconds   int    `json:"best_seconds"`
	MostPagesDay  string `json:"most_pages_day"`
	MostPages     int    `json:"most_pages"`
}

type ReadingAnalytics struct {
	Today      string                   `json:"today"`
	Year       ReadingTotals            `json:"year"`
	Months     [12]ReadingTotals        `json:"months"`
	Weeks      map[string]ReadingTotals `json:"weeks"` // Monday dates, including spillover from adjacent years.
	Days       []ReadingDay             `json:"days"`
	Devices    map[string]ReadingTotals `json:"devices"`
	Records    ReadingRecords           `json:"records"`
	InProgress []ReadingEstimate        `json:"in_progress"`
}
