package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/convergence"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// Active stacking in relay selection (hivecommons/hive#22903): a candidate
// held only by an open GitHub blocker whose fix is in a stackable open PR is
// offered as the next layer of that PR's native stack; anything else keeps
// today's hold, and mode off leaves the offer byte-identical.

func stackingConn() *ContributorConnection {
	return &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "contributor"},
		lastPong: time.Now(),
	}
}

// stackingSnapshot offers #2 (blocked by #1) and, when withReady, #3.
func stackingSnapshot(t *testing.T, mode string, prereq *ghpkg.PullRequest, withReady bool) (*ContributeWSHub, *Server) {
	t.Helper()
	// A fresh ledger directory per hub, so one hub's lease is never another's.
	t.Setenv("HIVE_CONTRIBUTORS_DIR", t.TempDir())
	hub, server := covK2Hub(t)
	server.deps.Config.Governor.StackedPRs.Mode = mode
	hub.relayNativeStacks = func() bool { return true }
	blocked := intgIssue(2, "second step", "bob", nil)
	blocked["depends_on"] = []any{map[string]any{"key": "myorg/repo1#1", "resolved": false}}
	issues := []map[string]any{blocked}
	if withReady {
		issues = append(issues, intgIssue(3, "independent work", "bob", nil))
	}
	setStatusIssues(server, issues...)
	if prereq != nil {
		server.statusMu.Lock()
		server.status.Repos[0].OpenPrs = []any{FrontendPR{PullRequest: *prereq}}
		server.statusMu.Unlock()
	}
	return hub, server
}

func stackingPrereq() *ghpkg.PullRequest {
	return &ghpkg.PullRequest{
		Repo: "myorg/repo1", Number: 500, State: ghpkg.PRStateOpen, Author: "hive-app[bot]",
		HeadRef: "hive/fix-1", HeadRepo: "myorg/repo1", BaseRef: "main", AppAuthored: true,
		LinkedIssues: []ghpkg.PRLinkedIssue{{Number: 1}},
	}
}

func TestRelayStacking_BlockedIssueOfferedAsLayer(t *testing.T) {
	hub, _ := stackingSnapshot(t, config.StackModeDependent, stackingPrereq(), false)
	msg := hub.selectTask(stackingConn())
	if msg == nil || msg.Type != "task_assign" || msg.Number != 2 {
		t.Fatalf("the stackable blocked issue must be offered, got %+v", msg)
	}
	for _, want := range []string{"Stacked dispatch", "open PR #500", "'hive/fix-1'", "--base hive/fix-1", "Stacked on #500", "Do not push to #500's branch"} {
		if !strings.Contains(msg.Prompt, want) {
			t.Errorf("prompt missing %q:\n%s", want, msg.Prompt)
		}
	}
}

func TestRelayStacking_PersonPRWithoutRecordHolds(t *testing.T) {
	for name, mutate := range map[string]func(*ghpkg.PullRequest){
		"person's PR": func(p *ghpkg.PullRequest) { p.AppAuthored = false; p.Author = "carol"; p.HiveAttributed = true },
		"fork":        func(p *ghpkg.PullRequest) { p.FromFork = true; p.HeadRepo = "carol/repo1" },
	} {
		pr := stackingPrereq()
		mutate(pr)
		hub, _ := stackingSnapshot(t, config.StackModeDependent, pr, false)
		if msg := hub.selectTask(stackingConn()); msg != nil && msg.Type == "task_assign" {
			t.Fatalf("%s: #%d assigned while its blocker's PR is not a trusted prerequisite", name, msg.Number)
		}
	}
	// No native stacks: held as today too.
	hub, _ := stackingSnapshot(t, config.StackModeDependent, stackingPrereq(), false)
	hub.relayNativeStacks = func() bool { return false }
	if msg := hub.selectTask(stackingConn()); msg != nil && msg.Type == "task_assign" {
		t.Fatalf("#%d assigned without native stacks", msg.Number)
	}
}

func TestRelayStacking_ModeOffOfferIsByteIdentical(t *testing.T) {
	baseHub, _ := stackingSnapshot(t, "", stackingPrereq(), true)
	baseHub.relayNativeStacks = func() bool { t.Fatal("mode off must never ask the native-stack probe"); return false }
	want := baseHub.selectTask(stackingConn())
	if want == nil || want.Type != "task_assign" || want.Number != 3 {
		t.Fatalf("baseline must offer only the ready issue, got %+v", want)
	}
	hub, _ := stackingSnapshot(t, config.StackModeOff, stackingPrereq(), true)
	hub.relayNativeStacks = baseHub.relayNativeStacks
	got := hub.selectTask(stackingConn())
	if got == nil || got.Number != want.Number || got.Prompt != want.Prompt {
		t.Fatalf("mode off changed the relay offer:\ngot:  %+v\nwant: %+v", got, want)
	}
}

func TestOnlyNativeBlockers(t *testing.T) {
	deps := []ghpkg.IssueDependency{{Key: "myorg/repo1#1"}, {Key: "myorg/repo1#9", Resolved: true}}
	blocked := func(blockers ...string) contributorAdmissionDecision {
		return contributorAdmissionDecision{reason: contributorAdmissionReasonDependencyBlocked,
			convergence: convergence.Decision{Reason: convergence.ReasonWaitingForDependency, Blockers: blockers}}
	}
	if !onlyNativeBlockers(blocked("myorg/repo1#1"), deps) {
		t.Fatal("an open native edge alone is stackable")
	}
	if onlyNativeBlockers(blocked("myorg/repo1#1", "bd-123"), deps) {
		t.Fatal("a bead-ledger edge keeps the hold")
	}
	if onlyNativeBlockers(blocked("myorg/repo1#9"), deps) {
		t.Fatal("a resolved edge is not an open native blocker")
	}
	unknown := blocked("myorg/repo1#1")
	unknown.reason = contributorAdmissionReasonDependencyUnknown
	unknown.convergence.Reason = convergence.ReasonDependencyUnknown
	if onlyNativeBlockers(unknown, deps) {
		t.Fatal("an unknown dependency keeps the hold")
	}
}
