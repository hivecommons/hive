package main

import (
	"bytes"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/rebasemerge"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Once the hive adopts a contributor PR in place (stage 074) the PR is the
// hive's to finish: a merge conflict or a red check on it is a fixer kick,
// with the same routing as a hive-authored PR, pushing to the PR's own
// branch. These tests pin that an adopted PR reaches ci-failing.json for
// both kinds of work — including past the sentinel alert, which is a merge
// checkpoint for a maintainer, not a repair checkpoint — while a contributor
// PR the hive did NOT adopt never becomes a push instruction.

// adoptInPlace records a live in-place adoption for repo#number in the
// shared stage store, which writeMergeEligible consults, and forgets it
// again when the test ends.
func adoptInPlace(t *testing.T, repo string, number int, head string) {
	t.Helper()
	key := stagelabels.Key(repo, number)
	store := stagelabels.Shared()
	store.Observe(key, stagelabels.AdoptedByHive, "check-failing:test")
	store.MarkAdoptedInPlace(key, head, "contributor-offline", time.Now())
	t.Cleanup(func() { store.Forget(key) })
	if rec, ok := store.Get(key); !ok || !rec.AdoptedInPlace() {
		t.Fatalf("adoption not recorded for %s", key)
	}
}

func TestClassifyMergeEligibility_AdoptedPRReachesFixerPastSentinel(t *testing.T) {
	red := github.PullRequest{Number: 13252, Author: "mendezr", FromFork: true, MaintainerCanModify: true,
		Mergeable: github.MergeableNo, MergeableState: "blocked", CIStatus: "failure",
		FailingChecks: []string{"test (rest 5/5)", "coverage"},
		Labels:        []string{"sentinel-alert", "stage/074-adopted-by-hive", "author/clanker"}}
	conflicted := github.PullRequest{Number: 13251, Author: "arteeh", FromFork: true, MaintainerCanModify: true,
		Mergeable: github.MergeableNo, MergeableState: "dirty", CIStatus: "pending",
		Labels: []string{"sentinel-alert", "needs-rebase", "stage/074-adopted-by-hive"}}
	green := github.PullRequest{Number: 13253, Author: "mendezr", FromFork: true, MaintainerCanModify: true,
		Mergeable: github.MergeableYes, MergeableState: "clean", CIStatus: "success",
		Labels: []string{"sentinel-alert", "stage/074-adopted-by-hive"}}

	cases := []struct {
		name    string
		pr      github.PullRequest
		adopted bool
		want    mergeBucket
		reason  string
	}{
		{"adopted red PR with sentinel-alert is fix work", red, true, mergeBucketFailing, "CI failing"},
		{"adopted conflicted PR with sentinel-alert is rebase work", conflicted, true, mergeBucketConflict, "rebase"},
		{"adopted green PR with sentinel-alert still does not merge", green, true, mergeBucketSkip, blockLabelSentinel},
		{"non-adopted red PR with sentinel-alert is nobody's fix work", red, false, mergeBucketSkip, blockLabelSentinel},
		{"non-adopted conflicted PR with sentinel-alert is skipped", conflicted, false, mergeBucketSkip, blockLabelSentinel},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bucket, verdict, _ := classifyMergeEligibility(tc.pr, false, "hivecommons/hive", mergeGates{adopted: tc.adopted})
			if bucket != tc.want {
				t.Fatalf("bucket = %v, want %v (verdict %+v)", bucket, tc.want, verdict)
			}
			if !strings.Contains(verdict.Reason, tc.reason) {
				t.Errorf("verdict reason %q does not mention %q", verdict.Reason, tc.reason)
			}
		})
	}
}

