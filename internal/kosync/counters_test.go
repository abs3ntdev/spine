package kosync

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCounterValidation(t *testing.T) {
	type obj = map[string]any
	const id = "0123456789abcdef0123456789abcdef"
	global := counterRoute{requireIDs: true}
	books := counterRoute{books: true, requireIDs: true}
	day := obj{"date": "2024-02-29", "seconds": U32Max, "counter_id": id}
	days := make([]obj, 21)
	items := make([]obj, 21)
	for i := range days {
		days[i] = day
		items[i] = obj{"document": "doc", "counter_id": id, "seconds": 5}
	}
	check := func(route counterRoute, payload obj, valid bool) {
		t.Helper()
		body, err := json.Marshal(payload)
		require.NoError(t, err)
		_, err = route.decode(body)
		if valid {
			require.NoError(t, err)
		} else {
			require.Error(t, err, "%s", body)
		}
	}
	for _, change := range []obj{
		{"device_id": " "}, {"device_id": strings.Repeat("x", 129)}, {"device": "\x00"},
		{"counter_id": strings.ToUpper(id)}, {"counter_id": id[:31]}, {"counter_id": nil},
		{"v": 6}, {"seconds": -1}, {"pages": U32Max + 1}, {"sessions": 1.5}, {"completed": false},
		{"tod": []int{1, 2, 3}}, {"dow": []int{0, 1, 2, 3, 4, 5, -1}},
		{"anchor_day": 123, "history_b64": "AQ=="}, {"history_b64": "!!"},
		{"daily": days}, {"daily": []obj{{"date": "2025-02-29", "seconds": 1, "counter_id": id}}},
		{"daily": []obj{{"date": "2024-02-29", "seconds": 1}}},
	} {
		payload := obj{"device_id": "a", "counter_id": id, "seconds": 1}
		for k, v := range change {
			payload[k] = v
		}
		check(global, payload, false)
	}
	check(global, obj{"device_id": "a", "counter_id": id}, false)
	check(global, obj{"device_id": "a", "counter_id": id, "seconds": 1, "daily": days[:20]}, true)
	check(counterRoute{}, obj{"device_id": "a", "counter_id": "", "seconds": 1}, false)
	check(books, obj{"device_id": "a", "items": items[:20]}, true)
	check(books, obj{"device_id": "a", "items": items}, false)
	check(books, obj{"device_id": "a", "items": items[:0]}, false)
	for _, invalid := range []obj{
		{"document": "doc", "seconds": 1},
		{"document": "../bad", "counter_id": id, "seconds": 1},
		{"document": "doc", "counter_id": id, "completed": 1},
		{"document": "doc", "counter_id": id, "seconds": 1, "daily": days},
	} {
		check(books, obj{"device_id": "a", "items": []obj{items[0], invalid}}, false)
	}
}

func TestCounterHistoryWindow(t *testing.T) {
	// A nine-day shift crosses both a byte boundary and the 730-day cutoff.
	older, newer := make([]byte, 92), make([]byte, 92)
	older[0], older[90] = 0x81, 3
	newer[0], newer[91] = 1, 0xfc
	want := make([]byte, 92)
	want[0], want[1], want[2], want[91] = 1, 2, 1, 2
	for _, reverse := range []bool{false, true} {
		a := counterStats{AnchorDay: 1000, History: append([]byte{}, older...)}
		b := counterStats{AnchorDay: 1009, History: append([]byte{}, newer...)}
		if reverse {
			a, b = b, a
		}
		a.mergeHistory(b)
		require.Equal(t, int64(1009), a.AnchorDay)
		require.Equal(t, want, a.History)
	}
}
