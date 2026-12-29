package kosync

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nullism/bqb"

	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/db"
	"github.com/abs3ntdev/spine/internal/epub"
	"github.com/abs3ntdev/spine/internal/model"
)

const annotationSelectCols = `
	id, user_id, book_id, document_hash, clipping_id, revision, version, deleted,
	spine, start_page, end_page, pages, start_word, end_word, words, para,
	chapter, text, created_at_unix, layout_signature, start_offset, end_offset,
	ko_key, ko_datetime, ko_datetime_updated, pos0, pos1, drawer, color, note,
	source_order, pageno, unanchored, created_at, updated_at`

func scanAnnotation(row pgx.Row, extra ...any) (model.Annotation, error) {
	var a model.Annotation
	fields := []any{
		&a.ID, &a.UserID, &a.BookID, &a.DocumentHash, &a.ClippingID, &a.Revision, &a.Version, &a.Deleted,
		&a.Spine, &a.StartPage, &a.EndPage, &a.Pages, &a.StartWord, &a.EndWord, &a.Words, &a.Para,
		&a.Chapter, &a.Text, &a.CreatedAtUnix, &a.LayoutSignature, &a.StartOffset, &a.EndOffset,
		&a.KOKey, &a.KODatetime, &a.KODatetimeUpdated, &a.Pos0, &a.Pos1, &a.Drawer, &a.Color, &a.Note,
		&a.SourceOrder, &a.PageNo, &a.Unanchored, &a.CreatedAt, &a.UpdatedAt,
	}
	err := row.Scan(append(fields, extra...)...)
	return a, err
}

// A device may echo the wire representation of a longer annotation. Match
// only exact UTF-8 truncations at known limits, not arbitrary shorter edits.
func preserveFullValue(saved, incoming string, limit int) string {
	if len(saved) > limit && incoming == TruncateUTF8(saved, limit) {
		return saved
	}
	return incoming
}

