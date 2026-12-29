package dashboard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

const creditRepairBot = "hive-bot[bot]"

// creditRepairTask hands the reader relay org/r#7, opened by author and red on
// the sign-off check, and returns the task it gets, or nil.
func creditRepairTask(t *testing.T, author string, access fixAccess, caps ...string) *WSMessage {
	t.Helper()
	lp := newLentPushHub(t, config.FixLentPushAlways)
	api := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(api.Close)
	client := github.NewClientForTest(api.URL, "org", []string{"r"}, lp.hub.logger)
	client.SetAppBotLogin(creditRepairBot)
	lp.srv.deps.GHClient = client
	lp.hub.fixPushAccessHook = fixAccessByLogin(map[string]fixAccess{"reader": access}, fixAccessAllowed)
	live := &gh.PullRequest{State: gh.Ptr("open"), Head: &gh.PullRequestBranch{SHA: gh.Ptr("abc")}, Base: &gh.PullRequestBranch{Ref: gh.Ptr("v6")}}
	lp.hub.fixPRReadHook = func(context.Context, string, int) (*gh.PullRequest, error) { return live, nil }
	noteRework(lp.store, "org/r", 7, stagelabels.ReturnedToContributor, author)
	lp.seedFacts(fixPushFactsEntry{author: author, headRepo: "org/r", headRef: "feat", headSHA: "abc"})
	lp.reader.capabilities = fixCaps(append([]string{capFixPRInterrupt, capFixLentPush}, caps...)...)
	lp.hub.fixQueue().Enqueue("", fixqueue.Item{
		Repo: "org/r", Number: 7, HeadSHA: "abc", Author: author, OpenedAt: time.Now().Add(-time.Hour),
		Cause: fixqueue.Cause{Check: github.SquashSignoffCheck},
	})
	if msg := lp.hub.selectFixTask(lp.reader); msg != nil && msg.Type == "task_assign" {
		return msg
	}
	return nil
}

func TestCreditRepairTaskGoesToTheBranchOwner(t *testing.T) {
	const ownCommand = "git fetch https://github.com/org/r v6 && " + github.AICreditRewritePipeline
	const lentCommand = "$HIVE_FIX_PUSH --pr org/r#7 --drop-ai-credit"
	for _, tc := range []struct {
		name, author string
		access       fixAccess
		caps         []string
		offered      bool
		rewrite      bool
		want, not    string
	}{
		{name: "the author's own relay", author: "reader", access: fixAccessAllowed, offered: true, rewrite: true, want: ownCommand, not: lentCommand},
		{name: "a hive PR, own login", author: creditRepairBot, access: fixAccessAllowed, offered: true, rewrite: true, want: ownCommand, not: lentCommand},
		{name: "a hive PR, lent key", author: creditRepairBot, access: fixAccessDenied, caps: []string{capFixLentRewrite}, offered: true, rewrite: true, want: lentCommand, not: ownCommand},
		{name: "a hive PR, lent key, older relay", author: creditRepairBot, access: fixAccessDenied, offered: true, want: "Push nothing for it", not: "--drop-ai-credit"},
		{name: "the author's own relay, lent key, older relay", author: "reader", access: fixAccessDenied, offered: true, want: "This branch is yours, but this relay cannot rewrite it", not: "That is not you"},
		{name: "another contributor's PR", author: "alice", access: fixAccessAllowed},
		{name: "another contributor's PR, lent key", author: "alice", access: fixAccessDenied, caps: []string{capFixLentRewrite}},
		{name: "a person named like the bot", author: "hive-bot", access: fixAccessAllowed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg := creditRepairTask(t, tc.author, tc.access, tc.caps...)
			if !tc.offered {
				if msg != nil {
					t.Fatalf("offered a repair it may not make:\n%s", msg.Prompt)
				}
				return
			}
			if msg == nil || len(msg.FixPRs) != 1 {
				t.Fatal("no task")
			}
			pr := msg.FixPRs[0]
			if pr.MessageRewrite != tc.rewrite || pr.BaseRef != "v6" {
				t.Errorf("message_rewrite = %v, base_ref = %q; want %v and v6", pr.MessageRewrite, pr.BaseRef, tc.rewrite)
			}
			// A lent repair is a rewrite, so the standing rule must allow it.
			blanket := strings.Contains(msg.Prompt, "It cannot force-push, so never rebase, squash or amend")
			excepted := strings.Contains(msg.Prompt, "The one exception is the --drop-ai-credit run described below")
			if pr.LentPush && (blanket == pr.MessageRewrite || excepted != pr.MessageRewrite) {
				t.Errorf("message_rewrite = %v, but blanket rule = %v and exception = %v:\n%s", pr.MessageRewrite, blanket, excepted, msg.Prompt)
			}
			if !strings.Contains(msg.Prompt, tc.want) || strings.Contains(msg.Prompt, tc.not) {
				t.Errorf("prompt must carry %q and not %q:\n%s", tc.want, tc.not, msg.Prompt)
			}
		})
	}
}

func TestCreditRepairPromptOnlyForTheSignoffCheck(t *testing.T) {
	pr := WSFixPR{Repo: "org/r", Number: 7, HeadSHA: "abc", Author: "reader", BaseRef: "v6", FailingChecks: []string{"build"}}
	if got := fixPRCreditRepairInstruction(pr, "reader"); got != "" {
		t.Errorf("a build failure got the repair: %q", got)
	}
	pr.FailingChecks = []string{github.SquashSignoffCheck}
	pr.RerouteFrom = "alice"
	got := fixPRCreditRepairInstruction(pr, "reader")
	if !strings.Contains(got, "on a replacement branch of your own only") || !strings.Contains(got, "authorship and Signed-off-by stay") {
		t.Errorf("a rerouted PR must be repaired on the replacement branch only: %q", got)
	}
	// A relay that is neither the author's nor the hive's is told it may not
	// rewrite the branch; the author's own relay, which cannot run the
	// rewrite, is told so without being mistaken for somebody else.
	pr.RerouteFrom = ""
	if got := fixPRCreditRepairInstruction(pr, "alice"); !strings.Contains(got, "this task may not rewrite that branch") {
		t.Errorf("another contributor's relay must be refused the rewrite: %q", got)
	}
	if got := fixPRCreditRepairInstruction(pr, "reader"); !strings.Contains(got, "This branch is yours, but this relay cannot rewrite it") {
		t.Errorf("the author's own relay must not be told the branch is not theirs: %q", got)
	}
}
