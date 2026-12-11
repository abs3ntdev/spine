package kosync

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestDecodeSessionBatchDeviceTime(t *testing.T) {
	baseItem := `"items":[{"session_id":"sess-1","document":"0123456789abcdef0123456789abcdef","started_at":1700000000,"ended_at":1700000300,"seconds":300}]`

	t.Run("omitted device_time", func(t *testing.T) {
		batch, err := DecodeSessionBatch([]byte(`{"device_id":"cp-1",` + baseItem + `}`))
		require.NoError(t, err)
		require.Nil(t, batch.DeviceTime)
	})

	t.Run("valid device_time", func(t *testing.T) {
		batch, err := DecodeSessionBatch([]byte(`{"device_id":"cp-1","device_time":1700007200,` + baseItem + `}`))
		require.NoError(t, err)
		require.NotNil(t, batch.DeviceTime)
		require.Equal(t, int64(1700007200), *batch.DeviceTime)
	})

	t.Run("null device_time", func(t *testing.T) {
		batch, err := DecodeSessionBatch([]byte(`{"device_id":"cp-1","device_time":null,` + baseItem + `}`))
		require.NoError(t, err)
		require.Nil(t, batch.DeviceTime)
	})

	invalidCases := []struct {
		name string
		raw  string
	}{
		{name: "negative", raw: `{"device_time":-1,` + baseItem + `}`},
		{name: "string", raw: `{"device_time":"1700000000",` + baseItem + `}`},
		{name: "float", raw: `{"device_time":1700000000.5,` + baseItem + `}`},
	}

	for _, tc := range invalidCases {
		t.Run("invalid device_time "+tc.name, func(t *testing.T) {
			_, err := DecodeSessionBatch([]byte(tc.raw))
			var pe *ProtocolError
			require.ErrorAs(t, err, &pe)
			require.Equal(t, "Invalid device_time", pe.Message)
		})
	}
}

func TestAdjustSessionClockDrift(t *testing.T) {
	serverNow := time.Unix(1700000000, 0).UTC()
	ptr := func(v int64) *int64 { return &v }

	cases := []struct {
		name       string
		startedAt  int64
		endedAt    int64
		deviceTime *int64
		wantStart  int64
		wantEnd    int64
	}{
		{
			name:       "nil deviceTime leaves timestamps unchanged",
			startedAt:  1700006600,
			endedAt:    1700006900,
			deviceTime: nil,
			wantStart:  1700006600,
			wantEnd:    1700006900,
		},
		{
			name:       "zero deviceTime leaves timestamps unchanged",
			startedAt:  1700006600,
			endedAt:    1700006900,
			deviceTime: ptr(0),
			wantStart:  1700006600,
			wantEnd:    1700006900,
		},
		{
			name:       "within 60s grace leaves timestamps unchanged",
			startedAt:  1699999745,
			endedAt:    1700000045,
			deviceTime: ptr(serverNow.Unix() + 45),
			wantStart:  1699999745,
			wantEnd:    1700000045,
		},
		{
			name:       "exact 60s grace boundary leaves timestamps unchanged",
			startedAt:  1699999760,
			endedAt:    1700000060,
			deviceTime: ptr(serverNow.Unix() + SessionClockDriftGraceSeconds),
			wantStart:  1699999760,
			wantEnd:    1700000060,
		},
		{
			name:       "fast clock shifts timestamps back preserving exact duration",
			startedAt:  serverNow.Unix() + 6600,
			endedAt:    serverNow.Unix() + 6900,
			deviceTime: ptr(serverNow.Unix() + 7200),
			wantStart:  serverNow.Unix() - 600,
			wantEnd:    serverNow.Unix() - 300,
		},
		{
			name:       "slow clock leaves timestamps unchanged",
			startedAt:  serverNow.Unix() - 4200,
			endedAt:    serverNow.Unix() - 3900,
			deviceTime: ptr(serverNow.Unix() - 3600),
			wantStart:  serverNow.Unix() - 4200,
			wantEnd:    serverNow.Unix() - 3900,
		},
		{
			name:       "underflow guard leaves timestamps unchanged when startedAt < drift",
			startedAt:  1000,
			endedAt:    1300,
			deviceTime: ptr(serverNow.Unix() + 7200),
			wantStart:  1000,
			wantEnd:    1300,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotStart, gotEnd := AdjustSessionClockDrift(tc.startedAt, tc.endedAt, tc.deviceTime, serverNow)
			require.Equal(t, tc.wantStart, gotStart)
			require.Equal(t, tc.wantEnd, gotEnd)
			require.Equal(t, tc.endedAt-tc.startedAt, gotEnd-gotStart)
		})
	}
}
