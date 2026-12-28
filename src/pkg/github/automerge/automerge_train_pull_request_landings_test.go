package automerge

// hivecommons/hive#27720: merge trains never landed. These tests pin the
// landings the issue asked for: a train pull request the hive closes says
// why in one plain comment; a member whose own checks are only running
// again on the same commit makes the train wait (bounded by the proof
// timeout) instead of ending it; the front half of a red batch of two that
// passes and merges names the other pull request as the culprit without
// another build, tells it the failing check in a comment, and keeps every
// lane from seating that commit again; and the train pull request and its
// members wear the Tide hold label, so an approval cannot hand them to
// Tide while the hive lands the base with trains.

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// trainPRCommentCall is one comment the engine posted through the fake.
type trainPRCommentCall struct {
	Number int
	Body   string
}

// trainPRLabelCall is one label application the engine made through the
// fake.
type trainPRLabelCall struct {
	Number int
	Labels []string
}

// CreateIssueComment records the comment (issueCommenter).
func (f *trainPRFake) CreateIssueComment(_ context.Context, _ string, number int, body string) error {
	f.comments = append(f.comments, trainPRCommentCall{Number: number, Body: body})
	return nil
}

// AddLabels records the label application (trainPRLabelWriter).
func (f *trainPRFake) AddLabels(_ context.Context, _ string, number int, labels []string) error {
	f.labelAdds = append(f.labelAdds, trainPRLabelCall{Number: number, Labels: append([]string(nil), labels...)})
	return nil
}

// trainPRCommentOn returns the comments posted on number.
func trainPRCommentOn(fake *trainPRFake, number int) []string {
	var out []string
	for _, c := range fake.comments {
		if c.Number == number {
			out = append(out, c.Body)
		}
	}
	return out
}

// trainPRWearsTideHold reports whether the fake saw the Tide hold label
// applied to number.
func trainPRWearsTideHold(fake *trainPRFake, number int) bool {
	for _, call := range fake.labelAdds {
		if call.Number == number && len(call.Labels) == 1 && call.Labels[0] == github.TrainPRTideHoldLabel {
			return true
		}
	}
	return false
}

func TestTrainPRVoidLeavesOneCommentSayingWhy(t *testing.T) {
	c, fake, plan, front, number := trainPRReconcileFixture(t, trainPRGreen, 10, 11, 12)
	// The base moves under the proof: the train pull request is closed.
	fake.baseTip = trainPRSHA(2)

	if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	comments := trainPRCommentOn(fake, number)
	if len(comments) != 1 {
		t.Fatalf("comments on the closed train pull request = %d, want exactly one", len(comments))
	}
	if !strings.Contains(comments[0], "the base moved under the proof") {
		t.Fatalf("comment = %q, want it to say why the train ended", comments[0])
	}
}

func TestTrainPRMemberChecksRunningWaitsForTheTrain(t *testing.T) {
	memberPending := false
	c, fake := trainPRFixture(t, func(sha string) []map[string]any {
		if memberPending && sha == trainPRSHA(11) {
			return trainPRPending()
		}
		return trainPRGreen()
	})
	plan, front := trainPRPlanFixture(10, 11, 12)
	trainPRSeedMembers(fake, 10, 11, 12)
	if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
		t.Fatalf("build: %v", err)
	}
	number := fake.opened[0]
	key := trainPRSessionKey("acme", "widget", "main")

	// A label written to member #11 re-runs its label-triggered checks:
	// the train waits for them on the same commit instead of reading them
	// as not green and closing itself.
	memberPending = true
	reason, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if !strings.HasPrefix(reason, "train-pr:open#"+strconv.Itoa(number)) {
		t.Fatalf("reason = %q, want the open park reason while the member's checks re-run", reason)
	}
	if len(fake.closed) != 0 {
		t.Fatalf("closed = %v, want none while the member's checks re-run", fake.closed)
	}
	if s := c.trainPRSessionFor(key); s == nil {
		t.Fatal("the session ended while a member's checks were only re-running")
	}

	// The wait is bounded by the proof timeout: past it the train pull
	// request is closed, with a comment saying why, and the base cools
	// down to the ordinary drain.
	s := c.trainPRSessionFor(key)
	c.now = func() time.Time { return s.BuiltAt.Add(2 * c.trainPRPolicy().proofTTL()) }
	reason, err = c.tryTrainPullRequest(trainPRContext(plan, 10), front)
	if err != nil {
		t.Fatalf("reconcile past the proof timeout: %v", err)
	}
	if reason != "" {
		t.Fatalf("reason = %q, want the ordinary path after the member's re-run outlived the proof timeout", reason)
	}
	if len(fake.closed) != 1 || fake.closed[0] != number {
		t.Fatalf("closed = %v, want the stalled train pull request #%d closed", fake.closed, number)
	}
	comments := trainPRCommentOn(fake, number)
	if len(comments) != 1 || !strings.Contains(comments[0], "#11") || !strings.Contains(comments[0], "proof timeout") {
		t.Fatalf("comments = %q, want one naming member #11 and the proof timeout", comments)
	}
	if until := c.trainPRCooldownUntil(key); !until.After(c.clock()) {
		t.Fatal("the base was not cooled down after the member's re-run outlived the proof timeout")
	}
}

