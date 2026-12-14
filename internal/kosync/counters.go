package kosync

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/library"
)

type counterRoute struct {
	books      bool
	requireIDs bool
}

func (h *Handler) mountCounters(r chi.Router) {
	r.Put("/stats/global", h.putCounters(counterRoute{}))
	r.Put("/stats/books", h.putCounters(counterRoute{books: true}))
	r.Put("/stats/counters/global", h.putCounters(counterRoute{requireIDs: true}))
	r.Put("/stats/counters/books", h.putCounters(counterRoute{books: true, requireIDs: true}))
}

func (h *Handler) putCounters(route counterRoute) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		user := auth.UserFromContext(ctx)
		if user == nil {
			writeErrorEnvelope(w, http.StatusUnauthorized, CodeUnauthorized, "Unauthorized")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 256<<10))
		if err != nil {
			writeErrorEnvelope(w, http.StatusForbidden, CodeProtocolError, "Invalid counters")
			return
		}
		batch, err := route.decode(body)
		if err != nil {
			code := CodeProtocolError
			if _, ok := errors.AsType[*DocumentError](err); ok {
				code = CodeDocumentError
			}
			writeErrorEnvelope(w, http.StatusForbidden, code, err.Error())
			return
		}
		err = pgx.BeginFunc(ctx, h.pool, func(tx pgx.Tx) error {
			return batch.store(ctx, tx, user.ID)
		})
		if err != nil {
			h.log.Error("store reading counters", "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
			return
		}

		// A committed replay is accepted even if none of the high-water marks moved.
		ack := map[string]int64{"until": time.Now().Unix(), "accepted_daily": 0}
		for _, item := range batch.items {
			ack["accepted_daily"] += int64(len(item.days))
		}
		if route.books {
			ack["accepted"] = int64(len(batch.items))
		}
		if route.requireIDs {
			ack["counter_ids"] = 1
		}
		writeJSON(w, http.StatusOK, ack)
	}
}

type counterBatch struct {
	deviceID string
	items    []counterItem
}

type counterItem struct {
	document string
	id       string
	untagged bool
	stats    counterStats
	days     []counterDay
}

type counterDay struct {
	id      string
	date    time.Time
	seconds int64
}

func (b *counterBatch) store(ctx context.Context, tx pgx.Tx, userID uuid.UUID) error {
	// Serialize read/merge/write even for simultaneous first uploads. Use the
	// same user, then sorted hash lock order as measured sessions.
	if _, err := tx.Exec(ctx, `SELECT id FROM users WHERE id=$1 FOR NO KEY UPDATE`, userID); err != nil {
		return err
	}
	slices.SortStableFunc(b.items, func(a, b counterItem) int {
		return strings.Compare(strings.ToLower(a.document), strings.ToLower(b.document))
	})
	var days pgx.Batch
	for _, item := range b.items {
		var bookID *uuid.UUID
		if item.document != "" {
			if err := library.LockSyncHash(ctx, tx, item.document); err != nil {
				return err
			}
			id, found, err := resolveBookID(ctx, tx, item.document)
			if err != nil {
				return err
			}
			if found {
				bookID = &id
			}
		}

		var old counterStats
		err := tx.QueryRow(
			ctx,
			`SELECT stats FROM stats_counter_snapshots
			 WHERE user_id=$1 AND device_id=$2 AND document_hash=$3 AND counter_id=$4`,
			userID, b.deviceID, item.document, item.id,
		).Scan(&old)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		item.merge(old)
		_, err = tx.Exec(
			ctx,
			`INSERT INTO stats_counter_snapshots AS s (user_id,device_id,document_hash,counter_id,book_id,stats)
			 VALUES ($1,$2,$3,$4,$5,$6)
			 ON CONFLICT (user_id,device_id,document_hash,counter_id) DO UPDATE
			 SET stats=EXCLUDED.stats, book_id=COALESCE(s.book_id, EXCLUDED.book_id), updated_at=now()
			 WHERE s.stats <> EXCLUDED.stats OR (s.book_id IS NULL AND EXCLUDED.book_id IS NOT NULL)`,
			userID, b.deviceID, item.document, item.id, bookID, item.stats,
		)
		if err != nil {
			return err
		}
		for _, day := range item.days {
			days.Queue(
				`INSERT INTO stats_counter_days AS d (user_id,device_id,document_hash,counter_id,book_id,date,seconds)
				 VALUES ($1,$2,$3,$4,$5,$6,$7)
				 ON CONFLICT (user_id,device_id,document_hash,counter_id,date) DO UPDATE
				 SET seconds=GREATEST(d.seconds, EXCLUDED.seconds),
				     book_id=COALESCE(d.book_id, EXCLUDED.book_id), updated_at=now()
				 WHERE d.seconds < EXCLUDED.seconds OR (d.book_id IS NULL AND EXCLUDED.book_id IS NOT NULL)`,
				userID, b.deviceID, item.document, day.id, bookID, day.date, day.seconds,
			)
		}
	}
	if days.Len() == 0 {
		return nil
	}
	return tx.SendBatch(ctx, &days).Close()
}
