package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/hardcover"
	"github.com/abs3ntdev/spine/internal/jobs"
	"github.com/abs3ntdev/spine/internal/library"
	"github.com/abs3ntdev/spine/internal/model"
)

const (
	coverSourceAll         = "all"
	coverSourceHardcover   = "hardcover"
	coverSourceOpenLibrary = "openlibrary"

	coverSearchSourceTimeout    = 8 * time.Second
	coverDownloadTimeout        = 15 * time.Second
	maxCoverFetchRedirects      = 3
	defaultOpenLibraryBaseURL   = "https://openlibrary.org"
	openLibraryMaxResponseBytes = 4 << 20
	coverUserAgent              = "Spine/1.0"
)

var (
	errInvalidCoverURL      = errors.New("invalid cover URL")
	errBlockedCoverAddress  = errors.New("cover URL points to a disallowed network address")
	errTooManyRedirects     = errors.New("cover URL exceeded maximum redirects")
	errCoverRemoteStatus    = errors.New("remote server returned non-200 status")
	errCoverEmpty           = errors.New("downloaded cover image is empty")
	errCoverTooLarge        = errors.New("cover image exceeds 10 MiB limit")
	errCoverUnsupportedMIME = errors.New("cover image must be JPEG, PNG, or WebP")

	cgnatPrefix        = netip.MustParsePrefix("100.64.0.0/10")
	thisNetPrefix      = netip.MustParsePrefix("0.0.0.0/8")
	ietfProtoPrefix    = netip.MustParsePrefix("192.0.0.0/24")
	benchmarkPrefix    = netip.MustParsePrefix("198.18.0.0/15")
	reservedV4Prefix   = netip.MustParsePrefix("240.0.0.0/4")
	nat64WellKnownPref = netip.MustParsePrefix("64:ff9b::/96")
	nat64LocalPref     = netip.MustParsePrefix("64:ff9b:1::/48")
	docV6Prefix        = netip.MustParsePrefix("2001:db8::/32")

	defaultSafeCoverHTTPClient = newSafeCoverHTTPClient()
	defaultOpenLibraryClient   = &http.Client{Timeout: coverSearchSourceTimeout}
)

type coverCandidate struct {
	URL       string `json:"url"`
	Source    string `json:"source"`
	Label     string `json:"label"`
	Title     string `json:"title,omitempty"`
	Author    string `json:"author,omitempty"`
	EditionID *int64 `json:"edition_id,omitempty"`
}

type searchBookCoversResponse struct {
	Candidates []coverCandidate `json:"candidates"`
	Errors     []string         `json:"errors"`
}

type applyCoverURLRequest struct {
	URL string `json:"url" validate:"required,url"`
}

func (s *Server) handleSearchBookCovers(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	bookID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid book id")
		return
	}

	source := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("source")))
	if source == "" {
		source = coverSourceAll
	}
	switch source {
	case coverSourceAll, coverSourceHardcover, coverSourceOpenLibrary:
	default:
		writeError(w, http.StatusBadRequest, "invalid source: must be all, hardcover, or openlibrary")
		return
	}

	book, err := s.library.GetBook(r.Context(), bookID)
	if err != nil {
		if errors.Is(err, library.ErrBookNotFound) {
			writeError(w, http.StatusNotFound, "book not found")
			return
		}
		s.log.Error("load book for cover search", "book_id", bookID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load book")
		return
	}

	customQuery := strings.TrimSpace(r.URL.Query().Get("q"))
	query := customQuery
	if query == "" {
		query = strings.TrimSpace(book.Title + " " + bookPrimaryAuthor(book))
	}

	hcToken := s.resolveHardcoverToken(user)

	var (
		hcMatched []coverCandidate
		hcSearch  []coverCandidate
		hcErrs    []string
		olResults []coverCandidate
		olErr     string
		wg        sync.WaitGroup
	)

	if source == coverSourceAll || source == coverSourceHardcover {
		wg.Add(1)
		go func() {
			defer wg.Done()
			hcCtx, cancel := context.WithTimeout(r.Context(), coverSearchSourceTimeout)
			defer cancel()
			hcMatched, hcSearch, hcErrs = s.searchHardcoverCovers(
				hcCtx,
				hcToken,
				book,
				customQuery,
				query,
				source == coverSourceHardcover,
			)
		}()
	}

	if source == coverSourceAll || source == coverSourceOpenLibrary {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if query == "" {
				return
			}
			olCtx, cancel := context.WithTimeout(r.Context(), coverSearchSourceTimeout)
			defer cancel()
			cands, err := s.searchOpenLibraryCovers(olCtx, query)
			if err != nil {
				olErr = fmt.Sprintf("Open Library search failed: %v", err)
				return
			}
			olResults = cands
		}()
	}

	wg.Wait()

	candidates := deduplicateCoverCandidates(hcMatched, hcSearch, olResults)
	errs := make([]string, 0, len(hcErrs)+1)
	errs = append(errs, hcErrs...)
	if olErr != "" {
		errs = append(errs, olErr)
	}

	writeJSON(w, http.StatusOK, searchBookCoversResponse{
		Candidates: candidates,
		Errors:     errs,
	})
}

