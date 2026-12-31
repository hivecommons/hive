package scheduler

// Tests for the reviewer lane (#5480): the escalated-PR adjudication kick.
//
// The lane's safety properties are all here: escalated-only rows, the
// hive-bot-authored-only rows (#23127), the
// one-pass-ever exclusion (reviewer-passed), the per-kick cap with oldest
// first ordering, the hard ACMM gate, and the adjudication contract itself
// (REPAIR / DE-ESCALATE / RECOMMEND-CLOSE with the close authority split at
// L6). Each is a one-line edit away from an agent that closes human queues,
// so each is pinned.

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

const reviewerFixture = `{"generated_at":"2026-09-01T00:00:00Z","ci_failing":[
  {"number":22815,"repo":"test-org/console","title":"red but NOT escalated","agent":"scanner",
   "failing_checks":["build-gate"],"excerpt":"still in the automated lane"},
  {"number":9,"repo":"test-org/console","title":"escalated split PR","agent":"scanner","escalated":true,"hive_bot_authored":true,
   "failing_checks":["build-gate","Test (chromium, shard 1)"],
   "excerpt":"ReferenceError: seedMission is not defined"},
  {"number":41,"repo":"test-org/console","title":"escalated, already adjudicated","agent":"quality","escalated":true,"hive_bot_authored":true,
   "labels":["needs-human","reviewer-passed"],"failing_checks":["go test"]},
  {"number":44,"repo":"test-org/console","title":"escalated, close already recommended","agent":"quality","escalated":true,"hive_bot_authored":true,
   "labels":["needs-human","reviewer-recommend-close"],"failing_checks":["go test"]},
  {"number":3,"repo":"test-org/console","title":"oldest escalated","escalated":true,"hive_bot_authored":true,
   "labels":["needs-human"],"failing_checks":["lint"]}
]}`