func TestWriteMergeEligible_AdoptedPRConflictSchedulesRebaseKick(t *testing.T) {
	const repo = "hivecommons/hive"
	adoptInPlace(t, repo, 13251, "baa0f5b")
	pr := github.PullRequest{Number: 13251, Repo: "hive", Author: "arteeh", HeadSHA: "baa0f5b",
		HeadRef: "feat/reviewer-confidence", HeadRepo: "arteeh/hive", FromFork: true, MaintainerCanModify: true,
		Mergeable: github.MergeableNo, MergeableState: "dirty", CIStatus: "pending",
		Labels: []string{"needs-rebase", "stage/074-adopted-by-hive", "author/clanker"}}

	_, failing := runWriteMergeEligible(t, []github.PullRequest{pr}, mergeEligibleInputs{org: "hivecommons"})
	if len(failing) != 1 {
		t.Fatalf("ci_failing = %+v, want the adopted conflicted PR listed once", failing)
	}
	row := failing[0]
	if !row.Conflict || row.MergeableState != "dirty" {
		t.Errorf("row = %+v, want a conflict row carrying mergeable_state=dirty", row)
	}
	if row.ReachableAction != github.ReachableActionPush {
		t.Errorf("reachable_action = %q, want push: the hive owns an adopted PR's branch", row.ReachableAction)
	}
	if row.Agent != "scanner" {
		t.Errorf("agent = %q, want the fallback fixer (scanner) for an adopted PR", row.Agent)
	}
}

func TestWriteMergeEligible_AdoptedRedPRSchedulesFixKickPastSentinel(t *testing.T) {
	const repo = "hivecommons/hive"
	adoptInPlace(t, repo, 13252, "2f270d7")
	pr := github.PullRequest{Number: 13252, Repo: "hive", Author: "mendezr", HeadSHA: "2f270d7",
		HeadRef: "feat/contribute-watch", HeadRepo: "mendezr/hive", FromFork: true, MaintainerCanModify: true,
		Mergeable: github.MergeableNo, MergeableState: "blocked", CIStatus: "failure",
		FailingChecks: []string{"test (rest 5/5)", "coverage"},
		Labels:        []string{"sentinel-alert", "stage/074-adopted-by-hive", "author/clanker"}}

	_, failing := runWriteMergeEligible(t, []github.PullRequest{pr}, mergeEligibleInputs{org: "hivecommons"})
	if len(failing) != 1 {
		t.Fatalf("ci_failing = %+v, want the adopted red PR listed once", failing)
	}
	row := failing[0]
	if row.Conflict || len(row.FailingChecks) != 2 {
		t.Errorf("row = %+v, want a red-CI row with both failing checks", row)
	}
	if row.ReachableAction != github.ReachableActionPush || row.Agent != "scanner" {
		t.Errorf("row = %+v, want a push row owned by the fallback fixer", row)
	}
	if !row.Adopted || !row.SentinelAlert {
		t.Errorf("row = %+v, want adopted=true sentinel_alert=true so the kick says fix CI but leave the label", row)
	}
}

func TestWriteMergeEligible_NonAdoptedContributorPRGetsNoHivePush(t *testing.T) {
	conflicted := github.PullRequest{Number: 13212, Repo: "hive", Author: "hanthor", HeadSHA: "3eb1016",
		HeadRef: "feat/x", HeadRepo: "hanthor/hive", FromFork: true, MaintainerCanModify: true,
		Mergeable: github.MergeableNo, MergeableState: "dirty", CIStatus: "pending",
		Labels: []string{"needs-rebase", "stage/072-returned-to-contributor"}}
	red := github.PullRequest{Number: 13213, Repo: "hive", Author: "hanthor", HeadSHA: "4eb1016",
		HeadRef: "feat/y", HeadRepo: "hanthor/hive", FromFork: true,
		Mergeable: github.MergeableNo, MergeableState: "blocked", CIStatus: "failure", FailingChecks: []string{"test"},
		Labels: []string{"stage/072-returned-to-contributor"}}
	sentinel := github.PullRequest{Number: 13214, Repo: "hive", Author: "hanthor", HeadSHA: "5eb1016",
		HeadRef: "feat/z", HeadRepo: "hanthor/hive", FromFork: true, MaintainerCanModify: true,
		Mergeable: github.MergeableNo, MergeableState: "blocked", CIStatus: "failure", FailingChecks: []string{"test"},
		Labels: []string{"sentinel-alert", "stage/072-returned-to-contributor"}}

	_, failing := runWriteMergeEligible(t, []github.PullRequest{conflicted, red, sentinel}, mergeEligibleInputs{org: "hivecommons"})
	for _, row := range failing {
		switch row.Number {
		case 13212:
			t.Errorf("conflicted contributor PR %d was filed for a rebase: %+v", row.Number, row)
		case 13214:
			t.Errorf("sentinel-alerted contributor PR %d was filed for repair: %+v", row.Number, row)
		case 13213:
			if row.ReachableAction != github.ReachableActionCommentOnly || row.Adopted {
				t.Errorf("red contributor fork PR row = %+v, want comment-only and not adopted", row)
			}
		}
	}
}

