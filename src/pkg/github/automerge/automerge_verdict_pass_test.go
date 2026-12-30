package automerge

import (
	"context"
	"testing"
	"time"
)

// hivecommons/hive#28109: a pull request whose review just finished is
// evaluated at once, not after the pass that is running. Here the regular loop
// never gets to run a pass at all, and only the named pull request is touched.
func TestAFinishedReviewIsSweptBesideABusyLoop(t *testing.T) {
	var merged []int
	src := newFakePRSource("acme/widget", greenCachedPR(11), greenCachedPR(12))
	src.ready = make(chan struct{}) // never closed: the regular loop stays busy
	c, rc := newCachedSweepEngine(t, src, greenAPIPRs(11, 12), &merged)
	c.sweepFloor, c.verdictPassSettle = time.Hour, time.Millisecond
	verdicts := NewSweepTrigger(nil)
	c.integrationOptions.OpenPRs, c.integrationOptions.VerdictTrigger = src, verdicts

	ctx, cancel := context.WithCancel(context.Background())
	done := c.StartSelfAuthoredAutoMergeSweep(ctx, 3, true, nil)
	verdicts.NotifyPullRequests("acme/widget", 12)
	waitFor(t, "the verdict pass", func() bool { return rc.get("PUT /repos/acme/widget/pulls/12/merge") == 1 })
	if got := rc.get("GET /repos/acme/widget/pulls/11"); got != 0 {
		t.Errorf("the verdict pass for PR 12 read PR 11 %d times", got)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the sweep did not stop with its verdict passes")
	}
}

// A verdict pass merges only what a regular pass would: a red head stays.
func TestAVerdictPassKeepsEveryGate(t *testing.T) {
	var merged []int
	red := greenAPIPRs(12)
	red[0].statusState, red[0].checkConclusion = "failure", "failure"
	src := newFakePRSource("acme/widget", greenCachedPR(12))
	src.ready = make(chan struct{})
	c, rc := newCachedSweepEngine(t, src, red, &merged)
	c.verdictPassSettle = time.Millisecond
	verdicts := NewSweepTrigger(nil)
	c.integrationOptions.OpenPRs, c.integrationOptions.VerdictTrigger = src, verdicts

	ctx, cancel := context.WithCancel(context.Background())
	done := c.StartSelfAuthoredAutoMergeSweep(ctx, 3, true, nil)
	verdicts.NotifyPullRequests("acme/widget", 12)
	waitFor(t, "the verdict pass to read the pull request", func() bool { return rc.get("GET /repos/acme/widget/pulls/12") >= 1 })
	// The next notice is taken only once the first pass has ended.
	verdicts.NotifyPullRequests("acme/widget", 12)
	waitFor(t, "the first verdict pass to end", func() bool { return verdicts.Pending() == 0 })
	cancel()
	<-done
	if got := rc.get("PUT /repos/acme/widget/pulls/12/merge"); got != 0 {
		t.Fatalf("a red head was merged %d times", got)
	}
}
