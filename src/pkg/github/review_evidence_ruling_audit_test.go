package github

// Tests for the report-only checked-ruling audit
// (review_evidence_ruling_audit.go, hivecommons/hive#26175): the pure
// citation classification, the fold into the bundle, and the relay-pass
// wiring — head moved, audit off, incomplete file list, idempotent re-runs.

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/evidence"
	"github.com/hivecommons/hive/pkg/outputschema"
	"github.com/hivecommons/hive/pkg/review"
)

// auditPatchA changes a.go: new-side lines 1..5, old-side 1..4.
const auditPatchA = "@@ -1,4 +1,5 @@\n ctx1\n-removed\n+added1\n+added2\n ctx2\n ctx3"

// auditPatchDel only deletes from del.go: old-side lines 3 and 4, no
// new-side line, so a citation of line 4 can only check out on the base
// side.
const auditPatchDel = "@@ -3,2 +3,0 @@\n-gone1\n-gone2"

// auditPatchC adds c.go: new-side lines 1 and 2.
const auditPatchC = "@@ -0,0 +1,2 @@\n+one\n+two"

// auditFilesJSON is the changed-file listing the audit's PR serves: a.go and
// del.go with patches, c.go added, bin.go changed with no readable patch
// (binary or too large). b.go is deliberately absent.
func auditFilesJSON(t *testing.T) string {
	t.Helper()
	files := []map[string]any{
		{"filename": "a.go", "status": "modified", "additions": 2, "deletions": 1, "patch": auditPatchA},
		{"filename": "del.go", "status": "modified", "additions": 0, "deletions": 2, "patch": auditPatchDel},
		{"filename": "c.go", "status": "added", "additions": 2, "deletions": 0, "patch": auditPatchC},
		{"filename": "bin.go", "status": "modified", "additions": 0, "deletions": 0},
	}
	raw, err := json.Marshal(files)
	if err != nil {
		t.Fatalf("marshal changed files: %v", err)
	}
	return string(raw)
}

func auditAnchors() diffAnchors {
	return diffAnchors{
		"a.go":   parsePatchAnchors(auditPatchA),
		"del.go": parsePatchAnchors(auditPatchDel),
		"c.go":   parsePatchAnchors(auditPatchC),
		"bin.go": parsePatchAnchors(""),
	}
}

func TestAuditVerdictCitations(t *testing.T) {
	v := evidence.Verdict{Perspective: "correctness"}
	v.Findings = []evidence.Finding{
		{Path: "a.go", Line: 2, Severity: "medium", Summary: "on an added line"},
		{Path: "del.go", Line: 4, Severity: "low", Summary: "on a deleted line"},
		{Path: "a.go", Line: 99, Severity: "high", Summary: "line the diff does not have"},
		{Path: "c.go", Line: 0, Severity: "low", Summary: "file-level citation"},
		{Path: "(pr)", Severity: "low", Summary: "whole-PR finding"},
		{Path: "b.go", Line: 5, Severity: "low", Summary: "file not in the change"},
		{Path: "bin.go", Line: 1, Severity: "low", Summary: "no readable patch"},
	}
	a := auditVerdictCitations(auditAnchors(), true, v)
	if a.findingsChecked != 3 || a.findingsUncited != 1 || a.findingsOutsideChange != 1 || a.findingsNoPatch != 1 || a.findingsUnchecked != 0 {
		t.Fatalf("classification = checked %d, uncited %d, outside %d, no_patch %d, unchecked %d; want 3/1/1/1/0",
			a.findingsChecked, a.findingsUncited, a.findingsOutsideChange, a.findingsNoPatch, a.findingsUnchecked)
	}
	if len(a.failures) != 1 || a.failures[0] != (evidence.RulingAuditFailure{
		Perspective: "correctness", Path: "a.go", Line: 99, Reason: rulingAuditReasonLineNotInChange,
	}) {
		t.Fatalf("failures = %+v, want a.go:99 line_not_in_change", a.failures)
	}
}

// A partial changed-file list turns an unknown path into unchecked, never
// outside_change: absence from it proves nothing.
func TestAuditVerdictCitationsIncompleteFiles(t *testing.T) {
	v := evidence.Verdict{Perspective: "security", Findings: []evidence.Finding{
		{Path: "b.go", Line: 5, Severity: "low", Summary: "unknown path"},
		{Path: "a.go", Line: 2, Severity: "low", Summary: "known path"},
	}}
	a := auditVerdictCitations(auditAnchors(), false, v)
	if a.findingsUnchecked != 1 || a.findingsOutsideChange != 0 || a.findingsChecked != 1 {
		t.Fatalf("classification = unchecked %d, outside %d, checked %d; want 1/0/1",
			a.findingsUnchecked, a.findingsOutsideChange, a.findingsChecked)
	}
}

