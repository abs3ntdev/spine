package kosync

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/abs3ntdev/spine/internal/model"
)

func TestEncodeClipping(t *testing.T) {
	base := model.Annotation{
		ClippingID:      "abc123",
		Revision:        7,
		Deleted:         false,
		Spine:           2,
		StartPage:       1,
		EndPage:         2,
		Pages:           10,
		StartWord:       3,
		EndWord:         4,
		Words:           5,
		Chapter:         "Ch",
		Text:            "quote",
		CreatedAtUnix:   1700000000,
		LayoutSignature: 4294967295,
	}

	t.Run("emits firmware item shape", func(t *testing.T) {
		got := EncodeClipping(base)
		require.Equal(t, map[string]any{
			"id":               "abc123",
			"revision":         int64(7),
			"deleted":          0,
			"spine":            2,
			"start_page":       1,
			"end_page":         2,
			"pages":            10,
			"start_word":       3,
			"end_word":         4,
			"words":            5,
			"chapter":          "Ch",
			"text":             "quote",
			"created_at":       int64(1700000000),
			"layout_signature": int64(4294967295),
		}, got)
	})

	t.Run("includes para and offsets only when present", func(t *testing.T) {
		withOpt := base
		para := 3
		so, eo := int64(5), int64(9)
		withOpt.Para = &para
		withOpt.StartOffset = &so
		withOpt.EndOffset = &eo
		got := EncodeClipping(withOpt)
		require.Equal(t, 3, got["para"])
		require.Equal(t, int64(5), got["start_offset"])
		require.Equal(t, int64(9), got["end_offset"])
	})

	t.Run("emits bare tombstones", func(t *testing.T) {
		del := base
		del.Deleted = true
		require.Equal(t, map[string]any{
			"id":       "abc123",
			"revision": int64(7),
			"deleted":  1,
		}, EncodeClipping(del))
	})
}

