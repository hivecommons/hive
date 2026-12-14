package dashboard

import (
	"context"
	"strings"
	"testing"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/github"
)

// The fix-pr prompt carries the merge-queue note only for a PR whose base
// is queue-gated (hivecommons/hive#22647).
func TestFixPRInstruction_QueueGatedNoteOnlyOnGatedBase(t *testing.T) {
	gated := fixPRInstruction([]WSFixPR{{Repo: "o/r", Number: 1, HeadSHA: "abc", BaseRef: "main", QueueGated: true}}, fixqueue.ModeSpawn)
	if want := "  - merge queue: " + github.QueueGatedBaseSyncNote("main") + "\n"; !strings.Contains(gated, want) {
		t.Errorf("gated prompt missing %q:\n%s", want, gated)
	}
	ungated := fixPRInstruction([]WSFixPR{{Repo: "o/r", Number: 2, HeadSHA: "abc", BaseRef: "main"}}, fixqueue.ModeSpawn)
	if strings.Contains(ungated, "merge queue") {
		t.Errorf("ungated prompt must not carry the merge-queue note:\n%s", ungated)
	}
	mixed := fixPRInstruction([]WSFixPR{
		{Repo: "o/r", Number: 3, HeadSHA: "abc", BaseRef: "main", QueueGated: true},
		{Repo: "o/r", Number: 4, HeadSHA: "def", BaseRef: "v6"},
	}, fixqueue.ModeSpawn)
	if strings.Count(mixed, "merge queue re-tests") != 1 || strings.Contains(mixed, "against v6") {
		t.Errorf("only the gated PR of a coalesced prompt carries the note:\n%s", mixed)
	}
}

// sendFixTask reads each PR's base and asks the installed queue-gate check,
// so a gated base gets the note and an ungated one does not.
func TestSendFixTask_QueueGatedBase(t *testing.T) {
	restore := github.SetQueueGatedBaseCheck(func(repo, base string) bool {
		return repo == "queue-org/repo" && base == "main"
	})
	defer restore()
	hub, _ := covK2Hub(t)
	bases := map[int]string{1: "main", 2: "release-1"}
	hub.fixPRReadHook = func(_ context.Context, _ string, number int) (*gh.PullRequest, error) {
		return &gh.PullRequest{Base: &gh.PullRequestBranch{Ref: gh.Ptr(bases[number])}}, nil
	}
	c := &ContributorConnection{}

	msg := hub.sendFixTask(c, "gate-user", &fixqueue.Dispatch{ID: "gated", Mode: fixqueue.ModeBoundary,
		Items: []fixqueue.Item{{Repo: "queue-org/repo", Number: 1}}}, false)
	if len(msg.FixPRs) != 1 || !msg.FixPRs[0].QueueGated || msg.FixPRs[0].BaseRef != "main" {
		t.Fatalf("gated PR: fix_prs = %+v", msg.FixPRs)
	}
	if !strings.Contains(msg.Prompt, github.QueueGatedBaseSyncNote("main")) {
		t.Errorf("gated prompt missing the merge-queue note:\n%s", msg.Prompt)
	}

	msg = hub.sendFixTask(c, "gate-user", &fixqueue.Dispatch{ID: "ungated", Mode: fixqueue.ModeBoundary,
		Items: []fixqueue.Item{{Repo: "queue-org/repo", Number: 2}}}, false)
	if len(msg.FixPRs) != 1 || msg.FixPRs[0].QueueGated {
		t.Fatalf("ungated PR: fix_prs = %+v", msg.FixPRs)
	}
	if strings.Contains(msg.Prompt, "merge queue") {
		t.Errorf("ungated prompt must not carry the merge-queue note:\n%s", msg.Prompt)
	}
}

// With no queue-gate check installed the hub does not read the base at all.
func TestSendFixTask_NoQueueGateCheckSkipsBaseRead(t *testing.T) {
	restore := github.SetQueueGatedBaseCheck(nil)
	defer restore()
	hub, _ := covK2Hub(t)
	hub.fixPRReadHook = func(context.Context, string, int) (*gh.PullRequest, error) {
		t.Error("the PR was read with no queue-gate check installed")
		return nil, nil
	}
	msg := hub.sendFixTask(&ContributorConnection{}, "gate-user", &fixqueue.Dispatch{ID: "none", Mode: fixqueue.ModeBoundary,
		Items: []fixqueue.Item{{Repo: "queue-org/repo", Number: 1, Title: "red", URL: "https://github.com/queue-org/repo/pull/1", HeadSHA: "abc123"}}}, false)
	if msg.FixPRs[0].QueueGated || strings.Contains(msg.Prompt, "merge queue") {
		t.Errorf("no check installed: fix_prs = %+v prompt:\n%s", msg.FixPRs, msg.Prompt)
	}
}
