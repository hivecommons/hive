package dashboard

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/worksource"
)

func TestTaskPromptForkCheckoutUsesSupportedGHSyntax(t *testing.T) {
	prompt := buildTaskPromptForContributor(
		worksource.Ref{Repo: "acme/widgets", Number: 42}, "fix checkout", false, "")

	want := "gh repo fork acme/widgets --clone=true -- $HIVE_WORKSPACE_DIR/acme/widgets"
	if !strings.Contains(prompt, want) {
		t.Fatalf("fork prompt missing supported clone command %q:\n%s", want, prompt)
	}
	if strings.Contains(prompt, "--remote=true") {
		t.Fatalf("fork prompt still contains gh's rejected --remote flag:\n%s", prompt)
	}
	if !strings.Contains(prompt, "'origin' for your fork and 'upstream' for the source repo") {
		t.Fatalf("fork prompt does not define the remote invariant:\n%s", prompt)
	}
}

func TestTaskPromptPushCheckoutSkipsImpossibleFork(t *testing.T) {
	prompt := buildTaskPromptForContributor(
		worksource.Ref{Repo: "alice/widgets", Number: 42}, "fix checkout", true, "")

	want := "gh repo clone alice/widgets $HIVE_WORKSPACE_DIR/alice/widgets -- --origin upstream"
	if !strings.Contains(prompt, want) {
		t.Fatalf("direct-push prompt missing clone command %q:\n%s", want, prompt)
	}
	if strings.Contains(prompt, "gh repo fork") || strings.Contains(prompt, "do NOT have push access") {
		t.Fatalf("direct-push prompt still instructs the contributor to fork:\n%s", prompt)
	}
	if !strings.Contains(prompt, "Push your branch to the 'upstream' remote") {
		t.Fatalf("direct-push prompt does not carry the push destination:\n%s", prompt)
	}
}

// Regression coverage for hivecommons/hive#7790.
//
// A task revoked or aborted mid-edit leaves its uncommitted changes in the
// shared checkout, and every later task on that repo is told to reuse that
// checkout. The prompt covered the BRANCH it might find there (#5729) but said
// nothing about the TREE: on projectbluefin/utah one revoked task left three
// modified files behind and the next four tasks all started from them. The
// prompt has to tell the agent to look, to set the leftovers aside without
// destroying or committing them, and to prefer a worktree — in both checkout
// variants, since the reuse-the-clone clause exists in each.
func TestTaskPromptReusedCheckoutMustBeCleanBeforeBranching(t *testing.T) {
	for _, tc := range []struct {
		name    string
		canPush bool
	}{
		{"fork checkout", false},
		{"direct-push checkout", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prompt := buildTaskPromptForContributor(
				worksource.Ref{Repo: "acme/widgets", Number: 42}, "fix checkout", tc.canPush, "")

			for _, want := range []string{
				// Name the hazard, so an agent that finds a dirty tree knows it
				// is someone else's work and not a repository quirk.
				"UNCOMMITTED",
				// Look before branching.
				"Before creating your branch, run 'git status'",
				// Preserve, never destroy and never ship.
				`git stash push -u -m "hive leftover"`,
				"never discard them and never commit them",
				"confirm the tree is clean",
				// The shape that made the utah PRs leak-free by luck.
				"Prefer 'git worktree add' for your task branch",
			} {
				if !strings.Contains(prompt, want) {
					t.Errorf("prompt is missing the checkout-hygiene text %q:\n%s", want, prompt)
				}
			}
			// The hygiene step has to come BEFORE the branch instruction it
			// protects: an agent reads the prompt top to bottom and forms its
			// plan as it goes (#5729).
			hygiene := strings.Index(prompt, "run 'git status'")
			branch := strings.Index(prompt, "git checkout -b <your-branch>")
			if hygiene < 0 || branch < 0 || hygiene > branch {
				t.Errorf("the git status check (at %d) must precede the branch instruction (at %d):\n%s", hygiene, branch, prompt)
			}
			// Guard against a destructive rewording: the leftovers belong to
			// somebody, and an operator must be able to recover them.
			for _, forbidden := range []string{"git reset --hard", "git clean", "git checkout -- ."} {
				if strings.Contains(prompt, forbidden) {
					t.Errorf("prompt must never tell the agent to destroy leftovers with %q:\n%s", forbidden, prompt)
				}
			}
		})
	}
}