// Only rows with escalated=true appear; red-but-still-automated PRs stay in
// the fix lane, and rows carrying reviewer-passed are excluded forever.
func TestFormatReviewerWorkList_EscalatedOnlyAndReviewerPassedExcluded(t *testing.T) {
	out := formatReviewerWorkList([]byte(reviewerFixture))
	for _, want := range []string{
		"test-org/console#9",
		"test-org/console#3",
		"gh pr checkout 9 --repo test-org/console",
		"build-gate, Test (chromium, shard 1)",
		"ReferenceError: seedMission is not defined",
		"original author agent: scanner",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("work list missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "#22815") {
		t.Error("non-escalated red PR must stay in the automated fix lane, not the reviewer's list")
	}
	if strings.Contains(out, "#41") {
		t.Error("reviewer-passed PR must be excluded: one reviewer pass per PR, ever")
	}
	// #5511 gap G4: below the close-authority level a RECOMMEND-CLOSE verdict
	// leaves the PR open, so without this exclusion the reviewer would
	// re-adjudicate (re-comment) it on every kick until an operator acts.
	if strings.Contains(out, "#44") {
		t.Error("reviewer-recommend-close PR must be excluded: the verdict was already delivered")
	}
	// Unattributed rows surface as scanner, the fleet's primary PR creator.
	if !strings.Contains(out, "original author agent: scanner") {
		t.Errorf("unattributed escalated row must default its author agent to scanner:\n%s", out)
	}
	// Oldest first: #3 precedes #9.
	if strings.Index(out, "#3 ") > strings.Index(out, "#9 ") {
		t.Errorf("work list must be oldest first (ascending PR number):\n%s", out)
	}

	if got := formatReviewerWorkList([]byte(`{"ci_failing":[{"number":1,"repo":"o/r","title":"red"}]}`)); got != "" {
		t.Errorf("no escalated rows must yield an empty list, got:\n%s", got)
	}
	if got := formatReviewerWorkList([]byte("not json")); got != "" {
		t.Errorf("malformed file must yield an empty list, got:\n%s", got)
	}
}

// The work list is structurally capped at reviewerMaxPRsPerKick rows, oldest
// first, with the remainder summarized rather than listed.
func TestFormatReviewerWorkList_CapOldestFirst(t *testing.T) {
	var rows []string
	for _, n := range []int{50, 10, 40, 20, 30} { // deliberately out of order
		rows = append(rows, fmt.Sprintf(`{"number":%d,"repo":"o/r","title":"t%d","agent":"scanner","escalated":true,"hive_bot_authored":true}`, n, n))
	}
	data := `{"ci_failing":[` + strings.Join(rows, ",") + `]}`
	out := formatReviewerWorkList([]byte(data))

	for _, want := range []string{"o/r#10", "o/r#20", "o/r#30"} {
		if !strings.Contains(out, want) {
			t.Errorf("capped list missing oldest row %q:\n%s", want, out)
		}
	}
	for _, banned := range []string{"o/r#40", "o/r#50"} {
		if strings.Contains(out, banned) {
			t.Errorf("row %q exceeds the per-kick cap of %d:\n%s", banned, reviewerMaxPRsPerKick, out)
		}
	}
	if !strings.Contains(out, fmt.Sprintf("… %d more escalated PRs", 2)) {
		t.Errorf("expected cap summary line for the 2 held-back rows:\n%s", out)
	}
	if strings.Index(out, "#10") > strings.Index(out, "#20") || strings.Index(out, "#20") > strings.Index(out, "#30") {
		t.Errorf("rows must render oldest first:\n%s", out)
	}
}

func reviewerTestScheduler(t *testing.T, acmmLevel int, fixture string) *Scheduler {
	t.Helper()
	dir := t.TempDir()
	orig := ciFailingPath
	ciFailingPath = filepath.Join(dir, "ci-failing.json")
	t.Cleanup(func() { ciFailingPath = orig })
	if fixture != "" {
		if err := os.WriteFile(ciFailingPath, []byte(fixture), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &config.Config{
		Project: config.ProjectConfig{Org: "test-org", Repos: []string{"test-org/console"}},
		AgentRuntimeConfig: config.AgentRuntimeConfig{
			Agents: map[string]config.AgentConfig{
				// An operator-added adjudicator: name is NOT "reviewer"; the ROLE
				// is what routes it into the lane.
				"adjudicator": {Role: "reviewer", Mode: "ISSUES_AND_PRS"},
				"scanner":     {Mode: "ISSUES_AND_PRS"},
			},
		},
	}
	if acmmLevel > 0 {
		cfg.ACMMLevel = &acmmLevel
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	return New(cfg, logger)
}

// Below ACMM L5 the kick renders only the dormant notice — no work list, no
// contract — regardless of how deep the escalated queue is. This is the hard
// gate: an operator adding a reviewer-role agent to a low-trust hive must not
// acquire an agent that un-escalates human queues.
func TestBuildReviewerMessage_ACMMGateDormantBelowL5(t *testing.T) {
	for _, level := range []int{0, 1, 2, 3, 4} {
		s := reviewerTestScheduler(t, level, reviewerFixture)
		msg := s.buildReviewerMessage("adjudicator", &github.ActionableResult{})
		if !strings.Contains(msg, "REVIEWER LANE DORMANT") {
			t.Errorf("L%d: kick must say the lane is dormant:\n%s", level, msg)
		}
		if !strings.Contains(msg, "Stand down") {
			t.Errorf("L%d: dormant kick must order a stand-down:\n%s", level, msg)
		}
		for _, banned := range []string{"#9", "#3", "ADJUDICATION CONTRACT", "REPAIR", "gh pr checkout"} {
			if strings.Contains(msg, banned) {
				t.Errorf("L%d: dormant kick must not render %q:\n%s", level, banned, msg)
			}
		}
	}
}

// At L5+ the kick carries the work list and the full adjudication contract:
// the three exclusive verdicts, the same-branch repair rule, label mechanics,
// the cap, mandatory attribution/advisory audit, and the human-authored-PR and
// reviewer-passed invariants. Below L6 closing is forbidden.
func TestBuildReviewerMessage_ContractAtL5(t *testing.T) {
	s := reviewerTestScheduler(t, 5, reviewerFixture)
	msg := s.buildReviewerMessage("adjudicator", &github.ActionableResult{})
	for _, want := range []string{
		"[agent:adjudicator]",
		"test-org/console#9",
		"REPAIR",
		"DE-ESCALATE",
		"RECOMMEND-CLOSE",
		"EXACTLY ONE verdict",
		"diff/test-count parity",
		"SAME branch",
		"Do NOT open a replacement PR",
		"Leave needs-human on: Hive refuses an agent's request to remove it",
		"--add-label " + ReviewerPassedLabel,
		"[reviewer] recommend close:",
		"hive-review <number> --repo <owner/repo> --comment",
		"agent_pr_reviewed",
		"poll the `.result.json` path",
		"`\"ok\": true`",
		"A queued request is not yet",
		"bd create --title \"Reviewer adjudication:",
		"--type advisory --priority 2 --actor adjudicator",
		"--external-ref \"gh-<owner/repo>#<number>\"",
		"advisory digest",
		"If either record fails, leave `needs-human` in place",
		"--add-label " + ReviewerRecommendCloseLabel,
		"HAND-OFF",
		"gh label create " + ReviewerHandoffLabel + " --repo <owner/repo>",
		"--add-label " + ReviewerHandoffLabel,
		"--body \"" + ReviewerHandoffNextStepPrefix + " <one concrete action>\n",
		"Reviewer adjudication: HAND-OFF",
		"There is NO other verdict (no HOLD",
		"NEVER close the PR yourself",
		fmt.Sprintf("AT MOST %d PRs this kick", reviewerMaxPRsPerKick),
		"NEVER touch a human-authored PR",
		"prior reviewer pass",
		"NEVER run gh pr list",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("L5 reviewer kick missing %q:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, "MAY then close") {
		t.Error("closing must not be offered below L6")
	}
}

// At L6, and only at L6+, the kick grants close authority after the
// recommend-close comment.
func TestBuildReviewerMessage_CloseAllowedAtL6(t *testing.T) {
	s := reviewerTestScheduler(t, 6, reviewerFixture)
	msg := s.buildReviewerMessage("adjudicator", &github.ActionableResult{})
	if !strings.Contains(msg, "MAY then close the PR yourself") {
		t.Errorf("L6 kick must grant close authority:\n%s", msg)
	}
	if strings.Contains(msg, "NEVER close the PR yourself") {
		t.Errorf("L6 kick must not simultaneously forbid closing:\n%s", msg)
	}
}

// An empty escalated queue produces a stand-down kick, not a hunt.
func TestBuildReviewerMessage_EmptyQueueStandsDown(t *testing.T) {
	s := reviewerTestScheduler(t, 5, `{"ci_failing":[{"number":1,"repo":"o/r","title":"red, not escalated"}]}`)
	msg := s.buildReviewerMessage("adjudicator", &github.ActionableResult{})
	if !strings.Contains(msg, "(none)") || !strings.Contains(msg, "stand down") {
		t.Errorf("empty queue must render (none) + stand down:\n%s", msg)
	}
	if strings.Contains(msg, "ADJUDICATION CONTRACT") {
		t.Errorf("no contract without work:\n%s", msg)
	}
}

// BuildAgentMessage routes by ROLE, not name: an operator-added agent with
// role: reviewer receives the adjudication kick through the normal resolution
// chain's hardcoded fallback, so it participates in ordinary cadence kicks
// like every other role.
func TestBuildAgentMessage_RoutesReviewerRole(t *testing.T) {
	s := reviewerTestScheduler(t, 5, reviewerFixture)
	msg := s.BuildAgentMessage("adjudicator", nil, &github.ActionableResult{})
	if !strings.Contains(msg, "[agent:adjudicator]") || !strings.Contains(msg, "ADJUDICATION CONTRACT") {
		t.Errorf("role: reviewer agent must receive the adjudication kick:\n%s", msg)
	}
	// A role-less agent must not be captured by the reviewer routing.
	scanner := s.BuildAgentMessage("scanner", nil, &github.ActionableResult{})
	if strings.Contains(scanner, "ADJUDICATION CONTRACT") {
		t.Errorf("scanner must not receive the reviewer kick:\n%s", scanner)
	}
}

// Role, not the agent's key, decides the lane. An agent named anything with
// role reviewer is routed, and an agent keyed "reviewer" whose role is worker
// is NOT routed: the configured role outranks the name convention. A neutral
// non-reviewer role never receives the kick.
func TestBuildAgentMessage_ReviewerLaneKeysOnRoleNotName(t *testing.T) {
	s := reviewerTestScheduler(t, 5, reviewerFixture)
	s.cfg.Agents["gatekeeper"] = config.AgentConfig{Role: "reviewer", Mode: "ISSUES_AND_PRS"}
	s.cfg.Agents["reviewer"] = config.AgentConfig{Role: "worker", Mode: "ISSUES_AND_PRS"}

	roleBased := s.BuildAgentMessage("gatekeeper", nil, &github.ActionableResult{})
	if !strings.Contains(roleBased, "[agent:gatekeeper]") || !strings.Contains(roleBased, "ADJUDICATION CONTRACT") {
		t.Errorf("role: reviewer agent named gatekeeper must get the adjudication kick:\n%s", roleBased)
	}

	nameOnly := s.BuildAgentMessage("reviewer", nil, &github.ActionableResult{})
	if strings.Contains(nameOnly, "ADJUDICATION CONTRACT") {
		t.Errorf("an agent keyed reviewer with role worker must not get the lane kick:\n%s", nameOnly)
	}

	nonReviewer := s.BuildAgentMessage("scanner", nil, &github.ActionableResult{})
	if strings.Contains(nonReviewer, "ADJUDICATION CONTRACT") {
		t.Errorf("a non-reviewer role must not receive the reviewer kick:\n%s", nonReviewer)
	}
}

// #5617 item 4: "oldest first" now means the PR's real creation time. The old
// (repo, number) proxy sorted by repo NAME first, so against the per-kick cap
// an old escalated PR in a late-alphabet repo was starved behind newer ones in
// an early-alphabet repo on every kick, forever.
func TestFormatReviewerWorkList_TrueCreationTimeOrdering(t *testing.T) {
	data := `{"ci_failing":[
	  {"number":9001,"repo":"alpha/console","title":"newest","escalated":true,"hive_bot_authored":true,"created_at":"2026-09-01T00:00:00Z"},
	  {"number":12,"repo":"zeta/service","title":"oldest","escalated":true,"hive_bot_authored":true,"created_at":"2026-06-01T00:00:00Z"},
	  {"number":9000,"repo":"alpha/console","title":"middle","escalated":true,"hive_bot_authored":true,"created_at":"2026-07-01T00:00:00Z"}
	]}`
	out := formatReviewerWorkList([]byte(data))
	oldest := strings.Index(out, "zeta/service#12")
	middle := strings.Index(out, "alpha/console#9000")
	newest := strings.Index(out, "alpha/console#9001")
	if oldest < 0 || middle < 0 || newest < 0 {
		t.Fatalf("every escalated row must be listed:\n%s", out)
	}
	// Under the old key the two alpha/console rows came first purely because
	// "alpha" < "zeta", and the genuinely oldest PR came last.
	if oldest > middle || middle > newest {
		t.Errorf("rows must order by creation time, not (repo, number):\n%s", out)
	}
	if !strings.Contains(out, "opened: 2026-06-01T00:00:00Z") {
		t.Errorf("the ordering key must be visible in the row so the reviewer can check it:\n%s", out)
	}
}

// A ci-failing.json from a hub that recorded no creation times still works:
// those rows keep the old (repo, number) proxy among themselves and sort AFTER
// every row whose age is actually known — an unproven age must not jump ahead
// of a measured one.
func TestFormatReviewerWorkList_UnknownCreationTimeSortsLast(t *testing.T) {
	data := `{"ci_failing":[
	  {"number":1,"repo":"aaa/repo","title":"no timestamp","escalated":true,"hive_bot_authored":true},
	  {"number":2,"repo":"aaa/repo","title":"also none","escalated":true,"hive_bot_authored":true},
	  {"number":900,"repo":"zzz/repo","title":"known age","escalated":true,"hive_bot_authored":true,"created_at":"2026-08-01T00:00:00Z"}
	]}`
	out := formatReviewerWorkList([]byte(data))
	known := strings.Index(out, "zzz/repo#900")
	if known < 0 || known > strings.Index(out, "aaa/repo#1") {
		t.Errorf("a row with a known creation time must precede every row without one:\n%s", out)
	}
	if strings.Index(out, "aaa/repo#1") > strings.Index(out, "aaa/repo#2") {
		t.Errorf("timestamp-less rows must keep the (repo, number) proxy among themselves:\n%s", out)
	}
	if n := strings.Count(out, "opened:"); n != 1 {
		t.Errorf("only the row with a known creation time may render an opened line (got %d):\n%s", n, out)
	}
}

// hivecommons/hive#9477: an escalated PR that is conflicted has no failing
// check (CI does not run on it), so it is absent from ci_failing. The hub lists
// it under "escalated" instead, and the lane must adjudicate it from there,
// with GitHub's mergeability shown as the evidence. A row present in both lists
// renders once.
func TestFormatReviewerWorkList_IncludesEscalatedNonFailingPRs(t *testing.T) {
	fixture := `{"ci_failing":[
  {"number":9,"repo":"o/r","title":"red escalated","escalated":true,"hive_bot_authored":true,"failing_checks":["build"]}
],"escalated":[
  {"number":9258,"repo":"o/r","title":"conflicted escalated","escalated":true,"hive_bot_authored":true,
   "labels":["needs-human"],"mergeable":"no","ci_status":"success"},
  {"number":9,"repo":"o/r","title":"red escalated","escalated":true,"hive_bot_authored":true},
  {"number":77,"repo":"o/r","title":"already adjudicated","escalated":true,"hive_bot_authored":true,
   "labels":["reviewer-passed"],"mergeable":"no"}
]}`
	out := formatReviewerWorkList([]byte(fixture))
	for _, want := range []string{"o/r#9258", "state: mergeable=no, ci=success", "gh pr checkout 9258 --repo o/r", "o/r#9 "} {
		if !strings.Contains(out, want) {
			t.Errorf("work list missing %q:\n%s", want, out)
		}
	}
	if n := strings.Count(out, "o/r#9 "); n != 1 {
		t.Errorf("row in both lists rendered %d times, want 1:\n%s", n, out)
	}
	if strings.Contains(out, "#77") {
		t.Errorf("reviewer-passed row from the escalated list must be excluded:\n%s", out)
	}
}

// hivecommons/hive#9477: with the L6 pack roster, the template-less
// adjudicator receives the lane contract and the escalated PR, while the queue
// reviewer keeps its kick_template (reviewer-queue.md). Before the fix the
// only role-reviewer agent in the pack was the templated one, so the lane was
// unreachable.
func TestBuildAgentMessage_PackL6AdjudicatorGetsLaneReviewerKeepsQueue(t *testing.T) {
	s := reviewerTestScheduler(t, 6, `{"ci_failing":[],"escalated":[
  {"number":9258,"repo":"test-org/console","title":"conflicted escalated","escalated":true,"hive_bot_authored":true,
   "labels":["needs-human"],"mergeable":"no","ci_status":"success"}]}`)
	pack, err := config.ACMMPackByLevel(6)
	if err != nil {
		t.Fatal(err)
	}
	s.cfg.Agents = map[string]config.AgentConfig{}
	for _, pa := range pack.Agents {
		if pa.Name == "reviewer" || pa.Name == "adjudicator" {
			s.cfg.Agents[pa.Name] = config.AgentConfig{Role: pa.Role, Mode: pa.Mode, KickTemplate: pa.KickTemplate}
		}
	}
	if len(s.cfg.Agents) != 2 {
		t.Fatalf("L6 pack must define both reviewer and adjudicator, got %v", s.cfg.Agents)
	}

	lane := s.BuildAgentMessage("adjudicator", nil, &github.ActionableResult{})
	for _, want := range []string{"[agent:adjudicator]", "ADJUDICATION CONTRACT", "test-org/console#9258", "MAY then close the PR yourself"} {
		if !strings.Contains(lane, want) {
			t.Errorf("adjudicator kick missing %q:\n%s", want, lane)
		}
	}

	queue := s.BuildAgentMessage("reviewer", nil, &github.ActionableResult{})
	if strings.Contains(queue, "ADJUDICATION CONTRACT") {
		t.Errorf("the queue reviewer must keep reviewer-queue.md, not the lane contract:\n%s", queue)
	}
	if queue == "" || !strings.Contains(queue, "[agent:reviewer]") {
		t.Errorf("the queue reviewer must still receive its templated kick, got:\n%s", queue)
	}
}

const reviewerOneEscalatedFixture = `{"ci_failing":[
  {"number":9,"repo":"test-org/console","title":"escalated split PR","agent":"scanner","escalated":true,"hive_bot_authored":true,
   "failing_checks":["build-gate"]}
]}`

const reviewerNoneEscalatedFixture = `{"ci_failing":[{"number":1,"repo":"test-org/console","title":"red, not escalated"}]}`

// reviewerMultiRepoScheduler is reviewerTestScheduler on a multi-repo project,
// the shape where the repos section carries the MULTI-REPO COVERAGE rotation.
func reviewerMultiRepoScheduler(t *testing.T, acmmLevel int, fixture string) *Scheduler {
	t.Helper()
	s := reviewerTestScheduler(t, acmmLevel, fixture)
	s.cfg.Project.Repos = []string{"test-org/console", "test-org/docs", "test-org/infra"}
	return s
}

// reviewerLaneGate is the one place that decides whether the lane is awake and
// has work; both the kick text and the scheduled-kick skip read it (#11046).
func TestReviewerLaneGate(t *testing.T) {
	for _, tc := range []struct {
		name         string
		level        int
		fixture      string
		wantReason   string
		wantWorkList bool
	}{
		{name: "below ACMM gate", level: reviewerLaneMinACMMLevel - 1, fixture: reviewerFixture, wantReason: "dormant below ACMM 5"},
		{name: "no ACMM level", level: 0, fixture: reviewerFixture, wantReason: "dormant below ACMM 5"},
		{name: "empty escalated set", level: 5, fixture: reviewerNoneEscalatedFixture, wantReason: reviewerLaneIdleNothingToAdjudicate},
		{name: "missing ci-failing.json", level: 6, fixture: "", wantReason: reviewerLaneIdleNothingToAdjudicate},
		{name: "one escalated PR", level: 5, fixture: reviewerOneEscalatedFixture, wantWorkList: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := reviewerTestScheduler(t, tc.level, tc.fixture)
			level, workList, reason := s.reviewerLaneGate()
			if level != tc.level {
				t.Errorf("level = %d, want %d", level, tc.level)
			}
			if reason != tc.wantReason {
				t.Errorf("idle reason = %q, want %q", reason, tc.wantReason)
			}
			if (workList != "") != tc.wantWorkList {
				t.Errorf("work list present = %v, want %v:\n%s", workList != "", tc.wantWorkList, workList)
			}
		})
	}
}

// #11046: a scheduled reviewer-lane kick with nothing to adjudicate is not
// sent. No KickMessage means nothing is dispatched, so no LastKick is stamped
// and no stand-down outcome can mark the lane BLOCKED. Other due agents in the
// same pass are unaffected, and one escalated PR still produces the contract.
func TestBuildKickMessages_ReviewerLaneSkipsIdleKick(t *testing.T) {
	for _, tc := range []struct {
		name     string
		level    int
		fixture  string
		wantKick bool
	}{
		{name: "empty escalated set", level: 5, fixture: reviewerNoneEscalatedFixture},
		{name: "missing ci-failing.json", level: 6, fixture: ""},
		{name: "ACMM below the gate", level: reviewerLaneMinACMMLevel - 1, fixture: reviewerFixture},
		{name: "one escalated PR", level: 5, fixture: reviewerOneEscalatedFixture, wantKick: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := reviewerMultiRepoScheduler(t, tc.level, tc.fixture)
			msgs := s.BuildKickMessages(&github.ActionableResult{}, []string{"adjudicator", "scanner"})
			var lane *KickMessage
			sawScanner := false
			for i := range msgs {
				switch msgs[i].Agent {
				case "adjudicator":
					lane = &msgs[i]
				case "scanner":
					sawScanner = true
				}
			}
			if !sawScanner {
				t.Error("skipping the reviewer lane must not drop other due agents' kicks")
			}
			if !tc.wantKick {
				if lane != nil {
					t.Fatalf("idle reviewer lane must not be kicked, got:\n%s", lane.Message)
				}
				return
			}
			if lane == nil {
				t.Fatal("reviewer lane with an escalated PR must be kicked")
			}
			for _, want := range []string{"[agent:adjudicator]", "ADJUDICATION CONTRACT", "test-org/console#9"} {
				if !strings.Contains(lane.Message, want) {
					t.Errorf("working reviewer kick missing %q:\n%s", want, lane.Message)
				}
			}
			if strings.Contains(strings.ToLower(lane.Message), "stand down this kick") {
				t.Errorf("working reviewer kick must not stand down:\n%s", lane.Message)
			}
		})
	}
}

// #11045: a reviewer stand-down that IS rendered (a forced or manual kick)
// tells the agent to stand down and nothing else — no repo rotation and no
// "pick a repo and work it" closing line — on a multi-repo project.
func TestBuildAgentMessage_ReviewerStandDownHasNoRepoWorkInstruction(t *testing.T) {
	for _, tc := range []struct {
		name    string
		level   int
		fixture string
	}{
		{name: "empty escalated set", level: 5, fixture: reviewerNoneEscalatedFixture},
		{name: "dormant below ACMM gate", level: reviewerLaneMinACMMLevel - 1, fixture: reviewerFixture},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := reviewerMultiRepoScheduler(t, tc.level, tc.fixture)
			msg, reason := s.buildAgentMessage("adjudicator", nil, &github.ActionableResult{})
			if reason == "" {
				t.Error("stand-down kick must carry an idle reason")
			}
			if public := s.BuildAgentMessage("adjudicator", nil, &github.ActionableResult{}); public != msg {
				t.Errorf("BuildAgentMessage must render the same forced kick:\n%s\n---\n%s", public, msg)
			}
			if !strings.Contains(strings.ToLower(msg), "stand down") {
				t.Errorf("stand-down kick must say stand down:\n%s", msg)
			}
			for _, banned := range []string{"MULTI-REPO COVERAGE", "Begin now: pick the authorized repo", concreteKickClosingInstruction} {
				if strings.Contains(msg, banned) {
					t.Errorf("stand-down kick must not contain %q:\n%s", banned, msg)
				}
			}
		})
	}
}

// A working reviewer kick and every other agent keep the concrete closing
// instruction: only the stand-down drops it.
func TestBuildAgentMessage_ClosingInstructionKeptWhenNotStandingDown(t *testing.T) {
	s := reviewerMultiRepoScheduler(t, 5, reviewerOneEscalatedFixture)
	for _, agent := range []string{"adjudicator", "scanner"} {
		msg, reason := s.buildAgentMessage(agent, nil, &github.ActionableResult{})
		if reason != "" {
			t.Errorf("%s: unexpected idle reason %q", agent, reason)
		}
		if !strings.Contains(msg, concreteKickClosingInstruction) {
			t.Errorf("%s: kick must carry the closing instruction:\n%s", agent, msg)
		}
	}
}

// #11910: the watchdog asks the scheduler whether the reviewer lane would
// skip this agent's kick, so a lane with nothing to adjudicate is not reported
// as alive but not producing. Only an agent whose kick routes to the lane is
// excused.
func TestReviewerLaneIdleReason(t *testing.T) {
	for _, tc := range []struct {
		name         string
		level        int
		fixture      string
		agent        string
		kickTemplate string
		want         string
	}{
		{name: "empty escalated queue", level: 5, fixture: reviewerNoneEscalatedFixture, agent: "adjudicator", want: reviewerLaneIdleNothingToAdjudicate},
		{name: "below ACMM gate", level: reviewerLaneMinACMMLevel - 1, fixture: reviewerFixture, agent: "adjudicator", want: reviewerLaneIdleDormant()},
		{name: "lane has work", level: 5, fixture: reviewerOneEscalatedFixture, agent: "adjudicator", want: ""},
		{name: "kick_template shadows the lane", level: 5, fixture: reviewerNoneEscalatedFixture, agent: "adjudicator", kickTemplate: "reviewer-queue.md", want: ""},
		{name: "non-reviewer agent", level: 5, fixture: reviewerNoneEscalatedFixture, agent: "scanner", want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := reviewerTestScheduler(t, tc.level, tc.fixture)
			if tc.kickTemplate != "" {
				ac := s.cfg.Agents[tc.agent]
				ac.KickTemplate = tc.kickTemplate
				s.cfg.Agents[tc.agent] = ac
			}
			if got := s.ReviewerLaneIdleReason(tc.agent); got != tc.want {
				t.Errorf("ReviewerLaneIdleReason(%q) = %q, want %q", tc.agent, got, tc.want)
			}
		})
	}
}

