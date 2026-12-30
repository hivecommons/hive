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
// check, and returns the task it gets, or nil. named is
// contribute.hive_pr_rewrite_logins.
func creditRepairTask(t *testing.T, check, author string, access fixAccess, named []string, headRepo string, caps ...string) *WSMessage {
	t.Helper()
	lp := newLentPushHub(t, config.FixLentPushAlways)
	api := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(api.Close)
	client := github.NewClientForTest(api.URL, "org", []string{"r"}, lp.hub.logger)
	client.SetAppBotLogin(creditRepairBot)
	lp.srv.deps.GHClient = client
	lp.srv.deps.Config.Contribute.HivePRRewriteLogins = named
	lp.hub.fixPushAccessHook = fixAccessByLogin(map[string]fixAccess{"reader": access}, fixAccessAllowed)
	live := &gh.PullRequest{State: gh.Ptr("open"), Head: &gh.PullRequestBranch{SHA: gh.Ptr("abc"), Ref: gh.Ptr("feat"), Repo: &gh.Repository{FullName: gh.Ptr(headRepo)}}, Base: &gh.PullRequestBranch{Ref: gh.Ptr("v6")}}
	lp.hub.fixPRReadHook = func(context.Context, string, int) (*gh.PullRequest, error) { return live, nil }
	noteRework(lp.store, "org/r", 7, stagelabels.ReturnedToContributor, author)
	lp.seedFacts(fixPushFactsEntry{author: author, headRepo: headRepo, headRef: "feat", headSHA: "abc", maintainerCanModify: true})
	lp.reader.capabilities = fixCaps(append([]string{capFixPRInterrupt, capFixLentPush}, caps...)...)
	lp.hub.fixQueue().Enqueue("", fixqueue.Item{
		Repo: "org/r", Number: 7, HeadSHA: "abc", Author: author, OpenedAt: time.Now().Add(-time.Hour),
		Cause: fixqueue.Cause{Check: check},
	})
	if msg := lp.hub.selectFixTask(lp.reader); msg != nil && msg.Type == "task_assign" {
		return msg
	}
	return nil
}

func TestCreditRepairTaskGoesToTheBranchOwner(t *testing.T) {
	const command = "$HIVE_FIX_PUSH --pr org/r#7 --drop-ai-credit"
	able := []string{capFixMessageRewrite}
	named := []string{"reader"}
	for _, tc := range []struct {
		name, author string
		access       fixAccess
		caps         []string
		named        []string
		headRepo     string
		offered      bool
		rewrite      bool
		want, not    string
	}{
		{name: "the author's own relay, own login", author: "reader", access: fixAccessAllowed, caps: able, offered: true, rewrite: true, want: command, not: "git push --force-with-lease"},
		{name: "the author's own relay, own login, from a fork", author: "reader", access: fixAccessAllowed, caps: able, headRepo: "reader/r", offered: true, rewrite: true, want: command, not: "git push --force-with-lease"},
		{name: "the author's own relay, lent key", author: "reader", access: fixAccessDenied, caps: able, offered: true, rewrite: true, want: command, not: "may not rewrite"},
		{name: "the author's own relay, own login, older relay", author: "reader", access: fixAccessAllowed, offered: true, want: "This branch is yours, but this relay cannot rewrite it", not: command},
		{name: "the author's own relay, lent key, older relay", author: "reader", access: fixAccessDenied, offered: true, want: "This branch is yours, but this relay cannot rewrite it", not: command},
		{name: "a hive PR, nobody named", author: creditRepairBot, access: fixAccessAllowed, caps: able},
		{name: "a hive PR, lent key, nobody named", author: creditRepairBot, access: fixAccessDenied, caps: able},
		{name: "a hive PR, somebody else named", author: creditRepairBot, access: fixAccessAllowed, caps: able, named: []string{"bob"}},
		{name: "a hive PR, named, own login", author: creditRepairBot, access: fixAccessAllowed, caps: able, named: named, offered: true, rewrite: true, want: command, not: "may not rewrite"},
		{name: "a hive PR, named, lent key", author: creditRepairBot, access: fixAccessDenied, caps: able, named: named, offered: true, rewrite: true, want: command, not: "may not rewrite"},
		{name: "a hive PR, named, older relay", author: creditRepairBot, access: fixAccessDenied, named: named, offered: true, want: "this task may not rewrite that branch. Push nothing for it", not: command},
		{name: "a hive PR whose branch is in a fork, named", author: creditRepairBot, access: fixAccessAllowed, caps: able, named: named, headRepo: "bob/r", offered: true, want: "this task may not rewrite that branch", not: command},
		{name: "another contributor's PR", author: "alice", access: fixAccessAllowed, caps: able, named: named},
		{name: "another contributor's PR, lent key", author: "alice", access: fixAccessDenied, caps: able, named: named},
		{name: "a person named like the bot", author: "hive-bot", access: fixAccessAllowed, caps: able, named: named},
	} {
		// This project's check and the one of the repositories that run the
		// shared workflow lead to the same offers and the same repair.
		for _, check := range []string{github.SquashSignoffCheck, github.AICreditCheck} {
			t.Run(tc.name+"/"+check, func(t *testing.T) {
				headRepo := tc.headRepo
				if headRepo == "" {
					headRepo = "org/r"
				}
				msg := creditRepairTask(t, check, tc.author, tc.access, tc.named, headRepo, tc.caps...)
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
				if tc.rewrite && (pr.HeadRepo != headRepo || pr.HeadRef != "feat" || pr.HeadSHA != "abc") {
					t.Errorf("the repair names %s %s at %s, want %s feat at abc", pr.HeadRepo, pr.HeadRef, pr.HeadSHA, headRepo)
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
				if !strings.Contains(msg.Prompt, github.AICreditFailure(check)+" a commit") {
					t.Errorf("the prompt does not name the failing check %q:\n%s", check, msg.Prompt)
				}
			})
		}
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
