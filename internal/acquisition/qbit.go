package acquisition

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/textproto"
	"strings"
	"sync"
	"time"

	"github.com/abs3ntdev/spine/internal/config"
	"github.com/google/uuid"
	"resty.dev/v3"
)

const qbitTimeout = 20 * time.Second

var (
	ErrQBitNotConfigured = errors.New("qbittorrent is not configured")
	ErrTorrentNotFound   = errors.New("torrent not found")
	ErrTorrentMismatch   = errors.New("ambiguous or mismatched qBittorrent identity")
	ErrSubmissionUnknown = errors.New("torrent submission outcome unknown")
)

func DownloadTag(id uuid.UUID) string { return "spine-" + id.String() }

// TorrentInfo holds metadata returned by qBittorrent's /api/v2/torrents/info endpoint.
type TorrentInfo struct {
	Hash        string  `json:"hash"`
	Name        string  `json:"name"`
	Progress    float64 `json:"progress"`
	State       string  `json:"state"`
	ContentPath string  `json:"content_path"`
	SavePath    string  `json:"save_path"`
	Category    string  `json:"category"`
	Tags        *string `json:"tags"`
}

// QBitClient interacts with qBittorrent's WebUI v2 API using either stateless
// API key auth (qBittorrent 5.2+) or cookie session caching.
type QBitClient struct {
	cfg     config.QBittorrentConfig
	baseURL string
	apiKey  string
	log     *slog.Logger
	http    *resty.Client

	mu       sync.Mutex
	loggedIn bool
}

func formatQBitBearer(raw string) string {
	k := strings.TrimSpace(raw)
	if k == "" {
		return ""
	}
	if len(k) >= 7 && strings.EqualFold(k[:7], "bearer ") {
		k = strings.TrimSpace(k[7:])
	}
	if k == "" {
		return ""
	}
	return "Bearer " + k
}

// NewQBitClient constructs a qBittorrent API client with API key or persistent cookie auth.
func NewQBitClient(cfg config.QBittorrentConfig, log *slog.Logger) *QBitClient {
	if log == nil {
		log = slog.Default()
	}
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.URL), "/")
	bearer := formatQBitBearer(cfg.APIKey)
	jar, _ := cookiejar.New(nil)

	client := resty.New().
		SetTimeout(qbitTimeout).
		SetCookieJar(jar).
		SetHeader("User-Agent", "spine/1.0")
	if baseURL != "" {
		client.SetHeader("Referer", baseURL)
	}
	if bearer != "" {
		client.SetHeader("Authorization", bearer)
	}

	return &QBitClient{
		cfg:     cfg,
		baseURL: baseURL,
		apiKey:  bearer,
		log:     log.With("component", "qbittorrent"),
		http:    client,
	}
}

// Configured reports whether a qBittorrent base URL is set.
func (q *QBitClient) Configured() bool {
	return q != nil && q.baseURL != ""
}

// Ping authenticates with qBittorrent and returns the application version string.
func (q *QBitClient) Ping(ctx context.Context) (string, error) {
	if !q.Configured() {
		return "", ErrQBitNotConfigured
	}

	resp, err := q.doAuth(ctx, func() (*resty.Response, error) {
		return q.http.R().
			SetContext(ctx).
			Get(q.baseURL + "/api/v2/app/version")
	})
	if err != nil {
		return "", fmt.Errorf("qbittorrent ping: %w", err)
	}
	if resp.IsStatusFailure() {
		return "", fmt.Errorf("qbittorrent ping HTTP %d: %s", resp.StatusCode(), strings.TrimSpace(resp.String()))
	}
	return strings.TrimSpace(resp.String()), nil
}

// AddTorrentFile uploads raw .torrent bytes to qBittorrent via multipart form.
func (q *QBitClient) AddTorrentFile(ctx context.Context, filename string, data []byte, category, tag string) error {
	if !q.Configured() {
		return ErrQBitNotConfigured
	}
	if len(data) == 0 {
		return errors.New("torrent file data is empty")
	}

	fname := strings.TrimSpace(filename)
	if fname == "" {
		fname = "release.torrent"
	}

	resp, err := q.addMultipart(
		ctx,
		q.addFields(category, tag),
		fname,
		data,
	)
	if err != nil {
		return fmt.Errorf("qbittorrent add torrent file: %w", err)
	}
	if resp.IsStatusFailure() {
		return fmt.Errorf("qbittorrent add torrent file HTTP %d: %s", resp.StatusCode(), strings.TrimSpace(resp.String()))
	}
	if strings.EqualFold(strings.TrimSpace(resp.String()), "Fails.") {
		return errors.New("qbittorrent rejected torrent file")
	}
	return nil
}

