package github

import (
	"context"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/evidence"
)

// Report-only checked-ruling audit (hivecommons/hive#26175, the third
// candidate from the hive-lite fork tracker).
//
// The fork's evidence audit (tuna-os/hive-lite#212) found decider rulings
// resting on facts that were not there: an issue closed for a sweep that was
// switched off, a merge ruled on "CI is green" while a required check failed.
// Its remedy is to verify every cited fact before acting on a ruling. Hive's
// merge gate is already model-independent, so what comes back upstream is the
// audit half only, on the rulings Hive itself records — reviewer verdicts —
// and reported only: each finding a verdict cites is checked against the PR
// diff the verdict was recorded for, through the same anchors an inline
// review comment must sit on (review_inline_comments.go), and the result is
// folded into the head's evidence bundle as ruling_audit.
//
// Nothing here refuses a verdict, reroutes a finding or gates a merge. A
// failing citation is evidence for the operator reading the bundle, in the
// fork audit's own spirit: the dangerous number is what a ruling claimed
// that the checked evidence does not show.

// rulingAuditReasonLineNotInChange is the failure reason of a finding whose
// file is in the change but whose cited line is not one an inline comment
// could sit on at that head.
const rulingAuditReasonLineNotInChange = "line_not_in_change"

// verdictCitationAudit is one verdict's citation check, parallel to the
// verdicts of a reviewEvidenceUpdate: it is folded into the bundle's
// RulingAudit only for verdicts that were newly appended, so a re-relayed
// verdict neither double-counts nor churns the hash.
type verdictCitationAudit struct {
	// skipped: the PR's current head is not the head the verdict was
	// recorded against, so the diff that could be read is not the one the
	// ruling cites. Counted, never guessed.
	skipped bool
	// filesComplete: the changed-file list behind the classification was
	// read in full, so a path missing from it is outside the change rather
	// than unknown.
	filesComplete bool
	// findingsChecked counts citations that verified: a file in the change
	// (a file-level citation), or a file in the change whose cited line an
	// inline comment could sit on.
	findingsChecked int
	// findingsUncited counts findings with no file:line to check: the
	// PR-level "(pr)" path or an empty one.
	findingsUncited int
	// findingsOutsideChange counts citations of a file the PR does not
	// change. Not a failure: a finding may legitimately cite an unchanged
	// file, and only the repo tree could tell it from a wrong path.
	findingsOutsideChange int
	// findingsNoPatch counts citations of a changed file whose patch could
	// not be read (binary or too large), so no line can be checked.
	findingsNoPatch int
	// findingsUnchecked counts citations the partial file list could
	// neither confirm nor place outside the change.
	findingsUnchecked int
	failures          []evidence.RulingAuditFailure
}

// auditVerdictCitations classifies each finding one verdict cites against
// the PR's diff anchors. Pure: the anchors and their completeness are the
// caller's, so the classification is testable without the forge.
func auditVerdictCitations(anchors diffAnchors, complete bool, v evidence.Verdict) verdictCitationAudit {
	var a verdictCitationAudit
	// The completeness of the anchors is part of the classification's own
	// evidence: record it here so a struct built by the pure function says
	// what it was classified against, not just what it counted.
	a.filesComplete = complete
	for _, f := range v.Findings {
		path := strings.TrimSpace(f.Path)
		if path == "" || path == reviewEvidenceGeneralPath {
			a.findingsUncited++
			continue
		}
		sides, inChange := anchors[path]
		if !inChange {
			if complete {
				a.findingsOutsideChange++
			} else {
				a.findingsUnchecked++
			}
			continue
		}
		if f.Line <= 0 {
			// A file-level citation: the file is in the change, which is
			// all this citation claims.
			a.findingsChecked++
			continue
		}
		if len(sides[reviewSideRight]) == 0 && len(sides[reviewSideLeft]) == 0 {
			a.findingsNoPatch++
			continue
		}
		if _, ok := sides[reviewSideRight][f.Line]; ok {
			a.findingsChecked++
			continue
		}
		if _, ok := sides[reviewSideLeft][f.Line]; ok {
			a.findingsChecked++
			continue
		}
		a.failures = append(a.failures, evidence.RulingAuditFailure{
			Perspective: v.Perspective,
			Path:        path,
			Line:        f.Line,
			Reason:      rulingAuditReasonLineNotInChange,
		})
	}
	return a
}