func TestFoldRulingAuditAccumulatesAndDeduplicates(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	b := &evidence.Bundle{}
	first := auditVerdictCitations(auditAnchors(), true, evidence.Verdict{Perspective: "correctness", Findings: []evidence.Finding{
		{Path: "a.go", Line: 99, Severity: "high", Summary: "off the diff"},
	}})
	foldRulingAudit(b, first, now)
	foldRulingAudit(b, verdictCitationAudit{skipped: true}, now.Add(time.Minute))
	// A second verdict citing the same failed line folds the failure once,
	// not twice (verdict-level dedup is the caller's: only new verdicts fold).
	foldRulingAudit(b, first, now.Add(2*time.Minute))
	r := b.RulingAudit
	if r.VerdictsAudited != 2 || r.VerdictsSkipped != 1 || len(r.Failures) != 1 {
		t.Fatalf("audit = %+v, want 2 audited, 1 skipped, 1 failure", r)
	}
	if !r.FilesComplete || !r.AuditedAt.Equal(now.Add(2*time.Minute)) {
		t.Fatalf("files_complete/audited_at = %v/%v", r.FilesComplete, r.AuditedAt)
	}
	// A later pass with a partial file list makes the whole block say so.
	foldRulingAudit(b, verdictCitationAudit{filesComplete: false}, now.Add(3*time.Minute))
	if b.RulingAudit.FilesComplete {
		t.Fatal("files_complete stayed true after a partial pass")
	}
}

func TestRecordReviewEvidenceRulingAudit(t *testing.T) {
	root := withEvidenceRoot(t)
	f := &evidencePRFixture{head: "h1", files: auditFilesJSON(t)}
	c := evidenceTestClient(t, f, &ReviewEvidenceSettings{Enabled: true, RulingAudit: true})
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

	reports := []review.PerspectiveReport{
		evidenceReport(review.PerspectiveCorrectness, review.VerdictChangesRequested, "h1",
			outputschema.Finding{Title: "on a line", Severity: outputschema.SeverityMedium, Summary: "x", File: "a.go", Line: 2},
			outputschema.Finding{Title: "off the diff", Severity: outputschema.SeverityHigh, Summary: "y", File: "a.go", Line: 99},
			outputschema.Finding{Title: "whole PR", Severity: outputschema.SeverityLow, Summary: "z"}),
		evidenceReport(review.PerspectiveSecurity, review.VerdictApprove, "h1",
			outputschema.Finding{Title: "other file", Severity: outputschema.SeverityLow, Summary: "x", File: "b.go", Line: 5},
			outputschema.Finding{Title: "file level", Severity: outputschema.SeverityLow, Summary: "x", File: "c.go"},
			outputschema.Finding{Title: "binary", Severity: outputschema.SeverityLow, Summary: "x", File: "bin.go", Line: 1}),
	}
	c.recordReviewEvidence(context.Background(), ReviewRequest{Repo: "o/r", Number: 7, Agent: "reviewer"}, reports, nil, now)

	b := mustLoadBundle(t, root, "h1")
	if err := b.Validate(); err != nil {
		t.Fatalf("bundle invalid: %v", err)
	}
	r := b.RulingAudit
	if r == nil {
		t.Fatal("no ruling_audit block on the bundle")
	}
	if r.VerdictsAudited != 2 || !r.FilesComplete {
		t.Fatalf("verdicts_audited/files_complete = %d/%v, want 2/true", r.VerdictsAudited, r.FilesComplete)
	}
	if r.FindingsChecked != 2 || r.FindingsUncited != 1 || r.FindingsOutsideChange != 1 || r.FindingsNoPatch != 1 {
		t.Fatalf("findings = checked %d, uncited %d, outside %d, no_patch %d; want 2/1/1/1",
			r.FindingsChecked, r.FindingsUncited, r.FindingsOutsideChange, r.FindingsNoPatch)
	}
	if len(r.Failures) != 1 || r.Failures[0] != (evidence.RulingAuditFailure{
		Perspective: "correctness", Path: "a.go", Line: 99, Reason: rulingAuditReasonLineNotInChange,
	}) {
		t.Fatalf("failures = %+v, want a.go:99 line_not_in_change", r.Failures)
	}
	if !r.AuditedAt.Equal(now) {
		t.Fatalf("audited_at = %v, want %v", r.AuditedAt, now)
	}
}

