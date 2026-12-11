package auth

import (
	"context"
	"crypto/md5"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nullism/bqb"

	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/crypto"
	"github.com/abs3ntdev/spine/internal/model"
)

const (
	SessionCookieName = "spine_session"
)

var (
	ErrInvalidCredentials = errors.New("invalid credentials")
	ErrUserNotFound       = errors.New("user not found")
	ErrUserExists         = errors.New("username or kosync username already exists")
	ErrUnauthorized       = errors.New("unauthorized")
	ErrForbidden          = errors.New("forbidden")
	ErrSetupCompleted     = errors.New("initial setup already completed")
)

type Service struct {
	pool *pgxpool.Pool
	box  *crypto.Box
	cfg  config.AuthConfig
	log  *slog.Logger
}

func NewService(pool *pgxpool.Pool, box *crypto.Box, cfg config.AuthConfig, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{
		pool: pool,
		box:  box,
		cfg:  cfg,
		log:  log.With("component", "auth"),
	}
}

type CreateUserParams struct {
	Username       string
	DisplayName    string
	Password       string
	Role           string
	KOSyncUsername string
	KOSyncPassword string
}

type UpdateProfileParams struct {
	DisplayName    *string
	Password       *string
	KOSyncUsername *string
	KOSyncPassword *string
	HardcoverToken *string // nil = unchanged, empty string = clear, non-empty = encrypt & store
}

// MD5Hex returns the lowercase hexadecimal MD5 digest of s (used by KOReader KOSync).
func MD5Hex(s string) string {
	sum := md5.Sum([]byte(s))
	return fmt.Sprintf("%x", sum)
}

// EnsureBootstrapAdmin creates an initial admin account if zero users exist and
// bootstrap credentials are provided in config.
func (s *Service) EnsureBootstrapAdmin(ctx context.Context) error {
	has, err := s.HasUsers(ctx)
	if err != nil {
		return fmt.Errorf("check existing users: %w", err)
	}
	if has {
		return nil
	}

	username := strings.TrimSpace(s.cfg.BootstrapUsername)
	password := s.cfg.BootstrapPassword
	if username == "" && password == "" {
		return nil
	}
	if username == "" || strings.TrimSpace(password) == "" {
		return errors.New("bootstrap requires both a username and a password")
	}
	switch strings.ToLower(strings.TrimSpace(password)) {
	case "change-me", "changeme", "change_me", "password", "admin":
		return errors.New("replace the placeholder bootstrap password or leave both bootstrap settings empty")
	}

	u, err := s.CreateInitialAdmin(ctx, CreateUserParams{Username: username, Password: password})
	if err != nil {
		if errors.Is(err, ErrSetupCompleted) {
			return nil
		}
		return fmt.Errorf("create bootstrap admin: %w", err)
	}

	s.log.Info("created bootstrap admin user", "user_id", u.ID, "username", u.Username)
	return nil
}

// HasUsers reports whether at least one user exists in the database.
func (s *Service) HasUsers(ctx context.Context) (bool, error) {
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM users)`).Scan(&exists); err != nil {
		return false, fmt.Errorf("query users exist: %w", err)
	}
	return exists, nil
}

// CreateInitialAdmin is shared by web setup and startup bootstrap. Earlier
// HasUsers checks only avoid hashing passwords on already configured servers.
func (s *Service) CreateInitialAdmin(ctx context.Context, p CreateUserParams) (*model.User, error) {
	p.Role = model.RoleAdmin
	return s.createUser(ctx, p, true)
}

// CreateUser inserts a new user account and seeds their default shelves.
func (s *Service) CreateUser(ctx context.Context, p CreateUserParams) (*model.User, error) {
	return s.createUser(ctx, p, false)
}

// The unique indexes cover each column separately. Serialize identity writes
// before checking either namespace (or the empty table) in a fresh snapshot.
func lockUsernames(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `LOCK TABLE users IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return fmt.Errorf("lock usernames: %w", err)
	}
	return nil
}

