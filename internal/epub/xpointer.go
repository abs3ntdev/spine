package epub

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
)

// XPathStep represents a single element step in a crengine XPointer (1-based sibling index by tag name).
type XPathStep struct {
	Name  string
	Index int
}

// ParsedXPointer is a parsed crengine XPointer of the form:
// /body/DocFragment[N]/...[/text()[M]][.offset]
type ParsedXPointer struct {
	Spine     int
	Steps     []XPathStep
	TextIndex *int
	Offset    *int
}

// XPointerRange holds a KOReader/crengine highlight range (inclusive pos0, exclusive pos1).
type XPointerRange struct {
	Pos0 string
	Pos1 string
}

// ClippingOffsets holds chapter-local CrossPoint offsets and metadata resolved from a KOReader range.
type ClippingOffsets struct {
	Spine   int
	Start   int
	End     int
	Text    string
	Para    *int
	Chapter string
}

var (
	xpointerRe = regexp.MustCompile(`^/body(?:\[1\])?/DocFragment(?:\[(\d+)\])?(.*)$`)
	offsetRe   = regexp.MustCompile(`\.(\d+)$`)
	stepRe     = regexp.MustCompile(`^([A-Za-z][\w:-]*)(?:\[(\d+)\])?$`)
	textStepRe = regexp.MustCompile(`^text\(\)(?:\[(\d+)\])?$`)
)

// ParseXPointer parses a crengine XPointer string into 0-based Spine, 1-based element Steps,
// optional 1-based TextIndex, and optional code-point Offset.
func ParseXPointer(raw string) *ParsedXPointer {
	match := xpointerRe.FindStringSubmatch(strings.TrimSpace(raw))
	if match == nil {
		return nil
	}
	fragment := 1
	if match[1] != "" {
		v, err := strconv.Atoi(match[1])
		if err != nil || v < 1 {
			return nil
		}
		fragment = v
	}

	rest := match[2]
	var offset *int
	if offMatch := offsetRe.FindStringSubmatchIndex(rest); offMatch != nil {
		v, err := strconv.Atoi(rest[offMatch[2]:offMatch[3]])
		if err != nil || v < 0 {
			return nil
		}
		offset = &v
		rest = rest[:offMatch[0]]
	}

	var steps []XPathStep
	var textIndex *int
	for _, segment := range strings.Split(rest, "/") {
		if segment == "" {
			continue
		}
		if textIndex != nil {
			return nil
		}
		if tm := textStepRe.FindStringSubmatch(segment); tm != nil {
			idx := 1
			if tm[1] != "" {
				v, err := strconv.Atoi(tm[1])
				if err != nil || v < 1 {
					return nil
				}
				idx = v
			}
			textIndex = &idx
			continue
		}
		sm := stepRe.FindStringSubmatch(segment)
		if sm == nil {
			return nil
		}
		idx := 1
		if sm[2] != "" {
			v, err := strconv.Atoi(sm[2])
			if err != nil || v < 1 {
				return nil
			}
			idx = v
		}
		steps = append(steps, XPathStep{
			Name:  strings.ToLower(sm[1]),
			Index: idx,
		})
	}

	// CrossPoint emits element.0 for the start of the whole element, not
	// text()[1].0. Keep the implicit first direct text node for nonzero offsets.
	if textIndex == nil && offset != nil && *offset > 0 {
		one := 1
		textIndex = &one
	}

	return &ParsedXPointer{
		Spine:     fragment - 1,
		Steps:     steps,
		TextIndex: textIndex,
		Offset:    offset,
	}
}

func elementChildren(node *html.Node, name string) []*html.Node {
	if node == nil {
		return nil
	}
	var out []*html.Node
	for c := node.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && (name == "" || strings.EqualFold(c.Data, name)) {
			out = append(out, c)
		}
	}
	return out
}

func textChildren(node *html.Node) []*html.Node {
	if node == nil {
		return nil
	}
	var out []*html.Node
	for c := node.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.TextNode {
			out = append(out, c)
		}
	}
	return out
}

func elementPath(element, documentElement *html.Node) (string, bool) {
	var segments []string
	cur := element
	for cur != nil && cur != documentElement {
		if cur.Type != html.ElementNode || cur.Parent == nil {
			return "", false
		}
		name := strings.ToLower(cur.Data)
		siblings := elementChildren(cur.Parent, name)
		index := 0
		for i, sib := range siblings {
			if sib == cur {
				index = i + 1
				break
			}
		}
		if index == 0 {
			return "", false
		}
		if len(siblings) > 1 {
			segments = append(segments, fmt.Sprintf("%s[%d]", name, index))
		} else {
			segments = append(segments, name)
		}
		cur = cur.Parent
	}
	if cur != documentElement {
		return "", false
	}
	// Reverse segments from bottom-up to top-down.
	for i, j := 0, len(segments)-1; i < j; i, j = i+1, j-1 {
		segments[i], segments[j] = segments[j], segments[i]
	}
	return strings.Join(segments, "/"), true
}