// AddURL submits a torrent URL or magnet link to qBittorrent via multipart form.
func (q *QBitClient) AddURL(ctx context.Context, downloadURL, category, tag string) error {
	if !q.Configured() {
		return ErrQBitNotConfigured
	}
	dlURL := strings.TrimSpace(downloadURL)
	if dlURL == "" {
		return errors.New("download URL is empty")
	}

	fields := q.addFields(category, tag)
	fields["urls"] = dlURL
	resp, err := q.addMultipart(
		ctx,
		fields,
		"",
		nil,
	)
	if err != nil {
		return fmt.Errorf("qbittorrent add torrent: %w", err)
	}
	if resp.IsStatusFailure() {
		return fmt.Errorf("qbittorrent add torrent HTTP %d: %s", resp.StatusCode(), strings.TrimSpace(resp.String()))
	}
	if strings.EqualFold(strings.TrimSpace(resp.String()), "Fails.") {
		return errors.New("qbittorrent rejected torrent URL")
	}
	return nil
}

func (q *QBitClient) addFields(category, tag string) map[string]string {
	fields := map[string]string{}
	category = strings.TrimSpace(category)
	if category == "" {
		category = strings.TrimSpace(q.cfg.Category)
	}
	if category != "" {
		fields["category"] = category
	}
	if tag = strings.TrimSpace(tag); tag != "" {
		fields["tags"] = tag
	}
	return fields
}

// qBittorrent 5.2.3 treats a missing Content-Length as an empty upload.
// Buffer the complete form once so an auth retry sends the same bytes.
func (q *QBitClient) addMultipart(
	ctx context.Context,
	fields map[string]string,
	filename string,
	data []byte,
) (*resty.Response, error) {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	for name, value := range fields {
		if err := form.WriteField(name, value); err != nil {
			return nil, err
		}
	}
	if data != nil {
		header := make(textproto.MIMEHeader)
		header.Set("Content-Disposition", multipart.FileContentDisposition("torrents", filename))
		header.Set("Content-Type", "application/x-bittorrent")
		part, err := form.CreatePart(header)
		if err != nil {
			return nil, err
		}
		if _, err := part.Write(data); err != nil {
			return nil, err
		}
	}
	if err := form.Close(); err != nil {
		return nil, err
	}

	return q.doAuth(ctx, func() (*resty.Response, error) {
		req := q.http.R().
			SetContext(ctx).
			SetHeader("Content-Type", form.FormDataContentType()).
			SetBody(body.Bytes())
		return q.submit(req)
	})
}

// A lost response does not mean the torrent was rejected. Keep transport
// failures distinct from an explicit rejection or a failure before submission.
func (q *QBitClient) submit(req *resty.Request) (*resty.Response, error) {
	resp, err := req.Post(q.baseURL + "/api/v2/torrents/add")
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSubmissionUnknown, err)
	}
	return resp, nil
}

// ListByTag fetches torrents matching the given tag from /api/v2/torrents/info.
func (q *QBitClient) ListByTag(ctx context.Context, tag string) ([]TorrentInfo, error) {
	if !q.Configured() {
		return nil, ErrQBitNotConfigured
	}

	t := strings.TrimSpace(tag)
	resp, err := q.doAuth(ctx, func() (*resty.Response, error) {
		req := q.http.R().SetContext(ctx)
		if t != "" {
			req.SetQueryParam("tag", t)
		}
		return req.Get(q.baseURL + "/api/v2/torrents/info")
	})
	if err != nil {
		return nil, fmt.Errorf("qbittorrent list torrents by tag: %w", err)
	}
	if resp.IsStatusFailure() {
		return nil, fmt.Errorf("qbittorrent list torrents HTTP %d: %s", resp.StatusCode(), strings.TrimSpace(resp.String()))
	}

	var list []TorrentInfo
	if err := json.Unmarshal(resp.Bytes(), &list); err != nil {
		return nil, fmt.Errorf("decode qbittorrent torrents info: %w", err)
	}
	// Some versions omit tags. If supplied, verify the filter was honored.
	for _, torrent := range list {
		if t != "" && torrent.Tags != nil && !hasTag(*torrent.Tags, t) {
			return nil, ErrTorrentMismatch
		}
	}
	return list, nil
}

