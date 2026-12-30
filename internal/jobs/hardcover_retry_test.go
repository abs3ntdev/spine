package jobs

import (
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

func TestPushHardcoverProgressRetryWindow(t *testing.T) {
	policy := river.DefaultClientRetryPolicy{}
	job := rivertype.JobRow{MaxAttempts: PushHardcoverProgressArgs{}.InsertOpts().MaxAttempts}
	var total time.Duration
	for job.Attempt = 1; job.Attempt < job.MaxAttempts; job.Attempt++ {
		// River calls NextRetry before recording the current failure.
		total += time.Until(policy.NextRetry(&job))
		job.Errors = append(job.Errors, rivertype.AttemptError{Attempt: job.Attempt})
	}
	if total < time.Hour {
		t.Fatalf("retry delays across %d attempts total %s, want at least 1h", job.MaxAttempts, total)
	}
}
