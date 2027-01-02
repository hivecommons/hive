package github

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/writeback"
)

// mutationReportBody renders the mutation advisory workflow's finding report
// for head with surviving mutants (src/scripts/mutation-report.sh).
func mutationReportBody(head string, surviving int) string {
	return fmt.Sprintf("%s\n### Mutation testing\n\nHead `%s`.\n\ngremlins found **%d surviving mutant(s)** in changed files: the code ran under tests, but changing it did not fail any test.\n",
		mutationReportMarker, head, surviving)
}

// mutationKilledReportBody renders the workflow's green report: every mutant
// at head was killed.
func mutationKilledReportBody(head string) string {
	return fmt.Sprintf("%s\n### Mutation testing\n\nHead `%s`.\n\nAll 12 mutant(s) in changed files were killed.\n\n_Verdict: `pass` (#17349)._\n",
		mutationReportMarker, head)
}

func TestMutationSurvivorsAtHead(t *testing.T) {
	head := "0123456789abcdef0123456789abcdef01234567"
	for _, tc := range []struct {
		name       string
		body       string
		head       string
		wantCount  int
		wantAtHead bool
	}{
		{"finding report at the head", mutationReportBody(head, 6), head, 6, true},
		{"killed report counts as zero", mutationKilledReportBody(head), head, 0, true},
		{"abbreviated head is not exact", mutationReportBody(head[:10], 6), head, 0, false},
		{"report for an older head", mutationReportBody("ffffffffffffffffffffffffffffffffffffffff", 6), head, 0, false},
		{"pass note names no head", mutationReportMarker + "\n### Mutation testing\n\n✅ Resolved: no surviving or uncovered mutants in changed files on the current head.\n", head, 0, false},
		{"budget ran out", mutationReportMarker + "\nHead `" + head + "`.\n\n⏱️ **The 600s mutation budget ran out**, so 2 package(s) were not fully mutated.\n\ngremlins found **1 surviving mutant(s)** in changed files.\n", head, 0, false},
		{"errored package", mutationReportMarker + "\nHead `" + head + "`.\n\n❌ **gremlins did not produce a report for 1 package(s)**.\n\ngremlins found **1 surviving mutant(s)** in changed files.\n", head, 0, false},
		{"misrouted mutants", mutationReportMarker + "\nHead `" + head + "`.\n\n⚠️ **2 mutant(s) on lines this PR added were SKIPPED**: gremlins did not recognise the diff for these files.\n\ngremlins found **1 surviving mutant(s)** in changed files.\n", head, 0, false},
		{"not a report", "Head `" + head + "`.\n\ngremlins found **6 surviving mutant(s)**.", head, 0, false},
		{"no head asked", mutationReportBody(head, 6), "", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			count, ok := mutationSurvivorsAtHead(tc.body, tc.head)
			if count != tc.wantCount || ok != tc.wantAtHead {
				t.Fatalf("mutationSurvivorsAtHead = (%d, %v), want (%d, %v)", count, ok, tc.wantCount, tc.wantAtHead)
			}
		})
	}
}

