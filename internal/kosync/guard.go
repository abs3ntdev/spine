package kosync

import (
	"math"
	"time"

	"github.com/abs3ntdev/spine/internal/model"
)

const (
	// GuardExistingThreshold is the minimum existing percentage above which an incoming
	// near-zero update is treated as an accidental 0% reset and rejected.
	GuardExistingThreshold = 0.05
	// GuardIncomingThreshold is the upper bound below which an incoming percentage
	// triggers the 0% regression guard when existing progress exceeds GuardExistingThreshold.
	GuardIncomingThreshold = 0.01

	// StatusFinishedThreshold marks a book as finished at or above 95% progress.
	StatusFinishedThreshold = 0.95
	// StatusReadingThreshold marks a book as reading strictly above 1% progress.
	StatusReadingThreshold = 0.01

	RejectReasonZeroRegression = "blocked accidental 0% regression"
)

// ExistingProgress captures the relevant state of a user's current progress record
// before applying an incoming update.
type ExistingProgress struct {
	Percentage float64
	Status     string
	StartedAt  *time.Time
	FinishedAt *time.Time
	UpdatedAt  time.Time
}

// ProgressDecision is the deterministic outcome of evaluating an incoming progress update.
type ProgressDecision struct {
	Accepted     bool
	RejectReason string
	Percentage   float64
	Status       string
	StartedAt    *time.Time
	FinishedAt   *time.Time
	Timestamp    time.Time
}

// ClampPercentage bounds a progress percentage to [0, 1], treating NaN as 0.
func ClampPercentage(p float64) float64 {
	if math.IsNaN(p) || p < 0 {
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
	nowUTC := now.UTC()
	pct := ClampPercentage(incomingPercentage)

	if existing != nil && existing.Percentage > GuardExistingThreshold && pct < GuardIncomingThreshold {
		ts := existing.UpdatedAt.UTC()
		if ts.IsZero() {
			ts = nowUTC
		}
		return ProgressDecision{
			Accepted:     false,
			RejectReason: RejectReasonZeroRegression,
			Percentage:   existing.Percentage,
			Status:       existing.Status,
			StartedAt:    existing.StartedAt,
			FinishedAt:   existing.FinishedAt,
			Timestamp:    ts,
		}
	}

	status := ComputeStatus(pct)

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
		Accepted:   true,
		Percentage: pct,
		Status:     status,
		StartedAt:  startedAt,
		FinishedAt: finishedAt,
		Timestamp:  nowUTC,
	}
}
