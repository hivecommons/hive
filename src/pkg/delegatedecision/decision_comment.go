package delegatedecision

import (
	"fmt"
	"strings"
	"time"
)

// Plain-words rendering of a delegated decision for the PR / issue comment
// and the dashboard (hivecommons/hive#14822: the owner opened the PR the
// hive had decided on and could not tell what the hive had done, why it
// had not worked, or what "supersede" meant). Every comment the delegate
// writes carries four lines any operator can act on — Hive decided / Why /
// What happens next / If it doesn't happen — built from the glossary, and
// a follow-up comment states plainly when the expected effect timed out.

// DefaultEffectTimeout is how long a recorded decision is given to take
// effect before it is reported as stuck (decisions.delegate.effect_timeout).
const DefaultEffectTimeout = 30 * time.Minute

// StalledMarkerPrefix opens the HTML comment stamped on the follow-up the
// delegate posts when a decision did not take effect, so it is posted once.
const StalledMarkerPrefix = "<!-- hive:decision-stalled"

// Effect is what a decision is expected to cause, in plain words, and what
// the owner can do when it does not happen.
type Effect struct {
	// What is the expected effect ("this PR is closed and a fresh
	// hive-authored PR with the same commits is opened"); "" when the
	// decision keeps the park and nothing is expected to change.
	What string
	// IfNot names the owner's options when What does not happen.
	IfNot string
	// Waits is true when something is expected to happen (What != "").
	Waits bool
	// Settled, when nothing is awaited, is the plain sentence "What
	// happens next" prints in place of "Nothing by itself.": the decision
	// already did all the hive does, and a person finishes the item (an
	// approval on a repo whose auto-merge is off).
	Settled string
}

// humanMergesSettled is "What happens next" for a decision that clears a
// PR on a repo the hive does not merge (CommentOptions.HumanMerges). It
// names the same switch as the merge verdict's "auto-merge is off for this
// repo (…) — a person merges it" reason.
const humanMergesSettled = "a person merges this PR — auto-merge is off for this repo (its auto-merge setting, or the repo's level in force is below ACMM L6), so the hive will not merge it and has nothing left to do here"

// ExpectedEffect says what d should cause on an item of kind, on a repo the
// hive merges. ExpectedEffectWith also reads whether a person merges it.
func ExpectedEffect(d Decision, kind Kind) Effect {
	return ExpectedEffectWith(d, CommentOptions{Kind: kind})
}

// ExpectedEffectWith says what d should cause on an item of opts.Kind. A PR
// the decision clears for merge on a repo whose auto-merge is off
// (opts.HumanMerges) awaits nothing from the hive: no merge-queue promise,
// no deadline, and so no "decision-stalled" follow-up.
func ExpectedEffectWith(d Decision, opts CommentOptions) Effect {
	kind := opts.Kind
	switch {
	case d.Verdict == VerdictOperatorAction:
		// Nothing the hive does moves this; the dedup answer reads "already
		// decided <when>; waiting on <who>" from this line.
		return Effect{IfNot: "Waiting on the spoke owner: " + strings.TrimPrefix(strings.TrimSuffix(strings.TrimSpace(d.Text), "."), operatorActionPrefix) + ". The report clears itself once it stops recurring; `/fixed` closes it by hand."}
	case d.Verdict == VerdictRefused, d.Verdict == VerdictOwnerOnly, d.Verdict == VerdictRecommendOnly, d.KeepsPark:
		return Effect{IfNot: "The item stays parked until a person decides it: approve it, give direction, or close it from the Activity Monitor."}
	case d.Verdict == VerdictNotNow:
		return Effect{Waits: true, What: "this issue is closed as not planned; re-propose it with the incident or recurrence it would prevent",
			IfNot: "Close it by hand on GitHub, or approve it yourself if you want it built anyway."}
	case d.Verdict == VerdictClose:
		return Effect{Waits: true, What: "this advisory is closed as completed; its items are tracked by the hive",
			IfNot: "Close it by hand on GitHub, or leave it: the hive's sweep closes it once every item is resolved."}
	case d.Verdict == VerdictAdoptSupersede:
		return Effect{Waits: true,
			What:  "the hive closes this PR and opens a fresh hive-authored PR with the same commits and sign-off, then finishes that one",
			IfNot: "A maintainer can merge this PR by hand, re-run the decision, close it as superseded, or send it back for a new commit. Where the hive cannot direct the PR, leave a changes-requested review on GitHub instead of sending it back."}
	case d.Verdict == VerdictCloseDuplicate, d.Verdict == VerdictCloseSuperseded:
		return Effect{Waits: true, What: "this item is closed", IfNot: "Close it by hand on GitHub."}
	case opts.hiveFixerWords(d):
		// The hive adopted the PR in place: its own fixer pushes the
		// branch, not the contributor's agent (projectbluefin/utah-packages#1309).
		return Effect{Waits: true, What: "the hive's fixer pushes a new commit with that change to this PR's branch; nothing is asked of the PR's author",
			IfNot: "Re-run the decision, give different direction, or close it."}
	case d.Verdict == VerdictDirection:
		return Effect{Waits: true, What: "the author agent pushes a new commit with that change",
			IfNot: "Re-run the decision, give different direction, or close it."}
	case kind == KindIssue:
		return Effect{Waits: true, What: "the issue leaves Needs decision and an agent picks it up",
			IfNot: "Re-run the decision, or remove the park label by hand."}
	case opts.HumanMerges:
		return Effect{Settled: humanMergesSettled,
			IfNot: "Merge it by hand on GitHub (or Merge now, for a maintainer) once its checks are green; approving again does not help."}
	default:
		return Effect{Waits: true, What: "the merge queue merges this PR once its checks are green",
			IfNot: "A maintainer can merge it by hand or send it back for a new commit; approving again does not help. Where the hive cannot direct the PR, leave a changes-requested review on GitHub instead of sending it back."}
	}
}

