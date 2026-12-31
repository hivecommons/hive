package dashboard

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// admissionSkipLogLimit bounds the per-item memory behind
// admissionSkipChanged. Entries are dropped when their item is admitted, but an
// issue that closes while withheld is never admitted again, so the map is
// cleared outright past this size; the cost is one repeat log per item.
const admissionSkipLogLimit = 4096

// logKey is what an admission refusal says about its item, so the skip log
// can tell a repeat from a change. Volatile detail that does not change the
// answer (the dependency record's generation) is left out.
func (d contributorAdmissionDecision) logKey() string {
	parts := []string{d.reason}
	switch d.reason {
	case contributorAdmissionReasonOpenPRClaim, contributorAdmissionReasonMergedPRClaim, contributorAdmissionReasonMergedClaimStale,
		contributorAdmissionReasonClosesOnNextRun:
		parts = append(parts, d.claim.PRURL, strconv.FormatBool(d.claim.MergedPR), d.claim.Source)
	case contributorAdmissionReasonCoveringPRStalled:
		parts = append(parts, d.claim.PRURL, d.openPR.PRURL)
	case contributorAdmissionReasonIssueClaim:
		parts = append(parts, d.issueClaim.Identity, d.issueClaim.ExpiresAt.UTC().Format(time.RFC3339))
	case contributorAdmissionReasonIssueChurn:
		parts = append(parts, d.churn.PRNumbers()...)
	case contributorAdmissionReasonWorkflowBlocked, contributorAdmissionReasonLabelSkipped:
		parts = append(parts, d.skippedLabel)
	case contributorAdmissionReasonDependencyBlocked, contributorAdmissionReasonDependencyUnknown:
		parts = append(parts, d.convergence.Reason, d.convergence.ObservedRecord)
		parts = append(parts, d.convergence.Blockers...)
	}
	return strings.Join(parts, "\x00")
}

// admissionSkipChanged reports whether selectTask should log this refusal:
// true the first time an item is withheld for a reason, and again only when
// the reason or its detail changes. selectTask runs for every connected relay
// every 20-40s, and logging each pass buried the Operations feed in the same
// handful of lines.
func (h *ContributeWSHub) admissionSkipChanged(itemKey string, d contributorAdmissionDecision) bool {
	key := d.logKey()
	h.admissionSkipMu.Lock()
	defer h.admissionSkipMu.Unlock()
	if h.admissionSkipLogged[itemKey] == key {
		return false
	}
	if h.admissionSkipLogged == nil || len(h.admissionSkipLogged) >= admissionSkipLogLimit {
		h.admissionSkipLogged = make(map[string]string)
	}
	h.admissionSkipLogged[itemKey] = key
	return true
}

// admissionSkipCleared forgets an item's last logged refusal once it is
// admitted, so withholding it again later is logged again.
func (h *ContributeWSHub) admissionSkipCleared(itemKey string) {
	h.admissionSkipMu.Lock()
	defer h.admissionSkipMu.Unlock()
	delete(h.admissionSkipLogged, itemKey)
}

// fixRepoWithheld is one issue a selection pass withheld because its
// fix-repository declaration cannot be honoured. It travels out of the
// selection pass (which holds selectMu) to the note delivery below, so the
// GitHub round-trip never runs under the lock.
type fixRepoWithheld struct {
	repo     string
	number   int
	key      string
	declared string
	reason   string
}

// fixRepoWithheldComment is the note posted on the issue once, naming the
// missing access. It says why no worker is offered the issue and what makes
// it offerable again, so a person reading the issue knows the work is not
// being silently dropped (hivecommons/hive#28829: "the hive says so before
// a worker starts, and does not hand the issue to a second worker").
//
// The declared value and the reason both originate in issue-body text, and
// the note is posted under the hive's identity: neither may carry markdown
// into it (review on hivecommons/hive#28886). Both are run through
// fixRepoNoteText (backticks neutralised) and the value is %q-quoted, so an
// interior backtick in a declared slug cannot break out of the quoting into
// a live mention or arbitrary formatting.
func fixRepoWithheldComment(w fixRepoWithheld) string {
	var b strings.Builder
	b.WriteString("<!-- hive:fix-repo-withheld -->\n")
	b.WriteString(fmt.Sprintf("hive: this issue declares its fix belongs in %q, but this hive cannot start a task session for that repository:\n\n> ", fixRepoNoteText(w.declared)))
	b.WriteString(fixRepoNoteText(w.reason))
	b.WriteString("\n\nNo worker is offered this issue while that stands — a worker would take it, prepare the fix, and be unable to deliver it. ")
	b.WriteString("Add the repository to this hive's managed repositories (project.repos) and make sure the hive's credential covers it, or drop the declaration, and the issue is offered again.")
	return b.String()
}

