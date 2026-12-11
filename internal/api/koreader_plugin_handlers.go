package api

import (
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/koplugin"
)

type koReaderPluginVersionResponse struct {
	Version string                `json:"version"`
	Files   []koplugin.PluginFile `json:"files"`
}

func (s *Server) handleKOReaderPluginVersion(w http.ResponseWriter, r *http.Request) {
	if auth.UserFromContext(r.Context()) == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	files, err := koplugin.PluginFiles()
	if err != nil {
		s.log.Error("load embedded koplugin files", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load plugin files")
		return
	}

	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, koReaderPluginVersionResponse{
		Version: koplugin.PluginVersion(),
		Files:   files,
	})
}

func (s *Server) handleKOReaderPluginFile(w http.ResponseWriter, r *http.Request) {
	if auth.UserFromContext(r.Context()) == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	name := chi.URLParam(r, "name")
	file, ok := koplugin.PluginFileByName(name)
	if !ok {
		writeError(w, http.StatusNotFound, "plugin file not found")
		return
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-SHA256", file.SHA256)
	w.Header().Set("Content-Length", strconv.Itoa(file.Size))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(file.Content)
}
