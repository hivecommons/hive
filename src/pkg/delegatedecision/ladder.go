package delegatedecision

import (
	"fmt"
	"strings"
)

// The contributor-PR decision ladder (hivecommons/hive#15289).
//
// On hive's own spoke an operator pressed "Let hive decide" on PR #15219
// (author via a clanker relay, conflicting, author/clanker). The policy
// fell straight through to the contributor-offline rule and adopted it in
// supersede mode — but its issue #15202 had been fixed and merged 2.7h
// earlier by #15240. The right answer was "superseded by a merged PR;
// close with a courteous comment". The ladder below evaluates the cheap,
// decisive facts first and only reaches adopt-supersede as the last
// resort. Each rung that does not apply is recorded in Ladder.RuledOut so
// the operator (toast, API, log) can see why the lower rung was reached.

// Ladder rung slugs. Each is also a Decision.Rule with a glossary entry.
const (
	// RuleAlreadyFixed: the PR's issue is closed and another merged PR
	// closed it (or a merged PR declares it supersedes this one). The PR
	// is closed as superseded; it is never adopted.
	RuleAlreadyFixed = "already-fixed"
	// RuleMergeableAsIs: the head is mergeable and green; it is approved
	// as it is, with no adoption, and merges by the repo's merge path.
	RuleMergeableAsIs = "mergeable-as-is"
	// RuleRebaseThenMerge: conflicts are the only blocker. The unattended
	// rebase-then-merge path (hivecommons/hive#15104) is not merged yet, so
	// the rung is recorded as ruled out and the ladder continues.
	RuleRebaseThenMerge = "rebase-then-merge"
	// RuleReturnToContributor: the author's clanker or hive is connected
	// (or has picked the rework up), so the PR goes back to them with the
	// fix list instead of being adopted.
	RuleReturnToContributor = "return-to-contributor"
	// RuleCoveredByOtherPR: another open PR from a person or the hive (or a
	// person's or the hive's claim on the issue) already covers the issue,
	// so the contributor PR is closed as a duplicate with credit, never
	// adopted (hivecommons/hive#18900).
	RuleCoveredByOtherPR = "covered-by-other-pr"
	// RuleContributorOffline: the last rung — adopt in supersede mode.
	RuleContributorOffline = "contributor-offline"
)

// ladderRungs is the evaluation order.
var ladderRungs = []string{RuleAlreadyFixed, RuleMergeableAsIs, RuleRebaseThenMerge, RuleReturnToContributor, RuleCoveredByOtherPR, RuleContributorOffline}

// AuthorTooling says what the PR's author drives: a hive, a clanker (a
// relay), a person pushing by hand, or unknown. It picks the words a
// decision uses for them (AuthorWord).
type AuthorTooling string

// Author tooling values.
const (
	AuthorToolingUnknown AuthorTooling = ""
	AuthorToolingHive    AuthorTooling = "hive"
	AuthorToolingClanker AuthorTooling = "clanker"
	AuthorToolingPerson  AuthorTooling = "person"
)

// MergedCloser names the merged PR that already delivered this PR's work.
type MergedCloser struct {
	// PR is the merged pull request; Issue is the issue it closed (0 when
	// the closer declared `Supersedes #N` rather than closing an issue).
	PR    int    `json:"pr"`
	Issue int    `json:"issue,omitempty"`
	SHA   string `json:"sha,omitempty"`
	// ReferenceOnly marks a closer the open PR only references (`Part of #N`,
	// `Refs #N`) without ever claiming to close the issue. The link is real
	// but it is not a claim to deliver, so the work is not already fixed and
	// the ladder must not close it (hivecommons/hive#24338).
	ReferenceOnly bool `json:"reference_only,omitempty"`
}

// Ladder is the rung the decision landed on and why the rungs above it did
// not apply. It rides on Decision (json `ladder`) into the decide API.
type Ladder struct {
	Decision string   `json:"decision"`
	Reason   string   `json:"reason"`
	RuledOut []string `json:"ruled_out,omitempty"`
}

// AuthorWord is how a decision refers to the author's tooling: "the
// author's clanker" for a clanker relay, "the author's hive" only when a
// hive is known, otherwise "the author" (hivecommons/hive#15289: #15219's
// author has a clanker, and the decision called it their hive).
func (in Input) AuthorWord() string {
	switch in.AuthorTooling {
	case AuthorToolingClanker:
		return "the author's clanker"
	case AuthorToolingHive:
		return "the author's hive"
	}
	return "the author"
}