func TestRunStagePromptNamesPerStageWorktree(t *testing.T) {
	prompt := runStageWorktreePrompt("acme/widgets", "acme/widgets#8346", StageImplement, 9)
	for _, want := range []string{
		`run stage "implement" generation 9`,
		`$HIVE_WORKSPACE_DIR/runs/acme-widgets-8346/implement-9`,
		`git -C "$HIVE_WORKSPACE_DIR/acme/widgets" worktree add --detach`,
		"do all edits and git status checks in that worktree, not in the shared checkout",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("run stage prompt missing %q:\n%s", want, prompt)
		}
	}
}

func TestContributorCanPushOwnRepositoryWithoutAPI(t *testing.T) {
	hub := &ContributeWSHub{}
	if !hub.contributorCanPush("Alice/widgets", "alice") {
		t.Fatal("repository owner must use direct-push workflow even without a GitHub client")
	}
	if hub.contributorCanPush("acme/widgets", "alice") {
		t.Fatal("unknown collaborator permission must fall back to fork workflow")
	}
}

func TestContributorCanPushUsesEffectiveGitHubPermission(t *testing.T) {
	for _, tc := range []struct {
		name       string
		permission string
		status     int
		want       bool
	}{
		{name: "admin", permission: "admin", status: http.StatusOK, want: true},
		{name: "write", permission: "write", status: http.StatusOK, want: true},
		{name: "read", permission: "read", status: http.StatusOK, want: false},
		{name: "lookup failure", status: http.StatusForbidden, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/repos/acme/widgets/collaborators/alice/permission" {
					t.Errorf("permission request path = %q", r.URL.Path)
				}
				w.WriteHeader(tc.status)
				if tc.status == http.StatusOK {
					_, _ = w.Write([]byte(`{"permission":"` + tc.permission + `"}`))
				}
			}))
			defer api.Close()

			client := ghpkg.NewClientForTest(api.URL, "acme", []string{"widgets"}, slog.Default())
			hub := &ContributeWSHub{
				server: &Server{deps: &Dependencies{Ctx: context.Background(), GHClient: client}},
				logger: slog.Default(),
			}
			if got := hub.contributorCanPush("acme/widgets", "alice"); got != tc.want {
				t.Fatalf("contributorCanPush() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestContributorCanCloseIssueUsesEffectiveGitHubPermission(t *testing.T) {
	for _, tc := range []struct {
		name       string
		permission string
		status     int
		want       bool
		reads      int
	}{
		{name: "admin", permission: "admin", status: http.StatusOK, want: true, reads: 1},
		{name: "maintain", permission: "maintain", status: http.StatusOK, want: true, reads: 1},
		{name: "write", permission: "write", status: http.StatusOK, want: true, reads: 1},
		{name: "triage", permission: "triage", status: http.StatusOK, want: true, reads: 1},
		{name: "read", permission: "read", status: http.StatusOK, want: false, reads: 1},
		{name: "lookup failure", status: http.StatusForbidden, want: false, reads: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reads++
				if r.URL.Path != "/repos/acme/widgets/collaborators/alice/permission" {
					t.Errorf("permission request path = %q", r.URL.Path)
				}
				w.WriteHeader(tc.status)
				if tc.status == http.StatusOK {
					_, _ = w.Write([]byte(`{"permission":"` + tc.permission + `"}`))
				}
			}))
			defer api.Close()

			client := ghpkg.NewClientForTest(api.URL, "acme", []string{"widgets"}, slog.Default())
			hub := &ContributeWSHub{
				server: &Server{deps: &Dependencies{Ctx: context.Background(), GHClient: client}},
				logger: slog.Default(),
			}
			got, _ := hub.contributorCanCloseIssue(context.Background(), "acme/widgets", "alice")
			again, _ := hub.contributorCanCloseIssue(context.Background(), "acme/widgets", "alice")
			if got != tc.want || again != tc.want {
				t.Fatalf("contributorCanCloseIssue() = %v, %v; want %v", got, again, tc.want)
			}
			if reads != tc.reads {
				t.Fatalf("permission reads = %d, want %d", reads, tc.reads)
			}
			if tc.status != http.StatusOK {
				if waiting, checked := hub.closeCapabilityWait("acme/widgets"); waiting || checked != 0 {
					t.Fatalf("lookup failure became a capability observation: waiting=%v checked=%d", waiting, checked)
				}
			}
		})
	}
}