func useMemoryRebaseAttempts(t *testing.T) *rebasemerge.Attempts {
	t.Helper()
	store := rebasemerge.NewAttempts("")
	prev := rebaseAttempts
	rebaseAttempts = func() *rebasemerge.Attempts { return store }
	t.Cleanup(func() { rebaseAttempts = prev })
	return store
}

func trustedAuthorRebaseConfig() *config.Config {
	cfg := &config.Config{}
	cfg.Dashboard.AuthorizedUsers = []string{"clubanderson:owner"}
	cfg.AutoMerge.TrustedAuthors.Enabled = true
	return cfg
}

// hivecommons/hive#15103: a trusted author's PR (the operator's own
// identity, opened through a session agent) that goes dirty is the hive's
// rebase work — the trusted-author lane never rebases, so the fixer router
// must list it. Attempts are capped: the third dirty head stops the kicks.
func TestWriteMergeEligible_TrustedAuthorConflictGetsRebaseKickWithLoopGuard(t *testing.T) {
	store := useMemoryRebaseAttempts(t)
	cfg := trustedAuthorRebaseConfig()
	mk := func(head string) github.PullRequest {
		return github.PullRequest{Number: 15087, Repo: "hive", Author: "clubanderson", HeadSHA: head,
			HeadRef: "feat/decision-actions", HeadRepo: "hivecommons/hive", BaseRef: "v5",
			Mergeable: github.MergeableNo, MergeableState: "dirty", CIStatus: "pending",
			Labels: []string{"needs-rebase"}}
	}
	_, failing := runWriteMergeEligible(t, []github.PullRequest{mk("aaa1111")}, mergeEligibleInputs{org: "hivecommons", cfg: cfg})
	if len(failing) != 1 {
		t.Fatalf("ci_failing = %+v, want the trusted author's dirty PR listed once", failing)
	}
	row := failing[0]
	if !row.Conflict || !row.TrustedAuthor || row.ReachableAction != github.ReachableActionPush || row.Agent != "scanner" {
		t.Errorf("row = %+v, want a trusted-author push conflict row owned by the fallback fixer", row)
	}
	// hivecommons/hive#19102, #19063: the squash lands this PR under the
	// person, so the row must tell the fixer it is a person's PR.
	if !row.PersonAuthored {
		t.Errorf("row = %+v, want person_authored on a trusted author's PR", row)
	}
	if row.RebaseAttempt != 1 || row.RebaseAttemptsMax != rebasemerge.MaxRebaseAttempts || row.BaseRef != "v5" {
		t.Errorf("row = %+v, want attempt 1/%d onto v5", row, rebasemerge.MaxRebaseAttempts)
	}
	// The fixer pushed and the head is still dirty: attempt 2 of 2.
	_, failing = runWriteMergeEligible(t, []github.PullRequest{mk("bbb2222")}, mergeEligibleInputs{org: "hivecommons", cfg: cfg})
	if len(failing) != 1 || failing[0].RebaseAttempt != 2 {
		t.Fatalf("second dirty head: ci_failing = %+v, want attempt 2", failing)
	}
	// A third dirty head is past the cap: no kick, a person's turn.
	_, failing = runWriteMergeEligible(t, []github.PullRequest{mk("ccc3333")}, mergeEligibleInputs{org: "hivecommons", cfg: cfg})
	if len(failing) != 0 {
		t.Fatalf("third dirty head: ci_failing = %+v, want nothing (attempts exhausted)", failing)
	}
	if a, ok := store.Get("hivecommons/hive", 15087); !ok || !a.Exhausted() {
		t.Fatalf("attempts = %+v ok=%v, want an exhausted episode", a, ok)
	}
	// Once the PR is clean again the episode ends.
	clean := mk("ddd4444")
	clean.Mergeable, clean.MergeableState, clean.Labels = github.MergeableYes, "clean", nil
	runWriteMergeEligible(t, []github.PullRequest{clean}, mergeEligibleInputs{org: "hivecommons", cfg: cfg})
	if _, ok := store.Get("hivecommons/hive", 15087); ok {
		t.Fatal("episode should be cleared once the PR is no longer conflicting")
	}
}

