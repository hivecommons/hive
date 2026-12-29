package github

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/gfi"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Verified close (hivecommons/hive#19299, the #17157 / #19177 pattern).
//
// A multi-phase PR says `Refs #N`; on merge the claim sync and
// close-on-merge label the issue hive/partially-addressed and the stage
// engine sends it back to 010. The scanner's verify-once kick then reads
// the issue and the merged work and writes its verdict. Until now that
// verdict was free text ("This can be closed"), nothing acted on it, and a
// finished issue sat at 010 until a person closed it.
//
// The scanner now ends its verification note with a machine-readable
// marker:
//
//	<!-- hive:verification verdict=complete prs=19172,19179 -->
//	<!-- hive:verification verdict=partial prs=19172 -->
//
// verdict=complete means nothing is left on the issue; prs names the
// merged PRs that delivered it. This sweep reads the marker from the
// hive's own comments (an agent's note is relayed under the hive identity;
// a marker from anyone else is ignored) and:
//
//   - closes the issue as completed, with an evidence comment citing the
//     merged PRs, when every guard holds on two reads
//     verifyCloseSettleInterval apart;
//   - parks it for a person (VerifyCloseLabel, the 045 park the dashboard
//     shows with a one-click Close) when the verdict is complete but a
//     confidence guard does not hold;
//   - labels it hive/verified-open on verdict=partial, so later kicks
//     implement the remainder instead of re-verifying.
//
// Never touched: a held or hive/tracking issue, an umbrella or tracker
// (closeDoneTracker owns those), a decomposed parent with an open child, an
// issue a person reopened, and an issue a person took out of the
// verify-close lane by removing its label. The settle bookkeeping is the
// tracker auto-close's (trackerReadDue / trackerSettled, hivecommons/hive#19151).

const (
	// VerifyCloseLabel is the verify-close lane: an issue the scanner
	// verified complete that the hive will not close on its own. It is a
	// hard-suppress park (stage/045-needs-decision): no agent is offered
	// it, and the dashboard leads its row with Close.
	VerifyCloseLabel = config.VerifyCloseLabel
	// VerifyCloseLabelColor is the label colour (the likely-done green).
	VerifyCloseLabelColor = "0e8a16"
	// VerifyCloseLabelDescription is the description the label is created with.
	VerifyCloseLabelDescription = "Scanner verified this complete; a person confirms the close"

	// verifyCloseSettleInterval is how far apart the two reads that must see
	// the same evidence are, so a close never lands between two PRs or
	// before a second note can disagree. It is the tracker auto-close's.
	verifyCloseSettleInterval = trackerSettleInterval
	// verifyCloseMaxPRs bounds the PR reads one issue can cost per read. An
	// issue that cites or links more is parked for a person instead.
	verifyCloseMaxPRs = 20
	// verifyCloseKeyPrefix namespaces this sweep's settle records in the
	// tracker's read cache.
	verifyCloseKeyPrefix = "verify-close:"
	// verifyCloseEvidenceMarker identifies the close comment for one set of
	// evidence, so a close that failed after its comment is not repeated.
	verifyCloseEvidenceMarker = "<!-- hive:verify-close evidence="
	// VerificationVerdictComplete / VerificationVerdictPartial are the
	// marker's verdict values.
	VerificationVerdictComplete = "complete"
	VerificationVerdictPartial  = "partial"
	// verifyCloseParkMarker opens the lane note, posted once when the
	// issue enters the lane.
	verifyCloseParkMarker = "<!-- hive:verify-close-park -->"
	// verifyCloseStatusKey is the status-card section of the lane note.
	verifyCloseStatusKey = "verify-close"
)

var (
	verificationMarkerRe = regexp.MustCompile(`<!--\s*hive:verification\s+([^>]*?)\s*-->`)
	verificationAttrRe   = regexp.MustCompile(`([a-z]+)=([^\s]+)`)
	verificationPRRe     = regexp.MustCompile(`^(?:([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)#|#)?(\d+)$`)

	// verifyCloseAwaitsRe matches a verification note saying the outcome
	// still waits on a release that has not shipped or on the reporter
	// retesting. "Nothing more to change in this repository" is not
	// "resolved" while the fix is out of users' hands, so such an issue is
	// parked for a person instead of closed (hivecommons/hive#22568).
	verifyCloseAwaitsRe = regexp.MustCompile(`(?i)\b(?:` +
		`unreleased|` +
		`not\s+(?:yet\s+)?(?:been\s+)?(?:released|shipped)(?:\s+yet)?|` +
		`(?:has|have|is|was)n['’]?t\s+(?:yet\s+)?(?:been\s+)?(?:released|shipped)|` +
		`(?:needs?|requires?|depends\s+on|awaiting|pending|waiting\s+(?:on|for))\s+(?:a\s+|the\s+)?re-?test|` +
		`(?:pending|awaiting|awaits|depends\s+on|waiting\s+(?:on|for)|once|until)\b[^.\n]{0,60}\brelease[sd]?|` +
		`reporters?(?:['’]s)?\s+(?:should|must|can|could|has\s+to|have\s+to|needs?\s+to|to)\s+(?:re-?test|confirm|verify)` +
		`)\b`)
)

