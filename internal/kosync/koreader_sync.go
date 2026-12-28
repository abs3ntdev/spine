package kosync

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nullism/bqb"

	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/db"
	"github.com/abs3ntdev/spine/internal/epub"
	"github.com/abs3ntdev/spine/internal/model"
)

type koSyncRequest struct {
	DeviceID            string             `json:"device_id"`
	KnownAnnotationKeys []string           `json:"known_annotation_keys"`
	Annotations         []koSyncAnnotation `json:"annotations"`
	KnownBookmarkKeys   []string           `json:"known_bookmark_keys"`
	Bookmarks           []koSyncBookmark   `json:"bookmarks"`
}

type koSyncAnnotation struct {
	Key             string `json:"key"`
	Datetime        string `json:"datetime"`
	DatetimeUpdated string `json:"datetime_updated,omitempty"`
	Pos0            string `json:"pos0"`
	Pos1            string `json:"pos1,omitempty"`
	Text            string `json:"text"`
	Note            string `json:"note,omitempty"`
	Color           string `json:"color,omitempty"`
	Drawer          string `json:"drawer,omitempty"`
	Chapter         string `json:"chapter,omitempty"`
	PageNo          *int   `json:"pageno,omitempty"`
}

type koSyncBookmark struct {
	Key             string  `json:"key"`
	Datetime        string  `json:"datetime"`
	DatetimeUpdated *string `json:"datetime_updated,omitempty"`
	Pos             string  `json:"pos"`
	Note            string  `json:"note,omitempty"`
	Chapter         string  `json:"chapter,omitempty"`
	PageNo          *int    `json:"pageno,omitempty"`
}

type koSyncAnnotationDelta struct {
	Upsert []koSyncAnnotation `json:"upsert"`
	Delete []string           `json:"delete"`
}

type koSyncBookmarkDelta struct {
	Upsert []koSyncBookmark `json:"upsert"`
	Delete []string         `json:"delete"`
}

type koSyncResponse struct {
	Document    string                `json:"document"`
	Matched     bool                  `json:"matched"`
	Annotations koSyncAnnotationDelta `json:"annotations"`
	Bookmarks   koSyncBookmarkDelta   `json:"bookmarks"`
}

