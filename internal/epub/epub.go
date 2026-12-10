package epub

import (
	"archive/zip"
	"bytes"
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
	meta            Metadata
	manifest        []manifestItem
	manifestByID    map[string]manifestItem
	metaCoverRef    string
	coverItem       *manifestItem
	coverZipPath    string
	existingIDTexts []string
}

// ParseMetadata opens an EPUB archive and extracts Dublin Core metadata,
// series info (calibre and EPUB3 collections), ISBN-13, and cover image bytes.
func ParseMetadata(epubPath string) (*Metadata, error) {
	zr, err := zip.OpenReader(epubPath)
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
		if err == nil && len(data) > 0 {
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
	zr, err := zip.OpenReader(srcPath)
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
		oldCoverZipPath string
		coverItemID     string
		coverHref       string
		coverMIME       string
		needNewCover    = len(meta.CoverData) > 0
		addedNewItem    = false
	)

	if needNewCover {
		coverMIME = normalizeImageMIME(meta.CoverMIME, meta.CoverData)
		ext := extForImageMIME(coverMIME)

		if parsed.coverItem != nil {
			coverItemID = parsed.coverItem.ID
			oldCoverZipPath = parsed.coverZipPath
			oldExt := strings.ToLower(path.Ext(parsed.coverItem.Href))
			if oldExt == ext && parsed.coverItem.Href != "" {
				coverHref = parsed.coverItem.Href
				newCoverZipPath = parsed.coverZipPath
			} else {
				baseNoExt := strings.TrimSuffix(parsed.coverItem.Href, path.Ext(parsed.coverItem.Href))
				if baseNoExt == "" {
					baseNoExt = "spine-cover"
				}
				coverHref = baseNoExt + ext
				newCoverZipPath = resolveOPFRelative(opfPath, coverHref)
			}
		} else {
			coverItemID = pickUniqueManifestID(parsed.manifestByID, "spine-cover-image")
			coverHref = pickUniqueCoverHref(&zr.Reader, opfPath, "spine-cover", ext)
			newCoverZipPath = resolveOPFRelative(opfPath, coverHref)
			addedNewItem = true
		}
	}

	updatedOPF, err := rewriteOPF(opfBytes, parsed, meta, coverItemID, coverHref, coverMIME, needNewCover, addedNewItem)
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

		if needNewCover {
			// If replacing in-place at the exact same zip path, write new cover data here.
			if f.Name == newCoverZipPath {
				if err := writeDeflatedBytes(zw, newCoverZipPath, meta.CoverData, f.Modified); err != nil {
					return fmt.Errorf("write cover %q: %w", newCoverZipPath, err)
				}
				coverWritten = true
				continue
			}
			// If cover extension changed, drop the old cover entry.
			if oldCoverZipPath != "" && oldCoverZipPath != newCoverZipPath && f.Name == oldCoverZipPath {
				continue
			}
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

func readZipEntry(zr *zip.Reader, target string) ([]byte, error) {
	cleanTarget := strings.TrimPrefix(path.Clean(target), "/")
	for _, f := range zr.File {
		if f.Name == target || strings.TrimPrefix(path.Clean(f.Name), "/") == cleanTarget {
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			defer rc.Close()
			return io.ReadAll(rc)
		}
	}
	// Case-insensitive fallback for quirky EPUBs.
	for _, f := range zr.File {
		if strings.EqualFold(strings.TrimPrefix(path.Clean(f.Name), "/"), cleanTarget) {
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			defer rc.Close()
			return io.ReadAll(rc)
		}
	}
	return nil, fmt.Errorf("zip entry %q not found", target)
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
			local := strings.ToLower(t.Name.Local)
			switch local {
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
					scheme := strings.ToLower(attrVal(t.Attr, "scheme"))
					text, err := readElementText(dec)
					if err != nil {
						return nil, err
					}
					if text != "" {
						out.existingIDTexts = append(out.existingIDTexts, text)
						if isbn := extractISBN13(text); isbn != "" {
							if strings.Contains(scheme, "isbn") || strings.HasPrefix(isbn, "978") || strings.HasPrefix(isbn, "979") {
								if out.meta.ISBN13 == "" {
									out.meta.ISBN13 = isbn
								}
							} else if isbnFallback == "" {
								isbnFallback = isbn
							}
						}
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
			local := strings.ToLower(t.Name.Local)
			if local == "metadata" {
				inMetadata = false
			} else if local == "manifest" {
				inManifest = false
			}
		}
	}

	if out.meta.ISBN13 == "" {
		out.meta.ISBN13 = isbnFallback
	}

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
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(strings.ToLower(s), "urn:isbn:")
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

var (
	reMetadataBlock = regexp.MustCompile(`(?is)(<(?:[a-zA-Z0-9_-]+:)?metadata\b[^>]*>)([\s\S]*?)(</(?:[a-zA-Z0-9_-]+:)?metadata\s*>)`)
	reManifestBlock = regexp.MustCompile(`(?is)(<(?:[a-zA-Z0-9_-]+:)?manifest\b[^>]*>)([\s\S]*?)(</(?:[a-zA-Z0-9_-]+:)?manifest\s*>)`)
	rePackageOpen   = regexp.MustCompile(`(?is)<(?:[a-zA-Z0-9_-]+:)?package\b[^>]*>`)
	reXmlnsAttr     = regexp.MustCompile(`\bxmlns(?::[a-zA-Z0-9_-]+)?\s*=\s*(?:"[^"]*"|'[^']*')`)
)

func rewriteOPF(
	opfBytes []byte,
	parsed *parsedOPF,
	meta Metadata,
	coverItemID, coverHref, coverMIME string,
	updateCover, addNewCoverItem bool,
) ([]byte, error) {
	opf := string(opfBytes)

	pkgOpen := rePackageOpen.FindString(opf)

	// 1. Rewrite <metadata>...</metadata>.
	metaLoc := reMetadataBlock.FindStringSubmatchIndex(opf)
	if metaLoc == nil {
		return nil, errors.New("opf missing <metadata> element")
	}

	openTag := opf[metaLoc[2]:metaLoc[3]]
	inner := opf[metaLoc[4]:metaLoc[5]]
	closeTag := opf[metaLoc[6]:metaLoc[7]]

	// Ensure xmlns:dc is declared on either <package> or <metadata>.
	if !strings.Contains(pkgOpen, "xmlns:dc=") && !strings.Contains(openTag, "xmlns:dc=") {
		openTag = strings.TrimSuffix(openTag, ">") + ` xmlns:dc="http://purl.org/dc/elements/1.1/">`
	}

	// Collect namespace declarations from <package> and <metadata> so xml.Decoder parses child fragments cleanly.
	nsDecls := collectNSDecls(pkgOpen + " " + openTag)
	keptChildren, err := filterMetadataChildren(inner, nsDecls, meta, updateCover)
	if err != nil {
		return nil, err
	}

	var metaBuilder strings.Builder
	metaBuilder.WriteString(openTag)
	metaBuilder.WriteString("\n")
	for _, rawChild := range keptChildren {
		metaBuilder.WriteString("    ")
		metaBuilder.WriteString(strings.TrimSpace(rawChild))
		metaBuilder.WriteString("\n")
	}

	if meta.Title != "" {
		metaBuilder.WriteString("    <dc:title>")
		metaBuilder.WriteString(escapeXMLText(meta.Title))
		metaBuilder.WriteString("</dc:title>\n")
	}
	for _, author := range meta.Authors {
		author = strings.TrimSpace(author)
		if author == "" {
			continue
		}
		metaBuilder.WriteString("    <dc:creator>")
		metaBuilder.WriteString(escapeXMLText(author))
		metaBuilder.WriteString("</dc:creator>\n")
	}
	if meta.Description != "" {
		metaBuilder.WriteString("    <dc:description>")
		metaBuilder.WriteString(escapeXMLText(meta.Description))
		metaBuilder.WriteString("</dc:description>\n")
	}
	for _, tag := range meta.Tags {
		tag = strings.TrimSpace(tag)
		if tag == "" {
			continue
		}
		metaBuilder.WriteString("    <dc:subject>")
		metaBuilder.WriteString(escapeXMLText(tag))
		metaBuilder.WriteString("</dc:subject>\n")
	}
	if meta.Language != "" {
		metaBuilder.WriteString("    <dc:language>")
		metaBuilder.WriteString(escapeXMLText(meta.Language))
		metaBuilder.WriteString("</dc:language>\n")
	}
	if meta.ISBN13 != "" && !hasExistingISBN(parsed.existingIDTexts, meta.ISBN13) {
		metaBuilder.WriteString("    <dc:identifier>urn:isbn:")
		metaBuilder.WriteString(escapeXMLText(meta.ISBN13))
		metaBuilder.WriteString("</dc:identifier>\n")
	}
	if meta.SeriesName != "" {
		metaBuilder.WriteString(`    <meta name="calibre:series" content="`)
		metaBuilder.WriteString(escapeXMLAttr(meta.SeriesName))
		metaBuilder.WriteString("\"/>\n")

		if meta.SeriesIndex != nil {
			idxStr := strconv.FormatFloat(*meta.SeriesIndex, 'f', -1, 64)
			metaBuilder.WriteString(`    <meta name="calibre:series_index" content="`)
			metaBuilder.WriteString(escapeXMLAttr(idxStr))
			metaBuilder.WriteString("\"/>\n")
		}

		metaBuilder.WriteString(`    <meta property="belongs-to-collection" id="spine-series">`)
		metaBuilder.WriteString(escapeXMLText(meta.SeriesName))
		metaBuilder.WriteString("</meta>\n")
		metaBuilder.WriteString(`    <meta refines="#spine-series" property="collection-type">series</meta>` + "\n")

		if meta.SeriesIndex != nil {
			idxStr := strconv.FormatFloat(*meta.SeriesIndex, 'f', -1, 64)
			metaBuilder.WriteString(`    <meta refines="#spine-series" property="group-position">`)
			metaBuilder.WriteString(escapeXMLText(idxStr))
			metaBuilder.WriteString("</meta>\n")
		}
	}
	if updateCover && coverItemID != "" {
		metaBuilder.WriteString(`    <meta name="cover" content="`)
		metaBuilder.WriteString(escapeXMLAttr(coverItemID))
		metaBuilder.WriteString("\"/>\n")
	}

	metaBuilder.WriteString("  ")
	metaBuilder.WriteString(closeTag)

	opf = opf[:metaLoc[0]] + metaBuilder.String() + opf[metaLoc[1]:]

	// 2. Update <manifest> if cover image was provided.
	if updateCover {
		manifestLoc := reManifestBlock.FindStringSubmatchIndex(opf)
		if manifestLoc == nil {
			return nil, errors.New("opf missing <manifest> element")
		}
		mOpen := opf[manifestLoc[2]:manifestLoc[3]]
		mInner := opf[manifestLoc[4]:manifestLoc[5]]
		mClose := opf[manifestLoc[6]:manifestLoc[7]]

		mNS := collectNSDecls(pkgOpen + " " + mOpen)
		updatedInner, err := updateManifestCover(mInner, mNS, coverItemID, coverHref, coverMIME, addNewCoverItem)
		if err != nil {
			return nil, err
		}
		opf = opf[:manifestLoc[0]] + mOpen + updatedInner + mClose + opf[manifestLoc[1]:]
	}

	return []byte(opf), nil
}

type rawChildElement struct {
	raw       string
	localName string
	attrs     []xml.Attr
}

func parseTopLevelChildren(inner, nsDecls string) ([]rawChildElement, error) {
	prefix := "<spine_wrapper " + nsDecls + ">"
	wrapped := prefix + inner + "</spine_wrapper>"
	baseOffset := int64(len(prefix))

	dec := xml.NewDecoder(strings.NewReader(wrapped))
	// Consume wrapper start element.
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		if _, ok := tok.(xml.StartElement); ok {
			break
		}
	}

	var children []rawChildElement
	for {
		startOff := dec.InputOffset()
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}

		switch t := tok.(type) {
		case xml.EndElement:
			return children, nil
		case xml.StartElement:
			if err := dec.Skip(); err != nil {
				return nil, err
			}
			endOff := dec.InputOffset()
			sIdx := int(startOff - baseOffset)
			eIdx := int(endOff - baseOffset)
			if sIdx < 0 {
				sIdx = 0
			}
			if eIdx > len(inner) {
				eIdx = len(inner)
			}
			frag := inner[sIdx:eIdx]
			if lt := strings.IndexByte(frag, '<'); lt > 0 {
				frag = frag[lt:]
			}
			attrsCopy := make([]xml.Attr, len(t.Attr))
			copy(attrsCopy, t.Attr)
			children = append(children, rawChildElement{
				raw:       frag,
				localName: strings.ToLower(t.Name.Local),
				attrs:     attrsCopy,
			})
		}
	}
	return children, nil
}

func filterMetadataChildren(inner, nsDecls string, meta Metadata, updateCover bool) ([]string, error) {
	children, err := parseTopLevelChildren(inner, nsDecls)
	if err != nil {
		return nil, fmt.Errorf("parse metadata children: %w", err)
	}

	droppedIDs := make(map[string]struct{})
	dropFlags := make([]bool, len(children))

	for i, ch := range children {
		drop := false
		switch ch.localName {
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
	return kept, nil
}

func updateManifestCover(inner, nsDecls, coverItemID, coverHref, coverMIME string, addNew bool) (string, error) {
	if addNew {
		itemTag := fmt.Sprintf("\n    <item id=%q href=%q media-type=%q properties=\"cover-image\"/>\n  ",
			coverItemID, coverHref, coverMIME)
		return inner + itemTag, nil
	}

	children, err := parseTopLevelChildren(inner, nsDecls)
	if err != nil {
		return "", fmt.Errorf("parse manifest children: %w", err)
	}

	var b strings.Builder
	b.WriteString("\n")
	replaced := false
	for _, ch := range children {
		if ch.localName == "item" && strings.TrimSpace(attrVal(ch.attrs, "id")) == coverItemID {
			props := strings.TrimSpace(attrVal(ch.attrs, "properties"))
			if !hasWordToken(props, "cover-image") {
				if props == "" {
					props = "cover-image"
				} else {
					props = props + " cover-image"
				}
			}
			b.WriteString("    <item id=\"")
			b.WriteString(escapeXMLAttr(coverItemID))
			b.WriteString("\" href=\"")
			b.WriteString(escapeXMLAttr(coverHref))
			b.WriteString("\" media-type=\"")
			b.WriteString(escapeXMLAttr(coverMIME))
			b.WriteString("\" properties=\"")
			b.WriteString(escapeXMLAttr(props))
			b.WriteString("\"/>\n")
			replaced = true
			continue
		}
		b.WriteString("    ")
		b.WriteString(strings.TrimSpace(ch.raw))
		b.WriteString("\n")
	}
	if !replaced {
		b.WriteString("    <item id=\"")
		b.WriteString(escapeXMLAttr(coverItemID))
		b.WriteString("\" href=\"")
		b.WriteString(escapeXMLAttr(coverHref))
		b.WriteString("\" media-type=\"")
		b.WriteString(escapeXMLAttr(coverMIME))
		b.WriteString("\" properties=\"cover-image\"/>\n")
	}
	b.WriteString("  ")
	return b.String(), nil
}

func collectNSDecls(s string) string {
	seen := make(map[string]struct{})
	var decls []string
	for _, m := range reXmlnsAttr.FindAllString(s, -1) {
		key, _, _ := strings.Cut(m, "=")
		key = strings.TrimSpace(key)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		decls = append(decls, m)
	}
	// Ensure standard EPUB namespaces exist so fragment parsing never fails on undeclared prefixes.
	defaults := map[string]string{
		"xmlns:dc":      `xmlns:dc="http://purl.org/dc/elements/1.1/"`,
		"xmlns:opf":     `xmlns:opf="http://www.idpf.org/2007/opf"`,
		"xmlns:dcterms": `xmlns:dcterms="http://purl.org/dc/terms/"`,
		"xmlns:xsi":     `xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"`,
	}
	for k, v := range defaults {
		if _, ok := seen[k]; !ok {
			decls = append(decls, v)
		}
	}
	return strings.Join(decls, " ")
}

func hasExistingISBN(existing []string, isbn13 string) bool {
	target := extractISBN13(isbn13)
	if target == "" {
		target = strings.TrimSpace(isbn13)
	}
	for _, id := range existing {
		if extractISBN13(id) == target {
			return true
		}
	}
	return false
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

func pickUniqueCoverHref(zr *zip.Reader, opfPath, baseName, ext string) string {
	existing := make(map[string]struct{}, len(zr.File))
	for _, f := range zr.File {
		existing[strings.TrimPrefix(path.Clean(f.Name), "/")] = struct{}{}
	}
	cand := baseName + ext
	if _, ok := existing[resolveOPFRelative(opfPath, cand)]; !ok {
		return cand
	}
	for i := 2; ; i++ {
		cand = fmt.Sprintf("%s-%d%s", baseName, i, ext)
		if _, ok := existing[resolveOPFRelative(opfPath, cand)]; !ok {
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