// verifyCloseAwaitsReporter returns the phrase in body that says the outcome
// still depends on an unreleased change or a reporter retest, or "".
func verifyCloseAwaitsReporter(body string) string {
	body = verificationMarkerRe.ReplaceAllString(body, "")
	return strings.TrimSpace(verifyCloseAwaitsRe.FindString(body))
}

// VerificationMarker renders the marker an agent ends its verification note
// with. verdict is VerificationVerdictComplete or VerificationVerdictPartial.
func VerificationMarker(verdict string, prs ...int) string {
	parts := make([]string, 0, len(prs))
	for _, n := range prs {
		if n > 0 {
			parts = append(parts, strconv.Itoa(n))
		}
	}
	s := "<!-- hive:verification verdict=" + verdict
	if len(parts) > 0 {
		s += " prs=" + strings.Join(parts, ",")
	}
	return s + " -->"
}

// verification is one parsed marker.
type verification struct {
	Verdict string
	PRs     []ChildRef
}

// parseVerificationMarkers returns every well-formed marker in body, in
// order. A marker with an unknown verdict is ignored; a PR token that is
// not a number (or owner/repo#number) is dropped.
func parseVerificationMarkers(body string) []verification {
	var out []verification
	for _, m := range verificationMarkerRe.FindAllStringSubmatch(body, -1) {
		v := verification{}
		for _, a := range verificationAttrRe.FindAllStringSubmatch(m[1], -1) {
			switch strings.ToLower(a[1]) {
			case "verdict":
				v.Verdict = strings.ToLower(a[2])
			case "prs":
				for _, tok := range strings.Split(a[2], ",") {
					pm := verificationPRRe.FindStringSubmatch(strings.TrimSpace(tok))
					if pm == nil {
						continue
					}
					if n, err := strconv.Atoi(pm[2]); err == nil && n > 0 {
						v.PRs = append(v.PRs, ChildRef{Repo: strings.ToLower(pm[1]), Number: n})
					}
				}
			}
		}
		if v.Verdict == VerificationVerdictComplete || v.Verdict == VerificationVerdictPartial {
			out = append(out, v)
		}
	}
	return out
}

// VerdictClaimVerifiedOpen reports whether the hive's own verification notes
// on repo#number disprove a recorded merged verdict claim: the newest trusted
// note with a recognized verdict says the issue is only partly addressed
// (verdict=partial) and cites exactly the claim's pull request. Only a
// ClaimSourceVerdict claim that is merged, non-closing and anchored by
// FirstObservedAt is ever tested, and only notes the hive's own account
// wrote after that first observation count — verifyCloseTimelineFacts applies
// the same author and marker checks — so a verified-open label alone is not
// proof about a different or newer claim. An unqualified PR reference means
// the issue's repository; an empty claim PRRepo falls back to it. False on
// no match, a mixed or complete verdict, a missing first observation, or an
// unreadable timeline: the recorded claim then stands.
func (c *Client) VerdictClaimVerifiedOpen(ctx context.Context, repo string, number int, claim IssueClaim) bool {
	if c == nil || c.client == nil {
		return false
	}
	if !claim.MergedPR || claim.Closing || claim.Source != ClaimSourceVerdict || claim.PRNumber <= 0 || claim.FirstObservedAt.IsZero() {
		return false
	}
	events, err := c.IssueTimelineSince(ctx, repo, number, claim.FirstObservedAt)
	if err != nil {
		return false
	}
	issueRepo := strings.ToLower(strings.TrimSpace(repo))
	claimRepo := strings.ToLower(strings.TrimSpace(claim.PRRepo))
	if claimRepo == "" {
		claimRepo = issueRepo
	}
	var verdicts []string
	var cited []ChildRef
	disagree := false
	for _, ev := range events {
		if ev.Event != "commented" || !c.IsHiveAuthorLogin(ev.Actor) {
			continue
		}
		if isUnparkAcceptedReply(ev.Body) {
			// The hive accepted an approval or decision and sent the issue
			// back to work, so earlier verdicts no longer stand
			// (hivecommons/hive#21752). A later note counts again.
			verdicts, cited, disagree = nil, nil, false
			continue
		}
		note := parseVerificationMarkers(ev.Body)
		if len(note) == 0 {
			continue
		}
		for _, v := range note {
			// One note carrying both verdicts is ambiguous: fail closed.
			if v.Verdict != note[0].Verdict {
				disagree = true
			}
		}
		verdicts = append(verdicts, note[len(note)-1].Verdict)
		cited = nil
		for _, v := range note {
			cited = append(cited, v.PRs...)
		}
	}
	if disagree || len(verdicts) == 0 || verdicts[len(verdicts)-1] != VerificationVerdictPartial {
		return false
	}
	for _, ref := range cited {
		refRepo := ref.Repo
		if refRepo == "" {
			refRepo = issueRepo
		}
		if ref.Number == claim.PRNumber && strings.EqualFold(refRepo, claimRepo) {
			return true
		}
	}
	return false
}

// verifyCloseAction is what the sweep does with one issue.
type verifyCloseAction int

const (
	verifyCloseSkip verifyCloseAction = iota
	verifyClosePartial
	verifyClosePark
	verifyCloseClose
)

