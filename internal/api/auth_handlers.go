package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nullism/bqb"

	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/hardcover"
	"github.com/abs3ntdev/spine/internal/model"
	"github.com/abs3ntdev/spine/koplugin"
)

type authStatusResponse struct {
	NeedsSetup bool        `json:"needs_setup"`
	User       *model.User `json:"user"`
}

func (s *Server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	hasUsers, err := s.auth.HasUsers(r.Context())
	if err != nil {
		s.log.Error("check auth status", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to check setup status")
		return
	}
	user := auth.UserFromContext(r.Context())
	writeJSON(w, http.StatusOK, authStatusResponse{
		NeedsSetup: !hasUsers,
		User:       user,
	})
}

type authSetupRequest struct {
	Username    string `json:"username" validate:"required,min=2,max=64"`
	DisplayName string `json:"display_name" validate:"max=120"`
	Password    string `json:"password" validate:"required,min=6,max=256"`
}

func (s *Server) handleAuthSetup(w http.ResponseWriter, r *http.Request) {
	hasUsers, err := s.auth.HasUsers(r.Context())
	if err != nil {
		s.log.Error("check existing users for setup", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to check setup state")
		return
	}
	if hasUsers {
		writeError(w, http.StatusConflict, "initial setup has already been completed")
		return
	}

	var req authSetupRequest
	if !s.decodeAndValidate(w, r, &req) {
		return
	}

	user, err := s.auth.CreateUser(r.Context(), auth.CreateUserParams{
		Username:       req.Username,
		DisplayName:    req.DisplayName,
		Password:       req.Password,
		Role:           model.RoleAdmin,
		KOSyncUsername: req.Username,
		KOSyncPassword: req.Password,
	})
	if err != nil {
		if errors.Is(err, auth.ErrUserExists) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		s.log.Error("create initial admin user", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to create admin user")
		return
	}

	sessionID, expiresAt, err := s.auth.CreateSession(r.Context(), user.ID)
	if err != nil {
		s.log.Error("create session after setup", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to create session")
		return
	}
	s.auth.SetSessionCookie(w, sessionID, expiresAt)

	writeJSON(w, http.StatusCreated, map[string]any{"user": user})
}

type authLoginRequest struct {
	Username string `json:"username" validate:"required"`
	Password string `json:"password" validate:"required"`
}

func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	var req authLoginRequest
	if !s.decodeAndValidate(w, r, &req) {
		return
	}

	user, err := s.auth.AuthenticatePassword(r.Context(), req.Username, req.Password)
	if err != nil {
		if errors.Is(err, auth.ErrInvalidCredentials) {
			writeError(w, http.StatusUnauthorized, "invalid username or password")
			return
		}
		s.log.Error("authenticate login", "error", err)
		writeError(w, http.StatusInternalServerError, "authentication failed")
		return
	}

	sessionID, expiresAt, err := s.auth.CreateSession(r.Context(), user.ID)
	if err != nil {
		s.log.Error("create login session", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to create session")
		return
	}
	s.auth.SetSessionCookie(w, sessionID, expiresAt)

	writeJSON(w, http.StatusOK, map[string]any{"user": user})
}

func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(auth.SessionCookieName); err == nil && c.Value != "" {
		if err := s.auth.DeleteSession(r.Context(), c.Value); err != nil {
			s.log.Warn("delete session on logout", "error", err)
		}
	}
	s.auth.ClearSessionCookie(w)
	w.WriteHeader(http.StatusNoContent)
}

type meResponse struct {
	User              *model.User `json:"user"`
	OPDSURL           string      `json:"opds_url"`
	OPDSPiccoURL      string      `json:"opds_picco_url"`
	KOSyncURL         string      `json:"kosync_url"`
	CrossPointURL     string      `json:"crosspoint_url"`
	KOReaderPluginURL string      `json:"koreader_plugin_url"`
}

func (s *Server) buildMeResponse(r *http.Request, user *model.User) meResponse {
	base := s.baseURL(r)
	tok := url.PathEscape(user.OPDSToken)
	return meResponse{
		User:              user,
		OPDSURL:           base + "/opds/t/" + tok,
		OPDSPiccoURL:      base + "/opds/t/" + tok + "/picco",
		KOSyncURL:         base + "/kosync",
		CrossPointURL:     base,
		KOReaderPluginURL: base,
	}
}

func (s *Server) handleGetMe(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	writeJSON(w, http.StatusOK, s.buildMeResponse(r, user))
}

type downloadKOPluginRequest struct {
	KOSyncPassword string `json:"kosync_password"`
}

func (s *Server) handleDownloadKOPlugin(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	var password string
	if r.Method == http.MethodPost && r.Body != nil {
		var req downloadKOPluginRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid JSON: %v", err))
			return
		}
		password = strings.TrimSpace(req.KOSyncPassword)
	}

	base := s.baseURL(r)
	opdsURL := base + "/opds/t/" + url.PathEscape(user.OPDSToken)
	zipBytes, err := koplugin.BuildZip(base, opdsURL, user.KOSyncUsername, password)
	if err != nil {
		s.log.Error("build spine.koplugin.zip", "user_id", user.ID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to build KOReader plugin zip")
		return
	}

	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="spine.koplugin.zip"`)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(zipBytes)
}

type updateMeRequest struct {
	DisplayName    *string `json:"display_name" validate:"omitempty,min=1,max=120"`
	Password       *string `json:"password" validate:"omitempty,min=6,max=256"`
	KOSyncUsername *string `json:"kosync_username" validate:"omitempty,min=2,max=64"`
	KOSyncPassword *string `json:"kosync_password" validate:"omitempty,min=4,max=256"`
	HardcoverToken *string `json:"hardcover_token"`
}

func (s *Server) handleUpdateMe(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	var req updateMeRequest
	if !s.decodeAndValidate(w, r, &req) {
		return
	}

	updated, err := s.auth.UpdateProfile(r.Context(), user.ID, auth.UpdateProfileParams{
		DisplayName:    req.DisplayName,
		Password:       req.Password,
		KOSyncUsername: req.KOSyncUsername,
		KOSyncPassword: req.KOSyncPassword,
		HardcoverToken: req.HardcoverToken,
	})
	if err != nil {
		if errors.Is(err, auth.ErrUserExists) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		s.log.Error("update user profile", "user_id", user.ID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to update profile")
		return
	}

	writeJSON(w, http.StatusOK, s.buildMeResponse(r, updated))
}

func (s *Server) handleRotateOPDSToken(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	newTok, err := s.auth.RotateOPDSToken(r.Context(), user.ID)
	if err != nil {
		s.log.Error("rotate opds token", "user_id", user.ID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to rotate OPDS token")
		return
	}
	userCopy := *user
	userCopy.OPDSToken = newTok
	writeJSON(w, http.StatusOK, s.buildMeResponse(r, &userCopy))
}

type hardcoverStatusResponse struct {
	Connected bool   `json:"connected"`
	Username  string `json:"username,omitempty"`
	Error     string `json:"error,omitempty"`
}

func (s *Server) handleHardcoverStatus(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	token, err := s.auth.DecryptHardcoverToken(user)
	if err != nil {
		writeJSON(w, http.StatusOK, hardcoverStatusResponse{
			Connected: false,
			Error:     "stored Hardcover token could not be decrypted; please re-save it",
		})
		return
	}
	if token == "" {
		writeJSON(w, http.StatusOK, hardcoverStatusResponse{Connected: false})
		return
	}
	if s.hardcover == nil {
		writeJSON(w, http.StatusOK, hardcoverStatusResponse{
			Connected: false,
			Error:     "Hardcover client is unavailable",
		})
		return
	}
	username, err := s.hardcover.CheckToken(r.Context(), token)
	if err != nil {
		writeJSON(w, http.StatusOK, hardcoverStatusResponse{
			Connected: false,
			Error:     err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, hardcoverStatusResponse{
		Connected: true,
		Username:  username,
	})
}

func (s *Server) handleHardcoverImportStatus(w http.ResponseWriter, r *http.Request) {
	if s.hardcover == nil {
		writeError(w, http.StatusServiceUnavailable, "Hardcover client not configured")
		return
	}
	user := auth.UserFromContext(r.Context())
	token, err := s.auth.DecryptHardcoverToken(user)
	if err != nil || token == "" {
		writeError(w, http.StatusBadRequest, "connect your Hardcover API token in Settings first")
		return
	}

	states, err := s.hardcover.GetUserReadingStates(r.Context(), token)
	if err != nil {
		s.log.Warn("hardcover get reading states failed", "user_id", user.ID, "error", err)
		writeError(w, http.StatusBadGateway, fmt.Sprintf("Hardcover status import failed: %v", err))
		return
	}

	if len(states) == 0 {
		writeJSON(w, http.StatusOK, map[string]int{
			"matched": 0,
			"updated": 0,
			"skipped": 0,
		})
		return
	}

	hcIDSet := make(map[int64]struct{}, len(states))
	hcIDs := make([]int64, 0, len(states))
	for _, st := range states {
		if _, exists := hcIDSet[st.BookID]; !exists {
			hcIDSet[st.BookID] = struct{}{}
			hcIDs = append(hcIDs, st.BookID)
		}
	}

	type localBookInfo struct {
		ID        uuid.UUID
		PageCount *int
	}
	bookByHC := make(map[int64]localBookInfo)
	lookupQ, lookupArgs, err := bqb.New(
		`SELECT hardcover_id, id, page_count FROM books WHERE hardcover_id = ANY(?)`,
		pgtype.FlatArray[int64](hcIDs),
	).ToPgsql()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to build hardcover lookup query")
		return
	}
	rows, err := s.pool.Query(r.Context(), lookupQ, lookupArgs...)
	if err != nil {
		s.log.Error("lookup books for hardcover status import", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to lookup library books")
		return
	}
	for rows.Next() {
		var hcID int64
		var info localBookInfo
		if scanErr := rows.Scan(&hcID, &info.ID, &info.PageCount); scanErr != nil {
			rows.Close()
			writeError(w, http.StatusInternalServerError, "failed to scan library books")
			return
		}
		bookByHC[hcID] = info
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		writeError(w, http.StatusInternalServerError, "failed to read library books")
		return
	}
	rows.Close()

	now := time.Now().UTC()
	matched, updated, skipped := 0, 0, 0
	seenBooks := make(map[uuid.UUID]struct{})

	for _, st := range states {
		localBook, ok := bookByHC[st.BookID]
		if !ok {
			continue
		}
		if _, already := seenBooks[localBook.ID]; already {
			continue
		}
		seenBooks[localBook.ID] = struct{}{}
		matched++

		var (
			status     string
			percentage float64
			startedAt  *time.Time
			finishedAt *time.Time
		)

		switch st.StatusID {
		case hardcover.StatusRead:
			status = model.ProgressStatusFinished
			percentage = 1.0
			finishedAt = st.FinishedAt
			if finishedAt == nil {
				t := now
				finishedAt = &t
			}
			startedAt = st.StartedAt
			if startedAt == nil {
				t := *finishedAt
				startedAt = &t
			}
		case hardcover.StatusCurrentlyReading:
			status = model.ProgressStatusReading
			pages := st.PageCount
			if pages == nil || *pages <= 0 {
				pages = localBook.PageCount
			}
			if st.ProgressPages != nil && pages != nil && *pages > 0 {
				percentage = float64(*st.ProgressPages) / float64(*pages)
			} else {
				percentage = 0.05
			}
			if percentage < 0.05 {
				percentage = 0.05
			}
			if percentage > 0.94 {
				percentage = 0.94
			}
			startedAt = st.StartedAt
			if startedAt == nil {
				t := now
				startedAt = &t
			}
		default:
			skipped++
			continue
		}

		upQ, upArgs, err := bqb.New(
			`INSERT INTO reading_progress (
				user_id, book_id, percentage, progress_locator, device, device_id,
				status, started_at, finished_at, updated_at
			 ) SELECT ?, id, ?, '', 'Hardcover Import', 'hardcover', ?, ?, ?, clock_timestamp()
			 FROM books WHERE id = ? FOR NO KEY UPDATE
			 ON CONFLICT (user_id, book_id) DO UPDATE SET
				percentage = EXCLUDED.percentage,
				progress_locator = '', position_json = NULL,
				spine_index = NULL, char_offset = NULL, true_percentage = NULL,
				chapter_title = '', context_snippet = '',
				device = EXCLUDED.device,
				device_id = EXCLUDED.device_id,
				status = EXCLUDED.status,
				started_at = COALESCE(reading_progress.started_at, EXCLUDED.started_at),
				finished_at = EXCLUDED.finished_at,
				updated_at = EXCLUDED.updated_at
			 WHERE reading_progress.status = ?`,
			user.ID, percentage, status, startedAt, finishedAt, localBook.ID,
			model.ProgressStatusUnread,
		).ToPgsql()
		if err != nil {
			s.log.Error("build hardcover status import upsert", "book_id", localBook.ID, "error", err)
			writeError(w, http.StatusInternalServerError, "failed to build progress import query")
			return
		}

		tag, err := s.pool.Exec(r.Context(), upQ, upArgs...)
		if err != nil {
			s.log.Error("upsert hardcover imported progress", "book_id", localBook.ID, "error", err)
			writeError(w, http.StatusInternalServerError, "failed to import reading progress")
			return
		}
		if tag.RowsAffected() > 0 {
			updated++
		} else {
			skipped++
		}
	}

	writeJSON(w, http.StatusOK, map[string]int{
		"matched": matched,
		"updated": updated,
		"skipped": skipped,
	})
}

func (s *Server) handleAdminListUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.auth.ListUsers(r.Context())
	if err != nil {
		s.log.Error("list users", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to list users")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": users})
}

type adminCreateUserRequest struct {
	Username       string `json:"username" validate:"required,min=2,max=64"`
	DisplayName    string `json:"display_name" validate:"max=120"`
	Password       string `json:"password" validate:"required,min=6,max=256"`
	Role           string `json:"role" validate:"omitempty,oneof=admin member"`
	KOSyncUsername string `json:"kosync_username" validate:"omitempty,min=2,max=64"`
	KOSyncPassword string `json:"kosync_password" validate:"omitempty,min=4,max=256"`
}

func (s *Server) handleAdminCreateUser(w http.ResponseWriter, r *http.Request) {
	var req adminCreateUserRequest
	if !s.decodeAndValidate(w, r, &req) {
		return
	}

	user, err := s.auth.CreateUser(r.Context(), auth.CreateUserParams{
		Username:       req.Username,
		DisplayName:    req.DisplayName,
		Password:       req.Password,
		Role:           req.Role,
		KOSyncUsername: req.KOSyncUsername,
		KOSyncPassword: req.KOSyncPassword,
	})
	if err != nil {
		if errors.Is(err, auth.ErrUserExists) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		s.log.Error("admin create user", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to create user")
		return
	}
	writeJSON(w, http.StatusCreated, user)
}

func (s *Server) handleAdminDeleteUser(w http.ResponseWriter, r *http.Request) {
	currentUser := auth.UserFromContext(r.Context())
	targetID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid user id")
		return
	}
	if targetID == currentUser.ID {
		writeError(w, http.StatusBadRequest, "cannot delete your own account")
		return
	}
	if err := s.auth.DeleteUser(r.Context(), targetID); err != nil {
		if errors.Is(err, auth.ErrUserNotFound) {
			writeError(w, http.StatusNotFound, "user not found")
			return
		}
		s.log.Error("admin delete user", "target_id", targetID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to delete user")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
