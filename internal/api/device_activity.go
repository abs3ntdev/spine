package api

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/koplugin"
)

type epubTransfer struct {
	ID             int64      `json:"id"`
	BookID         *uuid.UUID `json:"book_id"`
	BookTitle      string     `json:"book_title"`
	DeviceKey      string     `json:"device_key"`
	Source         string     `json:"source"`
	Status         int        `json:"status"`
	ResponseBytes  int64      `json:"response_bytes"`
	DurationUS     int64      `json:"duration_us"`
	PreparationUS  int64      `json:"preparation_us"`
	RangeRequested bool       `json:"range_requested"`
	RangeStart     *int64     `json:"range_start"`
	Interrupted    bool       `json:"interrupted"`
	RecordedAt     time.Time  `json:"recorded_at"`
}

type deviceProgress struct {
	BookID     *uuid.UUID `json:"book_id"`
	BookTitle  string     `json:"book_title"`
	Percentage float64    `json:"percentage"`
	At         time.Time  `json:"at"`
	Reason     string     `json:"reason,omitempty"`
}

type readerActivity struct {
	Key             string           `json:"key"`
	Name            string           `json:"name"`
	Unidentified    bool             `json:"unidentified"`
	Client          string           `json:"client"`
	Version         string           `json:"version"`
	UpdateAvailable bool             `json:"update_available"`
	LastContact     time.Time        `json:"last_contact"`
	LastSync        *time.Time       `json:"last_sync"`
	Position        *deviceProgress  `json:"position"`
	Rejections      []deviceProgress `json:"rejections"`
}

func (s *Server) handleDeviceActivity(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	user := auth.UserFromContext(r.Context())
	if user == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	version := koplugin.PluginVersion()
	devices, err := s.readerActivity(r.Context(), user.ID, version)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not load device activity")
		return
	}
	rows, err := s.pool.Query(r.Context(), `SELECT t.id, t.book_id, coalesce(b.title, ''), t.device_key, t.source,
		t.status, t.response_bytes, t.duration_us, t.preparation_us, t.range_requested, t.range_start,
		t.interrupted, t.recorded_at FROM epub_transfers t LEFT JOIN books b ON b.id = t.book_id
		WHERE t.user_id = $1 ORDER BY t.recorded_at DESC, t.id DESC LIMIT 20`, user.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not load downloads")
		return
	}
	downloads, err := pgx.CollectRows(rows, pgx.RowToStructByPos[epubTransfer])
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not load downloads")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"plugin_version": version, "devices": devices, "downloads": downloads})
}

// Compare stable releases numerically; don't guess the ordering of custom builds.
func pluginBehind(installed, bundled string) bool {
	var versions [2][3]int
	for i, version := range []string{installed, bundled} {
		parts := strings.Split(version, ".")
		if len(parts) != 3 {
			return false
		}
		for j, part := range parts {
			v, err := strconv.Atoi(part)
			if err != nil || v < 0 {
				return false
			}
			versions[i][j] = v
		}
	}
	return slices.Compare(versions[0][:], versions[1][:]) < 0
}

func (s *Server) readerActivity(ctx context.Context, userID uuid.UUID, version string) ([]*readerActivity, error) {
	byKey := make(map[string]*readerActivity)
	rows, err := s.pool.Query(ctx, `SELECT device_key, client, version, last_contact, last_sync
		FROM device_activity WHERE user_id = $1`, userID)
	if err != nil {
		return nil, err
	}
	var d readerActivity
	_, err = pgx.ForEachRow(rows, []any{&d.Key, &d.Client, &d.Version, &d.LastContact, &d.LastSync}, func() error {
		device := d
		device.Rejections = []deviceProgress{}
		device.Unidentified = strings.HasPrefix(device.Key, "group:")
		device.UpdateAvailable = d.Client == "Spine plugin" && pluginBehind(d.Version, version)
		byKey[d.Key] = &device
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Bound the audit lookup regardless of library size. Never use the user's
	// global reading_progress row: another reader may have moved it since.
	rows, err = s.pool.Query(ctx, `SELECT left(e.device, 80), left(e.device_id, 129), e.accepted,
		e.book_id, coalesce(b.title, u.title_hint, ''), e.percentage, e.created_at, e.reject_reason
		FROM progress_events e LEFT JOIN books b ON b.id = e.book_id
		LEFT JOIN unlinked_kosync_progress u ON e.book_id IS NULL AND u.user_id = e.user_id
			AND u.document_hash = e.document_hash
		WHERE e.user_id = $1 AND e.document_hash <> 'manual'
		ORDER BY e.created_at DESC, e.id DESC LIMIT 512`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var name, id string
		var accepted bool
		var p deviceProgress
		if err := rows.Scan(&name, &id, &accepted, &p.BookID, &p.BookTitle, &p.Percentage, &p.At, &p.Reason); err != nil {
			return nil, err
		}
		key := readerKey(userID, id)
		if key == "" {
			key = "group:KOSync"
		}
		device := byKey[key]
		if device == nil {
			device = &readerActivity{Key: key, Unidentified: key == "group:KOSync", Rejections: []deviceProgress{}}
			byKey[key] = device
		}
		if device.Name == "" && !device.Unidentified {
			device.Name = strings.TrimSpace(name)
		}
		if p.At.After(device.LastContact) {
			device.LastContact = p.At
		}
		if accepted && device.Position == nil {
			device.Position = &p
			if device.LastSync == nil || p.At.After(*device.LastSync) {
				device.LastSync = &p.At
			}
		}
		if !accepted && len(device.Rejections) < 3 {
			device.Rejections = append(device.Rejections, p)
		}
	}
	devices := slices.SortedFunc(maps.Values(byKey), func(a, b *readerActivity) int {
		return b.LastContact.Compare(a.LastContact)
	})
	return append([]*readerActivity{}, devices[:min(32, len(devices))]...), rows.Err()
}