// verifyClosePR is one PR the evidence names.
type verifyClosePR struct {
	Ref ChildRef
	// Cited: the verification marker or the merged claim names it; it
	// must be merged. A PR only linked from the timeline must not be open.
	Cited  bool
	Merged bool
	Open   bool
	// MergeCommitSHA is the cited PR's merge commit, read only for a cited
	// PR outside the issue's own repository so the synced-copy close can
	// confirm that commit is in the .hive-sync sha (hivecommons/crux#175).
	MergeCommitSHA string
}

func (p verifyClosePR) state() string {
	switch {
	case p.Merged:
		return "merged"
	case p.Open:
		return "open"
	}
	return "closed unmerged"
}

// verifyCloseFacts is everything the decision reads, gathered first so the
// rules are one pure function.
type verifyCloseFacts struct {
	// Hard exemptions: never closed, never parked.
	Held          bool
	Tracking      string
	Umbrella      bool
	OpenChildren  bool
	ReopenedBy    string
	LaneRemovedBy string
	NoVerdict     bool
	LatestVerdict string
	// VerdictsDisagree: one note carries both verdicts (ambiguous).
	VerdictsDisagree bool
	// PRs are the cited and linked PRs, sorted.
	PRs []verifyClosePR
	// TooManyPRs: more than verifyCloseMaxPRs; nothing was read.
	TooManyPRs bool
	// ReporterGate is the reporter-confirmation close gate's reason ("" =
	// not gated): a person confirms such a close.
	ReporterGate string
	// AwaitsReporter is the phrase in the latest verification note saying
	// the fix waits on a release or a reporter retest ("" = none). Such an issue is parked, never
	// closed (hivecommons/hive#22568).
	AwaitsReporter string
	// CrossRepo is set when the issue lives in a published copy of a
	// source-of-truth tree (its default branch carries .hive-sync). The
	// close then needs the change confirmed on that default branch, with the
	// source repository and synced sha named in the evidence
	// (hivecommons/crux#175).
	CrossRepo *CrossRepoCloseFacts
}

// decideVerifyClose applies the guards. The reason names the guard that
// parked or skipped the issue.
func decideVerifyClose(f verifyCloseFacts) (verifyCloseAction, string) {
	switch {
	case f.Held:
		return verifyCloseSkip, "held"
	case f.Tracking != "":
		return verifyCloseSkip, "tracking issue (" + f.Tracking + ")"
	case f.Umbrella:
		return verifyCloseSkip, "umbrella or tracker; the tracker auto-close owns it"
	case f.OpenChildren:
		return verifyCloseSkip, "a sub-issue is still open"
	case f.ReopenedBy != "":
		return verifyCloseSkip, "reopened by " + f.ReopenedBy
	case f.LaneRemovedBy != "":
		return verifyCloseSkip, VerifyCloseLabel + " removed by " + f.LaneRemovedBy
	case f.NoVerdict:
		return verifyCloseSkip, "no verification marker"
	}
	if f.VerdictsDisagree {
		return verifyClosePark, "one verification note carries both a complete and a partial verdict"
	}
	if f.LatestVerdict == VerificationVerdictPartial {
		return verifyClosePartial, "verified partial: remainder still open"
	}
	if f.TooManyPRs {
		return verifyClosePark, fmt.Sprintf("more than %d PRs to check", verifyCloseMaxPRs)
	}
	cited := 0
	for _, p := range f.PRs {
		switch {
		case p.Cited && !p.Merged:
			return verifyClosePark, "PR " + p.Ref.String() + " is " + p.state()
		case !p.Cited && p.Open:
			return verifyClosePark, "linked PR " + p.Ref.String() + " is still open"
		}
		if p.Cited {
			cited++
		}
	}
	if cited == 0 {
		return verifyClosePark, "the verification cites no merged PR"
	}
	if f.CrossRepo != nil {
		// A synced-copy issue needs the same four conditions, but the
		// default-branch check becomes explicit: the .hive-sync metadata at
		// the target default branch must name the source repository and a
		// synced sha, or the fix has not reached this repository yet
		// (hivecommons/crux#175).
		cr := *f.CrossRepo
		cr.VerifyingPRMerged = verifyCloseCitedAllMerged(f.PRs)
		cr.OpenPRReferences = verifyCloseOpenLinked(f.PRs)
		if ok, why := DecideCrossRepoClose(cr); !ok {
			return verifyClosePark, why
		}
	}
	if f.ReporterGate != "" {
		return verifyClosePark, "the reporter confirms this close"
	}
	if f.AwaitsReporter != "" {
		return verifyClosePark, "the verification says the fix still waits on a release or a reporter retest (" + strconv.Quote(f.AwaitsReporter) + ")"
	}
	return verifyCloseClose, "verified complete; every cited PR merged, no open linked PR"
}

// verifyCloseCitedAllMerged reports whether every PR the verification cites
// is merged.
func verifyCloseCitedAllMerged(prs []verifyClosePR) bool {
	for _, p := range prs {
		if p.Cited && !p.Merged {
			return false
		}
	}
	return true
}

// verifyCloseOpenLinked counts linked (not cited) PRs still open.
func verifyCloseOpenLinked(prs []verifyClosePR) int {
	n := 0
	for _, p := range prs {
		if !p.Cited && p.Open {
			n++
		}
	}
	return n
}

