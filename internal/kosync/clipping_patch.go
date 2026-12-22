package kosync

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/library"
)

func (h *Handler) handlePatchClipping(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := auth.UserFromContext(ctx)
	if user == nil {
		writeErrorEnvelope(w, http.StatusUnauthorized, CodeUnauthorized, "Unauthorized")
		return
	}
	doc, id := chi.URLParam(r, "document"), chi.URLParam(r, "id")
	fail := func(status int, message string) {
		writeJSON(w, status, map[string]string{"message": message})
	}
	if ValidateDocument(doc) != nil || !ClippingIDRe.MatchString(id) {
		fail(http.StatusBadRequest, "Invalid clipping")
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
	var body map[string]any
	if err != nil || json.Unmarshal(raw, &body) != nil || body == nil {
		fail(http.StatusBadRequest, "Invalid request")
		return
	}
	note, err := parseOptionalString(body, "note", TextMaxBytes)
	revision, valid := asStrictUint(body["revision"], MaxSafeInt)
	if err != nil || note == nil || !valid {
		fail(http.StatusBadRequest, "Invalid note or revision")
		return
	}

	internalError := func(err error) {
		h.log.Error("patch clipping", "clipping_id", id, "user_id", user.ID, "error", err)
		fail(http.StatusInternalServerError, "internal error")
	}
	tx, bookID, linked, err := h.beginDocumentWrite(ctx, doc)
	if err != nil {
		internalError(err)
		return
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	var book *uuid.UUID
	if linked {
		book = &bookID
	}
	current, err := findExistingAnnotationTx(
		ctx,
		tx,
		user.ID,
		book,
		strings.ToLower(doc),
		id,
	)
	if err != nil {
		internalError(err)
		return
	}
	if current == nil || current.Deleted {
		fail(http.StatusNotFound, "Clipping not found")
		return
	}
	// A companion retry with the current revision is a read-only success.
	if current.Revision == revision && current.Note == *note {
		writeClippingNote(w, current.Note, revision)
		return
	}
	updated, err := library.ApplyAnnotationEdit(
		ctx,
		tx,
		current.Annotation,
		library.AnnotationEdit{Note: note, Revision: &revision},
	)
	if errors.Is(err, library.ErrAnnotationConflict) {
		fail(http.StatusConflict, "Clipping changed. Reload it and try again.")
		return
	}
	if err != nil {
		internalError(err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		internalError(err)
		return
	}
	writeClippingNote(w, updated.Note, updated.Revision)
}

func writeClippingNote(w http.ResponseWriter, note string, revision int64) {
	var value *string
	if note != "" {
		value = &note
	}
	writeJSON(w, http.StatusOK, map[string]any{"note": value, "revision": revision})
}