func TestWriteMergeEligible_UntrustedConflictIsNotHiveRebaseWork(t *testing.T) {
	useMemoryRebaseAttempts(t)
	cfg := trustedAuthorRebaseConfig()
	pr := github.PullRequest{Number: 15090, Repo: "hive", Author: "stranger", HeadSHA: "eee5555",
		HeadRef: "feat/x", HeadRepo: "hivecommons/hive", BaseRef: "v5",
		Mergeable: github.MergeableNo, MergeableState: "dirty", CIStatus: "pending", Labels: []string{"needs-rebase"}}
	_, failing := runWriteMergeEligible(t, []github.PullRequest{pr}, mergeEligibleInputs{org: "hivecommons", cfg: cfg})
	if len(failing) != 0 {
		t.Fatalf("ci_failing = %+v, want nothing for an untrusted author's conflict", failing)
	}
	cfg.AutoMerge.TrustedAuthors.Enabled = false
	pr.Author = "clubanderson"
	_, failing = runWriteMergeEligible(t, []github.PullRequest{pr}, mergeEligibleInputs{org: "hivecommons", cfg: cfg})
	if len(failing) != 0 {
		t.Fatalf("ci_failing = %+v, want nothing when the trusted-author tier is off", failing)
	}
}

// projectbluefin/utah#1097: a dirty Renovate branch is never the fixer's
// rebase work, even under a trusted author's identity — the bot resolves
// its own conflicts, and a hive push would stop it rebasing the branch for
// good. The same PR on an ordinary branch is (TestWriteMergeEligible_
// TrustedAuthorConflictGetsRebaseKickWithLoopGuard).
func TestWriteMergeEligible_TrustedDependencyBotConflictIsNotHiveRebaseWork(t *testing.T) {
	useMemoryRebaseAttempts(t)
	cfg := trustedAuthorRebaseConfig()
	pr := github.PullRequest{Number: 15091, Repo: "hive", Author: "clubanderson", HeadSHA: "fff6666",
		HeadRef: "renovate/go-deps", HeadRepo: "hivecommons/hive", BaseRef: "v5",
		Mergeable: github.MergeableNo, MergeableState: "dirty", CIStatus: "pending", Labels: []string{"needs-rebase"}}
	_, failing := runWriteMergeEligible(t, []github.PullRequest{pr}, mergeEligibleInputs{org: "hivecommons", cfg: cfg})
	if len(failing) != 0 {
		t.Fatalf("ci_failing = %+v, want nothing for a dependency bot's conflict", failing)
	}
	pr.HeadRef = "feat/x"
	_, failing = runWriteMergeEligible(t, []github.PullRequest{pr}, mergeEligibleInputs{org: "hivecommons", cfg: cfg})
	if len(failing) != 1 || !failing[0].TrustedAuthor {
		t.Fatalf("ci_failing = %+v, want the ordinary branch listed as trusted-author rebase work", failing)
	}
}

// An operator's dashboard Approve on a conflicting PR opens a requested
// rebase episode. On a dependency bot's branch it is still not the fixer's
// work, consistent with trustedAuthorRebasePR: the bot rebases its own
// branch, and a fixer push would stop it doing so for good. The same request
// on an ordinary branch is routed as before.
func TestWriteMergeEligible_RequestedRebaseSkipsDependencyBotBranch(t *testing.T) {
	store := useMemoryRebaseAttempts(t)
	cfg := &config.Config{}
	now := time.Now()
	pr := github.PullRequest{Number: 1471, Repo: "hive", Author: "mergeraptor[bot]", HeadSHA: "abc1471",
		HeadRef: "renovate/human-merge-paths-actions", HeadRepo: "hivecommons/hive", BaseRef: "v5",
		Mergeable: github.MergeableNo, MergeableState: "dirty", CIStatus: "pending", Labels: []string{"needs-rebase"}}
	store.Request("hivecommons/hive", 1471, "abc1471", "writer", now)
	_, failing := runWriteMergeEligible(t, []github.PullRequest{pr}, mergeEligibleInputs{org: "hivecommons", cfg: cfg})
	if len(failing) != 0 {
		t.Fatalf("ci_failing = %+v, want nothing for a requested rebase of a dependency bot's branch", failing)
	}
	pr.Author, pr.HeadRef = "stranger", "feat/x"
	_, failing = runWriteMergeEligible(t, []github.PullRequest{pr}, mergeEligibleInputs{org: "hivecommons", cfg: cfg})
	if len(failing) != 1 || !failing[0].Conflict || failing[0].ReachableAction != github.ReachableActionPush {
		t.Fatalf("ci_failing = %+v, want the ordinary branch listed as requested rebase work", failing)
	}
}

