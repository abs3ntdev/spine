package epub

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"sync"

	"golang.org/x/net/html"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/unicode"
)

// BookDOM holds parsed spine, TOC, character length metrics, and lazily cached chapter DOMs for an EPUB.
type BookDOM struct {
	Spine        []string
	TOC          map[int]string
	SpineLengths []int
	TotalChars   int

	entries      map[string][]byte
	entriesLower map[string]string

	mu       sync.Mutex
	chapters map[int]*html.Node
}

// OpenBookDOM opens an EPUB file on disk and builds its BookDOM (spine, TOC, and chapter char lengths).
func OpenBookDOM(path string) (*BookDOM, error) {
	zr, err := openEPUBZip(path)
	if err != nil {
		return nil, fmt.Errorf("open epub zip: %w", err)
	}
	defer zr.Close()
	return openBookDOMFromZip(&zr.Reader)
}

// OpenBookDOMBytes parses an in-memory EPUB archive and builds its BookDOM.
func OpenBookDOMBytes(data []byte) (*BookDOM, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("open epub zip bytes: %w", err)
	}
	return openBookDOMFromZip(zr)
}

func openBookDOMFromZip(zr *zip.Reader) (*BookDOM, error) {
	opfPath, err := findOPFPath(zr)
	if err != nil {
		return nil, err
	}
	opfPath = normalizeZipPath(opfPath)

	// Index zip files by normalized path (and lowercase fallback) without reading large media payloads.
	zipByPath := make(map[string]*zip.File, len(zr.File))
	zipByLower := make(map[string]*zip.File, len(zr.File))
	for _, f := range zr.File {
		norm := normalizeZipPath(f.Name)
		if norm == "" {
			continue
		}
		if _, exists := zipByPath[norm]; !exists {
			zipByPath[norm] = f
		}
		lower := strings.ToLower(norm)
		if _, exists := zipByLower[lower]; !exists {
			zipByLower[lower] = f
		}
	}

	// Missing optional resources are common. An existing entry that fails to
	// decompress or verify must not silently shorten the book's text map.
	readFromZip := func(p string) ([]byte, string, error) {
		clean := normalizeZipPath(p)
		decoded := clean
		if u, err := url.PathUnescape(clean); err == nil {
			decoded = normalizeZipPath(u)
		}
		f := zipByPath[clean]
		if f == nil {
			f = zipByPath[decoded]
		}
		if f == nil {
			f = zipByLower[strings.ToLower(decoded)]
		}
		if f == nil {
			f = zipByLower[strings.ToLower(clean)]
		}
		if f == nil {
			return nil, "", nil
		}
		data, err := readZipFile(f)
		if err != nil {
			return nil, "", fmt.Errorf("read %q: %w", f.Name, err)
		}
		return data, normalizeZipPath(f.Name), nil
	}

	opfBytes, actual, err := readFromZip(opfPath)
	if err != nil {
		return nil, err
	}
	if actual == "" {
		return nil, fmt.Errorf("epub package document %q not found", opfPath)
	}

	opfInfo, err := parseOPFSpineAndTOC(opfBytes, opfPath)
	if err != nil {
		return nil, fmt.Errorf("parse opf %q: %w", opfPath, err)
	}

	book := &BookDOM{
		Spine:        opfInfo.spine,
		TOC:          make(map[int]string),
		SpineLengths: make([]int, len(opfInfo.spine)),
		entries:      make(map[string][]byte, len(opfInfo.spine)),
		entriesLower: make(map[string]string, len(opfInfo.spine)),
		chapters:     make(map[int]*html.Node),
	}

	// Build lookup from spine path to 0-based spine index (first occurrence wins).
	spineByPath := make(map[string]int, len(book.Spine))
	spineByLower := make(map[string]int, len(book.Spine))
	for i, sp := range book.Spine {
		if _, exists := spineByPath[sp]; !exists {
			spineByPath[sp] = i
		}
		decoded := sp
		if u, err := url.PathUnescape(sp); err == nil {
			decoded = normalizeZipPath(u)
		}
		if _, exists := spineByPath[decoded]; !exists {
			spineByPath[decoded] = i
		}
		if _, exists := spineByLower[strings.ToLower(decoded)]; !exists {
			spineByLower[strings.ToLower(decoded)] = i
		}
		if _, exists := spineByLower[strings.ToLower(sp)]; !exists {
			spineByLower[strings.ToLower(sp)] = i
		}
	}

	// Parse TOC: prefer EPUB3 nav.xhtml, fall back to EPUB2 toc.ncx.
	if opfInfo.navPath != "" {
		navBytes, actualNavPath, err := readFromZip(opfInfo.navPath)
		if err != nil {
			return nil, err
		}
		if actualNavPath != "" {
			parseEPUB3NavTOC(navBytes, actualNavPath, spineByPath, spineByLower, book.TOC)
		}
	}
	if len(book.TOC) == 0 && opfInfo.ncxPath != "" {
		ncxBytes, actualNCXPath, err := readFromZip(opfInfo.ncxPath)
		if err != nil {
			return nil, err
		}
		if actualNCXPath != "" {
			parseEPUB2NCXTOC(ncxBytes, actualNCXPath, spineByPath, spineByLower, book.TOC)
		}
	}

	// Read spine chapter bytes and compute visible character lengths.
	for i, sp := range book.Spine {
		data, actual, err := readFromZip(sp)
		if err != nil {
			return nil, err
		}
		if actual == "" {
			continue
		}
		book.entries[sp] = data
		book.entriesLower[strings.ToLower(sp)] = sp

		if root := parseChapterHTML(data); root != nil {
			vmap := NewVisibleTextMap(root)
			book.SpineLengths[i] = vmap.Length
			book.TotalChars += vmap.Length
		}
	}

	return book, nil
}