func checkUsernames(ctx context.Context, tx pgx.Tx, except *uuid.UUID, names ...string) error {
	var taken bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM users WHERE id IS DISTINCT FROM $1
		AND (username = ANY($2) OR kosync_username = ANY($2))
	)`, except, names).Scan(&taken)
	if err != nil {
		return fmt.Errorf("check usernames: %w", err)
	}
	if taken {
		return ErrUserExists
	}
	return nil
}

func (s *Service) createUser(ctx context.Context, p CreateUserParams, initial bool) (*model.User, error) {
	username := strings.TrimSpace(p.Username)
	if username == "" {
		return nil, errors.New("username is required")
	}
	if p.Password == "" {
		return nil, errors.New("password is required")
	}

	displayName := strings.TrimSpace(p.DisplayName)
	if displayName == "" {
		displayName = username
	}
	role := strings.TrimSpace(p.Role)
	if role == "" {
		role = model.RoleMember
	}
	if role != model.RoleAdmin && role != model.RoleMember {
		return nil, fmt.Errorf("invalid role %q", role)
	}
	kosyncUsername := strings.TrimSpace(p.KOSyncUsername)
	if kosyncUsername == "" {
		kosyncUsername = username
	}
	kosyncPassword := p.KOSyncPassword
	if kosyncPassword == "" {
		kosyncPassword = p.Password
	}

	passwordHash, err := crypto.HashPassword(p.Password)
	if err != nil {
		return nil, fmt.Errorf("hash password: %w", err)
	}
	kosyncKeyHash, err := crypto.HashPassword(MD5Hex(kosyncPassword))
	if err != nil {
		return nil, fmt.Errorf("hash kosync key: %w", err)
	}
	opdsToken, err := crypto.GenerateToken(24)
	if err != nil {
		return nil, fmt.Errorf("generate opds token: %w", err)
	}

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if err := lockUsernames(ctx, tx); err != nil {
		return nil, err
	}
	if initial {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM users)`).Scan(&exists); err != nil {
			return nil, fmt.Errorf("check setup state: %w", err)
		}
		if exists {
			return nil, ErrSetupCompleted
		}
	} else if err := checkUsernames(ctx, tx, nil, username, kosyncUsername); err != nil {
		return nil, err
	}

	q, args, err := bqb.New(
		`INSERT INTO users (username, display_name, password_hash, role, kosync_username, kosync_key_hash, opds_token)
		 VALUES (?, ?, ?, ?, ?, ?, ?)
		 RETURNING id, username, display_name, password_hash, role, kosync_username, kosync_key_hash,
		           opds_token, hardcover_token_enc, hardcover_token_updated_at, created_at, updated_at`,
		username, displayName, passwordHash, role, kosyncUsername, kosyncKeyHash, opdsToken,
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build insert user query: %w", err)
	}

	user, err := scanUser(tx.QueryRow(ctx, q, args...))
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return nil, ErrUserExists
		}
		return nil, fmt.Errorf("insert user: %w", err)
	}

	if err := createDefaultShelvesTx(ctx, tx, user.ID); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit create user tx: %w", err)
	}

	return user, nil
}

// CreateDefaultShelves creates the default starter shelves for a user if not already present.
func (s *Service) CreateDefaultShelves(ctx context.Context, userID uuid.UUID) error {
	return createDefaultShelvesTx(ctx, s.pool, userID)
}

type execer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

func createDefaultShelvesTx(ctx context.Context, db execer, userID uuid.UUID) error {
	defaults := []struct {
		name string
		slug string
	}{
		{name: "Currently Reading", slug: "currently-reading"},
		{name: "Kobo", slug: "kobo"},
		{name: "Picco", slug: "picco"},
	}

	for _, sh := range defaults {
		q, args, err := bqb.New(
			`INSERT INTO shelves (owner_user_id, name, slug, is_shared)
			 VALUES (?, ?, ?, FALSE)
			 ON CONFLICT (owner_user_id, slug) DO NOTHING`,
			userID, sh.name, sh.slug,
		).ToPgsql()
		if err != nil {
			return fmt.Errorf("build default shelf query: %w", err)
		}
		if _, err := db.Exec(ctx, q, args...); err != nil {
			return fmt.Errorf("create default shelf %q: %w", sh.name, err)
		}
	}
	return nil
}

// GetUserByID fetches a user by UUID.
func (s *Service) GetUserByID(ctx context.Context, id uuid.UUID) (*model.User, error) {
	q, args, err := bqb.New(
		`SELECT id, username, display_name, password_hash, role, kosync_username, kosync_key_hash,
		        opds_token, hardcover_token_enc, hardcover_token_updated_at, created_at, updated_at
		 FROM users WHERE id = ?`,
		id,
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build get user query: %w", err)
	}
	u, err := scanUser(s.pool.QueryRow(ctx, q, args...))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrUserNotFound
		}
		return nil, fmt.Errorf("get user by id: %w", err)
	}
	return u, nil
}