// ActionPlain is the plain-words name of what d does on a PR ("close this
// PR and open a fresh hive-authored PR with the same commits").
func ActionPlain(d Decision) string {
	return ActionPlainOn(d, KindPR)
}

// ActionPlainOn is ActionPlain for an item of kind: an issue's `approve`
// is "approved to proceed — an agent may claim it", never "approved for
// merge".
func ActionPlainOn(d Decision, kind Kind) string {
	switch d.Verdict {
	case VerdictApprove, VerdictQuarantineFlaky, VerdictAcceptRatchet, VerdictAcceptProposal, VerdictDirection,
		VerdictCloseDuplicate, VerdictCloseSuperseded, VerdictOwnerOnly, VerdictRecommendOnly, VerdictRefused,
		VerdictOperatorAction, VerdictNotNow, VerdictClose:
		return VerdictPlainOn(d.Verdict, kind)
	case VerdictAdoptSupersede:
		return PlainOn(GlossarySupersede, kind)
	}
	return humanizeSlug(string(d.Verdict))
}

// CommentOptions tunes the plain-words block of a decision comment.
type CommentOptions struct {
	// Kind of the item (issue or PR); affects "what happens next".
	Kind Kind
	// EffectTimeout is printed as "expected within …"; zero omits it.
	EffectTimeout time.Duration
	// HiveFixerConfirmed marks a RuleAdoptedFixer direction on a PR the
	// PR-decision relay confirmed it carries to the hive's own fixer (the
	// hive adopted the PR in place and owns its branch). Only then do
	// "Hive decided" and "What happens next" name the hive's fixer; every
	// other caller (the stalled follow-up, the dedup answer) keeps the
	// plain direction wording, which promises no fixer.
	HiveFixerConfirmed bool
	// HumanMerges marks a PR on a repo the hive does not merge: its
	// auto-merge switch is off (config.RepoAutoMergeEnabled — the repo's
	// setting, or the repo's level in force below ACMM L6). A decision
	// that clears the PR then
	// says a person merges it instead of promising the merge queue. False
	// (the zero value) keeps the merge-queue wording.
	HumanMerges bool
}

// hiveFixerWords reports whether d's lines name the hive's fixer: a
// RuleAdoptedFixer direction on a PR the relay confirmed is the fixer's
// (projectbluefin/utah-packages#1309).
func (opts CommentOptions) hiveFixerWords(d Decision) bool {
	return opts.HiveFixerConfirmed && opts.Kind != KindIssue && d.Verdict == VerdictDirection && d.Rule == RuleAdoptedFixer
}

