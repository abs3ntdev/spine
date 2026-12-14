package kosync

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/library"
	"github.com/abs3ntdev/spine/internal/model"
)

const progressBatchMax = 20

func (h *Handler) handlePutProgressBatch(w http.ResponseWriter, r *http.Request) {
	var batch struct {
		Items []putProgressRequest `json:"items"`
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil || json.Unmarshal(body, &batch) != nil {
		writeErrorEnvelope(w, http.StatusForbidden, CodeProtocolError, "Invalid request body")
		return
	}
	if len(batch.Items) == 0 || len(batch.Items) > progressBatchMax {
		writeErrorEnvelope(w, http.StatusForbidden, CodeProtocolError, "Invalid items")
		return
	}
	for i := range batch.Items {
		req := &batch.Items[i]
		if err := ValidateDocument(req.Document); err != nil {
			writeErrorEnvelope(w, http.StatusForbidden, CodeDocumentError, err.Error())
			return
		}
		if req.Percentage == nil || *req.Percentage < 0 || *req.Percentage > 1 {
			writeErrorEnvelope(w, http.StatusForbidden, CodeProtocolError, "Invalid percentage")
			return
		}
		req.prepare()
		if req.containsNUL() {
			writeErrorEnvelope(w, http.StatusForbidden, CodeProtocolError, "Invalid item")
			return
		}
	}

	user := auth.UserFromContext(r.Context())
	results, err := h.writeProgress(r.Context(), user, batch.Items)
	if err != nil {
		h.log.Error("apply progress batch", "error", err, "user_id", user.ID)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}
	// The batch acknowledges processed requests, including guarded writes. Only
	// the legacy single PUT distinguishes a guard rejection on the wire.
	receipts := make([]progressReceipt, len(results))
	for i, result := range results {
		receipts[i] = result.progressReceipt
	}
	writeJSON(w, http.StatusOK, map[string]any{"accepted": len(receipts), "items": receipts})
}

// PostgreSQL text and jsonb cannot store U+0000, including in position
// fields and metadata hints that survive normalization.
func (req *putProgressRequest) containsNUL() bool {
	if p := req.position; p != nil && (strings.ContainsRune(p.XPath, 0) || strings.ContainsRune(p.Anchor, 0)) {
		return true
	}
	if h := req.hint; h != nil && (strings.ContainsRune(h.Title, 0) || strings.ContainsRune(h.Authors, 0)) {
		return true
	}
	return strings.ContainsRune(req.Progress, 0) || strings.ContainsRune(req.Device, 0) || strings.ContainsRune(req.DeviceID, 0)
}

func (h *Handler) writeProgress(
	ctx context.Context,
	user *model.User,
	items []putProgressRequest,
) ([]putProgressResponse, error) {
	type update struct {
		bookID     uuid.UUID
		percentage float64
	}
	updates := []update{}
	results := make([]putProgressResponse, 0, len(items))
	err := pgx.BeginFunc(ctx, h.pool, func(tx pgx.Tx) error {
		books, err := lockProgressDocuments(ctx, tx, items)
		if err != nil {
			return err
		}
		for _, req := range items {
			bookID := books[strings.ToLower(req.Document)]
			decision, err := h.applyProgress(ctx, tx, user.ID, bookID, req)
			if err != nil {
				return err
			}
			if bookID != nil && decision.TriggerHardcover && h.onProgressUpdated != nil {
				updates = append(updates, update{bookID: *bookID, percentage: decision.Percentage})
			}
			results = append(results, putProgressResponse{
				progressReceipt: progressReceipt{Document: req.Document, Timestamp: decision.Timestamp.Unix()},
				Accepted:        decision.Accepted,
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, u := range updates {
		h.onProgressUpdated(ctx, user, u.bookID, u.percentage)
	}
	return results, nil
}

// Lock all hashes before books, as in the link handler. Order each set
// independently: two batches can name the same books via different aliases.
func lockProgressDocuments(
	ctx context.Context,
	tx pgx.Tx,
	items []putProgressRequest,
) (map[string]*uuid.UUID, error) {
	books := make(map[string]*uuid.UUID, len(items))
	for _, req := range items {
		books[strings.ToLower(req.Document)] = nil
	}
	ids := []uuid.UUID{}
	for _, doc := range slices.Sorted(maps.Keys(books)) {
		if err := library.LockSyncHash(ctx, tx, doc); err != nil {
			return nil, err
		}
		id, found, err := resolveBookID(ctx, tx, doc)
		if err != nil {
			return nil, err
		}
		if found {
			books[doc] = &id
			ids = append(ids, id)
		}
	}
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	for _, id := range slices.Compact(ids) {
		if err := library.LockSyncBook(ctx, tx, id); err != nil {
			return nil, err
		}
	}
	return books, nil
}
