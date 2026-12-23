package github

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

// Tests for hivecommons/hive#26367 on top of the sweep's fake forge
// (dupFixServer): who survives, who is closed, held or left alone.

const dupWorkerFooter = "\n\n---\n🐝 **Hive Agent**: `scanner` | **SHA:** `abc1234`"

func dupOwner(login string) bool { return login == "owner" }

func dupSweep(t *testing.T, c *Client, opts DuplicateFixSweepOptions) (*DuplicateFixSweepResult, error) {
	t.Helper()
	opts.IsOwner = dupOwner
	c.InvalidateOpenPRLinks("")
	return c.SweepDuplicateFixPRs(context.Background(), opts)
}

func TestPickDuplicateFixSurvivor(t *testing.T) {
	older := DuplicateFixCandidate{Number: 1, CreatedAt: dupT0, Checks: DuplicateFixChecksPending}
	newer := DuplicateFixCandidate{Number: 2, CreatedAt: dupT0.Add(time.Minute), Checks: DuplicateFixChecksPending}
	with := func(c DuplicateFixCandidate, edit func(*DuplicateFixCandidate)) DuplicateFixCandidate {
		edit(&c)
		return c
	}
	greenOlder := with(older, func(c *DuplicateFixCandidate) { c.Checks = DuplicateFixChecksGreen })
	for _, tc := range []struct {
		name string
		a, b DuplicateFixCandidate
		want int
	}{
		{"older wins when equal", older, newer, 1},
		{"merge labels beat green", greenOlder, with(newer, func(c *DuplicateFixCandidate) { c.MergeLabels = true }), 2},
		{"approved verdict beats green", greenOlder, with(newer, func(c *DuplicateFixCandidate) { c.Approved = true }), 2},
		{"green beats pending", older, with(newer, func(c *DuplicateFixCandidate) { c.Checks = DuplicateFixChecksGreen }), 2},
		{"green and mergeable beats green and conflicting", with(greenOlder, func(c *DuplicateFixCandidate) { c.Conflicting = true }), with(newer, func(c *DuplicateFixCandidate) { c.Checks = DuplicateFixChecksGreen }), 2},
		{"pending beats red", with(older, func(c *DuplicateFixCandidate) { c.Checks = DuplicateFixChecksRed }), newer, 2},
		{"more issues closed beats older", older, with(newer, func(c *DuplicateFixCandidate) { c.ClosedIssues = 2 }), 2},
		{"more files beats older", older, with(newer, func(c *DuplicateFixCandidate) { c.ChangedFiles = 3 }), 2},
		{"a PR already told to yield never takes over", with(older, func(c *DuplicateFixCandidate) { c.Checks = DuplicateFixChecksRed }), with(newer, func(c *DuplicateFixCandidate) { c.Yielded, c.MergeLabels = true, true }), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, order := range [][]DuplicateFixCandidate{{tc.a, tc.b}, {tc.b, tc.a}} {
				if got := PickDuplicateFixSurvivor(order); got != tc.want {
					t.Fatalf("survivor = %d, want %d", got, tc.want)
				}
			}
		})
	}
	if PickDuplicateFixSurvivor(nil) != 0 {
		t.Fatal("no candidates must pick nobody")
	}
}

// #26138 and #26161: the comment landed, the write after it was refused, and
// every later sweep took the comment for a finished close.
func TestSweepDuplicateFixPRs_AnnouncedCloseIsRetriedUntilClosed(t *testing.T) {
	srv, obs := dupFixServer(t, []dupFixPR{
		{Number: 10, Body: "Fixes #1", Author: "owner", CreatedAt: dupT0, Checks: "pending"},
		{Number: 20, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0.Add(time.Minute), Checks: "pending"},
	}, "open")
	defer srv.Close()
	obs.failClose = 1
	c, _ := newSupersessionTestClient(t, srv, "o", "r")
	if _, err := dupSweep(t, c, DuplicateFixSweepOptions{}); err == nil {
		t.Fatal("the refused close must surface")
	}
	if len(obs.closed) != 0 || len(obs.comments[20]) != 1 {
		t.Fatalf("closed=%v comments=%v", obs.closed, obs.comments[20])
	}
	res, err := dupSweep(t, c, DuplicateFixSweepOptions{})
	if err != nil || len(res.Closed) != 1 {
		t.Fatalf("res=%+v err=%v, want the owed close carried out", res, err)
	}
	if !slices.Equal(obs.closed, []int{20}) || len(obs.comments[20]) != 1 {
		t.Fatalf("closed=%v comments=%v, want one close and no second comment", obs.closed, obs.comments[20])
	}
}

