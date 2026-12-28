package kosync

import (
	"math"
	"net/http"
	"time"

	"github.com/abs3ntdev/spine/internal/auth"
)

func streakDay(at time.Time) int64 {
	const epoch = 946684800 // 2000-01-01 UTC
	return (at.Unix() - epoch) / 86400
}

// Indexed by reader day from the epoch through the viewer's today, inclusive.
type streakDays []bool

func (days streakDays) addHistory(s *counterStats) {
	for bit := range min(historyDays, len(s.History)*8) {
		day := s.AnchorDay - int64(bit)
		if day < 0 || day >= int64(len(days)) {
			continue
		}
		if s.History[bit/8]&(1<<(bit%8)) != 0 {
			days[day] = true
		}
	}
}

func (days streakDays) addDate(date string) {
	at, err := time.Parse(time.DateOnly, date)
	if err != nil {
		return
	}
	day := streakDay(at)
	if day >= 0 && day < int64(len(days)) {
		days[day] = true
	}
}

type readingStreak struct {
	Version int    `json:"v"`
	Anchor  int    `json:"anchor_day"`
	Longest uint16 `json:"streak"`
	Current int    `json:"current_streak"`
	History []byte `json:"history_b64"`
}

func (days streakDays) streak() readingStreak {
	out := readingStreak{Version: 1, Anchor: len(days) - 1, History: make([]byte, historyBytes)}
	var run, longest int
	for day, read := range days {
		if !read {
			run = 0
			continue
		}
		run++
		longest = max(longest, run)
		bit := out.Anchor - day
		if bit < historyDays {
			out.History[bit/8] |= 1 << (bit % 8)
		}
		// Today's run supersedes yesterday's. Only the visible portion counts.
		if bit <= 1 {
			out.Current = min(run, historyDays-bit)
		}
	}
	out.Longest = uint16(min(longest, math.MaxUint16))
	return out
}

func (h *Handler) companionStreak(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := auth.UserFromContext(ctx)
	tz := statsOffset(r)
	today := streakDay(tz.local(time.Now().Unix()))
	days := make(streakDays, today+1)
	devices, err := h.snapshots(
		ctx,
		user.ID,
		"",
		days,
	)
	if err != nil {
		h.companionError(w, err)
		return
	}
	for _, device := range devices {
		for date, seconds := range device.days {
			if seconds > 0 {
				days.addDate(date)
			}
		}
	}
	activity, err := h.activity(ctx, user.ID, tz)
	if err != nil {
		h.companionError(w, err)
		return
	}
	for _, date := range activity.Dates {
		days.addDate(date)
	}
	writeJSON(w, http.StatusOK, days.streak())
}
