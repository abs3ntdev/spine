package epub

import (
	"archive/zip"
	"bytes"
	"cmp"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Metadata holds extracted or target EPUB bibliographic metadata and optional cover image.
type Metadata struct {
	Title       string
	Authors     []string
	Description string
	SeriesName  string
	SeriesIndex *float64
	ISBN13      string
	Language    string
	Tags        []string
	CoverData   []byte
	CoverMIME   string
}

type manifestItem struct {
	ID         string
	Href       string
	MediaType  string
	Properties string
}

type parsedOPF struct {
	meta         Metadata
	manifest     []manifestItem
	manifestByID map[string]manifestItem
	metaCoverRef string
	coverItem    *manifestItem
	coverZipPath string
	epub3        bool
	uniqueID     string
	packageISBN  string
}

func (p *parsedOPF) isPackageIdentifier(attrs []xml.Attr) bool {
	return p.uniqueID != "" && attrVal(attrs, "id") == p.uniqueID
}

func openEPUBZip(name string) (*zip.ReadCloser, error) {
	zr, err := zip.OpenReader(name)
	if err != nil && zr != nil {
		// Strict path checking returns an open archive alongside ErrInsecurePath.
		_ = zr.Close()
		return nil, err
	}
	return zr, err
}

// ParseMetadata opens an EPUB archive and extracts Dublin Core metadata,
// series info (calibre and EPUB3 collections), ISBN-13, and cover image bytes.
func ParseMetadata(epubPath string) (*Metadata, error) {
	zr, err := openEPUBZip(epubPath)
	if err != nil {
		return nil, fmt.Errorf("open epub zip: %w", err)
	}
	defer zr.Close()

	opfPath, err := findOPFPath(&zr.Reader)
	if err != nil {
		return nil, err
	}

	opfBytes, err := readZipEntry(&zr.Reader, opfPath)
	if err != nil {
		return nil, fmt.Errorf("read opf %q: %w", opfPath, err)
	}

	parsed, err := parseOPF(opfBytes, opfPath)
	if err != nil {
		return nil, fmt.Errorf("parse opf %q: %w", opfPath, err)
	}

	if parsed.coverZipPath != "" {
		data, err := readZipEntry(&zr.Reader, parsed.coverZipPath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("read cover %q: %w", parsed.coverZipPath, err)
		}
		if len(data) > 0 {
			parsed.meta.CoverData = data
			mime := ""
			if parsed.coverItem != nil {
				mime = strings.TrimSpace(parsed.coverItem.MediaType)
			}
			if mime == "" {
				mime = http.DetectContentType(data)
			}
			parsed.meta.CoverMIME = mime
		}
	}

	return &parsed.meta, nil
}

// BakeMetadata writes a valid EPUB zip to dstPath atomically, updating the OPF metadata
// (and cover image if len(meta.CoverData) > 0) while preserving all XHTML/CSS/font/other entries intact.
func BakeMetadata(srcPath, dstPath string, meta Metadata) error {
	zr, err := openEPUBZip(srcPath)
	if err != nil {
		return fmt.Errorf("open source epub: %w", err)
	}
	defer zr.Close()

	opfPath, err := findOPFPath(&zr.Reader)
	if err != nil {
		return err
	}

	opfBytes, err := readZipEntry(&zr.Reader, opfPath)
	if err != nil {
		return fmt.Errorf("read opf %q: %w", opfPath, err)
	}

	parsed, err := parseOPF(opfBytes, opfPath)
	if err != nil {
		return fmt.Errorf("parse opf %q: %w", opfPath, err)
	}

	var (
		newCoverZipPath string
		cover           manifestItem
		needNewCover    = len(meta.CoverData) > 0
	)

	if needNewCover {
		cover.MediaType = normalizeImageMIME(meta.CoverMIME, meta.CoverData)
		ext := extForImageMIME(cover.MediaType)

		old := parsed.coverItem
		oldExt := strings.ToLower(path.Ext(parsed.coverZipPath))
		if oldExt == ".jpeg" {
			oldExt = ".jpg"
		}
		if old != nil && old.ID != "" && oldExt == ext {
			cover.ID, cover.Href = old.ID, old.Href
		} else {
			// Other documents may reference the original image by path or ID.
			// Keep both and promote a new, collision-free manifest item instead.
			cover.ID = pickUniqueManifestID(parsed.manifestByID, "spine-cover-image")
			cover.Href = pickUniqueCoverHref(&zr.Reader, opfPath, parsed.manifest, ext)
		}
		newCoverZipPath = resolveOPFRelative(opfPath, cover.Href)
	}

	updatedOPF, err := rewriteOPF(opfBytes, parsed, meta, cover)
	if err != nil {
		return fmt.Errorf("rewrite opf: %w", err)
	}

	// Build destination atomically via temp file in dstPath's directory.
	dstDir := filepath.Dir(dstPath)
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return fmt.Errorf("create destination directory: %w", err)
	}

	tmpFile, err := os.CreateTemp(dstDir, ".spine-bake-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp epub: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	zw := zip.NewWriter(tmpFile)

	// Always write mimetype first with zip.Store per EPUB specification.
	mimetypeWritten := false
	for _, f := range zr.File {
		if f.Name == "mimetype" {
			if err := writeStoredMimetype(zw, f); err != nil {
				return err
			}
			mimetypeWritten = true
			break
		}
	}
	if !mimetypeWritten {
		if err := writeStoredBytes(zw, "mimetype", []byte("application/epub+zip")); err != nil {
			return err
		}
	}

	coverWritten := false
	for _, f := range zr.File {
		if f.Name == "mimetype" {
			continue
		}

		// Replace OPF entry with updated XML.
		if f.Name == opfPath {
			if err := writeDeflatedBytes(zw, f.Name, updatedOPF, f.Modified); err != nil {
				return fmt.Errorf("write updated opf: %w", err)
			}
			continue
		}

		if needNewCover && f.Name == newCoverZipPath {
			if err := writeDeflatedBytes(zw, newCoverZipPath, meta.CoverData, f.Modified); err != nil {
				return fmt.Errorf("write cover %q: %w", newCoverZipPath, err)
			}
			coverWritten = true
			continue
		}

		// Copy all other entries verbatim without altering bytes or recompressing.
		if err := copyZipEntry(zw, f); err != nil {
			return fmt.Errorf("copy zip entry %q: %w", f.Name, err)
		}
	}

	if needNewCover && !coverWritten {
		var modTime time.Time
		if len(zr.File) > 0 {
			modTime = zr.File[0].Modified
		}
		if err := writeDeflatedBytes(zw, newCoverZipPath, meta.CoverData, modTime); err != nil {
			return fmt.Errorf("write new cover %q: %w", newCoverZipPath, err)
		}
	}

	if err := zw.Close(); err != nil {
		return fmt.Errorf("close zip writer: %w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		return fmt.Errorf("sync temp epub: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("close temp epub: %w", err)
	}

	// Close source reader before rename so in-place srcPath == dstPath is always clean.
	_ = zr.Close()

	if err := os.Rename(tmpPath, dstPath); err != nil {
		return fmt.Errorf("rename temp epub to destination: %w", err)
	}
	cleanupTmp = false
	return nil
}

func findOPFPath(zr *zip.Reader) (string, error) {
	if containerData, err := readZipEntry(zr, "META-INF/container.xml"); err == nil {
		if opfPath, err := parseContainerXML(containerData); err == nil && opfPath != "" {
			return opfPath, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("read container.xml: %w", err)
	}

	for _, f := range zr.File {
		if strings.HasSuffix(strings.ToLower(f.Name), ".opf") {
			return f.Name, nil
		}
	}
	return "", errors.New("epub missing META-INF/container.xml and .opf file")
}

func parseContainerXML(data []byte) (string, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		if se.Name.Local == "rootfile" {
			for _, attr := range se.Attr {
				if attr.Name.Local == "full-path" && strings.TrimSpace(attr.Value) != "" {
					p := strings.TrimPrefix(path.Clean(strings.TrimSpace(attr.Value)), "/")
					return p, nil
				}
			}
		}
	}
	return "", errors.New("container.xml missing rootfile full-path")
}

func readZipFile(f *zip.File) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

func readZipEntry(zr *zip.Reader, target string) ([]byte, error) {
	cleanTarget := strings.TrimPrefix(path.Clean(target), "/")
	for _, f := range zr.File {
		if f.Name == target || strings.TrimPrefix(path.Clean(f.Name), "/") == cleanTarget {
			return readZipFile(f)
		}
	}
	// Case-insensitive fallback for quirky EPUBs.
	for _, f := range zr.File {
		if strings.EqualFold(strings.TrimPrefix(path.Clean(f.Name), "/"), cleanTarget) {
			return readZipFile(f)
		}
	}
	return nil, fmt.Errorf("zip entry %q: %w", target, os.ErrNotExist)
}

const (
	opfNS = "http://www.idpf.org/2007/opf"
	dcNS  = "http://purl.org/dc/elements/1.1/"
)

// Accept unqualified legacy fields but do not confuse extension elements
// with Dublin Core or OPF fields sharing the same local name.
func metadataName(name xml.Name) string {
	local := strings.ToLower(name.Local)
	if name.Space == "" || name.Space == opfNS || name.Space == dcNS {
		return local
	}
	return ""
}

func parseOPF(data []byte, opfPath string) (*parsedOPF, error) {
	out := &parsedOPF{
		manifestByID: make(map[string]manifestItem),
	}

	type collectionInfo struct {
		id   string
		name string
	}
	type refineVal struct {
		refines string
		value   string
	}

	var (
		inMetadata         bool
		inManifest         bool
		authorSet          = make(map[string]struct{})
		tagSet             = make(map[string]struct{})
		calibreSeries      string
		calibreSeriesIndex string
		collections        []collectionInfo
		groupPositions     []refineVal
		collectionTypes    []refineVal
		isbnFallback       string
	)

	dec := xml.NewDecoder(bytes.NewReader(data))
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}

		switch t := tok.(type) {
		case xml.StartElement:
			local := metadataName(t.Name)
			switch local {
			case "package":
				version := strings.TrimSpace(attrVal(t.Attr, "version"))
				out.epub3 = version == "3" || strings.HasPrefix(version, "3.")
				out.uniqueID = attrVal(t.Attr, "unique-identifier")
			case "metadata":
				inMetadata = true
				continue
			case "manifest":
				inManifest = true
				continue
			}

			if inMetadata {
				switch local {
				case "title":
					text, err := readElementText(dec)
					if err != nil {
						return nil, err
					}
					if out.meta.Title == "" && text != "" {
						out.meta.Title = text
					}
				case "creator":
					text, err := readElementText(dec)
					if err != nil {
						return nil, err
					}
					if text != "" {
						if _, exists := authorSet[text]; !exists {
							authorSet[text] = struct{}{}
							out.meta.Authors = append(out.meta.Authors, text)
						}
					}
				case "description":
					text, err := readElementText(dec)
					if err != nil {
						return nil, err
					}
					if out.meta.Description == "" && text != "" {
						out.meta.Description = text
					}
				case "subject":
					text, err := readElementText(dec)
					if err != nil {
						return nil, err
					}
					if text != "" {
						if _, exists := tagSet[text]; !exists {
							tagSet[text] = struct{}{}
							out.meta.Tags = append(out.meta.Tags, text)
						}
					}
				case "language":
					text, err := readElementText(dec)
					if err != nil {
						return nil, err
					}
					if out.meta.Language == "" && text != "" {
						out.meta.Language = text
					}
				case "identifier":
					text, err := readElementText(dec)
					if err != nil {
						return nil, err
					}
					isbn, identified := identifierISBN(text, t.Attr)
					switch {
					case !identified:
						isbnFallback = cmp.Or(isbnFallback, isbn)
					case out.isPackageIdentifier(t.Attr):
						out.packageISBN = isbn
					case out.meta.ISBN13 == "":
						out.meta.ISBN13 = isbn
					}
				case "meta":
					name := strings.TrimSpace(attrVal(t.Attr, "name"))
					content := strings.TrimSpace(attrVal(t.Attr, "content"))
					prop := strings.TrimSpace(attrVal(t.Attr, "property"))
					refines := strings.TrimSpace(attrVal(t.Attr, "refines"))
					id := strings.TrimSpace(attrVal(t.Attr, "id"))

					text, err := readElementText(dec)
					if err != nil {
						return nil, err
					}

					switch strings.ToLower(name) {
					case "calibre:series":
						if calibreSeries == "" && content != "" {
							calibreSeries = content
						}
					case "calibre:series_index":
						if calibreSeriesIndex == "" && content != "" {
							calibreSeriesIndex = content
						}
					case "cover":
						if out.metaCoverRef == "" && content != "" {
							out.metaCoverRef = content
						}
					}

					switch strings.ToLower(prop) {
					case "belongs-to-collection":
						if text != "" {
							collections = append(collections, collectionInfo{id: id, name: text})
						}
					case "group-position":
						if text != "" {
							groupPositions = append(groupPositions, refineVal{refines: refines, value: text})
						}
					case "collection-type":
						if text != "" {
							collectionTypes = append(collectionTypes, refineVal{refines: refines, value: strings.ToLower(text)})
						}
					}
				}
			} else if inManifest && local == "item" {
				item := manifestItem{
					ID:         strings.TrimSpace(attrVal(t.Attr, "id")),
					Href:       strings.TrimSpace(attrVal(t.Attr, "href")),
					MediaType:  strings.TrimSpace(attrVal(t.Attr, "media-type")),
					Properties: strings.TrimSpace(attrVal(t.Attr, "properties")),
				}
				out.manifest = append(out.manifest, item)
				if item.ID != "" {
					out.manifestByID[item.ID] = item
				}
			}

		case xml.EndElement:
			local := metadataName(t.Name)
			if local == "metadata" {
				inMetadata = false
			} else if local == "manifest" {
				inManifest = false
			}
		}
	}

	// A separate ISBN may correct the immutable package identifier.
	out.meta.ISBN13 = cmp.Or(out.meta.ISBN13, out.packageISBN, isbnFallback)

	// Resolve series (prefer EPUB3 belongs-to-collection, fall back to calibre:series).
	if len(collections) > 0 {
		typeByRef := make(map[string]string, len(collectionTypes))
		for _, ct := range collectionTypes {
			typeByRef[ct.refines] = ct.value
		}
		posByRef := make(map[string]string, len(groupPositions))
		for _, gp := range groupPositions {
			posByRef[gp.refines] = gp.value
		}

		chosen := collections[0]
		for _, c := range collections {
			if c.id != "" && typeByRef["#"+c.id] == "series" {
				chosen = c
				break
			}
		}
		out.meta.SeriesName = chosen.name

		posStr := ""
		if chosen.id != "" {
			posStr = posByRef["#"+chosen.id]
		}
		if posStr == "" && len(collections) == 1 {
			posStr = posByRef[""]
		}
		if posStr == "" {
			posStr = calibreSeriesIndex
		}
		if posStr != "" {
			if v, err := strconv.ParseFloat(strings.TrimSpace(posStr), 64); err == nil {
				out.meta.SeriesIndex = &v
			}
		}
	} else if calibreSeries != "" {
		out.meta.SeriesName = calibreSeries
		if calibreSeriesIndex != "" {
			if v, err := strconv.ParseFloat(strings.TrimSpace(calibreSeriesIndex), 64); err == nil {
				out.meta.SeriesIndex = &v
			}
		}
	}

	// Resolve cover manifest item.
	out.coverItem = findCoverManifestItem(out.manifest, out.manifestByID, out.metaCoverRef)
	if out.coverItem != nil && out.coverItem.Href != "" {
		out.coverZipPath = resolveOPFRelative(opfPath, out.coverItem.Href)
	}

	return out, nil
}