func (s *Server) handleApplyBookCoverURL(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	bookID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid book id")
		return
	}

	var req applyCoverURLRequest
	if !s.decodeAndValidate(w, r, &req) {
		return
	}

	if _, err := s.library.GetBook(r.Context(), bookID); err != nil {
		if errors.Is(err, library.ErrBookNotFound) {
			writeError(w, http.StatusNotFound, "book not found")
			return
		}
		s.log.Error("load book for cover url", "book_id", bookID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load book")
		return
	}

	fetchFn := s.coverFetchFn
	if fetchFn == nil {
		fetchFn = fetchRemoteCoverImage
	}

	data, mimeType, err := fetchFn(r.Context(), req.URL)
	if err != nil {
		switch {
		case errors.Is(err, errCoverTooLarge):
			writeError(w, http.StatusRequestEntityTooLarge, err.Error())
		case errors.Is(err, errInvalidCoverURL),
			errors.Is(err, errBlockedCoverAddress),
			errors.Is(err, errTooManyRedirects),
			errors.Is(err, errCoverRemoteStatus),
			errors.Is(err, errCoverEmpty),
			errors.Is(err, errCoverUnsupportedMIME):
			writeError(w, http.StatusBadRequest, err.Error())
		default:
			s.log.Warn("download remote book cover failed", "book_id", bookID, "error", err)
			writeError(w, http.StatusBadGateway, fmt.Sprintf("failed to download cover image: %v", err))
		}
		return
	}

	detail, err := s.library.UpdateCover(r.Context(), user.ID, bookID, data, mimeType)
	if err != nil {
		if errors.Is(err, library.ErrBookNotFound) {
			writeError(w, http.StatusNotFound, "book not found")
			return
		}
		s.log.Error("apply book cover from url", "book_id", bookID, "error", err)
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("failed to update book cover: %v", err))
		return
	}

	if err := jobs.EnqueueOptimizePicco(r.Context(), s.river, bookID); err != nil {
		s.log.Warn("enqueue optimize_picco after cover url update failed", "book_id", bookID, "error", err)
	}

	writeJSON(w, http.StatusOK, detail)
}

func (s *Server) resolveHardcoverToken(user *model.User) string {
	if s.auth != nil && user != nil {
		if tok, err := s.auth.DecryptHardcoverToken(user); err == nil && strings.TrimSpace(tok) != "" {
			return strings.TrimSpace(tok)
		}
	}
	return ""
}

func (s *Server) searchHardcoverCovers(
	ctx context.Context,
	token string,
	book *model.Book,
	customQuery string,
	query string,
	explicitSource bool,
) (matched []coverCandidate, searched []coverCandidate, errs []string) {
	if s.hardcover == nil {
		if explicitSource {
			errs = append(errs, "Hardcover client not configured")
		}
		return nil, nil, errs
	}
	if !s.hardcover.HasToken(token) {
		if explicitSource {
			errs = append(errs, "Hardcover token not configured")
		}
		return nil, nil, errs
	}

	hasMatchedBook := book.HardcoverID != nil && *book.HardcoverID > 0
	if hasMatchedBook && customQuery == "" {
		hcBook, err := s.hardcover.GetBook(ctx, token, *book.HardcoverID)
		if err != nil {
			if errors.Is(err, hardcover.ErrMissingToken) {
				if explicitSource {
					errs = append(errs, "Hardcover token not configured")
				}
				return nil, nil, errs
			}
			errs = append(errs, fmt.Sprintf("Hardcover book lookup failed: %v", err))
		} else if hcBook != nil {
			matched = deduplicateCoverCandidates(candidatesFromHardcoverBook(hcBook))
		}
	}

	needSearch := customQuery != "" || !hasMatchedBook || len(matched) < 4
	if needSearch && query != "" {
		results, err := s.hardcover.SearchBooks(ctx, token, query, 10)
		if err != nil {
			if errors.Is(err, hardcover.ErrMissingToken) {
				if explicitSource && len(errs) == 0 {
					errs = append(errs, "Hardcover token not configured")
				}
				return matched, nil, errs
			}
			errs = append(errs, fmt.Sprintf("Hardcover search failed: %v", err))
			return matched, nil, errs
		}

		if !hasMatchedBook && customQuery == "" && len(results) > 0 && results[0].ID > 0 {
			if topBook, err := s.hardcover.GetBook(ctx, token, results[0].ID); err == nil && topBook != nil {
				searched = append(searched, candidatesFromHardcoverBook(topBook)...)
			}
		}

		for i := range results {
			searched = append(searched, candidatesFromHardcoverBook(&results[i])...)
		}
	}

	return matched, searched, errs
}

