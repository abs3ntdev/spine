package kosync

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/abs3ntdev/spine/internal/auth"
)

// Keep the same preferred hash as /progress/changes. Sideloads retain the
// spelling from the most recent position, even when clippings use lowercase.
const companionDocuments = `WITH catalog AS (
    SELECT book_id, array_agg(kosync_hash ORDER BY
        (variant='standard' AND kind='partial_md5') DESC, metadata_rev DESC, created_at DESC, kosync_hash) AS hashes
    FROM book_hashes GROUP BY book_id
), sideload_positions AS (
    SELECT DISTINCT ON (lower(document_hash)) * FROM unlinked_kosync_progress
    WHERE user_id=$1 ORDER BY lower(document_hash), updated_at DESC, document_hash
), sideloads AS (
    SELECT coalesce(p.document_hash,h.document_hash) AS document_hash,
           coalesce(nullif(p.title_hint,''),h.title,h.filename) AS title_hint,
           coalesce(nullif(p.authors_hint,''),h.authors) AS authors_hint, h.filename
    FROM sideload_positions p FULL JOIN (SELECT * FROM document_hints WHERE user_id=$1) h
        ON h.document_hash=lower(p.document_hash)
) `

// Collapse aliases and history before applying the cursor. A stats completion
// affects status but must not replace a real position or its Last Sync time.
const companionProgressSQL = companionDocuments + `, positions AS (
    SELECT book_id, NULL::text AS hash, percentage, progress_locator, device, device_id, position_json,
           updated_at, status
    FROM reading_progress WHERE user_id=$1
    UNION ALL
    SELECT h.book_id, u.document_hash, u.percentage, u.progress_locator, u.device, u.device_id, u.position_json,
           u.updated_at, NULL
    FROM sideload_positions u LEFT JOIN book_hashes h ON lower(h.kosync_hash)=lower(u.document_hash)
), activity AS (
    SELECT book_id, document_hash,
           coalesce(max(updated_at) FILTER (WHERE stats->>'completed'='1'), max(updated_at)) AS at,
           bool_or(stats->>'completed'='1') AS completed
    FROM stats_counter_snapshots WHERE user_id=$1 AND document_hash<>'' GROUP BY book_id, document_hash
    UNION ALL
    SELECT book_id, document_hash, max(ended_at), false FROM reading_sessions
    WHERE $2 AND user_id=$1 GROUP BY book_id, document_hash
    UNION ALL
    SELECT book_id, document_hash, max(started_at), false FROM koreader_page_stats
    WHERE $2 AND user_id=$1 GROUP BY book_id, document_hash
    UNION ALL
    SELECT book_id, document_hash, max(created_at), false FROM progress_events
    WHERE $2 AND user_id=$1 AND accepted AND book_id IS NOT NULL GROUP BY book_id, document_hash
), candidates AS (
    SELECT p.*, device_id='koreader-history' AND progress_locator='' AND position_json IS NULL AS history_only,
           false AS completed
    FROM positions p
    UNION ALL
    SELECT coalesce(a.book_id,h.book_id), lower(a.document_hash), NULL, NULL, NULL, NULL, NULL,
           a.at, NULL, true, a.completed
    FROM activity a LEFT JOIN book_hashes h ON a.book_id IS NULL AND lower(h.kosync_hash)=lower(a.document_hash)
    WHERE a.completed OR coalesce(a.book_id,h.book_id) IS NOT NULL
), resolved AS (
    SELECT p.*, c.hashes, coalesce(c.hashes[1],u.document_hash,p.hash) AS document
    FROM candidates p LEFT JOIN catalog c USING (book_id)
    LEFT JOIN sideload_positions u ON p.book_id IS NULL AND lower(u.document_hash)=lower(p.hash)
    WHERE p.book_id IS NULL OR c.hashes IS NOT NULL
), latest AS (
    SELECT DISTINCT ON (document) *, bool_or(completed) OVER (PARTITION BY document) AS finished,
           floor(extract(epoch FROM updated_at))::bigint AS timestamp
    FROM resolved ORDER BY document, history_only, hash IS NULL DESC, device_id IS NULL, updated_at DESC, hash
), page AS (
    SELECT * FROM latest WHERE ($2 OR NOT history_only) AND (timestamp,document)<($3,$4)
    ORDER BY timestamp DESC, document DESC LIMIT $5
)
SELECT document, coalesce(hashes[2:], '{}') AS aliases, history_only, timestamp,
       coalesce(nullif(b.title,''),u.title_hint) AS title,
       coalesce(nullif(b.authors_text,''),u.authors_hint) AS author,
       coalesce(nullif(f.file_name,''),u.filename) AS filename,
       b.page_count, b.isbn13 AS isbn, b.series_name AS series, b.series_index AS series_position,
       b.published_year AS release_year, NULL AS language, NULL AS cover_url, NULL AS hardcover_slug,
       '{}'::text[] AS moods, '{}'::text[] AS genres, '{}'::text[] AS content_warnings, NULL AS rating,
       (SELECT rating::float8 FROM unnest(coalesce(hashes, ARRAY[document])) x
        JOIN document_ratings r ON r.user_id=$1 AND r.document_hash=lower(x)
        ORDER BY r.updated_at DESC, r.document_hash LIMIT 1) AS user_rating,
       CASE WHEN status='on_hold' THEN 'paused'
            WHEN status='finished' OR finished OR percentage>=0.98 THEN 'finished'
            WHEN history_only THEN 'paused' ELSE 'reading' END AS status,
       CASE WHEN device_id='web' OR status='on_hold' THEN timestamp END AS status_at,
       CASE WHEN status='on_hold' THEN 'manual' END AS pause_reason,
       CASE WHEN NOT history_only THEN percentage END AS percentage,
       CASE WHEN NOT history_only THEN progress_locator END AS progress,
       CASE WHEN NOT history_only THEN device_id END AS device_id,
       CASE WHEN NOT history_only THEN device END AS device,
       position_json->'page' AS page, position_json->'pages' AS pages
FROM page p LEFT JOIN books b ON b.id=p.book_id
LEFT JOIN book_files f ON f.book_id=p.book_id AND f.variant='standard'
LEFT JOIN sideloads u ON lower(u.document_hash)=lower(p.document)
ORDER BY timestamp DESC, document DESC`

