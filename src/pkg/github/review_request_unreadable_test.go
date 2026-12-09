package github

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/review"
)

// The two reviews posted on hivecommons/hive#22704 at head e95f6d1
// (2026-12-09), after the agents' shared GitHub API cap (300/h) refused
// every read. The relay set both aside as no verdict, but the watcher had
// already posted the style one as HUMAN DECISION NEEDED, and it took the
// head's one review slot (hivecommons/hive#22721).
const (
	unreadableStyleSummary22704    = "the style review could not read this head; every GitHub read returned HTTP 429: hive: agent GitHub API hourly cap reached (300/300). Re-dispatch it once the API quota resets, or review the delta yourself."
	unreadableStyleBody22704       = "**HUMAN DECISION NEEDED** - the style review could not read this head; re-dispatch it once the API quota resets, or review the delta yourself. @clubanderson @Danathar @hanthor"
	unreadableSecuritySummary22704 = "Security perspective, head e95f6d15b5984eda31d290e16e5f33206569b718: I could not review this head. Every GitHub read returned HTTP 429: hive: agent GitHub API hourly cap reached (300/300)."
	unreadableSecurityBody22704    = "**HUMAN DECISION NEEDED** - Security perspective: I could not review this head. Every GitHub read returned HTTP 429 (hive agent API hourly cap 300/300). Re-dispatch it once the quota resets. @Danathar"
)

// newUnreadableWatcherFixture is the #22704 hive: quiet notifications, one
// hive review per head, the style and security perspectives dispatched to
// the same agent, and (with refused) the proxy's record that it refused
// that agent's reads after the dispatch.
func newUnreadableWatcherFixture(t *testing.T, refused bool) *sameHeadWatcherFixture {
	t.Helper()
	now := time.Now().UTC()
	dispatched := now.Add(-2 * time.Minute)
	f := newSameHeadWatcherFixture(t, review.DispatchState{Pending: []review.PendingReview{
		{Repo: "o/r", Number: 5, HeadSHA: "48b9e51d43185ed8a038e2cec2b379240e3c7e14", Perspective: review.PerspectiveStyle, Agent: "reviewer", Dispatched: dispatched},
		{Repo: "o/r", Number: 5, HeadSHA: "48b9e51d43185ed8a038e2cec2b379240e3c7e14", Perspective: review.PerspectiveSecurity, Agent: "reviewer", Dispatched: dispatched},
	}})
	f.c.SetNotificationsQuiet(func() bool { return true })
	f.c.SetReviewCadenceLimits(func() bool { return false }, func() int { return 1 })
	if refused {
		refusals := &capRefusalRecord{agent: "reviewer", at: now.Add(-time.Minute)}
		withAgentGitHubRefusals(t, refusals.refusedSince)
	} else {
		withAgentGitHubRefusals(t, nil)
	}
	return f
}

func (f *sameHeadWatcherFixture) headCount() int {
	f.t.Helper()
	links, err := LoadReviewLinks("")
	if err != nil {
		f.t.Fatalf("load review links: %v", err)
	}
	return links[ReviewLinkKey("o/r", 5)].HeadCount
}

func storedReviewReports(t *testing.T) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(review.DefaultReportDir, review.ReviewReportFilePrefix+"*"))
	if err != nil {
		t.Fatalf("glob reports: %v", err)
	}
	return matches
}

// hivecommons/hive#22721: a review the relay drops as no verdict because
// the reviewer could not read the head is not posted either. No review
// submission, no @-mention, no Review findings section in the status
// comment, and the head's review count is unchanged.
func TestReviewRequestWatcher_UnreadableReviewIsNotPosted(t *testing.T) {
	f := newUnreadableWatcherFixture(t, true)
	cases := []struct {
		perspective review.Perspective
		summary     string
		body        string
	}{
		{review.PerspectiveStyle, unreadableStyleSummary22704, unreadableStyleBody22704},
		{review.PerspectiveSecurity, unreadableSecuritySummary22704, unreadableSecurityBody22704},
	}
	for _, tc := range cases {
		resp := f.submit("comment", tc.body, verdictJSONWithSummary(t, "o/r", 5, tc.perspective, "requires_human", f.head, tc.summary))
		if !resp.OK || resp.State != ReviewEventRecordVerdict {
			t.Fatalf("%s: unreadable review must finish without posting: %+v", tc.perspective, resp)
		}
		if !strings.Contains(resp.Note, "review not posted") {
			t.Fatalf("%s: note must say the review was not posted: %q", tc.perspective, resp.Note)
		}
	}
	if f.posts != 0 {
		t.Fatalf("unreadable reviews were posted: %d submissions, bodies %q", f.posts, f.bodies)
	}
	if len(f.statusBodies) != 0 {
		t.Fatalf("unreadable reviews were folded into the status comment: %q", f.statusBodies)
	}
	if n := f.headCount(); n != 0 {
		t.Fatalf("head review count = %d after unreadable reviews, want 0", n)
	}
	if matches := storedReviewReports(t); len(matches) != 0 {
		t.Fatalf("unreadable reviews were recorded as verdicts: %v", matches)
	}
}