func TestSweepDuplicateFixPRs_RefusedLabelDoesNotStopTheClose(t *testing.T) {
	srv, obs := dupFixServer(t, []dupFixPR{
		{Number: 10, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0, Checks: "green"},
		{Number: 20, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0.Add(time.Minute), Checks: "green"},
	}, "open")
	defer srv.Close()
	obs.failLabels = 1
	c, _ := newSupersessionTestClient(t, srv, "o", "r")
	res, err := dupSweep(t, c, DuplicateFixSweepOptions{})
	if err != nil || len(res.Closed) != 1 || !slices.Equal(obs.closed, []int{20}) {
		t.Fatalf("res=%+v err=%v closed=%v", res, err, obs.closed)
	}
}

func TestSweepDuplicateFixPRs_ReopenedDuplicateIsLeftAlone(t *testing.T) {
	srv, obs := dupFixServer(t, []dupFixPR{
		{Number: 10, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0, Checks: "green"},
		{Number: 20, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0.Add(time.Minute), Checks: "green",
			Comments: []string{RenderDuplicateFixNotice(10, 1, DuplicateFixActionClosed)}, Events: []string{"closed", "reopened"}},
	}, "open")
	defer srv.Close()
	c, _ := newSupersessionTestClient(t, srv, "o", "r")
	res, err := dupSweep(t, c, DuplicateFixSweepOptions{})
	if err != nil || res.Actions() != 0 || len(obs.closed) != 0 {
		t.Fatalf("res=%+v err=%v closed=%v, want the person's reopen to stand", res, err, obs.closed)
	}
}

func TestSweepDuplicateFixPRs_RedEarlierAppPRYieldsToGreenLater(t *testing.T) {
	srv, obs := dupFixServer(t, []dupFixPR{
		{Number: 10, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0, Checks: "red"},
		{Number: 20, Body: "Fixes #1", Author: "owner", CreatedAt: dupT0.Add(time.Minute), Checks: "green"},
	}, "open")
	defer srv.Close()
	c, rec := newSupersessionTestClient(t, srv, "o", "r")
	res, err := dupSweep(t, c, DuplicateFixSweepOptions{})
	if err != nil || len(res.Closed) != 1 || !slices.Equal(obs.closed, []int{10}) || len(parkedPRs(rec)) != 0 {
		t.Fatalf("res=%+v err=%v closed=%v parked=%v, want #10 closed and nobody asked", res, err, obs.closed, parkedPRs(rec))
	}
}

// One login, three authors: the App's PR is closed, the owner's worker is held
// by default and closed on opt-in, and nobody else's PR is ever closed.
func TestSweepDuplicateFixPRs_CloseDependsOnAuthor(t *testing.T) {
	for _, tc := range []struct {
		name, author, body string
		labels             []string
		closeWorkers       bool
		want               string
	}{
		{"app", "hive-app[bot]", "Fixes #1", nil, false, DuplicateFixActionClosed},
		{"owner worker, default", "owner", "Fixes #1" + dupWorkerFooter, nil, false, DuplicateFixActionHeld},
		{"owner worker, close", "owner", "Fixes #1" + dupWorkerFooter, nil, true, DuplicateFixActionClosed},
		{"owner by hand", "owner", "Fixes #1", nil, true, DuplicateFixActionCommented},
		{"owner by hand, labelled", "owner", "Fixes #1" + dupWorkerFooter, []string{"author/human"}, true, DuplicateFixActionCommented},
		{"another person", "alice", "Fixes #1", nil, true, DuplicateFixActionCommented},
		{"another person's worker", "alice", "Fixes #1" + dupWorkerFooter, []string{"author/clanker"}, true, DuplicateFixActionHeld},
		{"another bot", "renovate[bot]", "Fixes #1", nil, true, DuplicateFixActionCommented},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, obs := dupFixServer(t, []dupFixPR{
				{Number: 10, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0, Checks: "green"},
				{Number: 20, Body: tc.body, Author: tc.author, Labels: tc.labels, CreatedAt: dupT0.Add(time.Minute), Checks: "green"},
			}, "open")
			defer srv.Close()
			c, _ := newSupersessionTestClient(t, srv, "o", "r")
			var got []string
			_, err := dupSweep(t, c, DuplicateFixSweepOptions{CloseOwnerWorkers: tc.closeWorkers, Audit: func(e DuplicateFixEvent) { got = append(got, e.Action) }})
			if err != nil || !slices.Equal(got, []string{tc.want}) {
				t.Fatalf("actions = %v (err %v), want [%s]", got, err, tc.want)
			}
			if closed := len(obs.closed) == 1; closed != (tc.want == DuplicateFixActionClosed) {
				t.Fatalf("closed = %v for action %s", obs.closed, tc.want)
			}
			if held := slices.Contains(obs.labels[20], DuplicatePRLabel); held != (tc.want == DuplicateFixActionHeld) {
				t.Fatalf("labels = %v for action %s", obs.labels[20], tc.want)
			}
		})
	}
}