// sweepRebaseLogged runs one writeMergeEligible sweep at now and returns the
// ci-failing rows and the number of "routed to fixer for rebase" lines.
func sweepRebaseLogged(t *testing.T, prs []github.PullRequest, now time.Time) ([]failingEntry, int) {
	t.Helper()
	dir := t.TempDir()
	origMerge, origFail, origNow := mergeEligiblePath, ciFailingPath, rebaseAttemptNow
	mergeEligiblePath = filepath.Join(dir, "merge-eligible.json")
	ciFailingPath = filepath.Join(dir, "ci-failing.json")
	rebaseAttemptNow = func() time.Time { return now }
	defer func() { mergeEligiblePath, ciFailingPath, rebaseAttemptNow = origMerge, origFail, origNow }()
	var logs bytes.Buffer
	actionable := &github.ActionableResult{PRs: github.PRResult{Items: prs}}
	writeMergeEligible(t.Context(), actionable, github.HoldResult{}, "hivecommons", nil, false, nil, false, nil, nil, nil, slog.New(slog.NewTextHandler(&logs, nil)))
	var payload struct {
		CIFailing []failingEntry `json:"ci_failing"`
	}
	readJSON(t, ciFailingPath, &payload)
	return payload.CIFailing, strings.Count(logs.String(), "PR routed to fixer for rebase")
}

// fixerKickCarrying is a delivered fixer kick whose fix-before-new section
// hands over attempt of repo#number, laid out the way the scheduler's
// builder writes it (pkg/scheduler TestKickCarriesRebaseAttempt pins the
// builder side).
func fixerKickCarrying(repo string, number, attempt int) string {
	return "[agent:scanner]\nWORK LIST\n\n## 🔴 FIX-BEFORE-NEW — your open PRs with failing CI or merge conflicts (1)\n\n" +
		"These PRs are YOURS and they are red or conflicted.\n\n" +
		fmt.Sprintf("  #%d %s — adopted\n", number, repo) +
		"    conflict: mergeable_state=dirty — merge the base branch or rebase the PR branch\n" +
		fmt.Sprintf("    rebase-resolve (attempt %d/%d): `gh pr checkout`, `git rebase origin/v5`\n\n", attempt, rebasemerge.MaxRebaseAttempts)
}

func deliverFixerKick(message string, at time.Time) string {
	var logs bytes.Buffer
	recordRebaseAttemptDeliveries("scanner", message, at, slog.New(slog.NewTextHandler(&logs, nil)))
	return logs.String()
}

