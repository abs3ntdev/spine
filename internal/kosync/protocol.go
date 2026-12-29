package kosync

import (
	"bytes"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/abs3ntdev/spine/internal/model"
)

// CrossPoint Sync v2 protocol constants.
const (
	SyncVersion        = 2
	TextMaxBytes       = 4096
	ColorMaxBytes      = 64
	BatchMax           = 50
	PageMax            = 100
	DefaultPage        = 50
	ChapterMax         = 64
	PositionXPathMax   = 120
	PositionAnchorMax  = 48
	HintMax            = 512
	BookmarkXPathMax   = 512
	BookmarkNameMax    = 128
	BookmarkSummaryMax = 72
	BookmarkTitleMax   = 500
	BookmarkBatchMax   = 50
	SessionBatchMax    = 20
	NoteMax            = 5000

	U16Max     = 0xffff
	U32Max     = 0xffffffff
	MaxSafeInt = (1 << 53) - 1

	// CrossPoint / KOReader error envelope codes.
	CodeUnauthorized         = 2001
	CodeProtocolError        = 2003
	CodeDocumentError        = 2004
	CodeRegistrationDisabled = 2005
)

var (
	DocumentRe     = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	ClippingIDRe   = regexp.MustCompile(`^[\x21-\x7e]{1,64}$`)
	BookmarkIDRe   = regexp.MustCompile(`^([0-9a-f]{16}|ko-[0-9a-f]{32})$`)
	SessionDocRe   = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)
	koDatetimeRe   = regexp.MustCompile(`^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}$`)
	strictDigitsRe = regexp.MustCompile(`^\d+$`)
)

// ProtocolError represents a CrossPoint Sync v2 validation failure (HTTP 403, code 2003).
type ProtocolError struct {
	Message string
}

func (e *ProtocolError) Error() string {
	return e.Message
}

// DocumentError represents a missing or malformed document identifier (HTTP 403, code 2004).
type DocumentError struct {
	Message string
}

func (e *DocumentError) Error() string {
	return e.Message
}

// ErrorEnvelope is the standard CrossPoint Sync v2 / KOReader JSON error payload.
type ErrorEnvelope struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func writeErrorEnvelope(w http.ResponseWriter, status, code int, message string) {
	writeJSON(w, status, ErrorEnvelope{
		Code:    code,
		Message: message,
	})
}

// ValidateDocument checks that a document identifier matches the CrossPoint v2 grammar.
func ValidateDocument(doc string) error {
	if !DocumentRe.MatchString(doc) {
		return &DocumentError{Message: "Field 'document' not provided."}
	}
	return nil
}

