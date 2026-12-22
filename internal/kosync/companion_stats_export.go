package kosync

import (
	"cmp"
	"encoding/json"
	"math"
	"net/http"
	"slices"
	"time"

	"github.com/abs3ntdev/spine/internal/auth"
)

// The firmware log stores a whole session against its start date, unlike
// the summary calendar. Reconcile counter days on that same basis.
const sessionExportSQL = companionDocuments + `, records AS (
    SELECT document_hash, book_id, started_at, seconds, utc_offset_minutes,
        ((started_at AT TIME ZONE 'UTC') + utc_offset_minutes * interval '1 minute')::date AS day
    FROM reading_sessions WHERE user_id=$1 AND seconds>0
    UNION ALL
    SELECT document_hash, NULL, NULL, seconds, NULL, date FROM stats_counter_daily_totals
    WHERE user_id=$1 AND document_hash<>'' AND seconds>0
)
SELECT s.document_hash, coalesce(c.hashes[1],u.document_hash,lower(s.document_hash)),
       coalesce(nullif(b.title,''),u.title_hint,''), s.started_at,s.seconds,coalesce(s.utc_offset_minutes,0),
       to_char(s.day,'YYYY-MM-DD')
FROM records s LEFT JOIN book_hashes h ON s.book_id IS NULL AND lower(h.kosync_hash)=lower(s.document_hash)
LEFT JOIN catalog c ON c.book_id=coalesce(s.book_id,h.book_id)
LEFT JOIN books b ON b.id=c.book_id
LEFT JOIN sideloads u ON c.book_id IS NULL AND lower(u.document_hash)=lower(s.document_hash)
ORDER BY s.started_at, s.document_hash,s.seconds,s.utc_offset_minutes`

type logSession struct {
	Doc     string `json:"doc"`
	Start   int64  `json:"start"`
	Seconds int64  `json:"secs"`
	Offset  int    `json:"tz"`
	From    int    `json:"from"`
	To      int    `json:"to"`
	Title   string `json:"title"`
}

type sessionDate struct{ doc, date string }

func (h *Handler) exportSessions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := auth.UserFromContext(ctx)
	rows, err := h.pool.Query(ctx, sessionExportSQL, user.ID)
	if err != nil {
		h.companionError(w, err)
		return
	}
	defer rows.Close()
	lines := []logSession{}
	titles := map[string]string{}
	missing := map[sessionDate]int64{}
	for rows.Next() {
		var line logSession
		var when *time.Time
		var key sessionDate
		if err := rows.Scan(&line.Doc, &key.doc, &line.Title, &when, &line.Seconds, &line.Offset, &key.date); err != nil {
			h.companionError(w, err)
			return
		}
		line.Title = TruncateUTF8(line.Title, 80)
		titles[key.doc] = line.Title
		if when == nil {
			missing[key] += line.Seconds
			continue
		}
		missing[key] -= line.Seconds
		line.Start = when.Unix()
		lines = append(lines, line)
	}
	if err := rows.Err(); err != nil {
		h.companionError(w, err)
		return
	}
	activity, err := h.activity(ctx, user.ID, statsOffset(r))
	if err != nil {
		h.companionError(w, err)
		return
	}
	for _, b := range activity.Books {
		titles[b.Document] = TruncateUTF8(b.title, 80)
	}
	now := time.Now().Unix()
	perDay := map[string]int64{}
	seed := func(key sessionDate, seconds int64, from, to float64) {
		day, err := time.Parse(time.DateOnly, key.date)
		start := day.Unix() + 43200 - seedOffsetMinutes*60 + perDay[key.date]
		seconds = min(seconds, 86400)
		if err != nil || day.Year() < 2000 || seconds < 10 || start+seconds > now {
			return
		}
		perDay[key.date]++
		lines = append(lines, logSession{Doc: key.doc, Start: start, Seconds: seconds, Offset: seedOffsetMinutes,
			From: int(math.Round(from * 10000)), To: int(math.Round(to * 10000)), Title: titles[key.doc]})
	}
	// Keep seed starts stable across repeat exports on the same history.
	keys := make([]sessionDate, 0, len(missing))
	for key, v := range missing {
		if v > 0 {
			keys = append(keys, key)
		}
	}
	slices.SortFunc(keys, func(a, b sessionDate) int { return cmp.Compare(a.doc, b.doc) })
	for _, key := range keys {
		seed(key, missing[key], 0, 0)
	}
	const secondsPerPage = 75
	for _, d := range activity.Days {
		for _, b := range d.Books {
			key := sessionDate{doc: b.Document, date: d.Day}
			if _, timed := missing[key]; !timed {
				seed(key, int64(b.Pages)*secondsPerPage, b.From, b.To)
			}
		}
	}
	slices.SortStableFunc(lines, func(a, b logSession) int { return cmp.Compare(a.Start, b.Start) })
	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="reading_sessions.jsonl"`)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	for _, line := range lines {
		if err := enc.Encode(line); err != nil {
			return
		}
	}
}
