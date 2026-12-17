package api

import (
	"context"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type deviceSample struct {
	userID               uuid.UUID
	key, client, version string
	at                   time.Time
	synced               *time.Time
	download             *epubTransfer
}

// Only sanitized values leave the request. One short-lived writer per server,
// no blocking network calls on the response path and no unbounded backlog.
type activityQueue struct {
	sync.Mutex
	pending []deviceSample
}

func (s *Server) recordActivity(sample deviceSample) {
	q := &s.activity
	q.Lock()
	defer q.Unlock()
	if len(q.pending) >= 64 {
		return
	}
	q.pending = append(q.pending, sample)
	if len(q.pending) == 1 {
		go s.drainActivity()
	}
}

func (s *Server) drainActivity() {
	q := &s.activity
	q.Lock()
	defer q.Unlock()
	for len(q.pending) > 0 {
		sample := q.pending[0]
		q.Unlock()
		if err := s.saveActivity(sample); err != nil {
			// Never log SQL errors containing request data.
			s.log.Debug("device activity sample skipped")
		}
		q.Lock()
		q.pending = q.pending[1:]
	}
	q.pending = nil
}

func (s *Server) saveActivity(d deviceSample) error {
	// Independent timeout: a cancelled request is itself useful telemetry.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var b pgx.Batch
	// SendBatch runs in an implicit transaction. Serialize pruning per user even
	// if multiple Spine instances serve simultaneous downloads.
	b.Queue(`SELECT pg_advisory_xact_lock(hashtextextended($1::uuid::text, 10))`, d.userID)
	b.Queue(`INSERT INTO device_activity AS a (user_id, device_key, client, version, last_contact, last_sync)
		VALUES ($1,$2,$3,$4,$5,$6)
		ON CONFLICT (user_id, device_key) DO UPDATE SET
			client = CASE WHEN excluded.version <> '' AND excluded.last_contact >= a.last_contact
				THEN excluded.client ELSE a.client END,
			version = CASE WHEN excluded.version <> '' AND excluded.last_contact >= a.last_contact
				THEN excluded.version ELSE a.version END,
			last_contact = greatest(a.last_contact, excluded.last_contact),
			last_sync = greatest(a.last_sync, excluded.last_sync)`,
		d.userID, d.key, d.client, d.version, d.at, d.synced)
	b.Queue(`DELETE FROM device_activity WHERE user_id = $1 AND device_key IN (
		SELECT device_key FROM device_activity WHERE user_id = $1 ORDER BY last_contact DESC, device_key OFFSET 32
	)`, d.userID)
	if t := d.download; t != nil {
		b.Queue(`INSERT INTO epub_transfers (user_id, book_id, device_key, source, status, response_bytes,
			duration_us, preparation_us, range_requested, range_start, interrupted, recorded_at)
			VALUES ($1, (SELECT id FROM books WHERE id = $2), $3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
			d.userID, t.BookID, d.key, t.Source, t.Status, t.ResponseBytes,
			t.DurationUS, t.PreparationUS, t.RangeRequested, t.RangeStart, t.Interrupted, d.at)
		b.Queue(`DELETE FROM epub_transfers WHERE user_id = $1 AND id IN (
			SELECT id FROM epub_transfers WHERE user_id = $1 ORDER BY recorded_at DESC, id DESC OFFSET 50
		)`, d.userID)
	}
	return s.pool.SendBatch(ctx, &b).Close()
}
