package opds

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/library"
	"github.com/abs3ntdev/spine/internal/model"
)

const (
	mimeNavFeed      = "application/atom+xml;profile=opds-catalog;kind=navigation"
	mimeAcqFeed      = "application/atom+xml;profile=opds-catalog;kind=acquisition"
	mimeNavFeedUTF8  = mimeNavFeed + ";charset=utf-8"
	mimeAcqFeedUTF8  = mimeAcqFeed + ";charset=utf-8"
	mimeOpenSearch   = "application/opensearchdescription+xml;charset=utf-8"
	mimeEPUB         = "application/epub+zip"
	relAcquisition   = "http://opds-spec.org/acquisition"
	relImage         = "http://opds-spec.org/image"
	relImageThumb    = "http://opds-spec.org/image/thumbnail"
	defaultPageLimit = 50
	piccoPageLimit   = 10
	maxPageLimit     = 200
)

type feedMetaKey struct{}

type feedContext struct {
	prefix  string // path prefix relative to baseURL, e.g. "/opds" or "/opds/t/<tok>/picco"
	variant string // "standard" or "picco"
}

type Handler struct {
	cfg        *config.Config
	auth       *auth.Service
	library    *library.Service
	log        *slog.Logger
	thumbnails *thumbnailCache
}

func NewHandler(cfg *config.Config, authSvc *auth.Service, libSvc *library.Service, log *slog.Logger) *Handler {
	if log == nil {
		log = slog.Default()
	}
	return &Handler{
		cfg:        cfg,
		auth:       authSvc,
		library:    libSvc,
		log:        log.With("component", "opds"),
		thumbnails: newThumbnailCache(),
	}
}

func (h *Handler) Routes() chi.Router {
	r := chi.NewRouter()

	// Token-authenticated Picco (e-ink optimized) OPDS feed
	r.Route("/t/{token}/picco", func(r chi.Router) {
		r.Use(h.tokenAuthMiddleware(model.VariantPicco))
		h.mountCatalogRoutes(r)
	})

	// Token-authenticated standard OPDS feed
	r.Route("/t/{token}", func(r chi.Router) {
		r.Use(h.tokenAuthMiddleware(model.VariantStandard))
		h.mountCatalogRoutes(r)
	})

	// HTTP Basic Auth standard OPDS feed
	r.Group(func(r chi.Router) {
		r.Use(h.basicAuthMiddleware)
		h.mountCatalogRoutes(r)
	})

	return r
}

func (h *Handler) mountCatalogRoutes(r chi.Router) {
	r.Get("/", h.handleRoot)
	r.Get("/recent", h.handleRecent)
	r.Get("/all", h.handleAll)
	for _, feed := range personalFeeds {
		r.Get(feed.path, h.personalHandler(feed))
	}
	r.Get("/series", h.handleSeriesList)
	r.Get("/series/{name}", h.handleSeriesBooks)
	r.Get("/shelves", h.handleShelvesList)
	r.Get("/shelves/{id}", h.handleShelfBooks)
	r.Get("/search", h.handleSearch)
	r.Get("/opensearch.xml", h.handleOpenSearch)
	r.Get("/books/{id}/download", h.handleDownload)
	r.Get("/books/{id}/cover", h.handleCover)
	r.Get("/books/{id}/thumbnail", h.handleThumbnail)
}

func (h *Handler) basicAuthMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		username, password, ok := r.BasicAuth()
		if !ok {
			w.Header().Set("WWW-Authenticate", `Basic realm="Spine OPDS"`)
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		user, err := h.auth.AuthenticateBasic(r.Context(), username, password)
		if err != nil {
			w.Header().Set("WWW-Authenticate", `Basic realm="Spine OPDS"`)
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		ctx := auth.ContextWithUser(r.Context(), user)
		ctx = context.WithValue(ctx, feedMetaKey{}, feedContext{
			prefix:  "/opds",
			variant: model.VariantStandard,
		})
		auth.ServeDevice(w, r.WithContext(ctx), next)
	})
}