// #12876: the heartbeat reports the reviewer lane's own depth, nil when the
// agent's kick does not route there.
func TestReviewerLaneQueuedWork(t *testing.T) {
	for _, tc := range []struct {
		name    string
		level   int
		fixture string
		agent   string
		want    *int
	}{
		{name: "empty escalated queue", level: 5, fixture: reviewerNoneEscalatedFixture, agent: "adjudicator", want: intPtr(0)},
		{name: "below ACMM gate", level: reviewerLaneMinACMMLevel - 1, fixture: reviewerOneEscalatedFixture, agent: "adjudicator", want: intPtr(0)},
		{name: "lane has work", level: 5, fixture: reviewerOneEscalatedFixture, agent: "adjudicator", want: intPtr(1)},
		{name: "missing queue file", level: 5, fixture: "", agent: "adjudicator", want: intPtr(0)},
		{name: "non-reviewer agent", level: 5, fixture: reviewerOneEscalatedFixture, agent: "scanner", want: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := reviewerTestScheduler(t, tc.level, tc.fixture)
			got := s.ReviewerLaneQueuedWork(tc.agent)
			switch {
			case tc.want == nil && got != nil:
				t.Errorf("ReviewerLaneQueuedWork(%q) = %d, want nil", tc.agent, *got)
			case tc.want != nil && (got == nil || *got != *tc.want):
				t.Errorf("ReviewerLaneQueuedWork(%q) = %v, want %d", tc.agent, got, *tc.want)
			}
		})
	}
}

