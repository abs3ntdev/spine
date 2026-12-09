package epub

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
)

// CanonicalPosition represents a layout-independent, canonical reading position inside an EPUB.
type CanonicalPosition struct {
	Spine          int
	CharOffset     int
	BookCharOffset int
	TruePercentage float64
	XPath          string
	ChapterTitle   string
	ContextSnippet string
	Para           *int
}

const defaultSnippetRadius = 40

// ResolveXPointerPosition resolves a crengine XPointer in book to its canonical coordinate.
// Even if the XPointer targets an element without text().N, it resolves to the first visible text
// node inside (or following) that element.
func ResolveXPointerPosition(book *BookDOM, xpath string) *CanonicalPosition {
	if book == nil {
		return nil
	}
	parsed := ParseXPointer(xpath)
	if parsed == nil {
		return nil
	}
	spine := parsed.Spine
	if spine < 0 || spine >= len(book.Spine) {
		return nil
	}
	root := book.Chapter(spine)
	docEl := getDocumentElement(root)
	if root == nil || docEl == nil {
		return nil
	}

	cur := docEl
	for _, step := range parsed.Steps {
		if cur == nil || step.Index < 1 {
			return nil
		}
		children := elementChildren(cur, step.Name)
		if step.Index > len(children) {
			return nil
		}
		cur = children[step.Index-1]
	}
	if cur == nil {
		return nil
	}

	vmap := NewVisibleTextMap(root)

	var (
		textNode   *html.Node
		runeOffset int
	)
	if parsed.TextIndex != nil {
		if *parsed.TextIndex < 1 {
			return nil
		}
		texts := textChildren(cur)
		if *parsed.TextIndex > len(texts) {
			return nil
		}
		textNode = texts[*parsed.TextIndex-1]
		if parsed.Offset != nil {
			runeOffset = *parsed.Offset
		}
		maxRunes := utf8.RuneCountInString(textNode.Data)
		if runeOffset > maxRunes {
			runeOffset = maxRunes
		}
	} else {
		textNode = firstVisibleTextNode(cur)
		if textNode == nil {
			textNode = nextVisibleTextNodeAfter(getBodyElement(root), cur)
		}
		runeOffset = 0
	}

	if textNode == nil {
		// Valid element in an empty/image-only chapter.
		if vmap.Length == 0 {
			elXPath := strings.TrimSpace(xpath)
			if p, ok := elementPath(cur, docEl); ok && p != "" {
				elXPath = fmt.Sprintf("/body/DocFragment[%d]/%s", spine+1, p)
			}
			return buildCanonicalPosition(book, spine, root, vmap, 0, elXPath, cur)
		}
		return nil
	}

	charOffset, ok := vmap.OffsetOf(textNode, runeOffset)
	if !ok {
		return nil
	}
	canonicalXPath, ok := textXPointer(spine, docEl, textNode, runeOffset)
	if !ok {
		canonicalXPath = strings.TrimSpace(xpath)
	}
	return buildCanonicalPosition(book, spine, root, vmap, charOffset, canonicalXPath, textNode)
}

// SynthesizeXPointerFromCrossPoint synthesizes a guaranteed-valid crengine XPointer and
// CanonicalPosition from CrossPoint's rich position fields in priority order:
//  1. anchor != "" -> element with id == anchor -> first visible text node inside (or following) it.
//  2. para != nil -> *para-th block element (p, h1..h6, li, blockquote, pre, or leaf div with text) in <body> -> first visible text node.
//  3. pages > 0 -> interpolate charOffset = int(float64(page)/float64(pages) * float64(vmap.Length)) -> vmap.PointAt(charOffset, false).
//  4. Fallback -> start of chapter (charOffset = 0).
func SynthesizeXPointerFromCrossPoint(book *BookDOM, spine int, anchor string, para *int, page, pages int) *CanonicalPosition {
	if book == nil || spine < 0 || spine >= len(book.Spine) {
		return nil
	}
	root := book.Chapter(spine)
	docEl := getDocumentElement(root)
	if root == nil || docEl == nil {
		return nil
	}

	vmap := NewVisibleTextMap(root)
	body := getBodyElement(root)

	var pt *TextPoint

	// 1. Anchor ID lookup.
	cleanAnchor := strings.TrimPrefix(strings.TrimSpace(anchor), "#")
	if cleanAnchor != "" {
		if el := findElementByID(body, cleanAnchor); el != nil {
			tn := firstVisibleTextNode(el)
			if tn == nil {
				tn = nextVisibleTextNodeAfter(body, el)
			}
			if tn != nil {
				pt = &TextPoint{Node: tn, RuneOffset: 0}
			}
		}
	}

	// 2. Block/paragraph index lookup.
	if pt == nil && para != nil {
		blocks := bodyBlockElements(root)
		if *para >= 0 && *para < len(blocks) {
			if tn := firstVisibleTextNode(blocks[*para]); tn != nil {
				pt = &TextPoint{Node: tn, RuneOffset: 0}
			}
		}
	}

	// 3. Page/pages ratio interpolation.
	if pt == nil && pages > 0 && vmap.Length > 0 {
		charOffset := int(float64(page) / float64(pages) * float64(vmap.Length))
		if charOffset < 0 {
			charOffset = 0
		}
		if charOffset >= vmap.Length {
			pt = vmap.PointAt(vmap.Length, true)
		} else {
			pt = vmap.PointAt(charOffset, false)
		}
	}

	// 4. Fallback: start of chapter.
	if pt == nil && vmap.Length > 0 {
		pt = vmap.PointAt(0, false)
	}

	if pt == nil {
		// Chapter has no visible text (e.g., cover-image-only page).
		fallbackXPath := fmt.Sprintf("/body/DocFragment[%d]/body", spine+1)
		return buildCanonicalPosition(book, spine, root, vmap, 0, fallbackXPath, body)
	}

	charOffset, ok := vmap.OffsetOf(pt.Node, pt.RuneOffset)
	if !ok {
		return nil
	}
	xpath, ok := textXPointer(spine, docEl, pt.Node, pt.RuneOffset)
	if !ok {
		xpath = fmt.Sprintf("/body/DocFragment[%d]/body", spine+1)
	}
	return buildCanonicalPosition(book, spine, root, vmap, charOffset, xpath, pt.Node)
}