func findCoverManifestItem(items []manifestItem, byID map[string]manifestItem, metaCoverRef string) *manifestItem {
	// 1. EPUB3 properties="cover-image".
	for i := range items {
		if hasWordToken(items[i].Properties, "cover-image") {
			it := items[i]
			return &it
		}
	}
	// 2. EPUB2 <meta name="cover" content="..."/>.
	if metaCoverRef != "" {
		if it, ok := byID[metaCoverRef]; ok {
			return &it
		}
		for i := range items {
			if items[i].Href == metaCoverRef || path.Base(items[i].Href) == metaCoverRef {
				it := items[i]
				return &it
			}
		}
	}
	// 3. Common fallback IDs for image manifest items.
	for _, candidateID := range []string{"cover-image", "cover"} {
		if it, ok := byID[candidateID]; ok && strings.HasPrefix(strings.ToLower(it.MediaType), "image/") {
			return &it
		}
	}
	return nil
}

func resolveOPFRelative(opfPath, href string) string {
	unescaped, err := url.PathUnescape(href)
	if err != nil {
		unescaped = href
	}
	opfDir := path.Dir(opfPath)
	if opfDir == "." || opfDir == "" {
		return strings.TrimPrefix(path.Clean(unescaped), "/")
	}
	return strings.TrimPrefix(path.Clean(path.Join(opfDir, unescaped)), "/")
}