func (h *Handler) handleGetClippings(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		writeErrorEnvelope(w, http.StatusUnauthorized, CodeUnauthorized, "Unauthorized")
		return
	}

	doc := strings.TrimSpace(chi.URLParam(r, "document"))
	if err := ValidateDocument(doc); err != nil {
		writeErrorEnvelope(w, http.StatusForbidden, CodeDocumentError, err.Error())
		return
	}

	pq, err := ParsePageQuery(r.URL.Query().Get("cursor"), r.URL.Query().Get("limit"))
	if err != nil {
		writeErrorEnvelope(w, http.StatusForbidden, CodeProtocolError, err.Error())
		return
	}

	ctx := r.Context()
	bookID, found, err := h.resolveBookID(ctx, doc)
	if err != nil {
		h.log.Error("resolve book for get clippings", "document", doc, "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}

	reader := r.URL.Query().Get("format") == "reader"
	q := bqb.New(`SELECT `+annotationSelectCols+` FROM annotations WHERE user_id = ? AND revision > ?`, user.ID, pq.Cursor)
	if found {
		q.Space(`AND book_id = ?`, bookID)
	} else {
		q.Space(`AND LOWER(document_hash) = LOWER(?)`, doc)
	}
	if reader {
		// Skip text-only companion records before LIMIT, not after pagination.
		// Spine-native KOReader highlights also use ko- IDs but have XPointers.
		q.Space(`AND (clipping_id NOT LIKE 'ko-%' OR pos0 <> '' OR spine <> 0
			OR start_offset IS NOT NULL OR words > 0 OR para IS NOT NULL)`)
	}
	q.Space(`ORDER BY revision ASC LIMIT ?`, pq.Limit+1)

	sqlStr, args, err := q.ToPgsql()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}

	rows, err := h.pool.Query(ctx, sqlStr, args...)
	if err != nil {
		h.log.Error("query clippings", "document", doc, "user_id", user.ID, "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}
	defer rows.Close()

	anns := make([]model.Annotation, 0)
	for rows.Next() {
		a, err := scanAnnotation(rows)
		if err != nil {
			h.log.Error("scan clipping row", "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
			return
		}
		anns = append(anns, a)
	}
	if err := rows.Err(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}

	more := len(anns) > pq.Limit
	if more {
		anns = anns[:pq.Limit]
	}

	// Lazily resolve CrossPoint chapter offsets for any KOReader-created live annotations
	// missing start_offset/end_offset.
	if found {
		var dom *epub.BookDOM
		domLoaded := false
		for i := range anns {
			a := &anns[i]
			if a.Deleted || (a.StartOffset != nil && a.EndOffset != nil) || a.Pos0 == "" {
				continue
			}
			if !domLoaded {
				dom = h.loadBookDOM(ctx, h.pool, bookID)
				domLoaded = true
			}
			if dom == nil {
				break
			}
			offsets := epub.XPointersToOffsets(dom, a.Pos0, a.Pos1, a.Text)
			if offsets == nil {
				continue
			}
			so := int64(offsets.Start)
			eo := int64(offsets.End)
			a.Spine = offsets.Spine
			a.StartOffset = &so
			a.EndOffset = &eo
			if a.Para == nil && offsets.Para != nil {
				p := *offsets.Para
				a.Para = &p
			}
			if a.Chapter == "" && offsets.Chapter != "" {
				a.Chapter = TruncateUTF8(offsets.Chapter, ChapterMax)
			}
			if a.Text == "" && offsets.Text != "" {
				a.Text = offsets.Text
			}
			a.Unanchored = false

			updQ, updArgs, qErr := bqb.New(
				`UPDATE annotations
				 SET spine = ?, start_offset = ?, end_offset = ?,
				     para = COALESCE(para, ?),
				     chapter = CASE WHEN chapter = '' THEN ? ELSE chapter END,
				     text = CASE WHEN text = '' THEN ? ELSE text END,
				     unanchored = FALSE,
				     updated_at = NOW()
				 WHERE id = ? AND revision = ? AND NOT deleted`,
				a.Spine, a.StartOffset, a.EndOffset, a.Para, a.Chapter, a.Text, a.ID, a.Revision,
			).ToPgsql()
			if qErr == nil {
				if _, execErr := h.pool.Exec(ctx, updQ, updArgs...); execErr != nil {
					h.log.Warn("persist lazy clipping offsets failed", "annotation_id", a.ID, "error", execErr)
				}
			}
		}
	}

	nextCursor := pq.Cursor
	if len(anns) > 0 {
		nextCursor = anns[len(anns)-1].Revision
	}

	items := make([]map[string]any, 0, len(anns))
	for _, a := range anns {
		a.Text = TruncateUTF8(a.Text, TextMaxBytes)
		item := EncodeClipping(a)
		if !reader && !a.Deleted {
			item["note"], item["color"] = TruncateUTF8(a.Note, TextMaxBytes), a.Color
			item["source_order"] = a.SourceOrder
		}
		items = append(items, item)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"document":     doc,
		"sync_version": SyncVersion,
		"cursor":       nextCursor,
		"until":        time.Now().UTC().Unix(),
		"more":         more,
		"items":        items,
	})
}

func (h *Handler) handlePutClippings(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		writeErrorEnvelope(w, http.StatusUnauthorized, CodeUnauthorized, "Unauthorized")
		return
	}

	doc := strings.TrimSpace(chi.URLParam(r, "document"))
	if err := ValidateDocument(doc); err != nil {
		writeErrorEnvelope(w, http.StatusForbidden, CodeDocumentError, err.Error())
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
	if err != nil {
		writeErrorEnvelope(w, http.StatusForbidden, CodeProtocolError, "Invalid items")
		return
	}

	items, err := DecodeClippingBatch(body)
	if err != nil {
		writeErrorEnvelope(w, http.StatusForbidden, CodeProtocolError, err.Error())
		return
	}

	ctx := r.Context()
	tx, bookID, found, err := h.beginDocumentWrite(ctx, doc)
	if err != nil {
		h.log.Error("resolve book for put clippings", "document", doc, "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}

	defer tx.Rollback(ctx) //nolint:errcheck
	var bookIDPtr *uuid.UUID
	var dom *epub.BookDOM
	if found {
		idCopy := bookID
		bookIDPtr = &idCopy
		dom = h.loadBookDOM(ctx, tx, bookID)
	}

	docLower := strings.ToLower(doc)
	now := time.Now().UTC()

	usedDT, err := collectUsedAnnotationDatetimes(ctx, tx, user.ID, bookIDPtr, docLower)
	if err != nil {
		h.log.Error("load used annotation datetimes", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}

	for _, item := range items {
		existing, err := findExistingAnnotationTx(ctx, tx, user.ID, bookIDPtr, docLower, item.ID)
		if err != nil {
			h.log.Error("lookup existing annotation", "clipping_id", item.ID, "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
			return
		}

		if item.Deleted {
			if existing != nil && existing.Deleted {
				continue
			}
			if existing != nil {
				updQ, updArgs, err := bqb.New(
					`UPDATE annotations
					 SET deleted = TRUE, text = '', chapter = '', note = '', color = '',
					     version = version + 1,
					     revision = nextval('sync_revision_seq'),
					     updated_at = NOW()
					 WHERE id = ?`,
					existing.ID,
				).ToPgsql()
				if err != nil {
					writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
					return
				}
				if _, err := tx.Exec(ctx, updQ, updArgs...); err != nil {
					h.log.Error("soft-delete annotation", "clipping_id", item.ID, "error", err)
					writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
					return
				}
			} else {
				insQ, insArgs, err := bqb.New(
					`INSERT INTO annotations (user_id, book_id, document_hash, clipping_id, deleted, revision)
					 VALUES (?, ?, ?, ?, TRUE, nextval('sync_revision_seq'))
					 ON CONFLICT (user_id, document_hash, clipping_id) DO UPDATE SET
					     book_id = COALESCE(annotations.book_id, EXCLUDED.book_id),
					     deleted = TRUE,
					     text = '',
					     chapter = '',
					     note = '',
					     color = '',
					     version = annotations.version + 1,
					     revision = nextval('sync_revision_seq'),
					     updated_at = NOW()`,
					user.ID, db.NullUUID(bookIDPtr), docLower, item.ID,
				).ToPgsql()
				if err != nil {
					writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
					return
				}
				if _, err := tx.Exec(ctx, insQ, insArgs...); err != nil {
					h.log.Error("insert deleted annotation tombstone", "clipping_id", item.ID, "error", err)
					writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
					return
				}
			}
			continue
		}

		// Live item: tombstones win over stale device replays.
		if existing != nil && existing.Deleted {
			continue
		}
		if existing != nil {
			item.Text = preserveFullValue(existing.Text, item.Text, TextMaxBytes)
		}

		createdAtUnix := item.CreatedAt
		if createdAtUnix == 0 && existing != nil && existing.CreatedAtUnix > 0 {
			createdAtUnix = existing.CreatedAtUnix
		}
		if createdAtUnix == 0 {
			createdAtUnix = now.Unix()
		}

		contentChanged := existing == nil ||
			existing.Text != item.Text ||
			existing.Spine != item.Spine ||
			!int64PtrEq(existing.StartOffset, item.StartOffset) ||
			!int64PtrEq(existing.EndOffset, item.EndOffset) ||
			existing.Chapter != item.Chapter ||
			existing.StartPage != item.StartPage ||
			existing.EndPage != item.EndPage ||
			existing.Pages != item.Pages ||
			existing.StartWord != item.StartWord ||
			existing.EndWord != item.EndWord ||
			existing.Words != item.Words ||
			!intPtrEq(existing.Para, item.Para) ||
			existing.LayoutSignature != item.LayoutSignature

		var (
			pos0       string
			pos1       string
			koKey      *string
			koDT       *string
			unanchored bool
		)
		note, color := "", "yellow"
		if existing != nil {
			pos0 = existing.Pos0
			pos1 = existing.Pos1
			koKey = existing.KOKey
			koDT = existing.KODatetime
			unanchored = existing.Unanchored
			note, color = existing.Note, existing.Color
		}
		if item.Note != nil && (existing == nil || !existing.noteOverride) {
			note = preserveFullValue(note, *item.Note, TextMaxBytes)
		}
		if item.Color != nil && (existing == nil || !existing.colorOverride) {
			color = *item.Color
		}

		// The companion's spine 0 is a placeholder, not evidence that a
		// matching passage in the first chapter is the original highlight.
		noLayout := item.StartOffset == nil && item.Words == 0 && item.Para == nil
		shortcut := strings.HasPrefix(item.ID, "ko-") && item.Spine == 0 && noLayout
		needsAnchor := existing == nil || contentChanged || pos0 == ""
		if shortcut && pos0 == "" {
			unanchored = true
		} else if needsAnchor {
			if dom != nil {
				var startInt, endInt *int
				if item.StartOffset != nil && item.EndOffset != nil {
					s := int(*item.StartOffset)
					e := int(*item.EndOffset)
					startInt = &s
					endInt = &e
				}
				xpRange := epub.ClippingToXPointers(dom, item.Spine, item.Text, startInt, endInt)
				if xpRange != nil && xpRange.Pos0 != "" {
					pos0 = xpRange.Pos0
					pos1 = xpRange.Pos1
					unanchored = false
					dt := ""
					if koDT != nil && *koDT != "" {
						dt = *koDT
					} else {
						dt = allocateUniqueKODatetime(createdAtUnix, usedDT)
					}
					k := KOKey(dt, pos0)
					koDT = &dt
					koKey = &k
				} else if pos0 == "" {
					unanchored = true
				}
			} else if pos0 == "" {
				unanchored = true
			}
		}

		// Metadata edits change the revision without forcing a new anchor.
		if existing != nil && !contentChanged && existing.Note == note && existing.Color == color &&
			(item.SourceOrder == nil || intPtrEq(existing.SourceOrder, item.SourceOrder)) &&
			existing.Pos0 == pos0 && existing.Pos1 == pos1 && existing.Unanchored == unanchored {
			continue
		}

		if existing != nil {
			updQ, updArgs, err := bqb.New(
				`UPDATE annotations
				 SET book_id = COALESCE(book_id, ?),
				     spine = ?, start_page = ?, end_page = ?, pages = ?,
				     start_word = ?, end_word = ?, words = ?, para = ?,
				     chapter = ?, text = ?, created_at_unix = ?, layout_signature = ?,
				     start_offset = ?, end_offset = ?, note = ?, color = ?,
				     source_order = COALESCE(?, source_order),
				     pos0 = ?, pos1 = ?, ko_key = ?, ko_datetime = ?, unanchored = ?,
				     version = version + 1,
				     revision = nextval('sync_revision_seq'),
				     updated_at = NOW()
				 WHERE id = ?`,
				db.NullUUID(bookIDPtr),
				item.Spine, item.StartPage, item.EndPage, item.Pages,
				item.StartWord, item.EndWord, item.Words, item.Para,
				item.Chapter, item.Text, createdAtUnix, item.LayoutSignature,
				item.StartOffset, item.EndOffset, note, color, item.SourceOrder,
				pos0, pos1, koKey, koDT, unanchored,
				existing.ID,
			).ToPgsql()
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
				return
			}
			if _, err := tx.Exec(ctx, updQ, updArgs...); err != nil {
				h.log.Error("update annotation from clipping", "clipping_id", item.ID, "error", err)
				writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
				return
			}
		} else {
			insQ, insArgs, err := bqb.New(
				`INSERT INTO annotations (
					user_id, book_id, document_hash, clipping_id, revision, version, deleted,
					spine, start_page, end_page, pages, start_word, end_word, words, para,
					chapter, text, created_at_unix, layout_signature, start_offset, end_offset,
					ko_key, ko_datetime, pos0, pos1, unanchored, note, color, source_order
				 ) VALUES (
					?, ?, ?, ?, nextval('sync_revision_seq'), 1, FALSE,
					?, ?, ?, ?, ?, ?, ?, ?,
					?, ?, ?, ?, ?, ?,
					?, ?, ?, ?, ?, ?, ?, ?
				 )
				 ON CONFLICT (user_id, document_hash, clipping_id) DO UPDATE SET
					book_id = COALESCE(annotations.book_id, EXCLUDED.book_id),
					spine = EXCLUDED.spine,
					start_page = EXCLUDED.start_page,
					end_page = EXCLUDED.end_page,
					pages = EXCLUDED.pages,
					start_word = EXCLUDED.start_word,
					end_word = EXCLUDED.end_word,
					words = EXCLUDED.words,
					para = EXCLUDED.para,
					chapter = EXCLUDED.chapter,
					text = EXCLUDED.text,
					created_at_unix = EXCLUDED.created_at_unix,
					layout_signature = EXCLUDED.layout_signature,
					start_offset = EXCLUDED.start_offset,
					end_offset = EXCLUDED.end_offset,
					ko_key = EXCLUDED.ko_key,
					ko_datetime = EXCLUDED.ko_datetime,
					pos0 = EXCLUDED.pos0,
					pos1 = EXCLUDED.pos1,
					unanchored = EXCLUDED.unanchored,
					note = CASE WHEN annotations.web_note_override THEN annotations.note ELSE EXCLUDED.note END,
					color = CASE WHEN annotations.web_color_override THEN annotations.color ELSE EXCLUDED.color END,
					source_order = COALESCE(EXCLUDED.source_order, annotations.source_order),
					version = annotations.version + 1,
					revision = nextval('sync_revision_seq'),
					updated_at = NOW()
				 WHERE annotations.deleted = FALSE`,
				user.ID, db.NullUUID(bookIDPtr), docLower, item.ID,
				item.Spine, item.StartPage, item.EndPage, item.Pages,
				item.StartWord, item.EndWord, item.Words, item.Para,
				item.Chapter, item.Text, createdAtUnix, item.LayoutSignature,
				item.StartOffset, item.EndOffset,
				koKey, koDT, pos0, pos1, unanchored, note, color, item.SourceOrder,
			).ToPgsql()
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
				return
			}
			if _, err := tx.Exec(ctx, insQ, insArgs...); err != nil {
				h.log.Error("insert annotation from clipping", "clipping_id", item.ID, "error", err)
				writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
				return
			}
		}
	}

	if err := tx.Commit(ctx); err != nil {
		h.log.Error("commit put clippings tx", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"until":    time.Now().UTC().Unix(),
		"accepted": len(items),
	})
}

type storedClipping struct {
	model.Annotation
	noteOverride  bool
	colorOverride bool
}

func findExistingAnnotationTx(
	ctx context.Context,
	tx pgx.Tx,
	userID uuid.UUID,
	bookID *uuid.UUID,
	docLower, clippingID string,
) (*storedClipping, error) {
	q := bqb.New(`SELECT `+annotationSelectCols+`, web_note_override, web_color_override
		FROM annotations WHERE user_id = ? AND clipping_id = ?`, userID, clippingID)
	if bookID != nil {
		q.Space(`AND book_id = ?`, *bookID)
	} else {
		q.Space(`AND LOWER(document_hash) = ?`, docLower)
	}
	q.Space(`ORDER BY deleted DESC, revision DESC LIMIT 1`)
	sqlStr, args, err := q.ToPgsql()
	if err != nil {
		return nil, err
	}
	var a storedClipping
	a.Annotation, err = scanAnnotation(tx.QueryRow(ctx, sqlStr, args...), &a.noteOverride, &a.colorOverride)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

func collectUsedAnnotationDatetimes(
	ctx context.Context,
	tx pgx.Tx,
	userID uuid.UUID,
	bookID *uuid.UUID,
	docLower string,
) (map[string]struct{}, error) {
	var q *bqb.Query
	if bookID != nil {
		q = bqb.New(
			`SELECT ko_datetime FROM annotations WHERE user_id = ? AND book_id = ? AND ko_datetime IS NOT NULL`,
			userID, *bookID,
		)
	} else {
		q = bqb.New(
			`SELECT ko_datetime FROM annotations WHERE user_id = ? AND LOWER(document_hash) = ? AND ko_datetime IS NOT NULL`,
			userID, docLower,
		)
	}
	sqlStr, args, err := q.ToPgsql()
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, sqlStr, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	used := make(map[string]struct{})
	for rows.Next() {
		var dt string
		if err := rows.Scan(&dt); err == nil && dt != "" {
			used[dt] = struct{}{}
		}
	}
	return used, rows.Err()
}

func allocateUniqueKODatetime(baseUnix int64, used map[string]struct{}) string {
	sec := baseUnix
	if sec <= 0 {
		sec = time.Now().UTC().Unix()
	}
	for {
		dt := KODatetime(sec)
		if _, exists := used[dt]; !exists {
			used[dt] = struct{}{}
			return dt
		}
		sec++
	}
}

func int64PtrEq(a, b *int64) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func intPtrEq(a, b *int) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}
