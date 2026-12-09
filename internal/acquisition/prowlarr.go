package acquisition

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/model"
	"resty.dev/v3"
)

const (
	prowlarrTimeout         = 25 * time.Second
	ebookCategoryCode       = "7020"
	maxTorrentDownloadBytes = 20 << 20 // 20 MiB
)

var ErrProwlarrNotConfigured = errors.New("prowlarr is not configured")

// ProwlarrClient searches Prowlarr indexers for ebook releases.
type ProwlarrClient struct {
	cfg     config.ProwlarrConfig
	baseURL string
	log     *slog.Logger
	http    *resty.Client
}

// NewProwlarrClient constructs a Prowlarr search client from configuration.
func NewProwlarrClient(cfg config.ProwlarrConfig, log *slog.Logger) *ProwlarrClient {
	if log == nil {
		log = slog.Default()
	}
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.URL), "/")

	client := resty.New().
		SetTimeout(prowlarrTimeout).
		SetHeader("User-Agent", "spine/1.0")

	return &ProwlarrClient{
		cfg:     cfg,
		baseURL: baseURL,
		log:     log.With("component", "prowlarr"),
		http:    client,
	}
}

// Configured reports whether Prowlarr URL and API key are both configured.
func (p *ProwlarrClient) Configured() bool {
	return p != nil && p.baseURL != "" && strings.TrimSpace(p.cfg.APIKey) != ""
}

// Ping verifies connectivity and authentication against Prowlarr's /api/v1/system/status endpoint.
func (p *ProwlarrClient) Ping(ctx context.Context) error {
	if !p.Configured() {
		return ErrProwlarrNotConfigured
	}

	resp, err := p.http.R().
		SetContext(ctx).
		SetHeader("X-Api-Key", strings.TrimSpace(p.cfg.APIKey)).
		Get(p.baseURL + "/api/v1/system/status")
	if err != nil {
		return fmt.Errorf("prowlarr ping request: %w", err)
	}
	if resp.IsStatusFailure() {
		return fmt.Errorf("prowlarr ping HTTP %d: %s", resp.StatusCode(), strings.TrimSpace(resp.String()))
	}
	return nil
}

type magnetRedirectError struct {
	uri string
}

func (e *magnetRedirectError) Error() string {
	return "redirected to magnet URI"
}

// DownloadTorrent fetches a .torrent file from downloadURL (typically a Prowlarr proxy URL),
// sending X-Api-Key only to Prowlarr's configured host and cleanly intercepting magnet: redirects.
func (p *ProwlarrClient) DownloadTorrent(ctx context.Context, downloadURL string) (data []byte, filename string, magnetURL string, err error) {
	dlURL := strings.TrimSpace(downloadURL)
	if dlURL == "" {
		return nil, "", "", errors.New("download URL is empty")
	}
	if strings.HasPrefix(strings.ToLower(dlURL), "magnet:") {
		return nil, "", dlURL, nil
	}

	var prowlarrHost string
	if p != nil && p.baseURL != "" {
		if parsedBase, parseErr := url.Parse(p.baseURL); parseErr == nil {
			prowlarrHost = parsedBase.Host
		}
	}
	apiKey := ""
	if p != nil {
		apiKey = strings.TrimSpace(p.cfg.APIKey)
	}

	httpClient := &http.Client{
		Timeout: prowlarrTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			if req.Response != nil {
				loc := strings.TrimSpace(req.Response.Header.Get("Location"))
				if strings.HasPrefix(strings.ToLower(loc), "magnet:") {
					return &magnetRedirectError{uri: loc}
				}
			}
			if strings.EqualFold(req.URL.Scheme, "magnet") {
				return &magnetRedirectError{uri: req.URL.String()}
			}
			req.Header.Set("User-Agent", "spine/1.0")
			if prowlarrHost != "" && apiKey != "" && strings.EqualFold(req.URL.Host, prowlarrHost) {
				req.Header.Set("X-Api-Key", apiKey)
			} else {
				req.Header.Del("X-Api-Key")
			}
			return nil
		},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
	if err != nil {
		return nil, "", "", fmt.Errorf("create torrent download request: %w", err)
	}
	req.Header.Set("User-Agent", "spine/1.0")
	if prowlarrHost != "" && apiKey != "" && strings.EqualFold(req.URL.Host, prowlarrHost) {
		req.Header.Set("X-Api-Key", apiKey)
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		var magErr *magnetRedirectError
		if errors.As(err, &magErr) {
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			return nil, "", magErr.uri, nil
		}
		return nil, "", "", fmt.Errorf("download torrent: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, "", "", fmt.Errorf("download torrent HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(snippet)))
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTorrentDownloadBytes+1))
	if err != nil {
		return nil, "", "", fmt.Errorf("read torrent body: %w", err)
	}
	if len(body) > maxTorrentDownloadBytes {
		return nil, "", "", fmt.Errorf("torrent file exceeds maximum size (%d bytes)", maxTorrentDownloadBytes)
	}
	if len(body) == 0 {
		return nil, "", "", errors.New("downloaded torrent file is empty")
	}

	filename = parseTorrentFilename(resp.Header.Get("Content-Disposition"))
	return body, filename, "", nil
}

