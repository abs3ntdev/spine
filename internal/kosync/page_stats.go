package kosync

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/model"
)

type pageStatsRequest struct {
	Document string          `json:"document"`
	DeviceID string          `json:"device_id"`
	Pages    []pageTimer     `json:"pages"`
	Summary  json.RawMessage `json:"summary"`
	hold     bool
}

type pageTimer struct {
	Page     *int  `json:"page"`
	Total    *int  `json:"total_pages"`
	Start    int64 `json:"start_time"`
	Duration int   `json:"duration"`
	Offset   *int  `json:"utc_offset_minutes"`
}

func validPageOffset(minutes *int) bool {
	return minutes != nil && *minutes >= -720 && *minutes <= 840
}

func (req *pageStatsRequest) validate() (time.Time, error) {
	if !SessionDocRe.MatchString(req.Document) || strings.ToLower(req.Document) != req.Document {
		return time.Time{}, errors.New("invalid document")
	}
	invalidDevice := strings.TrimSpace(req.DeviceID) == "" || strings.ContainsRune(req.DeviceID, 0)
	if invalidDevice || len(req.DeviceID) > 128 {
		return time.Time{}, errors.New("invalid device_id")
	}
	missing := req.Pages == nil || (len(req.Pages) == 0 && req.Summary == nil)
	if missing || len(req.Pages) > 500 {
		return time.Time{}, errors.New("send 1–500 page timers or a summary with an empty pages array")
	}
	for _, p := range req.Pages {
		if p.Page == nil || p.Total == nil {
			return time.Time{}, errors.New("missing page or total_pages")
		}
		validPage := *p.Page >= 0 && *p.Page <= *p.Total && *p.Total <= 1_000_000
		validDuration := p.Duration > 0 && p.Duration <= 86400
		if !validPage || !validDuration || !validPageOffset(p.Offset) {
			return time.Time{}, errors.New("invalid page timer")
		}
		// Keep the reader-local end date representable as YYYY-MM-DD.
		latest := time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC).Unix() - int64(*p.Offset*60+p.Duration)
		if p.Start < 946684800 || p.Start > latest {
			return time.Time{}, errors.New("invalid page timer")
		}
	}
	if req.Summary == nil {
		return time.Time{}, nil
	}
	var summary struct {
		Status   string `json:"status"`
		Modified string `json:"modified"`
		Offset   *int   `json:"utc_offset_minutes"`
	}
	if json.Unmarshal(req.Summary, &summary) != nil {
		return time.Time{}, errors.New("invalid summary")
	}
	switch summary.Status {
	case "abandoned", model.ProgressStatusOnHold:
		req.hold = true
	case "complete":
	default:
		return time.Time{}, errors.New("invalid summary")
	}
	if !validPageOffset(summary.Offset) {
		return time.Time{}, errors.New("invalid summary offset")
	}
	zone := time.FixedZone("", *summary.Offset*60)
	day, err := time.ParseInLocation(time.DateOnly, summary.Modified, zone)
	if err != nil || day.Year() < 2000 || day.After(time.Now()) {
		return time.Time{}, errors.New("invalid summary date")
	}
	return day, nil
}

func (h *Handler) handlePageStats(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := auth.UserFromContext(ctx)
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	var req pageStatsRequest
	if err != nil || json.Unmarshal(body, &req) != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": "invalid JSON"})
		return
	}
	day, err := req.validate()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": err.Error()})
		return
	}
	result, err := h.storePageStats(ctx, user.ID, &req, day)
	if err != nil {
		h.log.Error("store KOReader page timers", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}
	if result.changed && result.status == model.ProgressStatusFinished && h.onProgressUpdated != nil {
		h.onProgressUpdated(ctx, user, result.bookID, 1)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"document": req.Document, "accepted": len(req.Pages),
		"finished": result.status == model.ProgressStatusFinished, "on_hold": result.status == model.ProgressStatusOnHold,
	})
}

