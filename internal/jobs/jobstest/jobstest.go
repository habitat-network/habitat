// Package jobstest has helpers for tests that run a [jobs.Queue].
package jobstest

import (
	"context"
	"testing"
	"time"

	"github.com/bradenaw/juniper/xslices"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/jobs"
)

// drainTimeout bounds how long [Drain] waits for the queue to empty.
const drainTimeout = 15 * time.Second

// Run works q's jobs until the test ends. Register every worker first.
func Run(t *testing.T, q *jobs.Queue) {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- q.Run(ctx) }()
	t.Cleanup(func() {
		stop()
		require.ErrorIs(t, <-done, context.Canceled)
	})
}

// Drain waits until q, which must be running, has no job left to work: none
// available, running, pending, scheduled or waiting to be retried. A job
// waiting for a retry is retried at once rather than after its backoff, so a
// test of a failing job doesn't wait it out. Jobs that work inserts are
// drained too.
func Drain(t *testing.T, q *jobs.Queue) {
	t.Helper()
	ctx := t.Context()
	var left []*rivertype.JobRow
	drained := func() bool {
		res, err := q.Client().JobList(ctx, river.NewJobListParams().States(
			rivertype.JobStateAvailable,
			rivertype.JobStatePending,
			rivertype.JobStateRetryable,
			rivertype.JobStateRunning,
			rivertype.JobStateScheduled,
		))
		if err != nil {
			return false
		}
		left = res.Jobs
		for _, job := range left {
			if job.State == rivertype.JobStateRetryable {
				// An error here is a job that moved on meanwhile.
				_, _ = q.Client().JobRetry(ctx, job.ID)
			}
		}
		return len(left) == 0
	}
	if !assert.Eventually(t, drained, drainTimeout, 20*time.Millisecond) {
		kinds := xslices.Map(left, func(j *rivertype.JobRow) string {
			return j.Kind + " (" + string(j.State) + ")"
		})
		require.FailNow(t, "job queue did not drain", "left: %v", kinds)
	}
}
