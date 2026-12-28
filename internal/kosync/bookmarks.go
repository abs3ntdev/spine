package kosync

import (
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nullism/bqb"

	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/db"
	"github.com/abs3ntdev/spine/internal/model"
)

const bookmarkSelectCols = `
	id, user_id, book_id, document_hash, bookmark_id, revision, deleted,
	xpath, percentage, summary, si, pc, pp, name, vo, title,
	ko_key, ko_datetime, ko_datetime_updated, created_at, updated_at`

func scanBookmark(row pgx.Row) (model.Bookmark, error) {
	var b model.Bookmark
	err := row.Scan(
		&b.ID, &b.UserID, &b.BookID, &b.DocumentHash, &b.BookmarkID, &b.Revision, &b.Deleted,
		&b.XPath, &b.Percentage, &b.Summary, &b.SI, &b.PC, &b.PP, &b.Name, &b.VO, &b.Title,
		&b.KOKey, &b.KODatetime, &b.KODatetimeUpdated, &b.CreatedAt, &b.UpdatedAt,
	)
	return b, err
}

func (h *Handler) handleGetBookmarks(w http.ResponseWriter, r *http.Request) {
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
		h.log.Error("resolve book for get bookmarks", "document", doc, "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}

	q := bqb.New(`SELECT `+bookmarkSelectCols+` FROM bookmarks WHERE user_id = ? AND revision > ?`, user.ID, pq.Cursor)
	if found {
		q.Space(`AND book_id = ?`, bookID)
	} else {
		q.Space(`AND LOWER(document_hash) = LOWER(?)`, doc)
	}
	if r.URL.Query().Get("format") == "reader" {
		// Firmware stores bookmark IDs as uint64, unlike the companion.
		q.Space(`AND bookmark_id NOT LIKE 'ko-%'`)
	}
	q.Space(`ORDER BY revision ASC LIMIT ?`, pq.Limit+1)

	sqlStr, args, err := q.ToPgsql()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}

	rows, err := h.pool.Query(ctx, sqlStr, args...)
	if err != nil {
		h.log.Error("query bookmarks", "document", doc, "user_id", user.ID, "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}
	defer rows.Close()

	bms := make([]model.Bookmark, 0)
	for rows.Next() {
		b, err := scanBookmark(rows)
		if err != nil {
			h.log.Error("scan bookmark row", "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
			return
		}
		bms = append(bms, b)
	}
	if err := rows.Err(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}

	more := len(bms) > pq.Limit
	if more {
		bms = bms[:pq.Limit]
	}

	nextCursor := pq.Cursor
	if len(bms) > 0 {
		nextCursor = bms[len(bms)-1].Revision
	}

	items := make([]map[string]any, 0, len(bms))
	for _, b := range bms {
		items = append(items, EncodeBookmark(b))
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"document":     doc,
		"sync_version": SyncVersion,
		"cursor":       nextCursor,
		"more":         more,
		"items":        items,
	})
}

func (h *Handler) handlePutBookmarks(w http.ResponseWriter, r *http.Request) {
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

	items, err := DecodeBookmarkBatch(body)
	if err != nil {
		writeErrorEnvelope(w, http.StatusForbidden, CodeProtocolError, err.Error())
		return
	}

	ctx := r.Context()
	tx, bookID, found, err := h.beginDocumentWrite(ctx, doc)
	if err != nil {
		h.log.Error("resolve book for put bookmarks", "document", doc, "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}

	defer tx.Rollback(ctx) //nolint:errcheck
	var bookIDPtr *uuid.UUID
	if found {
		idCopy := bookID
		bookIDPtr = &idCopy
	}

	docLower := strings.ToLower(doc)
	now := time.Now().UTC()

	usedDT, err := collectUsedBookmarkDatetimes(ctx, tx, user.ID, bookIDPtr, docLower)
	if err != nil {
		h.log.Error("load used bookmark datetimes", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}

	for _, item := range items {
		existing, err := findExistingBookmarkTx(ctx, tx, user.ID, bookIDPtr, docLower, item.ID)
		if err != nil {
			h.log.Error("lookup existing bookmark", "bookmark_id", item.ID, "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
			return
		}

		// A stale device can replay a live bookmark after another device deleted it.
		if existing != nil && existing.Deleted {
			continue
		}
		if item.Deleted {
			if existing != nil {
				updQ, updArgs, err := bqb.New(
					`UPDATE bookmarks
					 SET deleted = TRUE, xpath = '', summary = '', name = '', title = '', vo = NULL,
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
					h.log.Error("soft-delete bookmark", "bookmark_id", item.ID, "error", err)
					writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
					return
				}
			} else {
				insQ, insArgs, err := bqb.New(
					`INSERT INTO bookmarks (user_id, book_id, document_hash, bookmark_id, deleted, revision)
					 VALUES (?, ?, ?, ?, TRUE, nextval('sync_revision_seq'))
					 ON CONFLICT (user_id, document_hash, bookmark_id) DO UPDATE SET
					     book_id = COALESCE(bookmarks.book_id, EXCLUDED.book_id),
					     deleted = TRUE,
					     xpath = '',
					     summary = '',
					     name = '',
					     title = '',
					     vo = NULL,
					     revision = nextval('sync_revision_seq'),
					     updated_at = NOW()`,
					user.ID, db.NullUUID(bookIDPtr), docLower, item.ID,
				).ToPgsql()
				if err != nil {
					writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
					return
				}
				if _, err := tx.Exec(ctx, insQ, insArgs...); err != nil {
					h.log.Error("insert deleted bookmark tombstone", "bookmark_id", item.ID, "error", err)
					writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
					return
				}
			}
			continue
		}

		if existing != nil {
			if !item.voSet {
				item.VO = existing.VO
			}
			if !item.nameSet {
				item.Name = existing.Name
			}
		}
		title := BookmarkTitleFor(item.Name, item.Summary)
		// A native KOReader title can be longer than its firmware label.
		// Only replace it on a label edit, not a layout update or echo.
		if existing != nil && item.Name != "" && item.Name == existing.Name {
			title = existing.Title
		}
		if existing != nil &&
			existing.Title == title &&
			existing.XPath == item.XPath &&
			existing.Name == item.Name &&
			existing.Summary == item.Summary &&
			math.Abs(existing.Percentage-item.Percentage) < 1e-6 &&
			existing.SI == item.SI &&
			existing.PC == item.PC &&
			existing.PP == item.PP &&
			int64PtrEq(existing.VO, item.VO) {
			continue
		}

		var koDT, koKey *string
		if existing != nil && existing.XPath == item.XPath &&
			existing.KODatetime != nil && *existing.KODatetime != "" {
			koDT = existing.KODatetime
			if existing.KOKey != nil && *existing.KOKey != "" {
				koKey = existing.KOKey
			} else {
				k := KOKey(*koDT, item.XPath)
				koKey = &k
			}
		} else {
			dt := allocateUniqueKODatetime(now.Unix(), usedDT)
			k := KOKey(dt, item.XPath)
			koDT = &dt
			koKey = &k
		}

		if existing != nil {
			updQ, updArgs, err := bqb.New(
				`UPDATE bookmarks
				 SET book_id = COALESCE(book_id, ?),
				     xpath = ?, percentage = ?, summary = ?,
				     si = ?, pc = ?, pp = ?, name = ?, vo = ?, title = ?,
				     ko_key = ?, ko_datetime = ?,
				     revision = nextval('sync_revision_seq'),
				     updated_at = NOW()
				 WHERE id = ?`,
				db.NullUUID(bookIDPtr),
				item.XPath, item.Percentage, item.Summary,
				item.SI, item.PC, item.PP, item.Name, item.VO, title,
				koKey, koDT,
				existing.ID,
			).ToPgsql()
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
				return
			}
			if _, err := tx.Exec(ctx, updQ, updArgs...); err != nil {
				h.log.Error("update bookmark", "bookmark_id", item.ID, "error", err)
				writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
				return
			}
		} else {
			insQ, insArgs, err := bqb.New(
				`INSERT INTO bookmarks (
					user_id, book_id, document_hash, bookmark_id, revision, deleted,
					xpath, percentage, summary, si, pc, pp, name, vo, title,
					ko_key, ko_datetime
				 ) VALUES (
					?, ?, ?, ?, nextval('sync_revision_seq'), FALSE,
					?, ?, ?, ?, ?, ?, ?, ?, ?,
					?, ?
				 )
				 ON CONFLICT (user_id, document_hash, bookmark_id) DO UPDATE SET
					book_id = COALESCE(bookmarks.book_id, EXCLUDED.book_id),
					xpath = EXCLUDED.xpath,
					percentage = EXCLUDED.percentage,
					summary = EXCLUDED.summary,
					si = EXCLUDED.si,
					pc = EXCLUDED.pc,
					pp = EXCLUDED.pp,
					name = EXCLUDED.name,
					vo = EXCLUDED.vo,
					title = EXCLUDED.title,
					ko_key = EXCLUDED.ko_key,
					ko_datetime = EXCLUDED.ko_datetime,
					revision = nextval('sync_revision_seq'),
					updated_at = NOW()
				 WHERE NOT bookmarks.deleted`,
				user.ID, db.NullUUID(bookIDPtr), docLower, item.ID,
				item.XPath, item.Percentage, item.Summary, item.SI, item.PC, item.PP, item.Name, item.VO, title,
				koKey, koDT,
			).ToPgsql()
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
				return
			}
			if _, err := tx.Exec(ctx, insQ, insArgs...); err != nil {
				h.log.Error("insert bookmark", "bookmark_id", item.ID, "error", err)
				writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
				return
			}
		}
	}

	if err := tx.Commit(ctx); err != nil {
		h.log.Error("commit put bookmarks tx", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"accepted": len(items),
	})
}

func findExistingBookmarkTx(
	ctx context.Context,
	tx pgx.Tx,
	userID uuid.UUID,
	bookID *uuid.UUID,
	docLower, bookmarkID string,
) (*model.Bookmark, error) {
	var q *bqb.Query
	if bookID != nil {
		q = bqb.New(
			`SELECT `+bookmarkSelectCols+`
			 FROM bookmarks
			 WHERE user_id = ? AND book_id = ? AND bookmark_id = ?
			 LIMIT 1`,
			userID, *bookID, bookmarkID,
		)
	} else {
		q = bqb.New(
			`SELECT `+bookmarkSelectCols+`
			 FROM bookmarks
			 WHERE user_id = ? AND LOWER(document_hash) = ? AND bookmark_id = ?
			 LIMIT 1`,
			userID, docLower, bookmarkID,
		)
	}
	sqlStr, args, err := q.ToPgsql()
	if err != nil {
		return nil, err
	}
	b, err := scanBookmark(tx.QueryRow(ctx, sqlStr, args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &b, nil
}

func collectUsedBookmarkDatetimes(
	ctx context.Context,
	tx pgx.Tx,
	userID uuid.UUID,
	bookID *uuid.UUID,
	docLower string,
) (map[string]struct{}, error) {
	var q *bqb.Query
	if bookID != nil {
		q = bqb.New(
			`SELECT ko_datetime FROM bookmarks WHERE user_id = ? AND book_id = ? AND ko_datetime IS NOT NULL`,
			userID, *bookID,
		)
	} else {
		q = bqb.New(
			`SELECT ko_datetime FROM bookmarks WHERE user_id = ? AND LOWER(document_hash) = ? AND ko_datetime IS NOT NULL`,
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