// verifyCloseCandidate is the cheap pre-filter: only an issue a merged PR
// partly addressed, one already in the lane, or one a partial verification
// marked hive/verified-open is ever read. The verified-open case is what lets
// a synced-copy issue be re-read after the scanner later confirms the source
// fix reached the copy's default branch (hivecommons/crux#175).
func verifyCloseCandidate(in IssueStageInput) bool {
	if in.Held || HasHoldLabel(in.Labels) || in.TrackerSignal || in.SpekUmbrella {
		return false
	}
	if in.Children != nil && in.Children.Total > 0 && !in.Children.AllClosed() {
		return false
	}
	return issueHasLabel(in.Labels, PartiallyAddressedLabel) ||
		issueHasLabel(in.Labels, VerifyCloseLabel) ||
		issueHasLabel(in.Labels, VerifiedOpenLabel)
}

// verifyCloseTimelineFacts reads the verdict, the reopen / lane-removal
// guards and the linked PRs from the issue timeline (oldest first).
func (c *Client) verifyCloseTimelineFacts(events []IssueEvent, repoFull string, f *verifyCloseFacts) (linked []ChildRef) {
	var verdicts []string
	seen := map[ChildRef]bool{}
	for _, ev := range events {
		switch {
		case ev.Event == "commented" && c.IsHiveAuthorLogin(ev.Actor) && isUnparkAcceptedReply(ev.Body):
			// The hive accepted an approval or decision and sent the issue
			// back to work, so earlier verdicts no longer stand
			// (hivecommons/hive#21752). A later note counts again. A person's
			// comment alone never does this: only the sweep checks permission.
			verdicts, f.PRs, f.VerdictsDisagree, f.AwaitsReporter = nil, nil, false, ""
			seen = map[ChildRef]bool{}
		case ev.Event == "commented" && ev.Body != "" && c.IsHiveAuthorLogin(ev.Actor):
			noteVerdicts := parseVerificationMarkers(ev.Body)
			if len(noteVerdicts) > 0 {
				// The latest verdict note decides: one that says the fix waits
				// on a release or a reporter retest parks the close, and a later
				// note that does not say so lifts that.
				f.AwaitsReporter = verifyCloseAwaitsReporter(ev.Body)
			}
			for _, v := range noteVerdicts {
				// One note carrying both verdicts is ambiguous: fail closed.
				if v.Verdict != noteVerdicts[0].Verdict {
					f.VerdictsDisagree = true
				}
				verdicts = append(verdicts, v.Verdict)
				for _, ref := range v.PRs {
					if strings.EqualFold(ref.Repo, repoFull) {
						ref.Repo = ""
					}
					if !seen[ref] {
						seen[ref] = true
						f.PRs = append(f.PRs, verifyClosePR{Ref: ref, Cited: true})
					}
				}
			}
		case ev.Event == "reopened" && !ev.ActorIsBot && ev.Actor != "":
			f.ReopenedBy = ev.Actor
		case ev.Event == "unlabeled" && strings.EqualFold(ev.Label, VerifyCloseLabel) && !ev.ActorIsBot && ev.Actor != "":
			f.LaneRemovedBy = ev.Actor
		case ev.Event == "cross-referenced" && ev.SourcePR > 0 && (ev.SourceRepo == "" || strings.EqualFold(ev.SourceRepo, repoFull)):
			linked = append(linked, ChildRef{Number: ev.SourcePR})
		}
	}
	if len(verdicts) == 0 {
		f.NoVerdict = true
		return linked
	}
	// The latest settled note is authoritative: a later complete supersedes
	// an earlier partial (the remainder shipped) and a later partial
	// supersedes an earlier complete. Notes are read at their current
	// (possibly edited) body, in timeline order. Conflict inside one note is
	// flagged above and still parks.
	f.LatestVerdict = verdicts[len(verdicts)-1]
	return linked
}

// isUnparkAcceptedReply reports whether a comment body is the hive's reply
// accepting a maintainer's approval or decision: the sweep's "Un-parked by",
// the label-driven "Approved by", and the "Direction recorded from" reply to
// a decision on an issue whose park the hive lifted (#23115). The caller
// checks that the hive wrote it. Help, hint, refusal and `/fixed` replies do
// not match.
func isUnparkAcceptedReply(body string) bool {
	if !strings.HasPrefix(body, unparkReplyMarkerPrefix) {
		return false
	}
	_, reply, ok := strings.Cut(body, "\n")
	reply = strings.TrimPrefix(reply, unparkAcceptedMarker+"\n")
	return ok && (strings.HasPrefix(reply, strings.TrimSuffix(unparkAcceptedReplyLead, "@")) ||
		strings.HasPrefix(reply, unparkLabelDrivenAcceptedReplyLead) ||
		strings.HasPrefix(reply, strings.TrimSuffix(unparkLiftedDecisionReplyLead, "@")))
}