func (h *Handler) handleCompanionProgress(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	limit, err := strconv.Atoi(query.Get("limit"))
	if err != nil || limit < 1 {
		limit = 100
	}
	limit = min(limit, 500)
	at, doc := int64(math.MaxInt64), ""
	if query.Has("cursor") {
		raw, hash, _ := strings.Cut(query.Get("cursor"), ":")
		if len(raw) > 15 || !strictDigitsRe.MatchString(raw) || ValidateDocument(hash) != nil {
			writeErrorEnvelope(w, http.StatusForbidden, CodeProtocolError, "Invalid cursor")
			return
		}
		at, _ = strconv.ParseInt(raw, 10, 64)
		doc = hash
	}
	user := auth.UserFromContext(r.Context())
	rows, err := h.pool.Query(
		r.Context(),
		companionProgressSQL,
		user.ID,
		query.Get("include_history") == "1",
		at,
		doc,
		limit+1,
	)
	if err != nil {
		h.companionError(w, err)
		return
	}
	items, err := pgx.CollectRows(rows, pgx.RowToMap)
	if err != nil {
		h.companionError(w, err)
		return
	}
	var next *string
	if len(items) > limit {
		items = items[:limit]
		last := items[limit-1]
		cursor := fmt.Sprintf("%d:%s", last["timestamp"], last["document"])
		next = &cursor
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "next": next})
}

// Use the same tombstone and revision precedence as findExistingAnnotationTx
// so the hub returns the row that PATCH will actually edit.
const companionClippingsSQL = companionDocuments + `, clips AS (
    SELECT coalesce(c.hashes[1],u.document_hash,lower(a.document_hash)) AS document,
           a.clipping_id, a.revision, a.deleted, a.spine, a.para, a.start_offset, a.chapter,
           a.source_order, a.start_page, a.start_word,
           a.text, nullif(a.note,'') AS note, a.created_at_unix AS created_at
    FROM annotations a LEFT JOIN catalog c USING (book_id)
    LEFT JOIN sideload_positions u ON a.book_id IS NULL AND lower(u.document_hash)=lower(a.document_hash)
    WHERE a.user_id=$1
), latest AS (
    SELECT DISTINCT ON (document,clipping_id) * FROM clips
    ORDER BY document, clipping_id, deleted DESC, revision DESC
)
SELECT document, clipping_id AS id, revision, spine, para, start_offset, chapter,
       source_order, start_page, start_word, text, note, created_at
FROM latest WHERE NOT deleted ORDER BY created_at DESC, clipping_id, document LIMIT 5000`

func (h *Handler) handleCompanionClippings(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	rows, err := h.pool.Query(r.Context(), companionClippingsSQL, user.ID)
	if err != nil {
		h.companionError(w, err)
		return
	}
	items, err := pgx.CollectRows(rows, pgx.RowToMap)
	if err != nil {
		h.companionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) handleCompanionRating(w http.ResponseWriter, r *http.Request) {
	doc := chi.URLParam(r, "document")
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	var body map[string]any
	if err != nil || ValidateDocument(doc) != nil || json.Unmarshal(raw, &body) != nil {
		writeErrorEnvelope(w, http.StatusForbidden, CodeProtocolError, "Invalid request")
		return
	}
	value, present := body["rating"]
	rating, numeric := value.(float64)
	valid := numeric && rating >= 0.5 && rating <= 5 && math.Round(rating*100)/100 == rating
	if !present || (value != nil && !valid) {
		writeErrorEnvelope(w, http.StatusForbidden, CodeProtocolError, "Invalid rating")
		return
	}
	ctx := r.Context()
	user := auth.UserFromContext(ctx)
	tx, book, _, err := h.beginDocumentWrite(ctx, doc)
	if err != nil {
		h.companionError(w, err)
		return
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	err = tx.QueryRow(
		ctx,
		companionDocuments+`, target AS (
		    SELECT coalesce((SELECT hashes[1] FROM catalog WHERE book_id=$2),
		        (SELECT document_hash FROM sideload_positions WHERE lower(document_hash)=lower($3)), $3) AS document
		)
		INSERT INTO document_ratings (user_id,document_hash,rating)
		SELECT $1,lower(document),$4 FROM target
		ON CONFLICT (user_id,document_hash) DO UPDATE SET rating=excluded.rating, updated_at=excluded.updated_at
		RETURNING (SELECT document FROM target)`,
		user.ID,
		book,
		doc,
		value,
	).Scan(&doc)
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		h.companionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"document": doc, "user_rating": value})
}

func (h *Handler) companionError(w http.ResponseWriter, err error) {
	h.log.Error("companion library", "error", err)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
}
