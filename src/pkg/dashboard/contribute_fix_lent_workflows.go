package dashboard

// A fix that changes a workflow file cannot be pushed with a lent key
// (hivecommons/hive#28151). A lent worker that finds this out says so; the
// hive remembers it for the head, lends no other key for it, and asks a
// person when no connected relay can push it with its own login.

import (
	"regexp"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// fixNeedsWorkflowsMarker begins the reason a lent worker reports when its
// fix needs a change under .github/workflows/ (fixPRLentPushInstruction).
const fixNeedsWorkflowsMarker = "needs-workflow-files"

// fixLentPushWorkflowFiles is the relay push command's refusal detail for a
// commit that changes a workflow file (bin/lib/fix-push.js).
const fixLentPushWorkflowFiles = "workflow-files"

// The marker counts only at the start of a reason, so text that merely quotes
// the instruction is no report. Backquotes are how the instruction shows it.
var fixNeedsWorkflowsRE = regexp.MustCompile("(?i)^[\\s`]*" + fixNeedsWorkflowsMarker + "\\s*:[\\s`]*(.*)")

// fixLentWorkflowsReport reads a lent task's terminal frame for "this fix
// needs a workflow file": the worker's marked reason, or the push command's
// own refusal of a commit that changes one. A frame that reports a push is
// neither: the head moved.
func fixLentWorkflowsReport(msg WSMessage) (note string, ok bool) {
	switch strings.TrimSpace(msg.LentPushResult) {
	case fixLentPushPushed:
		return "", false
	case fixLentPushRefused:
		if strings.TrimSpace(msg.LentPushDetail) == fixLentPushWorkflowFiles {
			return "", true
		}
	}
	for _, reason := range []string{msg.VerdictReason, msg.Reason, msg.Message} {
		if m := fixNeedsWorkflowsRE.FindStringSubmatch(reason); m != nil {
			return workerFindingText(m[1]), true
		}
	}
	return "", false
}

// noteLentFixNeedsWorkflows remembers a lent task's "needs a workflow file"
// for the head it was lent at, and gives back the worker turn booked for it:
// the worker could not have delivered the fix. It reports whether the task
// said so; the caller then returns the PR without counting an attempt.
func (h *ContributeWSHub) noteLentFixNeedsWorkflows(user, taskID string, k *fixPushKey, msg WSMessage) bool {
	if k == nil || k.head == "" {
		return false
	}
	note, ok := fixLentWorkflowsReport(msg)
	if !ok {
		return false
	}
	now := time.Now()
	key := stagelabels.Key(k.repo, k.number)
	if !h.stageStoreOrShared().SetLentPushWorkflows(key, stagelabels.LentPushWorkflows{Head: k.head, Note: note, At: now}) {
		return false
	}
	h.returnLaneReworkHandout(key, k.head, now)
	h.logger.Info("[contribute-ws] the fix needs a workflow file change a lent key cannot push; returned without counting an attempt",
		"username", user, "task", taskID, "pr", key, "head", shortSHA(k.head))
	return true
}

// fixNeedsWorkflows is the standing report that repo#number's fix at head
// changes a workflow file. A new head, or a person deciding the PR after the
// report, ends it.
func (h *ContributeWSHub) fixNeedsWorkflows(repo string, number int, head string) (stagelabels.LentPushWorkflows, bool) {
	rec, _ := h.stageStoreOrShared().Get(stagelabels.Key(repo, number))
	w := rec.LentPushWorkflows
	if head == "" || !strings.EqualFold(w.Head, head) {
		return stagelabels.LentPushWorkflows{}, false
	}
	if h.server != nil && w.At.Before(h.server.itemDecidedAt(repo, number)) {
		return stagelabels.LentPushWorkflows{}, false
	}
	return w, true
}

// relayCannotPushWorkflows reports a relay that cannot push a workflow file
// with its own login: it declares that it holds no push credential, or that
// its token lacks the workflow scope.
func relayCannotPushWorkflows(c *ContributorConnection) bool {
	if relayLacksOwnGitHubCredential(c) {
		return true
	}
	return c != nil && c.capabilities != nil && c.capabilities.CanUpdateWorkflows != nil && !*c.capabilities.CanUpdateWorkflows
}

// fixWorkflowPusherConnected reports whether a connected relay may be able to
// push a workflow change to repo#number: one that takes fix tasks, is not
// known from the caches to be unable to, and is not push-held. It never calls
// GitHub.
func (h *ContributeWSHub) fixWorkflowPusherConnected(repo string, number int) bool {
	if h == nil {
		return false
	}
	repo = h.canonicalRepoKey(strings.TrimSpace(repo))
	h.mu.RLock()
	conns := make([]*ContributorConnection, 0, len(h.connections))
	for _, c := range h.connections {
		conns = append(conns, c)
	}
	h.mu.RUnlock()
	now := time.Now()
	for _, c := range conns {
		if !relaySupportsFixPR(c) || relayCannotPushWorkflows(c) {
			continue
		}
		c.mu.Lock()
		login := ""
		if c.profile != nil {
			login = c.profile.GitHubUsername
		}
		c.mu.Unlock()
		if login == "" {
			continue
		}
		if a, hit := h.fixCachedPushAccess(login, repo, number); hit && a == fixAccessDenied {
			continue
		}
		if _, held := h.contributorRepoPushHeldLogin(login, repo, now); held {
			continue
		}
		if _, held := h.contributorPushHeldLogin(login, repo, number, now); held {
			continue
		}
		return true
	}
	return false
}

// dropUnpushableFix takes a returned fix off the queue when no connected
// relay can push it, so the simple workflow asks its question now and not
// after the queued row ages out.
func (h *ContributeWSHub) dropUnpushableFix(user, repo string, number int) {
	if !h.simpleWorkflow() || h.fixWorkflowPusherConnected(repo, number) {
		return
	}
	h.fixQueue().RemoveQueuedFor(user, repo, number, fixNeedsWorkflowsMarker)
}

// simpleWorkflowsFinding is the question for a head whose fix changes a
// workflow file when no connected relay can push it, "" otherwise.
func (s *Server) simpleWorkflowsFinding(it StageTrackerItem) string {
	h := s.contributeHub
	if h == nil {
		return ""
	}
	repo := s.canonicalLaneRepo(it.Repo)
	w, ok := h.fixNeedsWorkflows(repo, it.Number, it.Head)
	if !ok || h.fixWorkflowPusherConnected(repo, it.Number) {
		return ""
	}
	text := "The fix changes a workflow file, which a lent push key cannot push, and no connected worker can push it with its own login."
	if w.Note != "" {
		text += " The worker said: " + w.Note + "."
	}
	return text + " It needs someone who can push workflow files: make the change, send it back with a direction, or close it?"
}