func intPtr(n int) *int { return &n }

// A HAND-OFF verdict (hivecommons/hive#13183) is a delivered verdict like the
// others: the row carrying reviewer-handoff stays escalated for a maintainer
// and must never be re-adjudicated on the next kick.
func TestFormatReviewerWorkList_ReviewerHandoffExcluded(t *testing.T) {
	data := `{"ci_failing":[
  {"number":7,"repo":"o/r","title":"handed off","agent":"scanner","escalated":true,"hive_bot_authored":true,
   "labels":["needs-human","` + ReviewerHandoffLabel + `"],"failing_checks":["build"]},
  {"number":8,"repo":"o/r","title":"awaiting adjudication","agent":"scanner","escalated":true,"hive_bot_authored":true,
   "labels":["needs-human"],"failing_checks":["build"]}
]}`
	out := formatReviewerWorkList([]byte(data))
	if strings.Contains(out, "o/r#7") {
		t.Errorf("reviewer-handoff PR must be excluded: the verdict was already delivered:\n%s", out)
	}
	if !strings.Contains(out, "o/r#8") {
		t.Errorf("unadjudicated escalated PR missing from the work list:\n%s", out)
	}
	if got := len(reviewerWorkRows([]byte(data))); got != 1 {
		t.Errorf("reviewerWorkRows = %d rows, want 1", got)
	}
}

