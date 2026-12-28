package kosync

import (
	"context"
	"maps"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/abs3ntdev/spine/internal/auth"
)

func (h *Handler) mountCompanionStats(r chi.Router) {
	r.Get("/stats/summary", h.companionSummary)
	r.Get("/stats/streak", h.companionStreak)
	r.Get("/stats/activity", h.companionActivity)
	r.Get("/stats/books/{document}", h.companionBookStats)
	r.Get("/stats/sessions/export", h.exportSessions)
	r.Get("/account/reading-goals", h.readingGoals)
	r.Put("/account/reading-goals/{year}", h.readingGoals)
	r.Delete("/account/reading-goals/{year}", h.readingGoals)
}

type statsDevice struct {
	ID      string `json:"device_id"`
	Name    string `json:"device"`
	Updated int64  `json:"updated_at"`
}

type statsKey struct {
	device, document string
}

type statsDay struct {
	Date    string  `json:"date"`
	Seconds int64   `json:"seconds"`
	Minutes float64 `json:"minutes,omitempty"`
}

type statsDays map[string]int64

func (d statsDays) sorted(minutes bool) []statsDay {
	out := make([]statsDay, 0, len(d))
	for _, date := range slices.Sorted(maps.Keys(d)) {
		day := statsDay{Date: date, Seconds: d[date]}
		if minutes {
			day.Minutes = float64(day.Seconds) / 60
		}
		out = append(out, day)
	}
	return out
}

type statsTotals struct {
	Sessions int64    `json:"sessions"`
	Seconds  int64    `json:"seconds"`
	Pages    int64    `json:"pages"`
	TOD      [4]int64 `json:"tod"`
	DOW      [7]int64 `json:"dow"`
}

type statsAggregate struct {
	statsTotals
	days        statsDays
	latest      counterStats
	updated     int64
	completed   int64
	first, last int64
	paceWeight  int64
	paceSum     float64
}

func (a *statsAggregate) add(s counterStats) {
	a.Sessions += s.Sessions
	a.Seconds += s.Seconds
	a.Pages += s.Pages
	a.completed += s.Completed
	for i, v := range s.TOD {
		a.TOD[i] += v
	}
	for i, v := range s.DOW {
		a.DOW[i] += v
	}
	if s.StartDate > 0 && (a.first == 0 || s.StartDate < a.first) {
		a.first = s.StartDate
	}
	a.last = max(a.last, s.FinishedDate)
	a.paceWeight += s.PaceN
	a.paceSum += float64(s.AvgFwd) * float64(s.PaceN)
}

// Split once at the firmware's six-hour boundaries. Rounding cumulative
// active time also conserves seconds across local midnight and idle gaps.
func (a *statsAggregate) measure(start, end, seconds, offset int64) {
	start += offset * 60
	end += offset * 60
	end = max(end, start+seconds)
	a.Sessions++
	a.Seconds += seconds
	var allocated int64
	for at := start; at < end; {
		local := time.Unix(at, 0).UTC()
		next := min(end, local.Truncate(6*time.Hour).Add(6*time.Hour).Unix())
		cumulative := int64(math.Round(float64(seconds) * float64(next-start) / float64(end-start)))
		part := cumulative - allocated
		if part > 0 {
			a.days[local.Format(time.DateOnly)] += part
			a.TOD[(local.Hour()/6+3)%4] += part
			a.DOW[(int(local.Weekday())+6)%7] += part
		}
		at, allocated = next, cumulative
	}
}

// The empty hash is the global counter scope. Book queries include every
// hash of the same catalog entry, even for uploads predating the link.
const statsScope = `WITH scope AS (
	SELECT lower($2::text) AS hash UNION
	SELECT lower(kosync_hash) FROM book_hashes WHERE book_id IN
		(SELECT book_id FROM book_hashes WHERE lower(kosync_hash)=lower($2))
) `

type deviceStats map[statsKey]*statsAggregate

func (d deviceStats) get(k statsKey) *statsAggregate {
	if d[k] == nil {
		d[k] = &statsAggregate{days: statsDays{}}
	}
	return d[k]
}