// Chapter returns the parsed *html.Node for the 0-based spine index, caching the parsed DOM under a mutex.
func (b *BookDOM) Chapter(spine int) *html.Node {
	if b == nil || spine < 0 || spine >= len(b.Spine) {
		return nil
	}

	b.mu.Lock()
	if node, ok := b.chapters[spine]; ok {
		b.mu.Unlock()
		return node
	}
	b.mu.Unlock()

	data, ok := b.readEntry(b.Spine[spine])
	if !ok {
		return nil
	}
	parsed := parseChapterHTML(data)
	if parsed == nil {
		return nil
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if existing, ok := b.chapters[spine]; ok {
		return existing
	}
	b.chapters[spine] = parsed
	return parsed
}

// ChapterTitle returns the TOC chapter title for the 0-based spine index, or empty string if absent.
func (b *BookDOM) ChapterTitle(spine int) string {
	if b == nil || b.TOC == nil {
		return ""
	}
	return b.TOC[spine]
}

func (b *BookDOM) readEntry(p string) ([]byte, bool) {
	clean := normalizeZipPath(p)
	if data, ok := b.entries[clean]; ok {
		return data, true
	}
	decoded := clean
	if u, err := url.PathUnescape(clean); err == nil {
		decoded = normalizeZipPath(u)
	}
	if decoded != clean {
		if data, ok := b.entries[decoded]; ok {
			return data, true
		}
	}
	if key, ok := b.entriesLower[strings.ToLower(decoded)]; ok {
		return b.entries[key], true
	}
	if key, ok := b.entriesLower[strings.ToLower(clean)]; ok {
		return b.entries[key], true
	}
	return nil, false
}

type opfSpineTOC struct {
	spine   []string
	navPath string
	ncxPath string
}

func parseOPFSpineAndTOC(data []byte, opfPath string) (*opfSpineTOC, error) {
	var (
		inManifest   bool
		inSpine      bool
		spineTOCRef  string
		manifestByID = make(map[string]manifestItem)
		manifest     []manifestItem
		spineRefs    []string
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
			case "manifest":
				inManifest = true
			case "spine":
				inSpine = true
				if tocAttr := strings.TrimSpace(attrVal(t.Attr, "toc")); tocAttr != "" {
					spineTOCRef = tocAttr
				}
			case "item":
				if inManifest {
					it := manifestItem{
						ID:         strings.TrimSpace(attrVal(t.Attr, "id")),
						Href:       strings.TrimSpace(attrVal(t.Attr, "href")),
						MediaType:  strings.TrimSpace(attrVal(t.Attr, "media-type")),
						Properties: strings.TrimSpace(attrVal(t.Attr, "properties")),
					}
					manifest = append(manifest, it)
					if it.ID != "" {
						manifestByID[it.ID] = it
					}
				}
			case "itemref":
				if inSpine {
					if idref := strings.TrimSpace(attrVal(t.Attr, "idref")); idref != "" {
						spineRefs = append(spineRefs, idref)
					}
				}
			}
		case xml.EndElement:
			switch strings.ToLower(t.Name.Local) {
			case "manifest":
				inManifest = false
			case "spine":
				inSpine = false
			}
		}
	}

	out := &opfSpineTOC{}
	for _, idref := range spineRefs {
		if it, ok := manifestByID[idref]; ok && it.Href != "" {
			out.spine = append(out.spine, resolveRelativeZipPath(opfPath, it.Href))
		}
	}

	// Find EPUB3 nav item (properties contains token "nav").
	for _, it := range manifest {
		if it.Href != "" && hasWordTokenFold(it.Properties, "nav") {
			out.navPath = resolveRelativeZipPath(opfPath, it.Href)
			break
		}
	}

	// Find EPUB2 NCX item (<spine toc="..."> or media-type="application/x-dtbncx+xml").
	if spineTOCRef != "" {
		if it, ok := manifestByID[spineTOCRef]; ok && it.Href != "" {
			out.ncxPath = resolveRelativeZipPath(opfPath, it.Href)
		}
	}
	if out.ncxPath == "" {
		for _, it := range manifest {
			if it.Href != "" && strings.EqualFold(it.MediaType, "application/x-dtbncx+xml") {
				out.ncxPath = resolveRelativeZipPath(opfPath, it.Href)
				break
			}
		}
	}

	return out, nil
}