// verifyCloseEvidenceHash fingerprints the decision and the PR states so
// two reads can be compared.
func verifyCloseEvidenceHash(action verifyCloseAction, reason string, prs []verifyClosePR) string {
	items := make([]trackerItem, 0, len(prs)+1)
	items = append(items, trackerItem{Text: strconv.Itoa(int(action)) + " " + reason, State: "decision"})
	for _, p := range prs {
		items = append(items, trackerItem{Ref: p.Ref, PR: true, State: p.state() + " cited=" + strconv.FormatBool(p.Cited)})
	}
	return trackerEvidenceHash(items)
}

// verifyCloseComment is the evidence comment left before the close. cross is
// set for a synced copy and names the source repository and default-branch
// evidence, so a reader can check the close without re-deriving the sync.
func verifyCloseComment(prs []verifyClosePR, hash string, cross *CrossRepoCloseFacts) string {
	var b strings.Builder
	b.WriteString(parentAutoCloseMarker + "\n" + verifyCloseEvidenceMarker + hash + " -->\n")
	b.WriteString("The scanner verified this issue complete with nothing left, and the merged work it cites is in:\n\n")
	for _, p := range prs {
		if p.Cited {
			b.WriteString("- PR " + p.Ref.String() + ": merged\n")
		}
	}
	if cross != nil {
		b.WriteString("\nDefault-branch evidence: " + cross.Evidence() +
			". The verifying PR merged in the source-of-truth repository and the synced copy carries the change.\n")
	}
	b.WriteString("\nNo linked PR is still open, so the hive is closing it as completed. Reopen it if something is still missing; a reopen by a person is never overridden.")
	return b.String()
}

// verifyCloseParkNote is the status-card note on a parked issue.
func verifyCloseParkNote(reason string) string {
	return "**Verify and close:** the scanner verified this issue complete, but the hive did not close it on its own: " + reason +
		". Close it from the dashboard row (one click), or remove `" + VerifyCloseLabel + "` if work remains."
}

// verifyCloseReadDeferred reports whether a verify-close read failed only
// for want of time or GitHub API budget: the caller's context ran out, the
// pacing transport shed the request, it was refused below the GitHub API
// critical reserve, or GitHub answered with a rate limit. Below the critical
// floor every candidate's read fails the same way, so a warning per issue
// fed the repeated-error self-reporter 18 times in ten minutes
// (hivecommons/hive#26290) — the same stand-down the legacy decision-label
// retirement already logs at Debug (hivecommons/hive#24079).
func verifyCloseReadDeferred(err error) bool {
	switch {
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled):
		return true
	case errors.Is(err, ErrPacingShed) || strings.Contains(err.Error(), pacingErrPrefix) || isRateLimitErr(err):
		return true
	}
	return false
}

// logVerifyCloseRead reports one failed verify-close read. A pacing or
// deadline deferral is Debug: the hive is already short of budget and the
// sweep retries next cycle with nothing lost. Anything else is a Warn, since
// the sweep then leaves the issue open until a person looks at it.
func logVerifyCloseRead(logger *slog.Logger, what, repo string, number int, err error) {
	if logger == nil {
		return
	}
	if verifyCloseReadDeferred(err) {
		logger.Debug("issue stage labels: verify-close "+what+" read deferred by api pacing, retrying next cycle", "repo", repo, "issue", number, "error", err)
		return
	}
	logger.Warn("issue stage labels: verify-close "+what+" unreadable, not closing", "repo", repo, "issue", number, "error", err)
}