// A combined report whose perspectives the relay all set aside is one
// unreadable review: nothing is posted for it either.
func TestReviewRequestWatcher_CombinedUnreadableReviewIsNotPosted(t *testing.T) {
	f := newUnreadableWatcherFixture(t, true)
	report := "[" + verdictJSONWithSummary(t, "o/r", 5, review.PerspectiveStyle, "requires_human", f.head, unreadableStyleSummary22704) +
		"," + verdictJSONWithSummary(t, "o/r", 5, review.PerspectiveSecurity, "requires_human", f.head, unreadableSecuritySummary22704) + "]"
	if resp := f.submit("comment", unreadableStyleBody22704, report); !resp.OK || f.posts != 0 {
		t.Fatalf("combined unreadable review must not post: %+v posts=%d", resp, f.posts)
	}
}

// After the unreadable review was held back, a readable review of the same
// head posts as on a head with no earlier review: the per-head cap does not
// refuse it.
func TestReviewRequestWatcher_ReadableReviewPostsAfterUnreadableOne(t *testing.T) {
	f := newUnreadableWatcherFixture(t, true)
	if resp := f.submit("comment", unreadableStyleBody22704, verdictJSONWithSummary(t, "o/r", 5, review.PerspectiveStyle, "requires_human", f.head, unreadableStyleSummary22704)); !resp.OK || f.posts != 0 {
		t.Fatalf("unreadable review must not post: %+v posts=%d", resp, f.posts)
	}
	// The cap window passed; the re-asked session read the head.
	withAgentGitHubRefusals(t, nil)
	resp := f.submit("comment", "Correctness: `Close` leaks the file handle on the error path.",
		validVerdictJSONWithHead(t, "o/r", 5, "correctness", "changes_requested", f.head))
	if !resp.OK || f.posts != 1 {
		t.Fatalf("readable review after the unreadable one must post: %+v posts=%d", resp, f.posts)
	}
	if strings.Contains(resp.Note, "comment suppressed") {
		t.Fatalf("readable review was refused by the per-head cap: %q", resp.Note)
	}
	if n := f.headCount(); n != 1 {
		t.Fatalf("head review count = %d, want 1", n)
	}
}

// A requires_human for another reason (a diff too large to read in one
// session) is a judgement, and it is still posted when the proxy refused
// none of the agent's reads after the dispatch.
func TestReviewRequestWatcher_RequiresHumanForAnotherReasonIsPosted(t *testing.T) {
	f := newUnreadableWatcherFixture(t, false)
	const summary = "The diff is too large to review in one session (4,812 changed lines across 63 generated files); a person should check that the regenerated clients match the schema."
	resp := f.submit("comment", "**HUMAN DECISION NEEDED** - "+summary+" @Danathar",
		verdictJSONWithSummary(t, "o/r", 5, review.PerspectiveSecurity, "requires_human", f.head, summary))
	if !resp.OK || f.posts != 1 {
		t.Fatalf("requires_human for a too-large diff must post: %+v posts=%d", resp, f.posts)
	}
	if strings.Contains(resp.Note, "review not posted") {
		t.Fatalf("requires_human for a too-large diff was held back: %q", resp.Note)
	}
}

// With a proxy refusal after the dispatch, any requires_human without an
// in-scope finding or the high-risk marker is a cut-short session, whatever
// it says, so it is not posted either (review.CapStoppedReviewReason).
func TestReviewRequestWatcher_CapStoppedRequiresHumanIsNotPosted(t *testing.T) {
	f := newUnreadableWatcherFixture(t, true)
	const summary = "The diff is too large to review in one session; a person should check the regenerated clients."
	resp := f.submit("comment", "**HUMAN DECISION NEEDED** - "+summary,
		verdictJSONWithSummary(t, "o/r", 5, review.PerspectiveSecurity, "requires_human", f.head, summary))
	if !resp.OK || f.posts != 0 || !strings.Contains(resp.Note, "review not posted") {
		t.Fatalf("cap-stopped requires_human must not post: %+v posts=%d", resp, f.posts)
	}
}