func readElementText(dec *xml.Decoder) (string, error) {
	var b strings.Builder
	depth := 1
	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return "", err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
		case xml.EndElement:
			depth--
		case xml.CharData:
			b.Write(t)
		}
	}
	return strings.TrimSpace(b.String()), nil
}

func attrVal(attrs []xml.Attr, local string) string {
	for _, a := range attrs {
		if strings.EqualFold(a.Name.Local, local) {
			return a.Value
		}
	}
	return ""
}

func hasWordToken(s, target string) bool {
	for _, tok := range strings.Fields(s) {
		if tok == target {
			return true
		}
	}
	return false
}

var isbn13Pattern = regexp.MustCompile(`(?:^|[^0-9])(97[89][0-9]{10})(?:[^0-9]|$)`)
var digits13Pattern = regexp.MustCompile(`^[0-9]{13}$`)

func extractISBN13(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if strings.HasPrefix(s, "urn:") && !strings.HasPrefix(s, "urn:isbn:") {
		return ""
	}
	s = strings.TrimPrefix(s, "urn:isbn:")
	s = strings.TrimPrefix(s, "isbn:")
	s = strings.TrimSpace(s)

	var digits strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			digits.WriteRune(r)
		} else if r == '-' || r == ' ' {
			continue
		} else {
			digits.WriteRune(' ')
		}
	}
	cleaned := digits.String()
	if m := isbn13Pattern.FindStringSubmatch(cleaned); len(m) == 2 {
		return m[1]
	}
	compact := strings.ReplaceAll(cleaned, " ", "")
	if digits13Pattern.MatchString(compact) {
		return compact
	}
	return ""
}