func (h *Handler) snapshots(
	ctx context.Context,
	user uuid.UUID,
	document string,
	calendar streakDays,
) (deviceStats, error) {
	rows, err := h.pool.Query(
		ctx,
		statsScope+`SELECT device_id, document_hash, stats, updated_at
		FROM stats_counter_snapshots WHERE user_id=$1 AND lower(document_hash) IN (SELECT hash FROM scope)
		ORDER BY updated_at, counter_id`,
		user,
		document,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := deviceStats{}
	for rows.Next() {
		var k statsKey
		var s counterStats
		var updated time.Time
		if err := rows.Scan(&k.device, &k.document, &s, &updated); err != nil {
			return nil, err
		}
		a := out.get(k)
		a.add(s)
		if document == "" {
			if s.AnchorDay == 0 {
				s.History = nil
			}
			// A later counter on the same device can push older runs out
			// of the merged summary window. Keep them for the record.
			if calendar != nil {
				calendar.addHistory(&s)
			}
			s.mergeHistory(a.latest)
			s.Streak = max(s.Streak, a.latest.Streak)
		}
		a.latest, a.updated = s, updated.Unix()
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = h.pool.Query(
		ctx,
		statsScope+`SELECT device_id, document_hash, to_char(date,'YYYY-MM-DD'), seconds
		FROM stats_counter_daily_totals WHERE user_id=$1 AND lower(document_hash) IN (SELECT hash FROM scope)`,
		user,
		document,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var k statsKey
		var date string
		var seconds int64
		if err := rows.Scan(&k.device, &k.document, &date, &seconds); err != nil {
			return nil, err
		}
		out.get(k).days[date] = seconds
	}
	return out, rows.Err()
}

func (h *Handler) measurements(ctx context.Context, user uuid.UUID, document string) (deviceStats, error) {
	rows, err := h.pool.Query(
		ctx,
		statsScope+`, names AS (
			SELECT DISTINCT ON (device_id) device_id, device FROM (
				SELECT device_id, device, updated_at FROM reading_progress WHERE user_id=$1
				UNION ALL SELECT device_id, device, updated_at FROM unlinked_kosync_progress WHERE user_id=$1
			) p WHERE device<>'' AND $2='' ORDER BY device_id, updated_at DESC, device
		)
		SELECT device_id, coalesce(device,''), started_at, ended_at, seconds, utc_offset_minutes, created_at
		FROM reading_sessions LEFT JOIN names USING(device_id)
		WHERE user_id=$1 AND seconds>0 AND ($2='' OR lower(document_hash) IN (SELECT hash FROM scope))`,
		user,
		document,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := deviceStats{}
	for rows.Next() {
		var k statsKey
		var name string
		var start, end, created time.Time
		var seconds, offset int64
		if err := rows.Scan(&k.device, &name, &start, &end, &seconds, &offset, &created); err != nil {
			return nil, err
		}
		if document != "" {
			k.device = ""
		} // Book totals reconcile across all devices.
		a := out.get(k)
		a.latest.Device = name
		a.updated = max(a.updated, created.Unix())
		a.measure(start.Unix(), end.Unix(), seconds, offset)
	}
	return out, rows.Err()
}

// No imported BookOrbit sessions exist in Spine, hence no exclusions.
type statsExclusions struct {
	Sessions int     `json:"excluded_sessions"`
	Seconds  int     `json:"excluded_seconds"`
	Reason   *string `json:"reason"`
}

func (h *Handler) companionSummary(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := auth.UserFromContext(ctx)
	devices, err := h.snapshots(
		ctx,
		user.ID,
		"",
		nil,
	)
	if err != nil {
		h.companionError(w, err)
		return
	}
	measured, err := h.measurements(ctx, user.ID, "")
	if err != nil {
		h.companionError(w, err)
		return
	}
	for k, m := range measured {
		a := devices.get(k)
		if a.updated == 0 {
			a.latest.Device, a.updated = m.latest.Device, m.updated
		}
		a.Sessions = max(a.Sessions, m.Sessions)
		for i, v := range m.TOD {
			a.TOD[i] = max(a.TOD[i], v)
		}
		for i, v := range m.DOW {
			a.DOW[i] = max(a.DOW[i], v)
		}
		for date, v := range m.days {
			a.days[date] = max(a.days[date], v)
		}
	}
	var sum statsTotals
	var completed int64
	bits := counterStats{History: make([]byte, historyBytes)}
	daily := statsDays{}
	list := make([]statsDevice, 0, len(devices))
	for k, a := range devices {
		list = append(list, statsDevice{ID: k.device, Name: a.latest.Device, Updated: a.updated})
		var dated int64
		for date, v := range a.days {
			daily[date] += v
			dated += v
		}
		sum.Seconds += max(a.Seconds, dated)
		sum.Sessions += a.Sessions
		sum.Pages += a.Pages
		completed += a.completed
		for i, v := range a.TOD {
			sum.TOD[i] += v
		}
		for i, v := range a.DOW {
			sum.DOW[i] += v
		}
		bits.mergeHistory(a.latest)
		bits.Streak = max(bits.Streak, a.latest.Streak)
	}
	slices.SortFunc(list, func(a, b statsDevice) int { return strings.Compare(a.ID, b.ID) })
	var current, run int64
	for i := range historyDays {
		if bits.History[i/8]&(1<<(i%8)) == 0 {
			run = 0
			continue
		}
		run++
		if int64(i)-run < 1 {
			current = run
		}
		bits.Streak = max(bits.Streak, run)
	}
	writeJSON(w, http.StatusOK, struct {
		statsTotals
		Completed int64           `json:"completed"`
		Anchor    int64           `json:"anchor_day"`
		History   []byte          `json:"history_b64"`
		Streak    int64           `json:"streak"`
		Current   int64           `json:"current_streak"`
		Daily     []statsDay      `json:"daily"`
		Devices   []statsDevice   `json:"devices"`
		Bookorbit statsExclusions `json:"bookorbit"`
	}{statsTotals: sum, Completed: completed, Anchor: bits.AnchorDay, History: bits.History,
		Streak: bits.Streak, Current: current, Daily: daily.sorted(true), Devices: list})
}

type combinedBookStats struct {
	statsTotals
	Completed bool       `json:"completed"`
	Average   int64      `json:"avg_fwd"`
	First     int64      `json:"start_date"`
	Last      int64      `json:"finished_date"`
	Daily     []statsDay `json:"daily"`
}

func (a *statsAggregate) combined() combinedBookStats {
	return combinedBookStats{
		statsTotals: a.statsTotals, Completed: a.completed > 0, Average: int64(math.Round(a.paceSum / float64(max(1, a.paceWeight)))),
		First: a.first, Last: a.last, Daily: a.days.sorted(false),
	}
}

type bookDevice struct {
	ID       string `json:"device_id"`
	Document string `json:"document"`
	Updated  int64  `json:"updated_at"`
	Stats    struct {
		combinedBookStats
		V            int   `json:"v"`
		Pace         int64 `json:"pace_n"`
		ETA          int64 `json:"eta"`
		StartManual  bool  `json:"start_manual"`
		FinishManual bool  `json:"finish_manual"`
	} `json:"stats"`
}

func (h *Handler) companionBookStats(w http.ResponseWriter, r *http.Request) {
	document := chi.URLParam(r, "document")
	if err := ValidateDocument(document); err != nil {
		writeErrorEnvelope(w, http.StatusForbidden, CodeDocumentError, err.Error())
		return
	}
	ctx := r.Context()
	user := auth.UserFromContext(ctx)
	devices, err := h.snapshots(
		ctx,
		user.ID,
		document,
		nil,
	)
	if err != nil {
		h.companionError(w, err)
		return
	}
	measured, err := h.measurements(ctx, user.ID, document)
	if err != nil {
		h.companionError(w, err)
		return
	}
	total := statsAggregate{days: statsDays{}}
	list := make([]bookDevice, 0, len(devices))
	for k, a := range devices {
		d := bookDevice{ID: k.device, Document: k.document, Updated: a.updated}
		d.Stats.combinedBookStats = a.combined()
		d.Stats.V, d.Stats.Pace, d.Stats.ETA = a.latest.Version, a.paceWeight, a.latest.ETA
		d.Stats.StartManual, d.Stats.FinishManual = a.latest.StartManual, a.latest.FinishManual
		list = append(list, d)
		s := a.latest
		s.Sessions, s.Seconds, s.Pages = a.Sessions, a.Seconds, a.Pages
		s.TOD, s.DOW, s.Completed = a.TOD, a.DOW, a.completed
		s.StartDate, s.FinishedDate, s.PaceN, s.AvgFwd = a.first, a.last, a.paceWeight, d.Stats.Average
		total.add(s)
		for date, seconds := range a.days {
			total.days[date] += seconds
		}
	}
	slices.SortFunc(list, func(a, b bookDevice) int {
		if a.ID != b.ID {
			return strings.Compare(a.ID, b.ID)
		}
		return strings.Compare(a.Document, b.Document)
	})
	if m := measured[statsKey{}]; m != nil {
		total.Seconds = max(total.Seconds, m.Seconds)
		total.Sessions = max(total.Sessions, m.Sessions)
		for date, seconds := range m.days {
			total.days[date] = max(total.days[date], seconds)
			day, _ := time.Parse(time.DateOnly, date)
			if total.first == 0 || day.Unix() < total.first {
				total.first = day.Unix()
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"document": document, "combined": total.combined(), "devices": list, "bookorbit": statsExclusions{},
	})
}