// FindSnippetPosition searches chapters via VisibleTextMap.Find(snippet) to re-anchor
// a reading position across replaced EPUB files. Returns nil if not found or ambiguous across chapters.
func FindSnippetPosition(book *BookDOM, snippet string) *CanonicalPosition {
	if book == nil || CollapseWhitespace(snippet) == "" {
		return nil
	}

	type hit struct {
		spine int
		start int
		root  *html.Node
		vmap  *VisibleTextMap
	}

	var matched *hit
	for spine := range book.Spine {
		root := book.Chapter(spine)
		if root == nil {
			continue
		}
		vmap := NewVisibleTextMap(root)
		start, _, ok := vmap.Find(snippet)
		if !ok {
			continue
		}
		if matched != nil {
			// Ambiguous across multiple chapters.
			return nil
		}
		matched = &hit{
			spine: spine,
			start: start,
			root:  root,
			vmap:  vmap,
		}
	}

	if matched == nil {
		return nil
	}

	docEl := getDocumentElement(matched.root)
	pt := matched.vmap.PointAt(matched.start, false)
	if docEl == nil || pt == nil {
		return nil
	}
	xpath, ok := textXPointer(matched.spine, docEl, pt.Node, pt.RuneOffset)
	if !ok {
		return nil
	}
	return buildCanonicalPosition(book, matched.spine, matched.root, matched.vmap, matched.start, xpath, pt.Node)
}

func buildCanonicalPosition(
	book *BookDOM,
	spine int,
	root *html.Node,
	vmap *VisibleTextMap,
	charOffset int,
	xpath string,
	targetNode *html.Node,
) *CanonicalPosition {
	bookOffset := charOffset
	for i := 0; i < spine && i < len(book.SpineLengths); i++ {
		bookOffset += book.SpineLengths[i]
	}

	var pct float64
	if book.TotalChars > 0 {
		pct = float64(bookOffset) / float64(book.TotalChars)
		if pct < 0 {
			pct = 0
		}
		if pct > 1 {
			pct = 1
		}
	}

	return &CanonicalPosition{
		Spine:          spine,
		CharOffset:     charOffset,
		BookCharOffset: bookOffset,
		TruePercentage: pct,
		XPath:          xpath,
		ChapterTitle:   book.ChapterTitle(spine),
		ContextSnippet: vmap.SnippetAround(charOffset, defaultSnippetRadius),
		Para:           blockIndexForNode(root, targetNode),
	}
}