// hivecommons/hive#16023: an adopted conflicting PR whose fixer never
// pushes must not sit on attempt 1 forever. The attempt is routed (and
// logged) once; past the per-attempt deadline from the kick that handed it
// to the fixer it counts as failed and attempt 2 is routed with one line;
// past the cap the row leaves the fixer list so the adoption lane can
// re-home it.
func TestWriteMergeEligible_AdoptedRebaseAttemptTimesOutWithoutPush(t *testing.T) {
	store := useMemoryRebaseAttempts(t)
	const repo = "hivecommons/hive"
	adoptInPlace(t, repo, 15998, "f00dfac")
	pr := github.PullRequest{Number: 15998, Repo: "hive", Author: "clanker-bot", HeadSHA: "f00dfac",
		HeadRef: "feat/x", HeadRepo: "hivecommons/hive", BaseRef: "v5",
		Mergeable: github.MergeableNo, MergeableState: "dirty", CIStatus: "pending",
		Labels: []string{"needs-rebase", "stage/074-adopted-by-hive", "author/clanker"}}
	t0 := time.Date(2026, 10, 31, 9, 0, 0, 0, time.UTC)
	timeout := config.DefaultAdoptRebaseAttemptTimeout

	failing, routed := sweepRebaseLogged(t, []github.PullRequest{pr}, t0)
	if len(failing) != 1 || failing[0].RebaseAttempt != 1 || routed != 1 {
		t.Fatalf("first sweep: rows=%+v routed=%d, want attempt 1 routed once", failing, routed)
	}
	// Later sweeps inside the deadline keep the row listed, not re-routed.
	failing, routed = sweepRebaseLogged(t, []github.PullRequest{pr}, t0.Add(5*time.Minute))
	if len(failing) != 1 || failing[0].RebaseAttempt != 1 || routed != 0 {
		t.Fatalf("second sweep: rows=%+v routed=%d, want attempt 1 listed but not re-routed", failing, routed)
	}
	if a, _ := store.Get(repo, 15998); !a.DispatchedAt.Equal(t0) || a.Fixer != "scanner" {
		t.Fatalf("dispatch = %+v, want the first sweep's dispatch to scanner kept", a)
	}
	if got := rebasemerge.AttemptTextAt(mustAttempt(t, store, repo, 15998), t0.Add(12*time.Minute)); got != "Rebasing · attempt 1/2 · waiting for scanner 12m" {
		t.Fatalf("caption = %q", got)
	}
	deliverFixerKick(fixerKickCarrying(repo, 15998, 1), t0)
	// No push by the deadline: attempt 1 failed, attempt 2 routed once.
	failing, routed = sweepRebaseLogged(t, []github.PullRequest{pr}, t0.Add(timeout))
	if len(failing) != 1 || failing[0].RebaseAttempt != 2 || routed != 1 {
		t.Fatalf("deadline sweep: rows=%+v routed=%d, want attempt 2 routed once", failing, routed)
	}
	failing, routed = sweepRebaseLogged(t, []github.PullRequest{pr}, t0.Add(timeout+time.Minute))
	if len(failing) != 1 || failing[0].RebaseAttempt != 2 || routed != 0 {
		t.Fatalf("attempt 2 re-sweep: rows=%+v routed=%d", failing, routed)
	}
	deliverFixerKick(fixerKickCarrying(repo, 15998, 2), t0.Add(timeout))
	// Attempt 2 also times out: exhausted, off the fixer list.
	failing, routed = sweepRebaseLogged(t, []github.PullRequest{pr}, t0.Add(2*timeout))
	if len(failing) != 0 || routed != 0 {
		t.Fatalf("exhausted sweep: rows=%+v routed=%d, want nothing", failing, routed)
	}
	if a := mustAttempt(t, store, repo, 15998); !a.Exhausted() || a.Stalled != 2 {
		t.Fatalf("episode = %+v, want exhausted by two timed-out attempts", a)
	}
}