func (h *Handler) tokenAuthMiddleware(variant string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token := chi.URLParam(r, "token")
			user, err := h.auth.AuthenticateOPDSToken(r.Context(), token)
			if err != nil {
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
			prefix := "/opds/t/" + url.PathEscape(token)
			if variant == model.VariantPicco {
				prefix += "/picco"
			}
			ctx := auth.ContextWithUser(r.Context(), user)
			ctx = context.WithValue(ctx, feedMetaKey{}, feedContext{
				prefix:  prefix,
				variant: variant,
			})
			auth.ServeDevice(w, r.WithContext(ctx), next)
		})
	}
}

func (h *Handler) baseURL(r *http.Request) string {
	if h.cfg != nil && strings.TrimSpace(h.cfg.PublicBaseURL) != "" {
		return strings.TrimRight(strings.TrimSpace(h.cfg.PublicBaseURL), "/")
	}
	scheme := "http"
	if proto := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); proto != "" {
		if first, _, ok := strings.Cut(proto, ","); ok {
			scheme = strings.TrimSpace(first)
		} else {
			scheme = proto
		}
	} else if r.TLS != nil {
		scheme = "https"
	}
	host := strings.TrimSpace(r.Header.Get("X-Forwarded-Host"))
	if host != "" {
		if first, _, ok := strings.Cut(host, ","); ok {
			host = strings.TrimSpace(first)
		}
	}
	if host == "" {
		host = r.Host
	}
	return fmt.Sprintf("%s://%s", scheme, host)
}

func (h *Handler) feedPrefixURL(r *http.Request) (string, feedContext) {
	fc, _ := r.Context().Value(feedMetaKey{}).(feedContext)
	if fc.prefix == "" {
		fc.prefix = "/opds"
	}
	if fc.variant == "" {
		fc.variant = model.VariantStandard
	}
	return h.baseURL(r) + fc.prefix, fc
}

// Atom / OPDS 1.2 XML types

type atomFeed struct {
	XMLName xml.Name    `xml:"feed"`
	Xmlns   string      `xml:"xmlns,attr"`
	XmlnsDC string      `xml:"xmlns:dc,attr"`
	XmlnsOP string      `xml:"xmlns:opds,attr"`
	ID      string      `xml:"id"`
	Title   string      `xml:"title"`
	Updated string      `xml:"updated"`
	Author  *atomAuthor `xml:"author,omitempty"`
	Links   []atomLink  `xml:"link"`
	Entries []atomEntry `xml:"entry"`
}

type atomAuthor struct {
	Name string `xml:"name"`
}

type atomLink struct {
	Rel    string `xml:"rel,attr"`
	Href   string `xml:"href,attr"`
	Type   string `xml:"type,attr,omitempty"`
	Title  string `xml:"title,attr,omitempty"`
	Length int64  `xml:"length,attr,omitempty"`
}

type atomEntry struct {
	ID         string         `xml:"id"`
	Title      string         `xml:"title"`
	Updated    string         `xml:"updated"`
	Authors    []atomAuthor   `xml:"author,omitempty"`
	Summary    *atomText      `xml:"summary,omitempty"`
	Content    *atomText      `xml:"content,omitempty"`
	Issued     string         `xml:"dc:issued,omitempty"`
	Categories []atomCategory `xml:"category,omitempty"`
	Links      []atomLink     `xml:"link"`
}

type atomText struct {
	Type string `xml:"type,attr,omitempty"`
	Body string `xml:",chardata"`
}

type atomCategory struct {
	Scheme string `xml:"scheme,attr,omitempty"`
	Term   string `xml:"term,attr"`
	Label  string `xml:"label,attr,omitempty"`
}

type openSearchDescription struct {
	XMLName     xml.Name        `xml:"OpenSearchDescription"`
	Xmlns       string          `xml:"xmlns,attr"`
	ShortName   string          `xml:"ShortName"`
	Description string          `xml:"Description"`
	InputEnc    string          `xml:"InputEncoding"`
	OutputEnc   string          `xml:"OutputEncoding"`
	URL         []openSearchURL `xml:"Url"`
}

