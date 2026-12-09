package epub

import (
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
)

// Mirrors CrossPoint's VisibleTextUtils::isNonVisibleElement.
func isNonVisibleElement(tag string) bool {
	switch strings.ToLower(tag) {
	case "head", "style", "script", "title", "rp":
		return true
	default:
		return false
	}
}

type visibleTextNode struct {
	node   *html.Node
	start  int
	length int
}

// TextPoint locates a character position within a specific DOM text node in Unicode code points (runes).
type TextPoint struct {
	Node       *html.Node
	RuneOffset int
}

// VisibleTextMap maps CrossPoint chapter offsets (Unicode code points of every body character outside
// non-visible elements, whitespace included) to DOM text nodes.
type VisibleTextMap struct {
	Length int

	nodes  []visibleTextNode
	byNode map[*html.Node]int
}

// NewVisibleTextMap walks <body> of root, ignoring head/style/script/title/rp elements and counting
// Unicode code points (runes).
func NewVisibleTextMap(root *html.Node) *VisibleTextMap {
	m := &VisibleTextMap{
		byNode: make(map[*html.Node]int),
	}
	body := getBodyElement(root)
	if body == nil {
		return m
	}

	total := 0
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			switch c.Type {
			case html.TextNode:
				length := utf8.RuneCountInString(c.Data)
				if length > 0 {
					m.byNode[c] = len(m.nodes)
					m.nodes = append(m.nodes, visibleTextNode{
						node:   c,
						start:  total,
						length: length,
					})
				}
				total += length
			case html.ElementNode:
				if !isNonVisibleElement(c.Data) {
					walk(c)
				}
			}
		}
	}
	walk(body)
	m.Length = total
	return m
}

// PointAt maps a chapter-wide visible rune offset to a DOM TextPoint.
// When end is true (exclusive range end), boundary offsets attach to the end of the preceding text node.
func (m *VisibleTextMap) PointAt(offset int, end bool) *TextPoint {
	if m == nil || offset < 0 || offset > m.Length || len(m.nodes) == 0 {
		return nil
	}

	var idx int
	if end {
		// Find entry where offset > n.start && offset <= n.start + n.length.
		idx = sort.Search(len(m.nodes), func(i int) bool {
			return offset <= m.nodes[i].start+m.nodes[i].length
		})
		if idx >= len(m.nodes) || offset <= m.nodes[idx].start {
			return nil
		}
	} else {
		// Find entry where offset >= n.start && offset < n.start + n.length.
		idx = sort.Search(len(m.nodes), func(i int) bool {
			return offset < m.nodes[i].start+m.nodes[i].length
		})
		if idx >= len(m.nodes) || offset < m.nodes[idx].start {
			return nil
		}
	}

	entry := m.nodes[idx]
	return &TextPoint{
		Node:       entry.node,
		RuneOffset: offset - entry.start,
	}
}

// OffsetOf converts a DOM text node and rune offset within it back to a chapter-wide visible rune offset.
func (m *VisibleTextMap) OffsetOf(node *html.Node, runeOffset int) (int, bool) {
	if m == nil || node == nil {
		return 0, false
	}
	idx, ok := m.byNode[node]
	if !ok {
		return 0, false
	}
	entry := m.nodes[idx]
	if runeOffset < 0 {
		runeOffset = 0
	}
	if runeOffset > entry.length {
		runeOffset = entry.length
	}
	return entry.start + runeOffset, true
}

// Text returns the visible text slice covering [start, end) in Unicode code points.
func (m *VisibleTextMap) Text(start, end int) string {
	if m == nil || end <= start || len(m.nodes) == 0 {
		return ""
	}
	if start < 0 {
		start = 0
	}
	if end > m.Length {
		end = m.Length
	}
	if end <= start {
		return ""
	}

	// Binary search to first overlapping node.
	first := sort.Search(len(m.nodes), func(i int) bool {
		return m.nodes[i].start+m.nodes[i].length > start
	})

	var out strings.Builder
	for i := first; i < len(m.nodes); i++ {
		entry := m.nodes[i]
		if entry.start >= end {
			break
		}
		lo := max(0, start-entry.start)
		hi := min(entry.length, end-entry.start)
		if lo == 0 && hi == entry.length {
			out.WriteString(entry.node.Data)
		} else {
			runes := []rune(entry.node.Data)
			out.WriteString(string(runes[lo:hi]))
		}
	}
	return out.String()
}

// Find locates the unique occurrence of quote in the chapter with whitespace collapsed on both sides.
// Returns ok=false if quote is empty, not found, or matches 2+ times.
func (m *VisibleTextMap) Find(quote string) (start, end int, ok bool) {
	target := CollapseWhitespace(quote)
	if m == nil || target == "" || len(m.nodes) == 0 {
		return 0, 0, false
	}

	chars := make([]rune, 0, m.Length)
	offsets := make([]int, 0, m.Length)
	lastSpace := true

	for _, entry := range m.nodes {
		i := 0
		for _, r := range entry.node.Data {
			space := unicode.IsSpace(r)
			if space && lastSpace {
				i++
				continue
			}
			if space {
				chars = append(chars, ' ')
			} else {
				chars = append(chars, r)
			}
			offsets = append(offsets, entry.start+i)
			lastSpace = space
			i++
		}
	}

	haystack := string(chars)
	byteIdx := strings.Index(haystack, target)
	if byteIdx < 0 {
		return 0, 0, false
	}
	_, firstRuneSize := utf8.DecodeRuneInString(haystack[byteIdx:])
	if byteIdx+firstRuneSize <= len(haystack) && strings.Index(haystack[byteIdx+firstRuneSize:], target) >= 0 {
		return 0, 0, false
	}

	startCp := utf8.RuneCountInString(haystack[:byteIdx])
	endCp := startCp + utf8.RuneCountInString(target)
	if startCp >= len(offsets) || endCp == 0 || endCp-1 >= len(offsets) {
		return 0, 0, false
	}
	return offsets[startCp], offsets[endCp-1] + 1, true
}

// SnippetAround returns a clean whitespace-collapsed context snippet (~2*radius chars, default ~80 chars)
// around offset.
func (m *VisibleTextMap) SnippetAround(offset int, radius int) string {
	if m == nil || m.Length == 0 {
		return ""
	}
	if radius <= 0 {
		radius = 40
	}
	if offset < 0 {
		offset = 0
	}
	if offset > m.Length {
		offset = m.Length
	}

	lo := offset - radius
	hi := offset + radius
	if lo < 0 {
		hi = min(m.Length, hi+(-lo))
		lo = 0
	}
	if hi > m.Length {
		lo = max(0, lo-(hi-m.Length))
		hi = m.Length
	}
	return CollapseWhitespace(m.Text(lo, hi))
}

// CollapseWhitespace replaces runs of Unicode whitespace with a single ASCII space and trims both ends.
func CollapseWhitespace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	inSpace := true // trim leading spaces
	pendingSpace := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			if !inSpace {
				pendingSpace = true
				inSpace = true
			}
			continue
		}
		if pendingSpace {
			b.WriteByte(' ')
			pendingSpace = false
		}
		b.WriteRune(r)
		inSpace = false
	}
	return b.String()
}
