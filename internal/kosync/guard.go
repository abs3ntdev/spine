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
	// A near-end position can be the last page of the story before back matter.
	// It can preserve a finish, never establish one.
	nearEndThreshold = 0.90
	// A rewind of ten percentage points is evidence of a new read, not
	// just a small correction to the last page or a layout change.
	rereadDrop = 0.10
	// StatusReadingThreshold marks a book as reading strictly above 1% progress.
	StatusReadingThreshold = 0.01

	// StaleTimestampGrace allows small clock skew between reading devices and the server
	// before treating a client-supplied timestamp as a stale overwrite.
	StaleTimestampGrace = 5 * time.Second
	// NoOpPercentageEpsilon is the maximum percentage difference considered identical
	// when short-circuiting a duplicate progress push.
	NoOpPercentageEpsilon = 0.0001

	RejectReasonZeroRegression = "blocked accidental 0% regression"
	RejectReasonStaleTimestamp = "blocked stale timestamp overwrite"
	RejectReasonReplay         = "blocked progress replay"
)

// ExistingProgress captures the relevant state of a user's current progress record
// before applying an incoming update.
type ExistingProgress struct {
	Percentage      float64
	ProgressLocator string
	TruePercentage  *float64
	SpineIndex      *int
	CharOffset      *int
	Status          string
	StartedAt       *time.Time
	FinishedAt      *time.Time
	UpdatedAt       time.Time
	BarrierAt       *time.Time
	SyntheticFinish bool
	DifferentDevice bool
	ConflictingHash bool
}

// ProgressDecision is the deterministic outcome of evaluating an incoming progress update.
type ProgressDecision struct {
	Accepted         bool
	NoOp             bool
	PingPongSmoothed bool
	TriggerHardcover bool
	RejectReason     string
	Percentage       float64
	Status           string
	StartedAt        *time.Time
	FinishedAt       *time.Time
	Timestamp        time.Time
	NewBarrier       bool
}

// Compare like with like. A layout percentage cannot prove movement against
// a canonical position. A changed percentage at the same locator is an echo.
func (ex *ExistingProgress) movement(pct float64, locator string, canon *epub.CanonicalPosition) float64 {
	if locator != "" && locator == ex.ProgressLocator {
		return 0
	}
	if ex.TruePercentage == nil && canon == nil {
		return pct - ex.Percentage
	}
	if ex.TruePercentage == nil {
		// A summary-only hold or web finish has no canonical baseline.
		// Require both incoming measures to agree on the direction.
		if canon.TruePercentage > ex.Percentage {
			return max(0, min(canon.TruePercentage, pct)-ex.Percentage)
		}
		return min(0, max(canon.TruePercentage, pct)-ex.Percentage)
	}
	if canon == nil {
		return 0
	}
	return ClampPercentage(canon.TruePercentage) - *ex.TruePercentage
}

func (ex *ExistingProgress) allowsOfflineAdvance(at time.Time, movement float64, canonical bool) bool {
	// Unlinked hashes have no reading status. Never compare across an
	// ambiguous hash, different editions, or different measures.
	if ex.Status != model.ProgressStatusReading || ex.ConflictingHash {
		return false
	}
	if canonical != (ex.TruePercentage != nil) || movement <= NoOpPercentageEpsilon {
		return false
	}
	// A first sync stamps started_at and updated_at together at receipt;
	// that alone doesn't establish when offline reading began.
	knownStart := ex.StartedAt != nil && ex.StartedAt.Before(ex.UpdatedAt)
	return !knownStart || !at.Before(*ex.StartedAt)
}

func (ex *ExistingProgress) unchanged(now time.Time, reason string) ProgressDecision {
	ts := ex.UpdatedAt.UTC()
	if ts.IsZero() {
		ts = now
	}
	return ProgressDecision{
		Accepted: reason == "", NoOp: reason == "", RejectReason: reason,
		Percentage: ex.Percentage, Status: ex.Status, StartedAt: ex.StartedAt, FinishedAt: ex.FinishedAt, Timestamp: ts,
	}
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
	return EvaluateProgressWithTimestamp(existing, incomingPercentage, "", incomingCanon, hasCrossPointPosition, 0, now)
}