// Decode in the package's namespace context and splice only the two sections
// we edit. Re-encoding the whole document would lose lexical XML prefixes.
func rewriteOPF(data []byte, parsed *parsedOPF, meta Metadata, cover manifestItem) ([]byte, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var out bytes.Buffer
	var last int64
	var metadataFound, manifestFound bool
	for {
		start := dec.InputOffset()
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local == "package" {
			continue
		}
		name := metadataName(se.Name)
		if name != "metadata" && !(name == "manifest" && cover.ID != "") {
			if err := dec.Skip(); err != nil {
				return nil, err
			}
			continue
		}
		open := string(data[start:dec.InputOffset()])
		qualified := open[1:strings.IndexAny(open, " \t\r\n/>")]
		prefix := strings.TrimSuffix(qualified, se.Name.Local)
		children, err := readChildren(dec, data)
		if err != nil {
			return nil, err
		}
		out.Write(data[last:start])
		out.WriteString(strings.TrimSuffix(strings.TrimSuffix(open, ">"), "/") + ">")
		if name == "metadata" {
			metadataFound = true
			writeMetadata(&out, prefix, children, parsed, meta, cover.ID)
		} else {
			manifestFound = true
			if err := writeManifest(&out, prefix, children, cover, parsed.epub3); err != nil {
				return nil, err
			}
		}
		fmt.Fprintf(&out, "\n  </%s>", qualified)
		last = dec.InputOffset()
	}
	if !metadataFound || (cover.ID != "" && !manifestFound) {
		return nil, errors.New("opf missing metadata or manifest")
	}
	out.Write(data[last:])
	return out.Bytes(), nil
}