func TestDecodeClippingItemAndBatch(t *testing.T) {
	liveJSON := func(overrides map[string]any) any {
		m := map[string]any{
			"id":               "a1",
			"spine":            json.Number("0"),
			"start_page":       json.Number("0"),
			"end_page":         json.Number("0"),
			"pages":            json.Number("1"),
			"start_word":       json.Number("0"),
			"end_word":         json.Number("1"),
			"words":            json.Number("2"),
			"chapter":          "c",
			"text":             "t",
			"created_at":       json.Number("1"),
			"layout_signature": json.Number("9"),
		}
		for k, v := range overrides {
			if v == "__delete__" {
				delete(m, k)
			} else {
				m[k] = v
			}
		}
		return m
	}

	t.Run("round trips live clipping", func(t *testing.T) {
		item, err := DecodeClippingItem(liveJSON(map[string]any{
			"para":         json.Number("4"),
			"start_offset": json.Number("1"),
			"end_offset":   json.Number("3"),
		}))
		require.NoError(t, err)
		require.False(t, item.Deleted)
		require.Equal(t, "a1", item.ID)
		require.NotNil(t, item.Para)
		require.Equal(t, 4, *item.Para)
		require.NotNil(t, item.StartOffset)
		require.Equal(t, int64(1), *item.StartOffset)
		require.NotNil(t, item.EndOffset)
		require.Equal(t, int64(3), *item.EndOffset)
	})

	t.Run("decodes deletions ignoring extra invalid fields", func(t *testing.T) {
		item, err := DecodeClippingItem(map[string]any{
			"id":      strings.Repeat("~", 64),
			"deleted": json.Number("1"),
			"text":    json.Number("5"),
		})
		require.NoError(t, err)
		require.Equal(t, IncomingClipping{ID: strings.Repeat("~", 64), Deleted: true}, item)
	})

	t.Run("truncates chapter on UTF-8 boundary", func(t *testing.T) {
		item, err := DecodeClippingItem(liveJSON(map[string]any{
			"chapter": strings.Repeat("é", 40),
		}))
		require.NoError(t, err)
		require.Equal(t, ChapterMax, len(item.Chapter))
		require.Equal(t, strings.Repeat("é", 32), item.Chapter)
	})

	t.Run("accepts boundary values and applies defaults", func(t *testing.T) {
		raw, err := json.Marshal(map[string]any{
			"id":               "a1",
			"spine":            0xffff,
			"text":             strings.Repeat("é", 2048),
			"para":             0xfffe,
			"layout_signature": uint64(0xffffffff),
			"start_offset":     0,
			"end_offset":       uint64(0xfffffffe),
			"chapter":          nil,
		})
		require.NoError(t, err)
		decoded, err := decodeUseNumber(raw)
		require.NoError(t, err)
		item, err := DecodeClippingItem(decoded)
		require.NoError(t, err)
		require.Equal(t, 0xffff, item.Spine)
		require.Equal(t, 1, item.Pages)
		require.Equal(t, "", item.Chapter)
		require.NotNil(t, item.Para)
		require.Equal(t, 0xfffe, *item.Para)
		require.Equal(t, int64(0xffffffff), item.LayoutSignature)
		require.NotNil(t, item.StartOffset)
		require.Equal(t, int64(0), *item.StartOffset)
		require.NotNil(t, item.EndOffset)
		require.Equal(t, int64(0xfffffffe), *item.EndOffset)
	})

	errorCases := []struct {
		name string
		raw  string
		want string
	}{
		{name: "null item", raw: `null`, want: "Invalid item"},
		{name: "array item", raw: `[]`, want: "Invalid item"},
		{name: "non-string id", raw: `{"id":5,"spine":0,"text":"t"}`, want: "Invalid id"},
		{name: "id with space", raw: `{"id":"has space","spine":0,"text":"t"}`, want: "Invalid id"},
		{name: "id too long", raw: `{"id":"` + strings.Repeat("x", 65) + `","spine":0,"text":"t"}`, want: "Invalid id"},
		{name: "empty text", raw: `{"id":"a1","spine":0,"text":""}`, want: "Invalid text"},
		{name: "text over 4096 ASCII bytes", raw: `{"id":"a1","spine":0,"text":"` + strings.Repeat("x", 4097) + `"}`, want: "Invalid text"},
		{name: "text over 4096 UTF-8 bytes", raw: `{"id":"a1","spine":0,"text":"` + strings.Repeat("é", 2049) + `"}`, want: "Invalid text"},
		{name: "non-string chapter", raw: `{"id":"a1","spine":0,"text":"t","chapter":3}`, want: "Invalid chapter"},
		{name: "non-string note", raw: `{"id":"a1","spine":0,"text":"t","note":false}`, want: "Invalid note"},
		{name: "oversized note", raw: `{"id":"a1","spine":0,"text":"t","note":"` + strings.Repeat("é", 2049) + `"}`, want: "Invalid note"},
		{name: "non-string color", raw: `{"id":"a1","spine":0,"text":"t","color":[]}`, want: "Invalid color"},
		{name: "float spine", raw: `{"id":"a1","spine":1.5,"text":"t"}`, want: "Invalid spine"},
		{name: "missing spine", raw: `{"id":"a1","text":"t"}`, want: "Invalid spine"},
		{name: "spine overflow", raw: `{"id":"a1","spine":70000,"text":"t"}`, want: "Invalid spine"},
		{name: "para at U16Max", raw: `{"id":"a1","spine":0,"text":"t","para":65535}`, want: "Invalid para"},
		{name: "negative order", raw: `{"id":"a1","spine":0,"text":"t","source_order":-1}`, want: "Invalid source_order"},
		{name: "fractional order", raw: `{"id":"a1","spine":0,"text":"t","source_order":1.5}`, want: "Invalid source_order"},
		{name: "order overflow", raw: `{"id":"a1","spine":0,"text":"t","source_order":2147483648}`, want: "Invalid source_order"},
		{name: "created_at overflow", raw: `{"id":"a1","spine":0,"text":"t","created_at":4294967296}`, want: "Invalid created_at"},
		{name: "start_offset at U32Max", raw: `{"id":"a1","spine":0,"text":"t","start_offset":4294967295,"end_offset":1}`, want: "Invalid start_offset"},
		{name: "only start_offset", raw: `{"id":"a1","spine":0,"text":"t","start_offset":3}`, want: "Incomplete offsets"},
		{name: "only end_offset", raw: `{"id":"a1","spine":0,"text":"t","end_offset":3}`, want: "Incomplete offsets"},
		{name: "equal offsets", raw: `{"id":"a1","spine":0,"text":"t","start_offset":3,"end_offset":3}`, want: "Offsets out of order"},
		{name: "reversed offsets", raw: `{"id":"a1","spine":0,"text":"t","start_offset":4,"end_offset":3}`, want: "Offsets out of order"},
		{name: "deleted out of range", raw: `{"id":"a1","spine":0,"text":"t","deleted":2}`, want: "Invalid deleted"},
	}

	for _, tc := range errorCases {
		t.Run("rejects "+tc.name, func(t *testing.T) {
			val, err := decodeUseNumber([]byte(tc.raw))
			require.NoError(t, err)
			_, err = DecodeClippingItem(val)
			var pe *ProtocolError
			require.ErrorAs(t, err, &pe)
			require.Equal(t, tc.want, pe.Message)
		})
	}

	t.Run("bounds batches", func(t *testing.T) {
		fifty := make([]map[string]any, 50)
		for i := range fifty {
			fifty[i] = map[string]any{"id": "a", "deleted": 1}
		}
		raw50, _ := json.Marshal(map[string]any{"items": fifty})
		got, err := DecodeClippingBatch(raw50)
		require.NoError(t, err)
		require.Len(t, got, 50)

		fiftyOne := append(fifty, map[string]any{"id": "a", "deleted": 1})
		raw51, _ := json.Marshal(map[string]any{"items": fiftyOne})
		_, err = DecodeClippingBatch(raw51)
		require.Error(t, err)

		_, err = DecodeClippingBatch([]byte(`{}`))
		require.Error(t, err)
		_, err = DecodeClippingBatch([]byte(`null`))
		require.Error(t, err)
		_, err = DecodeClippingBatch([]byte(`{"items":{}}`))
		require.Error(t, err)
	})
}