func (h *Handler) handleKOReaderSync(w http.ResponseWriter, r *http.Request) {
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

	var req koSyncRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20)).Decode(&req); err != nil {
		writeErrorEnvelope(w, http.StatusForbidden, CodeProtocolError, "Invalid sync payload")
		return
	}

	ctx := r.Context()
	tx, bookID, matched, err := h.beginDocumentWrite(ctx, doc)
	if err != nil {
		h.log.Error("resolve book for koreader sync", "document", doc, "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}

	defer tx.Rollback(ctx) //nolint:errcheck
	var bookIDPtr *uuid.UUID
	var dom *epub.BookDOM
	if matched {
		idCopy := bookID
		bookIDPtr = &idCopy
		dom = h.loadBookDOM(ctx, tx, bookID)
	}

	docLower := strings.ToLower(doc)
	now := time.Now().UTC()

	// 1. Load existing annotations & merge incoming KOReader highlights.
	existingAnns, err := loadAnnotationsTx(ctx, tx, user.ID, bookIDPtr, docLower)
	if err != nil {
		h.log.Error("load annotations for koreader sync", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}

	annByKey := make(map[string]*model.Annotation, len(existingAnns))
	annByClipID := make(map[string]*model.Annotation, len(existingAnns))
	usedAnnDT := make(map[string]struct{}, len(existingAnns))
	for i := range existingAnns {
		a := &existingAnns[i]
		if a.KOKey != nil && *a.KOKey != "" {
			annByKey[*a.KOKey] = a
		}
		if a.KODatetime != nil && *a.KODatetime != "" {
			usedAnnDT[*a.KODatetime] = struct{}{}
			if a.Pos0 != "" {
				fk := KOKey(*a.KODatetime, a.Pos0)
				if _, exists := annByKey[fk]; !exists {
					annByKey[fk] = a
				}
			}
		}
		annByClipID[a.ClippingID] = a
	}

	incomingAnnKeys := make(map[string]struct{}, len(req.Annotations))
	for _, ann := range req.Annotations {
		pos0 := strings.TrimSpace(ann.Pos0)
		if pos0 == "" {
			continue
		}
		pos1 := strings.TrimSpace(ann.Pos1)
		dt := strings.TrimSpace(ann.Datetime)
		if dt == "" {
			dt = allocateUniqueKODatetime(now.Unix(), usedAnnDT)
		} else {
			usedAnnDT[dt] = struct{}{}
		}
		key := strings.TrimSpace(ann.Key)
		if key == "" {
			key = KOKey(dt, pos0)
		}
		fallbackKey := KOKey(dt, pos0)
		incomingAnnKeys[key] = struct{}{}
		incomingAnnKeys[fallbackKey] = struct{}{}

		drawer := strings.TrimSpace(ann.Drawer)
		if drawer == "" {
			drawer = "lighten"
		}
		color := strings.TrimSpace(ann.Color)
		if color == "" {
			color = "yellow"
		}
		note := ann.Note
		chapter := TruncateUTF8(strings.TrimSpace(ann.Chapter), ChapterMax)
		text := ann.Text
		dtUpdated := strings.TrimSpace(ann.DatetimeUpdated)

		existing := annByKey[key]
		if existing == nil {
			existing = annByKey[fallbackKey]
		}
		clipID := koClippingID(key)
		if existing == nil {
			existing = annByClipID[clipID]
		}

		if existing != nil {
			if existing.Deleted {
				// Server deletion wins; client will receive this key in annotations.delete.
				continue
			}

			// If Spine Web UI updated the annotation more recently (via ko_datetime_updated),
			// keep server's note/color/drawer when incoming has no newer datetime_updated.
			serverNewer := false
			if existing.KODatetimeUpdated != nil && *existing.KODatetimeUpdated != "" {
				if dtUpdated <= *existing.KODatetimeUpdated {
					serverNewer = true
				}
			}

			// Older KOReader clients may replay either the legacy KO note
			// prefix or a clipping originally fetched through CrossPoint.
			effNote := preserveFullValue(existing.Note, note, NoteMax)
			effNote = preserveFullValue(existing.Note, effNote, TextMaxBytes)
			effColor := color
			effDrawer := drawer
			effDTUpdated := existing.KODatetimeUpdated
			if serverNewer {
				effNote = existing.Note
				effColor = existing.Color
				effDrawer = existing.Drawer
			} else if dtUpdated != "" {
				u := dtUpdated
				effDTUpdated = &u
			}

			effText := preserveFullValue(existing.Text, text, TextMaxBytes)
			if effText == "" {
				effText = existing.Text
			}
			effChapter := chapter
			if effChapter == "" {
				effChapter = existing.Chapter
			}
			effPos1 := pos1
			if effPos1 == "" {
				effPos1 = existing.Pos1
			}
			effPageNo := ann.PageNo
			if effPageNo == nil || *effPageNo <= 0 {
				effPageNo = existing.PageNo
			}

			spine := existing.Spine
			startOff := existing.StartOffset
			endOff := existing.EndOffset
			para := existing.Para
			unanchored := existing.Unanchored

			posChanged := existing.Pos0 != pos0 || existing.Pos1 != effPos1 || existing.Text != effText
			if dom != nil && (posChanged || startOff == nil || endOff == nil) {
				if offsets := epub.XPointersToOffsets(dom, pos0, effPos1, effText); offsets != nil {
					spine = offsets.Spine
					so := int64(offsets.Start)
					eo := int64(offsets.End)
					startOff = &so
					endOff = &eo
					if offsets.Para != nil {
						p := *offsets.Para
						para = &p
					}
					if effChapter == "" && offsets.Chapter != "" {
						effChapter = TruncateUTF8(offsets.Chapter, ChapterMax)
					}
					if effText == "" && offsets.Text != "" {
						effText = offsets.Text
					}
					unanchored = false
				}
			}

			changed := posChanged ||
				existing.Note != effNote ||
				existing.Color != effColor ||
				existing.Drawer != effDrawer ||
				existing.Chapter != effChapter ||
				existing.Spine != spine ||
				!int64PtrEq(existing.StartOffset, startOff) ||
				!int64PtrEq(existing.EndOffset, endOff) ||
				existing.Unanchored != unanchored

			if !changed {
				continue
			}

			updQ, updArgs, err := bqb.New(
				`UPDATE annotations
				 SET book_id = COALESCE(book_id, ?),
				     spine = ?, para = ?, chapter = ?, text = ?,
				     start_offset = ?, end_offset = ?,
				     ko_key = ?, ko_datetime = ?, ko_datetime_updated = ?,
				     pos0 = ?, pos1 = ?, drawer = ?, color = ?, note = ?,
				     pageno = ?, unanchored = ?,
				     version = version + 1,
				     revision = nextval('sync_revision_seq'),
				     updated_at = NOW()
				 WHERE id = ?`,
				db.NullUUID(bookIDPtr),
				spine, para, effChapter, effText,
				startOff, endOff,
				key, dt, effDTUpdated,
				pos0, effPos1, effDrawer, effColor, effNote,
				effPageNo, unanchored,
				existing.ID,
			).ToPgsql()
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
				return
			}
			if _, err := tx.Exec(ctx, updQ, updArgs...); err != nil {
				h.log.Error("update annotation from koreader sync", "key", key, "error", err)
				writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
				return
			}
			continue
		}

		// Brand new highlight created on KOReader.
		createdAtUnix := now.Unix()
		if parsedTS, ok := FromKODatetime(dt); ok {
			createdAtUnix = parsedTS
		}

		var (
			spine      int
			startOff   *int64
			endOff     *int64
			para       *int
			unanchored = true
		)
		if dom != nil {
			if offsets := epub.XPointersToOffsets(dom, pos0, pos1, text); offsets != nil {
				spine = offsets.Spine
				so := int64(offsets.Start)
				eo := int64(offsets.End)
				startOff = &so
				endOff = &eo
				if offsets.Para != nil {
					p := *offsets.Para
					para = &p
				}
				if chapter == "" && offsets.Chapter != "" {
					chapter = TruncateUTF8(offsets.Chapter, ChapterMax)
				}
				if text == "" && offsets.Text != "" {
					text = offsets.Text
				}
				unanchored = false
			}
		}
		if unanchored {
			if parsed := epub.ParseXPointer(pos0); parsed != nil {
				spine = parsed.Spine
				if dom != nil && chapter == "" {
					chapter = TruncateUTF8(dom.ChapterTitle(parsed.Spine), ChapterMax)
				}
			}
		}

		var dtUpdatedPtr *string
		if dtUpdated != "" {
			u := dtUpdated
			dtUpdatedPtr = &u
		}
		var pageNoPtr *int
		if ann.PageNo != nil && *ann.PageNo > 0 {
			p := *ann.PageNo
			pageNoPtr = &p
		}

		insQ, insArgs, err := bqb.New(
			`INSERT INTO annotations (
				user_id, book_id, document_hash, clipping_id, revision, version, deleted,
				spine, para, chapter, text, created_at_unix, start_offset, end_offset,
				ko_key, ko_datetime, ko_datetime_updated, pos0, pos1, drawer, color, note,
				pageno, unanchored
			 ) VALUES (
				?, ?, ?, ?, nextval('sync_revision_seq'), 1, FALSE,
				?, ?, ?, ?, ?, ?, ?,
				?, ?, ?, ?, ?, ?, ?, ?,
				?, ?
			 )
			 ON CONFLICT (user_id, document_hash, clipping_id) DO UPDATE SET
				book_id = COALESCE(annotations.book_id, EXCLUDED.book_id),
				spine = EXCLUDED.spine,
				para = EXCLUDED.para,
				chapter = EXCLUDED.chapter,
				text = EXCLUDED.text,
				start_offset = EXCLUDED.start_offset,
				end_offset = EXCLUDED.end_offset,
				ko_key = EXCLUDED.ko_key,
				ko_datetime = EXCLUDED.ko_datetime,
				ko_datetime_updated = EXCLUDED.ko_datetime_updated,
				pos0 = EXCLUDED.pos0,
				pos1 = EXCLUDED.pos1,
				drawer = EXCLUDED.drawer,
				color = EXCLUDED.color,
				note = EXCLUDED.note,
				pageno = EXCLUDED.pageno,
				unanchored = EXCLUDED.unanchored,
				version = annotations.version + 1,
				revision = nextval('sync_revision_seq'),
				updated_at = NOW()
			 WHERE annotations.deleted = FALSE`,
			user.ID, db.NullUUID(bookIDPtr), docLower, clipID,
			spine, para, chapter, text, createdAtUnix, startOff, endOff,
			key, dt, dtUpdatedPtr, pos0, pos1, drawer, color, note,
			pageNoPtr, unanchored,
		).ToPgsql()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
			return
		}
		if _, err := tx.Exec(ctx, insQ, insArgs...); err != nil {
			h.log.Error("insert annotation from koreader sync", "key", key, "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
			return
		}
	}

	// 2. Detect annotation deletions from known_annotation_keys.
	for _, knownKey := range req.KnownAnnotationKeys {
		knownKey = strings.TrimSpace(knownKey)
		if knownKey == "" {
			continue
		}
		if _, stillPresent := incomingAnnKeys[knownKey]; stillPresent {
			continue
		}
		existing := annByKey[knownKey]
		if existing == nil || existing.Deleted {
			continue
		}
		delQ, delArgs, err := bqb.New(
			`UPDATE annotations
			 SET deleted = TRUE, text = '', chapter = '', note = '',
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
		if _, err := tx.Exec(ctx, delQ, delArgs...); err != nil {
			h.log.Error("soft-delete annotation from koreader sync", "key", knownKey, "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
			return
		}
	}

	// 3. Load existing bookmarks & merge incoming KOReader dogears.
	existingBms, err := loadBookmarksTx(ctx, tx, user.ID, bookIDPtr, docLower)
	if err != nil {
		h.log.Error("load bookmarks for koreader sync", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}

	bmByKey := make(map[string]*model.Bookmark, len(existingBms))
	bmByID := make(map[string]*model.Bookmark, len(existingBms))
	usedBmDT := make(map[string]struct{}, len(existingBms))
	for i := range existingBms {
		b := &existingBms[i]
		if b.KOKey != nil && *b.KOKey != "" {
			bmByKey[*b.KOKey] = b
		}
		if b.KODatetime != nil && *b.KODatetime != "" {
			usedBmDT[*b.KODatetime] = struct{}{}
			if b.XPath != "" {
				fk := KOKey(*b.KODatetime, b.XPath)
				if _, exists := bmByKey[fk]; !exists {
					bmByKey[fk] = b
				}
			}
		}
		bmByID[b.BookmarkID] = b
	}

	incomingBmKeys := make(map[string]struct{}, len(req.Bookmarks))
	matchedBmIDs := make(map[uuid.UUID]struct{}, len(req.Bookmarks))
	for _, bm := range req.Bookmarks {
		pos := strings.TrimSpace(bm.Pos)
		if pos == "" || len(pos) > BookmarkXPathMax {
			continue
		}
		dt := strings.TrimSpace(bm.Datetime)
		if dt == "" {
			dt = allocateUniqueKODatetime(now.Unix(), usedBmDT)
		} else {
			usedBmDT[dt] = struct{}{}
		}
		key := strings.TrimSpace(bm.Key)
		if key == "" {
			key = KOKey(dt, pos)
		}
		fallbackKey := KOKey(dt, pos)
		incomingBmKeys[key] = struct{}{}
		incomingBmKeys[fallbackKey] = struct{}{}

		bmID := BookmarkIDFor(pos)
		existing := bmByKey[key]
		if existing == nil {
			existing = bmByKey[fallbackKey]
		}
		if existing == nil {
			existing = bmByID[bmID]
		}

		var dtUpdated *string
		if bm.DatetimeUpdated != nil {
			value := strings.TrimSpace(*bm.DatetimeUpdated)
			if _, ok := FromKODatetime(value); ok {
				dtUpdated = &value
			}
		}
		if existing != nil {
			if existing.Deleted {
				continue
			}
			// Protect every key alias of the matched row, even if we reject the edit.
			matchedBmIDs[existing.ID] = struct{}{}
			// Only a newer edit can replace a timestamped note. The response
			// includes the stored bookmark even when we skip this write.
			if stored := existing.KODatetimeUpdated; stored != nil && (dtUpdated == nil || *dtUpdated <= *stored) {
				continue
			}
		}

		title := strings.TrimSpace(bm.Note)
		if title == "" {
			title = strings.TrimSpace(bm.Chapter)
		}
		if title == "" {
			title = "Bookmark"
		}
		title = TruncateUTF8(title, BookmarkTitleMax)
		name := ""
		if title != "Bookmark" {
			name = TruncateUTF8(title, BookmarkNameMax)
		}
		summary := TruncateUTF8(strings.Join(strings.Fields(title), " "), BookmarkSummaryMax)
		pp := 0
		if bm.PageNo != nil && *bm.PageNo > 0 {
			pp = *bm.PageNo
		}

		if existing != nil {
			unchanged := existing.Title == title && existing.XPath == pos && (pp == 0 || existing.PP == pp)
			if dtUpdated == nil && unchanged {
				continue
			}
			effPP := existing.PP
			if pp > 0 {
				effPP = pp
			}
			updQ, updArgs, err := bqb.New(
				`UPDATE bookmarks
				 SET book_id = COALESCE(book_id, ?),
				     xpath = ?, title = ?, name = ?, summary = ?, pp = ?,
				     ko_key = COALESCE(NULLIF(ko_key, ''), ?), ko_datetime = COALESCE(NULLIF(ko_datetime, ''), ?),
				     ko_datetime_updated = ?,
				     revision = nextval('sync_revision_seq'),
				     updated_at = NOW()
				 WHERE id = ?`,
				db.NullUUID(bookIDPtr),
				pos, title, name, summary, effPP,
				key, dt, dtUpdated,
				existing.ID,
			).ToPgsql()
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
				return
			}
			if _, err := tx.Exec(ctx, updQ, updArgs...); err != nil {
				h.log.Error("update bookmark from koreader sync", "key", key, "error", err)
				writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
				return
			}
			existing.KODatetimeUpdated = dtUpdated // Later entries may match the same row.
			continue
		}

		// Brand new bookmark created on KOReader.
		si := 0
		pct := 0.0
		if dom != nil {
			if canon := epub.ResolveXPointerPosition(dom, pos); canon != nil {
				si = canon.Spine
				pct = ClampPercentage(canon.TruePercentage)
			} else if parsed := epub.ParseXPointer(pos); parsed != nil {
				si = parsed.Spine
				if len(dom.Spine) > 0 {
					pct = math.Min(1, float64(parsed.Spine)/float64(len(dom.Spine)))
				}
			}
		} else if parsed := epub.ParseXPointer(pos); parsed != nil {
			si = parsed.Spine
		}

		insQ, insArgs, err := bqb.New(
			`INSERT INTO bookmarks (
				user_id, book_id, document_hash, bookmark_id, revision, deleted,
				xpath, percentage, summary, si, pc, pp, name, title, ko_key, ko_datetime, ko_datetime_updated
			 ) VALUES (
				?, ?, ?, ?, nextval('sync_revision_seq'), FALSE,
				?, ?, ?, ?, 0, ?, ?, ?, ?, ?, ?
			 )
			 ON CONFLICT (user_id, document_hash, bookmark_id) DO UPDATE SET
				book_id = COALESCE(bookmarks.book_id, EXCLUDED.book_id),
				xpath = EXCLUDED.xpath,
				percentage = EXCLUDED.percentage,
				summary = EXCLUDED.summary,
				si = EXCLUDED.si,
				pp = EXCLUDED.pp,
				name = EXCLUDED.name,
				title = EXCLUDED.title,
				ko_datetime_updated = EXCLUDED.ko_datetime_updated,
				revision = nextval('sync_revision_seq'),
				updated_at = NOW()
			 WHERE NOT bookmarks.deleted
			   AND (bookmarks.ko_datetime_updated IS NULL OR EXCLUDED.ko_datetime_updated > bookmarks.ko_datetime_updated)`,
			user.ID, db.NullUUID(bookIDPtr), docLower, bmID,
			pos, pct, summary, si, pp, name, title, key, dt, dtUpdated,
		).ToPgsql()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
			return
		}
		if _, err := tx.Exec(ctx, insQ, insArgs...); err != nil {
			h.log.Error("insert bookmark from koreader sync", "key", key, "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
			return
		}
	}

	// 4. Detect bookmark deletions from known_bookmark_keys.
	for _, knownKey := range req.KnownBookmarkKeys {
		knownKey = strings.TrimSpace(knownKey)
		if knownKey == "" {
			continue
		}
		if _, stillPresent := incomingBmKeys[knownKey]; stillPresent {
			continue
		}
		existing := bmByKey[knownKey]
		if existing == nil || existing.Deleted {
			continue
		}
		if _, matched := matchedBmIDs[existing.ID]; matched {
			continue
		}
		delQ, delArgs, err := bqb.New(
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
		if _, err := tx.Exec(ctx, delQ, delArgs...); err != nil {
			h.log.Error("soft-delete bookmark from koreader sync", "key", knownKey, "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
			return
		}
	}

	// 5. Re-load merged state to build the response payload for KOReader.
	finalAnns, err := loadAnnotationsTx(ctx, tx, user.ID, bookIDPtr, docLower)
	if err != nil {
		h.log.Error("reload annotations for koreader sync response", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}
	finalBms, err := loadBookmarksTx(ctx, tx, user.ID, bookIDPtr, docLower)
	if err != nil {
		h.log.Error("reload bookmarks for koreader sync response", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}

	annUpserts := make([]koSyncAnnotation, 0)
	annDeletes := make([]string, 0)
	annDelSeen := make(map[string]struct{})

	for i := range finalAnns {
		a := &finalAnns[i]
		if a.Deleted {
			if a.KOKey != nil && *a.KOKey != "" {
				if _, seen := annDelSeen[*a.KOKey]; !seen {
					annDelSeen[*a.KOKey] = struct{}{}
					annDeletes = append(annDeletes, *a.KOKey)
				}
			}
			continue
		}
		if a.Pos0 == "" || a.Pos1 == "" {
			// Cannot materialize on KOReader without a valid XPointer range.
			continue
		}
		dt := ""
		if a.KODatetime != nil {
			dt = *a.KODatetime
		}
		key := ""
		if a.KOKey != nil {
			key = *a.KOKey
		}
		if dt == "" || key == "" {
			if dt == "" {
				dt = allocateUniqueKODatetime(a.CreatedAtUnix, usedAnnDT)
			}
			key = KOKey(dt, a.Pos0)
			if fixQ, fixArgs, qErr := bqb.New(
				`UPDATE annotations SET ko_datetime = ?, ko_key = ? WHERE id = ?`,
				dt, key, a.ID,
			).ToPgsql(); qErr == nil {
				_, _ = tx.Exec(ctx, fixQ, fixArgs...)
			}
		}

		dtUpd := ""
		if a.KODatetimeUpdated != nil {
			dtUpd = *a.KODatetimeUpdated
		}
		annUpserts = append(annUpserts, koSyncAnnotation{
			Key:             key,
			Datetime:        dt,
			DatetimeUpdated: dtUpd,
			Pos0:            a.Pos0,
			Pos1:            a.Pos1,
			Text:            a.Text,
			Note:            a.Note,
			Color:           a.Color,
			Drawer:          a.Drawer,
			Chapter:         a.Chapter,
			PageNo:          a.PageNo,
		})
	}

	bmUpserts := make([]koSyncBookmark, 0)
	bmDeletes := make([]string, 0)
	bmDelSeen := make(map[string]struct{})

	for i := range finalBms {
		b := &finalBms[i]
		if b.Deleted {
			if b.KOKey != nil && *b.KOKey != "" {
				if _, seen := bmDelSeen[*b.KOKey]; !seen {
					bmDelSeen[*b.KOKey] = struct{}{}
					bmDeletes = append(bmDeletes, *b.KOKey)
				}
			}
			continue
		}
		if b.XPath == "" {
			continue
		}
		dt := ""
		if b.KODatetime != nil {
			dt = *b.KODatetime
		}
		key := ""
		if b.KOKey != nil {
			key = *b.KOKey
		}
		if dt == "" || key == "" {
			if dt == "" {
				dt = allocateUniqueKODatetime(now.Unix(), usedBmDT)
			}
			key = KOKey(dt, b.XPath)
			if fixQ, fixArgs, qErr := bqb.New(
				`UPDATE bookmarks SET ko_datetime = ?, ko_key = ? WHERE id = ?`,
				dt, key, b.ID,
			).ToPgsql(); qErr == nil {
				_, _ = tx.Exec(ctx, fixQ, fixArgs...)
			}
		}

		note := strings.TrimSpace(b.Title)
		if note == "Bookmark" {
			note = ""
		}
		var pageNo *int
		if b.PP > 0 {
			p := b.PP
			pageNo = &p
		}
		bmUpserts = append(bmUpserts, koSyncBookmark{
			Key:             key,
			Datetime:        dt,
			DatetimeUpdated: b.KODatetimeUpdated,
			Pos:             b.XPath,
			Note:            note,
			PageNo:          pageNo,
		})
	}

	// Track per-device acks when book is matched and device_id is supplied.
	deviceID := strings.TrimSpace(req.DeviceID)
	if matched && deviceID != "" {
		for _, a := range finalAnns {
			ackQ, ackArgs, qErr := bqb.New(
				`INSERT INTO koreader_exchange_acks (user_id, device_id, book_id, kind, item_id, synced_version, deleted_ack, updated_at)
				 VALUES (?, ?, ?, 'annotation', ?, ?, ?, NOW())
				 ON CONFLICT (user_id, device_id, book_id, kind, item_id) DO UPDATE SET
				     synced_version = EXCLUDED.synced_version,
				     deleted_ack = EXCLUDED.deleted_ack,
				     updated_at = NOW()`,
				user.ID, deviceID, bookID, a.ID, a.Version, a.Deleted,
			).ToPgsql()
			if qErr == nil {
				_, _ = tx.Exec(ctx, ackQ, ackArgs...)
			}
		}
		for _, b := range finalBms {
			ackQ, ackArgs, qErr := bqb.New(
				`INSERT INTO koreader_exchange_acks (user_id, device_id, book_id, kind, item_id, synced_version, deleted_ack, updated_at)
				 VALUES (?, ?, ?, 'bookmark', ?, 1, ?, NOW())
				 ON CONFLICT (user_id, device_id, book_id, kind, item_id) DO UPDATE SET
				     deleted_ack = EXCLUDED.deleted_ack,
				     updated_at = NOW()`,
				user.ID, deviceID, bookID, b.ID, b.Deleted,
			).ToPgsql()
			if qErr == nil {
				_, _ = tx.Exec(ctx, ackQ, ackArgs...)
			}
		}
	}

	if err := tx.Commit(ctx); err != nil {
		h.log.Error("commit koreader sync tx", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}

	writeJSON(w, http.StatusOK, koSyncResponse{
		Document: doc,
		Matched:  matched,
		Annotations: koSyncAnnotationDelta{
			Upsert: annUpserts,
			Delete: annDeletes,
		},
		Bookmarks: koSyncBookmarkDelta{
			Upsert: bmUpserts,
			Delete: bmDeletes,
		},
	})
}

func loadAnnotationsTx(
	ctx context.Context,
	tx pgx.Tx,
	userID uuid.UUID,
	bookID *uuid.UUID,
	docLower string,
) ([]model.Annotation, error) {
	var q *bqb.Query
	if bookID != nil {
		q = bqb.New(
			`SELECT `+annotationSelectCols+`
			 FROM annotations
			 WHERE user_id = ? AND book_id = ?
			 ORDER BY revision ASC`,
			userID, *bookID,
		)
	} else {
		q = bqb.New(
			`SELECT `+annotationSelectCols+`
			 FROM annotations
			 WHERE user_id = ? AND LOWER(document_hash) = ?
			 ORDER BY revision ASC`,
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

	out := make([]model.Annotation, 0)
	for rows.Next() {
		a, err := scanAnnotation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func loadBookmarksTx(
	ctx context.Context,
	tx pgx.Tx,
	userID uuid.UUID,
	bookID *uuid.UUID,
	docLower string,
) ([]model.Bookmark, error) {
	var q *bqb.Query
	if bookID != nil {
		q = bqb.New(
			`SELECT `+bookmarkSelectCols+`
			 FROM bookmarks
			 WHERE user_id = ? AND book_id = ?
			 ORDER BY revision ASC`,
			userID, *bookID,
		)
	} else {
		q = bqb.New(
			`SELECT `+bookmarkSelectCols+`
			 FROM bookmarks
			 WHERE user_id = ? AND LOWER(document_hash) = ?
			 ORDER BY revision ASC`,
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

	out := make([]model.Bookmark, 0)
	for rows.Next() {
		b, err := scanBookmark(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func koClippingID(key string) string {
	k := strings.TrimSpace(key)
	if len(k) > 32 {
		k = k[:32]
	}
	return "ko-" + k
}

const koSyncBatchMax = 100

type koSyncBatchRequest struct {
	Documents []string `json:"documents"`
}

type koSyncBatchBook struct {
	Matched        bool     `json:"matched"`
	Progress       string   `json:"progress,omitempty"`
	Percentage     *float64 `json:"percentage,omitempty"`
	Device         string   `json:"device,omitempty"`
	DeviceID       string   `json:"device_id,omitempty"`
	Timestamp      int64    `json:"timestamp,omitempty"`
	LatestRevision int64    `json:"latest_revision"`
}

type koSyncBatchResponse struct {
	Books map[string]koSyncBatchBook `json:"books"`
}

type batchProgressRow struct {
	locator   string
	pct       float64
	device    string
	deviceID  string
	updatedAt time.Time
}

func (h *Handler) handleKOReaderSyncBatch(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		writeErrorEnvelope(w, http.StatusUnauthorized, CodeUnauthorized, "Unauthorized")
		return
	}

	var req koSyncBatchRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErrorEnvelope(w, http.StatusForbidden, CodeProtocolError, "Invalid batch sync payload")
		return
	}
	if req.Documents == nil {
		writeErrorEnvelope(w, http.StatusForbidden, CodeProtocolError, "Field 'documents' must be an array")
		return
	}
	if len(req.Documents) > koSyncBatchMax {
		writeErrorEnvelope(w, http.StatusForbidden, CodeProtocolError, "Too many documents (max 100)")
		return
	}

	uniqueDocs := make([]string, 0, len(req.Documents))
	seenDocs := make(map[string]struct{}, len(req.Documents))
	lowerDocs := make([]string, 0, len(req.Documents))
	seenLower := make(map[string]struct{}, len(req.Documents))
	for _, raw := range req.Documents {
		doc := strings.TrimSpace(raw)
		if doc == "" {
			continue
		}
		if _, exists := seenDocs[doc]; !exists {
			seenDocs[doc] = struct{}{}
			uniqueDocs = append(uniqueDocs, doc)
		}
		lower := strings.ToLower(doc)
		if _, exists := seenLower[lower]; !exists {
			seenLower[lower] = struct{}{}
			lowerDocs = append(lowerDocs, lower)
		}
	}

	books := make(map[string]koSyncBatchBook, len(uniqueDocs))
	if len(uniqueDocs) == 0 {
		writeJSON(w, http.StatusOK, koSyncBatchResponse{Books: books})
		return
	}

	ctx := r.Context()

	// 1. Resolve all hashes against book_hashes (case-insensitive).
	hashQ, hashArgs, err := bqb.New(
		`SELECT LOWER(kosync_hash), book_id
		 FROM book_hashes
		 WHERE LOWER(kosync_hash) = ANY(?)`,
		pgtype.FlatArray[string](lowerDocs),
	).ToPgsql()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}
	hashRows, err := h.pool.Query(ctx, hashQ, hashArgs...)
	if err != nil {
		h.log.Error("resolve book hashes for koreader batch sync", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}
	bookByHashLower := make(map[string]uuid.UUID, len(lowerDocs))
	for hashRows.Next() {
		var hLower string
		var bookID uuid.UUID
		if err := hashRows.Scan(&hLower, &bookID); err != nil {
			hashRows.Close()
			h.log.Error("scan book hash for koreader batch sync", "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
			return
		}
		if _, exists := bookByHashLower[hLower]; !exists {
			bookByHashLower[hLower] = bookID
		}
	}
	if err := hashRows.Err(); err != nil {
		hashRows.Close()
		h.log.Error("iterate book hashes for koreader batch sync", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
		return
	}
	hashRows.Close()

	matchedBookIDs := make([]uuid.UUID, 0, len(bookByHashLower))
	seenBookIDs := make(map[uuid.UUID]struct{}, len(bookByHashLower))
	unmatchedLower := make([]string, 0, len(lowerDocs))
	for _, lower := range lowerDocs {
		if bookID, ok := bookByHashLower[lower]; ok {
			if _, exists := seenBookIDs[bookID]; !exists {
				seenBookIDs[bookID] = struct{}{}
				matchedBookIDs = append(matchedBookIDs, bookID)
			}
		} else {
			unmatchedLower = append(unmatchedLower, lower)
		}
	}

	// 2. Load reading_progress and latest annotation/bookmark revision for matched books.
	matchedProg := make(map[uuid.UUID]batchProgressRow, len(matchedBookIDs))
	matchedRev := make(map[uuid.UUID]int64, len(matchedBookIDs))
	if len(matchedBookIDs) > 0 {
		progQ, progArgs, err := bqb.New(
			`SELECT book_id, progress_locator, percentage, device, device_id, updated_at
			 FROM reading_progress
			 WHERE user_id = ? AND book_id = ANY(?)`,
			user.ID, pgtype.FlatArray[uuid.UUID](matchedBookIDs),
		).ToPgsql()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
			return
		}
		progRows, err := h.pool.Query(ctx, progQ, progArgs...)
		if err != nil {
			h.log.Error("query reading progress for koreader batch sync", "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
			return
		}
		for progRows.Next() {
			var bookID uuid.UUID
			var row batchProgressRow
			if err := progRows.Scan(&bookID, &row.locator, &row.pct, &row.device, &row.deviceID, &row.updatedAt); err != nil {
				progRows.Close()
				h.log.Error("scan reading progress for koreader batch sync", "error", err)
				writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
				return
			}
			matchedProg[bookID] = row
		}
		if err := progRows.Err(); err != nil {
			progRows.Close()
			h.log.Error("iterate reading progress for koreader batch sync", "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
			return
		}
		progRows.Close()

		revQ, revArgs, err := bqb.New(
			`SELECT book_id, MAX(rev)
			 FROM (
				SELECT book_id, MAX(revision) AS rev
				FROM annotations
				WHERE user_id = ? AND book_id = ANY(?)
				GROUP BY book_id
				UNION ALL
				SELECT book_id, MAX(revision) AS rev
				FROM bookmarks
				WHERE user_id = ? AND book_id = ANY(?)
				GROUP BY book_id
			 ) revs
			 GROUP BY book_id`,
			user.ID, pgtype.FlatArray[uuid.UUID](matchedBookIDs),
			user.ID, pgtype.FlatArray[uuid.UUID](matchedBookIDs),
		).ToPgsql()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
			return
		}
		revRows, err := h.pool.Query(ctx, revQ, revArgs...)
		if err != nil {
			h.log.Error("query revisions for koreader batch sync", "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
			return
		}
		for revRows.Next() {
			var bookID uuid.UUID
			var rev int64
			if err := revRows.Scan(&bookID, &rev); err != nil {
				revRows.Close()
				h.log.Error("scan revision for koreader batch sync", "error", err)
				writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
				return
			}
			matchedRev[bookID] = rev
		}
		if err := revRows.Err(); err != nil {
			revRows.Close()
			h.log.Error("iterate revisions for koreader batch sync", "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
			return
		}
		revRows.Close()
	}

	// 3. Load unlinked progress and latest revision for unmatched hashes.
	unlinkedProg := make(map[string]batchProgressRow, len(unmatchedLower))
	unlinkedRev := make(map[string]int64, len(unmatchedLower))
	if len(unmatchedLower) > 0 {
		uProgQ, uProgArgs, err := bqb.New(
			`SELECT DISTINCT ON (LOWER(document_hash))
			        LOWER(document_hash), progress_locator, percentage, device, device_id, updated_at
			 FROM unlinked_kosync_progress
			 WHERE user_id = ? AND LOWER(document_hash) = ANY(?)
			 ORDER BY LOWER(document_hash), updated_at DESC`,
			user.ID, pgtype.FlatArray[string](unmatchedLower),
		).ToPgsql()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
			return
		}
		uProgRows, err := h.pool.Query(ctx, uProgQ, uProgArgs...)
		if err != nil {
			h.log.Error("query unlinked progress for koreader batch sync", "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
			return
		}
		for uProgRows.Next() {
			var hLower string
			var row batchProgressRow
			if err := uProgRows.Scan(&hLower, &row.locator, &row.pct, &row.device, &row.deviceID, &row.updatedAt); err != nil {
				uProgRows.Close()
				h.log.Error("scan unlinked progress for koreader batch sync", "error", err)
				writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
				return
			}
			unlinkedProg[hLower] = row
		}
		if err := uProgRows.Err(); err != nil {
			uProgRows.Close()
			h.log.Error("iterate unlinked progress for koreader batch sync", "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
			return
		}
		uProgRows.Close()

		uRevQ, uRevArgs, err := bqb.New(
			`SELECT doc_hash, MAX(rev)
			 FROM (
				SELECT LOWER(document_hash) AS doc_hash, MAX(revision) AS rev
				FROM annotations
				WHERE user_id = ? AND LOWER(document_hash) = ANY(?)
				GROUP BY LOWER(document_hash)
				UNION ALL
				SELECT LOWER(document_hash) AS doc_hash, MAX(revision) AS rev
				FROM bookmarks
				WHERE user_id = ? AND LOWER(document_hash) = ANY(?)
				GROUP BY LOWER(document_hash)
			 ) revs
			 GROUP BY doc_hash`,
			user.ID, pgtype.FlatArray[string](unmatchedLower),
			user.ID, pgtype.FlatArray[string](unmatchedLower),
		).ToPgsql()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
			return
		}
		uRevRows, err := h.pool.Query(ctx, uRevQ, uRevArgs...)
		if err != nil {
			h.log.Error("query unlinked revisions for koreader batch sync", "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
			return
		}
		for uRevRows.Next() {
			var hLower string
			var rev int64
			if err := uRevRows.Scan(&hLower, &rev); err != nil {
				uRevRows.Close()
				h.log.Error("scan unlinked revision for koreader batch sync", "error", err)
				writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
				return
			}
			unlinkedRev[hLower] = rev
		}
		if err := uRevRows.Err(); err != nil {
			uRevRows.Close()
			h.log.Error("iterate unlinked revisions for koreader batch sync", "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "internal error"})
			return
		}
		uRevRows.Close()
	}

	for _, doc := range uniqueDocs {
		lower := strings.ToLower(doc)
		if bookID, ok := bookByHashLower[lower]; ok {
			entry := koSyncBatchBook{
				Matched:        true,
				LatestRevision: matchedRev[bookID],
			}
			if prog, hasProg := matchedProg[bookID]; hasProg {
				pct := prog.pct
				entry.Progress = prog.locator
				entry.Percentage = &pct
				entry.Device = prog.device
				entry.DeviceID = prog.deviceID
				entry.Timestamp = prog.updatedAt.UTC().Unix()
			}
			books[doc] = entry
			continue
		}

		entry := koSyncBatchBook{
			Matched:        false,
			LatestRevision: unlinkedRev[lower],
		}
		if prog, hasProg := unlinkedProg[lower]; hasProg {
			pct := prog.pct
			entry.Progress = prog.locator
			entry.Percentage = &pct
			entry.Device = prog.device
			entry.DeviceID = prog.deviceID
			entry.Timestamp = prog.updatedAt.UTC().Unix()
		}
		books[doc] = entry
	}

	writeJSON(w, http.StatusOK, koSyncBatchResponse{Books: books})
}