type rawChildElement struct {
	raw       string
	openEnd   int64
	text      string
	localName string
	attrs     []xml.Attr
}

func readChildren(dec *xml.Decoder, data []byte) ([]rawChildElement, error) {
	var children []rawChildElement
	for {
		startOff := dec.InputOffset()
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}

		switch t := tok.(type) {
		case xml.EndElement:
			return children, nil
		case xml.StartElement:
			openEnd := dec.InputOffset() - startOff
			text, err := readElementText(dec)
			if err != nil {
				return nil, err
			}
			children = append(children, rawChildElement{
				raw:       string(data[startOff:dec.InputOffset()]),
				openEnd:   openEnd,
				text:      text,
				localName: metadataName(t.Name),
				attrs:     t.Attr,
			})
		}
	}
}

func writeMetadata(
	out *bytes.Buffer,
	prefix string,
	children []rawChildElement,
	parsed *parsedOPF,
	meta Metadata,
	coverID string,
) {
	kept, hasISBN := filterMetadataChildren(children, parsed, meta, coverID != "")
	for _, raw := range kept {
		out.WriteString("\n    " + raw)
	}
	// Scope the DC binding to generated elements; a publisher may already
	// bind the literal prefix "dc" to another vocabulary.
	dc := func(name, value string) {
		if value != "" {
			fmt.Fprintf(out, "\n    <dc:%s xmlns:dc=\"%s\">%s</dc:%s>", name, dcNS, escapeXMLText(value), name)
		}
	}
	dc("title", meta.Title)
	for _, author := range meta.Authors {
		dc("creator", strings.TrimSpace(author))
	}
	dc("description", meta.Description)
	for _, tag := range meta.Tags {
		dc("subject", strings.TrimSpace(tag))
	}
	dc("language", meta.Language)
	if meta.ISBN13 != "" && !hasISBN {
		dc("identifier", "urn:isbn:"+meta.ISBN13)
	}
	name := prefix + "meta"
	legacy := func(key, value string) {
		fmt.Fprintf(out, "\n    <%s name=\"%s\" content=\"%s\"/>", name, key, escapeXMLAttr(value))
	}
	property := func(key, attrs, value string) {
		fmt.Fprintf(out, "\n    <%s property=\"%s\"%s>%s</%s>", name, key, attrs, escapeXMLText(value), name)
	}
	if coverID != "" {
		legacy("cover", coverID)
	}
	if parsed.epub3 {
		property("dcterms:modified", "", time.Now().UTC().Format(time.RFC3339))
	}
	if meta.SeriesName == "" {
		return
	}
	legacy("calibre:series", meta.SeriesName)
	var index string
	if meta.SeriesIndex != nil {
		index = strconv.FormatFloat(*meta.SeriesIndex, 'f', -1, 64)
		legacy("calibre:series_index", index)
	}
	if parsed.epub3 {
		property("belongs-to-collection", ` id="spine-series"`, meta.SeriesName)
		property("collection-type", ` refines="#spine-series"`, "series")
		if index != "" {
			property("group-position", ` refines="#spine-series"`, index)
		}
	}
}