// closeVerifiedComplete runs the verified-close sweep for one issue. It
// reports whether the issue was closed. Two reads verifyCloseSettleInterval
// apart must see the same evidence before it writes anything.
func (c *Client) closeVerifiedComplete(ctx context.Context, in IssueStageInput, store *stagelabels.Store, key string, now time.Time, logger *slog.Logger) bool {
	if !verifyCloseCandidate(in) {
		return false
	}
	settleKey := verifyCloseKeyPrefix + key
	if !trackerReadDue(settleKey, now) {
		return false
	}
	owner, name := c.splitRepo(in.Repo)
	repoFull := strings.ToLower(owner + "/" + name)
	issue, _, err := c.client.Issues.Get(ctx, owner, name, in.Number)
	if err != nil || !strings.EqualFold(issue.GetState(), "open") || issue.IsPullRequest() {
		if err != nil {
			logVerifyCloseRead(logger, "issue", in.Repo, in.Number, err)
		}
		trackerSettled(settleKey, now, "", false, false)
		return false
	}
	labels := issueLabelNames(issue.Labels)
	f := verifyCloseFacts{Held: HasHoldLabel(labels), ReporterGate: c.reporterConfirmationCloseGateReason(issue)}
	if why, tracking := isTrackingIssue(issue); tracking {
		f.Tracking = why
	}
	_, f.Umbrella = gfi.UmbrellaPolicy{}.UmbrellaReason(issue.GetTitle(), labels, issue.GetBody(), 0)
	f.OpenChildren = in.Children != nil && in.Children.Total > 0 && !in.Children.AllClosed()
	if f.Held || f.Tracking != "" || f.Umbrella || f.OpenChildren {
		// Exempt whatever else it says: no further reads.
		trackerSettled(settleKey, now, "", false, false)
		return false
	}
	events, err := c.IssueTimelineSince(ctx, owner+"/"+name, in.Number, time.Time{})
	if err != nil {
		logVerifyCloseRead(logger, "timeline", in.Repo, in.Number, err)
		trackerSettled(settleKey, now, "", false, false)
		return false
	}
	linked := c.verifyCloseTimelineFacts(events, repoFull, &f)
	if in.Claim != nil && in.Claim.MergedPR && in.Claim.PRNumber > 0 {
		ref := ChildRef{Repo: strings.ToLower(in.Claim.PRRepo), Number: in.Claim.PRNumber}
		if strings.EqualFold(ref.Repo, repoFull) {
			ref.Repo = ""
		}
		f.PRs = appendVerifyClosePR(f.PRs, verifyClosePR{Ref: ref, Cited: true})
	}
	if !f.NoVerdict && f.LatestVerdict == VerificationVerdictComplete {
		for _, ref := range linked {
			f.PRs = appendVerifyClosePR(f.PRs, verifyClosePR{Ref: ref})
		}
		if len(f.PRs) > verifyCloseMaxPRs {
			f.TooManyPRs = true
		} else {
			srcRepo, err := c.readVerifyClosePRs(ctx, owner, name, f.PRs)
			if err != nil {
				logVerifyCloseRead(logger, "PR", in.Repo, in.Number, err)
				trackerSettled(settleKey, now, "", false, false)
				return false
			}
			// A cited PR in another repository, or a bare number that
			// resolved nowhere here, means the fix landed in a source-of-truth
			// tree and reached this published copy by sync. The close then
			// needs the .hive-sync evidence on the copy's default branch, and
			// the cited merge commit must be inside the synced sha
			// (hivecommons/crux#175). A repo with no .hive-sync keeps the
			// ordinary same-repo path (crossRepoCloseFacts returns nil).
			crossRepo := verifyCloseCrossRepoCited(f.PRs, repoFull)
			if srcRepo != "" || crossRepo != "" {
				if srcRepo == "" {
					srcRepo = crossRepo
				}
				f.CrossRepo = c.crossRepoCloseFacts(ctx, owner, name, repoFull, srcRepo, f.PRs)
			}
		}
	}
	sort.SliceStable(f.PRs, func(i, j int) bool {
		a, b := f.PRs[i].Ref, f.PRs[j].Ref
		if a.Repo != b.Repo {
			return a.Repo < b.Repo
		}
		return a.Number < b.Number
	})
	action, reason := decideVerifyClose(f)
	hash := verifyCloseEvidenceHash(action, reason, f.PRs)
	if action == verifyCloseSkip || !trackerSettled(settleKey, now, hash, true, false) {
		if action == verifyCloseSkip {
			trackerSettled(settleKey, now, "", false, false)
		}
		return false
	}
	switch action {
	case verifyClosePartial:
		if !issueHasLabel(labels, VerifiedOpenLabel) {
			if err := c.AddLabels(ctx, in.Repo, in.Number, []string{VerifiedOpenLabel}); err != nil && logger != nil {
				logger.Warn("issue stage labels: labelling verified-open failed", "repo", in.Repo, "issue", in.Number, "error", err)
			}
		}
		c.liftSupersededVerifyClosePark(ctx, in, labels, logger)
		return false
	case verifyClosePark:
		c.parkVerifiedForClose(ctx, in, labels, reason, logger)
		return false
	}
	return c.closeVerified(ctx, in, labels, f.PRs, hash, f.CrossRepo, store, key, logger)
}

func appendVerifyClosePR(prs []verifyClosePR, p verifyClosePR) []verifyClosePR {
	for i := range prs {
		if prs[i].Ref == p.Ref {
			prs[i].Cited = prs[i].Cited || p.Cited
			return prs
		}
	}
	return append(prs, p)
}

// verifyCloseSyncMetadata reads .hive-sync at the repo's default branch. A
// repository without the file is not a published copy, and the caller keeps
// the ordinary same-repo close path.
//
// The state distinguishes a confirmed 404 (no .hive-sync: not a copy) from a
// read error (rate limit, 5xx, 403): treating an error as "not a copy" would
// let a synced-copy close skip the sync gate and close unconfirmed, so errors
// fail closed (hivecommons/crux#175, review finding).
func (c *Client) verifyCloseSyncMetadata(ctx context.Context, owner, name string) (sourceRepo, hiveSHA, branch string, state syncMetadataState) {
	if c == nil || c.client == nil {
		return "", "", "", syncUnconfirmed
	}
	branch, err := c.DefaultBranch(ctx, owner, name)
	if err != nil || branch == "" {
		if githubStatusError(err, http.StatusNotFound) {
			return "", "", "", syncAbsent
		}
		return "", "", "", syncUnconfirmed
	}
	content, err := c.GetFileContentRef(ctx, owner, name, ".hive-sync", branch)
	if err != nil {
		if githubStatusError(err, http.StatusNotFound) {
			return "", "", branch, syncAbsent
		}
		return "", "", branch, syncUnconfirmed
	}
	src, sha := ParseHiveSyncMetadata(content)
	return src, sha, branch, syncPresent
}

// syncMetadataState is how a .hive-sync read ended.
type syncMetadataState int