// TruncateUTF8 truncates value so its UTF-8 byte length does not exceed maxBytes without splitting a rune.
func TruncateUTF8(value string, maxBytes int) string {
	if maxBytes <= 0 || len(value) == 0 {
		return ""
	}
	if len(value) <= maxBytes {
		return value
	}
	var b strings.Builder
	b.Grow(maxBytes)
	for _, r := range value {
		n := utf8.RuneLen(r)
		if n < 0 || b.Len()+n > maxBytes {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

// BookmarkIDFor computes CrossPoint's deterministic bookmark ID: first 8 bytes of sha256(xpath) as lowercase hex.
func BookmarkIDFor(xpath string) string {
	sum := sha256.Sum256([]byte(xpath))
	return hex.EncodeToString(sum[:])[:16]
}

// KOKey computes KOReader's annotation/bookmark exchange key: md5(datetime|pos) as lowercase hex.
func KOKey(datetime, pos string) string {
	sum := md5.Sum([]byte(datetime + "|" + pos))
	return hex.EncodeToString(sum[:])
}

// KODatetime formats a unix timestamp as KOReader's UTC datetime string ("YYYY-MM-DD HH:MM:SS").
func KODatetime(unixSec int64) string {
	return time.Unix(unixSec, 0).UTC().Format("2006-01-02 15:04:05")
}

// FromKODatetime parses a KOReader UTC datetime string ("YYYY-MM-DD HH:MM:SS") into unix seconds.
func FromKODatetime(value string) (int64, bool) {
	if !koDatetimeRe.MatchString(value) {
		return 0, false
	}
	t, err := time.Parse("2006-01-02 15:04:05", value)
	if err != nil {
		return 0, false
	}
	return t.UTC().Unix(), true
}

// RichPosition represents CrossPoint's layout-aware reading position payload.
type RichPosition struct {
	PctQ   int    `json:"pctQ"`
	Spine  int    `json:"spine"`
	Page   int    `json:"page"`
	Pages  int    `json:"pages"`
	Para   *int   `json:"para,omitempty"`
	Li     *int   `json:"li,omitempty"`
	Anchor string `json:"anchor,omitempty"`
	XPath  string `json:"xpath,omitempty"`
}

// ParsePosition validates and normalizes a CrossPoint RichPosition, returning nil if any field is invalid.
func ParsePosition(raw any) *RichPosition {
	m, ok := raw.(map[string]any)
	if !ok || m == nil {
		return nil
	}
	pctQ, ok := asStrictUint(m["pctQ"], 1_000_000)
	if !ok {
		return nil
	}
	spine, ok := asStrictUint(m["spine"], U16Max)
	if !ok {
		return nil
	}
	page, ok := asStrictUint(m["page"], U16Max)
	if !ok {
		return nil
	}
	pages, ok := asStrictUint(m["pages"], U16Max)
	if !ok {
		return nil
	}

	pos := &RichPosition{
		PctQ:  int(pctQ),
		Spine: int(spine),
		Page:  int(page),
		Pages: int(pages),
	}

	if v, exists := m["para"]; exists {
		pv, ok := asStrictUint(v, U16Max)
		if !ok {
			return nil
		}
		iv := int(pv)
		pos.Para = &iv
	}
	if v, exists := m["li"]; exists {
		lv, ok := asStrictUint(v, U16Max)
		if !ok {
			return nil
		}
		iv := int(lv)
		pos.Li = &iv
	}
	if v, exists := m["anchor"]; exists {
		s, ok := v.(string)
		if !ok || len(s) > PositionAnchorMax {
			return nil
		}
		pos.Anchor = s
	}
	if v, exists := m["xpath"]; exists {
		s, ok := v.(string)
		if !ok || len(s) > PositionXPathMax {
			return nil
		}
		pos.XPath = s
	}
	return pos
}

// ParsePositionBytes parses a raw JSON value into a validated RichPosition, returning nil if invalid or empty.
func ParsePositionBytes(raw json.RawMessage) *RichPosition {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	val, err := decodeUseNumber(raw)
	if err != nil {
		return nil
	}
	return ParsePosition(val)
}

// ExtractPositionXPath returns position.xpath if raw is a JSON object with a valid string xpath <= PositionXPathMax bytes.
func ExtractPositionXPath(raw json.RawMessage) string {
	if len(bytes.TrimSpace(raw)) == 0 {
		return ""
	}
	var obj struct {
		XPath *string `json:"xpath"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil || obj.XPath == nil {
		return ""
	}
	if len(*obj.XPath) > PositionXPathMax {
		return ""
	}
	return *obj.XPath
}

// DocumentHint holds optional book title/author hints supplied by CrossPoint progress metadata.
type DocumentHint struct {
	Title   string
	Authors string
}

// HintFromMetadata extracts trimmed title and authors hints from a progress metadata object.
func HintFromMetadata(raw any) *DocumentHint {
	m, ok := raw.(map[string]any)
	if !ok || m == nil {
		return nil
	}
	extract := func(v any) string {
		s, ok := v.(string)
		if !ok {
			return ""
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return ""
		}
		return TruncateUTF8(s, HintMax)
	}
	h := &DocumentHint{
		Title:   extract(m["title"]),
		Authors: extract(m["authors"]),
	}
	if h.Title == "" && h.Authors == "" {
		return nil
	}
	return h
}

// HintFromMetadataBytes parses a raw JSON metadata payload into a DocumentHint.
func HintFromMetadataBytes(raw json.RawMessage) *DocumentHint {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	val, err := decodeUseNumber(raw)
	if err != nil {
		return nil
	}
	return HintFromMetadata(val)
}

// PageQuery holds validated cursor pagination parameters for CrossPoint v2 endpoints.
type PageQuery struct {
	Cursor int64
	Limit  int
}

// ParsePageQuery validates cursor and limit query strings according to CrossPoint Sync v2.
func ParsePageQuery(cursorStr, limitStr string) (PageQuery, error) {
	q := PageQuery{
		Cursor: 0,
		Limit:  DefaultPage,
	}
	if cursorStr != "" {
		if !strictDigitsRe.MatchString(cursorStr) {
			return PageQuery{}, &ProtocolError{Message: "Invalid cursor"}
		}
		v, err := strconv.ParseInt(cursorStr, 10, 64)
		if err != nil || v < 0 || v > MaxSafeInt {
			return PageQuery{}, &ProtocolError{Message: "Invalid cursor"}
		}
		q.Cursor = v
	}
	if limitStr != "" {
		if !strictDigitsRe.MatchString(limitStr) {
			return PageQuery{}, &ProtocolError{Message: "Invalid limit"}
		}
		v, err := strconv.Atoi(limitStr)
		if err != nil || v < 1 || v > PageMax {
			return PageQuery{}, &ProtocolError{Message: "Invalid limit"}
		}
		q.Limit = v
	}
	return q, nil
}

// IncomingClipping is a validated clipping or tombstone from PUT /api/v1/clippings/{document}.
type IncomingClipping struct {
	ID              string
	Deleted         bool
	Spine           int
	StartPage       int
	EndPage         int
	Pages           int
	StartWord       int
	EndWord         int
	Words           int
	Para            *int
	SourceOrder     *int
	Chapter         string
	Text            string
	Note            *string
	Color           *string
	CreatedAt       int64
	LayoutSignature int64
	StartOffset     *int64
	EndOffset       *int64
}

// DecodeClippingItem validates a single decoded JSON clipping item.
func DecodeClippingItem(raw any) (IncomingClipping, error) {
	m, ok := raw.(map[string]any)
	if !ok || m == nil {
		return IncomingClipping{}, &ProtocolError{Message: "Invalid item"}
	}

	idVal, ok := m["id"].(string)
	if !ok || !ClippingIDRe.MatchString(idVal) {
		return IncomingClipping{}, &ProtocolError{Message: "Invalid id"}
	}

	deletedVal, err := parseOptionalUintDefault(m, "deleted", 1, 0)
	if err != nil {
		return IncomingClipping{}, err
	}
	if deletedVal == 1 {
		return IncomingClipping{ID: idVal, Deleted: true}, nil
	}

	textVal, ok := m["text"].(string)
	if !ok || len(textVal) == 0 || len(textVal) > TextMaxBytes {
		return IncomingClipping{}, &ProtocolError{Message: "Invalid text"}
	}

	note, err := parseOptionalString(m, "note", TextMaxBytes)
	if err != nil {
		return IncomingClipping{}, err
	}
	color, err := parseOptionalString(m, "color", ColorMaxBytes)
	if err != nil {
		return IncomingClipping{}, err
	}

	chapterVal := ""
	if rawChapter, exists := m["chapter"]; exists && rawChapter != nil {
		s, ok := rawChapter.(string)
		if !ok {
			return IncomingClipping{}, &ProtocolError{Message: "Invalid chapter"}
		}
		chapterVal = TruncateUTF8(s, ChapterMax)
	}

	startOffset, err := parseOptionalUintPtr(m, "start_offset", U32Max-1)
	if err != nil {
		return IncomingClipping{}, err
	}
	endOffset, err := parseOptionalUintPtr(m, "end_offset", U32Max-1)
	if err != nil {
		return IncomingClipping{}, err
	}
	if (startOffset == nil) != (endOffset == nil) {
		return IncomingClipping{}, &ProtocolError{Message: "Incomplete offsets"}
	}
	if startOffset != nil && *endOffset <= *startOffset {
		return IncomingClipping{}, &ProtocolError{Message: "Offsets out of order"}
	}

	spine, err := parseRequiredUint(m, "spine", U16Max)
	if err != nil {
		return IncomingClipping{}, err
	}
	startPage, err := parseOptionalUintDefault(m, "start_page", U16Max, 0)
	if err != nil {
		return IncomingClipping{}, err
	}
	endPage, err := parseOptionalUintDefault(m, "end_page", U16Max, 0)
	if err != nil {
		return IncomingClipping{}, err
	}
	pages, err := parseOptionalUintDefault(m, "pages", U16Max, 1)
	if err != nil {
		return IncomingClipping{}, err
	}
	startWord, err := parseOptionalUintDefault(m, "start_word", U16Max, 0)
	if err != nil {
		return IncomingClipping{}, err
	}
	endWord, err := parseOptionalUintDefault(m, "end_word", U16Max, 0)
	if err != nil {
		return IncomingClipping{}, err
	}
	words, err := parseOptionalUintDefault(m, "words", U16Max, 0)
	if err != nil {
		return IncomingClipping{}, err
	}
	para, err := parseOptionalNonNegativeInt(m, "para", U16Max-1)
	if err != nil {
		return IncomingClipping{}, err
	}
	sourceOrder, err := parseOptionalNonNegativeInt(m, "source_order", math.MaxInt32)
	if err != nil {
		return IncomingClipping{}, err
	}
	createdAt, err := parseOptionalUintDefault(m, "created_at", U32Max, 0)
	if err != nil {
		return IncomingClipping{}, err
	}
	layoutSig, err := parseOptionalUintDefault(m, "layout_signature", U32Max, 0)
	if err != nil {
		return IncomingClipping{}, err
	}

	return IncomingClipping{
		ID:              idVal,
		Deleted:         false,
		Spine:           int(spine),
		StartPage:       int(startPage),
		EndPage:         int(endPage),
		Pages:           int(pages),
		StartWord:       int(startWord),
		EndWord:         int(endWord),
		Words:           int(words),
		Para:            para,
		SourceOrder:     sourceOrder,
		Chapter:         chapterVal,
		Text:            textVal,
		Note:            note,
		Color:           color,
		CreatedAt:       createdAt,
		LayoutSignature: layoutSig,
		StartOffset:     startOffset,
		EndOffset:       endOffset,
	}, nil
}

// DecodeClippingBatch validates a JSON batch body `{ "items": [...] }` for CrossPoint clippings.
func DecodeClippingBatch(raw []byte) ([]IncomingClipping, error) {
	val, err := decodeUseNumber(raw)
	if err != nil {
		return nil, &ProtocolError{Message: "Invalid items"}
	}
	m, ok := val.(map[string]any)
	if !ok || m == nil {
		return nil, &ProtocolError{Message: "Invalid items"}
	}
	arr, ok := m["items"].([]any)
	if !ok || len(arr) > BatchMax {
		return nil, &ProtocolError{Message: "Invalid items"}
	}
	out := make([]IncomingClipping, 0, len(arr))
	for _, elem := range arr {
		item, err := DecodeClippingItem(elem)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

// EncodeClipping formats an annotation row into CrossPoint Sync v2 clipping wire JSON.
func EncodeClipping(a model.Annotation) map[string]any {
	if a.Deleted {
		return map[string]any{
			"id":       a.ClippingID,
			"revision": a.Revision,
			"deleted":  1,
		}
	}
	out := map[string]any{
		"id":               a.ClippingID,
		"revision":         a.Revision,
		"deleted":          0,
		"spine":            a.Spine,
		"start_page":       a.StartPage,
		"end_page":         a.EndPage,
		"pages":            a.Pages,
		"start_word":       a.StartWord,
		"end_word":         a.EndWord,
		"words":            a.Words,
		"chapter":          a.Chapter,
		"text":             a.Text,
		"created_at":       a.CreatedAtUnix,
		"layout_signature": a.LayoutSignature,
	}
	if a.Para != nil {
		out["para"] = *a.Para
	}
	if a.StartOffset != nil && a.EndOffset != nil {
		out["start_offset"] = *a.StartOffset
		out["end_offset"] = *a.EndOffset
	}
	return out
}

// IncomingBookmark is a validated bookmark or tombstone from PUT /api/v1/bookmarks/{document}.
type IncomingBookmark struct {
	ID         string
	Deleted    bool
	XPath      string
	Percentage float64
	Summary    string
	SI         int
	PC         int
	PP         int
	Name       string
	VO         *int64
	nameSet    bool
	voSet      bool
}

// BookmarkTitleFor derives the canonical bookmark title from name and summary.
func BookmarkTitleFor(name, summary string) string {
	title := strings.TrimSpace(name)
	if title == "" {
		title = strings.TrimSpace(summary)
	}
	if title == "" {
		title = "Bookmark"
	}
	return TruncateUTF8(title, BookmarkTitleMax)
}

// DecodeBookmarkItem validates a single decoded JSON bookmark item.
func DecodeBookmarkItem(raw any) (IncomingBookmark, error) {
	m, ok := raw.(map[string]any)
	if !ok || m == nil {
		return IncomingBookmark{}, &ProtocolError{Message: "Invalid item"}
	}
	idVal, ok := m["id"].(string)
	if !ok || !BookmarkIDRe.MatchString(idVal) {
		return IncomingBookmark{}, &ProtocolError{Message: "Invalid id"}
	}
	if rawDel, exists := m["deleted"]; exists && rawDel != nil {
		dv, ok := asStrictUint(rawDel, 1)
		if !ok {
			return IncomingBookmark{}, &ProtocolError{Message: "Invalid deleted"}
		}
		if dv == 1 {
			return IncomingBookmark{ID: idVal, Deleted: true}, nil
		}
	}

	xpathVal, ok := m["xpath"].(string)
	if !ok || len(xpathVal) == 0 || len(xpathVal) > BookmarkXPathMax {
		return IncomingBookmark{}, &ProtocolError{Message: "Invalid xpath"}
	}

	pctVal, ok := asFloat(m["percentage"])
	if !ok || math.IsNaN(pctVal) || math.IsInf(pctVal, 0) || pctVal < 0 || pctVal > 1 {
		return IncomingBookmark{}, &ProtocolError{Message: "Invalid percentage"}
	}

	summaryVal := ""
	if rawSum, exists := m["summary"]; exists && rawSum != nil {
		s, ok := rawSum.(string)
		if !ok {
			return IncomingBookmark{}, &ProtocolError{Message: "Invalid summary"}
		}
		summaryVal = TruncateUTF8(strings.Join(strings.Fields(s), " "), BookmarkSummaryMax)
	}

	si, err := parseOptionalUintDefault(m, "si", U16Max, 0)
	if err != nil {
		return IncomingBookmark{}, err
	}
	pc, err := parseOptionalUintDefault(m, "pc", U16Max, 0)
	if err != nil {
		return IncomingBookmark{}, err
	}
	pp, err := parseOptionalUintDefault(m, "pp", U16Max, 0)
	if err != nil {
		return IncomingBookmark{}, err
	}

	name, err := parseOptionalString(m, "name", BookmarkNameMax)
	if err != nil {
		return IncomingBookmark{}, err
	}

	vo, err := parseOptionalUintPtr(m, "vo", U32Max)
	if err != nil {
		return IncomingBookmark{}, err
	}

	_, voSet := m["vo"]
	item := IncomingBookmark{
		ID:         idVal,
		Deleted:    false,
		XPath:      xpathVal,
		Percentage: pctVal,
		Summary:    summaryVal,
		SI:         int(si),
		PC:         int(pc),
		PP:         int(pp),
		VO:         vo,
		voSet:      voSet,
		nameSet:    name != nil,
	}
	if name != nil {
		item.Name = *name
	}
	return item, nil
}

// Only omission preserves the stored value. The companion sends "" to clear;
// the API also accepts null for unset metadata.
func parseOptionalString(m map[string]any, key string, maxBytes int) (*string, error) {
	raw, exists := m[key]
	if !exists {
		return nil, nil
	}
	if raw == nil {
		return new(string), nil
	}
	s, ok := raw.(string)
	if !ok || len(s) > maxBytes || strings.ContainsRune(s, 0) {
		return nil, &ProtocolError{Message: "Invalid " + key}
	}
	return &s, nil
}

// DecodeBookmarkBatch validates a JSON batch body `{ "items": [...] }` for CrossPoint bookmarks.
func DecodeBookmarkBatch(raw []byte) ([]IncomingBookmark, error) {
	val, err := decodeUseNumber(raw)
	if err != nil {
		return nil, &ProtocolError{Message: "Invalid items"}
	}
	m, ok := val.(map[string]any)
	if !ok || m == nil {
		return nil, &ProtocolError{Message: "Invalid items"}
	}
	arr, ok := m["items"].([]any)
	if !ok || len(arr) > BookmarkBatchMax {
		return nil, &ProtocolError{Message: "Invalid items"}
	}
	out := make([]IncomingBookmark, 0, len(arr))
	for _, elem := range arr {
		item, err := DecodeBookmarkItem(elem)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

// EncodeBookmark formats a bookmark row into CrossPoint Sync v2 bookmark wire JSON.
func EncodeBookmark(b model.Bookmark) map[string]any {
	if b.Deleted {
		return map[string]any{
			"id":       b.BookmarkID,
			"revision": b.Revision,
			"deleted":  1,
		}
	}
	out := map[string]any{
		"id":         b.BookmarkID,
		"revision":   b.Revision,
		"deleted":    0,
		"xpath":      b.XPath,
		"percentage": b.Percentage,
		"summary":    b.Summary,
		"name":       b.Name,
	}
	if !strings.HasPrefix(b.BookmarkID, "ko-") {
		out["si"], out["pc"], out["pp"] = b.SI, b.PC, b.PP
	}
	if b.VO != nil {
		out["vo"] = *b.VO
	}
	return out
}

// IncomingSession retains even an invalid record's ID for outbox acknowledgement.
type IncomingSession struct {
	SessionID        string
	Document         string
	StartedAt        int64
	EndedAt          int64
	Seconds          int
	UTCOffsetMinutes int
	DailyProgress    []DailySessionProgress
	invalid          bool
}

type DailySessionProgress struct {
	Date                  string `json:"date"`
	StartProgressPermille int    `json:"start_progress_permille"`
	EndProgressPermille   int    `json:"end_progress_permille"`
}

var sessionIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// IncomingSessionBatch is a validated batch payload for PUT /api/v1/stats/sessions.
type IncomingSessionBatch struct {
	DeviceID   string
	DeviceTime *int64
	Items      []IncomingSession
}

// DecodeSessionBatch rejects only malformed envelopes, not individual records.
func DecodeSessionBatch(raw []byte) (*IncomingSessionBatch, error) {
	if !json.Valid(raw) {
		return nil, &ProtocolError{Message: "Invalid sessions"}
	}
	val, err := decodeUseNumber(raw)
	m, ok := val.(map[string]any)
	if err != nil || !ok {
		return nil, &ProtocolError{Message: "Invalid sessions"}
	}
	deviceID, _ := m["device_id"].(string)
	invalidDevice := strings.TrimSpace(deviceID) == "" || strings.ContainsRune(deviceID, 0)
	if invalidDevice || len(deviceID) > 128 {
		return nil, &ProtocolError{Message: "Invalid device_id"}
	}

	arr, _ := m["items"].([]any)
	if len(arr) == 0 || len(arr) > SessionBatchMax {
		return nil, &ProtocolError{Message: "Invalid sessions"}
	}

	// An unusable clock reading is no evidence of drift, not a batch error.
	deviceTime, _ := parseOptionalUintPtr(m, "device_time", MaxSafeInt)
	items := make([]IncomingSession, 0, len(arr))
	for _, elem := range arr {
		im, _ := elem.(map[string]any)
		items = append(items, decodeSession(im))
	}

	return &IncomingSessionBatch{
		DeviceID:   deviceID,
		DeviceTime: deviceTime,
		Items:      items,
	}, nil
}

func decodeSession(m map[string]any) IncomingSession {
	id, _ := m["session_id"].(string)
	doc, _ := m["document"].(string)
	invalid := IncomingSession{SessionID: id, invalid: true}
	if !sessionIDRe.MatchString(id) || !SessionDocRe.MatchString(doc) {
		return invalid
	}
	start, ok := asStrictInt(m["started_at"], 1, MaxSafeInt)
	if !ok {
		return invalid
	}
	end, ok := asStrictInt(m["ended_at"], start, start+7*86400)
	if !ok {
		return invalid
	}
	seconds, ok := asStrictInt(m["seconds"], 10, end-start)
	if !ok {
		return invalid
	}
	var offset int64
	if raw := m["utc_offset_minutes"]; raw != nil {
		offset, ok = asStrictInt(raw, -720, 840)
		if !ok {
			return invalid
		}
	}
	return IncomingSession{
		SessionID: id, Document: strings.ToLower(doc), StartedAt: start, EndedAt: end,
		Seconds: int(seconds), UTCOffsetMinutes: int(offset),
		DailyProgress: decodeDailyProgress(m, start+offset*60, end+offset*60),
	}
}

// Use the reader's clock before batch correction. A midnight end belongs to
// the previous day. Malformed optional metadata never invalidates the session.
func decodeDailyProgress(m map[string]any, localStart, localEnd int64) []DailySessionProgress {
	raw := m["daily_progress"]
	if raw == nil && m["start_progress_permille"] == nil {
		return nil
	}
	first := time.Unix(localStart, 0).UTC().Format(time.DateOnly)
	last := time.Unix(localEnd-1, 0).UTC().Format(time.DateOnly)
	if raw == nil && first == last {
		raw = []any{map[string]any{
			"date":                    first,
			"start_progress_permille": m["start_progress_permille"],
			"end_progress_permille":   m["end_progress_permille"],
		}}
	}
	rows, ok := raw.([]any)
	if !ok || len(rows) > 2 {
		return nil
	}
	var previous string
	var days []DailySessionProgress
	for _, row := range rows {
		day, _ := row.(map[string]any)
		date, _ := day["date"].(string)
		if date == previous || !strings.HasPrefix(date, "20") {
			return nil
		}
		if _, err := time.Parse(time.DateOnly, date); err != nil {
			return nil
		}
		previous = date
		start, startOK := asStrictUint(day["start_progress_permille"], 1000)
		end, endOK := asStrictUint(day["end_progress_permille"], 1000)
		if !startOK || !endOK {
			return nil
		}
		if first <= date && date <= last {
			days = append(days, DailySessionProgress{
				Date:                  date,
				StartProgressPermille: int(start),
				EndProgressPermille:   int(end),
			})
		}
	}
	return days
}

// --- JSON number helpers ---

func decodeUseNumber(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

func asStrictInt(v any, minVal, maxVal int64) (int64, bool) {
	switch n := v.(type) {
	case json.Number:
		s := n.String()
		if strings.ContainsAny(s, ".eE") {
			return 0, false
		}
		iv, err := strconv.ParseInt(s, 10, 64)
		if err != nil || iv < minVal || iv > maxVal {
			return 0, false
		}
		return iv, true
	case int:
		iv := int64(n)
		return iv, iv >= minVal && iv <= maxVal
	case int64:
		return n, n >= minVal && n <= maxVal
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) || math.Trunc(n) != n {
			return 0, false
		}
		if n < float64(minVal) || n > float64(maxVal) {
			return 0, false
		}
		return int64(n), true
	default:
		return 0, false
	}
}

func asStrictUint(v any, maxVal int64) (int64, bool) {
	return asStrictInt(v, 0, maxVal)
}

func asFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case json.Number:
		fv, err := n.Float64()
		return fv, err == nil
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	default:
		return 0, false
	}
}

func parseRequiredUint(m map[string]any, key string, maxVal int64) (int64, error) {
	v, exists := m[key]
	if !exists || v == nil {
		return 0, &ProtocolError{Message: "Invalid " + key}
	}
	iv, ok := asStrictUint(v, maxVal)
	if !ok {
		return 0, &ProtocolError{Message: "Invalid " + key}
	}
	return iv, nil
}

func parseOptionalUintDefault(m map[string]any, key string, maxVal, fallback int64) (int64, error) {
	v, exists := m[key]
	if !exists || v == nil {
		return fallback, nil
	}
	iv, ok := asStrictUint(v, maxVal)
	if !ok {
		return 0, &ProtocolError{Message: "Invalid " + key}
	}
	return iv, nil
}

func parseOptionalNonNegativeInt(m map[string]any, key string, maxVal int64) (*int, error) {
	v, err := parseOptionalUintPtr(m, key, maxVal)
	if err != nil || v == nil {
		return nil, err
	}
	return new(int(*v)), nil
}

func parseOptionalUintPtr(m map[string]any, key string, maxVal int64) (*int64, error) {
	v, exists := m[key]
	if !exists || v == nil {
		return nil, nil
	}
	iv, ok := asStrictUint(v, maxVal)
	if !ok {
		return nil, &ProtocolError{Message: "Invalid " + key}
	}
	return &iv, nil
}