func filterMetadataChildren(
	children []rawChildElement,
	parsed *parsedOPF,
	meta Metadata,
	updateCover bool,
) ([]string, bool) {
	hasISBN := meta.ISBN13 != "" && meta.ISBN13 == parsed.packageISBN
	droppedIDs := make(map[string]struct{})
	dropFlags := make([]bool, len(children))

	for i, ch := range children {
		drop := false
		switch ch.localName {
		case "identifier":
			// IDPF font obfuscation derives its key from the package identifier.
			if meta.ISBN13 == "" || parsed.isPackageIdentifier(ch.attrs) {
				continue
			}
			isbn, identified := identifierISBN(ch.text, ch.attrs)
			if !identified {
				continue
			}
			if hasISBN {
				drop = true
			} else if isbn != meta.ISBN13 {
				open := ch.raw[:ch.openEnd]
				close := ch.raw[strings.LastIndex(ch.raw, "</"):]
				children[i].raw = open + "urn:isbn:" + escapeXMLText(meta.ISBN13) + close
			}
			hasISBN = true
		case "title":
			drop = meta.Title != ""
		case "creator":
			drop = len(meta.Authors) > 0
		case "description":
			drop = meta.Description != ""
		case "subject":
			drop = len(meta.Tags) > 0
		case "language":
			drop = meta.Language != ""
		case "meta":
			name := strings.ToLower(strings.TrimSpace(attrVal(ch.attrs, "name")))
			prop := strings.ToLower(strings.TrimSpace(attrVal(ch.attrs, "property")))
			if meta.SeriesName != "" {
				if name == "calibre:series" || name == "calibre:series_index" ||
					prop == "belongs-to-collection" || prop == "group-position" || prop == "collection-type" {
					drop = true
				}
			}
			if updateCover && name == "cover" {
				drop = true
			}
			if parsed.epub3 && prop == "dcterms:modified" && attrVal(ch.attrs, "refines") == "" {
				drop = true
			}
		}
		if drop {
			dropFlags[i] = true
			if id := strings.TrimSpace(attrVal(ch.attrs, "id")); id != "" {
				droppedIDs["#"+id] = struct{}{}
			}
		}
	}

	// Also drop any <meta refines="#droppedID"> entries that pointed to replaced elements.
	if len(droppedIDs) > 0 {
		for i, ch := range children {
			if dropFlags[i] || ch.localName != "meta" {
				continue
			}
			refines := strings.TrimSpace(attrVal(ch.attrs, "refines"))
			if _, ok := droppedIDs[refines]; ok {
				dropFlags[i] = true
			}
		}
	}

	kept := make([]string, 0, len(children))
	for i, ch := range children {
		if !dropFlags[i] {
			kept = append(kept, ch.raw)
		}
	}
	return kept, hasISBN
}