// projectbluefin/utah#1382: an adopted fork PR (maintainer edits allowed,
// so the fixer can push in place) was routed for rebase twice while the
// fixer was never kicked with it — its only starts in that window were
// single-task review-fix kicks for another PR — and both attempts expired
// from the routing time. The episode was exhausted, re-homing a fork is
// refused (hivecommons/hive#14306), and the PR parked at 085
// adoption-stalled:fork-rehome-refused without one in-place attempt.
//
// The deadline now runs from the kick that carries the attempt: a routed
// attempt waits for the fixer however long that takes, a kick that does not
// carry it (a review-fix prompt, another attempt) delivers nothing, and the
// episode can only be exhausted, and the fork PR handed to a person, after
// two attempts that each reached the fixer and saw no push.
func TestWriteMergeEligible_AdoptedForkRebaseDeadlineStartsAtFixerKick(t *testing.T) {
	store := useMemoryRebaseAttempts(t)
	const repo = "hivecommons/hive"
	adoptInPlace(t, repo, 1382, "5eed1382")
	pr := github.PullRequest{Number: 1382, Repo: "hive", Author: "mendezr", HeadSHA: "5eed1382",
		HeadRef: "feat/x", HeadRepo: "mendezr/hive", FromFork: true, MaintainerCanModify: true, BaseRef: "v5",
		Mergeable: github.MergeableNo, MergeableState: "dirty", CIStatus: "pending",
		Labels: []string{"needs-rebase", "stage/074-adopted-by-hive"}}
	routedAt := time.Date(2026, 11, 20, 13, 43, 19, 0, time.UTC)
	timeout := config.DefaultAdoptRebaseAttemptTimeout

	failing, routed := sweepRebaseLogged(t, []github.PullRequest{pr}, routedAt)
	if len(failing) != 1 || failing[0].RebaseAttempt != 1 || routed != 1 || failing[0].ReachableAction != github.ReachableActionPush {
		t.Fatalf("first sweep: rows=%+v routed=%d, want push attempt 1 routed once", failing, routed)
	}
	// The fixer's only starts are review-fix kicks for another PR, and a
	// kick for attempt 2 that never existed: nothing is handed over.
	for _, msg := range []string{
		"[review-fix:hivecommons/website#1054]\nFix review findings for PR hivecommons/website#1054.\n",
		fixerKickCarrying(repo, 1382, 2),
	} {
		if logs := deliverFixerKick(msg, routedAt.Add(4*time.Minute)); strings.Contains(logs, "rebase attempt delivered to fixer") {
			t.Fatalf("kick %q delivered the rebase:\n%s", msg, logs)
		}
	}
	for _, after := range []time.Duration{timeout, 2 * timeout, 77 * time.Minute} {
		failing, routed = sweepRebaseLogged(t, []github.PullRequest{pr}, routedAt.Add(after))
		if len(failing) != 1 || failing[0].RebaseAttempt != 1 || routed != 0 {
			t.Fatalf("%s after routing, never delivered: rows=%+v routed=%d, want attempt 1 still listed", after, failing, routed)
		}
	}
	if a := mustAttempt(t, store, repo, 1382); a.Exhausted() || a.Stalled != 0 || a.Delivered() {
		t.Fatalf("undelivered episode = %+v, want attempt 1 waiting, not exhausted", a)
	}

	// The fixer's next cadence kick carries the row: the deadline starts.
	kickedAt := routedAt.Add(77 * time.Minute)
	logs := deliverFixerKick(fixerKickCarrying(repo, 1382, 1), kickedAt)
	if !strings.Contains(logs, "rebase attempt delivered to fixer") || !strings.Contains(logs, "attempt=1") || !strings.Contains(logs, "queued_for=1h17m0s") {
		t.Fatalf("delivery log = %q", logs)
	}
	if logs = deliverFixerKick(fixerKickCarrying(repo, 1382, 1), kickedAt.Add(time.Minute)); logs != "" {
		t.Fatalf("a second kick for the same attempt logged again: %q", logs)
	}
	failing, routed = sweepRebaseLogged(t, []github.PullRequest{pr}, kickedAt.Add(timeout-time.Second))
	if len(failing) != 1 || failing[0].RebaseAttempt != 1 || routed != 0 {
		t.Fatalf("inside the delivered deadline: rows=%+v routed=%d", failing, routed)
	}
	failing, routed = sweepRebaseLogged(t, []github.PullRequest{pr}, kickedAt.Add(timeout))
	if len(failing) != 1 || failing[0].RebaseAttempt != 2 || routed != 1 {
		t.Fatalf("delivered attempt 1 timed out: rows=%+v routed=%d, want attempt 2 routed", failing, routed)
	}
	if a := mustAttempt(t, store, repo, 1382); a.Exhausted() {
		t.Fatalf("episode = %+v, exhausted after one delivered attempt", a)
	}
	attempt2 := kickedAt.Add(timeout + 9*time.Minute)
	deliverFixerKick(fixerKickCarrying(repo, 1382, 2), attempt2)
	failing, routed = sweepRebaseLogged(t, []github.PullRequest{pr}, attempt2.Add(timeout))
	if len(failing) != 0 || routed != 0 {
		t.Fatalf("two delivered attempts timed out: rows=%+v routed=%d, want the conflict left to a person", failing, routed)
	}
	if a := mustAttempt(t, store, repo, 1382); !a.Exhausted() || a.Stalled != 2 {
		t.Fatalf("episode = %+v, want exhausted by two delivered, timed-out attempts", a)
	}
}

func mustAttempt(t *testing.T, store *rebasemerge.Attempts, repo string, number int) rebasemerge.Attempt {
	t.Helper()
	a, ok := store.Get(repo, number)
	if !ok {
		t.Fatalf("no rebase episode for %s#%d", repo, number)
	}
	return a
}