func TestParsePageQuery(t *testing.T) {
	q, err := ParsePageQuery("", "")
	require.NoError(t, err)
	require.Equal(t, PageQuery{Cursor: 0, Limit: 50}, q)

	q, err = ParsePageQuery("9007199254740991", "100")
	require.NoError(t, err)
	require.Equal(t, PageQuery{Cursor: MaxSafeInt, Limit: 100}, q)

	for _, bad := range []struct {
		cursor, limit, msg string
	}{
		{"-1", "", "Invalid cursor"},
		{"x", "", "Invalid cursor"},
		{"1.5", "", "Invalid cursor"},
		{"9007199254740992", "", "Invalid cursor"},
		{"", "0", "Invalid limit"},
		{"", "101", "Invalid limit"},
	} {
		_, err := ParsePageQuery(bad.cursor, bad.limit)
		var pe *ProtocolError
		require.ErrorAs(t, err, &pe)
		require.Equal(t, bad.msg, pe.Message)
	}
}

func TestParsePositionAndHints(t *testing.T) {
	t.Run("keeps known fields only", func(t *testing.T) {
		raw := json.RawMessage(`{"pctQ":500000,"spine":1,"page":2,"pages":3,"para":4,"li":1,"anchor":"a","xpath":"/x","junk":true}`)
		pos := ParsePositionBytes(raw)
		require.NotNil(t, pos)
		require.Equal(t, 500000, pos.PctQ)
		require.Equal(t, 1, pos.Spine)
		require.Equal(t, 2, pos.Page)
		require.Equal(t, 3, pos.Pages)
		require.NotNil(t, pos.Para)
		require.Equal(t, 4, *pos.Para)
		require.NotNil(t, pos.Li)
		require.Equal(t, 1, *pos.Li)
		require.Equal(t, "a", pos.Anchor)
		require.Equal(t, "/x", pos.XPath)
	})

	invalidPositions := []string{
		`null`,
		`[]`,
		`{"pctQ":1000001,"spine":1,"page":2,"pages":3}`,
		`{"pctQ":500000,"spine":-1,"page":2,"pages":3}`,
		`{"pctQ":500000,"spine":1,"page":2,"pages":65536}`,
		`{"pctQ":500000,"spine":1,"page":1.5,"pages":3}`,
		`{"pctQ":500000,"spine":1,"page":2,"pages":3,"para":"x"}`,
		`{"pctQ":500000,"spine":1,"page":2,"pages":3,"anchor":"` + strings.Repeat("a", 49) + `"}`,
		`{"pctQ":500000,"spine":1,"page":2,"pages":3,"xpath":"` + strings.Repeat("é", 61) + `"}`,
		`{"pctQ":1}`,
	}
	for _, raw := range invalidPositions {
		require.Nil(t, ParsePositionBytes(json.RawMessage(raw)), "expected nil for %s", raw)
	}

	t.Run("hints from metadata", func(t *testing.T) {
		h := HintFromMetadataBytes(json.RawMessage(`{"title":" T ","authors":"","filename":"x"}`))
		require.NotNil(t, h)
		require.Equal(t, "T", h.Title)
		require.Equal(t, "", h.Authors)

		require.Nil(t, HintFromMetadataBytes(json.RawMessage(`{"filename":"x"}`)))
		require.Nil(t, HintFromMetadataBytes(json.RawMessage(`null`)))
	})

	t.Run("extracts xpath even from partial position", func(t *testing.T) {
		require.Equal(t, "/body/p[2]", ExtractPositionXPath(json.RawMessage(`{"xpath":"/body/p[2]"}`)))
		require.Equal(t, "", ExtractPositionXPath(json.RawMessage(`{"xpath":"`+strings.Repeat("a", 121)+`"}`)))
	})
}

