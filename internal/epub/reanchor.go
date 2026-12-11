package epub

import (
	"sort"
	"unicode"
	"unicode/utf8"
)

// ProgressAnchor holds the plain context and optional coordinates saved by sync.
type ProgressAnchor struct {
	Locator    string
	Snippet    string
	Spine      *int
	CharOffset *int
}

// ReanchorProgress verifies the saved locator before searching by context.
// Recover the cursor from the old edition: a plain snippet is not necessarily
// centered after trimming, collapsing whitespace or sliding at chapter edges.
func ReanchorProgress(old, book *BookDOM, anchor ProgressAnchor) *CanonicalPosition {
	target := CollapseWhitespace(anchor.Snippet)
	if book == nil || target == "" {
		return nil
	}
	// Linking a device can update the locator without refreshing char_offset.
	// Prefer the locator if its original context still agrees.
	source := anchor.position(old, target)
	var cursor snippetCursor
	if source != nil {
		cursor = cursorAt(old, source)
	}
	if pos := anchor.position(book, target); pos != nil {
		if source == nil || cursorAt(book, pos) == cursor {
			return pos
		}
	}

	// Only legacy text-only anchors describe the start of a match. If the
	// original coordinate cannot be verified, leave saved progress alone.
	hasCoordinate := anchor.Locator != "" || anchor.CharOffset != nil
	if source == nil && hasCoordinate {
		return nil
	}
	hit, ambiguous := uniqueMatch(book, target)
	if hit == nil && !ambiguous && source != nil {
		// A new neighboring paragraph can break the window even if the
		// text node containing the cursor survived intact.
		fragment, local := nodeContext(old, source)
		if fragment != "" && fragment != target {
			hit, _ = uniqueMatch(book, fragment)
			cursor = local
		}
	}
	if hit == nil {
		return nil
	}
	return positionAt(book, hit.spine, hit.text, cursor.resolve(hit))
}

func (a ProgressAnchor) position(book *BookDOM, target string) *CanonicalPosition {
	if book == nil {
		return nil
	}
	if pos := ResolveXPointerPosition(book, a.Locator); pos != nil && pos.ContextSnippet == target {
		return pos
	}
	if a.Spine == nil || a.CharOffset == nil {
		return nil
	}
	m := NewVisibleTextMap(book.Chapter(*a.Spine))
	if m.SnippetAround(*a.CharOffset, defaultSnippetRadius) != target {
		return nil
	}
	return positionAt(book, *a.Spine, m, *a.CharOffset)
}

func positionAt(book *BookDOM, spine int, m *VisibleTextMap, offset int) *CanonicalPosition {
	root := book.Chapter(spine)
	pt := m.PointAt(offset, offset == m.Length)
	if pt == nil {
		return nil
	}
	xpath, ok := textXPointer(spine, getDocumentElement(root), pt.Node, pt.RuneOffset)
	if !ok {
		return nil
	}
	return buildCanonicalPosition(book, spine, root, m, offset, xpath, pt.Node)
}

// index identifies a normalized rune; delta preserves positions in whitespace
// runs, including trimmed leading (negative) and trailing whitespace.
type snippetCursor struct {
	index int
	delta int
}

func cursorAt(book *BookDOM, pos *CanonicalPosition) snippetCursor {
	m := NewVisibleTextMap(book.Chapter(pos.Spine))
	lo, hi := snippetBounds(pos.CharOffset, defaultSnippetRadius, m.Length)
	_, cursor := contextCursor(m.Text(lo, hi), pos.CharOffset-lo)
	return cursor
}

func nodeContext(book *BookDOM, pos *CanonicalPosition) (string, snippetCursor) {
	pt := resolveTextPoint(book.Chapter(pos.Spine), pos.Spine, pos.XPath)
	if pt == nil {
		return "", snippetCursor{}
	}
	text := pt.Node.Data
	lo, hi := snippetBounds(pt.RuneOffset, defaultSnippetRadius, utf8.RuneCountInString(text))
	return contextCursor(string([]rune(text)[lo:hi]), pt.RuneOffset-lo)
}

func contextCursor(text string, offset int) (string, snippetCursor) {
	offsets := make([]int, 0, len(text))
	context := collapseWhitespace(text, &offsets)
	if len(offsets) == 0 {
		return "", snippetCursor{}
	}
	i := max(0, sort.SearchInts(offsets, offset+1)-1)
	return context, snippetCursor{index: i, delta: offset - offsets[i]}
}

func (c snippetCursor) resolve(hit *textMatch) int {
	start := hit.offsets[c.index]
	if c.delta == 0 {
		return start
	}
	if c.index+1 < len(hit.offsets) && c.delta > 0 {
		return min(start+c.delta, hit.offsets[c.index+1])
	}
	// Do not cross non-whitespace outside the match if padding changed.
	lo := max(0, start+c.delta)
	hi := min(hit.text.Length, start+c.delta)
	if c.delta < 0 {
		padding := []rune(hit.text.Text(lo, start))
		for i := len(padding) - 1; i >= 0; i-- {
			if !unicode.IsSpace(padding[i]) {
				return lo + i + 1
			}
		}
		return lo
	}
	for i, r := range []rune(hit.text.Text(start+1, hi)) {
		if !unicode.IsSpace(r) {
			return start + 1 + i
		}
	}
	return hi
}

// ReanchorAnnotation accepts a verified range or a book-wide unique quote.
func ReanchorAnnotation(book *BookDOM, loc XPointerRange, quote string) *XPointerRange {
	target := CollapseWhitespace(quote)
	if book == nil || target == "" {
		return nil
	}
	// Empty text disables XPointersToOffsets' chapter-local search fallback.
	original := XPointersToOffsets(book, loc.Pos0, loc.Pos1, "")
	if original != nil && CollapseWhitespace(original.Text) == target {
		return &loc
	}
	hit, _ := uniqueMatch(book, target)
	if hit == nil {
		return nil
	}
	start, end := hit.offsets[0], hit.offsets[len(hit.offsets)-1]+1
	return ClippingToXPointers(book, hit.spine, quote, &start, &end)
}

type textMatch struct {
	spine   int
	text    *VisibleTextMap
	offsets []int
}

func uniqueMatch(book *BookDOM, target string) (match *textMatch, ambiguous bool) {
	var hit *textMatch
	for spine := range book.Spine {
		m := NewVisibleTextMap(book.Chapter(spine))
		offsets, repeated := m.match(target)
		if repeated || (len(offsets) > 0 && hit != nil) {
			return nil, true
		}
		if len(offsets) > 0 {
			hit = &textMatch{spine: spine, text: m, offsets: offsets}
		}
	}
	return hit, false
}
