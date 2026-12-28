package dashboard

import (
	"context"
	"slices"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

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

// requiresHumanReadOnlyScopesClass is the marker class of the read-only
// workflow permission release (hivecommons/hive#27328), so the once-per-head
// ledger and the logs distinguish it from the plain verified default-approve.
const requiresHumanReadOnlyScopesClass = "requires-human-read-only-scopes"

// requiresHumanCandidate is one 085 row the reviewer's requires_human parked.
type requiresHumanCandidate struct {
	Repo    string
	Number  int
	Head    string
	Reason  string
	Caption string
	// Author is the PR author's login, read for the owner check that keeps
	// the owner's own PR a person's decision and for the self-answer check
	// (requiresHumanQuestionAnswered).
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
	// Answered is true when the recorded approval of a person other than the
	// PR's author stands on the head after the verdict that asked it. A
	// question that is answered is not an open question: the delegate may
	// default-approve without re-asking.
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
	// ReadOnlyScopesCandidate: the operator opted into the read-only
	// workflow permission release
	// (decisions.delegate.requires_human_default_approve.read_only_scopes)
	// and the security hold is all the review left on the head
	// (securityHoldIsBare). Set before the files pass; that pass then
	// proves the change into ReadOnlyScopes.
	ReadOnlyScopesCandidate bool
	// ReadOnlyScopes are the exact read-level permission lines proved on
	// the head's diff; ReadOnlyScopesKnown says the files pass ran. An
	// unproved candidate keeps the head a person's.
	ReadOnlyScopes      []string
	ReadOnlyScopesKnown bool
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
	// A security-routed head leaves the switch here unless it is a candidate
	// for the read-only release. A candidate matches neither case, so every
	// gate below applies to it too.
	case agg.SecurityRequiresPerson() && !e.ReadOnlyScopesCandidate:
		return false, "the security review routed the head to a person"
	case agg.SecurityRequiresPerson() && e.ReadOnlyScopesKnown && len(e.ReadOnlyScopes) == 0:
		return false, "the security review routed the head to a person and the diff is not a proved read-only workflow permission addition"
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
	if agg.SecurityRequiresPerson() && len(e.ReadOnlyScopes) > 0 {
		return true, "security hand-off released: the diff only adds the read-only workflow permissions (" + strings.Join(e.ReadOnlyScopes, ", ") + "); sole security holdout, trusted author, green, DCO, soaked " + soak.String()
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
// that stands after the verdict agg asking it. It reads the same ledger the
// your-turn decision does and applies the same approval-kind, decision-source
// filter (recordedReviewAnswer), so an answered question neither re-parks the
// row nor keeps the delegate from default-approving it — and a
// changes_requested directive or a review-source record never counts as the
// answer. The PR author's own answer never counts here either: a trusted
// merger who is not an owner can record a decision on their own PR, and the
// delegate default-approving on it would admit the head with no second
// person involved. An unknown author reads as unanswered.
func requiresHumanQuestionAnswered(repos []string, number int, head, author string, agg review.Aggregate) bool {
	req, ok := recordedReviewAnswer(repos, number, head, &agg)
	return ok && answeredByAnother(req, author)
}

// answerLogin folds a login for the self-answer check: case, a leading "@"
// and the hub's "github:" prefix. Unlike fleetreport.NormalizeLogin it keeps
// a "name[bot]" login, so a bot-authored PR still has a known author.
func answerLogin(login string) string {
	login = strings.ToLower(strings.TrimSpace(login))
	return strings.TrimPrefix(strings.TrimPrefix(login, "@"), "github:")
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

// requiresHumanReadOnlyScopesEnabled is
// decisions.delegate.requires_human_default_approve.read_only_scopes
// (default off; the parent rule must be on too).
func (s *Server) requiresHumanReadOnlyScopesEnabled() bool {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return false
	}
	return s.deps.Config.Decisions.Delegate.RequiresHumanDefaultApproveReadOnlyScopesEnabled()
}

// delegatedChangedFiles adapts the forge's changed-file listing for the
// review package's diff proofs.
func delegatedChangedFiles(files []*gh.CommitFile) []review.ChangedFile {
	out := make([]review.ChangedFile, 0, len(files))
	for _, f := range files {
		if f == nil {
			continue
		}
		out = append(out, review.ChangedFile{
			Path: f.GetFilename(), Status: f.GetStatus(), Patch: f.GetPatch(), PreviousPath: f.GetPreviousFilename(),
		})
	}
	return out
}

// securityHoldIsBare reports that the security hand-off is all the review
// left on the head (hivecommons/hive#27328): the sole holdout, with no
// finding, no open question and no provenance or licence call. The sweep and
// the delegate's own gather both read it, so they never disagree on a head.
func securityHoldIsBare(agg review.Aggregate) bool {
	return agg.SecuritySoleHoldout() && !reviewQuestionUnresolvedFindings(agg) &&
		!requiresHumanOpenQuestion(agg) && !requiresHumanProvenanceCall(agg)
}

// securityHoldSoaked reports that the verdict has stood for the
// sensitive-path soak. The release only takes workflow files, and those are
// always a sensitive path.
func (s *Server) securityHoldSoaked(agg review.Aggregate, now time.Time) bool {
	if !s.requiresHumanReadOnlyScopesEnabled() || agg.RecordedAt.IsZero() {
		return false
	}
	_, soak := s.deps.Config.Decisions.Delegate.RequiresHumanDefaultApproveSoaks()
	return now.Sub(agg.RecordedAt) >= soak
}

// provedReadOnlyScopes proves the read-level workflow permission scopes the
// PR grants (hivecommons/hive#27328): the changed lines first, then each
// workflow file as a whole, before (at the merge base the diff is taken
// from) and after. nil when any of it cannot be read or proved.
func provedReadOnlyScopes(ctx context.Context, client *gh.Client, owner, name string, pr *gh.PullRequest, files []*gh.CommitFile) []string {
	if len(readOnlyScopeAdditions(pr, files)) == 0 {
		return nil
	}
	base, head := pr.GetBase().GetSHA(), pr.GetHead().GetSHA()
	if base == "" || head == "" {
		return nil
	}
	cmp, _, err := client.Repositories.CompareCommits(ctx, owner, name, base, head, &gh.ListOptions{PerPage: 1})
	if err != nil {
		return nil
	}
	mergeBase := cmp.GetMergeBaseCommit().GetSHA()
	if mergeBase == "" {
		return nil
	}
	read := func(path, ref string) (string, bool) {
		file, _, _, err := client.Repositories.GetContents(ctx, owner, name, path, &gh.RepositoryContentGetOptions{Ref: ref})
		if err != nil || file == nil {
			return "", false
		}
		text, err := file.GetContent()
		return text, err == nil
	}
	var scopes []string
	for _, f := range files {
		before, ok := read(f.GetFilename(), mergeBase)
		if !ok {
			return nil
		}
		after, ok := read(f.GetFilename(), head)
		if !ok {
			return nil
		}
		added, ok := review.WorkflowPermissionsReadOnlyPostState(before, after)
		if !ok {
			return nil
		}
		scopes = append(scopes, added...)
	}
	slices.Sort(scopes)
	return slices.Compact(scopes)
}

// readOnlyScopeAdditions reads, from the PR's own changed-file listing, the
// read-level workflow permission lines the diff adds
// (hivecommons/hive#27328). nil when the listing is truncated or the diff
// is anything but workflow `permissions:` lines with read-level additions.
// It is provedReadOnlyScopes' first half, never a proof on its own.
func readOnlyScopeAdditions(pr *gh.PullRequest, files []*gh.CommitFile) []string {
	if pr == nil || pr.GetChangedFiles() > len(files) {
		return nil
	}
	added, ok := review.WorkflowPermissionsReadOnlyAdditions(delegatedChangedFiles(files))
	if !ok || len(added) == 0 {
		return nil
	}
	return added
}

// securityReadOnlyScopeAdditions reads the PR's changed files from the
// forge and proves the read-only permission additions on them
// (hivecommons/hive#27328). head is the head the verdict was recorded on:
// a push since asks again, exactly as the plain rule's head check does.
// nil on any read failure: the sweep only runs the delegate on a head it
// could prove, so an unreadable diff keeps the head a person's instead of
// spending the run on a refusal.
func (s *Server) securityReadOnlyScopeAdditions(ctx context.Context, repoFull string, number int, head string) []string {
	if s == nil || s.deps == nil || s.deps.GHClient == nil {
		return nil
	}
	client := s.deps.GHClient.GoGitHub()
	owner, name, ok := strings.Cut(repoFull, "/")
	if !ok || client == nil {
		return nil
	}
	pr, _, err := client.PullRequests.Get(ctx, owner, name, number)
	if err != nil || pr == nil {
		return nil
	}
	if !strings.EqualFold(strings.TrimSpace(pr.GetHead().GetSHA()), strings.TrimSpace(head)) {
		return nil
	}
	files, err := delegatedPRFiles(ctx, client, owner, name, number)
	if err != nil {
		return nil
	}
	return provedReadOnlyScopes(ctx, client, owner, name, pr, files)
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
			// (hivecommons/hive#25370).
			_, short, _ := strings.Cut(c.Repo, "/")
			e.Answered = requiresHumanQuestionAnswered([]string{c.Repo, short}, c.Number, c.Head, c.Author, e.Verdict)
			// The read-only workflow permission release
			// (hivecommons/hive#27328) is the one security-routed head this
			// rule may take; the files pass below proves the diff.
			// The delegate needs the verdict's own time for the soak, so a
			// verdict without one is not a candidate.
			e.ReadOnlyScopesCandidate = s.requiresHumanReadOnlyScopesEnabled() && securityHoldIsBare(e.Verdict) && !e.Verdict.RecordedAt.IsZero()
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
		if e.ReadOnlyScopesCandidate && e.Verdict.SecurityRequiresPerson() {
			e.ReadOnlyScopes = s.securityReadOnlyScopeAdditions(ctx, c.Repo, c.Number, c.Head)
			e.ReadOnlyScopesKnown = true
		}
		ok, why := requiresHumanDefaultApproveEligible(e)
		if !ok {
			s.reviewQuestionLogger().Debug("requires_human kept for a person", "repo", c.Repo, "pr", c.Number, "head", c.Head, "reason", why)
			continue
		}
		class := requiresHumanDefaultApproveClass
		if e.Verdict.SecurityRequiresPerson() {
			class = requiresHumanReadOnlyScopesClass
		}
		done, ran := s.runAutoDelegate(ctx, autoDelegateRun{
			Repo: c.Repo, Number: c.Number, Head: c.Head, Reason: c.Reason, Caption: c.Caption,
			Class: class, Why: why,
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
			"repo", c.Repo, "pr", c.Number, "head", c.Head, "class", class, "reason", why,
			"sensitive", e.Sensitive, "verdict", verdict, "rule", rule, "status", done.Status, "error", done.Error)
	}
	return started
}