func findElementByID(root *html.Node, id string) *html.Node {
	if root == nil || id == "" {
		return nil
	}
	var found *html.Node
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		if n == nil || found != nil {
			return
		}
		if n.Type == html.ElementNode {
			for _, a := range n.Attr {
				if a.Key == "id" && a.Val == id {
					found = n
					return
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	return found
}

// firstVisibleTextNode returns the first visible text node inside n, preferring one with
// non-whitespace text so pretty-printed indentation inside containers doesn't steal the anchor,
// falling back to the first non-empty text node if only whitespace is present.
func firstVisibleTextNode(n *html.Node) *html.Node {
	if n == nil {
		return nil
	}
	var fallback *html.Node
	var walk func(cur *html.Node) *html.Node
	walk = func(cur *html.Node) *html.Node {
		if cur == nil {
			return nil
		}
		if cur.Type == html.TextNode {
			if utf8.RuneCountInString(cur.Data) > 0 {
				if strings.TrimSpace(cur.Data) != "" {
					return cur
				}
				if fallback == nil {
					fallback = cur
				}
			}
			return nil
		}
		if cur.Type == html.ElementNode && isNonVisibleElement(cur.Data) {
			return nil
		}
		for c := cur.FirstChild; c != nil; c = c.NextSibling {
			if hit := walk(c); hit != nil {
				return hit
			}
		}
		return nil
	}
	if hit := walk(n); hit != nil {
		return hit
	}
	return fallback
}

// nextVisibleTextNodeAfter returns the first visible text node strictly after target in document order
// inside scope, preferring non-whitespace text with fallback to the first non-empty text node.
func nextVisibleTextNodeAfter(scope, target *html.Node) *html.Node {
	if scope == nil || target == nil {
		return nil
	}
	seenTarget := false
	var result *html.Node
	var fallback *html.Node
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		if n == nil || result != nil {
			return
		}
		if n == target {
			seenTarget = true
			// Skip target's subtree (already checked by firstVisibleTextNode).
			return
		}
		if n.Type == html.ElementNode && isNonVisibleElement(n.Data) {
			return
		}
		if seenTarget && n.Type == html.TextNode && utf8.RuneCountInString(n.Data) > 0 {
			if strings.TrimSpace(n.Data) != "" {
				result = n
				return
			}
			if fallback == nil {
				fallback = n
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(scope)
	if result != nil {
		return result
	}
	return fallback
}

func isNamedBlockTag(tag string) bool {
	switch strings.ToLower(tag) {
	case "p", "h1", "h2", "h3", "h4", "h5", "h6", "li", "blockquote", "pre":
		return true
	default:
		return false
	}
}

func hasNonWhitespaceVisibleText(n *html.Node) bool {
	if n == nil {
		return false
	}
	if n.Type == html.TextNode {
		return strings.TrimSpace(n.Data) != ""
	}
	if n.Type == html.ElementNode && isNonVisibleElement(n.Data) {
		return false
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if hasNonWhitespaceVisibleText(c) {
			return true
		}
	}
	return false
}

func hasDirectNonWhitespaceText(n *html.Node) bool {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.TextNode && strings.TrimSpace(c.Data) != "" {
			return true
		}
		if c.Type == html.ElementNode && !isNonVisibleElement(c.Data) && !isNamedBlockTag(c.Data) && !strings.EqualFold(c.Data, "div") {
			if hasNonWhitespaceVisibleText(c) {
				return true
			}
		}
	}
	return false
}

func hasDescendantBlockOrTextDiv(n *html.Node) bool {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != html.ElementNode || isNonVisibleElement(c.Data) {
			continue
		}
		tag := strings.ToLower(c.Data)
		if isNamedBlockTag(tag) {
			return true
		}
		if tag == "div" && hasNonWhitespaceVisibleText(c) {
			return true
		}
		if hasDescendantBlockOrTextDiv(c) {
			return true
		}
	}
	return false
}

// bodyBlockElements returns block elements in <body> in document order:
// p, h1..h6, li, blockquote, pre, or leaf div with visible text.
func bodyBlockElements(root *html.Node) []*html.Node {
	body := getBodyElement(root)
	if body == nil {
		return nil
	}

	var blocks []*html.Node
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.Type != html.ElementNode || isNonVisibleElement(c.Data) {
				continue
			}
			tag := strings.ToLower(c.Data)
			switch {
			case tag == "p" || tag == "pre" || (len(tag) == 2 && tag[0] == 'h' && tag[1] >= '1' && tag[1] <= '6'):
				blocks = append(blocks, c)
			case tag == "blockquote" || tag == "li":
				if hasDescendantBlockOrTextDiv(c) {
					if hasDirectNonWhitespaceText(c) {
						blocks = append(blocks, c)
					}
					walk(c)
				} else {
					blocks = append(blocks, c)
				}
			case tag == "div":
				if !hasDescendantBlockOrTextDiv(c) && hasNonWhitespaceVisibleText(c) {
					blocks = append(blocks, c)
				} else {
					walk(c)
				}
			default:
				walk(c)
			}
		}
	}
	walk(body)
	return blocks
}

func blockIndexForNode(root, target *html.Node) *int {
	if root == nil || target == nil {
		return nil
	}
	blocks := bodyBlockElements(root)
	if len(blocks) == 0 {
		return nil
	}
	indexByNode := make(map[*html.Node]int, len(blocks))
	for i, b := range blocks {
		indexByNode[b] = i
	}
	for cur := target; cur != nil; cur = cur.Parent {
		if idx, ok := indexByNode[cur]; ok {
			v := idx
			return &v
		}
	}
	return nil
}
