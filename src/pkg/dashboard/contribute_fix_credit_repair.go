package dashboard

import (
	"context"
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/github"
)

// A fix-pr task for a pull request whose commits credit an AI tool
// (hivecommons/hive#28004). The check that fails, SquashSignoffCheck, reads
// commit messages, so the only repair is to rewrite them, and only the owner
// of a branch may do that: its author, or, for a pull request the hive's App
// opened, a contributor contribute.hive_pr_rewrite_logins names.

// capFixMessageRewrite: the relay's push command knows --drop-ai-credit, the
// checked, message-only repair of a branch, with a lent key or its own login.
const capFixMessageRewrite = "fix_message_rewrite_v1"

func relaySupportsFixMessageRewrite(c *ContributorConnection) bool {
	return c != nil && c.capabilities != nil && c.capabilities.DeclaresCapability(capFixMessageRewrite)
}

// fixHiveOpened reports whether author is this hive's own App bot. Only the
// exact bot login counts: a person can hold the same name without "[bot]".
func (h *ContributeWSHub) fixHiveOpened(author string) bool {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		return false
	}
	bot := strings.TrimSpace(h.server.deps.GHClient.AppBotLogin())
	return bot != "" && strings.EqualFold(strings.TrimSpace(author), bot)
}

// fixMayRewriteMessages reports whether a task of login may rewrite the commit
// messages on a pull request author opened: the author's own task may, and on
// a pull request of the hive's App a contributor the owner named may. An
// unknown author is a no.
func (h *ContributeWSHub) fixMayRewriteMessages(login, author string) bool {
	login, author = strings.TrimSpace(login), strings.TrimSpace(author)
	if login == "" || author == "" {
		return false
	}
	if strings.EqualFold(author, login) {
		return true
	}
	return h.fixHiveOpened(author) && h.server.deps.Config != nil && h.server.deps.Config.Contribute.MayRewriteHivePR(login)
}

// fixNeedsBranchOwner reports whether it can only be repaired by a rewrite
// login may not do, so another contributor's relay would spend the task for
// nothing. An unknown author keeps the item offered as before.
func (h *ContributeWSHub) fixNeedsBranchOwner(it fixqueue.Item, login, author string) bool {
	return github.IsSquashSignoffCheck(it.Cause.Check) && strings.TrimSpace(author) != "" &&
		!h.fixMayRewriteMessages(login, author)
}

// noteMessageRewrite fills the repair fields of a pull request whose failing
// check is SquashSignoffCheck. It runs after a lent task was marked. The repair
// needs a relay that knows the command, the branch and its base and, for the
// hive's own pull request, a branch in the repository itself.
func (h *ContributeWSHub) noteMessageRewrite(ctx context.Context, c *ContributorConnection, login string, pr *WSFixPR) {
	if !github.HasSquashSignoffCheck(pr.FailingChecks) {
		return
	}
	if pr.BaseRef == "" {
		pr.BaseRef = h.fixPRBaseRef(ctx, pr.Repo, pr.Number)
	}
	if pr.RerouteFrom != "" || pr.BaseRef == "" || !h.fixMayRewriteMessages(login, pr.Author) || !relaySupportsFixMessageRewrite(c) {
		return
	}
	headRepo, headRef := pr.HeadRepo, pr.HeadRef
	if !pr.LentPush {
		live, err := h.fixPRRead(ctx, pr.Repo, pr.Number)
		if err != nil {
			h.logger.Info("[contribute-ws] credit repair: could not read the PR's branch; the task goes out without it",
				"pr", fixqueue.Key(h.canonicalRepoKey(pr.Repo), pr.Number), "error", err)
			return
		}
		headRepo, headRef = live.GetHead().GetRepo().GetFullName(), live.GetHead().GetRef()
	}
	if headRepo == "" || headRef == "" || pr.HeadSHA == "" {
		return
	}
	if !strings.EqualFold(pr.Author, login) && !strings.EqualFold(headRepo, h.canonicalRepoKey(pr.Repo)) {
		return
	}
	pr.HeadRepo, pr.HeadRef, pr.MessageRewrite = headRepo, headRef, true
}

// fixPRCreditRepairInstruction is the paragraph of the fix-pr prompt for a
// pull request whose failing check is SquashSignoffCheck, or "". login is the
// contributor the task goes to, so the default branch can tell the branch's
// own owner from a relay that may not rewrite somebody else's branch.
func fixPRCreditRepairInstruction(pr WSFixPR, login string) string {
	if !github.HasSquashSignoffCheck(pr.FailingChecks) {
		return ""
	}
	name := fmt.Sprintf("%s#%d", pr.Repo, pr.Number)
	source := "https://github.com/" + pr.Repo
	switch {
	case pr.MessageRewrite:
		return fmt.Sprintf("\nFor %s: if the log of \"%s\" says ai-attribution, a commit on the PR credits an AI tool and no new commit can clear it. Before anything else, run once from the checkout:\n\n    $HIVE_FIX_PUSH --pr %s --drop-ai-credit\n\n"+
			"It takes those lines out of the commit messages, checks that nothing else changed and pushes the result; files, authors and sign-offs stay. This is the only rewrite allowed on this branch, and only through this command. If it reports a refusal, do not work around it: end the run and quote its message.\n", name, github.SquashSignoffCheck, name)
	case pr.RerouteFrom != "":
		return "\nFor " + name + ", on a replacement branch of your own only, before you open its PR: " + github.AICreditRepairNote(source, pr.BaseRef) +
			". Those message lines are the one change you may make to the original author's commits; their authorship and Signed-off-by stay.\n"
	case strings.TrimSpace(pr.Author) != "" && strings.EqualFold(strings.TrimSpace(pr.Author), strings.TrimSpace(login)):
		// The branch is this contributor's own, but the relay cannot rewrite
		// it here: it lacks the repair command, or the hive could not lend a
		// key for the branch. The owner can still repair it by hand.
		return fmt.Sprintf("\nFor %s: if the log of \"%s\" says ai-attribution, a commit credits an AI tool and no new commit can clear it. This branch is yours, but this relay cannot rewrite it: push nothing for it and end the run saying that the lines have to be removed by hand — %s.\n", name, github.SquashSignoffCheck, github.AICreditRepairNote(source, pr.BaseRef))
	default:
		return fmt.Sprintf("\nFor %s: if the log of \"%s\" says ai-attribution, a commit credits an AI tool and no new commit can clear it: only a rewrite of the commit messages repairs it, and this task may not rewrite that branch. Push nothing for it and end the run saying that the author has to remove the lines.\n", name, github.SquashSignoffCheck)
	}
}