func parseTorrentFilename(contentDisposition string) string {
	cd := strings.TrimSpace(contentDisposition)
	if cd != "" {
		if _, params, err := mime.ParseMediaType(cd); err == nil {
			if fn := strings.TrimSpace(params["filename"]); fn != "" {
				clean := filepath.Base(strings.ReplaceAll(fn, "\\", "/"))
				if clean != "" && clean != "." && clean != "/" {
					return clean
				}
			}
		}
	}
	return "release.torrent"
}

// Search queries Prowlarr's /api/v1/search endpoint and returns ranked ebook releases.
func (p *ProwlarrClient) Search(ctx context.Context, query string) ([]model.ProwlarrRelease, error) {
	if !p.Configured() {
		return nil, ErrProwlarrNotConfigured
	}
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, nil
	}

	raw, err := p.searchRaw(ctx, q, true)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		// Some private book indexers map ebooks under parent/custom categories; retry without category filter.
		raw, err = p.searchRaw(ctx, q, false)
		if err != nil {
			return nil, err
		}
	}

	releases := make([]model.ProwlarrRelease, 0, len(raw))
	for _, r := range raw {
		releases = append(releases, mapProwlarrRelease(r))
	}
	RankReleases(releases)
	return releases, nil
}

func (p *ProwlarrClient) searchRaw(ctx context.Context, query string, includeEBookCategory bool) ([]prowlarrRawResult, error) {
	params := url.Values{}
	params.Set("query", query)
	params.Set("type", "search")
	if includeEBookCategory {
		params.Add("categories", ebookCategoryCode)
	}
	for _, id := range p.cfg.IndexerIDs {
		params.Add("indexerIds", strconv.Itoa(id))
	}

	var results []prowlarrRawResult
	resp, err := p.http.R().
		SetContext(ctx).
		SetHeader("X-Api-Key", strings.TrimSpace(p.cfg.APIKey)).
		SetQueryParamsFromValues(params).
		SetResult(&results).
		Get(p.baseURL + "/api/v1/search")
	if err != nil {
		return nil, fmt.Errorf("prowlarr search request: %w", err)
	}
	if resp.IsStatusFailure() {
		return nil, fmt.Errorf("prowlarr search HTTP %d: %s", resp.StatusCode(), strings.TrimSpace(resp.String()))
	}

	return results, nil
}

type prowlarrRawResult struct {
	GUID         string             `json:"guid"`
	Title        string             `json:"title"`
	IndexerID    int                `json:"indexerId"`
	Indexer      string             `json:"indexer"`
	DownloadURL  string             `json:"downloadUrl"`
	MagnetURL    string             `json:"magnetUrl"`
	InfoURL      string             `json:"infoUrl"`
	Size         int64              `json:"size"`
	Seeders      int                `json:"seeders"`
	Leechers     int                `json:"leechers"`
	Protocol     string             `json:"protocol"`
	InfoHash     string             `json:"infoHash"`
	PublishDate  string             `json:"publishDate"`
	IndexerFlags flexStringSliceRaw `json:"indexerFlags"`
}

// flexStringSliceRaw tolerates Prowlarr returning indexerFlags as []string, string, or null.
type flexStringSliceRaw []string

func (f *flexStringSliceRaw) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*f = nil
		return nil
	}
	if trimmed[0] == '[' {
		var list []any
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return err
		}
		out := make([]string, 0, len(list))
		for _, item := range list {
			switch v := item.(type) {
			case string:
				if s := strings.TrimSpace(v); s != "" {
					out = append(out, s)
				}
			default:
				s := strings.TrimSpace(fmt.Sprint(v))
				if s != "" {
					out = append(out, s)
				}
			}
		}
		*f = out
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		if s = strings.TrimSpace(s); s != "" {
			*f = []string{s}
		}
		return nil
	}
	*f = nil
	return nil
}