func hasTag(tags, want string) bool {
	for tag := range strings.SplitSeq(tags, ",") {
		if strings.TrimSpace(tag) == want {
			return true
		}
	}
	return false
}

// GetByHash fetches a single torrent by infohash from /api/v2/torrents/info?hashes=<hash>.
func (q *QBitClient) GetByHash(ctx context.Context, hash string) (*TorrentInfo, error) {
	if !q.Configured() {
		return nil, ErrQBitNotConfigured
	}
	h := strings.TrimSpace(hash)
	if h == "" {
		return nil, errors.New("torrent hash is empty")
	}

	resp, err := q.doAuth(ctx, func() (*resty.Response, error) {
		return q.http.R().
			SetContext(ctx).
			SetQueryParam("hashes", h).
			Get(q.baseURL + "/api/v2/torrents/info")
	})
	if err != nil {
		return nil, fmt.Errorf("qbittorrent get torrent by hash: %w", err)
	}
	if resp.IsStatusFailure() {
		return nil, fmt.Errorf("qbittorrent get torrent HTTP %d: %s", resp.StatusCode(), strings.TrimSpace(resp.String()))
	}

	var list []TorrentInfo
	if err := json.Unmarshal(resp.Bytes(), &list); err != nil {
		return nil, fmt.Errorf("decode qbittorrent torrent info: %w", err)
	}
	if len(list) == 0 {
		return nil, ErrTorrentNotFound
	}
	if len(list) != 1 || !strings.EqualFold(list[0].Hash, h) {
		return nil, ErrTorrentMismatch
	}
	return &list[0], nil
}

func (q *QBitClient) usesAPIKey() bool {
	return q.apiKey != ""
}

func (q *QBitClient) hasCredentials() bool {
	return !q.usesAPIKey() && (strings.TrimSpace(q.cfg.Username) != "" || q.cfg.Password != "")
}

func (q *QBitClient) ensureLoggedIn(ctx context.Context, force bool) error {
	if q.usesAPIKey() || !q.hasCredentials() {
		return nil
	}

	q.mu.Lock()
	defer q.mu.Unlock()

	if q.loggedIn && !force {
		return nil
	}

	resp, err := q.http.R().
		SetContext(ctx).
		SetFormData(map[string]string{
			"username": q.cfg.Username,
			"password": q.cfg.Password,
		}).
		Post(q.baseURL + "/api/v2/auth/login")
	if err != nil {
		q.loggedIn = false
		return fmt.Errorf("qbittorrent login request: %w", err)
	}
	if resp.IsStatusFailure() {
		q.loggedIn = false
		return fmt.Errorf("qbittorrent login HTTP %d: %s", resp.StatusCode(), strings.TrimSpace(resp.String()))
	}

	body := strings.TrimSpace(resp.String())
	if !strings.EqualFold(body, "Ok.") {
		q.loggedIn = false
		return fmt.Errorf("qbittorrent login failed: %s", body)
	}

	q.loggedIn = true
	return nil
}

// doAuth ensures a session exists, executes fn, and re-authenticates once on HTTP 403.
func (q *QBitClient) doAuth(ctx context.Context, fn func() (*resty.Response, error)) (*resty.Response, error) {
	if err := q.ensureLoggedIn(ctx, false); err != nil {
		return nil, err
	}

	resp, err := fn()
	if err != nil {
		return nil, err
	}

	if (resp.StatusCode() == http.StatusForbidden || resp.StatusCode() == http.StatusUnauthorized) && q.hasCredentials() {
		q.log.Debug("qbittorrent returned auth error; re-authenticating session", "status", resp.StatusCode())
		if err := q.ensureLoggedIn(ctx, true); err != nil {
			return nil, err
		}
		return fn()
	}

	return resp, nil
}
