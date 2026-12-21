package dashboard

import (
	"context"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Owner-delegate default-approve for verified requires_human verdicts
// (hivecommons/hive#22003).
//
// The review swarm returns requires_human on a head that touches a
// CODEOWNERS-covered or sensitive path even when it verified every fact and
// found nothing (#21972: a Go repin, 91/91 checks green, digests checked,
// zero findings). The person's Approve on such a head adds nothing the
// swarm did not already check, so the delegate's default-approve takes it,
// but only when nothing is left for a person to answer and the head has
// stood long enough for a late finding to land. Opt-in:
// decisions.delegate.requires_human_default_approve.enabled (default off).

// requiresHumanDefaultApproveClass is the marker class and log value.
const requiresHumanDefaultApproveClass = "requires-human-verified"

// requiresHumanCandidate is one 085 row the reviewer's requires_human parked.
type requiresHumanCandidate struct {
	Repo    string
	Number  int
	Head    string
	Reason  string
	Caption string
	// Author is the PR author's login, read for the owner check that keeps
	// the owner's own PR a person's decision.
	Author string
	// Labels, SentinelAlert and StageSince are the row's own reads.
	Labels        []string
	SentinelAlert bool
	StageSince    time.Time
}

// requiresHumanCandidates picks PR rows parked at 085 by the reviewer's
// requires_human verdict on a known head, not held, CI neither red nor
// still running. Eligibility is decided per candidate afterwards.
func requiresHumanCandidates(items []StageTrackerItem, qualify func(string) string) []requiresHumanCandidate {
	var out []requiresHumanCandidate
	for _, it := range items {
		if it.Kind != "pr" || it.Stage != trackerNumberNeedsDecision || it.Head == "" {
			continue
		}
		base, _ := stagelabels.HumanApprovedReason(it.Reason)
		if stagelabels.ReasonClass(strings.ToLower(strings.TrimSpace(base))) != stageengine.StageReasonVerdictRequiresHuman {
			continue
		}
		// The hold pill itself, not only OnHold: a held row the ownership
		// decision puts on the operator (a level-gate, outreach or policy
		// hold) is NeedsHuman with OnHold false, and must never be picked.
		if it.Hold != nil || it.OnHold || stageTrackerOnHold(it) || it.ciRed || it.ciChecking {
			continue
		}
		repo := it.Repo
		if qualify != nil {
			repo = qualify(repo)
		}
		if !strings.Contains(repo, "/") {
			continue
		}
		c := requiresHumanCandidate{
			Repo: repo, Number: it.Number, Head: it.Head, Reason: it.Reason, Caption: it.Caption,
			Author: it.Author, Labels: it.Labels, SentinelAlert: stageTrackerSentinelHeld(it),
		}
		if it.StageSince != nil {
			c.StageSince = *it.StageSince
		}
		out = append(out, c)
	}
	return out
}

// requiresHumanEligibility is everything the rule reads about one head.
type requiresHumanEligibility struct {
	// Verdict is the review aggregate recorded for the current head.
	Verdict      review.Aggregate
	VerdictKnown bool
	Head         string
	Labels       []string
	// SentinelAlert: the head carries a live sentinel alert.
	SentinelAlert bool
	// CIGreen: every check on the head passed.
	CIGreen bool
	// Sensitive: the head changes a sentinel / security sensitive path.
	Sensitive bool
	// Since is when the soak started: the verdict's RecordedAt, else when
	// the row entered 085.
	Since time.Time
	Now   time.Time
	// Answered is true when a person's recorded approval stands on the head
	// after the verdict that asked it, given by somebody other than the PR's
	// author. A question that is answered is not an open question: the
	// delegate may default-approve without re-asking. The author's own answer
	// never counts (requiresHumanQuestionAnswered): GitHub refuses an
	// author's Approve review of their own pull request, so counting it would
	// let the delegate stand in as the second trusted account for a
	// self-answer — the same invariant OwnerAuthored states for owners.
	Answered bool
	// OwnerAuthored is true when the hive owner authored the pull request.
	// The delegate never default-approves it, question or no question:
	// GitHub refuses the owner's own Approve review, so any answer standing
	// on the head is the owner's own word, and the delegate
	// default-approving would stand in as the second trusted account with
	// no second human involved. The ownership pass waits on a person
	// instead (ownership_review_holds.go); another trusted account's
	// GitHub Approve review or `/hive approve` reply still lifts the hold.
	OwnerAuthored bool
	// Soak and SensitiveSoak are the configured soaks, from
	// decisions.delegate.requires_human_default_approve.soak and
	// decisions.delegate.requires_human_default_approve.sensitive_soak

	Soak, SensitiveSoak time.Duration
}

// requiresHumanProvenanceTerms marks a review note that is a provenance or
// licence call: those stay a person's, per the standing exceptions.
var requiresHumanProvenanceTerms = []string{"provenance", "licence", "license", "licensing", "copyright"}

// requiresHumanDefaultApproveEligible reports whether a requires_human head
// may take the delegate's default-approve, and if not, why not. Every
// condition must hold; the reason names the first that does not.
func requiresHumanDefaultApproveEligible(e requiresHumanEligibility) (bool, string) {
	agg := e.Verdict
	switch {
	case !e.VerdictKnown || !strings.EqualFold(strings.TrimSpace(agg.HeadSHA), strings.TrimSpace(e.Head)):
		return false, "no review verdict on the current head"
	case agg.Verdict != review.VerdictRequiresHuman && !agg.RequiresHuman:
		return false, "the verdict on the head is not requires_human"
	case e.SentinelAlert:
		return false, "the head has a sentinel alert"
	case agg.SecurityRequiresPerson():
		return false, "the security review routed the head to a person"
	case reviewQuestionUnresolvedFindings(agg):
		return false, "the review has findings on the head"
	case requiresHumanOpenQuestion(agg) && !e.Answered:
		return false, "the review ends in an open question"
	case e.OwnerAuthored:
		return false, "the head is the owner's own pull request, which stays a person's"
	case requiresHumanProvenanceCall(agg):
		return false, "the review is a provenance or licence call"
	case !stageTrackerHasLabel(e.Labels, stagelabels.RolePrefix+"trusted"):
		return false, "the author is not role/trusted"
	case !e.CIGreen:
		return false, "checks are not green"
	case stagelabels.DCOFromLabels(e.Labels) != stagelabels.DCOYes:
		return false, "DCO does not pass"
	}
	soak := e.Soak
	if e.Sensitive && e.SensitiveSoak > soak {
		soak = e.SensitiveSoak
	}
	since := e.Since
	if !agg.RecordedAt.IsZero() {
		since = agg.RecordedAt
	}
	if since.IsZero() || e.Now.Sub(since) < soak {
		return false, "the soak (" + soak.String() + ") has not passed"
	}
	if e.Sensitive {
		return true, "verified requires_human on a sensitive path: zero findings, trusted author, green, DCO, soaked " + soak.String()
	}
	return true, "verified requires_human: zero findings, trusted author, green, DCO, soaked " + soak.String()
}

// requiresHumanOpenQuestion reports a review that still asks something: a
// recorded decision question, or a note phrased as a question.
func requiresHumanOpenQuestion(agg review.Aggregate) bool {
	if strings.TrimSpace(agg.DecisionQuestion) != "" {
		return true
	}
	for _, s := range append(append([]string{}, agg.HumanSummaries...), agg.Reasons...) {
		if strings.Contains(s, "?") {
			return true
		}
	}
	return false
}

// requiresHumanQuestionAnswered reports a person's recorded approval on head
// that stands after the verdict agg asking it, given by somebody other than
// the PR's author. It reads the same ledger the your-turn decision does and
// applies the same approval-kind, decision-source filter
// (recordedReviewAnswer), so an answered question neither re-parks the row
// nor keeps the delegate from default-approving it — and a
// changes_requested directive or a review-source record never counts as the
// answer. The author's own recorded approval never counts either: GitHub
// refuses an author's Approve review of their own pull request, so a
// self-answer (an owner's, or a merger-tier author's on their own PR) leaves
// the question open for a person. An author the row cannot name cannot be
// excluded; the production sweep populates Author from the live pull request.
func requiresHumanQuestionAnswered(repos []string, number int, head, author string, agg review.Aggregate) bool {
	req, ok := recordedReviewAnswer(repos, number, head, &agg)
	return ok && !sameNormalizedLogin(req.Actor, author)
}

// requiresHumanProvenanceCall reports a review note that is a provenance or
// licence call.
func requiresHumanProvenanceCall(agg review.Aggregate) bool {
	for _, s := range append(append([]string{}, agg.HumanSummaries...), agg.Reasons...) {
		lower := strings.ToLower(s)
		for _, t := range requiresHumanProvenanceTerms {
			if strings.Contains(lower, t) {
				return true
			}
		}
	}
	return false
}

// requiresHumanDefaultApproveEnabled is
// decisions.delegate.requires_human_default_approve.enabled (default off).
func (s *Server) requiresHumanDefaultApproveEnabled() bool {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return false
	}
	return s.deps.Config.Decisions.Delegate.RequiresHumanDefaultApproveEnabled()
}

