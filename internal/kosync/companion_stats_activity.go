package kosync

import (
	"cmp"
	"context"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/library"
)

// The client sends Date#getTimezoneOffset(), minutes west of UTC. Only
// instants move; dates chosen on a reader are pinned to viewer-local noon.
type viewerOffset int64

func statsOffset(r *http.Request) viewerOffset {
	minutes, err := strconv.ParseFloat(strings.TrimSpace(r.URL.Query().Get("tz")), 64)
	if err != nil || !(math.Abs(minutes) <= 840) {
		return 0
	}
	return viewerOffset(minutes * 60)
}

func (tz viewerOffset) local(at int64) time.Time { return time.Unix(at-int64(tz), 0).UTC() }
func (tz viewerOffset) noon(day int64) int64     { return day + 43200 + int64(tz) }

type activityBook struct {
	Document     string  `json:"document"`
	Started      int64   `json:"started_at"`
	Last         int64   `json:"last_at"`
	Percentage   float64 `json:"percentage"`
	Finished     *int64  `json:"finished_at"`
	Completed    bool    `json:"completed"`
	PageCount    *int    `json:"page_count"`
	Pages        *int    `json:"pages_read"`
	Duration     *int    `json:"days_to_finish"`
	StartManual  bool    `json:"start_manual"`
	FinishManual bool    `json:"finish_manual"`
	title        string
}

type activityBookResponse struct {
	activityBook
	Title string `json:"title"`
}

type activityEntry struct {
	Document string  `json:"document"`
	Started  bool    `json:"started,omitempty"`
	Pages    int     `json:"pages"`
	Syncs    int     `json:"syncs"`
	From     float64 `json:"from"`
	To       float64 `json:"to"`
}

type activityDate struct {
	Day       string          `json:"day"`
	Pages     int             `json:"pages"`
	Syncs     int             `json:"syncs"`
	Books     []activityEntry `json:"books"`
	unrounded float64
}

type activityResult struct {
	Pages   int                    `json:"pages_total"`
	Books   []activityBookResponse `json:"books"`
	Dates   []string               `json:"reading_days"`
	Days    []*activityDate        `json:"days"`
	Pending int                    `json:"page_counts_pending"`
}

// Spine's reading log allocates overlapping measured advances. The companion
// also wants the sync-only baseline, positions and counts (including rereads),
// plus the device's calendar dates even if no position was ever uploaded.
const activityBooksSQL = companionDocuments + `, events AS (
    SELECT book_id, document_hash, created_at AS at, percentage AS pos, id, NULL::date AS day, NULL::float8 AS initial
    FROM progress_events WHERE user_id=$1 AND accepted AND NOT smoothed AND document_hash<>'manual'
      AND percentage BETWEEN 0 AND 1
    UNION ALL
    SELECT book_id, document_hash, least(ended_at, ((p.date+1)::timestamp AT TIME ZONE 'UTC')
        - utc_offset_minutes * interval '1 minute'), p.end_progress_permille/1000.0, NULL, p.date,
        p.start_progress_permille/1000.0
    FROM reading_sessions CROSS JOIN LATERAL jsonb_to_recordset(daily_progress)
        AS p(date date, start_progress_permille int, end_progress_permille int)
    WHERE user_id=$1 AND p.end_progress_permille>p.start_progress_permille
), sources AS (
    SELECT book_id, document_hash, at, pos, id, day, initial, NULL::jsonb AS stats FROM events
    UNION ALL
    SELECT book_id, document_hash, NULL, NULL, NULL, NULL, NULL, stats FROM stats_counter_snapshots
    WHERE user_id=$1 AND document_hash<>''
    UNION ALL
    SELECT book_id, NULL, NULL, NULL, NULL, NULL, NULL, NULL FROM reading_progress
    WHERE user_id=$1 AND status='finished'
), resolved AS (
    SELECT coalesce(s.book_id,h.book_id) AS book, s.* FROM sources s
    LEFT JOIN book_hashes h ON s.book_id IS NULL AND lower(h.kosync_hash)=lower(s.document_hash)
), grouped AS (
    SELECT book, coalesce(c.hashes[1], u.document_hash, lower(s.document_hash), book::text) AS doc,
        min(nullif((stats->>'start_date')::bigint,0)) AS start_day,
        max((stats->>'finished_date')::bigint) FILTER (WHERE stats->>'completed'='1') AS finish_day,
        jsonb_agg(jsonb_build_object('at',floor(extract(epoch FROM at)), 'pos',pos, 'day',
            to_char(day,'YYYY-MM-DD'), 'initial',initial) ORDER BY at, id NULLS FIRST) FILTER (WHERE at IS NOT NULL) AS points
    FROM resolved s LEFT JOIN catalog c ON c.book_id=book
    LEFT JOIN sideload_positions u ON book IS NULL AND lower(u.document_hash)=lower(s.document_hash)
    GROUP BY book, doc
)
SELECT g.book, doc, coalesce(nullif(b.title,''),u.title_hint,''), nullif(b.page_count,0),
    coalesce(start_day,0), coalesce(finish_day,0), coalesce(points,'[]'),
    coalesce(rp.status,''), coalesce(rp.device_id='web',false) OR rp.progress_barrier_at IS NOT NULL,
    CASE WHEN rp.status='finished' THEN coalesce(rp.finished_at,rp.updated_at) END,
    CASE WHEN rp.finished_at=rp.koreader_finished_at THEN rp.koreader_finished_on END
FROM grouped g LEFT JOIN books b ON b.id=g.book
LEFT JOIN reading_progress rp ON rp.user_id=$1 AND rp.book_id=g.book
LEFT JOIN sideloads u ON lower(u.document_hash)=lower(g.doc)
WHERE points IS NOT NULL OR start_day>0 OR finish_day>0 OR rp.status='finished'
ORDER BY doc`