const (
	// syncAbsent: the repo has no .hive-sync (confirmed 404); it is not a
	// published copy and keeps the ordinary close path.
	syncAbsent syncMetadataState = iota
	// syncPresent: .hive-sync was read.
	syncPresent
	// syncUnconfirmed: the read failed for a non-404 reason; fail closed.
	syncUnconfirmed
)

// readVerifyClosePRs fills Merged / Open for each PR from the issues API
// (pull_request.merged_at). A bare cited number that does not exist in the
// issue's own repository is retried against the source-of-truth repository
// named in this copy's .hive-sync, and the resolved repository is returned so
// the caller can require the sync evidence (hivecommons/crux#175). Any other
// unreadable PR is an error: no write that cycle.
func (c *Client) readVerifyClosePRs(ctx context.Context, owner, name string, prs []verifyClosePR) (sourceRepo string, err error) {
	issueRepo := strings.ToLower(owner + "/" + name)
	for i := range prs {
		_, issue, readErr := c.readTrackerItem(ctx, owner, name, prs[i].Ref)
		if readErr != nil {
			if prs[i].Ref.Repo != "" || !githubStatusError(readErr, http.StatusNotFound) || !prs[i].Cited {
				return "", readErr
			}
			// The bare number is not in this repository. If this is a
			// published copy, it names the source repository. A read error
			// (not a confirmed 404) is not a licence to resolve elsewhere:
			// fail closed.
			src, _, _, state := c.verifyCloseSyncMetadata(ctx, owner, name)
			if state != syncPresent || src == "" {
				return "", readErr
			}
			prs[i].Ref.Repo = src
			_, issue, readErr = c.readTrackerItem(ctx, owner, name, prs[i].Ref)
			if readErr != nil {
				return "", readErr
			}
			sourceRepo = src
		}
		prs[i].Open = strings.EqualFold(issue.GetState(), "open")
		prs[i].Merged = issue.IsPullRequest() && !issue.GetPullRequestLinks().GetMergedAt().IsZero()
		// A cited cross-repo merge needs its merge commit so the synced-copy
		// close can prove the sync contains it. A failed read leaves it empty,
		// which fails that check closed.
		if prs[i].Cited && prs[i].Merged && prs[i].Ref.Repo != "" && !strings.EqualFold(prs[i].Ref.Repo, issueRepo) {
			prOwner, prName := c.splitRepo(prs[i].Ref.Repo)
			if pr, _, gErr := c.client.PullRequests.Get(ctx, prOwner, prName, prs[i].Ref.Number); gErr == nil {
				prs[i].MergeCommitSHA = pr.GetMergeCommitSHA()
			}
		}
	}
	return sourceRepo, nil
}

// verifyCloseCrossRepoCited returns the first repository a cited PR names
// outside the issue's own, the explicit form of a synced-copy fix. It is ""
// when every cited PR is local.
func verifyCloseCrossRepoCited(prs []verifyClosePR, repoFull string) string {
	for _, p := range prs {
		if p.Cited && p.Ref.Repo != "" && !strings.EqualFold(p.Ref.Repo, repoFull) {
			return p.Ref.Repo
		}
	}
	return ""
}

// crossRepoCloseFacts renders the synced-copy evidence for the close summary.
// It reads .hive-sync at the target default branch and confirms every cited
// cross-repo merge commit is inside the synced sha. A repository with no
// .hive-sync keeps the ordinary same-repo path (nil). An unreadable file, a
// missing sha, or a merge that the sync predates leaves
// PresentOnDefaultBranch false, which parks the close rather than closing on
// an unconfirmed change (hivecommons/crux#175).
func (c *Client) crossRepoCloseFacts(ctx context.Context, owner, name, issueRepo, sourceRepo string, prs []verifyClosePR) *CrossRepoCloseFacts {
	srcRepo, syncSHA, branch, state := c.verifyCloseSyncMetadata(ctx, owner, name)
	if state == syncAbsent {
		// Confirmed: the repo is not a published copy. Keep the ordinary
		// same-repo close path.
		return nil
	}
	if srcRepo == "" {
		srcRepo = sourceRepo
	}
	facts := &CrossRepoCloseFacts{
		SourceOfTruthRepo:   srcRepo,
		TargetDefaultBranch: branch,
		SyncSHA:             syncSHA,
	}
	if state == syncPresent && syncSHA != "" {
		// Only a successful read that contains every cited merge may confirm
		// the change; an unconfirmed read parks the close.
		facts.PresentOnDefaultBranch = c.citedMergesInSync(ctx, srcRepo, syncSHA, issueRepo, prs)
	}
	return facts
}

// citedMergesInSync reports whether every cited PR outside the issue's own
// repository is merged into syncSHA in the source repository. A cited
// cross-repo PR whose merge commit is unknown or whose sync predates the
// merge fails closed: the sweep must never claim the copy carries a change
// the sync has not picked up yet (hivecommons/crux#175).
func (c *Client) citedMergesInSync(ctx context.Context, sourceRepo, syncSHA, issueRepo string, prs []verifyClosePR) bool {
	checked := 0
	for _, p := range prs {
		if !p.Cited || p.Ref.Repo == "" || strings.EqualFold(p.Ref.Repo, issueRepo) {
			continue
		}
		if !strings.EqualFold(p.Ref.Repo, sourceRepo) || p.MergeCommitSHA == "" {
			return false
		}
		onSync, err := c.CommitOnBranch(ctx, p.Ref.Repo, syncSHA, p.MergeCommitSHA)
		if err != nil || !onSync {
			return false
		}
		checked++
	}
	return checked > 0
}