// hivecommons/hive#23127: the contract tells the adjudicator to skip any PR
// this hive's bot did not author, so the work list must not offer one. On
// Knuckle a github-actions[bot] bump PR (head bump/upstream-sources, so agent
// "bump") was escalated by the bot-PR fix-loop sweep and listed on every kick;
// each kick ended in a skip and changed nothing. A row the writer did not mark
// hive_bot_authored is not listed, and a lane holding only such rows is idle,
// so its scheduled kick is not sent at all (#11046).
func TestReviewerLane_ExcludesRowsNotHiveBotAuthored(t *testing.T) {
	const foreignOnly = `{"ci_failing":[
  {"number":1469,"repo":"test-org/console","title":"chore: bump upstream sources","agent":"bump","escalated":true,
   "labels":["needs-human"],"failing_checks":["build"]}
],"escalated":[
  {"number":1470,"repo":"test-org/console","title":"explicitly not ours","escalated":true,"hive_bot_authored":false,
   "labels":["needs-human"],"mergeable":"no","ci_status":"success"}
]}`
	if got := formatReviewerWorkList([]byte(foreignOnly)); got != "" {
		t.Errorf("rows not authored by this hive's bot must not be listed, got:\n%s", got)
	}
	if got := len(reviewerWorkRows([]byte(foreignOnly))); got != 0 {
		t.Errorf("reviewerWorkRows = %d rows, want 0", got)
	}

	mixed := strings.Replace(foreignOnly, `"escalated":[`, `"escalated":[
  {"number":12,"repo":"test-org/console","title":"hive PR","agent":"scanner","escalated":true,"hive_bot_authored":true,
   "labels":["needs-human"],"mergeable":"no","ci_status":"success"},`, 1)
	out := formatReviewerWorkList([]byte(mixed))
	if !strings.Contains(out, "test-org/console#12") {
		t.Errorf("the hive's own escalated PR must stay listed:\n%s", out)
	}
	for _, banned := range []string{"#1469", "#1470", "original author agent: bump"} {
		if strings.Contains(out, banned) {
			t.Errorf("work list must not offer %q:\n%s", banned, out)
		}
	}

	s := reviewerMultiRepoScheduler(t, 6, foreignOnly)
	if _, workList, reason := s.reviewerLaneGate(); reason != reviewerLaneIdleNothingToAdjudicate || workList != "" {
		t.Errorf("lane with only foreign rows: reason = %q, work list = %q; want idle", reason, workList)
	}
	if got := s.ReviewerLaneQueuedWork("adjudicator"); got == nil || *got != 0 {
		t.Errorf("ReviewerLaneQueuedWork = %v, want 0", got)
	}
	for _, m := range s.BuildKickMessages(&github.ActionableResult{}, []string{"adjudicator"}) {
		if m.Agent == "adjudicator" {
			t.Errorf("adjudicator must not be kicked for PRs it must skip:\n%s", m.Message)
		}
	}
}

