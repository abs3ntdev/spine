package kosync

import (
	"math"
	"time"

	"github.com/abs3ntdev/spine/internal/epub"
	"github.com/abs3ntdev/spine/internal/model"
)

const (
	// GuardExistingThreshold is the minimum existing percentage above which an incoming
	// near-zero update is treated as an accidental 0% reset and rejected.
	GuardExistingThreshold = 0.05
	// GuardIncomingThreshold is the upper bound below which an incoming percentage
	// triggers the 0% regression guard when existing progress exceeds GuardExistingThreshold.
	GuardIncomingThreshold = 0.01

	// PingPongThresholdChars is the maximum same-spine character offset delta within which
	// a CrossPoint RichPosition update is smoothed to avoid layout-snap ping-pong loops.
	PingPongThresholdChars = 150

	// StatusFinishedThreshold marks a book as finished at or above 95% progress.
	StatusFinishedThreshold = 0.95
	// StatusReadingThreshold marks a book as reading strictly above 1% progress.
	StatusReadingThreshold = 0.01

	RejectReasonZeroRegression = "blocked accidental 0% regression"
)

// ExistingProgress captures the relevant state of a user's current progress record
// before applying an incoming update.
type ExistingProgress struct {
	Percentage     float64
	TruePercentage *float64
	SpineIndex     *int
	CharOffset     *int
	Status         string
	StartedAt      *time.Time
	FinishedAt     *time.Time
	UpdatedAt      time.Time
}

// ProgressDecision is the deterministic outcome of evaluating an incoming progress update.
type ProgressDecision struct {
	Accepted         bool
	PingPongSmoothed bool
	TriggerHardcover bool
	RejectReason     string
	Percentage       float64
	Status           string
	StartedAt        *time.Time
	FinishedAt       *time.Time
	Timestamp        time.Time
}

// ClampPercentage bounds a progress percentage to [0, 1], treating NaN as 0.
func ClampPercentage(p float64) float64 {
	if math.IsNaN(p) || math.IsInf(p, 0) || p < 0 {
		return 0
	}
	if p > 1 {
		return 1
	}
	return p
}

// ComputeStatus maps a reading percentage in [0, 1] to its reading status.
func ComputeStatus(percentage float64) string {
	p := ClampPercentage(percentage)
	switch {
	case p >= StatusFinishedThreshold:
		return model.ProgressStatusFinished
	case p > StatusReadingThreshold:
		return model.ProgressStatusReading
	default:
		return model.ProgressStatusUnread
	}
}

// EvaluateProgressUpdate applies the 0%-overwrite guard and computes the new status
// and lifecycle timestamps using the canonical server UTC timestamp.
func EvaluateProgressUpdate(existing *ExistingProgress, incomingPercentage float64, now time.Time) ProgressDecision {
	return EvaluateProgressWithCanonical(existing, incomingPercentage, nil, false, now)
}

// EvaluateProgressWithCanonical applies the canonical-aware 0%-regression guard,
// CrossPoint anti-ping-pong smoothing, and lifecycle status/timestamp computation.
func EvaluateProgressWithCanonical(
	existing *ExistingProgress,
	incomingPercentage float64,
	incomingCanon *epub.CanonicalPosition,
	hasCrossPointPosition bool,
	now time.Time,
) ProgressDecision {
	nowUTC := now.UTC()
	pct := ClampPercentage(incomingPercentage)

	effectiveIncoming := pct
	if incomingCanon != nil && incomingCanon.TruePercentage > 0 {
		effectiveIncoming = ClampPercentage(incomingCanon.TruePercentage)
	}

	if existing != nil {
		effectiveExisting := ClampPercentage(existing.Percentage)
		if existing.TruePercentage != nil && ClampPercentage(*existing.TruePercentage) > effectiveExisting {
			effectiveExisting = ClampPercentage(*existing.TruePercentage)
		}

		// Block accidental 0% regression when either the device-reported percentage or the
		// canonical EPUB percentage drops below 1% while existing progress exceeds 5%.
		if effectiveExisting > GuardExistingThreshold && (pct < GuardIncomingThreshold || effectiveIncoming < GuardIncomingThreshold) {
			ts := existing.UpdatedAt.UTC()
			if ts.IsZero() {
				ts = nowUTC
			}
			return ProgressDecision{
				Accepted:         false,
				TriggerHardcover: false,
				RejectReason:     RejectReasonZeroRegression,
				Percentage:       existing.Percentage,
				Status:           existing.Status,
				StartedAt:        existing.StartedAt,
				FinishedAt:       existing.FinishedAt,
				Timestamp:        ts,
			}
		}

		// Anti-ping-pong smoothing: when a CrossPoint device echoes back a layout-snapped
		// position in the same spine within <= 150 chars of the canonical offset, cache
		// position_json without moving progress_locator backward or re-triggering Hardcover.
		if hasCrossPointPosition && incomingCanon != nil &&
			existing.SpineIndex != nil && existing.CharOffset != nil &&
			*existing.SpineIndex == incomingCanon.Spine {
			delta := incomingCanon.CharOffset - *existing.CharOffset
			if delta < 0 {
				delta = -delta
			}
			if delta <= PingPongThresholdChars {
				ts := existing.UpdatedAt.UTC()
				if ts.IsZero() {
					ts = nowUTC
				}
				return ProgressDecision{
					Accepted:         true,
					PingPongSmoothed: true,
					TriggerHardcover: false,
					Percentage:       existing.Percentage,
					Status:           existing.Status,
					StartedAt:        existing.StartedAt,
					FinishedAt:       existing.FinishedAt,
					Timestamp:        ts,
				}
			}
		}
	}

	status := ComputeStatus(effectiveIncoming)

	var startedAt *time.Time
	if existing != nil && existing.StartedAt != nil {
		t := existing.StartedAt.UTC()
		startedAt = &t
	} else if status == model.ProgressStatusReading || status == model.ProgressStatusFinished {
		t := nowUTC
		startedAt = &t
	}

	var finishedAt *time.Time
	if status == model.ProgressStatusFinished {
		if existing != nil && existing.FinishedAt != nil {
			t := existing.FinishedAt.UTC()
			finishedAt = &t
		} else {
			t := nowUTC
			finishedAt = &t
		}
	}

	return ProgressDecision{
		Accepted:         true,
		TriggerHardcover: true,
		Percentage:       pct,
		Status:           status,
		StartedAt:        startedAt,
		FinishedAt:       finishedAt,
		Timestamp:        nowUTC,
	}
}
