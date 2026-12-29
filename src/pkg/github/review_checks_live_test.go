package github

import (
	"strings"
	"testing"
	"time"
)

func TestLiveReviewCheckWait(t *testing.T) {
	const repo, head = "o/r", "live-a"
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	listedAt := now.Add(-10 * time.Minute)
	limits := ReviewCheckLimits{Max: 2 * time.Hour, NoChecks: 10 * time.Minute}
	check := func(id int64, name, state, conclusion string, ago time.Duration) PRActivityCheck {
		since := now.Add(-ago)
		return PRActivityCheck{ID: id, Name: name, State: state, Conclusion: conclusion, Since: &since}
	}
	listing := func(required []string, checks ...PRActivityCheck) *PRCIActivity {
		return &PRCIActivity{Head: head, Source: "github-check-runs", ObservedAt: &listedAt, StatusesKnown: true,
			RequiredKnown: len(required) > 0, Required: required, Checks: checks}
	}
	running := check(1, "test", "in_progress", "", 15*time.Minute)
	passed := func(ago time.Duration) PRActivityCheck { return check(1, "test", "completed", "success", ago) }
	failed := check(1, "test", "completed", "failure", 5*time.Minute)

	for _, tc := range []struct {
		name     string
		snapshot *PRCIActivity
		reread   *PRCIActivity
		events   []PRActivityCheck
		status   string
		age      time.Duration
		cause    string
	}{
		{name: "finished since the snapshot", snapshot: listing(nil, running), events: []PRActivityCheck{passed(5 * time.Minute)}},
		{name: "required check finished since the snapshot", snapshot: listing([]string{"test"}, running), events: []PRActivityCheck{passed(time.Second)}},
		{name: "snapshot could not read, a re-read did", reread: listing(nil, passed(15*time.Minute))},
		{name: "still running", snapshot: listing(nil, running), cause: "test"},
		{name: "a check was started again since the snapshot", snapshot: listing(nil, passed(15*time.Minute)), status: "success",
			events: []PRActivityCheck{check(2, "test", "in_progress", "", time.Minute)}, cause: "test"},
		{name: "deliveries without a listing prove nothing", events: []PRActivityCheck{passed(5 * time.Minute)}, cause: "could not be read"},
		{name: "a failure the snapshot has not judged", snapshot: listing(nil, running), events: []PRActivityCheck{failed}, cause: "a check failed"},
		{name: "such a failure on an old head", snapshot: listing(nil, running), events: []PRActivityCheck{failed}, age: 5 * time.Hour, cause: "a check failed"},
		{name: "a failure the snapshot judged harmless", snapshot: listing(nil, failed), status: "success"},
		{name: "an optional check failed", snapshot: listing([]string{"test"}, running),
			events: []PRActivityCheck{passed(5 * time.Minute), check(3, "mobile", "completed", "failure", 5*time.Minute)}},
		{name: "last check finished a moment ago", snapshot: listing(nil, running), events: []PRActivityCheck{passed(5 * time.Second)}, cause: "more may start"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer ResetCIEvidenceForTest(func() time.Time { return now })()
			if tc.reread != nil {
				RecordCIListingForTest(repo, head, tc.reread)
			}
			RecordCIEvidenceForTest(repo, head, tc.events)
			if tc.age == 0 {
				tc.age = 20 * time.Minute
			}
			if tc.status == "" {
				tc.status = "pending"
			}
			pr := PullRequest{Repo: repo, Number: 7, HeadSHA: head, CIStatus: tc.status, HeadSeenAt: now.Add(-tc.age), CIActivity: tc.snapshot}
			wait := pr.LiveReviewCheckWait(repo, limits, now)
			if wait.Waiting != (tc.cause != "") || !strings.Contains(wait.Cause, tc.cause) {
				t.Fatalf("got waiting=%v %q, want a wait naming %q", wait.Waiting, wait.Cause, tc.cause)
			}
			row := buildReviewQueueEntry(pr, repo, ReviewQueueKey(repo, 7), ReviewQueueOptions{CheckLimits: limits}, now)
			if row.ChecksRunning != wait.Waiting {
				t.Fatalf("queue row withheld=%v, want %v", row.ChecksRunning, wait.Waiting)
			}
		})
	}
}
