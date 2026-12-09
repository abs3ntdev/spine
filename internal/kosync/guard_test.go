package kosync

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/abs3ntdev/spine/internal/model"
)

func TestComputeStatus(t *testing.T) {
	tests := []struct {
		name string
		pct  float64
		want string
	}{
		{name: "zero", pct: 0, want: model.ProgressStatusUnread},
		{name: "negative clamped", pct: -0.2, want: model.ProgressStatusUnread},
		{name: "nan clamped", pct: math.NaN(), want: model.ProgressStatusUnread},
		{name: "at 1 percent boundary", pct: 0.01, want: model.ProgressStatusUnread},
		{name: "just above 1 percent", pct: 0.011, want: model.ProgressStatusReading},
		{name: "midway", pct: 0.50, want: model.ProgressStatusReading},
		{name: "just below 95 percent", pct: 0.949, want: model.ProgressStatusReading},
		{name: "at 95 percent boundary", pct: 0.95, want: model.ProgressStatusFinished},
		{name: "complete", pct: 1.0, want: model.ProgressStatusFinished},
		{name: "over 100 percent clamped", pct: 1.5, want: model.ProgressStatusFinished},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, ComputeStatus(tc.pct))
		})
	}
}

func TestEvaluateProgressUpdate_ZeroRegressionGuard(t *testing.T) {
	t0 := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	t1 := time.Date(2026, 5, 1, 12, 30, 0, 0, time.UTC)
	started := t0

	t.Run("blocks accidental 0% regression when existing > 5% and incoming < 1%", func(t *testing.T) {
		existing := &ExistingProgress{
			Percentage: 0.42,
			Status:     model.ProgressStatusReading,
			StartedAt:  &started,
			UpdatedAt:  t0,
		}
		dec := EvaluateProgressUpdate(existing, 0.0, t1)
		require.False(t, dec.Accepted)
		require.Equal(t, RejectReasonZeroRegression, dec.RejectReason)
		require.InDelta(t, 0.42, dec.Percentage, 1e-9)
		require.Equal(t, model.ProgressStatusReading, dec.Status)
		require.Equal(t, t0, dec.Timestamp)
	})

	t.Run("blocks near-zero 0.5% regression when existing > 5%", func(t *testing.T) {
		existing := &ExistingProgress{
			Percentage: 0.06,
			Status:     model.ProgressStatusReading,
			StartedAt:  &started,
			UpdatedAt:  t0,
		}
		dec := EvaluateProgressUpdate(existing, 0.005, t1)
		require.False(t, dec.Accepted)
		require.Equal(t, RejectReasonZeroRegression, dec.RejectReason)
		require.Equal(t, t0, dec.Timestamp)
	})

	t.Run("allows 0% when existing is at or below 5%", func(t *testing.T) {
		existing := &ExistingProgress{
			Percentage: 0.05,
			Status:     model.ProgressStatusReading,
			StartedAt:  &started,
			UpdatedAt:  t0,
		}
		dec := EvaluateProgressUpdate(existing, 0.0, t1)
		require.True(t, dec.Accepted)
		require.Empty(t, dec.RejectReason)
		require.Equal(t, model.ProgressStatusUnread, dec.Status)
		require.Equal(t, t1, dec.Timestamp)
	})

	t.Run("allows rollback to 1% or higher when existing > 5%", func(t *testing.T) {
		existing := &ExistingProgress{
			Percentage: 0.50,
			Status:     model.ProgressStatusReading,
			StartedAt:  &started,
			UpdatedAt:  t0,
		}
		dec := EvaluateProgressUpdate(existing, 0.01, t1)
		require.True(t, dec.Accepted)
		require.Equal(t, model.ProgressStatusUnread, dec.Status)
		require.Equal(t, t1, dec.Timestamp)
	})
}

func TestEvaluateProgressUpdate_StatusAndTimestamps(t *testing.T) {
	t0 := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
	t1 := time.Date(2026, 6, 2, 9, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 6, 3, 10, 0, 0, 0, time.UTC)

	t.Run("first update unread leaves started_at and finished_at nil", func(t *testing.T) {
		dec := EvaluateProgressUpdate(nil, 0.0, t0)
		require.True(t, dec.Accepted)
		require.Equal(t, model.ProgressStatusUnread, dec.Status)
		require.Nil(t, dec.StartedAt)
		require.Nil(t, dec.FinishedAt)
		require.Equal(t, t0, dec.Timestamp)
	})

	t.Run("transition to reading sets started_at", func(t *testing.T) {
		dec := EvaluateProgressUpdate(nil, 0.15, t0)
		require.True(t, dec.Accepted)
		require.Equal(t, model.ProgressStatusReading, dec.Status)
		require.NotNil(t, dec.StartedAt)
		require.Equal(t, t0, *dec.StartedAt)
		require.Nil(t, dec.FinishedAt)
	})

	t.Run("transition to finished preserves started_at and sets finished_at", func(t *testing.T) {
		existing := &ExistingProgress{
			Percentage: 0.60,
			Status:     model.ProgressStatusReading,
			StartedAt:  &t0,
			UpdatedAt:  t0,
		}
		dec := EvaluateProgressUpdate(existing, 0.96, t1)
		require.True(t, dec.Accepted)
		require.Equal(t, model.ProgressStatusFinished, dec.Status)
		require.NotNil(t, dec.StartedAt)
		require.Equal(t, t0, *dec.StartedAt)
		require.NotNil(t, dec.FinishedAt)
		require.Equal(t, t1, *dec.FinishedAt)
		require.Equal(t, t1, dec.Timestamp)
	})

	t.Run("subsequent finished update preserves original finished_at", func(t *testing.T) {
		existing := &ExistingProgress{
			Percentage: 0.96,
			Status:     model.ProgressStatusFinished,
			StartedAt:  &t0,
			FinishedAt: &t1,
			UpdatedAt:  t1,
		}
		dec := EvaluateProgressUpdate(existing, 1.0, t2)
		require.True(t, dec.Accepted)
		require.Equal(t, model.ProgressStatusFinished, dec.Status)
		require.NotNil(t, dec.FinishedAt)
		require.Equal(t, t1, *dec.FinishedAt)
		require.Equal(t, t2, dec.Timestamp)
	})
}
