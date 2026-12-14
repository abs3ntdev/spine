package kosync

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDecodeSessionBatchEnvelope(t *testing.T) {
	const item = `{"session_id":"s","document":"0123456789abcdef0123456789abcdef",` +
		`"started_at":1700000000,"ended_at":1700000300,"seconds":300}`
	full := `{"device_id":"cp","items":[` + item + strings.Repeat(","+item, 19)
	batch, err := DecodeSessionBatch([]byte(full + `]}`))
	require.NoError(t, err)
	require.Len(t, batch.Items, 20)
	require.Nil(t, batch.DeviceTime)

	for name, raw := range map[string]string{
		"missing device": `{"items":[` + item + `]}`,
		"blank device":   `{"device_id":" ","items":[` + item + `]}`,
		"invalid device": `{"device_id":"\u0000","items":[` + item + `]}`,
		"missing items":  `{"device_id":"cp"}`,
		"not an array":   `{"device_id":"cp","items":{}}`,
		"empty":          `{"device_id":"cp","items":[]}`,
		"too many":       full + `,` + item + `]}`,
		"trailing JSON":  full + `]} {}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := DecodeSessionBatch([]byte(raw))
			var pe *ProtocolError
			require.ErrorAs(t, err, &pe)
		})
	}

	for _, raw := range []string{`null`, `-1`, `"1700007200"`, `1700007200.5`, `1700007200`} {
		t.Run("device_time="+raw, func(t *testing.T) {
			batch, err := DecodeSessionBatch([]byte(full + `],"device_time":` + raw + `}`))
			require.NoError(t, err)
			if raw == `1700007200` {
				require.Equal(t, int64(1700007200), *batch.DeviceTime)
			} else {
				require.Nil(t, batch.DeviceTime)
			}
		})
	}
}

func TestSessionClockLead(t *testing.T) {
	const now = 1700000000
	for _, tc := range []struct {
		name                 string
		clock, end, wantLead int64
	}{
		{name: "slow", clock: -3600, end: -10},
		{name: "within grace", clock: 59, end: -10},
		{name: "one minute", clock: 60, end: -10, wantLead: 60},
		{name: "one day", clock: 86400, end: -10, wantLead: 86400},
		{name: "faulty device clock", clock: 86401, end: -10},
		{name: "future even within grace", clock: 30, end: 10, wantLead: 10},
		{name: "end leads", clock: 3600, end: 7200, wantLead: 7200},
		{name: "clock leads", clock: 7200, end: 3600, wantLead: 7200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := now + tc.clock
			require.Equal(t, tc.wantLead, sessionClockLead(now+tc.end, &clock, now))
		})
	}
}

func TestShiftedCheckpointWithIdleTime(t *testing.T) {
	first := IncomingSession{StartedAt: 900, EndedAt: 950, Seconds: 40}
	// A larger checkpoint spans five minutes but only 120 seconds were active.
	// Fit that reading, not the idle time, by backing up another 20 seconds.
	checkpoint := IncomingSession{StartedAt: 700, EndedAt: 1000, Seconds: 120}
	stored := first.grow(checkpoint, 1000)
	require.Equal(t, IncomingSession{StartedAt: 880, EndedAt: 1000, Seconds: 120}, stored)
	require.Equal(t, stored, stored.grow(checkpoint, 1100), "retry must not follow the server clock")
}
