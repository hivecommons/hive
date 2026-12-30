package automerge

import (
	"bytes"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	hgithub "github.com/hivecommons/hive/pkg/github"
)

// holdWidgetGuardBriefly frees the guard after a moment, and before the test
// ends.
func holdWidgetGuardBriefly(t *testing.T, c *Engine) {
	t.Helper()
	release, freed := holdWidgetGuard(t, c), make(chan struct{})
	time.AfterFunc(laneGuardTestHold, func() { release(); close(freed) })
	t.Cleanup(func() { <-freed })
}

// hivecommons/hive#28301: only the front of a ready batch builds the train,
// so it waits for a merge guard another lane holds for a moment. The lane's
// own waiting time is spent in every case here.
func TestTrainPRFrontWaitsForABusyMergeGuard(t *testing.T) {
	for name, tc := range map[string]struct {
		number int
		open   bool
		waits  bool
	}{
		"the front of a batch":    {number: 1, waits: true},
		"a member behind it":      {number: 2},
		"the front, a train open": {number: 1, open: true},
	} {
		t.Run(name, func(t *testing.T) {
			_, srv := newPreparationAPI(t)
			c := preparationEngine(srv.URL, NewBasePreparationStore(""))
			c.trainPullRequestPolicy = func() TrainPullRequestPolicy { return TrainPullRequestPolicy{Enabled: true} }
			c.preparationOwnerLeaseWait, c.preparationOwnerLeasePoll = laneGuardTestWait, laneGuardTestPoll
			if tc.open {
				c.trainPRSetSession(trainPRSessionKey("acme", "widget", "main"), &trainPRSession{Number: 7, Base: "main"})
			}
			plan, _ := trainPRPlanFixture(1, 2)
			holdWidgetGuardBriefly(t, c)
			_, release, err := c.acquireDestinationMerge(trainPRContext(plan, tc.number), "acme", "widget", tc.number)
			if release != nil {
				release()
			}
			if tc.waits && err != nil {
				t.Fatalf("the front gave up: %v", err)
			}
			if !tc.waits && !errors.Is(err, hgithub.ErrDestinationMergeBusy) {
				t.Fatalf("err = %v, want busy at once", err)
			}
		})
	}
}

func TestTrainPRCheckWaitsForABusyMergeGuard(t *testing.T) {
	c, fake, plan, front, number := trainPRReconcileFixture(t, trainPRGreen, 10, 11)
	c.preparationOwnerLeaseWait, c.preparationOwnerLeasePoll = laneGuardTestWait, laneGuardTestPoll
	c.trainPRTouchSession(trainPRSessionKey("acme", "widget", "main"), number, time.Now().Add(-time.Hour))
	holdWidgetGuardBriefly(t, c)
	c.driveTrainPRs(t.Context(), plan, []*gh.PullRequest{front})
	if !slices.Contains(fake.merged, number) {
		t.Fatalf("merged = %v, want the green train landed once the guard was free", fake.merged)
	}
}

// The pass line of 22:05:35Z named a refresh slot the front did not wait for.
func TestTrainPRPassLogNamesTheBusyGuard(t *testing.T) {
	c, _, prs := trainPRSeatFixture(t, true)
	var logs bytes.Buffer
	c.logger = slog.New(slog.NewTextHandler(&logs, nil))
	for _, n := range []int{60, 61} {
		c.noteMergeTrainOutcome(stageLaneTrusted, "acme", "widget", n, prs[n-60].GetHead().GetSHA(), basePreparationSlotsInUse)
	}
	c.noteMergeTrainOutcome(stageLaneTrusted, "acme", "widget", 60, "sha60", basePreparationMergeGuard)
	c.logTrainPRPass(trainPRSeatPlan(c, prs), prs)
	if !strings.Contains(logs.String(), "the merge guard was busy at its turn") {
		t.Fatalf("the line hides the guard:\n%s", logs.String())
	}
	// The next look at the head clears it.
	logs.Reset()
	c.noteMergeTrainOutcome(stageLaneTrusted, "acme", "widget", 60, "sha60", basePreparationSlotsInUse)
	c.logTrainPRPass(trainPRSeatPlan(c, prs), prs)
	if strings.Contains(logs.String(), "merge guard") {
		t.Fatalf("the line still names the guard:\n%s", logs.String())
	}
}

// GitHub marked the members of the first train merged one to three seconds
// after it landed, and their merges went unrecorded.
func TestTrainPRRecordsMembersGitHubMarksLate(t *testing.T) {
	land := func(t *testing.T, lateReads int, wait time.Duration) (*trainPRFake, string) {
		t.Helper()
		c, fake, plan, front, _ := trainPRReconcileFixture(t, trainPRGreen, 10, 11)
		var logs bytes.Buffer
		c.logger = slog.New(slog.NewTextHandler(&logs, nil))
		c.trainPRMarkWait, c.trainPRMarkPoll = wait, time.Millisecond
		fake.markAfter = lateReads
		if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
			t.Fatal(err)
		}
		slices.Sort(fake.audits)
		return fake, logs.String()
	}
	if fake, _ := land(t, 5, laneGuardTestWait); !slices.Equal(fake.audits, []string{"10:merge", "11:merge"}) {
		t.Fatalf("audits = %v, want each member once", fake.audits)
	}
	fake, logs := land(t, 1<<30, laneGuardTestHold)
	if len(fake.audits) != 0 || !strings.Contains(logs, "GitHub has not marked members merged") {
		t.Fatalf("audits = %v, want none and a warning:\n%s", fake.audits, logs)
	}
}