// Unmarked 13-digit values are a parsing fallback, not safe rewrite targets.
func identifierISBN(text string, attrs []xml.Attr) (string, bool) {
	isbn := extractISBN13(text)
	if isbn == "" {
		return "", false
	}
	identified := strings.HasPrefix(isbn, "978") || strings.HasPrefix(isbn, "979") ||
		strings.Contains(strings.ToLower(attrVal(attrs, "scheme")), "isbn") ||
		strings.Contains(strings.ToLower(text), "isbn:")
	return isbn, identified
}

func writeManifest(out *bytes.Buffer, prefix string, children []rawChildElement, cover manifestItem, epub3 bool) error {
	found := false
	for _, ch := range children {
		out.WriteString("\n    ")
		selected := attrVal(ch.attrs, "id") == cover.ID
		props := attrVal(ch.attrs, "properties")
		if ch.localName != "item" || (!selected && !hasWordToken(props, "cover-image")) {
			out.WriteString(ch.raw)
			continue
		}
		// RawToken retains the original prefixes, including extension attributes.
		tok, err := xml.NewDecoder(strings.NewReader(ch.raw)).RawToken()
		if err != nil {
			return err
		}
		se := tok.(xml.StartElement)
		out.WriteString("<" + qualifiedName(se.Name))
		for _, attr := range se.Attr {
			key := qualifiedName(attr.Name)
			if key == "properties" || (selected && key == "media-type") {
				continue
			}
			fmt.Fprintf(out, ` %s="%s"`, key, escapeXMLAttr(attr.Value))
		}
		if selected {
			found = true
			fmt.Fprintf(out, ` media-type="%s"`, escapeXMLAttr(cover.MediaType))
		}
		remaining := make([]string, 0)
		for _, prop := range strings.Fields(props) {
			if prop != "cover-image" {
				remaining = append(remaining, prop)
			}
		}
		if epub3 && selected {
			remaining = append(remaining, "cover-image")
		}
		if len(remaining) > 0 {
			fmt.Fprintf(out, ` properties="%s"`, escapeXMLAttr(strings.Join(remaining, " ")))
		}
		out.WriteString("/>")
	}
	if !found {
		fmt.Fprintf(out, "\n    <%sitem id=\"%s\" href=\"%s\" media-type=\"%s\"",
			prefix, escapeXMLAttr(cover.ID), escapeXMLAttr(cover.Href), escapeXMLAttr(cover.MediaType))
		if epub3 {
			out.WriteString(` properties="cover-image"`)
		}
		out.WriteString("/>")
	}
	return nil
}

func qualifiedName(name xml.Name) string {
	if name.Space != "" {
		return name.Space + ":" + name.Local
	}
	return name.Local
}