// GetUserByUsername fetches a user by username.
func (s *Service) GetUserByUsername(ctx context.Context, username string) (*model.User, error) {
	q, args, err := bqb.New(
		`SELECT id, username, display_name, password_hash, role, kosync_username, kosync_key_hash,
		        opds_token, hardcover_token_enc, hardcover_token_updated_at, created_at, updated_at
		 FROM users WHERE username = ?`,
		strings.TrimSpace(username),
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build get user by username query: %w", err)
	}
	u, err := scanUser(s.pool.QueryRow(ctx, q, args...))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrUserNotFound
		}
		return nil, fmt.Errorf("get user by username: %w", err)
	}
	return u, nil
}

// ListUsers returns all users ordered by creation time.
func (s *Service) ListUsers(ctx context.Context) ([]model.User, error) {
	q, args, err := bqb.New(
		`SELECT id, username, display_name, password_hash, role, kosync_username, kosync_key_hash,
		        opds_token, hardcover_token_enc, hardcover_token_updated_at, created_at, updated_at
		 FROM users ORDER BY created_at ASC`,
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build list users query: %w", err)
	}

	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	defer rows.Close()

	users := make([]model.User, 0)
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, fmt.Errorf("scan user: %w", err)
		}
		users = append(users, *u)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate users: %w", err)
	}
	return users, nil
}

// DeleteUser removes a user by ID.
func (s *Service) DeleteUser(ctx context.Context, id uuid.UUID) error {
	q, args, err := bqb.New(`DELETE FROM users WHERE id = ?`, id).ToPgsql()
	if err != nil {
		return fmt.Errorf("build delete user query: %w", err)
	}
	tag, err := s.pool.Exec(ctx, q, args...)
	if err != nil {
		return fmt.Errorf("delete user: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrUserNotFound
	}
	return nil
}

// UpdateProfile updates user profile, credentials, and/or Hardcover token.
func (s *Service) UpdateProfile(ctx context.Context, userID uuid.UUID, p UpdateProfileParams) (*model.User, error) {
	q := bqb.New(`UPDATE users SET updated_at = NOW()`)

	if p.DisplayName != nil {
		q.Comma(`display_name = ?`, strings.TrimSpace(*p.DisplayName))
	}
	if p.Password != nil && *p.Password != "" {
		hash, err := crypto.HashPassword(*p.Password)
		if err != nil {
			return nil, fmt.Errorf("hash password: %w", err)
		}
		q.Comma(`password_hash = ?`, hash)
	}
	var kosyncUsername string
	if p.KOSyncUsername != nil {
		kosyncUsername = strings.TrimSpace(*p.KOSyncUsername)
		if kosyncUsername != "" {
			q.Comma(`kosync_username = ?`, kosyncUsername)
		}
	}
	if p.KOSyncPassword != nil && *p.KOSyncPassword != "" {
		kh, err := crypto.HashPassword(MD5Hex(*p.KOSyncPassword))
		if err != nil {
			return nil, fmt.Errorf("hash kosync key: %w", err)
		}
		q.Comma(`kosync_key_hash = ?`, kh)
	}
	if p.HardcoverToken != nil {
		tok := strings.TrimSpace(*p.HardcoverToken)
		if tok == "" {
			q.Comma(`hardcover_token_enc = NULL`)
			q.Comma(`hardcover_token_updated_at = NULL`)
		} else {
			enc, err := s.box.Encrypt(tok)
			if err != nil {
				return nil, fmt.Errorf("encrypt hardcover token: %w", err)
			}
			q.Comma(`hardcover_token_enc = ?`, enc)
			q.Comma(`hardcover_token_updated_at = NOW()`)
		}
	}

	q.Space(`WHERE id = ?`, userID)
	q.Space(`RETURNING id, username, display_name, password_hash, role, kosync_username, kosync_key_hash,
	         opds_token, hardcover_token_enc, hardcover_token_updated_at, created_at, updated_at`)

	sqlStr, args, err := q.ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build update profile query: %w", err)
	}

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return nil, fmt.Errorf("begin profile update: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if kosyncUsername != "" {
		if err := lockUsernames(ctx, tx); err != nil {
			return nil, err
		}
		if err := checkUsernames(ctx, tx, &userID, kosyncUsername); err != nil {
			return nil, err
		}
	}

	u, err := scanUser(tx.QueryRow(ctx, sqlStr, args...))
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return nil, ErrUserExists
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrUserNotFound
		}
		return nil, fmt.Errorf("update profile: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit profile update: %w", err)
	}
	return u, nil
}