// A verdict whose head the PR has already left is counted as skipped, not
// checked against a diff it was not recorded against.
func TestRecordReviewEvidenceRulingAuditHeadMoved(t *testing.T) {
	root := withEvidenceRoot(t)
	f := &evidencePRFixture{head: "h2", files: auditFilesJSON(t)}
	c := evidenceTestClient(t, f, &ReviewEvidenceSettings{Enabled: true, RulingAudit: true})

	c.recordReviewEvidence(context.Background(), ReviewRequest{Repo: "o/r", Number: 7, Agent: "reviewer"},
		[]review.PerspectiveReport{evidenceReport(review.PerspectiveCorrectness, review.VerdictApprove, "h1",
			outputschema.Finding{Title: "on a line", Severity: outputschema.SeverityMedium, Summary: "x", File: "a.go", Line: 2})},
		nil, time.Now())

	r := mustLoadBundle(t, root, "h1").RulingAudit
	if r == nil || r.VerdictsSkipped != 1 || r.VerdictsAudited != 0 || len(r.Failures) != 0 {
		t.Fatalf("ruling audit = %+v, want 1 skipped verdict and nothing checked", r)
	}
}

// The audit is off unless the evidence settings turn it on.
func TestRecordReviewEvidenceRulingAuditOff(t *testing.T) {
	root := withEvidenceRoot(t)
	f := &evidencePRFixture{head: "h1", files: auditFilesJSON(t)}
	c := evidenceTestClient(t, f, &ReviewEvidenceSettings{Enabled: true})

	c.recordReviewEvidence(context.Background(), ReviewRequest{Repo: "o/r", Number: 7, Agent: "reviewer"},
		[]review.PerspectiveReport{evidenceReport(review.PerspectiveCorrectness, review.VerdictApprove, "h1",
			outputschema.Finding{Title: "on a line", Severity: outputschema.SeverityMedium, Summary: "x", File: "a.go", Line: 2})},
		nil, time.Now())

	if r := mustLoadBundle(t, root, "h1").RulingAudit; r != nil {
		t.Fatalf("ruling audit = %+v, want none with the audit off", r)
	}
}

// A changed-file listing that cannot be read makes the audit say so: the
// block records files_complete false and an unknown path counts as
// unchecked, never outside_change.
func TestRecordReviewEvidenceRulingAuditIncompleteFiles(t *testing.T) {
	root := withEvidenceRoot(t)
	f := &evidencePRFixture{head: "h1", filesStatus: 500}
	c := evidenceTestClient(t, f, &ReviewEvidenceSettings{Enabled: true, RulingAudit: true})

	c.recordReviewEvidence(context.Background(), ReviewRequest{Repo: "o/r", Number: 7, Agent: "reviewer"},
		[]review.PerspectiveReport{evidenceReport(review.PerspectiveCorrectness, review.VerdictApprove, "h1",
			outputschema.Finding{Title: "unknown path", Severity: outputschema.SeverityMedium, Summary: "x", File: "b.go", Line: 5})},
		nil, time.Now())

	r := mustLoadBundle(t, root, "h1").RulingAudit
	if r == nil || r.FilesComplete {
		t.Fatalf("ruling audit = %+v, want files_complete false", r)
	}
	if r.FindingsUnchecked != 1 || r.FindingsOutsideChange != 0 {
		t.Fatalf("findings = unchecked %d, outside %d; want 1/0", r.FindingsUnchecked, r.FindingsOutsideChange)
	}
}

// A re-relayed verdict folds nothing, so the audit never churns the bundle;
// a later new verdict accumulates beside the first.
func TestRecordReviewEvidenceRulingAuditIdempotent(t *testing.T) {
	root := withEvidenceRoot(t)
	f := &evidencePRFixture{head: "h1", files: auditFilesJSON(t)}
	c := evidenceTestClient(t, f, &ReviewEvidenceSettings{Enabled: true, RulingAudit: true})
	req := ReviewRequest{Repo: "o/r", Number: 7, Agent: "reviewer"}
	reports := []review.PerspectiveReport{evidenceReport(review.PerspectiveCorrectness, review.VerdictApprove, "h1",
		outputschema.Finding{Title: "on a line", Severity: outputschema.SeverityMedium, Summary: "x", File: "a.go", Line: 2})}
	first := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

	c.recordReviewEvidence(context.Background(), req, reports, nil, first)
	path := ReviewEvidencePath(root, "o/r", 7, "h1")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	c.recordReviewEvidence(context.Background(), req, reports, nil, first.Add(time.Hour))
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(before) != string(after) {
		t.Fatalf("re-run rewrote the bundle:\n%s\n---\n%s", before, after)
	}

	changed := []review.PerspectiveReport{evidenceReport(review.PerspectiveSecurity, review.VerdictApprove, "h1",
		outputschema.Finding{Title: "off the diff", Severity: outputschema.SeverityHigh, Summary: "y", File: "a.go", Line: 99})}
	c.recordReviewEvidence(context.Background(), req, changed, nil, first.Add(2*time.Hour))
	r := mustLoadBundle(t, root, "h1").RulingAudit
	if r.VerdictsAudited != 2 || len(r.Failures) != 1 {
		t.Fatalf("ruling audit = %+v, want 2 audited verdicts and 1 failure", r)
	}
}
