package kosync

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/abs3ntdev/spine/internal/auth"
)

type documentItem struct {
	Document string `json:"document"`
	Filename string `json:"filename"`
	DocumentHint
}

func (d *documentItem) normalize() bool {
	d.Document = strings.ToLower(d.Document)
	for _, field := range []*string{&d.Filename, &d.Title, &d.Authors} {
		*field = strings.TrimSpace(*field)
		if len(*field) > HintMax || strings.ContainsRune(*field, 0) {
			return false
		}
	}
	return d.Filename != ""
}

const upsertDocumentHint = `
INSERT INTO document_hints AS h (user_id, document_hash, filename, title, authors)
VALUES ($1, $2, $3, nullif($4,''), nullif($5,''))
ON CONFLICT (user_id, document_hash) DO UPDATE SET
    filename = excluded.filename,
    title = coalesce(excluded.title, h.title),
    authors = coalesce(excluded.authors, h.authors)
WHERE h.filename <> excluded.filename
   OR (excluded.title IS NOT NULL AND h.title IS DISTINCT FROM excluded.title)
   OR (excluded.authors IS NOT NULL AND h.authors IS DISTINCT FROM excluded.authors)`

func (h *Handler) handlePutDocuments(w http.ResponseWriter, r *http.Request) {
	reject := func(code int, message string) {
		writeErrorEnvelope(
			w,
			http.StatusForbidden,
			code,
			message,
		)
	}
	var batch struct {
		Items []documentItem `json:"items"`
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 256<<10))
	invalidBody := err != nil || !utf8.Valid(body)
	if invalidBody || json.Unmarshal(body, &batch) != nil {
		reject(CodeProtocolError, "Invalid request body")
		return
	}
	if len(batch.Items) == 0 || len(batch.Items) > BatchMax {
		reject(CodeProtocolError, "Invalid items")
		return
	}
	for i := range batch.Items {
		item := &batch.Items[i]
		if !SessionDocRe.MatchString(item.Document) {
			reject(CodeDocumentError, "Invalid document")
			return
		}
		if !item.normalize() {
			reject(CodeProtocolError, "Invalid metadata")
			return
		}
	}

	// Lock hashes in a consistent order while preserving updates to the same hash.
	slices.SortStableFunc(batch.Items, func(a, b documentItem) int {
		return strings.Compare(a.Document, b.Document)
	})
	user := auth.UserFromContext(r.Context())
	var writes pgx.Batch
	for _, item := range batch.Items {
		writes.Queue(
			upsertDocumentHint,
			user.ID,
			item.Document,
			item.Filename,
			item.Title,
			item.Authors,
		)
	}
	// SendBatch uses one implicit transaction. Acknowledge all inputs, even replays.
	if err := h.pool.SendBatch(r.Context(), &writes).Close(); err != nil {
		h.companionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{"until": time.Now().Unix(), "accepted": int64(len(batch.Items))})
}