func TestSweepDuplicateFixPRs_HoldReleasedWhenSurvivorIsGone(t *testing.T) {
	srv, obs := dupFixServer(t, []dupFixPR{
		{Number: 20, Body: "Fixes #1" + dupWorkerFooter, Author: "owner", Labels: []string{DuplicatePRLabel}, CreatedAt: dupT0, Checks: "green"},
	}, "open")
	defer srv.Close()
	c, _ := newSupersessionTestClient(t, srv, "o", "r")
	res, err := dupSweep(t, c, DuplicateFixSweepOptions{})
	if err != nil || len(res.Released) != 1 || !slices.Equal(obs.removed[20], []string{DuplicatePRLabel}) {
		t.Fatalf("res=%+v err=%v removed=%v", res, err, obs.removed)
	}
}

func TestSweepDuplicateFixPRs_NotDuplicates(t *testing.T) {
	const app = "hive-app[bot]"
	for _, tc := range []struct {
		name          string
		first, second dupFixPR
	}{
		{"adoption pair", dupFixPR{Body: "Fixes #1"}, dupFixPR{Body: "Supersedes #10\n\nFixes #1"}},
		{"stacked by declaration", dupFixPR{Body: "Fixes #1"}, dupFixPR{Body: "Depends-on: #10\n\nFixes #1"}},
		{"stacked on the other's branch", dupFixPR{Body: "Fixes #1", Base: "main"}, dupFixPR{Body: "Fixes #1", Base: "feature/one"}},
		{"release lines", dupFixPR{Body: "Fixes #1", Base: "v5"}, dupFixPR{Body: "Fixes #1", Base: "v6"}},
		{"slices of a tracking issue", dupFixPR{Body: "Part of #1"}, dupFixPR{Body: "Part of #1"}},
		{"closing word inside code", dupFixPR{Body: "Fixes #1"}, dupFixPR{Body: "Not this: `Closes #1`"}},
		{"kept open by a person", dupFixPR{Body: "Fixes #1"}, dupFixPR{Body: "Fixes #1", Labels: []string{SupersessionKeepOpenLabel}}},
		{"held by a person", dupFixPR{Body: "Fixes #1"}, dupFixPR{Body: "Fixes #1", Labels: []string{"hold"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.first.Number, tc.first.Author, tc.first.CreatedAt, tc.first.Checks = 10, app, dupT0, "green"
			tc.second.Number, tc.second.Author, tc.second.CreatedAt, tc.second.Checks = 20, app, dupT0.Add(time.Minute), "green"
			srv, obs := dupFixServer(t, []dupFixPR{tc.first, tc.second}, "open")
			defer srv.Close()
			c, _ := newSupersessionTestClient(t, srv, "o", "r")
			res, err := dupSweep(t, c, DuplicateFixSweepOptions{CloseOwnerWorkers: true})
			if err != nil || res.Actions() != 0 || len(obs.closed) != 0 || len(obs.comments[10])+len(obs.comments[20]) != 0 {
				t.Fatalf("res=%+v err=%v closed=%v, want both left alone", res, err, obs.closed)
			}
		})
	}
}

// Whichever of the two survives, a PR that is the only fix for a second issue
// is not a duplicate (hivecommons/hive#26308).
func TestSweepDuplicateFixPRs_OnlyFixForAnotherIssueStaysOpen(t *testing.T) {
	srv, obs := dupFixServer(t, []dupFixPR{
		{Number: 10, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0, Checks: "green"},
		{Number: 20, Body: "Fixes #1\nFixes #2", Author: "hive-app[bot]", CreatedAt: dupT0.Add(time.Minute), Checks: "red"},
	}, "open")
	defer srv.Close()
	c, _ := newSupersessionTestClient(t, srv, "o", "r")
	res, err := dupSweep(t, c, DuplicateFixSweepOptions{})
	if err != nil || res.Actions() != 0 || len(obs.closed) != 0 {
		t.Fatalf("res=%+v err=%v closed=%v", res, err, obs.closed)
	}
}

func TestDuplicatePRLabelHoldsAndLeavesReviewQueue(t *testing.T) {
	if !HasHoldLabel([]string{DuplicatePRLabel}) {
		t.Fatal("a duplicate must block merge and branch refresh like a hold")
	}
	pr := PullRequest{Repo: "o/r", Number: 20, HeadSHA: "abc", Labels: []string{DuplicatePRLabel}}
	other := PullRequest{Repo: "o/r", Number: 21, HeadSHA: "def", Labels: []string{"hold"}}
	queue := BuildReviewQueue([]PullRequest{pr, other}, ReviewQueueOptions{})
	if len(queue) != 1 || queue[0].Number != 21 {
		t.Fatalf("queue = %+v, want only the ordinary held PR", queue)
	}
	if strings.TrimSpace(duplicatePRLabelDescription) == "" || len(duplicatePRLabelDescription) > 100 {
		t.Fatalf("label description must fit GitHub's 100 characters, got %d", len(duplicatePRLabelDescription))
	}
}