// foldRulingAudit merges one newly recorded verdict's citation check into
// the bundle's RulingAudit, creating the block on first use. Counts are
// cumulative and failures deduplicated, so an identical relay pass folds
// nothing (its verdicts are not new) and the hash does not churn.
func foldRulingAudit(b *evidence.Bundle, a verdictCitationAudit, now time.Time) {
	if b.RulingAudit == nil {
		b.RulingAudit = &evidence.RulingAudit{FilesComplete: true}
	}
	r := b.RulingAudit
	r.AuditedAt = now
	if a.skipped {
		r.VerdictsSkipped++
		return
	}
	r.VerdictsAudited++
	r.FindingsChecked += a.findingsChecked
	r.FindingsUncited += a.findingsUncited
	r.FindingsOutsideChange += a.findingsOutsideChange
	r.FindingsNoPatch += a.findingsNoPatch
	r.FindingsUnchecked += a.findingsUnchecked
	r.FilesComplete = r.FilesComplete && a.filesComplete
	for _, f := range a.failures {
		if !containsRulingAuditFailure(r.Failures, f) {
			r.Failures = append(r.Failures, f)
		}
	}
}

func containsRulingAuditFailure(have []evidence.RulingAuditFailure, f evidence.RulingAuditFailure) bool {
	for _, h := range have {
		if h.Perspective == f.Perspective && h.Path == f.Path && h.Line == f.Line && h.Reason == f.Reason {
			return true
		}
	}
	return false
}

// auditRulingCitations fills each update's audit slice, parallel to its
// verdicts, when the evidence settings admit the audit. The anchors are
// fetched at most once per relay pass, before any bundle lock is taken, and
// only when a verdict on the PR's current head actually cites a file: a
// pass whose findings are all PR-level needs no forge read. A verdict whose
// head the PR has already left is marked skipped rather than checked against
// a diff it was not recorded against.
func (c *Client) auditRulingCitations(ctx context.Context, owner, name string, number int, updates map[string]*reviewEvidenceUpdate, heads []string, fetchPR func() *gh.PullRequest) {
	pr := fetchPR()
	if pr == nil {
		// The PR could not be read, so its current head is unknown and no
		// diff can be trusted to be the one a ruling cites. Nothing is
		// recorded: the audit did not run.
		return
	}
	current := strings.TrimSpace(pr.GetHead().GetSHA())

	var (
		anchors  diffAnchors
		fetched  bool
		complete bool
	)
	fetchAnchors := func() (diffAnchors, bool) {
		if !fetched {
			fetched = true
			anchors, complete = c.fetchDiffAnchors(ctx, owner, name, number, "hive:review_evidence_ruling_audit")
		}
		return anchors, complete
	}
	for _, head := range heads {
		u := updates[head]
		if u == nil || len(u.verdicts) == 0 {
			continue
		}
		u.audit = make([]verdictCitationAudit, len(u.verdicts))
		if head != current {
			for i := range u.audit {
				u.audit[i].skipped = true
			}
			continue
		}
		needsFiles := false
		for _, v := range u.verdicts {
			for _, f := range v.Findings {
				if p := strings.TrimSpace(f.Path); p != "" && p != reviewEvidenceGeneralPath {
					needsFiles = true
				}
			}
		}
		checked, filesComplete := diffAnchors{}, true
		if needsFiles {
			checked, filesComplete = fetchAnchors()
		}
		for i, v := range u.verdicts {
			u.audit[i] = auditVerdictCitations(checked, filesComplete, v)
		}
	}
}
