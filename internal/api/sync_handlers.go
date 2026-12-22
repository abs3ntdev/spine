package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/library"
)

func (s *Server) handleGetReadingLog(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	zone, err := time.LoadLocation(strings.TrimSpace(r.URL.Query().Get("timezone")))
	if err != nil || zone == time.Local {
		writeError(w, http.StatusBadRequest, "invalid timezone")
		return
	}
	now := time.Now().In(zone)
	year := now.Year()
	if rawYear := strings.TrimSpace(r.URL.Query().Get("year")); rawYear != "" {
		parsed, err := strconv.Atoi(rawYear)
		if err != nil || parsed < 1900 || parsed > 3000 {
			writeError(w, http.StatusBadRequest, "invalid year")
			return
		}
		year = parsed
	}

	logResp, err := s.library.GetReadingLog(
		r.Context(),
		user.ID,
		year,
		now,
	)
	if err != nil {
		s.log.Error("get reading log", "user_id", user.ID, "year", year, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load reading log")
		return
	}
	writeJSON(w, http.StatusOK, logResp)
}

func (s *Server) handleListBookAnnotations(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	bookID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid book id")
		return
	}

	anns, err := s.library.ListBookAnnotations(r.Context(), user.ID, bookID)
	if err != nil {
		if errors.Is(err, library.ErrBookNotFound) {
			writeError(w, http.StatusNotFound, "book not found")
			return
		}
		s.log.Error("list book annotations", "book_id", bookID, "user_id", user.ID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load annotations")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"annotations": anns})
}

func (s *Server) handleUpdateBookAnnotation(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	bookID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid book id")
		return
	}
	annID, err := uuid.Parse(chi.URLParam(r, "annId"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid annotation id")
		return
	}

	var req library.AnnotationEdit
	if !s.decodeAndValidate(w, r, &req) {
		return
	}
	if req.Note == nil && req.Color == nil {
		writeError(w, http.StatusBadRequest, "note or color is required")
		return
	}

	updated, err := s.library.UpdateBookAnnotation(
		r.Context(),
		user.ID,
		bookID,
		annID,
		req,
	)
	if err != nil {
		if errors.Is(err, library.ErrAnnotationConflict) {
			writeError(w, http.StatusConflict, "annotation changed; reload and try again")
			return
		}
		if errors.Is(err, library.ErrAnnotationNotFound) {
			writeError(w, http.StatusNotFound, "annotation not found")
			return
		}
		s.log.Error("update book annotation", "book_id", bookID, "annotation_id", annID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to update annotation")
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleDeleteBookAnnotation(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	bookID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid book id")
		return
	}
	annID, err := uuid.Parse(chi.URLParam(r, "annId"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid annotation id")
		return
	}

	if err := s.library.DeleteBookAnnotation(r.Context(), user.ID, bookID, annID); err != nil {
		if errors.Is(err, library.ErrAnnotationNotFound) {
			writeError(w, http.StatusNotFound, "annotation not found")
			return
		}
		s.log.Error("delete book annotation", "book_id", bookID, "annotation_id", annID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to delete annotation")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListBookBookmarks(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	bookID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid book id")
		return
	}

	bms, err := s.library.ListBookBookmarks(r.Context(), user.ID, bookID)
	if err != nil {
		if errors.Is(err, library.ErrBookNotFound) {
			writeError(w, http.StatusNotFound, "book not found")
			return
		}
		s.log.Error("list book bookmarks", "book_id", bookID, "user_id", user.ID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load bookmarks")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"bookmarks": bms})
}

func (s *Server) handleDeleteBookBookmark(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	bookID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid book id")
		return
	}
	bmID, err := uuid.Parse(chi.URLParam(r, "bmId"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid bookmark id")
		return
	}

	if err := s.library.DeleteBookBookmark(r.Context(), user.ID, bookID, bmID); err != nil {
		if errors.Is(err, library.ErrBookmarkNotFound) {
			writeError(w, http.StatusNotFound, "bookmark not found")
			return
		}
		s.log.Error("delete book bookmark", "book_id", bookID, "bookmark_id", bmID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to delete bookmark")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListBookSessions(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	bookID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid book id")
		return
	}

	sessions, summary, err := s.library.ListBookSessions(r.Context(), user.ID, bookID)
	if err != nil {
		if errors.Is(err, library.ErrBookNotFound) {
			writeError(w, http.StatusNotFound, "book not found")
			return
		}
		s.log.Error("list book sessions", "book_id", bookID, "user_id", user.ID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load reading sessions")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"sessions": sessions,
		"summary":  summary,
	})
}