func candidatesFromHardcoverBook(hcBook *model.HardcoverBook) []coverCandidate {
	if hcBook == nil {
		return nil
	}
	out := make([]coverCandidate, 0, len(hcBook.Editions)+1)
	author := hardcoverPrimaryAuthor(hcBook)
	bookTitle := strings.TrimSpace(hcBook.Title)

	primaryNorm := normalizeCoverCandidateURL(hcBook.CoverURL)
	if primaryNorm != "" {
		matchedEdition := false
		for _, ed := range hcBook.Editions {
			if normalizeCoverCandidateURL(ed.CoverURL) == primaryNorm {
				out = append(out, candidateFromHardcoverEdition(ed, bookTitle, author))
				matchedEdition = true
				break
			}
		}
		if !matchedEdition {
			var edID *int64
			if hcBook.DefaultEditionID != nil && *hcBook.DefaultEditionID > 0 {
				v := *hcBook.DefaultEditionID
				edID = &v
			}
			out = append(out, coverCandidate{
				URL:       strings.TrimSpace(hcBook.CoverURL),
				Source:    coverSourceHardcover,
				Label:     formatHardcoverBookLabel(hcBook),
				Title:     bookTitle,
				Author:    author,
				EditionID: edID,
			})
		}
	}

	for _, ed := range hcBook.Editions {
		if strings.TrimSpace(ed.CoverURL) == "" {
			continue
		}
		out = append(out, candidateFromHardcoverEdition(ed, bookTitle, author))
	}

	return out
}

func candidateFromHardcoverEdition(ed model.HardcoverEdition, fallbackTitle, author string) coverCandidate {
	title := strings.TrimSpace(ed.Title)
	if title == "" {
		title = fallbackTitle
	}
	var edID *int64
	if ed.ID > 0 {
		v := ed.ID
		edID = &v
	}
	return coverCandidate{
		URL:       strings.TrimSpace(ed.CoverURL),
		Source:    coverSourceHardcover,
		Label:     formatHardcoverEditionLabel(ed),
		Title:     title,
		Author:    author,
		EditionID: edID,
	}
}

func formatHardcoverEditionLabel(ed model.HardcoverEdition) string {
	parts := make([]string, 0, 3)
	if f := strings.TrimSpace(ed.Format); f != "" {
		parts = append(parts, f)
	}
	if ed.ReleaseYear != nil && *ed.ReleaseYear > 0 {
		parts = append(parts, strconv.Itoa(*ed.ReleaseYear))
	}
	if ed.Pages != nil && *ed.Pages > 0 {
		parts = append(parts, fmt.Sprintf("%d pp", *ed.Pages))
	}
	if len(parts) > 0 {
		return strings.Join(parts, " · ")
	}
	if pub := strings.TrimSpace(ed.Publisher); pub != "" {
		return pub
	}
	return "Hardcover edition"
}

func formatHardcoverBookLabel(book *model.HardcoverBook) string {
	parts := make([]string, 0, 3)
	parts = append(parts, "Hardcover")
	if book.PublishedYear != nil && *book.PublishedYear > 0 {
		parts = append(parts, strconv.Itoa(*book.PublishedYear))
	}
	if book.PageCount != nil && *book.PageCount > 0 {
		parts = append(parts, fmt.Sprintf("%d pp", *book.PageCount))
	}
	return strings.Join(parts, " · ")
}