type activityPoint struct {
	At      int64
	Pos     float64
	Day     string
	Initial float64
}

type bookHistory struct {
	activityBook
	id                  *uuid.UUID
	startDay, finishDay int64
	points              []activityPoint
	status              string
	manual              bool
	finish              *time.Time
	koDate              *time.Time
}

func (h *Handler) histories(ctx context.Context, user uuid.UUID) ([]bookHistory, error) {
	rows, err := h.pool.Query(ctx, activityBooksSQL, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	books := []bookHistory{}
	for rows.Next() {
		var b bookHistory
		if err := rows.Scan(&b.id, &b.Document, &b.title, &b.PageCount, &b.startDay, &b.finishDay, &b.points,
			&b.status, &b.manual, &b.finish, &b.koDate); err != nil {
			return nil, err
		}
		books = append(books, b)
	}
	return books, rows.Err()
}

func (b *bookHistory) timeline(tz viewerOffset) map[string]*activityEntry {
	entries := map[string]*activityEntry{}
	entry := func(day string, from float64) *activityEntry {
		if entries[day] == nil {
			entries[day] = &activityEntry{Document: b.Document, From: from, To: from}
		}
		return entries[day]
	}
	var first, logFinish, firstMeasured, lastMeasured int64
	var measuredMax float64
	for _, p := range b.points {
		if p.Day != "" {
			day, _ := time.Parse(time.DateOnly, p.Day)
			if firstMeasured == 0 || tz.noon(day.Unix()) < firstMeasured {
				firstMeasured = tz.noon(day.Unix())
			}
			lastMeasured = max(lastMeasured, p.At)
			measuredMax = max(measuredMax, p.Pos)
			e := entry(p.Day, p.Initial)
			e.From, e.To = min(e.From, p.Initial), max(e.To, p.Pos)
			continue
		}
		if first == 0 {
			first, b.Percentage = p.At, p.Pos
		}
		e := entry(tz.local(p.At).Format(time.DateOnly), b.Percentage)
		e.Syncs++
		if p.Pos > b.Percentage {
			e.From, e.To = min(e.From, b.Percentage), max(e.To, p.Pos)
			b.Percentage = p.Pos
		}
		b.Last = p.At
		if logFinish == 0 && p.Pos >= 0.98 {
			logFinish = p.At
		}
	}
	if first == 0 {
		b.Percentage, b.Last = measuredMax, lastMeasured
	}
	b.Started = first
	if first == 0 || firstMeasured > 0 && firstMeasured < first {
		b.Started = firstMeasured
	}
	datedStart := b.startDay > 0 && (first == 0 || tz.noon(b.startDay) <= first)
	if datedStart {
		b.Started = tz.noon(b.startDay)
		entry(tz.local(b.Started).Format(time.DateOnly), 0).Started = true
	}
	if b.koDate != nil {
		b.finishDay = b.koDate.Unix()
	}
	if b.status == "on_hold" || b.manual && b.status != "finished" {
		logFinish, b.finishDay = 0, 0
	}
	finish := logFinish
	if b.finishDay > 0 {
		finish = tz.noon(b.finishDay)
		day := tz.local(finish).Format(time.DateOnly)
		var pos float64
		for _, p := range b.points {
			if p.Day == "" && tz.local(p.At).Format(time.DateOnly) <= day {
				pos = max(pos, p.Pos)
			}
		}
		entry(day, pos)
	}
	if finish != 0 && b.Started > 0 && (datedStart || finish > b.Started) {
		days := int(tz.local(finish).Unix()/86400-tz.local(b.Started).Unix()/86400) + 1
		if days > 0 {
			b.Duration = &days
		}
	}
	if finish == 0 && b.finish != nil {
		finish = b.finish.Unix()
	}
	if finish != 0 {
		b.Finished = &finish
		b.Completed = true
	}
	b.Last = cmp.Or(b.Last, finish, b.Started)
	if b.PageCount != nil {
		if len(b.points) > 0 {
			b.Pages = new(int(math.Round(max(b.Percentage, measuredMax) * float64(*b.PageCount))))
		} else if b.Completed {
			b.Pages = b.PageCount
		}
	}
	return entries
}

func (h *Handler) activity(ctx context.Context, user uuid.UUID, tz viewerOffset) (activityResult, error) {
	out := activityResult{Books: []activityBookResponse{}, Days: []*activityDate{}}
	books, err := h.histories(ctx, user)
	if err != nil {
		return out, err
	}
	days, err := library.NewService(h.pool, nil, nil, h.log).CompanionReadingDays(ctx, user, int(tz))
	if err != nil {
		return out, err
	}
	read := map[string]bool{}
	type bookDay struct {
		id  uuid.UUID
		day string
	}
	pages := map[bookDay]int{}
	for _, day := range days {
		if day.Seconds > 0 || day.PageSeconds > 0 {
			read[day.Date] = true
		}
		for _, item := range day.Items {
			if item.BookID != nil {
				pages[bookDay{id: *item.BookID, day: day.Date}] += item.Pages
			}
		}
	}
	timeline := map[string]*activityDate{}
	for _, b := range books {
		entries := b.timeline(tz)
		out.Books = append(out.Books, activityBookResponse{activityBook: b.activityBook, Title: b.title})
		if b.Pages != nil {
			out.Pages += *b.Pages
		}
		measured := b.id != nil && slices.ContainsFunc(b.points, func(p activityPoint) bool { return p.Day != "" })
		for date, e := range entries {
			read[date] = true
			if timeline[date] == nil {
				timeline[date] = &activityDate{Day: date}
			}
			d := timeline[date]
			var count float64
			if measured {
				count = float64(pages[bookDay{id: *b.id, day: date}])
			} else if b.PageCount != nil {
				count = (e.To - e.From) * float64(*b.PageCount)
			}
			e.Pages = int(math.Round(count))
			d.unrounded += count
			d.Syncs += e.Syncs
			d.Books = append(d.Books, *e)
		}
	}
	slices.SortStableFunc(out.Books, func(a, b activityBookResponse) int { return cmp.Compare(b.Last, a.Last) })
	out.Dates = slices.AppendSeq(make([]string, 0, len(read)), maps.Keys(read))
	slices.Sort(out.Dates)
	for _, date := range out.Dates {
		if d := timeline[date]; d != nil {
			d.Pages = int(math.Round(d.unrounded))
			out.Days = append(out.Days, d)
		}
	}
	return out, nil
}

func (h *Handler) companionActivity(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	out, err := h.activity(ctx, auth.UserFromContext(ctx).ID, statsOffset(r))
	if err != nil {
		h.companionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