type openSearchURL struct {
	Type     string `xml:"type,attr"`
	Template string `xml:"template,attr"`
}

func newFeed(id, title, selfHref, rootHref, searchHref, selfType string, updated time.Time) atomFeed {
	if updated.IsZero() {
		updated = time.Now().UTC()
	}
	return atomFeed{
		Xmlns:   "http://www.w3.org/2005/Atom",
		XmlnsDC: "http://purl.org/dc/terms/",
		XmlnsOP: "http://opds-spec.org/2010/catalog",
		ID:      id,
		Title:   title,
		Updated: updated.UTC().Format(time.RFC3339),
		Author:  &atomAuthor{Name: "Spine"},
		Links: []atomLink{
			{Rel: "self", Href: selfHref, Type: selfType},
			{Rel: "start", Href: rootHref, Type: mimeNavFeed},
			{Rel: "search", Href: searchHref, Type: "application/opensearchdescription+xml", Title: "Search Spine"},
		},
	}
}

func (h *Handler) handleRoot(w http.ResponseWriter, r *http.Request) {
	prefixURL, fc := h.feedPrefixURL(r)
	now := time.Now().UTC()
	title := "Spine Library"
	if fc.variant == model.VariantPicco {
		title = "Spine Library (Picco)"
	}

	feed := newFeed(
		"urn:spine:root",
		title,
		prefixURL+"/",
		prefixURL+"/",
		prefixURL+"/opensearch.xml",
		mimeNavFeed,
		now,
	)
	nowStr := now.Format(time.RFC3339)
	feed.Entries = []atomEntry{
		{
			ID:      "urn:spine:recent",
			Title:   "Recently Added",
			Updated: nowStr,
			Content: &atomText{Type: "text", Body: "Newest books added to Spine"},
			Links: []atomLink{
				{Rel: "subsection", Href: prefixURL + "/recent", Type: mimeAcqFeed},
			},
		},
		{
			ID:      "urn:spine:all",
			Title:   "All Books",
			Updated: nowStr,
			Content: &atomText{Type: "text", Body: "Complete catalog ordered by title"},
			Links: []atomLink{
				{Rel: "subsection", Href: prefixURL + "/all", Type: mimeAcqFeed},
			},
		},
		{
			ID:      "urn:spine:series",
			Title:   "Series",
			Updated: nowStr,
			Content: &atomText{Type: "text", Body: "Browse books grouped by series"},
			Links: []atomLink{
				{Rel: "subsection", Href: prefixURL + "/series", Type: mimeNavFeed},
			},
		},
		{
			ID:      "urn:spine:shelves",
			Title:   "Shelves",
			Updated: nowStr,
			Content: &atomText{Type: "text", Body: "Personal and shared reading shelves"},
			Links: []atomLink{
				{Rel: "subsection", Href: prefixURL + "/shelves", Type: mimeNavFeed},
			},
		},
	}

	for _, personal := range personalFeeds {
		feed.Entries = append(feed.Entries, personal.entry(prefixURL, nowStr))
	}
	writeXML(w, http.StatusOK, mimeNavFeedUTF8, feed)
}