// RotateOPDSToken replaces the user's OPDS token with a fresh random token.
func (s *Service) RotateOPDSToken(ctx context.Context, userID uuid.UUID) (string, error) {
	token, err := crypto.GenerateToken(24)
	if err != nil {
		return "", fmt.Errorf("generate opds token: %w", err)
	}
	q, args, err := bqb.New(
		`UPDATE users SET opds_token = ?, updated_at = NOW() WHERE id = ?`,
		token, userID,
	).ToPgsql()
	if err != nil {
		return "", fmt.Errorf("build rotate opds token query: %w", err)
	}
	tag, err := s.pool.Exec(ctx, q, args...)
	if err != nil {
		return "", fmt.Errorf("rotate opds token: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return "", ErrUserNotFound
	}
	return token, nil
}

// DecryptHardcoverToken decrypts a user's stored Hardcover API token.
// Returns ("", nil) if the user has no token stored.
func (s *Service) DecryptHardcoverToken(user *model.User) (string, error) {
	if user == nil || len(user.HardcoverTokenEnc) == 0 {
		return "", nil
	}
	tok, err := s.box.Decrypt(user.HardcoverTokenEnc)
	if err != nil {
		return "", fmt.Errorf("decrypt hardcover token: %w", err)
	}
	return tok, nil
}

// AuthenticatePassword verifies a web login username and password.
func (s *Service) AuthenticatePassword(ctx context.Context, username, password string) (*model.User, error) {
	u, err := s.GetUserByUsername(ctx, username)
	if err != nil {
		if errors.Is(err, ErrUserNotFound) {
			return nil, ErrInvalidCredentials
		}
		return nil, err
	}
	ok, err := crypto.VerifyPassword(password, u.PasswordHash)
	if err != nil || !ok {
		return nil, ErrInvalidCredentials
	}
	return u, nil
}

// AuthenticateKOSync verifies KOReader x-auth-user and x-auth-key (MD5 hex of device password).
func (s *Service) AuthenticateKOSync(ctx context.Context, username, authKeyMD5 string) (*model.User, error) {
	username = strings.TrimSpace(username)
	authKeyMD5 = strings.ToLower(strings.TrimSpace(authKeyMD5))
	if username == "" || authKeyMD5 == "" {
		return nil, ErrInvalidCredentials
	}

	q, args, err := bqb.New(
		`SELECT id, username, display_name, password_hash, role, kosync_username, kosync_key_hash,
		        opds_token, hardcover_token_enc, hardcover_token_updated_at, created_at, updated_at
		 FROM users WHERE kosync_username = ?`,
		username,
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build kosync lookup query: %w", err)
	}

	u, err := scanUser(s.pool.QueryRow(ctx, q, args...))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrInvalidCredentials
		}
		return nil, fmt.Errorf("lookup kosync user: %w", err)
	}

	ok, err := crypto.VerifyPassword(authKeyMD5, u.KOSyncKeyHash)
	if err != nil || !ok {
		return nil, ErrInvalidCredentials
	}
	return u, nil
}

// AuthenticateOPDSToken resolves a user from their unique OPDS catalog token.
func (s *Service) AuthenticateOPDSToken(ctx context.Context, token string) (*model.User, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, ErrInvalidCredentials
	}

	q, args, err := bqb.New(
		`SELECT id, username, display_name, password_hash, role, kosync_username, kosync_key_hash,
		        opds_token, hardcover_token_enc, hardcover_token_updated_at, created_at, updated_at
		 FROM users WHERE opds_token = ?`,
		token,
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build opds token lookup query: %w", err)
	}

	u, err := scanUser(s.pool.QueryRow(ctx, q, args...))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrInvalidCredentials
		}
		return nil, fmt.Errorf("lookup opds token user: %w", err)
	}
	return u, nil
}

