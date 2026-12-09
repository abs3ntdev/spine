package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/nullism/bqb"
	"github.com/riverqueue/river"

	"github.com/abs3ntdev/spine/internal/auth"
)

const adminHealthCheckTimeout = 5 * time.Second

type adminDBHealth struct {
	OK      bool   `json:"ok"`
	Version string `json:"version"`
	Error   string `json:"error,omitempty"`
}

type adminProwlarrHealth struct {
	Configured bool   `json:"configured"`
	OK         bool   `json:"ok"`
	Error      string `json:"error"`
}

type adminQBitHealth struct {
	Configured bool   `json:"configured"`
	OK         bool   `json:"ok"`
	Version    string `json:"version"`
	Error      string `json:"error"`
}

type adminHardcoverHealth struct {
	Configured bool   `json:"configured"`
	OK         bool   `json:"ok"`
	Username   string `json:"username"`
	Error      string `json:"error"`
}

type adminHealthResponse struct {
	Database    adminDBHealth        `json:"database"`
	Prowlarr    adminProwlarrHealth  `json:"prowlarr"`
	QBittorrent adminQBitHealth      `json:"qbittorrent"`
	Hardcover   adminHardcoverHealth `json:"hardcover"`
}

func (s *Server) handleAdminHealth(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := auth.UserFromContext(ctx)

	var (
		resp adminHealthResponse
		wg   sync.WaitGroup
	)

	// Database health check
	wg.Add(1)
	go func() {
		defer wg.Done()
		c, cancel := context.WithTimeout(ctx, adminHealthCheckTimeout)
		defer cancel()
		if s.pool == nil {
			resp.Database = adminDBHealth{OK: false, Error: "database pool not initialized"}
			return
		}
		var version string
		if err := s.pool.QueryRow(c, `SELECT version()`).Scan(&version); err != nil {
			resp.Database = adminDBHealth{OK: false, Error: err.Error()}
			return
		}
		resp.Database = adminDBHealth{OK: true, Version: version}
	}()

	// Prowlarr health check
	wg.Add(1)
	go func() {
		defer wg.Done()
		if s.prowlarr == nil || !s.prowlarr.Configured() {
			resp.Prowlarr = adminProwlarrHealth{Configured: false, OK: false, Error: ""}
			return
		}
		c, cancel := context.WithTimeout(ctx, adminHealthCheckTimeout)
		defer cancel()
		if err := s.prowlarr.Ping(c); err != nil {
			resp.Prowlarr = adminProwlarrHealth{Configured: true, OK: false, Error: err.Error()}
			return
		}
		resp.Prowlarr = adminProwlarrHealth{Configured: true, OK: true, Error: ""}
	}()

	// qBittorrent health check
	wg.Add(1)
	go func() {
		defer wg.Done()
		if s.qbit == nil || !s.qbit.Configured() {
			resp.QBittorrent = adminQBitHealth{Configured: false, OK: false, Version: "", Error: ""}
			return
		}
		c, cancel := context.WithTimeout(ctx, adminHealthCheckTimeout)
		defer cancel()
		version, err := s.qbit.Ping(c)
		if err != nil {
			resp.QBittorrent = adminQBitHealth{Configured: true, OK: false, Version: "", Error: err.Error()}
			return
		}
		resp.QBittorrent = adminQBitHealth{Configured: true, OK: true, Version: version, Error: ""}
	}()

	// Hardcover health check
	wg.Add(1)
	go func() {
		defer wg.Done()
		var tok string
		if user != nil && s.auth != nil {
			if decrypted, err := s.auth.DecryptHardcoverToken(user); err == nil && strings.TrimSpace(decrypted) != "" {
				tok = strings.TrimSpace(decrypted)
			}
		}
		if tok == "" && s.cfg != nil {
			tok = strings.TrimSpace(s.cfg.Hardcover.DefaultToken)
		}
		if s.hardcover == nil || tok == "" {
			resp.Hardcover = adminHardcoverHealth{Configured: false, OK: false, Username: "", Error: ""}
			return
		}
		c, cancel := context.WithTimeout(ctx, adminHealthCheckTimeout)
		defer cancel()
		username, err := s.hardcover.CheckToken(c, tok)
		if err != nil {
			resp.Hardcover = adminHardcoverHealth{Configured: true, OK: false, Username: "", Error: err.Error()}
			return
		}
		resp.Hardcover = adminHardcoverHealth{Configured: true, OK: true, Username: username, Error: ""}
	}()

	wg.Wait()
	writeJSON(w, http.StatusOK, resp)
}

type adminJobItem struct {
	ID          int64      `json:"id"`
	Kind        string     `json:"kind"`
	State       string     `json:"state"`
	Attempt     int        `json:"attempt"`
	MaxAttempts int        `json:"max_attempts"`
	CreatedAt   time.Time  `json:"created_at"`
	AttemptedAt *time.Time `json:"attempted_at,omitempty"`
	FinalizedAt *time.Time `json:"finalized_at,omitempty"`
	Errors      []string   `json:"errors"`
}

func (s *Server) handleAdminListJobs(w http.ResponseWriter, r *http.Request) {
	q, args, err := bqb.New(
		`SELECT id, kind, state::text, attempt, max_attempts, created_at, attempted_at, finalized_at,
		        array_to_json(COALESCE(errors, '{}'::jsonb[]))
		 FROM river_job
		 ORDER BY id DESC
		 LIMIT 50`,
	).ToPgsql()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to build list jobs query")
		return
	}

	rows, err := s.pool.Query(r.Context(), q, args...)
	if err != nil {
		s.log.Error("list river jobs", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to list jobs")
		return
	}
	defer rows.Close()

	jobsList := make([]adminJobItem, 0)
	for rows.Next() {
		var (
			item       adminJobItem
			errorsJSON []byte
		)
		if err := rows.Scan(
			&item.ID,
			&item.Kind,
			&item.State,
			&item.Attempt,
			&item.MaxAttempts,
			&item.CreatedAt,
			&item.AttemptedAt,
			&item.FinalizedAt,
			&errorsJSON,
		); err != nil {
			s.log.Error("scan river job row", "error", err)
			writeError(w, http.StatusInternalServerError, "failed to scan job row")
			return
		}
		item.Errors = decodeRiverAttemptErrors(errorsJSON)
		jobsList = append(jobsList, item)
	}
	if err := rows.Err(); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to iterate jobs")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"jobs": jobsList})
}

func decodeRiverAttemptErrors(raw []byte) []string {
	out := make([]string, 0)
	if len(raw) == 0 {
		return out
	}
	var entries []struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &entries); err != nil {
		return out
	}
	for _, entry := range entries {
		if msg := strings.TrimSpace(entry.Error); msg != "" {
			out = append(out, msg)
		}
	}
	return out
}

func (s *Server) handleAdminRetryJob(w http.ResponseWriter, r *http.Request) {
	if s.river == nil {
		writeError(w, http.StatusServiceUnavailable, "background job queue is unavailable")
		return
	}
	jobID, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "id")), 10, 64)
	if err != nil || jobID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid job id")
		return
	}

	if _, err := s.river.JobRetry(r.Context(), jobID); err != nil {
		if errors.Is(err, river.ErrNotFound) {
			writeError(w, http.StatusNotFound, "job not found")
			return
		}
		s.log.Error("retry river job", "job_id", jobID, "error", err)
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("failed to retry job: %v", err))
		return
	}

	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
