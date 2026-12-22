package kosync

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/abs3ntdev/spine/internal/epub"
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

func TestEvaluateProgressWithCanonical(t *testing.T) {
	t0 := time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)
	t1 := time.Date(2026, 7, 1, 9, 0, 0, 0, time.UTC)

	t.Run("zero regression guard checks true_percentage", func(t *testing.T) {
		truePct := 0.35
		existing := &ExistingProgress{
			Percentage:     0.04,
			TruePercentage: &truePct,
			Status:         model.ProgressStatusReading,
			StartedAt:      &t0,
			UpdatedAt:      t0,
		}
		dec := EvaluateProgressWithCanonical(existing, 0.0, nil, false, t1)
		require.False(t, dec.Accepted)
		require.Equal(t, RejectReasonZeroRegression, dec.RejectReason)
		require.False(t, dec.TriggerHardcover)
	})

	t.Run("anti-ping-pong smooths same-spine CrossPoint update within 150 chars", func(t *testing.T) {
		spine := 3
		charOff := 1000
		truePct := 0.42
		existing := &ExistingProgress{
			Percentage:     0.42,
			TruePercentage: &truePct,
			SpineIndex:     &spine,
			CharOffset:     &charOff,
			Status:         model.ProgressStatusReading,
			StartedAt:      &t0,
			UpdatedAt:      t0,
		}
		incoming := &epub.CanonicalPosition{
			Spine:          3,
			CharOffset:     920,
			TruePercentage: 0.41,
		}
		dec := EvaluateProgressWithCanonical(existing, 0.41, incoming, true, t1)
		require.True(t, dec.Accepted)
		require.True(t, dec.PingPongSmoothed)
		require.False(t, dec.TriggerHardcover)
		require.Equal(t, t0, dec.Timestamp)
	})

	t.Run("does not smooth when delta exceeds 150 chars or without CrossPoint position", func(t *testing.T) {
		spine := 3
		charOff := 1000
		existing := &ExistingProgress{
			Percentage: 0.42,
			SpineIndex: &spine,
			CharOffset: &charOff,
			Status:     model.ProgressStatusReading,
			StartedAt:  &t0,
			UpdatedAt:  t0,
		}
		far := &epub.CanonicalPosition{Spine: 3, CharOffset: 1200, TruePercentage: 0.44}
		decFar := EvaluateProgressWithCanonical(existing, 0.44, far, true, t1)
		require.True(t, decFar.Accepted)
		require.False(t, decFar.PingPongSmoothed)
		require.True(t, decFar.TriggerHardcover)

		near := &epub.CanonicalPosition{Spine: 3, CharOffset: 980, TruePercentage: 0.419}
		decKO := EvaluateProgressWithCanonical(existing, 0.419, near, false, t1)
		require.True(t, decKO.Accepted)
		require.False(t, decKO.PingPongSmoothed)
		require.True(t, decKO.TriggerHardcover)
	})
}