func bookPrimaryAuthor(book *model.Book) string {
	if book == nil {
		return ""
	}
	for _, a := range book.Authors {
		if name := strings.TrimSpace(a.Name); name != "" {
			return name
		}
	}
	return strings.TrimSpace(book.AuthorsText)
}

func hardcoverPrimaryAuthor(book *model.HardcoverBook) string {
	if book == nil {
		return ""
	}
	for _, a := range book.Authors {
		if name := strings.TrimSpace(a.Name); name != "" {
			return name
		}
	}
	return ""
}

type openLibrarySearchResponse struct {
	Docs []openLibraryDoc `json:"docs"`
}

type openLibraryDoc struct {
	Title            string   `json:"title"`
	AuthorName       []string `json:"author_name"`
	CoverI           int64    `json:"cover_i"`
	CoverEditionKey  string   `json:"cover_edition_key"`
	FirstPublishYear int      `json:"first_publish_year"`
	EditionKey       []string `json:"edition_key"`
}

func (s *Server) searchOpenLibraryCovers(ctx context.Context, query string) ([]coverCandidate, error) {
	baseURL := s.openLibraryBaseURL
	if baseURL == "" {
		baseURL = defaultOpenLibraryBaseURL
	}
	client := s.openLibraryClient
	if client == nil {
		client = defaultOpenLibraryClient
	}
	return fetchOpenLibraryCovers(ctx, client, baseURL, query)
}

func fetchOpenLibraryCovers(ctx context.Context, client *http.Client, baseURL, query string) ([]coverCandidate, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return []coverCandidate{}, nil
	}
	reqURL := fmt.Sprintf(
		"%s/search.json?q=%s&limit=15&fields=title,author_name,cover_i,cover_edition_key,first_publish_year,edition_key",
		strings.TrimRight(baseURL, "/"),
		url.QueryEscape(q),
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("User-Agent", coverUserAgent)
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, openLibraryMaxResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}

	return parseOpenLibrarySearchResponse(body)
}

func parseOpenLibrarySearchResponse(data []byte) ([]coverCandidate, error) {
	var parsed openLibrarySearchResponse
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}

	out := make([]coverCandidate, 0, len(parsed.Docs))
	for _, doc := range parsed.Docs {
		if doc.CoverI <= 0 {
			continue
		}
		author := ""
		for _, a := range doc.AuthorName {
			if trimmed := strings.TrimSpace(a); trimmed != "" {
				author = trimmed
				break
			}
		}
		label := "Open Library"
		if doc.FirstPublishYear > 0 {
			label = fmt.Sprintf("Open Library · %d", doc.FirstPublishYear)
		}
		out = append(out, coverCandidate{
			URL:    fmt.Sprintf("https://covers.openlibrary.org/b/id/%d-L.jpg", doc.CoverI),
			Source: coverSourceOpenLibrary,
			Label:  label,
			Title:  strings.TrimSpace(doc.Title),
			Author: author,
		})
	}
	return out, nil
}

func normalizeCoverCandidateURL(rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return ""
	}
	port := u.Port()
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	u.Scheme = scheme
	if port != "" {
		u.Host = net.JoinHostPort(host, port)
	} else {
		u.Host = host
	}
	u.Fragment = ""
	if u.Path == "/" {
		u.Path = ""
	}
	return u.String()
}

func deduplicateCoverCandidates(groups ...[]coverCandidate) []coverCandidate {
	seen := make(map[string]struct{})
	out := make([]coverCandidate, 0)
	for _, group := range groups {
		for _, c := range group {
			norm := normalizeCoverCandidateURL(c.URL)
			if norm == "" {
				continue
			}
			if _, exists := seen[norm]; exists {
				continue
			}
			seen[norm] = struct{}{}
			c.URL = strings.TrimSpace(c.URL)
			out = append(out, c)
		}
	}
	return out
}

// --- SSRF-safe remote cover downloader ---

func isBlockedAddr(addr netip.Addr) bool {
	if !addr.IsValid() || addr.Zone() != "" {
		return true
	}
	addr = addr.Unmap()
	if addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() {
		return true
	}
	if addr.Is4() {
		if cgnatPrefix.Contains(addr) ||
			thisNetPrefix.Contains(addr) ||
			ietfProtoPrefix.Contains(addr) ||
			benchmarkPrefix.Contains(addr) ||
			reservedV4Prefix.Contains(addr) {
			return true
		}
	}
	if addr.Is6() {
		if nat64WellKnownPref.Contains(addr) ||
			nat64LocalPref.Contains(addr) ||
			docV6Prefix.Contains(addr) {
			return true
		}
	}
	return false
}

func isBlockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	return isBlockedAddr(addr)
}

func validateRemoteCoverURL(rawURL string, blockPrivateLiterals bool) (*url.URL, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: URL is empty", errInvalidCoverURL)
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errInvalidCoverURL, err)
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("%w: only http and https URLs are allowed", errInvalidCoverURL)
	}
	host := parsed.Hostname()
	if host == "" {
		return nil, fmt.Errorf("%w: host is required", errInvalidCoverURL)
	}
	if blockPrivateLiterals {
		if addr, err := netip.ParseAddr(host); err == nil && isBlockedAddr(addr) {
			return nil, fmt.Errorf("%w: %s", errBlockedCoverAddress, host)
		}
	}
	return parsed, nil
}

func newSafeCoverHTTPClient() *http.Client {
	baseDialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}

	transport := &http.Transport{
		Proxy:                 nil,
		DisableKeepAlives:     true,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: coverDownloadTimeout,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, fmt.Errorf("%w: %v", errInvalidCoverURL, err)
			}
			if host == "" {
				return nil, fmt.Errorf("%w: empty host", errInvalidCoverURL)
			}

			var validated []netip.Addr
			if parsed, err := netip.ParseAddr(host); err == nil {
				if isBlockedAddr(parsed) {
					return nil, fmt.Errorf("%w: %s", errBlockedCoverAddress, host)
				}
				validated = []netip.Addr{parsed.Unmap()}
			} else {
				ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
				if err != nil {
					return nil, fmt.Errorf("resolve cover host %q: %w", host, err)
				}
				if len(ips) == 0 {
					return nil, fmt.Errorf("%w: host %q resolved to no addresses", errInvalidCoverURL, host)
				}
				validated = make([]netip.Addr, 0, len(ips))
				for _, ipAddr := range ips {
					if isBlockedIP(ipAddr.IP) {
						return nil, fmt.Errorf("%w: %s resolved to disallowed address", errBlockedCoverAddress, host)
					}
					parsedIP, ok := netip.AddrFromSlice(ipAddr.IP)
					if !ok {
						return nil, fmt.Errorf("%w: invalid resolved IP for %s", errBlockedCoverAddress, host)
					}
					validated = append(validated, parsedIP.Unmap())
				}
			}

			var lastErr error
			for _, ip := range validated {
				conn, dialErr := baseDialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
				if dialErr == nil {
					return conn, nil
				}
				lastErr = dialErr
			}
			return nil, lastErr
		},
	}

	return &http.Client{
		Transport: transport,
		Timeout:   coverDownloadTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > maxCoverFetchRedirects {
				return errTooManyRedirects
			}
			if _, err := validateRemoteCoverURL(req.URL.String(), true); err != nil {
				return err
			}
			return nil
		},
	}
}

func fetchRemoteCoverImage(ctx context.Context, rawURL string) ([]byte, string, error) {
	return fetchRemoteCoverImageWithClient(ctx, defaultSafeCoverHTTPClient, rawURL, true)
}

func fetchRemoteCoverImageWithClient(
	ctx context.Context,
	client *http.Client,
	rawURL string,
	blockPrivateLiterals bool,
) ([]byte, string, error) {
	parsed, err := validateRemoteCoverURL(rawURL, blockPrivateLiterals)
	if err != nil {
		return nil, "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %v", errInvalidCoverURL, err)
	}
	req.Header.Set("User-Agent", coverUserAgent)
	req.Header.Set("Accept", "image/jpeg,image/png,image/webp,*/*;q=0.5")

	resp, err := client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("%w: HTTP %d", errCoverRemoteStatus, resp.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxCoverUploadBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("read remote cover body: %w", err)
	}
	if len(data) == 0 {
		return nil, "", errCoverEmpty
	}
	if len(data) > maxCoverUploadBytes {
		return nil, "", errCoverTooLarge
	}

	mimeType := strings.ToLower(strings.TrimSpace(strings.Split(http.DetectContentType(data), ";")[0]))
	switch mimeType {
	case "image/jpeg", "image/png", "image/webp":
		return data, mimeType, nil
	default:
		return nil, "", fmt.Errorf("%w (detected %s)", errCoverUnsupportedMIME, mimeType)
	}
}