func TestDuplicateFixArbitrationBetter(t *testing.T) {
	atHead := func(mutants int) DuplicateFixArbitrationCandidate {
		return DuplicateFixArbitrationCandidate{Number: 1, Mutants: mutants, MutantsAtHead: true}
	}
	for _, tc := range []struct {
		name string
		a, b DuplicateFixArbitrationCandidate
		want bool
	}{
		{"fewer mutants wins", atHead(3), atHead(6), true},
		{"more mutants loses", atHead(6), atHead(3), false},
		{"equal mutants falls to the head", DuplicateFixArbitrationCandidate{Number: 1, Mutants: 3, MutantsAtHead: true, HeadAt: dupT0}, DuplicateFixArbitrationCandidate{Number: 2, Mutants: 3, MutantsAtHead: true, HeadAt: dupT0.Add(time.Hour)}, false},
		{"newest head wins", DuplicateFixArbitrationCandidate{Number: 1, HeadAt: dupT0.Add(time.Hour)}, DuplicateFixArbitrationCandidate{Number: 2, HeadAt: dupT0}, true},
		{"one report only does not order the pair", DuplicateFixArbitrationCandidate{Number: 1, Mutants: 0, MutantsAtHead: true, HeadAt: dupT0}, DuplicateFixArbitrationCandidate{Number: 2, HeadAt: dupT0.Add(time.Hour)}, false},
		// b's head date could not be read, so a's newer head cannot order the
		// pair either: the pick falls to creation, where b's earlier opening
		// wins.
		{"one undated head falls to creation", DuplicateFixArbitrationCandidate{Number: 1, HeadAt: dupT0.Add(time.Hour), CreatedAt: dupT0.Add(time.Hour)}, DuplicateFixArbitrationCandidate{Number: 2, CreatedAt: dupT0}, false},
		{"earliest opened wins", DuplicateFixArbitrationCandidate{Number: 1, CreatedAt: dupT0}, DuplicateFixArbitrationCandidate{Number: 2, CreatedAt: dupT0.Add(time.Minute)}, true},
		{"full tie falls to the number", DuplicateFixArbitrationCandidate{Number: 2}, DuplicateFixArbitrationCandidate{Number: 1}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := DuplicateFixArbitrationBetter(tc.a, tc.b); got != tc.want {
				t.Fatalf("DuplicateFixArbitrationBetter(a=%+v, b=%+v) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

func TestDuplicateFixMutualHoldCycle(t *testing.T) {
	for _, tc := range []struct {
		name   string
		behind map[int]int
		want   []int
	}{
		{"pair", map[int]int{10: 20, 20: 10}, []int{10, 20}},
		{"three cycle", map[int]int{10: 20, 20: 30, 30: 10}, []int{10, 20, 30}},
		{"no cycle, one settles behind a keeper", map[int]int{10: 20}, nil},
		{"no cycle, chain", map[int]int{10: 20, 20: 30}, nil},
		{"empty", map[int]int{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := duplicateFixMutualHoldCycle(tc.behind)
			if tc.want == nil {
				if got != nil {
					t.Fatalf("cycle = %v, want none", got)
				}
				return
			}
			if len(got) != len(tc.want) {
				t.Fatalf("cycle = %v, want %v", got, tc.want)
			}
			for _, n := range tc.want {
				if !containsInt(got, n) {
					t.Fatalf("cycle = %v, want %v to be a member", got, n)
				}
			}
		})
	}
}

func containsInt(ns []int, want int) bool {
	for _, n := range ns {
		if n == want {
			return true
		}
	}
	return false
}

// hivecommons/hive#29523: a PR the sweep already settled behind another
// member of the line must not win the readiness pick on a later pass. The
// pick's signals flap, and re-picking the settled loser flipped the
// settlement — the old keeper got its own superseded notice and the pair
// deadlocked (#29416/#29427). On the parent commit this test closes #10 as
// a duplicate of the PR it had kept.
func TestSweepDuplicateFixPRs_SettledLoserNotRepicked(t *testing.T) {
	srv, obs := dupFixServer(t, []dupFixPR{
		{Number: 10, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "red"},
		// The readier PR (green, mergeable), already settled behind #10 by
		// an earlier pass: the sweep's own relay notice naming #10.
		{Number: 20, Body: "Fixes #1", Author: "kellyaa", CreatedAt: dupT0.Add(time.Hour), UpdatedAt: dupT0.Add(time.Hour), Checks: "green", Mergeable: true,
			Comments: []dupFixComment{{Body: RenderDuplicateFixRelayComment(10, 1), CreatedAt: dupT0.Add(90 * time.Minute)}}},
	}, "open")
	defer srv.Close()
	c, rec := newSupersessionTestClient(t, srv, "o", "r")
	c.SetRelayKnownFunc(func(login string) bool { return login == "kellyaa" })

	run := func() *DuplicateFixSweepResult {
		t.Helper()
		res, err := c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{Now: dupNow})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	res := run()
	if res.Actions() != 0 || len(obs.closed) != 0 || len(parkedPRs(rec)) != 0 {
		t.Fatalf("res=%+v closed=%v parked=%v, want the settled pair left alone", res, obs.closed, parkedPRs(rec))
	}
	for n, cs := range obs.comments {
		if len(cs) != 0 {
			t.Fatalf("comments posted on %d = %v, want none: the pick must not flip the settlement", n, cs)
		}
	}
	if len(obs.edits) != 0 {
		t.Fatalf("edits = %v, want none", obs.edits)
	}
	// A second pass is equally quiet.
	if res := run(); res.Actions() != 0 || len(obs.closed) != 0 {
		t.Fatalf("second sweep res=%+v closed=%v, want no further writes", res, obs.closed)
	}
}

// hivecommons/hive#29523 section 2: the mutual hold itself. Two relay PRs
// each carry the sweep's superseded notice naming the other; the automatic
// arbitration keeps the one with fewer surviving mutation mutants at its
// latest head as the vehicle, rewrites the vehicle's notice to a released
// flavour that names no keeper, and leaves the loser's pointer exactly as
// it is. On the parent commit nothing happens: no keeper can be picked and
// neither notice owes a close.
func TestSweepDuplicateFixPRs_ArbitratesMutualHold(t *testing.T) {
	srv, obs := dupFixServer(t, []dupFixPR{
		{Number: 10, Body: "Fixes #1", Author: "kellyaa", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green",
			Comments: []dupFixComment{
				{Body: RenderDuplicateFixRelayComment(20, 1), CreatedAt: dupT0.Add(30 * time.Minute)},
				{Author: "github-actions[bot]", Body: mutationReportBody("sha10", 6), CreatedAt: dupT0.Add(40 * time.Minute)},
			}},
		{Number: 20, Body: "Fixes #1", Author: "clubanderson", CreatedAt: dupT0.Add(37 * time.Minute), UpdatedAt: dupT0.Add(37 * time.Minute), Checks: "green",
			Comments: []dupFixComment{
				{Body: RenderDuplicateFixRelayComment(10, 1), CreatedAt: dupT0.Add(60 * time.Minute)},
				{Author: "github-actions[bot]", Body: mutationReportBody("sha20", 3), CreatedAt: dupT0.Add(70 * time.Minute)},
			}},
	}, "open")
	defer srv.Close()
	c, rec := newSupersessionTestClient(t, srv, "o", "r")
	c.SetRelayKnownFunc(func(login string) bool { return login == "kellyaa" || login == "clubanderson" })
	c.SetWritebackGate(writeback.New(writeback.Config{}, writeback.Deps{
		LevelFor:   func(string) int { return 4 },
		RepoListed: func(string) bool { return true },
		Now:        dupNow,
	}, filepath.Join(t.TempDir(), "writeback.json")))

	res, err := c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{Now: dupNow})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Arbitrated) != 1 || res.Arbitrated[0].Number != 20 || res.Arbitrated[0].KeeperPR != 20 ||
		res.Arbitrated[0].Reason != "mutual-hold-arbitration:20" || res.Arbitrated[0].Issue != 1 {
		t.Fatalf("arbitrated = %+v, want one event: #20 kept as the vehicle (3 vs 6 mutants)", res.Arbitrated)
	}
	if len(res.Closed) != 0 || len(res.Commented) != 0 || len(res.Escalated) != 0 || len(obs.closed) != 0 || len(parkedPRs(rec)) != 0 {
		t.Fatalf("res=%+v closed=%v parked=%v, want the arbitration and nothing else", res, obs.closed, parkedPRs(rec))
	}
	// Exactly one notice rewritten: the vehicle's. The loser already points
	// at the vehicle, so its notice is untouched.
	vehicleEdit, ok := obs.edits[20*10000+1]
	if !ok || len(obs.edits) != 1 {
		t.Fatalf("edits = %v, want exactly the vehicle's notice rewritten", obs.edits)
	}
	if !strings.Contains(vehicleEdit, "Mutual-hold arbitration") || !strings.Contains(vehicleEdit, "kept THIS PR as the vehicle") ||
		!strings.Contains(vehicleEdit, "3 vs 6") || !strings.Contains(vehicleEdit, "#10") {
		t.Fatalf("released notice = %q", vehicleEdit)
	}
	// The released flavour must settle nothing: no superseded opener, no
	// escalation keeper phrase.
	if m := duplicateFixSupersededByRe.FindStringSubmatch(vehicleEdit); m != nil {
		t.Fatalf("released notice settles the vehicle behind #%s: %q", m[1], vehicleEdit)
	}
	if k := duplicateFixEscalationKeeper(vehicleEdit); k != 0 {
		t.Fatalf("released notice reads as an escalation naming #%d: %q", k, vehicleEdit)
	}
	// The settlement read agrees: the vehicle is released, the loser stays
	// behind it with its pointer.
	if keeper, superseded, err := c.DuplicateFixSupersededBy(context.Background(), "o", "r", 20); err != nil || keeper != 0 || superseded {
		t.Fatalf("vehicle settlement = (%d, %v, %v), want released", keeper, superseded, err)
	}
	if keeper, superseded, err := c.DuplicateFixSupersededBy(context.Background(), "o", "r", 10); err != nil || keeper != 20 || !superseded {
		t.Fatalf("loser settlement = (%d, %v, %v), want behind the vehicle #20", keeper, superseded, err)
	}
	// A second pass is quiet: the vehicle is an ordinary keeper now and the
	// loser's notice still stands.
	res, err = c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{Now: dupNow})
	if err != nil {
		t.Fatal(err)
	}
	if res.Actions() != 0 || len(obs.edits) != 1 || len(obs.closed) != 0 {
		t.Fatalf("second sweep res=%+v edits=%d closed=%v, want no further writes", res, len(obs.edits), obs.closed)
	}
}

// A ready PR without a notice cannot hide the cycle. Without usable
// mutation reports, the cycle winner is the member with the newest head.
func TestSweepDuplicateFixPRs_MutualHoldWithReadyOutsiderUsesNewestHead(t *testing.T) {
	srv, obs := dupFixServer(t, []dupFixPR{
		// Opened later and pushed later, so the newest-head rule keeps it;
		// the earliest-opened rule would keep #20 instead.
		{Number: 10, Body: "Fixes #1", Author: "kellyaa", CreatedAt: dupT0.Add(2 * time.Hour), UpdatedAt: dupT0.Add(2 * time.Hour), Checks: "green", HeadAt: dupT0.Add(3 * time.Hour),
			Comments: []dupFixComment{{Body: RenderDuplicateFixRelayComment(20, 1), CreatedAt: dupT0.Add(30 * time.Minute)}}},
		{Number: 20, Body: "Fixes #1", Author: "clubanderson", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green", HeadAt: dupT0.Add(time.Hour),
			Comments: []dupFixComment{{Body: RenderDuplicateFixRelayComment(10, 1), CreatedAt: dupT0.Add(60 * time.Minute)}}},
		{Number: 30, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green", Mergeable: true},
	}, "open")
	defer srv.Close()
	c, _ := newSupersessionTestClient(t, srv, "o", "r")
	c.SetRelayKnownFunc(func(login string) bool { return login == "kellyaa" || login == "clubanderson" })

	res, err := c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{Now: dupNow})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Arbitrated) != 1 || res.Arbitrated[0].Number != 10 || res.Arbitrated[0].KeeperPR != 10 {
		t.Fatalf("arbitrated = %+v, want #10 kept as the vehicle by its newer head", res.Arbitrated)
	}
	if _, ok := obs.edits[10*10000+1]; !ok || len(obs.edits) != 1 {
		t.Fatalf("edits = %v, want exactly #10's notice rewritten", obs.edits)
	}
}

// A cycle of three: the member whose notice names a loser rather than the
// vehicle is re-pointed at the vehicle, so every loser ends up behind the
// one PR that can merge.
func TestSweepDuplicateFixPRs_MutualHoldThreeCycleRepointsStrayLoser(t *testing.T) {
	srv, obs := dupFixServer(t, []dupFixPR{
		{Number: 10, Body: "Fixes #1", Author: "kellyaa", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green",
			Comments: []dupFixComment{
				{Body: RenderDuplicateFixRelayComment(20, 1), CreatedAt: dupT0.Add(30 * time.Minute)},
				{Author: "github-actions[bot]", Body: mutationReportBody("sha10", 5), CreatedAt: dupT0.Add(35 * time.Minute)},
			}},
		{Number: 20, Body: "Fixes #1", Author: "clubanderson", CreatedAt: dupT0.Add(10 * time.Minute), UpdatedAt: dupT0.Add(10 * time.Minute), Checks: "green",
			Comments: []dupFixComment{
				{Body: RenderDuplicateFixRelayComment(30, 1), CreatedAt: dupT0.Add(40 * time.Minute)},
				{Author: "github-actions[bot]", Body: mutationKilledReportBody("sha20"), CreatedAt: dupT0.Add(45 * time.Minute)},
			}},
		{Number: 30, Body: "Fixes #1", Author: "odttlnt", CreatedAt: dupT0.Add(20 * time.Minute), UpdatedAt: dupT0.Add(20 * time.Minute), Checks: "green",
			Comments: []dupFixComment{
				{Body: RenderDuplicateFixRelayComment(10, 1), CreatedAt: dupT0.Add(50 * time.Minute)},
				{Author: "github-actions[bot]", Body: mutationReportBody("sha30", 4), CreatedAt: dupT0.Add(55 * time.Minute)},
			}},
	}, "open")
	defer srv.Close()
	c, _ := newSupersessionTestClient(t, srv, "o", "r")
	c.SetRelayKnownFunc(func(login string) bool { return login == "kellyaa" || login == "clubanderson" || login == "odttlnt" })

	res, err := c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{Now: dupNow})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Arbitrated) != 2 {
		t.Fatalf("arbitrated = %+v, want two events: the release and the re-point", res.Arbitrated)
	}
	// #20 (every mutant killed) is the vehicle: its notice is released.
	release, ok := obs.edits[20*10000+1]
	if !ok {
		t.Fatalf("edits = %v, want #20's notice released", obs.edits)
	}
	if !strings.Contains(release, "Mutual-hold arbitration") || !strings.Contains(release, "#10, #30") {
		t.Fatalf("released notice = %q", release)
	}
	// #10 already names the vehicle, so its notice stands. #30 named #10 and
	// is re-pointed at the vehicle.
	repoint, ok := obs.edits[30*10000+1]
	if !ok || len(obs.edits) != 2 {
		t.Fatalf("edits = %v, want #30's notice re-pointed and nothing else", obs.edits)
	}
	if !strings.Contains(repoint, "Superseded by #20 (fix for #1)") || !strings.Contains(repoint, "re-pointed this notice at #20") {
		t.Fatalf("re-pointed notice = %q", repoint)
	}
	for _, ev := range res.Arbitrated {
		if ev.KeeperPR != 20 {
			t.Fatalf("event %+v names the wrong vehicle", ev)
		}
	}
}

func TestSweepDuplicateFixPRs_ReleasedVehicleCanLoseLaterPick(t *testing.T) {
	release := renderDuplicateFixArbitrationReleaseComment(10, 1, []int{20}, DuplicateFixArbitrationCandidate{}, DuplicateFixArbitrationCandidate{})
	srv, obs := dupFixServer(t, []dupFixPR{
		{Number: 10, Body: "Fixes #1", Author: "kellyaa", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "red",
			Comments: []dupFixComment{{Body: release, CreatedAt: dupT0.Add(time.Minute)}}},
		{Number: 30, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green", Mergeable: true},
	}, "open")
	defer srv.Close()
	c, _ := newSupersessionTestClient(t, srv, "o", "r")
	c.SetRelayKnownFunc(func(login string) bool { return login == "kellyaa" })

	if _, err := c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{Now: dupNow}); err != nil {
		t.Fatal(err)
	}
	if got := duplicateFixAnnouncedKeeper(obs.edits[10*10000+1]); got != 30 || len(obs.comments[10]) != 0 {
		t.Fatalf("keeper = #%d, new comments = %v, want the existing notice updated to #30", got, obs.comments[10])
	}
}
