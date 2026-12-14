package kosync

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/abs3ntdev/spine/internal/auth"
)

const (
	progressPageDefault = 20
	progressPageMax     = 50
	progressPageBytes   = 8 << 10
)

type progressPage struct {
	Cursor  int64             `json:"cursor"`
	More    bool              `json:"more"`
	Changes []json.RawMessage `json:"changes"`
}

type progressChange struct {
	Document   string          `json:"document"`
	Aliases    []string        `json:"aliases"`
	Percentage float64         `json:"percentage"`
	Progress   string          `json:"progress"`
	Position   json.RawMessage `json:"position"`
	Device     string          `json:"device"`
	DeviceID   string          `json:"device_id"`
	Timestamp  int64           `json:"timestamp"`
}

func (h *Handler) handleGetProgressChanges(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	page, err := ParsePageQuery(query.Get("since"), "")
	if err != nil {
		writeErrorEnvelope(w, http.StatusForbidden, CodeProtocolError, "Invalid since")
		return
	}
	page.Limit = progressPageDefault
	if raw := query.Get("limit"); raw != "" {
		limit, err := strconv.ParseUint(raw, 10, 8)
		if err != nil || limit > progressPageMax {
			writeErrorEnvelope(w, http.StatusForbidden, CodeProtocolError, "Invalid limit")
			return
		}
		page.Limit = int(limit)
	}
	device := query.Get("device")
	if strings.ContainsRune(device, 0) {
		writeErrorEnvelope(w, http.StatusForbidden, CodeProtocolError, "Invalid device")
		return
	}
	user := auth.UserFromContext(r.Context())
	changes, err := h.progressChanges(r.Context(), user.ID, page, device)
	if err != nil {
		h.log.Error("read progress changes", "error", err, "user_id", user.ID)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}
	writeJSON(w, http.StatusOK, changes)
}

// Resolve the same current position as GET /syncs/progress. Prefer the latest
// standard partial hash over Picco, filename, and manually linked hashes.
const progressChangesSQL = `
SELECT f.revision,
       CASE WHEN f.book_id IS NULL THEN ARRAY[u.document_hash] ELSE ARRAY(
           SELECT kosync_hash FROM book_hashes WHERE book_id=f.book_id
           ORDER BY (variant='standard' AND kind='partial_md5') DESC,
                    metadata_rev DESC, created_at DESC, kosync_hash
       ) END,
       coalesce(p.percentage,u.percentage), coalesce(p.progress_locator,u.progress_locator),
       coalesce(p.position_json,u.position_json), coalesce(p.device,u.device),
       coalesce(p.device_id,u.device_id), coalesce(p.updated_at,u.updated_at)
FROM progress_feed f
LEFT JOIN reading_progress p ON p.user_id=f.user_id AND p.book_id=f.book_id
LEFT JOIN unlinked_kosync_progress u ON u.user_id=f.user_id AND u.document_hash=f.document_hash
WHERE f.user_id=$1 AND f.revision>$2 AND f.revision<=$3
  AND ($4='' OR f.merge_revision>$2 OR
       coalesce(nullif(p.device_id,''),p.device,nullif(u.device_id,''),u.device)<>$4)
  AND (EXISTS (SELECT FROM book_hashes WHERE book_id=p.book_id) OR (
       NOT EXISTS (SELECT FROM book_hashes WHERE lower(kosync_hash)=lower(u.document_hash))
       AND u.document_hash=(SELECT document_hash FROM unlinked_kosync_progress
           WHERE user_id=u.user_id AND lower(document_hash)=lower(u.document_hash)
           ORDER BY updated_at DESC, document_hash LIMIT 1)))
ORDER BY f.revision LIMIT $5`

func (h *Handler) progressChanges(
	ctx context.Context,
	userID uuid.UUID,
	q PageQuery,
	device string,
) (progressPage, error) {
	// Bound this page before scanning. A concurrent write can only move a row
	// beyond this watermark, where the next request will pick it up.
	page := progressPage{Changes: []json.RawMessage{}}
	err := h.pool.QueryRow(ctx, `SELECT coalesce(max(revision),0) FROM progress_feed WHERE user_id=$1`,
		userID).Scan(&page.Cursor)
	if err != nil || q.Limit == 0 {
		return page, err
	}
	if page.Cursor <= q.Cursor {
		page.Cursor = q.Cursor
		return page, nil
	}
	rows, err := h.pool.Query(ctx, progressChangesSQL, userID, q.Cursor, page.Cursor, device, q.Limit+1)
	if err != nil {
		return page, err
	}
	defer rows.Close()

	// Include the envelope, commas and Encoder's trailing newline. The final
	// cursor can't have more digits than the watermark.
	envelope, err := json.Marshal(page)
	if err != nil {
		return page, err
	}
	size := len(envelope) + 1
	for rows.Next() {
		var revision int64
		var hashes []string
		var at time.Time
		var change progressChange
		err := rows.Scan(&revision, &hashes, &change.Percentage, &change.Progress, &change.Position,
			&change.Device, &change.DeviceID, &at)
		if err != nil {
			return page, err
		}
		change.Document, change.Aliases = hashes[0], hashes[1:]
		change.Timestamp = at.Unix()
		raw, err := json.Marshal(change)
		if err != nil {
			return page, err
		}
		if len(page.Changes) > 0 {
			size++
		}
		size += len(raw)
		if len(page.Changes) == q.Limit || (size > progressPageBytes && len(page.Changes) > 0) {
			// Pass any excluded revisions, but not this first unsent row.
			page.Cursor, page.More = revision-1, true
			break
		}
		page.Changes = append(page.Changes, raw)
	}
	return page, rows.Err()
}