func (h *Handler) handleRecent(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	page, limit, offset := acquisitionPagination(r)
	res, err := h.library.ListBooks(r.Context(), library.ListBooksFilter{
		UserID: user.ID,
		Sort:   "recent",
		Limit:  limit,
		Offset: offset,
	})
	if err != nil {
		h.log.Error("opds list recent books", "error", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	h.writeAcquisitionFeed(w, r, "urn:spine:recent", "Recently Added", "/recent", "", res, page, limit)
}

func (h *Handler) handleAll(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	page, limit, offset := acquisitionPagination(r)
	res, err := h.library.ListBooks(r.Context(), library.ListBooksFilter{
		UserID: user.ID,
		Sort:   "title",
		Limit:  limit,
		Offset: offset,
	})
	if err != nil {
		h.log.Error("opds list all books", "error", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	h.writeAcquisitionFeed(w, r, "urn:spine:all", "All Books", "/all", "", res, page, limit)
}

func (h *Handler) handleSeriesList(w http.ResponseWriter, r *http.Request) {
	page, limit, offset := parsePagination(r, maxPageLimit)
	seriesList, err := h.library.ListOPDSSeries(r.Context(), limit+1, offset)
	if err != nil {
		h.log.Error("opds list series", "error", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}

	prefixURL, _ := h.feedPrefixURL(r)
	now := time.Now().UTC()
	p := feedPage{path: "/series", number: page, limit: limit, hasNext: len(seriesList) > limit}
	feed := p.newFeed(prefixURL, "urn:spine:series", "Series", mimeNavFeed, now)

	nowStr := now.Format(time.RFC3339)
	for _, s := range seriesList[:min(limit, len(seriesList))] {
		href := prefixURL + "/series/" + url.PathEscape(s.Name)
		summary := fmt.Sprintf("%d books", s.BookCount)
		if s.BookCount == 1 {
			summary = "1 book"
		}
		entry := atomEntry{
			ID:      "urn:spine:series:" + url.PathEscape(s.Name),
			Title:   s.Name,
			Updated: nowStr,
			Content: &atomText{Type: "text", Body: summary},
			Links: []atomLink{
				{Rel: "subsection", Href: href, Type: mimeAcqFeed},
			},
		}
		feed.Entries = append(feed.Entries, entry)
	}

	writeXML(w, http.StatusOK, mimeNavFeedUTF8, feed)
}

func (h *Handler) handleSeriesBooks(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	rawName := chi.URLParam(r, "name")
	name, err := url.PathUnescape(rawName)
	if err != nil {
		name = rawName
	}
	page, limit, offset := acquisitionPagination(r)
	res, err := h.library.ListBooks(r.Context(), library.ListBooksFilter{
		UserID: user.ID,
		Series: name,
		Sort:   "series",
		Limit:  limit,
		Offset: offset,
	})
	if err != nil {
		h.log.Error("opds list series books", "series", name, "error", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	pathSuffix := "/series/" + url.PathEscape(name)
	h.writeAcquisitionFeed(w, r, "urn:spine:series:"+url.PathEscape(name), name, pathSuffix, "", res, page, limit)
}

func (h *Handler) handleShelvesList(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	page, limit, offset := parsePagination(r, maxPageLimit)
	shelves, err := h.library.ListOPDSShelves(r.Context(), user.ID, limit+1, offset)
	if err != nil {
		h.log.Error("opds list shelves", "error", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}

	prefixURL, _ := h.feedPrefixURL(r)
	now := time.Now().UTC()
	p := feedPage{path: "/shelves", number: page, limit: limit, hasNext: len(shelves) > limit}
	feed := p.newFeed(prefixURL, "urn:spine:shelves", "Shelves", mimeNavFeed, now)

	for _, sh := range shelves[:min(limit, len(shelves))] {
		href := prefixURL + "/shelves/" + sh.ID.String()
		summary := fmt.Sprintf("%d books", sh.BookCount)
		if sh.BookCount == 1 {
			summary = "1 book"
		}
		feed.Entries = append(feed.Entries, atomEntry{
			ID:      "urn:spine:shelf:" + sh.ID.String(),
			Title:   sh.Name,
			Updated: sh.CreatedAt.UTC().Format(time.RFC3339),
			Content: &atomText{Type: "text", Body: summary},
			Links: []atomLink{
				{Rel: "subsection", Href: href, Type: mimeAcqFeed},
			},
		})
	}

	writeXML(w, http.StatusOK, mimeNavFeedUTF8, feed)
}

func (h *Handler) handleShelfBooks(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	shelfID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "Invalid shelf ID", http.StatusBadRequest)
		return
	}
	sh, err := h.library.GetShelf(r.Context(), user.ID, shelfID)
	if err != nil {
		if errors.Is(err, library.ErrShelfNotFound) {
			http.Error(w, "Not Found", http.StatusNotFound)
			return
		}
		h.log.Error("opds get shelf", "shelf_id", shelfID, "error", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}

	page, limit, offset := acquisitionPagination(r)
	res, err := h.library.ListBooks(r.Context(), library.ListBooksFilter{
		UserID:  user.ID,
		ShelfID: &shelfID,
		Sort:    "recent",
		Limit:   limit,
		Offset:  offset,
	})
	if err != nil {
		h.log.Error("opds list shelf books", "shelf_id", shelfID, "error", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	pathSuffix := "/shelves/" + shelfID.String()
	h.writeAcquisitionFeed(w, r, "urn:spine:shelf:"+shelfID.String(), sh.Name, pathSuffix, "", res, page, limit)
}

func (h *Handler) handleSearch(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		q = strings.TrimSpace(r.URL.Query().Get("query"))
	}
	page, limit, offset := acquisitionPagination(r)
	res, err := h.library.ListBooks(r.Context(), library.ListBooksFilter{
		UserID: user.ID,
		Query:  q,
		Sort:   "recent",
		Limit:  limit,
		Offset: offset,
	})
	if err != nil {
		h.log.Error("opds search books", "query", q, "error", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	title := "Search Results"
	if q != "" {
		title = fmt.Sprintf("Search: %s", q)
	}
	h.writeAcquisitionFeed(w, r, "urn:spine:search:"+url.QueryEscape(q), title, "/search", q, res, page, limit)
}

func (h *Handler) handleOpenSearch(w http.ResponseWriter, r *http.Request) {
	prefixURL, _ := h.feedPrefixURL(r)
	desc := openSearchDescription{
		Xmlns:       "http://a9.com/-/spec/opensearch/1.1/",
		ShortName:   "Spine",
		Description: "Search Spine ebook library",
		InputEnc:    "UTF-8",
		OutputEnc:   "UTF-8",
		URL: []openSearchURL{
			{
				Type:     mimeAcqFeed,
				Template: prefixURL + "/search?q={searchTerms}",
			},
		},
	}
	writeXML(w, http.StatusOK, mimeOpenSearch, desc)
}

func (h *Handler) handleDownload(w http.ResponseWriter, r *http.Request) {
	bookID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "Invalid book ID", http.StatusBadRequest)
		return
	}
	_, fc := h.feedPrefixURL(r)
	variant := fc.variant
	if qv := strings.TrimSpace(r.URL.Query().Get("variant")); qv != "" {
		variant = qv
	}

	bf, err := h.library.GetBookFile(r.Context(), bookID, variant)
	if err != nil {
		if errors.Is(err, library.ErrBookNotFound) || errors.Is(err, library.ErrFileNotFound) {
			http.Error(w, "Not Found", http.StatusNotFound)
			return
		}
		h.log.Error("opds get book file", "book_id", bookID, "variant", variant, "error", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}

	f, err := os.Open(bf.FilePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			http.Error(w, "File Not Found", http.StatusNotFound)
			return
		}
		h.log.Error("opds open book file", "path", bf.FilePath, "error", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}

	safeName := sanitizeContentDispositionFilename(bf.FileName)
	if bf.Variant == model.VariantPicco {
		safeName, err = h.library.ReservePiccoFilename(r.Context(), bf, safeName)
		if err != nil {
			h.log.Error("opds reserve Picco filename", "book_id", bookID, "error", err)
			http.Error(w, "Internal Server Error", http.StatusInternalServerError)
			return
		}
	}
	w.Header().Set("Content-Type", mimeEPUB)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, safeName))
	if bf.SHA256 != "" {
		w.Header().Set("ETag", fmt.Sprintf("%q", bf.SHA256))
	}
	http.ServeContent(w, r, safeName, fi.ModTime(), f)
}

func (h *Handler) coverPath(w http.ResponseWriter, r *http.Request) string {
	bookID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "Invalid book ID", http.StatusBadRequest)
		return ""
	}
	book, err := h.library.GetBook(r.Context(), bookID)
	if err != nil {
		if errors.Is(err, library.ErrBookNotFound) {
			http.Error(w, "Not Found", http.StatusNotFound)
			return ""
		}
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return ""
	}
	coverPath := h.library.GetCoverFilePath(book)
	if coverPath == "" {
		http.Error(w, "Cover Not Found", http.StatusNotFound)
	}
	return coverPath
}

func (h *Handler) handleCover(w http.ResponseWriter, r *http.Request) {
	coverPath := h.coverPath(w, r)
	if coverPath == "" {
		return
	}
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Set("Content-Type", mimeFromCoverPath(coverPath))
	http.ServeFile(w, r, coverPath)
}

type feedPage struct {
	path, query   string
	number, limit int
	hasNext       bool
}

func (p feedPage) newFeed(prefixURL, id, title, feedType string, updated time.Time) atomFeed {
	href := func(number int) string {
		params := url.Values{}
		if p.query != "" {
			params.Set("q", p.query)
		}
		if number > 1 {
			params.Set("page", strconv.Itoa(number))
		}
		if p.limit != defaultPageLimit {
			params.Set("limit", strconv.Itoa(p.limit))
		}
		u := prefixURL + p.path
		if enc := params.Encode(); enc != "" {
			u += "?" + enc
		}
		return u
	}
	feed := newFeed(
		id,
		title,
		href(p.number),
		prefixURL+"/",
		prefixURL+"/opensearch.xml",
		feedType,
		updated,
	)
	if p.number > 1 {
		// Keep the existing Atom relation alongside the shorter IANA spelling.
		previous := href(p.number - 1)
		feed.Links = append(feed.Links,
			atomLink{Rel: "previous", Href: previous, Type: feedType},
			atomLink{Rel: "prev", Href: previous, Type: feedType},
		)
	}
	if p.hasNext {
		feed.Links = append(feed.Links, atomLink{Rel: "next", Href: href(p.number + 1), Type: feedType})
	}
	return feed
}

func (h *Handler) writeAcquisitionFeed(
	w http.ResponseWriter,
	r *http.Request,
	feedID, title, pathSuffix, query string,
	res *library.ListBooksResult,
	page, limit int,
) {
	prefixURL, fc := h.feedPrefixURL(r)

	var latestUpdated time.Time
	for _, item := range res.Items {
		if item.Book.UpdatedAt.After(latestUpdated) {
			latestUpdated = item.Book.UpdatedAt
		}
	}

	p := feedPage{path: pathSuffix, query: query, number: page, limit: limit, hasNext: page*limit < res.Total}
	feed := p.newFeed(prefixURL, feedID, title, mimeAcqFeed, latestUpdated)
	summaryBytes := 2048
	if fc.variant == model.VariantPicco {
		summaryBytes = 512
	}

	for _, item := range res.Items {
		b := item.Book
		authors := make([]atomAuthor, 0, len(b.Authors))
		for _, a := range b.Authors {
			if n := strings.TrimSpace(a.Name); n != "" {
				authors = append(authors, atomAuthor{Name: n})
			}
		}
		if len(authors) == 0 && b.AuthorsText != "" {
			authors = append(authors, atomAuthor{Name: b.AuthorsText})
		}

		var fileSize int64
		for _, f := range item.Files {
			if f.Variant == fc.variant {
				fileSize = f.SizeBytes
				break
			}
		}

		downloadHref := prefixURL + "/books/" + b.ID.String() + "/download"
		if fc.variant == model.VariantPicco {
			downloadHref += "?variant=picco"
		}

		links := []atomLink{
			{
				Rel:    relAcquisition,
				Href:   downloadHref,
				Type:   mimeEPUB,
				Title:  "Download EPUB",
				Length: fileSize,
			},
		}

		if b.CoverPath != "" {
			bookHref := prefixURL + "/books/" + b.ID.String()
			coverMIME := mimeFromCoverPath(b.CoverPath)
			links = append(links,
				atomLink{Rel: relImage, Href: bookHref + "/cover", Type: coverMIME},
				atomLink{Rel: relImageThumb, Href: bookHref + "/thumbnail", Type: thumbnailMIME},
			)
		}

		categories := make([]atomCategory, 0, len(b.Tags))
		for _, tag := range b.Tags {
			if t := strings.TrimSpace(tag); t != "" {
				categories = append(categories, atomCategory{Term: t, Label: t})
			}
		}

		entry := atomEntry{
			ID:         "urn:spine:book:" + b.ID.String(),
			Title:      b.Title,
			Updated:    b.UpdatedAt.UTC().Format(time.RFC3339),
			Authors:    authors,
			Categories: categories,
			Links:      links,
		}
		description := b.Description
		switch {
		case strings.HasPrefix(pathSuffix, "/series/"):
			description = seriesSummary(b, title)
		case pathSuffix == "/next-in-series":
			description = seriesSummary(b, "")
		}
		if description != "" {
			if len(description) > summaryBytes {
				description = strings.ToValidUTF8(description[:summaryBytes], "")
			}
			entry.Summary = &atomText{Type: "text", Body: description}
		}
		if b.PublishedYear != nil && *b.PublishedYear > 0 {
			entry.Issued = strconv.Itoa(*b.PublishedYear)
		}

		feed.Entries = append(feed.Entries, entry)
	}

	writeXML(w, http.StatusOK, mimeAcqFeedUTF8, feed)
}

// A shared recommendation can advance multiple series. A series page only
// needs the position in the series being browsed, not the primary position.
func seriesSummary(book model.Book, selected string) string {
	labels := make([]string, 0, len(book.Series))
	for _, membership := range book.Series {
		if selected != "" && membership.Name != selected {
			continue
		}
		label := membership.Name
		if membership.Position != nil {
			label += " #" + strconv.FormatFloat(*membership.Position, 'f', -1, 64)
		}
		labels = append(labels, label)
	}
	if len(labels) == 0 {
		return book.Description
	}
	summary := strings.Join(labels, " · ")
	if book.Description != "" {
		summary += "\n\n" + book.Description
	}
	return summary
}

func acquisitionPagination(r *http.Request) (page, limit, offset int) {
	fc, _ := r.Context().Value(feedMetaKey{}).(feedContext)
	if fc.variant == model.VariantPicco {
		return parsePagination(r, piccoPageLimit)
	}
	return parsePagination(r, maxPageLimit)
}

func parsePagination(r *http.Request, maxLimit int) (page, limit, offset int) {
	page = 1
	limit = min(defaultPageLimit, maxLimit)
	if v, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && v > 0 {
		limit = min(v, maxLimit)
	}
	if v, err := strconv.Atoi(r.URL.Query().Get("page")); err == nil && v > 0 {
		page = min(v, math.MaxInt/limit)
	}
	offset = (page - 1) * limit
	return page, limit, offset
}

func mimeFromCoverPath(coverPath string) string {
	switch strings.ToLower(filepath.Ext(coverPath)) {
	case ".png":
		return "image/png"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	default:
		return "image/jpeg"
	}
}

func sanitizeContentDispositionFilename(name string) string {
	name = filepath.Base(strings.TrimSpace(name))
	replacer := strings.NewReplacer(
		`"`, "",
		`\`, "",
		`/`, "-",
		`:`, "-",
		`*`, "",
		`?`, "",
		`<`, "",
		`>`, "",
		`|`, "",
		"\r", "",
		"\n", "",
	)
	name = strings.TrimSpace(replacer.Replace(name))
	if name == "" || name == "." || name == ".." {
		return "book.epub"
	}
	if !strings.EqualFold(filepath.Ext(name), ".epub") {
		name += ".epub"
	}
	return name
}

func writeXML(w http.ResponseWriter, status int, contentType string, payload any) {
	data, err := xml.MarshalIndent(payload, "", "  ")
	if err != nil {
		http.Error(w, "XML Marshal Error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(status)
	_, _ = w.Write([]byte(xml.Header))
	_, _ = w.Write(data)
}