// AuthenticateBasic authenticates HTTP Basic Auth credentials for OPDS clients,
// accepting a web or KOSync credential pair only if the name identifies one account.
func (s *Service) AuthenticateBasic(ctx context.Context, username, password string) (*model.User, error) {
	username = strings.TrimSpace(username)
	if username == "" || password == "" {
		return nil, ErrInvalidCredentials
	}

	q, args, err := bqb.New(
		`SELECT id, username, display_name, password_hash, role, kosync_username, kosync_key_hash,
		        opds_token, hardcover_token_enc, hardcover_token_updated_at, created_at, updated_at
		 FROM users WHERE username = ? OR kosync_username = ?`,
		username, username,
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build basic auth lookup query: %w", err)
	}

	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("lookup basic auth user: %w", err)
	}
	u, err := pgx.CollectExactlyOneRow(rows, func(row pgx.CollectableRow) (*model.User, error) {
		return scanUser(row)
	})
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, pgx.ErrTooManyRows) {
		return nil, ErrInvalidCredentials
	}
	if err != nil {
		return nil, fmt.Errorf("scan basic auth user: %w", err)
	}

	if username == u.Username {
		if ok, err := crypto.VerifyPassword(password, u.PasswordHash); err == nil && ok {
			return u, nil
		}
	}
	if username == u.KOSyncUsername {
		if ok, err := crypto.VerifyPassword(MD5Hex(password), u.KOSyncKeyHash); err == nil && ok {
			return u, nil
		}
	}
	return nil, ErrInvalidCredentials
}

// CreateSession creates a persistent session record for a user.
func (s *Service) CreateSession(ctx context.Context, userID uuid.UUID) (string, time.Time, error) {
	sessionID, err := crypto.GenerateToken(32)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("generate session token: %w", err)
	}
	ttlHours := s.cfg.SessionTTLHours
	if ttlHours <= 0 {
		ttlHours = 720
	}
	expiresAt := time.Now().UTC().Add(time.Duration(ttlHours) * time.Hour)

	q, args, err := bqb.New(
		`INSERT INTO sessions (id, user_id, expires_at) VALUES (?, ?, ?)`,
		sessionID, userID, expiresAt,
	).ToPgsql()
	if err != nil {
		return "", time.Time{}, fmt.Errorf("build insert session query: %w", err)
	}
	if _, err := s.pool.Exec(ctx, q, args...); err != nil {
		return "", time.Time{}, fmt.Errorf("insert session: %w", err)
	}
	return sessionID, expiresAt, nil
}

// GetSessionUser resolves an active (non-expired) session ID to its user.
func (s *Service) GetSessionUser(ctx context.Context, sessionID string) (*model.User, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, ErrUnauthorized
	}

	q, args, err := bqb.New(
		`SELECT u.id, u.username, u.display_name, u.password_hash, u.role, u.kosync_username, u.kosync_key_hash,
		        u.opds_token, u.hardcover_token_enc, u.hardcover_token_updated_at, u.created_at, u.updated_at
		 FROM sessions s
		 JOIN users u ON u.id = s.user_id
		 WHERE s.id = ? AND s.expires_at > NOW()`,
		sessionID,
	).ToPgsql()
	if err != nil {
		return nil, fmt.Errorf("build get session user query: %w", err)
	}

	u, err := scanUser(s.pool.QueryRow(ctx, q, args...))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrUnauthorized
		}
		return nil, fmt.Errorf("get session user: %w", err)
	}
	return u, nil
}

// DeleteSession invalidates a session token.
func (s *Service) DeleteSession(ctx context.Context, sessionID string) error {
	if sessionID == "" {
		return nil
	}
	q, args, err := bqb.New(`DELETE FROM sessions WHERE id = ?`, sessionID).ToPgsql()
	if err != nil {
		return fmt.Errorf("build delete session query: %w", err)
	}
	if _, err := s.pool.Exec(ctx, q, args...); err != nil {
		return fmt.Errorf("delete session: %w", err)
	}
	return nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanUser(row rowScanner) (*model.User, error) {
	var u model.User
	err := row.Scan(
		&u.ID,
		&u.Username,
		&u.DisplayName,
		&u.PasswordHash,
		&u.Role,
		&u.KOSyncUsername,
		&u.KOSyncKeyHash,
		&u.OPDSToken,
		&u.HardcoverTokenEnc,
		&u.HardcoverTokenUpdatedAt,
		&u.CreatedAt,
		&u.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	u.HardcoverConnected = len(u.HardcoverTokenEnc) > 0
	return &u, nil
}