// hivecommons/hive#28677: a repository held below the lane's minimum ACMM
// level keeps its needs-human queue for people — the lane is dormant there,
// as it would be if the whole hive ran at that level — and one held below the
// close-authority level is adjudicated without close authority.
func TestReviewerLaneFollowsRepoLevel(t *testing.T) {
	SetReviewerLaneRepoLevel(func(repo string) int {
		switch repo {
		case "test-org/low":
			return 3 // below reviewerLaneMinACMMLevel: not adjudicated at all
		case "test-org/mid":
			return 5 // lane runs, close authority does not
		default:
			return 6
		}
	})
	t.Cleanup(func() { SetReviewerLaneRepoLevel(nil) })

	rows := []string{
		`{"number":1,"repo":"test-org/low","title":"held below the lane","agent":"scanner","escalated":true,"hive_bot_authored":true}`,
		`{"number":2,"repo":"test-org/mid","title":"held below close authority","agent":"scanner","escalated":true,"hive_bot_authored":true}`,
		`{"number":3,"repo":"test-org/console","title":"at the hive level","agent":"scanner","escalated":true,"hive_bot_authored":true}`,
	}
	data := `{"ci_failing":[` + strings.Join(rows, ",") + `]}`

	got := reviewerWorkRows([]byte(data))
	if len(got) != 2 {
		t.Fatalf("work rows = %d, want 2 (the L3 repo's row must be left to people):\n%v", len(got), got)
	}
	list := formatReviewerWorkList([]byte(data))
	if strings.Contains(list, "#1 ") || strings.Contains(list, "held below the lane") {
		t.Errorf("a repository held below the lane's minimum level must not be adjudicated:\n%s", list)
	}
	if !strings.Contains(list, "test-org/mid#2") {
		t.Errorf("a repository held at the lane's minimum level stays adjudicable:\n%s", list)
	}
	if !strings.Contains(list, "close: operator-only") || !strings.Contains(list, "held at ACMM L5") {
		t.Errorf("a row held below the close-authority level must carry the operator-only close note:\n%s", list)
	}
	// Exactly one close note, and it belongs to the held repo's row.
	if n := strings.Count(list, "close: operator-only"); n != 1 {
		t.Fatalf("close notes = %d, want 1:\n%s", n, list)
	}
	midAt, noteAt := strings.Index(list, "test-org/mid#2"), strings.Index(list, "close: operator-only")
	if midAt < 0 || noteAt < midAt {
		t.Errorf("the close note must belong to the held repo's row:\n%s", list)
	}

	// Without a resolver installed the lane lists everything, as before.
	SetReviewerLaneRepoLevel(nil)
	if got := reviewerWorkRows([]byte(data)); len(got) != 3 {
		t.Fatalf("no resolver installed: work rows = %d, want 3", len(got))
	}
}