func parseEPUB3NavTOC(
	data []byte,
	navPath string,
	spineByPath map[string]int,
	spineByLower map[string]int,
	out map[int]string,
) {
	root := parseChapterHTML(data)
	if root == nil {
		return
	}

	// Prefer <nav epub:type="toc"> (or type="toc"), fall back to first <nav>.
	var tocNav, firstNav *html.Node
	var findNav func(n *html.Node)
	findNav = func(n *html.Node) {
		if n == nil || tocNav != nil {
			return
		}
		if n.Type == html.ElementNode && strings.EqualFold(n.Data, "nav") {
			if firstNav == nil {
				firstNav = n
			}
			for _, a := range n.Attr {
				key := strings.ToLower(a.Key)
				if key == "epub:type" || key == "type" || strings.HasSuffix(key, ":type") {
					if hasWordTokenFold(a.Val, "toc") {
						tocNav = n
						return
					}
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			findNav(c)
		}
	}
	findNav(root)

	targetNav := tocNav
	if targetNav == nil {
		targetNav = firstNav
	}
	if targetNav == nil {
		return
	}

	var walkLinks func(n *html.Node)
	walkLinks = func(n *html.Node) {
		if n == nil {
			return
		}
		if n.Type == html.ElementNode && strings.EqualFold(n.Data, "a") {
			href := getHTMLAttr(n, "href")
			if href != "" {
				title := CollapseWhitespace(extractNodeText(n))
				if title != "" {
					resolved := resolveRelativeZipPath(navPath, href)
					if idx, ok := matchSpinePath(resolved, spineByPath, spineByLower); ok {
						if _, exists := out[idx]; !exists {
							out[idx] = title
						}
					}
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walkLinks(c)
		}
	}
	walkLinks(targetNav)
}

type ncxNavPoint struct {
	Label   string        `xml:"navLabel>text"`
	Content ncxContent    `xml:"content"`
	Points  []ncxNavPoint `xml:"navPoint"`
}

type ncxContent struct {
	Src string `xml:"src,attr"`
}

type ncxDocument struct {
	NavMap struct {
		Points []ncxNavPoint `xml:"navPoint"`
	} `xml:"navMap"`
}

func parseEPUB2NCXTOC(
	data []byte,
	ncxPath string,
	spineByPath map[string]int,
	spineByLower map[string]int,
	out map[int]string,
) {
	var doc ncxDocument
	if err := xml.Unmarshal(data, &doc); err != nil {
		return
	}
	var walk func(points []ncxNavPoint)
	walk = func(points []ncxNavPoint) {
		for _, pt := range points {
			title := CollapseWhitespace(pt.Label)
			src := strings.TrimSpace(pt.Content.Src)
			if title != "" && src != "" {
				resolved := resolveRelativeZipPath(ncxPath, src)
				if idx, ok := matchSpinePath(resolved, spineByPath, spineByLower); ok {
					if _, exists := out[idx]; !exists {
						out[idx] = title
					}
				}
			}
			if len(pt.Points) > 0 {
				walk(pt.Points)
			}
		}
	}
	walk(doc.NavMap.Points)
}

func matchSpinePath(resolved string, spineByPath, spineByLower map[string]int) (int, bool) {
	if idx, ok := spineByPath[resolved]; ok {
		return idx, true
	}
	decoded := resolved
	if u, err := url.PathUnescape(resolved); err == nil {
		decoded = normalizeZipPath(u)
	}
	if idx, ok := spineByPath[decoded]; ok {
		return idx, true
	}
	if idx, ok := spineByLower[strings.ToLower(decoded)]; ok {
		return idx, true
	}
	if idx, ok := spineByLower[strings.ToLower(resolved)]; ok {
		return idx, true
	}
	return 0, false
}

func normalizeZipPath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	var out []string
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			if len(out) > 0 {
				out = out[:len(out)-1]
			}
			continue
		}
		out = append(out, part)
	}
	return strings.Join(out, "/")
}

func resolveRelativeZipPath(baseFile, href string) string {
	if idx := strings.IndexByte(href, '#'); idx >= 0 {
		href = href[:idx]
	}
	href = strings.TrimSpace(href)
	baseClean := normalizeZipPath(baseFile)
	baseDir := ""
	if slash := strings.LastIndexByte(baseClean, '/'); slash >= 0 {
		baseDir = baseClean[:slash+1]
	}
	return normalizeZipPath(baseDir + href)
}

func hasWordTokenFold(s, target string) bool {
	for _, tok := range strings.Fields(s) {
		if strings.EqualFold(tok, target) {
			return true
		}
	}
	return false
}

// UTF16Decoder detects a UTF-16 BOM or opening '<' in the first two bytes
// of an XML document. It returns nil for UTF-8.
func UTF16Decoder(data []byte) *encoding.Decoder {
	switch {
	case bytes.HasPrefix(data, []byte{0xff, 0xfe}), bytes.HasPrefix(data, []byte{'<', 0}):
		return unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewDecoder()
	case bytes.HasPrefix(data, []byte{0xfe, 0xff}), bytes.HasPrefix(data, []byte{0, '<'}):
		return unicode.UTF16(unicode.BigEndian, unicode.UseBOM).NewDecoder()
	}
	return nil
}

// parseChapterHTML parses an EPUB XHTML document into an *html.Node tree,
// expanding non-void XHTML self-closing tags (like <a id="x"/> or <title/>)
// so golang.org/x/net/html matches XHTML/crengine/htmlparser2 structure.
func parseChapterHTML(data []byte) *html.Node {
	// Decode before expanding tags. HTML parsing and rune offsets require UTF-8.
	if decoder := UTF16Decoder(data); decoder != nil {
		data, _ = decoder.Bytes(data)
	} else {
		data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	}
	expanded := expandSelfClosingXHTML(data)
	doc, err := html.Parse(bytes.NewReader(expanded))
	if err != nil {
		return nil
	}
	return doc
}

var htmlVoidElements = map[string]bool{
	"area":   true,
	"base":   true,
	"br":     true,
	"col":    true,
	"embed":  true,
	"hr":     true,
	"img":    true,
	"input":  true,
	"link":   true,
	"meta":   true,
	"param":  true,
	"source": true,
	"track":  true,
	"wbr":    true,
}

// expandSelfClosingXHTML converts XHTML self-closing non-void tags such as <a id="p1"/> or <title/>
// into <a id="p1"></a> / <title></title> so HTML5 parsing preserves sibling structure.
func expandSelfClosingXHTML(src []byte) []byte {
	if !bytes.Contains(src, []byte("/>")) {
		return src
	}

	var out bytes.Buffer
	out.Grow(len(src) + 64)

	n := len(src)
	i := 0
	foreignDepth := 0 // inside <svg> or <math>, HTML5 already honors self-closing tags

	for i < n {
		if src[i] != '<' {
			out.WriteByte(src[i])
			i++
			continue
		}

		// Comments: <!-- ... -->
		if i+4 <= n && bytes.Equal(src[i:i+4], []byte("<!--")) {
			end := bytes.Index(src[i+4:], []byte("-->"))
			if end < 0 {
				out.Write(src[i:])
				break
			}
			endIdx := i + 4 + end + 3
			out.Write(src[i:endIdx])
			i = endIdx
			continue
		}

		// CDATA: <![CDATA[ ... ]]>
		if i+9 <= n && bytes.Equal(src[i:i+9], []byte("<![CDATA[")) {
			end := bytes.Index(src[i+9:], []byte("]]>"))
			if end < 0 {
				out.Write(src[i:])
				break
			}
			endIdx := i + 9 + end + 3
			out.Write(src[i:endIdx])
			i = endIdx
			continue
		}

		// Processing instruction <? ... ?> or declaration <! ... >
		if i+1 < n && (src[i+1] == '?' || src[i+1] == '!') {
			end := bytes.IndexByte(src[i+2:], '>')
			if end < 0 {
				out.Write(src[i:])
				break
			}
			endIdx := i + 2 + end + 1
			out.Write(src[i:endIdx])
			i = endIdx
			continue
		}

		// Closing tag </name>
		if i+1 < n && src[i+1] == '/' {
			end := bytes.IndexByte(src[i+2:], '>')
			if end < 0 {
				out.Write(src[i:])
				break
			}
			endIdx := i + 2 + end + 1
			tagName := strings.ToLower(strings.TrimSpace(string(src[i+2 : endIdx-1])))
			if (tagName == "svg" || tagName == "math") && foreignDepth > 0 {
				foreignDepth--
			}
			out.Write(src[i:endIdx])
			i = endIdx
			continue
		}

		// Opening / self-closing tag: scan to closing '>' respecting quoted attributes.
		j := i + 1
		if j >= n || !isASCIIAlpha(src[j]) {
			out.WriteByte(src[i])
			i++
			continue
		}
		nameStart := j
		for j < n && isTagNameChar(src[j]) {
			j++
		}
		rawName := string(src[nameStart:j])
		lowerName := strings.ToLower(rawName)

		var quote byte
		for j < n {
			ch := src[j]
			if quote != 0 {
				if ch == quote {
					quote = 0
				}
				j++
				continue
			}
			if ch == '"' || ch == '\'' {
				quote = ch
				j++
				continue
			}
			if ch == '>' {
				break
			}
			j++
		}
		if j >= n {
			out.Write(src[i:])
			break
		}

		// Check if self-closing (trailing '/>' ignoring nothing between '/' and '>').
		selfClosing := j > i+1 && src[j-1] == '/'
		if selfClosing {
			if foreignDepth == 0 && !htmlVoidElements[lowerName] && lowerName != "svg" && lowerName != "math" {
				out.Write(src[i : j-1])
				out.WriteString("></")
				out.WriteString(rawName)
				out.WriteByte('>')
				i = j + 1
				continue
			}
		} else if lowerName == "svg" || lowerName == "math" {
			foreignDepth++
		}

		out.Write(src[i : j+1])
		i = j + 1
	}

	return out.Bytes()
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isTagNameChar(b byte) bool {
	return isASCIIAlpha(b) || (b >= '0' && b <= '9') || b == '-' || b == '_' || b == ':'
}

func getDocumentElement(root *html.Node) *html.Node {
	if root == nil {
		return nil
	}
	if root.Type == html.DocumentNode {
		for c := root.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == html.ElementNode {
				return c
			}
		}
		return nil
	}
	cur := root
	for cur.Parent != nil && cur.Parent.Type != html.DocumentNode {
		cur = cur.Parent
	}
	return cur
}

func getBodyElement(root *html.Node) *html.Node {
	docEl := getDocumentElement(root)
	if docEl == nil {
		return nil
	}
	if strings.EqualFold(docEl.Data, "body") {
		return docEl
	}
	for c := docEl.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && strings.EqualFold(c.Data, "body") {
			return c
		}
	}
	return nil
}

func getHTMLAttr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return a.Val
		}
	}
	return ""
}

func extractNodeText(n *html.Node) string {
	var b strings.Builder
	var walk func(cur *html.Node)
	walk = func(cur *html.Node) {
		if cur == nil {
			return
		}
		if cur.Type == html.TextNode {
			b.WriteString(cur.Data)
			return
		}
		if cur.Type == html.ElementNode && isNonVisibleElement(cur.Data) {
			return
		}
		for c := cur.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}