type pageStatsResult struct {
	bookID  uuid.UUID
	changed bool
	status  string
}

func (h *Handler) storePageStats(
	ctx context.Context,
	userID uuid.UUID,
	req *pageStatsRequest,
	day time.Time,
) (pageStatsResult, error) {
	tx, bookID, linked, err := h.beginDocumentWrite(ctx, req.Document)
	if err != nil {
		return pageStatsResult{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	var id *uuid.UUID
	if linked {
		id = &bookID
	}
	if err := req.storeTimers(ctx, tx, userID, id); err != nil {
		return pageStatsResult{}, err
	}
	if !linked {
		// Make the hash linkable without treating an unverified summary as
		// progress. The plugin retries the summary until it receives a true ack.
		first := day
		for _, p := range req.Pages {
			if first.IsZero() || p.Start < first.Unix() {
				first = time.Unix(p.Start, 0)
			}
		}
		history := koReaderHistory{document: req.Document}
		if err := history.storeSideload(ctx, tx, userID, first); err != nil {
			return pageStatsResult{}, err
		}
		return pageStatsResult{}, tx.Commit(ctx)
	}
	result := pageStatsResult{bookID: bookID}
	if !day.IsZero() {
		result.changed, err = applyPageSummary(ctx, tx, userID, bookID, day, req.hold)
		if err != nil {
			return pageStatsResult{}, err
		}
	}
	// A timer proves later reading only after the hold's local day (or
	// precise web edit). It supplies no position to publish to Hardcover.
	if len(req.Pages) > 0 {
		_, err = tx.Exec(ctx, `UPDATE reading_progress rp SET status='reading', progress_barrier_at=turn.at
			FROM (SELECT max(started_at) AS at FROM koreader_page_stats
			      WHERE user_id=$1 AND book_id=$2 AND started_at <= now()) turn
			WHERE rp.user_id=$1 AND rp.book_id=$2 AND rp.status='on_hold'
			  AND turn.at >= COALESCE(rp.koreader_held_until, rp.updated_at)`, userID, bookID)
		if err != nil {
			return pageStatsResult{}, err
		}
	}
	err = tx.QueryRow(ctx, `SELECT status FROM reading_progress WHERE user_id=$1 AND book_id=$2`,
		userID, bookID).Scan(&result.status)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return pageStatsResult{}, err
	}
	return result, tx.Commit(ctx)
}

func (req *pageStatsRequest) storeTimers(ctx context.Context, tx pgx.Tx, userID uuid.UUID, bookID *uuid.UUID) error {
	if len(req.Pages) == 0 {
		return nil
	}
	// Collapse duplicate keys before ON CONFLICT. Keep the original offset
	// when a retry from another time zone extends an existing visit.
	_, err := tx.Exec(
		ctx,
		`INSERT INTO koreader_page_stats AS old (user_id, book_id, document_hash, device_id,
		    started_at, page, total_pages, duration, utc_offset_minutes)
		 SELECT DISTINCT ON (start_time, page, total_pages)
		    $1, $2, $3, $4, to_timestamp(start_time), page, total_pages, duration, utc_offset_minutes
		 FROM jsonb_to_recordset($5::jsonb) AS p(start_time bigint, page int, total_pages int,
		    duration int, utc_offset_minutes int)
		 ORDER BY start_time, page, total_pages, duration DESC, utc_offset_minutes
		 ON CONFLICT (user_id, document_hash, device_id, started_at, page, total_pages) DO UPDATE SET
		    book_id=COALESCE(old.book_id, EXCLUDED.book_id), duration=GREATEST(old.duration, EXCLUDED.duration)
		 WHERE old.duration < EXCLUDED.duration OR (old.book_id IS NULL AND EXCLUDED.book_id IS NOT NULL)`,
		userID, bookID, req.Document, req.DeviceID, req.Pages,
	)
	return err
}