func mapProwlarrRelease(r prowlarrRawResult) model.ProwlarrRelease {
	fl, vip := ParseMAMFlags(r.IndexerFlags)
	rel := model.ProwlarrRelease{
		GUID:        strings.TrimSpace(r.GUID),
		Title:       strings.TrimSpace(r.Title),
		IndexerID:   r.IndexerID,
		IndexerName: strings.TrimSpace(r.Indexer),
		DownloadURL: strings.TrimSpace(r.DownloadURL),
		MagnetURL:   strings.TrimSpace(r.MagnetURL),
		InfoURL:     strings.TrimSpace(r.InfoURL),
		SizeBytes:   r.Size,
		Seeders:     r.Seeders,
		Leechers:    r.Leechers,
		Protocol:    strings.TrimSpace(r.Protocol),
		Format:      DetectFormat(r.Title),
		InfoHash:    strings.TrimSpace(r.InfoHash),
		Freeleech:   fl,
		VIP:         vip,
	}
	if rel.DownloadURL == "" && rel.MagnetURL != "" {
		rel.DownloadURL = rel.MagnetURL
	}
	if r.PublishDate != "" {
		if t, err := time.Parse(time.RFC3339, r.PublishDate); err == nil {
			rel.PublishedAt = &t
		} else if t, err := time.Parse(time.RFC3339Nano, r.PublishDate); err == nil {
			rel.PublishedAt = &t
		}
	}
	return rel
}

var (
	reKepubExt   = regexp.MustCompile(`(?i)\.kepub\.epub(?:[^a-z0-9]|$)`)
	reFormatEPUB = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])epub(?:[^a-z0-9]|$)`)
	reFormatKEPB = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])kepub(?:[^a-z0-9]|$)`)
	reFormatAZW3 = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])azw3(?:[^a-z0-9]|$)`)
	reFormatMOBI = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])mobi(?:[^a-z0-9]|$)`)
	reFormatPDF  = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])pdf(?:[^a-z0-9]|$)`)

	reFlagFL = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])fl(?:[^a-z0-9]|$)`)
)

// DetectFormat infers the ebook format ("epub", "kepub", "azw3", "mobi", "pdf") from a release title.
func DetectFormat(title string) string {
	if reKepubExt.MatchString(title) {
		return "kepub"
	}
	if reFormatEPUB.MatchString(title) {
		return "epub"
	}
	if reFormatKEPB.MatchString(title) {
		return "kepub"
	}
	if reFormatAZW3.MatchString(title) {
		return "azw3"
	}
	if reFormatMOBI.MatchString(title) {
		return "mobi"
	}
	if reFormatPDF.MatchString(title) {
		return "pdf"
	}
	return ""
}

// ParseMAMFlags detects Freeleech and VIP status from Prowlarr indexerFlags.
func ParseMAMFlags(flags []string) (freeleech bool, vip bool) {
	for _, raw := range flags {
		f := strings.ToLower(strings.TrimSpace(raw))
		if f == "" {
			continue
		}
		if strings.Contains(f, "freeleech") ||
			strings.Contains(f, "free_leech") ||
			strings.Contains(f, "free leech") ||
			reFlagFL.MatchString(f) {
			freeleech = true
		}
		if strings.Contains(f, "vip") {
			vip = true
		}
	}
	return freeleech, vip
}

// RankReleases sorts releases in-place: EPUB first -> Freeleech first -> seeders desc.
func RankReleases(releases []model.ProwlarrRelease) {
	sort.SliceStable(releases, func(i, j int) bool {
		a, b := releases[i], releases[j]

		aEPUB := isEPUBFormat(a.Format)
		bEPUB := isEPUBFormat(b.Format)
		if aEPUB != bEPUB {
			return aEPUB
		}

		if a.Freeleech != b.Freeleech {
			return a.Freeleech
		}

		if a.Seeders != b.Seeders {
			return a.Seeders > b.Seeders
		}

		// Deterministic tie-breaker: prefer plain epub over kepub, then title.
		if a.Format != b.Format {
			if a.Format == "epub" {
				return true
			}
			if b.Format == "epub" {
				return false
			}
		}
		return a.Title < b.Title
	})
}

func isEPUBFormat(format string) bool {
	f := strings.ToLower(strings.TrimSpace(format))
	return f == "epub" || f == "kepub"
}