// The reviewer lane's merge-after-green clause must not promise a sweep merge
// for a PR in a repository held at a hold-gated level below the hive's
// (hivecommons/hive#28677): such a PR carries ready-for-review once repaired.
func TestReviewerLaneMergeAfterGreenNamesHeldRepoRows(t *testing.T) {
	s := reviewerTestScheduler(t, 6, `{"ci_failing":[
  {"number":7,"repo":"test-org/mid","title":"escalated in a held repo","agent":"scanner","escalated":true,"hive_bot_authored":true}
]}`)
	SetReviewerLaneRepoLevel(func(repo string) int {
		if repo == "test-org/mid" {
			return 5
		}
		return 6
	})
	t.Cleanup(func() { SetReviewerLaneRepoLevel(nil) })

	if !reviewerLaneHeldRepoRows() {
		t.Fatal("a row in a repository held at L5 must count as a held-repo row")
	}
	label := "`" + github.ReadyForReviewLabelName() + "`"
	got := s.reviewerLaneMergeAfterGreen("adjudicator", true)
	if !strings.Contains(got, label) || strings.Contains(got, "the moment its checks are green") {
		t.Errorf("merge-after-green for a held-repo row must name %s and not promise a sweep merge, got:\n%s", label, got)
	}
	if got := s.reviewerLaneMergeAfterGreen("adjudicator", false); !strings.Contains(got, "the moment its checks are green") {
		t.Errorf("an L6 lane without held-repo rows keeps the sweep wording, got:\n%s", got)
	}

	// The rendered contract carries the same clause (the template and the
	// hardcoded builder agree — the parity test pins the rest).
	workList := s.buildReviewerWorkList()
	if workList == "" {
		t.Fatal("fixture produced no work list")
	}
	for name, rendered := range map[string]string{
		"template":  s.renderReviewerLaneTemplate("adjudicator", &github.ActionableResult{}, 6, workList, true, nil),
		"hardcoded": s.buildReviewerMessageHardcoded("adjudicator", 6, workList, true, nil),
	} {
		if !strings.Contains(rendered, label) {
			t.Errorf("%s contract lost the held-repo merge-after-green clause:\n%s", name, rendered)
		}
		if !strings.Contains(rendered, "close: operator-only") {
			t.Errorf("%s contract lost the close-authority carve-out:\n%s", name, rendered)
		}
	}
}