func TestTrainPRMemberChecksRunningAtBuildKeepsTheSeat(t *testing.T) {
	c, fake := trainPRFixture(t, func(sha string) []map[string]any {
		if sha == trainPRSHA(11) {
			return trainPRPending()
		}
		return trainPRGreen()
	})
	plan, front := trainPRPlanFixture(10, 11, 12)
	trainPRSeedMembers(fake, 10, 11, 12)

	reason, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if reason != "" || len(fake.opened) != 0 {
		t.Fatalf("reason = %q, opened = %v: a batch whose front member's checks re-run waits for the next pass", reason, fake.opened)
	}
	// The member keeps its seat: no unseat verdict was written for the
	// wait, so the next pass re-plans it once the re-run finishes.
	if v, ok := c.mergeTrainVerdictFor(stageLaneSelf, "acme", "widget", 11, trainPRSHA(11)); ok && strings.HasPrefix(v.reason, "train-pr-member:") {
		t.Fatalf("verdict for #11 = %+v, want none: a re-running check must not unseat the member", v)
	}
}

func TestTrainPRRedBatchOfTwoNamesTheCulpritWithoutAnotherBuild(t *testing.T) {
	trainRed := true
	c, fake := trainPRFixture(t, func(sha string) []map[string]any {
		if n, _ := strconv.Atoi(strings.TrimLeft(sha, "0")); n >= 300 {
			if trainRed {
				return trainPRRed()
			}
			return trainPRGreen()
		}
		return trainPRGreen()
	})
	plan, front := trainPRPlanFixture(10, 11)
	trainPRSeedMembers(fake, 10, 11)
	key := trainPRSessionKey("acme", "widget", "main")

	// The build opens the train pull request for the batch of two.
	if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
		t.Fatalf("build: %v", err)
	}
	if s := c.trainPRSessionFor(key); s == nil || len(s.Members) != 2 {
		t.Fatalf("session = %+v, want the batch of two", s)
	}

	// The batch goes red on the combined tree and is bisected to the
	// front member alone, which remembers the red batch and its check.
	if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
		t.Fatalf("bisect: %v", err)
	}
	s := c.trainPRSessionFor(key)
	if s == nil || len(s.Members) != 1 || s.Members[0].PR != 10 {
		t.Fatalf("session = %+v, want the bisected half carrying only #10", s)
	}
	if len(s.BisectFrom) != 2 || s.BisectCheck != "ci" {
		t.Fatalf("session bisect memory = %+v, want the red batch of two and the failing check", s)
	}

	// The half passes and merges: the other member is the culprit, found
	// without another build — no train pull request carries it again.
	trainRed = false
	reason, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front)
	if err != nil {
		t.Fatalf("merge reconcile: %v", err)
	}
	if !strings.HasPrefix(reason, "train-pr:merged#") {
		t.Fatalf("reason = %q, want the green half merged", reason)
	}
	v, ok := c.mergeTrainVerdictFor(stageLaneSelf, "acme", "widget", 11, trainPRSHA(11))
	if !ok || !v.blocked || v.reason != "required-check-failing:ci" {
		t.Fatalf("culprit verdict for #11 = %+v, want required-check-failing:ci and blocked", v)
	}
	comments := trainPRCommentOn(fake, 11)
	if len(comments) != 1 || !strings.Contains(comments[0], "`ci`") {
		t.Fatalf("comments on the culprit = %q, want one naming the failing check", comments)
	}
	if s := c.trainPRSessionFor(key); s != nil {
		t.Fatalf("session = %+v, want none: the culprit was found without another build", s)
	}
}

func TestTrainPRSingletonCulpritIsToldTheFailingCheck(t *testing.T) {
	c, fake, plan, front, _ := trainPRReconcileFixture(t, trainPRRed, 10, 11, 12)
	// Bisect one: the batch of three halves to 10, 11; bisect two: the
	// half halves to the singleton 10; bisect three: the singleton fails
	// alone and is the culprit.
	for i := 0; i < 3; i++ {
		if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
			t.Fatalf("bisect %d: %v", i+1, err)
		}
	}
	comments := trainPRCommentOn(fake, 10)
	if len(comments) != 1 || !strings.Contains(comments[0], "`ci`") {
		t.Fatalf("comments on the culprit = %q, want one naming the failing check", comments)
	}
	v, ok := c.mergeTrainVerdictFor(stageLaneSelf, "acme", "widget", 10, trainPRSHA(10))
	if !ok || !v.blocked || !strings.HasPrefix(v.reason, "required-check-failing:") {
		t.Fatalf("culprit verdict = %+v, want required-check-failing and blocked", v)
	}
}

func TestTrainPRBuildWearsTheTideHoldLabel(t *testing.T) {
	_, fake, _, _, number := trainPRReconcileFixture(t, trainPRGreen, 10, 11, 12)

	if !trainPRWearsTideHold(fake, number) {
		t.Fatalf("label calls = %+v, want the tide hold on the train pull request #%d", fake.labelAdds, number)
	}
	for _, n := range []int{10, 11, 12} {
		if !trainPRWearsTideHold(fake, n) {
			t.Fatalf("label calls = %+v, want the tide hold on member #%d", fake.labelAdds, n)
		}
	}
}