// PlainWords renders the four operator lines for d.
func PlainWords(d Decision, opts CommentOptions) string {
	var b strings.Builder
	action := ActionPlainOn(d, opts.Kind)
	if opts.hiveFixerWords(d) {
		action = "told the hive's fixer what to change"
	}
	fmt.Fprintf(&b, "**Hive decided:** %s.", CapitalizeFirst(action))
	if why := RulePlain(d.Rule); why != "" {
		fmt.Fprintf(&b, "\n**Why:** %s.", CapitalizeFirst(why))
	}
	eff := ExpectedEffectWith(d, opts)
	if eff.Waits {
		fmt.Fprintf(&b, "\n**What happens next:** %s", CapitalizeFirst(eff.What))
		if opts.EffectTimeout > 0 {
			fmt.Fprintf(&b, " — expected within %s", humanDuration(opts.EffectTimeout))
		}
		b.WriteString(".")
		fmt.Fprintf(&b, "\n**If it doesn't happen:** %s", eff.IfNot)
	} else if eff.Settled != "" {
		fmt.Fprintf(&b, "\n**What happens next:** %s.", CapitalizeFirst(eff.Settled))
		if eff.IfNot != "" {
			fmt.Fprintf(&b, " %s", eff.IfNot)
		}
	} else {
		fmt.Fprintf(&b, "\n**What happens next:** Nothing by itself. %s", eff.IfNot)
	}
	return b.String()
}

// CommentBodyWith is CommentBody with the plain-words block tuned by opts.
func CommentBodyWith(d Decision, hiveID, requester string, opts CommentOptions) string {
	if IsEarlyStageRule(d.Rule) {
		return earlyStageComment(d, hiveID, requester)
	}
	var b strings.Builder
	switch {
	case d.Verdict == VerdictRefused:
		fmt.Fprintf(&b, "Hive (owner-delegate) did not decide this item: %s.", d.Rationale)
	case d.Verdict == VerdictNotNow:
		// Not a `/hive decision` line: the unpark sweep must not read a
		// declined proposal as an approval.
		fmt.Fprintf(&b, "%s\n\nRationale: %s. Closed as not planned.", CapitalizeFirst(d.Text), d.Rationale)
	case d.Verdict == VerdictClose:
		fmt.Fprintf(&b, "%s\n\nRationale: %s. Closed as completed.", CapitalizeFirst(d.Text), d.Rationale)
	case d.KeepsPark:
		park := LabelNeedsDecision
		if opts.Kind == KindIssue {
			park = LabelIssueNeedsDecision
		}
		fmt.Fprintf(&b, "%s\n\nRationale: %s. `%s` stays.", d.Text, d.Rationale, park)
	default:
		fmt.Fprintf(&b, "/hive decision %s\n\nRationale: %s.", d.Text, d.Rationale)
	}
	fmt.Fprintf(&b, "\n\n%s", PlainWords(d, opts))
	by := "the hive"
	if r := strings.TrimSpace(requester); r != "" {
		by = "the hive at @" + r + "'s request"
	}
	fmt.Fprintf(&b, "\n\n_Decided by %s as the owner's delegate under the %s policy (rule `%s`)._\n%s", by, PolicyName, d.Rule, Marker(hiveID))
	return b.String()
}

// StalledMarker is the audit stamp on the follow-up comment for rule.
func StalledMarker(hiveID, rule string) string {
	hiveID = strings.TrimSpace(hiveID)
	if hiveID == "" {
		hiveID = "unknown"
	}
	return fmt.Sprintf("%s by=%s rule=%s -->", StalledMarkerPrefix, hiveID, strings.TrimSpace(rule))
}

// IsStalledComment reports whether body is a stalled follow-up (for rule,
// when rule is non-empty).
func IsStalledComment(body, rule string) bool {
	if !strings.Contains(body, StalledMarkerPrefix) {
		return false
	}
	return rule == "" || strings.Contains(body, " rule="+strings.TrimSpace(rule)+" ")
}

