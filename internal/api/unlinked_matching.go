package api

import (
	"context"

	"github.com/google/uuid"

	"github.com/abs3ntdev/spine/internal/epub"
	"github.com/abs3ntdev/spine/internal/kosync"
	"github.com/abs3ntdev/spine/internal/model"
)

type bookHint struct {
	title, authors string
}

func (item *unlinkedKOSyncItem) hint() bookHint {
	return bookHint{title: normalizeBookTitle(item.TitleHint), authors: normalizeBookTitle(item.AuthorsHint)}
}

// Scan the catalog once and count only requested keys. A title-only hint must
// be unique across all authors; an author hint must match without fallback.
func (s *Server) suggestUnlinkedBooks(ctx context.Context, items []unlinkedKOSyncItem) error {
	type match struct {
		id    uuid.UUID
		title string
		count int
	}
	matches := make(map[bookHint]*match)
	for i := range items {
		if hint := items[i].hint(); hint.title != "" {
			matches[hint] = &match{}
		}
	}
	if len(matches) == 0 {
		return nil
	}

	rows, err := s.pool.Query(ctx, `SELECT id, title, authors_text FROM books`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var title, authors string
		if err := rows.Scan(&id, &title, &authors); err != nil {
			return err
		}
		key := bookHint{title: normalizeBookTitle(title)}
		if m := matches[key]; m != nil {
			m.id, m.title, m.count = id, title, m.count+1
		}
		key.authors = normalizeBookTitle(authors)
		if m := matches[key]; key.authors != "" && m != nil {
			m.id, m.title, m.count = id, title, m.count+1
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range items {
		if m := matches[items[i].hint()]; m != nil && m.count == 1 {
			items[i].SuggestedBookID = &m.id
			items[i].SuggestedBookTitle = m.title
		}
	}
	return nil
}

func (item *unlinkedKOSyncItem) positionConflicts(book *model.Book, path string, raw []byte) bool {
	hint := item.hint()
	conflicts := func(hint, field string) bool {
		value := normalizeBookTitle(field)
		return hint != "" && value != "" && hint != value
	}
	if conflicts(hint.title, book.Title) || conflicts(hint.authors, book.AuthorsText) {
		return true
	}

	// Opaque device locators and unavailable files are not evidence of a mismatch.
	pos := kosync.ParsePositionBytes(raw)
	if path == "" || (pos == nil && epub.ParseXPointer(item.ProgressLocator) == nil) {
		return false
	}
	dom, err := epub.OpenBookDOM(path)
	if err != nil {
		return false
	}
	if pos != nil && pos.Spine >= len(dom.Spine) {
		return true
	}
	invalid := func(locator string) bool {
		xp := epub.ParseXPointer(locator)
		if xp == nil {
			return false
		}
		if pos != nil && xp.Spine != pos.Spine {
			return true
		}
		resolved := epub.ResolveXPointerPosition(dom, locator)
		if resolved == nil {
			return true
		}
		// The resolver clamps offsets for display. Don't transfer an offset
		// beyond the end of a shorter text node to the managed book.
		if xp.Offset != nil {
			actual := epub.ParseXPointer(resolved.XPath)
			return actual != nil && actual.Offset != nil && *actual.Offset < *xp.Offset
		}
		return false
	}
	if invalid(item.ProgressLocator) {
		return true
	}
	return pos != nil && pos.XPath != item.ProgressLocator && invalid(pos.XPath)
}