func TestIssueRequiresCloseCapability(t *testing.T) {
	for _, tc := range []struct {
		name, direction string
		labels          []string
		want            bool
	}{
		{name: "verified done", labels: []string{ghpkg.AlreadyDoneLabel}, want: true},
		{name: "likely done", labels: []string{ghpkg.LikelyDoneLabel}, want: true},
		{name: "explicit close", direction: "Close this issue as completed", want: true},
		{name: "close duplicate", direction: "close as duplicate", want: true},
		{name: "close not planned", direction: "close as not planned", want: true},
		{name: "close it", direction: "close it", want: true},
		{name: "polite close", direction: "Please close", want: true},
		{name: "punctuated close", direction: "Close.", want: true},
		{name: "wontfix", direction: "close as wontfix", want: true},
		{name: "passive close", direction: "This can be closed", want: true},
		{name: "no other work remains", direction: "No other work remains; close it", want: true},
		{name: "close premature", direction: "We're not ready to close it", want: false},
		{name: "actual work remains", direction: "Work remains; close it after the fix", want: false},
		{name: "close checklist", direction: "close the checklist", want: true},
		{name: "no work remains before close", direction: "no work remains; close it", want: true},
		{name: "work direction supersedes close label", labels: []string{ghpkg.VerifyCloseLabel}, direction: "finish the remaining work", want: false},
		{name: "work remains", direction: "Do not close this issue; work remains", want: false},
		{name: "ordinary work", labels: []string{"bug"}, direction: "add a regression test", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := issueRequiresCloseCapability(tc.labels, tc.direction); got != tc.want {
				t.Fatalf("issueRequiresCloseCapability(%v, %q) = %v, want %v", tc.labels, tc.direction, got, tc.want)
			}
		})
	}
}

func TestIssueRequiresCloseCapabilityForUnreadStandingDirection(t *testing.T) {
	if !issueRequiresCloseCapabilityForDirection([]string{"bug"}, "", time.Now()) {
		t.Fatal("a standing direction whose text was not read must fail closed")
	}
	if issueRequiresCloseCapabilityForDirection([]string{"bug"}, "finish the remaining work", time.Now()) {
		t.Fatal("an ordinary direction that was read must remain eligible for ordinary work")
	}
}

func TestCloseCapabilityWaitAndStageTrackerState(t *testing.T) {
	hub := &ContributeWSHub{closeCapabilities: map[string]closeCapabilityObservation{
		closeCapabilityKey("acme/widgets", "alice"): {verified: time.Now()},
	}}
	item := StageTrackerItem{
		Kind: "issue", Repo: "acme/widgets", Number: 7,
		Labels:    []string{ghpkg.AlreadyDoneLabel},
		Ownership: &Ownership{Verb: OwnershipVerbClose},
	}
	ordinary := item
	ordinary.Ownership = nil
	ordinary.Caption = "Owner gave a direction"
	applyStageTrackerCloseCapabilityWait(&ordinary, hub, "Add a regression test")
	if ordinary.Caption != "Owner gave a direction" {
		t.Fatalf("ordinary direction caption = %q", ordinary.Caption)
	}
	applyStageTrackerCloseCapabilityWait(&item, hub, "")
	if item.Caption != "Awaiting a close-capable worker" {
		t.Fatalf("caption = %q", item.Caption)
	}
	if item.StageActor == nil || item.StageActor.Kind != StageActorNone || !strings.Contains(item.StageActor.Why, "verified permission") {
		t.Fatalf("actor = %+v", item.StageActor)
	}
}