func TestEvaluateProgressWithTimestamp(t *testing.T) {
	t0 := time.Date(2026, 8, 1, 10, 0, 0, 0, time.UTC)
	t1 := time.Date(2026, 8, 1, 11, 0, 0, 0, time.UTC)
	locA := "/body/DocFragment[2]/body/p[1]/text().12"
	locB := "/body/DocFragment[3]/body/p[4]/text().8"

	t.Run("identical locator and percentage short-circuits as no-op", func(t *testing.T) {
		existing := &ExistingProgress{
			Percentage:      0.42,
			ProgressLocator: locA,
			Status:          model.ProgressStatusReading,
			StartedAt:       &t0,
			UpdatedAt:       t0,
		}
		dec := EvaluateProgressWithTimestamp(existing, 0.42, locA, nil, false, t1.Unix(), t1)
		require.True(t, dec.Accepted)
		require.True(t, dec.NoOp)
		require.False(t, dec.TriggerHardcover)
		require.Empty(t, dec.RejectReason)
		require.InDelta(t, 0.42, dec.Percentage, 1e-9)
		require.Equal(t, model.ProgressStatusReading, dec.Status)
		require.Equal(t, t0, dec.Timestamp)
	})

	t.Run("identical locator within NoOpPercentageEpsilon short-circuits as no-op", func(t *testing.T) {
		existing := &ExistingProgress{
			Percentage:      0.42,
			ProgressLocator: locA,
			Status:          model.ProgressStatusReading,
			StartedAt:       &t0,
			UpdatedAt:       t0,
		}
		dec := EvaluateProgressWithTimestamp(existing, 0.42+NoOpPercentageEpsilon/2, locA, nil, false, 0, t1)
		require.True(t, dec.Accepted)
		require.True(t, dec.NoOp)
		require.False(t, dec.TriggerHardcover)
		require.Equal(t, t0, dec.Timestamp)
	})

	t.Run("both empty locators with identical percentage short-circuits as no-op", func(t *testing.T) {
		existing := &ExistingProgress{
			Percentage: 0.42,
			Status:     model.ProgressStatusReading,
			StartedAt:  &t0,
			UpdatedAt:  t0,
		}
		dec := EvaluateProgressWithTimestamp(existing, 0.42, "", nil, false, 0, t1)
		require.True(t, dec.Accepted)
		require.True(t, dec.NoOp)
		require.False(t, dec.TriggerHardcover)
		require.Equal(t, t0, dec.Timestamp)
	})

	t.Run("different locator with same percentage does not no-op", func(t *testing.T) {
		existing := &ExistingProgress{
			Percentage:      0.42,
			ProgressLocator: locA,
			Status:          model.ProgressStatusReading,
			StartedAt:       &t0,
			UpdatedAt:       t0,
		}
		dec := EvaluateProgressWithTimestamp(existing, 0.42, locB, nil, false, t1.Unix(), t1)
		require.True(t, dec.Accepted)
		require.False(t, dec.NoOp)
		require.True(t, dec.TriggerHardcover)
		require.Equal(t, t1, dec.Timestamp)
	})

	t.Run("CrossPoint position bypasses no-op check", func(t *testing.T) {
		existing := &ExistingProgress{
			Percentage:      0.42,
			ProgressLocator: locA,
			Status:          model.ProgressStatusReading,
			StartedAt:       &t0,
			UpdatedAt:       t0,
		}
		dec := EvaluateProgressWithTimestamp(existing, 0.42, locA, nil, true, t1.Unix(), t1)
		require.True(t, dec.Accepted)
		require.False(t, dec.NoOp)
		require.Equal(t, t1, dec.Timestamp)
	})

	t.Run("explicit finish is newer than the position clock", func(t *testing.T) {
		finished := t0.Add(30 * time.Minute)
		existing := &ExistingProgress{
			Percentage:      0.91,
			ProgressLocator: locA,
			Status:          model.ProgressStatusFinished,
			FinishedAt:      &finished,
			UpdatedAt:       t0,
		}
		push := func(pct float64, locator string, at time.Time) ProgressDecision {
			return EvaluateProgressWithTimestamp(existing, pct, locator, nil, false, at.Unix(), t1)
		}
		boundary := finished.Add(-StaleTimestampGrace)
		stale := boundary.Add(-time.Second)
		duplicate := push(0.91, locA, stale)
		require.True(t, duplicate.Accepted)
		require.True(t, duplicate.NoOp)
		require.Equal(t, t0, duplicate.Timestamp)

		blocked := push(0.25, locB, stale)
		require.False(t, blocked.Accepted)
		require.Equal(t, RejectReasonStaleTimestamp, blocked.RejectReason)
		require.False(t, blocked.TriggerHardcover)
		require.Equal(t, model.ProgressStatusFinished, blocked.Status)
		require.Equal(t, &finished, blocked.FinishedAt)
		require.Equal(t, t0, blocked.Timestamp)

		for _, at := range []time.Time{boundary, finished.Add(time.Minute)} {
			reread := push(0.25, locB, at)
			require.True(t, reread.Accepted)
			require.Equal(t, model.ProgressStatusReading, reread.Status)
			require.Nil(t, reread.FinishedAt)
			require.Equal(t, t1, reread.Timestamp)
		}

		// A subsequent near-end move can make the position clock newer again.
		existing.UpdatedAt = finished.Add(10 * time.Minute)
		late := push(0.25, locB, finished.Add(time.Minute))
		require.Equal(t, RejectReasonStaleTimestamp, late.RejectReason)
		require.Equal(t, existing.UpdatedAt, late.Timestamp)
	})

	t.Run("a small rewind or a relayout is not a reread", func(t *testing.T) {
		ex := &ExistingProgress{Status: "finished", Percentage: 0.94, FinishedAt: &t0, UpdatedAt: t0, ProgressLocator: locA}
		for _, pct := range []float64{0.89, 0.86} {
			d := EvaluateProgressWithTimestamp(ex, pct, locB, nil, false, 0, t1)
			require.Equal(t, "finished", d.Status)
			require.Equal(t, &t0, d.FinishedAt)
			require.False(t, d.TriggerHardcover)
		}
		d := EvaluateProgressWithTimestamp(ex, 0.22, locA, nil, false, 0, t1)
		require.Equal(t, "finished", d.Status)
		require.False(t, d.TriggerHardcover)
		ex.DifferentDevice = true
		d = EvaluateProgressWithTimestamp(ex, 0.22, locB, nil, false, 0, t1)
		require.Equal(t, "finished", d.Status)
		require.False(t, d.TriggerHardcover)
		d = EvaluateProgressWithTimestamp(ex, 0.22, locB, nil, false, t1.Unix(), t1)
		require.Equal(t, "reading", d.Status)
		require.Equal(t, &t1, d.StartedAt)
	})

	t.Run("offline comparison uses matching measures, not inflated device percentages", func(t *testing.T) {
		ex := &ExistingProgress{Status: "reading", Percentage: 0.42, UpdatedAt: t0, ProgressLocator: locA}
		push := func(pct float64, canon *epub.CanonicalPosition) ProgressDecision {
			return EvaluateProgressWithTimestamp(ex, pct, locB, canon, false, t0.Unix()-120, t1)
		}
		require.True(t, push(0.51, nil).Accepted)
		ex.ConflictingHash = true
		require.False(t, push(0.51, nil).Accepted)
		ex.ConflictingHash = false
		start := t0.Add(-time.Minute)
		ex.StartedAt = &start
		require.False(t, push(0.51, nil).Accepted)
		start = t0.Add(-time.Hour)
		canonical := 0.6
		ex.TruePercentage = &canonical
		require.False(t, push(0.8, nil).Accepted)
		require.False(t, push(0.8, &epub.CanonicalPosition{TruePercentage: 0.59}).Accepted)
		d := push(0.36, &epub.CanonicalPosition{TruePercentage: 0.74})
		require.True(t, d.Accepted)
		require.Equal(t, t1, d.Timestamp)
		require.Equal(t, RejectReasonZeroRegression, push(0, &epub.CanonicalPosition{TruePercentage: 0.74}).RejectReason)
	})

	t.Run("stale client timestamp beyond grace window is rejected", func(t *testing.T) {
		existing := &ExistingProgress{
			Percentage:      0.42,
			ProgressLocator: locA,
			Status:          model.ProgressStatusReading,
			StartedAt:       &t0,
			UpdatedAt:       t0,
		}
		staleTS := t0.Add(-120 * time.Second).Unix()
		dec := EvaluateProgressWithTimestamp(existing, 0.25, locB, nil, false, staleTS, t1)
		require.False(t, dec.Accepted)
		require.False(t, dec.NoOp)
		require.False(t, dec.TriggerHardcover)
		require.Equal(t, RejectReasonStaleTimestamp, dec.RejectReason)
		require.InDelta(t, 0.42, dec.Percentage, 1e-9)
		require.Equal(t, model.ProgressStatusReading, dec.Status)
		require.Equal(t, t0, dec.Timestamp)
	})

	t.Run("stale client timestamp 1 second past grace window is rejected", func(t *testing.T) {
		existing := &ExistingProgress{
			Percentage:      0.42,
			ProgressLocator: locA,
			Status:          model.ProgressStatusReading,
			StartedAt:       &t0,
			UpdatedAt:       t0,
		}
		justPastGrace := t0.Add(-StaleTimestampGrace - time.Second).Unix()
		dec := EvaluateProgressWithTimestamp(existing, 0.25, locB, nil, false, justPastGrace, t1)
		require.False(t, dec.Accepted)
		require.Equal(t, RejectReasonStaleTimestamp, dec.RejectReason)
		require.Equal(t, t0, dec.Timestamp)
	})

	t.Run("client timestamp within 5s grace window is accepted", func(t *testing.T) {
		existing := &ExistingProgress{
			Percentage:      0.42,
			ProgressLocator: locA,
			Status:          model.ProgressStatusReading,
			StartedAt:       &t0,
			UpdatedAt:       t0,
		}
		withinGrace := t0.Add(-StaleTimestampGrace).Unix()
		dec := EvaluateProgressWithTimestamp(existing, 0.50, locB, nil, false, withinGrace, t1)
		require.True(t, dec.Accepted)
		require.False(t, dec.NoOp)
		require.Empty(t, dec.RejectReason)
		require.True(t, dec.TriggerHardcover)
		require.InDelta(t, 0.50, dec.Percentage, 1e-9)
		require.Equal(t, t1, dec.Timestamp)
	})

	t.Run("omitted client timestamp (0) is accepted", func(t *testing.T) {
		existing := &ExistingProgress{
			Percentage:      0.42,
			ProgressLocator: locA,
			Status:          model.ProgressStatusReading,
			StartedAt:       &t0,
			UpdatedAt:       t0,
		}
		dec := EvaluateProgressWithTimestamp(existing, 0.30, locB, nil, false, 0, t1)
		require.True(t, dec.Accepted)
		require.False(t, dec.NoOp)
		require.Empty(t, dec.RejectReason)
		require.InDelta(t, 0.30, dec.Percentage, 1e-9)
		require.Equal(t, t1, dec.Timestamp)
	})

	t.Run("newer client timestamp is accepted", func(t *testing.T) {
		existing := &ExistingProgress{
			Percentage:      0.42,
			ProgressLocator: locA,
			Status:          model.ProgressStatusReading,
			StartedAt:       &t0,
			UpdatedAt:       t0,
		}
		newerTS := t0.Add(60 * time.Second).Unix()
		dec := EvaluateProgressWithTimestamp(existing, 0.60, locB, nil, false, newerTS, t1)
		require.True(t, dec.Accepted)
		require.False(t, dec.NoOp)
		require.Empty(t, dec.RejectReason)
		require.True(t, dec.TriggerHardcover)
		require.InDelta(t, 0.60, dec.Percentage, 1e-9)
		require.Equal(t, t1, dec.Timestamp)
	})
}
