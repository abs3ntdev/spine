package kosync

import (
	"cmp"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/abs3ntdev/spine/internal/auth"
)

type readingGoal struct {
	Year      int `json:"year"`
	Target    int `json:"target"`
	Completed int `json:"completed"`
}

func (h *Handler) readingGoals(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := auth.UserFromContext(ctx)
	raw := chi.URLParam(r, "year")
	year, err := strconv.Atoi(raw)
	validYear := err == nil && len(raw) == 4 && year >= 2000
	switch r.Method {
	case http.MethodPut:
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<16))
		body := map[string]any{}
		if err == nil {
			err = json.Unmarshal(data, &body)
		}
		target, ok := asStrictInt(body["target"], 1, 10000)
		if !validYear || !ok || err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"message": "Choose a year from 2000–9999 and a goal of 1–10,000 books."})
			return
		}
		_, err = h.pool.Exec(ctx, `INSERT INTO reading_goals(user_id,year,target) VALUES ($1,$2,$3)
			ON CONFLICT (user_id,year) DO UPDATE SET target=excluded.target`, user.ID, year, target)
		if err != nil {
			h.companionError(w, err)
			return
		}
	case http.MethodDelete:
		if !validYear {
			writeJSON(w, http.StatusBadRequest, map[string]string{"message": "Choose a year from 2000–9999."})
			return
		}
		_, err = h.pool.Exec(ctx, `DELETE FROM reading_goals WHERE user_id=$1 AND year=$2`, user.ID, year)
		if err != nil {
			h.companionError(w, err)
			return
		}
	}
	rows, err := h.pool.Query(ctx, `SELECT year,target FROM reading_goals WHERE user_id=$1 ORDER BY year`, user.ID)
	if err != nil {
		h.companionError(w, err)
		return
	}
	goals, err := pgx.CollectRows(rows, pgx.RowToStructByNameLax[readingGoal])
	if err != nil {
		h.companionError(w, err)
		return
	}
	tz := statsOffset(r)
	today := tz.local(time.Now().Unix())
	out := map[string]any{"year": today.Year(), "goals": goals}
	if len(goals) > 0 {
		books, err := h.histories(ctx, user.ID)
		if err != nil {
			h.companionError(w, err)
			return
		}
		counts := map[int]int{}
		finished := []activityBook{}
		for _, b := range books {
			b.timeline(tz)
			if b.Finished == nil {
				continue
			}
			day := tz.local(*b.Finished)
			if day.Format(time.DateOnly) > today.Format(time.DateOnly) {
				continue
			}
			counts[day.Year()]++
			if day.Year() == today.Year() {
				finished = append(finished, b.activityBook)
			}
		}
		for i, g := range goals {
			goals[i].Completed = counts[g.Year]
		}
		slices.SortStableFunc(finished, func(a, b activityBook) int { return cmp.Compare(*b.Finished, *a.Finished) })
		recent := []map[string]string{}
		for _, b := range finished[:min(4, len(finished))] {
			recent = append(recent, map[string]string{"document": b.Document, "title": cmp.Or(b.title, "Untitled book")})
		}
		out["recent_finished"] = recent
	}
	writeJSON(w, http.StatusOK, out)
}