// fixRepoNoteText makes a withholding reason safe to interpolate into the
// issue note: reasons embed the issue-body's declared value verbatim
// (ErrNotManagedRepo wraps it with %s), so a backtick in it must not open a
// markdown code span inside the note's blockquote.
func fixRepoNoteText(reason string) string {
	return strings.ReplaceAll(strings.ReplaceAll(reason, "`", "'"), "\r", " ")
}

// fixRepoPromptNote is the sentence the assignment prompt carries when the
// fix belongs in a different repository than the issue: it tells the worker
// where the work happens and that the credential it holds is scoped to that
// repository alone. issueRef is the issue's own reference ("owner/repo#N");
// the PR-body example must name it in full, because a bare repository slug
// is not a reference any forge resolves, so it would link nothing (review
// on #28886).
func fixRepoPromptNote(issueRepo, fixRepo, issueRef string) string {
	example := ""
	if strings.Contains(issueRef, "#") {
		example = fmt.Sprintf(" (for example 'Fixes %s')", issueRef)
	}
	return fmt.Sprintf(
		" This issue is filed in %s, but its fix belongs in %s: do ALL work in %s — "+
			"clone that repository (not the issue's), read ITS AGENTS.md and CONTRIBUTING, "+
			"branch, implement, and open the pull request THERE. The task credential you "+
			"receive is scoped to %s and cannot write to any other repository. "+
			"A pull request in %s cannot close an issue in %s, so reference the issue "+
			"from the PR body%s and leave closing it to the maintainers.",
		issueRepo, fixRepo, fixRepo, fixRepo, fixRepo, issueRepo, example)
}

// fixRepoSkipChanged reports whether the one-shot note for this item should
// be acted on: true the first time an item is withheld, never again for the
// same item. The dedupe is keyed on the ITEM alone, not on the reason: a
// reason string embeds the issue-body's declared value, so keying on it
// would let editing the issue body re-arm the note without bound
// (review on hivecommons/hive#28886 — the map is a bound on how often the
// hive comments on one issue, and the bound holds only if the item key is
// the whole key). At the cap one entry is evicted rather than the map
// wiped, so a busy hive does not re-arm every previously noted item at
// once — and the eviction runs only after the membership check below, so
// the entry evicted is never the item being asked about (evicting first
// let the cap itself re-arm the one-shot note, review on
// hivecommons/hive#28886); the map is only advanced by a successful
// delivery below.
func (h *ContributeWSHub) fixRepoSkipChanged(itemKey string) bool {
	h.fixRepoNotedMu.Lock()
	defer h.fixRepoNotedMu.Unlock()
	if h.fixRepoNoted == nil {
		h.fixRepoNoted = make(map[string]struct{})
	}
	if _, noted := h.fixRepoNoted[itemKey]; noted {
		return false
	}
	if len(h.fixRepoNoted) >= admissionSkipLogLimit {
		for key := range h.fixRepoNoted {
			delete(h.fixRepoNoted, key)
			break
		}
	}
	h.fixRepoNoted[itemKey] = struct{}{}
	return true
}

// deliverFixRepoWithheldNotes posts the one-shot note on every issue the
// pass withheld for an unhonourable fix-repository declaration. Called from
// selectTaskInTurn AFTER the selection pass returned, so the comment post
// (a forge round-trip) never runs under selectMu; a failed post is logged
// and retried on the next pass that withholds the item, because the dedupe
// map is only advanced by a successful delivery.
func (h *ContributeWSHub) deliverFixRepoWithheldNotes(pass *selectPassState) {
	if h == nil || pass == nil {
		return
	}
	for _, w := range pass.fixRepoWithheld {
		commenter := h.claimCommenterFor()
		if commenter == nil || w.number <= 0 {
			// No forge seam to post through. The dedupe map is NOT advanced,
			// so a client wired later still delivers the note.
			h.logger.Debug("[contribute-ws] fix-repository declaration cannot be honoured; no issue note without a forge client",
				"repo", w.repo, "number", w.number, "declared", w.declared, "reason", w.reason)
			continue
		}
		if !h.fixRepoSkipChanged(w.key) {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), claimCommentTimeout)
		// The note answers the issue's own fix-repository declaration, which
		// asked for this routing; it says why the hive cannot honour it, on
		// the item that asked.
		err := commenter.CreateIssueComment(ctx, w.repo, w.number, fixRepoWithheldComment(w)) // writeback:solicited the issue's own fix-repository declaration asked for this routing
		cancel()
		if err != nil {
			// Roll the dedupe back so the next pass retries the note: the
			// issue must not sit silent because one post failed.
			h.fixRepoNotedMu.Lock()
			delete(h.fixRepoNoted, w.key)
			h.fixRepoNotedMu.Unlock()
			h.logger.Warn("[contribute-ws] fix-repository withholding note could not be posted; will retry on the next pass",
				"repo", w.repo, "number", w.number, "declared", w.declared, "error", err)
			continue
		}
		h.logger.Info("[contribute-ws] fix-repository declaration cannot be honoured; issue withheld and noted",
			"repo", w.repo, "number", w.number, "declared", w.declared, "reason", w.reason)
	}
}