func pickUniqueManifestID(byID map[string]manifestItem, base string) string {
	if _, exists := byID[base]; !exists {
		return base
	}
	for i := 2; ; i++ {
		cand := fmt.Sprintf("%s-%d", base, i)
		if _, exists := byID[cand]; !exists {
			return cand
		}
	}
}

func pickUniqueCoverHref(zr *zip.Reader, opfPath string, manifest []manifestItem, ext string) string {
	const baseName = "spine-cover"
	existing := make(map[string]struct{}, len(zr.File))
	for _, f := range zr.File {
		existing[strings.ToLower(strings.TrimPrefix(path.Clean(f.Name), "/"))] = struct{}{}
	}
	for _, item := range manifest {
		existing[strings.ToLower(resolveOPFRelative(opfPath, item.Href))] = struct{}{}
	}
	cand := baseName + ext
	if _, ok := existing[strings.ToLower(resolveOPFRelative(opfPath, cand))]; !ok {
		return cand
	}
	for i := 2; ; i++ {
		cand = fmt.Sprintf("%s-%d%s", baseName, i, ext)
		if _, ok := existing[strings.ToLower(resolveOPFRelative(opfPath, cand))]; !ok {
			return cand
		}
	}
}

func normalizeImageMIME(mime string, data []byte) string {
	m := strings.ToLower(strings.TrimSpace(strings.Split(mime, ";")[0]))
	switch m {
	case "image/jpg":
		return "image/jpeg"
	case "image/jpeg", "image/png", "image/webp", "image/gif":
		return m
	}
	detected := strings.ToLower(strings.TrimSpace(strings.Split(http.DetectContentType(data), ";")[0]))
	if strings.HasPrefix(detected, "image/") {
		return detected
	}
	return "image/jpeg"
}

func extForImageMIME(mime string) string {
	switch strings.ToLower(mime) {
	case "image/png":
		return ".png"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	default:
		return ".jpg"
	}
}

func escapeXMLText(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

func escapeXMLAttr(s string) string {
	escaped := escapeXMLText(s)
	escaped = strings.ReplaceAll(escaped, `"`, "&quot;")
	escaped = strings.ReplaceAll(escaped, `'`, "&#39;")
	return escaped
}

func writeStoredMimetype(zw *zip.Writer, f *zip.File) error {
	rc, err := f.Open()
	if err != nil {
		return fmt.Errorf("open mimetype: %w", err)
	}
	data, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		return fmt.Errorf("read mimetype: %w", err)
	}
	return writeStoredBytes(zw, "mimetype", data)
}

func writeStoredBytes(zw *zip.Writer, name string, data []byte) error {
	hdr := &zip.FileHeader{
		Name:   name,
		Method: zip.Store,
	}
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		return fmt.Errorf("create stored entry %q: %w", name, err)
	}
	if _, err := w.Write(data); err != nil {
		return fmt.Errorf("write stored entry %q: %w", name, err)
	}
	return nil
}

func writeDeflatedBytes(zw *zip.Writer, name string, data []byte, modified time.Time) error {
	hdr := &zip.FileHeader{
		Name:     name,
		Method:   zip.Deflate,
		Modified: modified,
	}
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		return fmt.Errorf("create deflated entry %q: %w", name, err)
	}
	if _, err := w.Write(data); err != nil {
		return fmt.Errorf("write deflated entry %q: %w", name, err)
	}
	return nil
}

// copyZipEntry copies a ZIP entry verbatim, handling explicit directory entries
// (e.g. "META-INF/") that may carry non-zero deflated empty payloads which cause
// Go's archive/zip Writer.Copy to fail with "zip: write to directory".
func copyZipEntry(zw *zip.Writer, f *zip.File) error {
	if strings.HasSuffix(f.Name, "/") || f.FileInfo().IsDir() {
		hdr := f.FileHeader
		hdr.Method = zip.Store
		hdr.CompressedSize = 0
		hdr.CompressedSize64 = 0
		hdr.UncompressedSize = 0
		hdr.UncompressedSize64 = 0
		hdr.CRC32 = 0
		if !strings.HasSuffix(hdr.Name, "/") {
			hdr.Name += "/"
		}
		_, err := zw.CreateHeader(&hdr)
		return err
	}
	return zw.Copy(f)
}