// StallFacts is what the stalled follow-up actually knows about the ask, so
// "Why it hasn't" names a concrete cause instead of restating the symptom the
// action was meant to fix (hivecommons/hive#24094 / #24152). Known is false
// for decisions that ask no lane (an adoption, a close), which keep the
// glossaried reason alone.
type StallFacts struct {
	Known bool
	// Lane is who was told ("the author agent", "@x's clanker", "the hive's
	// fixer"); empty when no lane carries a direction on this item.
	Lane string
	// LaneReached is true when the request was dispatched to an agent.
	LaneReached bool
	// LaneStatus is the lane's last observed status or error in plain words.
	LaneStatus string
	// NewCommit is true when a commit landed on the branch after the ask.
	NewCommit bool
	// Head is the branch head the fact was read at (for the short SHA).
	Head string
}

// StalledCommentBody is the follow-up the delegate posts when the decision
// recorded at decidedAt has not caused its expected effect: what was
// decided, when, what should have happened, why it has not (plain words
// from the glossary for the lane reason), and what the owner can do.
func StalledCommentBody(d Decision, kind Kind, decidedAt time.Time, whySlug string, options []string, hiveID string) string {
	return StalledCommentBodyWith(d, kind, decidedAt, whySlug, options, hiveID, StallFacts{})
}

// StalledCommentBodyWith is StalledCommentBody with the concrete facts of
// the ask, so "Why it hasn't" can name the lane that was told, its last
// status, and whether a new commit has appeared.
func StalledCommentBodyWith(d Decision, kind Kind, decidedAt time.Time, whySlug string, options []string, hiveID string, facts StallFacts) string {
	eff := ExpectedEffect(d, kind)
	var b strings.Builder
	fmt.Fprintf(&b, "**Hive decided %s at %s, but it hasn't taken effect.**", ActionPlainOn(d, kind), decidedAt.UTC().Truncate(time.Second).Format(time.RFC3339))
	if eff.What != "" {
		fmt.Fprintf(&b, "\n\n**What should have happened:** %s.", CapitalizeFirst(eff.What))
	}
	why := DetailOn(whySlug, kind)
	if strings.TrimSpace(whySlug) == "" {
		why = Detail(GlossaryEffectUnknown)
	}
	if facts.Known {
		why = stallFactsLine(facts, decidedAt) + why
	}
	fmt.Fprintf(&b, "\n**Why it hasn't:** %s", why)
	if len(options) > 0 {
		fmt.Fprintf(&b, "\n**What you can do:** %s.", strings.Join(options, " · "))
	} else if eff.IfNot != "" {
		fmt.Fprintf(&b, "\n**What you can do:** %s", eff.IfNot)
	}
	fmt.Fprintf(&b, "\n\n_Posted by the hive as the owner's delegate; the rule was: %s (`%s`)._\n%s", RulePlain(d.Rule), d.Rule, StalledMarker(hiveID, d.Rule))
	return b.String()
}

// stallFactsLine names the lane, its last status, and whether the branch has
// moved, as a sentence (with a trailing space) that leads "Why it hasn't".
func stallFactsLine(f StallFacts, decidedAt time.Time) string {
	if !f.LaneReached {
		return "The request never reached a lane: no author agent, clanker or fixer carries a direction on this item. "
	}
	lane := strings.TrimSpace(f.Lane)
	if lane == "" {
		lane = "the author lane"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "The request was dispatched to %s at %s. ", lane, decidedAt.UTC().Truncate(time.Second).Format(time.RFC3339))
	if s := strings.TrimSpace(f.LaneStatus); s != "" {
		fmt.Fprintf(&b, "Its last observed status: %s. ", strings.TrimSuffix(s, "."))
	}
	switch {
	case f.NewCommit:
		b.WriteString("A new commit has landed on the branch since the ask. ")
	case strings.TrimSpace(f.Head) != "":
		fmt.Fprintf(&b, "No new commit has landed on the branch since the ask (head %s). ", shortStallSHA(f.Head))
	default:
		b.WriteString("No new commit has landed on the branch since the ask. ")
	}
	return b.String()
}

// shortStallSHA is the seven-character prefix of a commit SHA.
func shortStallSHA(sha string) string {
	sha = strings.TrimSpace(sha)
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// CapitalizeFirst upper-cases the first byte of a trimmed phrase.
func CapitalizeFirst(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func humanDuration(d time.Duration) string {
	d = d.Round(time.Minute)
	if d < time.Hour {
		return fmt.Sprintf("%d min", int(d.Minutes()))
	}
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	if m == 0 {
		return fmt.Sprintf("%d h", h)
	}
	return fmt.Sprintf("%d h %d min", h, m)
}