func TestBookmarksAndSessionsAndHelpers(t *testing.T) {
	t.Run("document regex", func(t *testing.T) {
		require.NoError(t, ValidateDocument("0123456789abcdef0123456789abcdef"))
		require.NoError(t, ValidateDocument("book_file-1.epub"))
		require.Error(t, ValidateDocument(""))
		require.Error(t, ValidateDocument("has space"))
		require.Error(t, ValidateDocument(strings.Repeat("a", 65)))
	})

	t.Run("bookmark helpers and batch decoding", func(t *testing.T) {
		xpath := "/body/DocFragment[2]/body/p[1]/text().0"
		id := BookmarkIDFor(xpath)
		require.Len(t, id, 16)
		require.True(t, BookmarkIDRe.MatchString(id))

		dt := KODatetime(1700000000)
		require.Equal(t, "2023-11-14 22:13:20", dt)
		sec, ok := FromKODatetime(dt)
		require.True(t, ok)
		require.Equal(t, int64(1700000000), sec)
		require.Len(t, KOKey(dt, xpath), 32)

		raw, _ := json.Marshal(map[string]any{
			"items": []any{
				map[string]any{
					"id":         id,
					"xpath":      xpath,
					"percentage": 0.25,
					"summary":    "  hello   world  ",
					"si":         1,
					"pc":         10,
					"pp":         3,
					"name":       "My Note",
					"vo":         42,
				},
				map[string]any{
					"id":      "0123456789abcdef",
					"deleted": 1,
				},
			},
		})
		items, err := DecodeBookmarkBatch(raw)
		require.NoError(t, err)
		require.Len(t, items, 2)
		require.False(t, items[0].Deleted)
		require.Equal(t, "hello world", items[0].Summary)
		require.Equal(t, "My Note", BookmarkTitleFor(items[0].Name, items[0].Summary))
		require.True(t, items[1].Deleted)

		for _, badID := range []string{"not-hex", "ko-0123456789abcdef", "ko-" + strings.Repeat("g", 32), strings.Repeat("a", 32)} {
			_, err = DecodeBookmarkBatch([]byte(`{"items":[{"id":"` + badID + `","deleted":1}]}`))
			require.Error(t, err, badID)
		}
	})

	t.Run("session batch decoding", func(t *testing.T) {
		raw := []byte(`{
			"device_id": "crosspoint-01",
			"items": [{
				"session_id": "sess-1",
				"document": "0123456789ABCDEF0123456789abcdef",
				"started_at": 1700000000,
				"ended_at": 1700000600,
				"seconds": 600,
				"utc_offset_minutes": -300
			}]
		}`)
		batch, err := DecodeSessionBatch(raw)
		require.NoError(t, err)
		require.Equal(t, "crosspoint-01", batch.DeviceID)
		require.Len(t, batch.Items, 1)
		require.Equal(t, "0123456789abcdef0123456789abcdef", batch.Items[0].Document)
		require.Equal(t, -300, batch.Items[0].UTCOffsetMinutes)

		// Ended before started
		_, err = DecodeSessionBatch([]byte(`{"items":[{"session_id":"s","document":"0123456789abcdef0123456789abcdef","started_at":200,"ended_at":100,"seconds":10}]}`))
		require.Error(t, err)

		// Over SESSION_BATCH_MAX (20)
		many := make([]map[string]any, 21)
		for i := range many {
			many[i] = map[string]any{
				"session_id": "s",
				"document":   "0123456789abcdef0123456789abcdef",
				"started_at": 100,
				"ended_at":   200,
				"seconds":    100,
			}
		}
		raw21, _ := json.Marshal(map[string]any{"items": many})
		_, err = DecodeSessionBatch(raw21)
		require.Error(t, err)
	})
}