// OfflineWording is the contributor-offline rationale in the author's own
// terms: a clanker or hive "hasn't been connected"; a bare author "hasn't
// been reachable".
func (in Input) OfflineWording() string {
	who := in.AuthorWord()
	if who == "the author" {
		return who + " hasn't been reachable since the nudge"
	}
	return who + " hasn't been connected since the nudge"
}

// AuthorToolingFromLabels reads author/<kind> labels (hive beats clanker
// beats human, as in pkg/authorkind). An owner is a person whatever the
// labels say. hiveLabel/clankerLabel/humanLabel are the configured label
// names.
func AuthorToolingFromLabels(labels []string, hiveLabel, clankerLabel, humanLabel string, owner bool) AuthorTooling {
	if owner {
		return AuthorToolingPerson
	}
	out := AuthorToolingUnknown
	for _, l := range labels {
		l = strings.TrimSpace(l)
		switch {
		case strings.EqualFold(l, hiveLabel):
			return AuthorToolingHive
		case strings.EqualFold(l, clankerLabel):
			out = AuthorToolingClanker
		case strings.EqualFold(l, humanLabel) && out == AuthorToolingUnknown:
			out = AuthorToolingPerson
		}
	}
	return out
}

// shortSHA is the seven-character form used in comments and toasts.
func shortSHA(sha string) string {
	sha = strings.TrimSpace(sha)
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// SupersededText is the one-line close note for an already-fixed PR:
// "superseded: #15202 was already fixed by #15240 (25de3ba)".
func SupersededText(c MergedCloser) string {
	ref := "#" + itoa(c.PR)
	if c.SHA != "" {
		ref += " (" + shortSHA(c.SHA) + ")"
	}
	if c.Issue > 0 {
		return fmt.Sprintf("superseded: #%d was already fixed by merged PR %s", c.Issue, ref)
	}
	return "superseded by merged PR " + ref
}

// ladderCandidate: the ladder governs an open PR that is not the hive's
// own (hive PRs have their own direction rules).
func ladderCandidate(in Input) bool {
	return in.Kind == KindPR && !in.HiveAuthored
}

// decideLadder walks the rungs for a contributor PR. ok is false when no
// rung applies (the ordinary fix-then-merge / release rules follow).
func decideLadder(in Input, ref string) (Decision, bool) {
	if !ladderCandidate(in) {
		return Decision{}, false
	}
	var ruledOut []string
	out := func(d Decision, reason string) (Decision, bool) {
		d.Ladder = &Ladder{Decision: d.Rule, Reason: reason, RuledOut: ruledOut}
		return d, true
	}
	skip := func(rung, why string) { ruledOut = append(ruledOut, rung+": "+why) }

	// Rung 1 — already fixed. Cheap and decisive: nothing is left to
	// deliver, so neither adoption nor a nudge makes sense. The PR must claim
	// to close the issue (or a merged PR must declare `Supersedes #this`); a
	// PR that only references the closed issue keeps live work, and closing it
	// as superseded would drop that work (hivecommons/hive#24338).
	if c := in.SupersededBy; c != nil && c.PR > 0 {
		if !c.ReferenceOnly {
			return out(decideAlreadyFixed(in, ref, *c))
		}
		skip(RuleAlreadyFixed, referenceOnlyWhy(*c))
	} else {
		skip(RuleAlreadyFixed, "no merged PR has closed this PR's issue")
	}

	// A person's PR never reaches the contributor rungs: decideReturnToAuthor
	// and the adoption rail own it (hivecommons/hive#15202).
	if in.PersonAuthored() {
		return Decision{}, false
	}

	// Rung 2 — mergeable as-is: approved as it is; no adoption. An
	// adoption that already stalled on a lane blocker (changes requested,
	// attribution) is not one the gate would take on a green head alone.
	// Nor is a head with a standing change request or a reviewer question
	// on it: GitHub keeps a requested change blocking whatever the hive
	// approves, and the review found something wrong with exactly this
	// code (projectbluefin/testsuite#1057: approved "as it is" over a
	// maintainer's CHANGES_REQUESTED on the head).
	if !in.Conflicting && in.CIGreen && !in.DCOMissing && !in.ReporterTrustHold && !in.AdoptionStalled && in.ChangeRequest() == "" && !in.HeadNeedsPerson() {
		// Neutral on who merges: the merge queue where the hive merges, a
		// person where the repo's auto-merge is off.
		d := releasePR(RuleMergeableAsIs, "approve "+ref+": the head is mergeable and green, so it is approved as it is", "a mergeable, green head needs no adoption; it is approved as it is and merges by the repo's merge path (hivecommons/hive#15289)")
		return out(d, "mergeable and green; approved as it is")
	}
	skip(RuleMergeableAsIs, mergeBlockers(in))

	// Rung 3 — rebase-then-merge: conflicts are the only blocker. The
	// unattended rebase path is hivecommons/hive#15104 (still open); until
	// it lands the rung only records itself.
	// TODO(hivecommons/hive#15104): hand a conflicts-only head to the
	// rebase-then-merge hook once it is merged.
	if in.Conflicting && in.CIGreen && !in.DCOMissing {
		skip(RuleRebaseThenMerge, "conflicts are the only blocker, but the unattended rebase path (hivecommons/hive#15104) is not available yet")
	} else {
		skip(RuleRebaseThenMerge, "not a conflicts-only head")
	}

	// The reporter-trust gate is decided by the rules after the ladder; a
	// workflow-path PR is the capability-gap rule's; a reachable author
	// adds their own sign-off (fix-then-merge).
	if in.ReporterTrustHold || in.WorkflowPath || (in.DCOMissing && in.ContributorOnline) {
		return Decision{}, false
	}

	// Rung 4 — return to contributor: their clanker or hive is reachable
	// (presence, or the rework-pickup signal of hivecommons/hive#15280).
	if in.ContributorReachable() {
		fix := fixList(in)
		if len(fix) == 0 {
			return Decision{}, false
		}
		who := in.AuthorWord()
		why := who + " is connected"
		if in.ReworkPickedUp {
			why = who + " has picked the rework up"
		}
		text := why + ": " + strings.Join(fix, ", ") + " on " + ref + "; " + in.thenMerges()
		d := Decision{
			Verdict: VerdictDirection, Rule: RuleReturnToContributor, Text: text,
			Rationale: why + ", so the PR goes back to them with the fix list instead of being adopted (hivecommons/hive#15289)",
			Actions:   []Action{decisionComment(text)},
		}
		return out(d, why+"; returned with the fix list")
	}
	skip(RuleReturnToContributor, in.OfflineWording())

	// Rung 5a — covered by another PR or claim. Adoption takes over work a
	// contributor abandoned; work a person or the hive already has in flight
	// is not abandoned. "Green first, then earlier-opened" only breaks ties
	// between equal-trust PRs, so it never lets a contributor copy win over a
	// person's or the hive's PR (hivecommons/hive#18900).
	if d, why, ok := decideCoveredByOtherPR(in, ref); ok {
		return out(d, why)
	}

	// Rung 5 — adopt-supersede, the last resort. Reaching it means the
	// author is NOT reachable (rung 4 returned the PR otherwise), and for
	// an unreachable author a "back in your court" nudge asks for work
	// they will not get to do: the contributor nudge is withheld under the
	// same condition (AdoptsImmediately), so the author's one notification
	// is the adoption note (hivecommons/hive#18872).
	//
	// A head red only on a fork guard is not adopted automatically, as in
	// the adoption engine (adoptionForkGuardOnly): the guard asks a
	// maintainer to publish the branch, so decidePR recommends that step
	// (decideForkGuard). Stopping here keeps AdoptsImmediately in step with
	// it. A guard beside a review ask is still adopted below, as the engine
	// adopts it (hivecommons/hive#14273).
	if forkGuardOnly(in) {
		skip(RuleContributorOffline, "only the fork-guarded "+checkNames(in.ForkGuarded())+" is red, a maintainer's step that adoption does not take on its own")
		return Decision{}, false
	}
	if in.ForkRehomeRefused {
		// The adoption engine already declined this fork head: it cannot
		// push to the fork's branch and never moves fork code into the
		// base repository, so an adopt-supersede verdict would be decided
		// and never carried out. The rules after the ladder decide it.
		skip(RuleContributorOffline, "the hive cannot push to this fork's branch, so adoption cannot take it over")
		return Decision{}, false
	}
	if in.AdoptionGraceElapsed {
		text := "adopt now: the offline grace on " + ref + " has already elapsed; adopt in supersede mode at once, preserving the author's commits and sign-off"
		d := Decision{
			Verdict: VerdictAdoptSupersede, Rule: RuleAdoptNow, Text: text,
			Rationale: in.OfflineWording() + " and the grace window has run out; waiting longer helps no one (hivecommons/hive#15038)",
			Actions:   []Action{decisionComment(text), {Kind: ActionAdoptSupersede}},
		}
		return out(d, in.OfflineWording()+" and the grace has elapsed; adopted now")
	}
	if in.AdoptionStalled || in.Conflicting || in.CIRed() || in.DCOMissing {
		text := "supersede now: adopt " + ref + " in supersede mode, preserving the author's commits and sign-off; do not wait for the grace deadline"
		d := Decision{
			Verdict: VerdictAdoptSupersede, Rule: RuleContributorOffline, Text: text,
			Rationale: in.OfflineWording() + "; adoption in supersede mode keeps the work moving (hivecommons/hive#13975)",
			Actions:   []Action{decisionComment(text), {Kind: ActionAdoptSupersede}},
		}
		return out(d, in.OfflineWording()+"; adopted in supersede mode")
	}
	// A standing change request alone is not one rung 5 adopts over: the
	// direction names it, and the record says why rung 2 did not approve.
	if cr := in.changeRequestOwed(); cr != "" {
		skip(RuleContributorOffline, "nothing but "+cr+" holds the head back")
		return out(fixThenMerge(in, fixList(in)), cr+" still stand; the direction names them")
	}
	return Decision{}, false
}

// coveringCompetitor is the open competing PR that outranks a contributor PR:
// a person's or the hive's, and not one the merge queue holds as this PR's own
// duplicate.
func coveringCompetitor(in Input) (CompetingPR, bool) {
	for _, other := range in.Competing {
		if other.HeldDuplicate || other.Number <= 0 {
			continue
		}
		if other.HiveAuthored || other.PersonAuthored {
			return other, true
		}
	}
	return CompetingPR{}, false
}

// decideCoveredByOtherPR is rung 5a: with a person's or the hive's open PR
// covering the same issue the contributor PR is closed as a duplicate of it,
// with credit; with only a person's or the hive's claim on the issue (no PR
// yet) it is not adopted and the decision names the holder. A paused repo
// gets the recommendation instead of a write.
func decideCoveredByOtherPR(in Input, ref string) (Decision, string, bool) {
	if other, ok := coveringCompetitor(in); ok {
		winner := "#" + itoa(other.Number)
		whose := "a person's"
		if other.HiveAuthored && !other.PersonAuthored {
			whose = "the hive's"
		}
		text := fmt.Sprintf("superseded by %s with credit: %s PR already covers the same issue, so %s is closed as a duplicate instead of being adopted", winner, whose, ref)
		rationale := fmt.Sprintf("%s is %s open PR for the same issue; adoption takes over abandoned work and this is not abandoned, so %s closes as a duplicate with credit and a contributor copy never wins over it (hivecommons/hive#18900)", winner, whose, ref)
		why := "covered by " + whose + " open PR " + winner + "; closed as a duplicate, not adopted"
		if in.RepoPaused {
			return recommendOnly(RuleCoveredByOtherPR, rationale+"; the repo is paused, so the hive only recommends", "close "+ref+" as a duplicate of "+winner), why + " (repo paused: recommend only)", true
		}
		note := fmt.Sprintf("Thank you for this PR. %s PR %s already covers the same issue and the hive keeps one PR per issue, so it is closing this one as a duplicate instead of adopting it. Your work is credited on the issue.", strings.ToUpper(whose[:1])+whose[1:], winner)
		return Decision{
			Verdict: VerdictCloseSuperseded, Rule: RuleCoveredByOtherPR, Text: text,
			Rationale: rationale,
			Actions:   []Action{{Kind: ActionCloseDuplicate, Target: other.Number, Text: note}},
		}, why, true
	}
	if holder := strings.TrimSpace(in.IssueClaimHolder); holder != "" {
		issue := "the issue"
		if in.IssueClaimIssue > 0 {
			issue = "issue #" + itoa(in.IssueClaimIssue)
		}
		why := holder + " holds a claim on " + issue + "; not adopted unless they release it"
		return recommendOnly(RuleCoveredByOtherPR,
			fmt.Sprintf("%s holds a live claim on %s, so the hive does not adopt %s over it", holder, issue, ref),
			fmt.Sprintf("leave %s open: %s has claimed %s; ask them to release the claim, or close %s", ref, holder, issue, ref)), why, true
	}
	return Decision{}, "", false
}

// ContributorReachable reports whether the author's clanker or hive is
// connected or has picked the rework up: the condition under which rung 4
// returns the PR to them and rung 5 never fires.
func (in Input) ContributorReachable() bool { return in.ContributorOnline || in.ReworkPickedUp }

// AdoptsImmediately reports whether the ladder would adopt this head in
// supersede mode right now, without waiting for the grace. The contributor
// nudge and the ladder must agree on one outcome per head
// (hivecommons/hive#18872): a head for which this is true is not nudged
// ("back in your court") only to be adopted minutes later; and a head that is
// given a real chance (ContributorReachable) is never adopted by rung 5.
func AdoptsImmediately(in Input) bool {
	d, ok := decideLadder(in, "this PR")
	return ok && d.Verdict == VerdictAdoptSupersede
}

// referenceOnlyWhy is rung 1's skip reason when the open PR only references
// the issue a merged PR closed. It is not "already fixed": a reference never
// said the PR delivers that issue, so the merged closer cannot have superseded
// it (the supersession sweep draws the same line, hivecommons/hive#17134).
func referenceOnlyWhy(c MergedCloser) string {
	if c.Issue > 0 {
		return fmt.Sprintf("this PR only references #%d, which merged PR #%d closed; it never claimed to close it", c.Issue, c.PR)
	}
	return fmt.Sprintf("this PR only references merged PR #%d without claiming it supersedes this one", c.PR)
}

// decideAlreadyFixed is rung 1: close as superseded by the merged closer,
// with a courteous note naming it. A paused repo gets a recommendation instead
// of a write; so does a person's PR until somebody confirms the close.
func decideAlreadyFixed(in Input, ref string, c MergedCloser) (Decision, string) {
	text := SupersededText(c)
	closer := "#" + itoa(c.PR)
	if c.SHA != "" {
		closer += " (" + shortSHA(c.SHA) + ")"
	}
	var rationale string
	if c.Issue > 0 {
		rationale = fmt.Sprintf("issue #%d is closed and merged PR %s closed it, so %s has nothing left to deliver; it is closed as superseded, not adopted (hivecommons/hive#15289)", c.Issue, closer, ref)
	} else {
		rationale = fmt.Sprintf("merged PR %s declares that it supersedes %s, so nothing is left to deliver; it is closed as superseded, not adopted (hivecommons/hive#15289)", closer, ref)
	}
	switch {
	case in.RepoPaused:
		return recommendOnly(RuleAlreadyFixed, rationale+"; the repo is paused, so the hive only recommends", "close "+ref+" as "+text), text + " (repo paused: recommend only)"
	case in.PersonAuthored() && !in.OwnerConfirmed:
		return recommendOnly(RuleAlreadyFixed, rationale+"; a person pushed it themselves, so the hive asks them to close it", "close "+ref+" as "+text), text + " (person-authored: recommend only)"
	}
	note := fmt.Sprintf("Thank you for this PR. %s, so there is nothing left for it to deliver and the hive is closing it as superseded. Your work is credited on the issue.", strings.ToUpper(text[:1])+text[1:])
	return Decision{
		Verdict: VerdictCloseSuperseded, Rule: RuleAlreadyFixed, Text: text,
		Rationale: rationale,
		Actions:   []Action{{Kind: ActionCloseDuplicate, Target: c.PR, Text: note}},
	}, text
}

// mergeBlockers names what keeps a head from the merge queue.
func mergeBlockers(in Input) string {
	var b []string
	if in.Conflicting {
		b = append(b, "conflicting")
	}
	switch {
	case in.CIPending:
		b = append(b, "CI still running")
	case !in.CIGreen:
		b = append(b, "CI not green")
	}
	if in.DCOMissing {
		b = append(b, "DCO missing")
	}
	if in.ReporterTrustHold {
		b = append(b, "reporter-trust hold")
	}
	if in.AdoptionStalled {
		b = append(b, "adoption stalled on a lane blocker")
	}
	if cr := in.ChangeRequest(); cr != "" {
		b = append(b, cr+" still stand")
	}
	if in.HeadNeedsPerson() {
		b = append(b, "the hive's review on this head asks a person")
	}
	if len(b) == 0 {
		return "not mergeable"
	}
	return strings.Join(b, ", ")
}

// fixList is the author's to-do for a head that is not mergeable.
func fixList(in Input) []string {
	var fix []string
	if in.Conflicting {
		fix = append(fix, "rebase onto the base branch")
	}
	if in.DCOMissing {
		fix = append(fix, "add the DCO sign-off")
	}
	// A fork-guarded check is a maintainer's step, not the author's or a
	// fixer's: it never makes the list, and with other checks red beside
	// it the item names only those (hivecommons/hive#14273).
	if in.CIRedOwed() {
		item := "make CI green without widening scope"
		if guarded, others := in.forkGuard(); len(guarded) > 0 {
			item += " (" + checkNames(others) + ")"
		}
		fix = append(fix, item)
	}
	// A standing change request is work, not a question: the decision
	// names it rather than releasing the head over it.
	if cr := in.changeRequestOwed(); cr != "" {
		fix = append(fix, "address "+cr)
	}
	return fix
}

func itoa(n int) string { return fmt.Sprintf("%d", n) }

// LadderRungs returns the rung slugs in evaluation order (for docs/tests).
func LadderRungs() []string { return append([]string(nil), ladderRungs...) }