// liftSupersededVerifyClosePark takes the issue out of the verify-close lane
// when a later settled partial verdict supersedes the complete one that
// parked it, so the remainder can be picked up. Only a park this sweep made
// (the label plus its own lane note) is lifted: a label without the note, a
// hold, or any other park stays as it is. The removal goes through the stage
// labeler (RemoveLabelsFresh), so it consults the write-back gate and is
// journaled against a fresh read: a later re-park can be lifted again.
func (c *Client) liftSupersededVerifyClosePark(ctx context.Context, in IssueStageInput, labels []string, logger *slog.Logger) {
	if !issueHasLabel(labels, VerifyCloseLabel) {
		return
	}
	ours, err := c.IssueCommentsContain(ctx, in.Repo, in.Number, verifyCloseParkMarker)
	if err != nil || !ours {
		return
	}
	if err := c.RemoveLabelsFresh(ctx, in.Repo, in.Number, VerifyCloseLabel); err != nil && logger != nil { // writeback:gated: the stage labeler it writes through consults the gate
		logger.Warn("issue stage labels: lifting superseded verify-close park failed", "repo", in.Repo, "issue", in.Number, "error", err)
	}
}

// parkVerifiedForClose puts the issue in the verify-close lane: the label
// (a 045 park, out of the actionable set) and one status note saying why
// the hive did not close it.
func (c *Client) parkVerifiedForClose(ctx context.Context, in IssueStageInput, labels []string, reason string, logger *slog.Logger) {
	if issueHasLabel(labels, VerifyCloseLabel) {
		// Already in the lane: the note was posted when it entered.
		return
	}
	if err := c.AddLabels(ctx, in.Repo, in.Number, []string{VerifyCloseLabel}); err != nil {
		if logger != nil {
			logger.Warn("issue stage labels: adding verify-close label failed", "repo", in.Repo, "issue", in.Number, "error", err)
		}
		return
	}
	note := verifyCloseParkMarker + "\n" + verifyCloseParkNote(reason)
	if _, err := c.PostInformationalIssueNote(ctx, in.Repo, in.Number, verifyCloseStatusKey, note, func(ctx context.Context) error {
		return c.CreateIssueCommentBudgeted(ctx, in.Repo, in.Number, note)
	}); err != nil && logger != nil {
		logger.Warn("issue stage labels: verify-close note failed", "repo", in.Repo, "issue", in.Number, "error", err)
	}
	if logger != nil {
		logger.Info("issue stage labels: verified complete, parked for a person to close", "repo", in.Repo, "issue", in.Number, "reason", reason)
	}
}

// closeVerified posts the evidence comment (once per evidence) and closes
// the issue as completed. A failed or refused comment means no close.
func (c *Client) closeVerified(ctx context.Context, in IssueStageInput, labels []string, prs []verifyClosePR, hash string, cross *CrossRepoCloseFacts, store *stagelabels.Store, key string, logger *slog.Logger) bool {
	owner, name := c.splitRepo(in.Repo)
	needle := verifyCloseEvidenceMarker + hash + " -->"
	posted, err := c.IssueCommentsContain(ctx, in.Repo, in.Number, needle)
	if err != nil {
		if logger != nil {
			logger.Warn("issue stage labels: verify-close comments unreadable, not closing", "repo", in.Repo, "issue", in.Number, "error", err)
		}
		return false
	}
	if !posted {
		if err := c.CreateIssueCommentBudgeted(ctx, in.Repo, in.Number, verifyCloseComment(prs, hash, cross)); err != nil {
			if logger != nil {
				logger.Warn("issue stage labels: verify-close evidence comment failed, not closing", "repo", in.Repo, "issue", in.Number, "error", err)
			}
			return false
		}
	}
	if _, err := stagelabels.Enforce(ctx, c.StageLabeler(), stagelabels.IssueItem, owner, name, in.Number, labels, stagelabels.Desired{}); err != nil && logger != nil {
		logger.Warn("issue stage labels: clearing stage labels before verified close failed", "repo", in.Repo, "issue", in.Number, "error", err)
	}
	if err := c.CloseIssue(ctx, in.Repo, in.Number, IssueCloseOptions{StateReason: IssueStateReasonCompleted}); err != nil {
		if logger != nil {
			logger.Warn("issue stage labels: verified close failed", "repo", in.Repo, "issue", in.Number, "error", err)
		}
		return false
	}
	for _, label := range StaleVerifiedCloseLabels(labels) {
		if err := c.RemoveLabel(ctx, in.Repo, in.Number, label); err != nil && logger != nil {
			logger.Warn("issue stage labels: stripping stale label after verified close failed", "repo", in.Repo, "issue", in.Number, "label", label, "error", err)
		}
	}
	if store != nil {
		store.Forget(key)
	}
	if logger != nil {
		logger.Info("issue stage labels: issue closed, scanner verified it complete", "repo", in.Repo, "issue", in.Number, "evidence", hash, "prs", len(prs))
	}
	return true
}