// hivecommons/hive#22779: the client's hold gate counts the sentinel alert
// label as a hold, so an adopted, dirty, sentinel-flagged PR arrives in
// PRs.Held. The alert blocks the merge only: the PR must still be routed to
// the fixer for its rebase. A real hold label on the same PR still holds.
func TestWriteMergeEligible_AdoptedConflictHeldOnlyBySentinelGetsRebaseKick(t *testing.T) {
	useMemoryRebaseAttempts(t)
	const repo = "projectbluefin/media-writer"
	adoptInPlace(t, repo, 372, "a1091bd9")
	adoptInPlace(t, repo, 373, "b2092ce0")
	sentinel := github.PullRequest{Number: 372, Repo: "media-writer", Author: "kylerankin", HeadSHA: "a1091bd9",
		HeadRef: "macos-move", HeadRepo: "kylerankin/media-writer", FromFork: true, MaintainerCanModify: true,
		BaseRef: "main", Mergeable: github.MergeableNo, MergeableState: "dirty", CIStatus: "success",
		Labels: []string{"sentinel-alert", "stage/074-adopted-by-hive", "role/trusted", "author/clanker", "dco"}}
	alsoHeld := sentinel
	alsoHeld.Number, alsoHeld.HeadSHA = 373, "b2092ce0"
	alsoHeld.Labels = append([]string{"hold"}, sentinel.Labels...)
	hold := github.HoldResult{Items: []github.HoldItem{
		{Number: 372, Repo: "media-writer", Type: "pr", Labels: sentinel.Labels},
		{Number: 373, Repo: "media-writer", Type: "pr", Labels: alsoHeld.Labels},
	}}

	_, failing := runWriteMergeEligible(t, nil, mergeEligibleInputs{org: "projectbluefin",
		heldPRs: []github.PullRequest{sentinel, alsoHeld}, hold: hold})
	var row *failingEntry
	for i := range failing {
		switch failing[i].Number {
		case 372:
			row = &failing[i]
		case 373:
			t.Errorf("PR held by a hold label was routed: %+v", failing[i])
		}
	}
	if row == nil {
		t.Fatalf("ci_failing = %+v, want the adopted dirty sentinel-flagged PR routed for rebase", failing)
	}
	if !row.Conflict || row.MergeableState != "dirty" || row.RebaseAttempt != 1 {
		t.Errorf("row = %+v, want a dirty conflict row at rebase attempt 1", row)
	}
	if row.Agent != "scanner" || row.ReachableAction != github.ReachableActionPush {
		t.Errorf("row = %+v, want a push row owned by the fallback fixer", row)
	}
	if !row.Adopted || !row.SentinelAlert || row.Held {
		t.Errorf("row = %+v, want adopted=true sentinel_alert=true held=false so the fixer rebases and leaves the label", row)
	}
}

// hivecommons/hive#22780 review: the sentinel-only hold is released only for
// a conflicting PR. An adopted, clean, green, sentinel-flagged PR stays held:
// it must reach neither merge-eligible nor the fixer.
func TestWriteMergeEligible_AdoptedCleanSentinelPRStaysHeld(t *testing.T) {
	useMemoryRebaseAttempts(t)
	const repo = "projectbluefin/media-writer"
	adoptInPlace(t, repo, 374, "c3093cf1")
	clean := github.PullRequest{Number: 374, Repo: "media-writer", Author: "kylerankin", HeadSHA: "c3093cf1",
		HeadRef: "macos-move", HeadRepo: "kylerankin/media-writer", FromFork: true, MaintainerCanModify: true,
		BaseRef: "main", Mergeable: github.MergeableYes, MergeableState: "clean", CIStatus: "success",
		Labels: []string{"sentinel-alert", "stage/074-adopted-by-hive", "role/trusted", "author/clanker", "dco"}}
	hold := github.HoldResult{Items: []github.HoldItem{
		{Number: 374, Repo: "media-writer", Type: "pr", Labels: clean.Labels},
	}}

	eligible, failing := runWriteMergeEligible(t, nil, mergeEligibleInputs{org: "projectbluefin",
		heldPRs: []github.PullRequest{clean}, hold: hold})
	for _, e := range eligible {
		if e.Number == 374 {
			t.Errorf("clean sentinel-flagged PR reached merge-eligible: %+v", e)
		}
	}
	for _, f := range failing {
		if f.Number == 374 && !f.Held {
			t.Errorf("clean sentinel-flagged PR was released from its hold: %+v", f)
		}
	}
}