// EvaluateProgressWithTimestamp applies identical-position no-op short-circuiting,
// stale client timestamp overwrite protection, the canonical-aware 0%-regression guard,
// CrossPoint anti-ping-pong smoothing, and lifecycle status/timestamp computation.
func EvaluateProgressWithTimestamp(
	existing *ExistingProgress,
	incomingPercentage float64,
	incomingLocator string,
	incomingCanon *epub.CanonicalPosition,
	hasCrossPointPosition bool,
	clientTimestamp int64,
	now time.Time,
) ProgressDecision {
	nowUTC := now.UTC()
	pct := ClampPercentage(incomingPercentage)

	effectiveIncoming := pct
	if incomingCanon != nil && incomingCanon.TruePercentage > 0 {
		effectiveIncoming = ClampPercentage(incomingCanon.TruePercentage)
	}

	wasFinished := existing != nil && existing.Status == model.ProgressStatusFinished
	wasHeld := existing != nil && existing.Status == model.ProgressStatusOnHold
	var rewind bool
	if existing != nil {
		// Short-circuit identical-position pushes so devices re-syncing the same spot
		// do not bump updated_at or re-trigger Hardcover pushes.
		samePosition := incomingLocator == existing.ProgressLocator &&
			math.Abs(pct-ClampPercentage(existing.Percentage)) < NoOpPercentageEpsilon
		if !hasCrossPointPosition && samePosition {
			return existing.unchanged(nowUTC, "")
		}
		movement := existing.movement(pct, incomingLocator, incomingCanon)
		rewind = movement <= -rereadDrop+1e-12 // Include exact 10-point drops after float subtraction.

		// An explicit finish can postdate the position. Protect both clocks
		// against stale writes, but return only the position clock to devices.
		latest := existing.UpdatedAt
		hasFinish := wasFinished && existing.FinishedAt != nil
		if hasFinish && existing.FinishedAt.After(latest) {
			latest = *existing.FinishedAt
		}
		if clientTimestamp > 0 {
			at := time.Unix(clientTimestamp, 0)
			stale := at.Before(latest.Add(-StaleTimestampGrace))
			beforeBarrier := existing.BarrierAt != nil && !at.After(*existing.BarrierAt)
			if beforeBarrier || (stale && !existing.allowsOfflineAdvance(at, movement, incomingCanon != nil)) {
				return existing.unchanged(nowUTC, RejectReasonStaleTimestamp)
			}
		}

		effectiveExisting := ClampPercentage(existing.Percentage)
		if existing.TruePercentage != nil && ClampPercentage(*existing.TruePercentage) > effectiveExisting {
			effectiveExisting = ClampPercentage(*existing.TruePercentage)
		}

		// Block accidental 0% regression when either the device-reported percentage or the
		// canonical EPUB percentage drops below 1% while existing progress exceeds 5%.
		canonicalZero := incomingCanon != nil && incomingCanon.TruePercentage < GuardIncomingThreshold
		if effectiveExisting > GuardExistingThreshold && (pct < GuardIncomingThreshold || canonicalZero) {
			return existing.unchanged(nowUTC, RejectReasonZeroRegression)
		}

		if wasHeld && movement <= NoOpPercentageEpsilon {
			return existing.unchanged(nowUTC, RejectReasonReplay)
		}
		// Neither a synthetic finish nor another device's last page proves
		// a rewind on this reader. Require a dated turn in those cases.
		if wasFinished && pct < nearEndThreshold && effectiveIncoming < nearEndThreshold {
			needsTime := existing.SyntheticFinish || existing.DifferentDevice
			if !rewind || (needsTime && clientTimestamp <= 0) {
				return existing.unchanged(nowUTC, RejectReasonReplay)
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
				d := existing.unchanged(nowUTC, "")
				d.NoOp, d.PingPongSmoothed = false, true
				return d
			}
		}
	}

	status := ComputeStatus(effectiveIncoming)
	// Keep an explicit finish through layout changes and near-end position
	// syncs. A move back into the book still starts a reread. Do not send
	// another Read mutation: Hardcover would stamp a new finish date.
	if wasFinished && (pct >= nearEndThreshold || effectiveIncoming >= nearEndThreshold) {
		status = model.ProgressStatusFinished
	}

	reread := wasFinished && status != model.ProgressStatusFinished
	var startedAt *time.Time
	if !reread && existing != nil && existing.StartedAt != nil {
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
		TriggerHardcover: !wasFinished || status != model.ProgressStatusFinished,
		Percentage:       pct,
		Status:           status,
		StartedAt:        startedAt,
		FinishedAt:       finishedAt,
		Timestamp:        nowUTC,
		NewBarrier:       wasHeld || reread || rewind,
	}
}