// textXPointer emits a crengine XPointer for a text node point with code-point (rune) offset.
func textXPointer(spine int, documentElement, node *html.Node, runeOffset int) (string, bool) {
	if node == nil || node.Parent == nil {
		return "", false
	}
	parent := node.Parent
	elPath, ok := elementPath(parent, documentElement)
	if !ok || elPath == "" {
		return "", false
	}
	texts := textChildren(parent)
	index := 0
	for i, t := range texts {
		if t == node {
			index = i + 1
			break
		}
	}
	if index == 0 {
		return "", false
	}
	step := "text()"
	if len(texts) > 1 {
		step = fmt.Sprintf("text()[%d]", index)
	}
	maxRunes := utf8.RuneCountInString(node.Data)
	if runeOffset < 0 {
		runeOffset = 0
	}
	if runeOffset > maxRunes {
		runeOffset = maxRunes
	}
	return fmt.Sprintf("/body/DocFragment[%d]/%s/%s.%d", spine+1, elPath, step, runeOffset), true
}

// resolveTextPoint resolves a range endpoint naming a text node or an element offset.
func resolveTextPoint(root *html.Node, spine int, xpath string) *TextPoint {
	parsed := ParseXPointer(xpath)
	if parsed == nil || parsed.Spine != spine {
		return nil
	}
	cur := getDocumentElement(root)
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
	if parsed.TextIndex == nil {
		if parsed.Offset == nil {
			return nil
		}
		if node := firstVisibleTextNode(cur); node != nil {
			return &TextPoint{Node: node}
		}
		return nil
	}
	texts := textChildren(cur)
	if *parsed.TextIndex > len(texts) {
		return nil
	}
	node := texts[*parsed.TextIndex-1]
	offset := 0
	if parsed.Offset != nil {
		offset = *parsed.Offset
	}
	maxRunes := utf8.RuneCountInString(node.Data)
	if offset > maxRunes {
		offset = maxRunes
	}
	return &TextPoint{
		Node:       node,
		RuneOffset: offset,
	}
}

// ClippingToXPointers computes a KOReader/crengine range (pos0 start, pos1 exclusive end)
// for a CrossPoint clipping. Uses startOffset..endOffset when their collapsed text matches text,
// else falls back to a unique VisibleTextMap.Find(text) match in the chapter.
func ClippingToXPointers(book *BookDOM, spine int, text string, startOffset, endOffset *int) *XPointerRange {
	if book == nil {
		return nil
	}
	root := book.Chapter(spine)
	docEl := getDocumentElement(root)
	if root == nil || docEl == nil {
		return nil
	}

	vmap := NewVisibleTextMap(root)
	var (
		start int
		end   int
		ok    bool
	)
	if startOffset != nil && endOffset != nil && *startOffset >= 0 && *endOffset <= vmap.Length && *endOffset > *startOffset {
		if CollapseWhitespace(vmap.Text(*startOffset, *endOffset)) == CollapseWhitespace(text) {
			start, end, ok = *startOffset, *endOffset, true
		}
	}
	if !ok {
		start, end, ok = vmap.Find(text)
	}
	if !ok {
		return nil
	}

	from := vmap.PointAt(start, false)
	to := vmap.PointAt(end, true)
	if from == nil || to == nil {
		return nil
	}

	pos0, ok0 := textXPointer(spine, docEl, from.Node, from.RuneOffset)
	pos1, ok1 := textXPointer(spine, docEl, to.Node, to.RuneOffset)
	if !ok0 || !ok1 {
		return nil
	}
	return &XPointerRange{Pos0: pos0, Pos1: pos1}
}

// XPointersToOffsets converts a KOReader/crengine range back into CrossPoint chapter offsets,
// paragraph index, and chapter title. When the range does not hold the quote text, falls back
// to a unique VisibleTextMap.Find(text) match in the chapter.
func XPointersToOffsets(book *BookDOM, pos0, pos1, text string) *ClippingOffsets {
	if book == nil {
		return nil
	}
	parsed0 := ParseXPointer(pos0)
	if parsed0 == nil {
		return nil
	}
	spine := parsed0.Spine
	root := book.Chapter(spine)
	if root == nil {
		return nil
	}

	vmap := NewVisibleTextMap(root)
	a := resolveTextPoint(root, spine, pos0)
	var b *TextPoint
	if pos1 != "" {
		b = resolveTextPoint(root, spine, pos1)
	}

	if a != nil && b != nil {
		start, okA := vmap.OffsetOf(a.Node, a.RuneOffset)
		end, okB := vmap.OffsetOf(b.Node, b.RuneOffset)
		if okA && okB && end > start {
			found := vmap.Text(start, end)
			if text == "" || CollapseWhitespace(found) == CollapseWhitespace(text) {
				outText := text
				if outText == "" {
					outText = strings.TrimSpace(found)
				}
				return &ClippingOffsets{
					Spine:   spine,
					Start:   start,
					End:     end,
					Text:    outText,
					Para:    blockIndexForNode(root, a.Node),
					Chapter: book.ChapterTitle(spine),
				}
			}
		}
	}

	if text != "" {
		if start, end, ok := vmap.Find(text); ok {
			var para *int
			if pt := vmap.PointAt(start, false); pt != nil {
				para = blockIndexForNode(root, pt.Node)
			}
			return &ClippingOffsets{
				Spine:   spine,
				Start:   start,
				End:     end,
				Text:    text,
				Para:    para,
				Chapter: book.ChapterTitle(spine),
			}
		}
	}

	return nil
}