// requiresHumanSensitivePaths are the sentinel's and the security review's
// sensitive-path globs.
func (s *Server) requiresHumanSensitivePaths() []string {
	var extra []string
	if s != nil && s.deps != nil && s.deps.Config != nil {
		extra = append(extra, s.deps.Config.Security.SensitivePaths...)
		extra = append(extra, s.deps.Config.Sentinel.SensitivePaths...)
	}
	return review.SecuritySensitivePaths(extra)
}

// autoApproveRequiresHuman runs the rule over the sweep's 085 rows and
// starts at most budget delegated decisions. It reports how many ran.
func (s *Server) autoApproveRequiresHuman(ctx context.Context, cands []requiresHumanCandidate, lookup func(string, int, string) (review.Aggregate, bool), now time.Time, budget int) int {
	if !s.requiresHumanDefaultApproveEnabled() || budget <= 0 {
		return 0
	}
	soak, sensitiveSoak := s.deps.Config.Decisions.Delegate.RequiresHumanDefaultApproveSoaks()
	started := 0
	for _, c := range cands {
		if started >= budget || ctx.Err() != nil {
			break
		}
		if !s.delegateDecisionEnabled(c.Repo) || s.reviewQuestionAuto.seen(c.Repo, c.Number, c.Head) {
			continue
		}
		e := requiresHumanEligibility{
			Head: c.Head, Labels: c.Labels, SentinelAlert: c.SentinelAlert, CIGreen: true,
			Since: c.StageSince, Now: now, Soak: soak, SensitiveSoak: sensitiveSoak,
			// The owner's own PR never takes the delegate's default-approve,
			// question or no question: the delegate must not stand in as
			// the second trusted account the ownership pass waits on there.
			OwnerAuthored: s.isOwnerLogin(c.Author),
		}
		if lookup != nil {
			e.Verdict, e.VerdictKnown = lookup(c.Repo, c.Number, c.Head)
			if !e.VerdictKnown {
				_, short, _ := strings.Cut(c.Repo, "/")
				e.Verdict, e.VerdictKnown = lookup(short, c.Number, c.Head)
			}
		}
		if e.VerdictKnown {
			// A question a person already answered is not open: without this
			// the recorded question kept the delegate off a verified head
			// forever, and the hive re-asked what was settled
			// (hivecommons/hive#25370). The author's own answer never counts
			// (requiresHumanQuestionAnswered), so a self-answered question
			// stays the person's the OwnerAuthored rule keeps it.
			_, short, _ := strings.Cut(c.Repo, "/")
			e.Answered = requiresHumanQuestionAnswered([]string{c.Repo, short}, c.Number, c.Head, c.Author, e.Verdict)
		}
		// Everything but the sensitive-path soak first, so a head still
		// inside the normal soak costs no GitHub read.
		if ok, why := requiresHumanDefaultApproveEligible(e); !ok {
			s.reviewQuestionLogger().Debug("requires_human kept for a person", "repo", c.Repo, "pr", c.Number, "head", c.Head, "reason", why)
			continue
		}
		_, files, err := s.reviewQuestionPRFacts(ctx, c.Repo, c.Number)
		if err != nil {
			s.reviewQuestionLogger().Debug("requires_human default-approve skipped: PR read failed", "repo", c.Repo, "pr", c.Number, "error", err)
			continue
		}
		paths := s.requiresHumanSensitivePaths()
		for _, f := range files {
			if review.PathMatchesAny(f.Path, paths) {
				e.Sensitive = true
				break
			}
		}
		ok, why := requiresHumanDefaultApproveEligible(e)
		if !ok {
			s.reviewQuestionLogger().Debug("requires_human kept for a person", "repo", c.Repo, "pr", c.Number, "head", c.Head, "reason", why)
			continue
		}
		done, ran := s.runAutoDelegate(ctx, autoDelegateRun{
			Repo: c.Repo, Number: c.Number, Head: c.Head, Reason: c.Reason, Caption: c.Caption,
			Class: requiresHumanDefaultApproveClass, Why: why,
		}, now)
		if !ran {
			continue
		}
		started++
		verdict, rule := "", ""
		if done.Decision != nil {
			verdict, rule = string(done.Decision.Verdict), done.Decision.Rule
		}
		s.reviewQuestionLogger().Info("requires_human default-approved by delegate",
			"repo", c.Repo, "pr", c.Number, "head", c.Head, "class", requiresHumanDefaultApproveClass, "reason", why,
			"sensitive", e.Sensitive, "verdict", verdict, "rule", rule, "status", done.Status, "error", done.Error)
	}
	return started
}
