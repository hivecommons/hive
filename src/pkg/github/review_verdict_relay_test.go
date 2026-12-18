package github

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/review"
)

func validVerdictJSON(t *testing.T, repo string, number int, perspective, verdict string) string {
	t.Helper()
	report := map[string]any{
		"lane":        "review-swarm",
		"kind":        "review",
		"findings":    []any{},
		"prs_opened":  []any{},
		"beads_filed": []any{},
		"summary":     "judged",
		"perspective": perspective,
		"verdict":     verdict,
		"repo":        repo,
		"number":      number,
	}
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if _, err := review.ValidateReport(raw); err != nil {
		t.Fatalf("fixture is not a valid review report: %v", err)
	}
	return string(raw)
}

func validVerdictJSONWithHead(t *testing.T, repo string, number int, perspective, verdict, headSHA string) string {
	t.Helper()
	var report map[string]any
	if err := json.Unmarshal([]byte(validVerdictJSON(t, repo, number, perspective, verdict)), &report); err != nil {
		t.Fatalf("unmarshal verdict fixture: %v", err)
	}
	report["head_sha"] = headSHA
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(raw)
}

func validVerdictJSONWithHeadAndBodyDigest(t *testing.T, repo string, number int, perspective, verdict, headSHA, bodyDigest string) string {
	t.Helper()
	var report map[string]any
	if err := json.Unmarshal([]byte(validVerdictJSONWithHead(t, repo, number, perspective, verdict, headSHA)), &report); err != nil {
		t.Fatalf("unmarshal verdict fixture: %v", err)
	}
	report["body_digest"] = bodyDigest
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(raw)
}

func withVerdictDispatchState(t *testing.T, state review.DispatchState) {
	t.Helper()
	dir := t.TempDir()
	oldPath, oldLegacy := review.ReviewDispatchStatePath, review.LegacyReviewDispatchStatePath
	review.ReviewDispatchStatePath = filepath.Join(dir, review.ReviewDispatchStateFile)
	review.LegacyReviewDispatchStatePath = filepath.Join(dir, "legacy-"+review.ReviewDispatchStateFile)
	t.Cleanup(func() {
		review.ReviewDispatchStatePath, review.LegacyReviewDispatchStatePath = oldPath, oldLegacy
	})
	if err := review.WriteDispatchState("", state); err != nil {
		t.Fatalf("write dispatch state: %v", err)
	}
}

func pendingVerdict(repo string, number int, perspective review.Perspective, agent string) review.PendingReview {
	return review.PendingReview{
		Repo:        repo,
		Number:      number,
		Perspective: perspective,
		Agent:       agent,
		Dispatched:  time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC),
	}
}

// The whole point of the relay verdict path: the file review.Collect reads must
// actually appear, and Collect must be able to aggregate it. A test that only
// asserts "some file was written" would pass even if the name or the contents
// were shaped wrong, which is exactly the failure that left review-verdicts.json
// empty while 117 reviews were posted.
func TestRecordReviewVerdictIsCollectable(t *testing.T) {
	dir := t.TempDir()
	c := &Client{logger: testLogger()}
	raw := validVerdictJSON(t, "projectbluefin/common", 1121, "correctness", "requires_human")
	raw = strings.TrimSuffix(raw, "}") + `,"reporter_agent":"forged-owner"}`
	pending := pendingVerdict("PROJECTBLUEFIN/common", 1121, review.PerspectiveCorrectness, "reviewer")
	pending.HeadSHA = "abc123"
	withVerdictDispatchState(t, review.DispatchState{Pending: []review.PendingReview{
		pending,
	}})

	c.recordReviewVerdict(context.Background(), ReviewRequest{Repo: "projectbluefin/common", Number: 1121, Agent: "reviewer", Report: raw}, dir)

	matches, _ := filepath.Glob(filepath.Join(dir, review.ReviewReportFilePrefix+"*"+review.ReviewReportFileSuffix))
	if len(matches) != 1 {
		t.Fatalf("want exactly one collectable report, got %v", matches)
	}
	// One perspective per PR (max_perspectives_per_pr: 1), so the one
	// relayed report is full coverage: a hands-free approve needs every
	// perspective the head is owed.
	artifact, err := review.Collect(dir, review.AggregateOptions{MaxPerspectivesPerPR: 1})
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(artifact.Items) != 1 {
		t.Fatalf("want 1 aggregated item, got %d", len(artifact.Items))
	}
	got := artifact.Items[0]
	if len(got.ReportReceipts) != 1 || got.ReportReceipts[0].Agent != "reviewer" {
		t.Fatalf("receipt trusted the model's sender claim instead of the relay: %+v", got.ReportReceipts)
	}
	if got.Repo != "projectbluefin/common" || got.Number != 1121 {
		t.Fatalf("wrong target: %s#%d", got.Repo, got.Number)
	}
	if got.HeadSHA != "abc123" {
		t.Fatalf("dispatch head SHA was not bound into the recorded verdict: %q", got.HeadSHA)
	}
	// A bare correctness requires_human with no security finding is advisory
	// on a contributor PR (hivecommons/hive#15640): the verdict is recorded
	// and aggregated, but the PR keeps moving.
	if got.RequiresHuman || got.Verdict != review.VerdictApprove {
		t.Fatalf("non-security requires_human did not resolve to advisory approve: %+v", got)
	}
	if !reasonsContain(got.Reasons, "recorded as advisory:") {
		t.Fatalf("Reasons = %v, want the requires_human recorded as advisory", got.Reasons)
	}
	if got.Perspectives[review.PerspectiveCorrectness] != review.VerdictApprove {
		t.Fatalf("perspectives = %v, want the relayed verdict collected and resolved", got.Perspectives)
	}
}

// The security perspective's requires_human is a security finding in its
// own right and does survive into the aggregate with the finding named.
func TestRecordReviewVerdictSecurityHoldSurvivesAggregate(t *testing.T) {
	dir := t.TempDir()
	c := &Client{logger: testLogger()}
	raw := validVerdictJSON(t, "projectbluefin/common", 1121, "security", "requires_human")
	pending := pendingVerdict("projectbluefin/common", 1121, review.PerspectiveSecurity, "reviewer")
	pending.HeadSHA = "abc123"
	withVerdictDispatchState(t, review.DispatchState{Pending: []review.PendingReview{pending}})

	c.recordReviewVerdict(context.Background(), ReviewRequest{Repo: "projectbluefin/common", Number: 1121, Agent: "reviewer", Report: raw}, dir)

	artifact, err := review.Collect(dir, review.AggregateOptions{})
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(artifact.Items) != 1 {
		t.Fatalf("want 1 aggregated item, got %d", len(artifact.Items))
	}
	got := artifact.Items[0]
	if !got.RequiresHuman || got.Verdict != review.VerdictRequiresHuman {
		t.Fatalf("security requires_human did not survive into the aggregate: %+v", got)
	}
	if !strings.Contains(got.DecisionFinding, "security review withheld approval") {
		t.Fatalf("DecisionFinding = %q, want the security hold named", got.DecisionFinding)
	}
}

func reasonsContain(reasons []string, needle string) bool {
	for _, r := range reasons {
		if strings.Contains(r, needle) {
			return true
		}
	}
	return false
}

func TestRecordReviewVerdictPromotesDecisionMarker(t *testing.T) {
	dir := t.TempDir()
	c := &Client{logger: testLogger()}
	raw := validVerdictJSONWithHeadAndBodyDigest(t, "projectbluefin/common", 1121, "correctness", "approve", "abc123", "body-v1")
	withVerdictDispatchState(t, review.DispatchState{Recent: []review.RecentReview{{
		Repo:        "projectbluefin/common",
		Number:      1121,
		Perspective: review.PerspectiveCorrectness,
		Agent:       "reviewer",
		HeadSHA:     "abc123",
		BodyDigest:  "body-v1",
		Confirmed:   time.Now().UTC(),
	}}})
	body := "Looks correct, but this is a maintainer decision.\n\n<!-- hive-verdict: needs-decision -->\n<!-- hive-decision-question: @clubanderson should decide whether this groundwork lands before its consumer. -->"

	recorded := c.recordReviewVerdict(context.Background(), ReviewRequest{Repo: "projectbluefin/common", Number: 1121, Agent: "reviewer", Report: raw, Body: body}, dir)

	if len(recorded) != 1 || recorded[0].Verdict != review.VerdictRequiresHuman || !recorded[0].DecisionRequested {
		t.Fatalf("recorded = %+v, want promoted decision request", recorded)
	}
	// One perspective per PR, so the one report is full coverage.
	artifact, err := review.Collect(dir, review.AggregateOptions{MaxPerspectivesPerPR: 1})
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	got := artifact.Items[0]
	// The marker is relayed, but a product question with no security
	// finding behind it is advisory on a contributor PR
	// (hivecommons/hive#15640): the aggregate approves and keeps the
	// question in its reasons; a person meets the PR at the merge gate.
	if got.Verdict != review.VerdictApprove || got.DecisionRequested || got.RequiresHuman {
		t.Fatalf("aggregate = %+v, want advisory approve", got)
	}
	if !reasonsContain(got.Reasons, "recorded as advisory: @clubanderson should decide whether this groundwork lands before its consumer.") {
		t.Fatalf("Reasons = %v, want the question recorded as advisory", got.Reasons)
	}
	if got.BodyDigest != "body-v1" {
		t.Fatalf("BodyDigest = %q, want dispatch digest", got.BodyDigest)
	}
}

// A decision marker whose question is a security-class one (sensitive
// paths) is a finding: it survives as a decision request with the finding
// named, so the 085 comment can say what the review found.
func TestRecordReviewVerdictPromotesSecurityDecisionMarker(t *testing.T) {
	dir := t.TempDir()
	c := &Client{logger: testLogger()}
	raw := validVerdictJSONWithHeadAndBodyDigest(t, "projectbluefin/common", 1121, "correctness", "approve", "abc123", "body-v1")
	withVerdictDispatchState(t, review.DispatchState{Recent: []review.RecentReview{{
		Repo:        "projectbluefin/common",
		Number:      1121,
		Perspective: review.PerspectiveCorrectness,
		Agent:       "reviewer",
		HeadSHA:     "abc123",
		BodyDigest:  "body-v1",
		Confirmed:   time.Now().UTC(),
	}}})
	body := "No defects; trust surface.\n\n<!-- hive-verdict: needs-decision -->\n<!-- hive-decision-question: @clubanderson should decide whether this workflow trigger change is acceptable. -->"

	recorded := c.recordReviewVerdict(context.Background(), ReviewRequest{Repo: "projectbluefin/common", Number: 1121, Agent: "reviewer", Report: raw, Body: body}, dir)
	if len(recorded) != 1 || recorded[0].Verdict != review.VerdictRequiresHuman || !recorded[0].DecisionRequested {
		t.Fatalf("recorded = %+v, want promoted decision request", recorded)
	}
	artifact, err := review.Collect(dir, review.AggregateOptions{})
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	got := artifact.Items[0]
	if got.Verdict != review.VerdictRequiresHuman || !got.DecisionRequested ||
		!strings.Contains(got.DecisionQuestion, "workflow trigger change") {
		t.Fatalf("aggregate = %+v, want decision request", got)
	}
	if !strings.Contains(got.DecisionFinding, "sensitive-paths question") {
		t.Fatalf("DecisionFinding = %q, want the sensitive-paths finding named", got.DecisionFinding)
	}
}

func TestRecordReviewVerdictMarksConcreteRemediationFromBody(t *testing.T) {
	dir := t.TempDir()
	c := &Client{logger: testLogger()}
	raw := validVerdictJSONWithHeadAndBodyDigest(t, "projectbluefin/common", 1121, "correctness", "requires_human", "abc123", "body-v1")
	withVerdictDispatchState(t, review.DispatchState{Recent: []review.RecentReview{{
		Repo:        "projectbluefin/common",
		Number:      1121,
		Perspective: review.PerspectiveCorrectness,
		Agent:       "reviewer",
		AuthorAgent: "scanner",
		HeadSHA:     "abc123",
		BodyDigest:  "body-v1",
		Confirmed:   time.Now().UTC(),
	}}})
	body := "The new LaneQueuedWork field is plumbed but never populated. Add the producer in AgentActivityFor or reword the changelog."

	recorded := c.recordReviewVerdict(context.Background(), ReviewRequest{Repo: "projectbluefin/common", Number: 1121, Agent: "reviewer", Report: raw, Body: body}, dir)

	if len(recorded) != 1 || !recorded[0].HiveAuthored || !recorded[0].ConcreteRemediation {
		t.Fatalf("recorded = %+v, want hive-authored concrete remediation", recorded)
	}
	artifact, err := review.Collect(dir, review.AggregateOptions{})
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	got := artifact.Items[0]
	if got.Verdict != review.VerdictChangesRequested || !got.FixCycle || got.RequiresHuman {
		t.Fatalf("aggregate = %+v, want fixer route", got)
	}
}

func TestReviewDecisionRequestFallbackRequiresMaintainerCallLine(t *testing.T) {
	got, question := reviewDecisionRequestFromBody("This is a maintainer call, not a code defect — @clubanderson should decide.")
	if !got || !strings.Contains(question, "@clubanderson") {
		t.Fatalf("fallback = %v, %q; want decision request with question", got, question)
	}

	got, question = reviewDecisionRequestFromBody("This is not a maintainer call for @clubanderson; approve.")
	if got || question != "" {
		t.Fatalf("negated fallback = %v, %q; want no decision request", got, question)
	}
}

func TestReviewDecisionRiskHighMarker(t *testing.T) {
	body := "**HUMAN DECISION NEEDED** — rename?\n<!-- hive-verdict: needs-decision -->\n<!-- hive-decision-question: rename flag --foo to --bar? -->\n<!-- HIVE-DECISION-RISK: High -->"
	if !reviewDecisionRiskHighFromBody(body) {
		t.Fatalf("risk marker not detected in %q", body)
	}
	for _, benign := range []string{
		"<!-- hive-decision-risk: low -->",
		"<!-- hive-decision-question: should it be high or low? -->",
		"hive-decision-risk: high",
	} {
		if reviewDecisionRiskHighFromBody(benign) {
			t.Fatalf("risk marker falsely detected in %q", benign)
		}
	}
}

// A verdict naming a different PR than the one reviewed must be discarded: an
// agent authorized to comment on one PR must not be able to record a binding
// verdict against another.
func TestRecordReviewVerdictRejectsMismatchedTarget(t *testing.T) {
	dir := t.TempDir()
	c := &Client{logger: testLogger()}
	raw := validVerdictJSON(t, "projectbluefin/other", 9999, "correctness", "reject")

	c.recordReviewVerdict(context.Background(), ReviewRequest{Repo: "projectbluefin/common", Number: 1121, Report: raw}, dir)

	matches, _ := filepath.Glob(filepath.Join(dir, "*"))
	if len(matches) != 0 {
		t.Fatalf("verdict for a different PR was recorded: %v", matches)
	}
}

func TestRecordReviewVerdictAcceptsRecentConfirmedDispatch(t *testing.T) {
	dir := t.TempDir()
	c := &Client{logger: testLogger()}
	raw := validVerdictJSON(t, "projectbluefin/common", 1121, "security", "approve")
	withVerdictDispatchState(t, review.DispatchState{Recent: []review.RecentReview{{
		Repo:        "projectbluefin/common",
		Number:      1121,
		Perspective: review.PerspectiveSecurity,
		Agent:       "sec-check",
		Confirmed:   time.Now().UTC(),
	}}})

	c.recordReviewVerdict(context.Background(), ReviewRequest{Repo: "projectbluefin/common", Number: 1121, Agent: "sec-check", Report: raw}, dir)

	if matches, _ := filepath.Glob(filepath.Join(dir, review.ReviewReportFilePrefix+"*"+review.ReviewReportFileSuffix)); len(matches) != 1 {
		t.Fatalf("recent confirmed dispatch verdict was not recorded: %v", matches)
	}
}

func TestRecordReviewVerdictRejectsNoDispatch(t *testing.T) {
	dir := t.TempDir()
	c := &Client{logger: testLogger()}
	raw := validVerdictJSON(t, "o/r", 1, "correctness", "approve")
	withVerdictDispatchState(t, review.DispatchState{})

	c.recordReviewVerdict(context.Background(), ReviewRequest{Repo: "o/r", Number: 1, Agent: "reviewer", Report: raw}, dir)

	if matches, _ := filepath.Glob(filepath.Join(dir, "*")); len(matches) != 0 {
		t.Fatalf("verdict without dispatch was recorded: %v", matches)
	}
}

func TestRecordReviewVerdictAcceptsAdvisoryVerdictWithoutDispatchState(t *testing.T) {
	dir := t.TempDir()
	oldPath, oldLegacy := review.ReviewDispatchStatePath, review.LegacyReviewDispatchStatePath
	review.ReviewDispatchStatePath = filepath.Join(dir, "missing", review.ReviewDispatchStateFile)
	review.LegacyReviewDispatchStatePath = filepath.Join(dir, "missing-legacy", review.ReviewDispatchStateFile)
	t.Cleanup(func() {
		review.ReviewDispatchStatePath, review.LegacyReviewDispatchStatePath = oldPath, oldLegacy
	})
	reportDir := filepath.Join(dir, "reports")
	c := &Client{logger: testLogger()}
	raw := validVerdictJSONWithHead(t, "o/r", 1, "correctness", "approve", "abc123")

	c.recordReviewVerdict(context.Background(), ReviewRequest{Repo: "o/r", Number: 1, Agent: "reviewer", Report: raw}, reportDir)

	artifact, err := review.Collect(reportDir, review.AggregateOptions{})
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(artifact.Items) != 1 || artifact.Items[0].HeadSHA != "abc123" {
		t.Fatalf("advisory verdict was not collected with its head SHA: %+v", artifact.Items)
	}
}

func TestRecordReviewVerdictAcceptsAdvisoryVerdictWhenDispatchStateHasNoMatch(t *testing.T) {
	dir := t.TempDir()
	reportDir := filepath.Join(dir, "reports")
	c := &Client{logger: testLogger()}
	raw := validVerdictJSONWithHead(t, "o/r", 1, "security", "approve", "abc123")
	withVerdictDispatchState(t, review.DispatchState{Pending: []review.PendingReview{
		pendingVerdict("o/r", 2, review.PerspectiveSecurity, "reviewer"),
	}})

	c.recordReviewVerdict(context.Background(), ReviewRequest{Repo: "o/r", Number: 1, Agent: "reviewer", Report: raw}, reportDir)

	artifact, err := review.Collect(reportDir, review.AggregateOptions{})
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(artifact.Items) != 1 || artifact.Items[0].Repo != "o/r" || artifact.Items[0].Number != 1 || artifact.Items[0].HeadSHA != "abc123" {
		t.Fatalf("advisory verdict with unrelated dispatch state was not collected: %+v", artifact.Items)
	}
}

// A verdict from an agent that does hold dispatch rows for the PR, but binds to
// none of them, logs what it was compared with before it falls back to
// advisory, so a lost decision row can be traced (hivecommons/hive#15559).
func TestRecordReviewVerdictLogsCandidatesOnAdvisoryFallback(t *testing.T) {
	dir := t.TempDir()
	reportDir := filepath.Join(dir, "reports")
	var logBuf bytes.Buffer
	c := &Client{logger: slog.New(slog.NewTextHandler(&logBuf, nil))}
	raw := validVerdictJSONWithHead(t, "o/r", 1, "security", "approve", "abc123")
	row := pendingVerdict("o/r", 1, review.PerspectiveCorrectness, "reviewer")
	row.HeadSHA = "abc123"
	row.Decision = true
	withVerdictDispatchState(t, review.DispatchState{Pending: []review.PendingReview{row}})

	c.recordReviewVerdict(context.Background(), ReviewRequest{Repo: "o/r", Number: 1, Agent: "reviewer", Report: raw}, reportDir)

	out := logBuf.String()
	for _, want := range []string{"falling back to advisory", "agent=reviewer", "perspective=security", "reported_head=abc123", "pending agent=reviewer perspective=correctness head=abc123 decision=true"} {
		if !strings.Contains(out, want) {
			t.Errorf("advisory fallback log missing %q:\n%s", want, out)
		}
	}
}

// An agent with no dispatch row for the PR is an ordinary advisory reviewer;
// its fallback is not worth a diagnostic line.
func TestRecordReviewVerdictAdvisoryFallbackQuietWithoutAgentRows(t *testing.T) {
	dir := t.TempDir()
	reportDir := filepath.Join(dir, "reports")
	var logBuf bytes.Buffer
	c := &Client{logger: slog.New(slog.NewTextHandler(&logBuf, nil))}
	raw := validVerdictJSONWithHead(t, "o/r", 1, "security", "approve", "abc123")
	withVerdictDispatchState(t, review.DispatchState{Pending: []review.PendingReview{
		pendingVerdict("o/r", 1, review.PerspectiveSecurity, "other-reviewer"),
	}})

	c.recordReviewVerdict(context.Background(), ReviewRequest{Repo: "o/r", Number: 1, Agent: "reviewer", Report: raw}, reportDir)

	if strings.Contains(logBuf.String(), "falling back to advisory") {
		t.Fatalf("advisory fallback logged for an agent with no dispatch rows:\n%s", logBuf.String())
	}
}

// A lane this hive does not review with must not be able to record a verdict
// that no dispatch row binds: the verdict feeds the merge gate and the
// close recommendation, so a non-reviewer that can reach the relay could
// otherwise approve or veto any PR it did not author.
func TestRecordReviewVerdictRejectsNonReviewerWithoutDispatchMatch(t *testing.T) {
	dir := t.TempDir()
	reportDir := filepath.Join(dir, "reports")
	c := &Client{logger: testLogger()}
	raw := validVerdictJSONWithHead(t, "o/r", 1, "security", "approve", "abc123")
	withVerdictDispatchState(t, review.DispatchState{Pending: []review.PendingReview{
		pendingVerdict("o/r", 1, review.PerspectiveSecurity, "reviewer"),
	}})

	c.recordReviewVerdict(context.Background(), ReviewRequest{Repo: "o/r", Number: 1, Agent: "docs-writer", Report: raw}, reportDir)

	if matches, _ := filepath.Glob(filepath.Join(reportDir, "*")); len(matches) != 0 {
		t.Fatalf("non-reviewer verdict without dispatch was recorded: %v", matches)
	}
}

func TestRecordReviewVerdictRejectsNonReviewerWithoutDispatchState(t *testing.T) {
	dir := t.TempDir()
	oldPath, oldLegacy := review.ReviewDispatchStatePath, review.LegacyReviewDispatchStatePath
	review.ReviewDispatchStatePath = filepath.Join(dir, "missing", review.ReviewDispatchStateFile)
	review.LegacyReviewDispatchStatePath = filepath.Join(dir, "missing-legacy", review.ReviewDispatchStateFile)
	t.Cleanup(func() {
		review.ReviewDispatchStatePath, review.LegacyReviewDispatchStatePath = oldPath, oldLegacy
	})
	reportDir := filepath.Join(dir, "reports")
	c := &Client{logger: testLogger()}
	raw := validVerdictJSONWithHead(t, "o/r", 1, "correctness", "reject", "abc123")

	c.recordReviewVerdict(context.Background(), ReviewRequest{Repo: "o/r", Number: 1, Agent: "docs-writer", Report: raw}, reportDir)

	if matches, _ := filepath.Glob(filepath.Join(reportDir, "*")); len(matches) != 0 {
		t.Fatalf("non-reviewer verdict without dispatch state was recorded: %v", matches)
	}
}

// The configured reviewer set, not the lane's name, decides when an operator
// has named review.reviewer_agents: a lane called "reviewer" that is not in
// the set is refused, and a lane with no review token that is in the set is
// accepted.
func TestRecordReviewVerdictHonoursConfiguredReviewerSet(t *testing.T) {
	dir := t.TempDir()
	reportDir := filepath.Join(dir, "reports")
	reviewers := review.ReviewerAgentSet([]string{"auditor"})
	c := &Client{logger: testLogger(), reviewerAgent: func(agent string) bool {
		return review.ReviewCapable(review.AgentCapability{Name: agent}, reviewers)
	}}
	withVerdictDispatchState(t, review.DispatchState{})

	c.recordReviewVerdict(context.Background(), ReviewRequest{Repo: "o/r", Number: 1, Agent: "reviewer", Report: validVerdictJSONWithHead(t, "o/r", 1, "security", "approve", "abc123")}, reportDir)
	if matches, _ := filepath.Glob(filepath.Join(reportDir, "*")); len(matches) != 0 {
		t.Fatalf("lane outside reviewer_agents was recorded: %v", matches)
	}

	c.recordReviewVerdict(context.Background(), ReviewRequest{Repo: "o/r", Number: 1, Agent: "auditor", Report: validVerdictJSONWithHead(t, "o/r", 1, "security", "approve", "abc123")}, reportDir)
	artifact, err := review.Collect(reportDir, review.AggregateOptions{})
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(artifact.Items) != 1 || artifact.Items[0].HeadSHA != "abc123" {
		t.Fatalf("configured reviewer verdict was not collected: %+v", artifact.Items)
	}
}

func TestRecordReviewVerdictRejectsAdvisoryVerdictWithoutHead(t *testing.T) {
	dir := t.TempDir()
	oldPath, oldLegacy := review.ReviewDispatchStatePath, review.LegacyReviewDispatchStatePath
	review.ReviewDispatchStatePath = filepath.Join(dir, "missing", review.ReviewDispatchStateFile)
	review.LegacyReviewDispatchStatePath = filepath.Join(dir, "missing-legacy", review.ReviewDispatchStateFile)
	t.Cleanup(func() {
		review.ReviewDispatchStatePath, review.LegacyReviewDispatchStatePath = oldPath, oldLegacy
	})
	reportDir := filepath.Join(dir, "reports")
	c := &Client{logger: testLogger()}
	raw := validVerdictJSON(t, "o/r", 1, "correctness", "approve")

	c.recordReviewVerdict(context.Background(), ReviewRequest{Repo: "o/r", Number: 1, Agent: "reviewer", Report: raw}, reportDir)

	if matches, _ := filepath.Glob(filepath.Join(reportDir, "*")); len(matches) != 0 {
		t.Fatalf("headless advisory verdict was recorded: %v", matches)
	}
}

func TestRecordReviewVerdictRejectsWrongPerspective(t *testing.T) {
	dir := t.TempDir()
	c := &Client{logger: testLogger()}
	raw := validVerdictJSON(t, "o/r", 1, "security", "approve")
	withVerdictDispatchState(t, review.DispatchState{Pending: []review.PendingReview{
		pendingVerdict("o/r", 1, review.PerspectiveCorrectness, "reviewer"),
	}})

	c.recordReviewVerdict(context.Background(), ReviewRequest{Repo: "o/r", Number: 1, Agent: "reviewer", Report: raw}, dir)

	if matches, _ := filepath.Glob(filepath.Join(dir, "*")); len(matches) != 0 {
		t.Fatalf("wrong-perspective verdict was recorded: %v", matches)
	}
}

// A lane that is not a reviewer binds only to its own dispatch row; another
// agent's row does not admit it. (A reviewer-role lane does bind to a sibling
// reviewer's row since hivecommons/hive#15823: see review_head_move_test.go.)
func TestRecordReviewVerdictRejectsWrongAgent(t *testing.T) {
	dir := t.TempDir()
	c := &Client{logger: testLogger()}
	raw := validVerdictJSON(t, "o/r", 1, "correctness", "approve")
	withVerdictDispatchState(t, review.DispatchState{Pending: []review.PendingReview{
		pendingVerdict("o/r", 1, review.PerspectiveCorrectness, "assigned-reviewer"),
	}})

	c.recordReviewVerdict(context.Background(), ReviewRequest{Repo: "o/r", Number: 1, Agent: "docs-writer", Report: raw}, dir)

	if matches, _ := filepath.Glob(filepath.Join(dir, "*")); len(matches) != 0 {
		t.Fatalf("wrong-agent verdict was recorded: %v", matches)
	}
}

func TestRecordReviewVerdictRejectsAuthorSelfApproval(t *testing.T) {
	dir := t.TempDir()
	c := &Client{logger: testLogger()}
	raw := validVerdictJSON(t, "o/r", 1, "correctness", "approve")
	pending := pendingVerdict("o/r", 1, review.PerspectiveCorrectness, "author-agent")
	pending.AuthorAgent = "author-agent"
	withVerdictDispatchState(t, review.DispatchState{Pending: []review.PendingReview{pending}})

	c.recordReviewVerdict(context.Background(), ReviewRequest{Repo: "o/r", Number: 1, Agent: "author-agent", Report: raw}, dir)

	if matches, _ := filepath.Glob(filepath.Join(dir, "*")); len(matches) != 0 {
		t.Fatalf("author self-approval verdict was recorded: %v", matches)
	}
}

func TestRecordReviewVerdictRejectsAuthorSelfApprovalFromAuditTrail(t *testing.T) {
	dir := t.TempDir()
	auditPath := filepath.Join(dir, "audit.jsonl")
	oldAuditPath := reviewVerdictAuditPath
	reviewVerdictAuditPath = auditPath
	t.Cleanup(func() { reviewVerdictAuditPath = oldAuditPath })
	line := `{"ts":"` + time.Now().UTC().Format(time.RFC3339) + `","action":"agent_pr_created","detail":"repo=o/r, number=1, author=hive[bot]","agent":"author-agent"}` + "\n"
	if err := os.WriteFile(auditPath, []byte(line), 0o644); err != nil {
		t.Fatalf("write audit fixture: %v", err)
	}
	c := &Client{logger: testLogger()}
	raw := validVerdictJSON(t, "o/r", 1, "correctness", "approve")
	withVerdictDispatchState(t, review.DispatchState{Pending: []review.PendingReview{
		pendingVerdict("o/r", 1, review.PerspectiveCorrectness, "author-agent"),
	}})

	c.recordReviewVerdict(context.Background(), ReviewRequest{Repo: "o/r", Number: 1, Agent: "author-agent", Report: raw}, dir)

	matches, _ := filepath.Glob(filepath.Join(dir, review.ReviewReportFilePrefix+"*"+review.ReviewReportFileSuffix))
	if len(matches) != 0 {
		t.Fatalf("audit-attributed author self-approval verdict was recorded: %v", matches)
	}
}

func TestAuditAuthorAgentPrefersExactRepoMatch(t *testing.T) {
	dir := t.TempDir()
	auditPath := filepath.Join(dir, "audit.jsonl")
	now := time.Now().UTC().Format(time.RFC3339)
	lines := strings.Join([]string{
		`{"ts":"` + now + `","action":"agent_pr_created","detail":"repo=orgA/repo, number=1","agent":"author-a"}`,
		`{"ts":"` + now + `","action":"agent_pr_created","detail":"repo=orgB/repo, number=1","agent":"author-b"}`,
		`{"ts":"` + now + `","action":"agent_pr_created","detail":"repo=repo, number=2","agent":"bare-author"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(auditPath, []byte(lines), 0o644); err != nil {
		t.Fatalf("write audit fixture: %v", err)
	}
	since := time.Now().UTC().Add(-time.Hour)

	if got := auditAuthorAgentForPR("orgA/repo", 1, auditPath, since); got != "author-a" {
		t.Fatalf("exact repo author = %q, want author-a", got)
	}
	if got := auditAuthorAgentForPR("orgC/repo", 2, auditPath, since); got != "bare-author" {
		t.Fatalf("bare repo author = %q, want bare-author", got)
	}
}

func TestAuditAuthorAgentReadsRotatedCompressedLogs(t *testing.T) {
	dir := t.TempDir()
	auditPath := filepath.Join(dir, "audit.jsonl")
	rotatedPath := auditPath + ".1"
	compressedPath := filepath.Join(dir, "audit-2026-09-19.jsonl.gz")
	now := time.Now().UTC().Format(time.RFC3339)
	if err := os.WriteFile(rotatedPath, []byte(`{"ts":"`+now+`","action":"agent_pr_created","detail":"repo=o/r, number=1","agent":"rotated-author"}`+"\n"), 0o644); err != nil {
		t.Fatalf("write rotated audit fixture: %v", err)
	}
	f, err := os.Create(compressedPath)
	if err != nil {
		t.Fatalf("create gzip audit fixture: %v", err)
	}
	gz := gzip.NewWriter(f)
	if _, err := gz.Write([]byte(`{"ts":"` + now + `","action":"agent_pr_created","detail":"repo=o/r, number=2","agent":"compressed-author"}` + "\n")); err != nil {
		t.Fatalf("write gzip audit fixture: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gzip audit fixture: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close compressed audit fixture: %v", err)
	}
	since := time.Now().UTC().Add(-time.Hour)

	if got := auditAuthorAgentForPR("o/r", 1, auditPath, since); got != "rotated-author" {
		t.Fatalf("rotated audit author = %q, want rotated-author", got)
	}
	if got := auditAuthorAgentForPR("o/r", 2, auditPath, since); got != "compressed-author" {
		t.Fatalf("compressed audit author = %q, want compressed-author", got)
	}
}

// review.Collect fails the entire collection on the first unparseable file, so
// a malformed verdict must never be allowed to land in the dir it scans.
func TestRecordReviewVerdictRejectsMalformed(t *testing.T) {
	dir := t.TempDir()
	c := &Client{logger: testLogger()}

	for name, raw := range map[string]string{
		"not json":       "{{{",
		"empty":          "   ",
		"bad verdict":    strings.Replace(validVerdictJSON(t, "o/r", 1, "correctness", "approve"), `"approve"`, `"merge_it"`, 1),
		"bad perspectve": strings.Replace(validVerdictJSON(t, "o/r", 1, "correctness", "approve"), `"correctness"`, `"vibes"`, 1),
	} {
		c.recordReviewVerdict(context.Background(), ReviewRequest{Repo: "o/r", Number: 1, Report: raw}, dir)
		if matches, _ := filepath.Glob(filepath.Join(dir, "*")); len(matches) != 0 {
			t.Fatalf("%s: malformed verdict was written: %v", name, matches)
		}
	}
	if _, err := review.Collect(dir, review.AggregateOptions{}); err != nil {
		t.Fatalf("Collect must still succeed on the untouched dir: %v", err)
	}
}

// report.Repo is agent-supplied and becomes part of a filename. filepath.Join
// cleans lexically, so an unsanitized "../.." escapes into a sibling directory
// of the metrics dir — create that target first, or the write merely fails for
// want of a directory and the test passes without proving anything.
func TestRecordReviewVerdictDoesNotEscapeDir(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "metrics")
	if err := os.MkdirAll(filepath.Join(dir, "etc", "cron.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "etc", "cron.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	c := &Client{logger: testLogger()}
	evil := "../../etc/cron.d/x"
	raw := validVerdictJSON(t, evil, 1, "correctness", "approve")
	withVerdictDispatchState(t, review.DispatchState{Pending: []review.PendingReview{
		pendingVerdict(evil, 1, review.PerspectiveCorrectness, "reviewer"),
	}})

	c.recordReviewVerdict(context.Background(), ReviewRequest{Repo: evil, Number: 1, Agent: "reviewer", Report: raw}, dir)

	// The only acceptable outcome is a plain file directly inside dir.
	var stray []string
	_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		if filepath.Dir(p) != dir {
			stray = append(stray, p)
		}
		return nil
	})
	if len(stray) != 0 {
		t.Fatalf("verdict escaped the metrics dir: %v", stray)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if !e.IsDir() && strings.Contains(e.Name(), "..") {
			t.Fatalf("unsafe filename written: %q", e.Name())
		}
	}
}

// No verdict supplied is the pre-existing behaviour and must stay a silent
// no-op, not an error or an empty file.
func TestRecordReviewVerdictNoReportIsNoop(t *testing.T) {
	dir := t.TempDir()
	c := &Client{logger: testLogger()}
	c.recordReviewVerdict(context.Background(), ReviewRequest{Repo: "o/r", Number: 1}, dir)
	if matches, _ := filepath.Glob(filepath.Join(dir, "*")); len(matches) != 0 {
		t.Fatalf("no-op wrote files: %v", matches)
	}
}

// Re-reviewing the same PR from the same perspective must overwrite, not
// accumulate: the reports dir is scanned in full on every tick.
func TestRecordReviewVerdictIsIdempotentPerPerspective(t *testing.T) {
	dir := t.TempDir()
	c := &Client{logger: testLogger()}
	req := ReviewRequest{Repo: "o/r", Number: 7, Agent: "reviewer"}
	withVerdictDispatchState(t, review.DispatchState{Pending: []review.PendingReview{
		pendingVerdict("o/r", 7, review.PerspectiveCorrectness, "reviewer"),
	}})

	req.Report = validVerdictJSON(t, "o/r", 7, "correctness", "changes_requested")
	c.recordReviewVerdict(context.Background(), req, dir)
	req.Report = validVerdictJSON(t, "o/r", 7, "correctness", "approve")
	c.recordReviewVerdict(context.Background(), req, dir)

	matches, _ := filepath.Glob(filepath.Join(dir, "*"))
	if len(matches) != 1 {
		t.Fatalf("want 1 report after re-review, got %v", matches)
	}
	artifact, err := review.Collect(dir, review.AggregateOptions{})
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	// The aggregate stays requires_human because a single perspective is never
	// unanimous; what must change is the recorded verdict for THIS perspective.
	if len(artifact.Items) != 1 || artifact.Items[0].Perspectives["correctness"] != review.VerdictApprove {
		t.Fatalf("latest verdict did not win: %+v", artifact.Items)
	}
}

// record_verdict must be accepted by the request shape validator. If it is
// rejected there the file is quarantined as ".bad" and the verdict is lost —
// which is the exact failure this event exists to prevent.
func TestRecordVerdictEventPassesShapeValidation(t *testing.T) {
	dir := t.TempDir()
	// Keep the accepted verdict off the host's real data dir.
	prevReportDir := review.DefaultReportDir
	review.DefaultReportDir = t.TempDir()
	defer func() { review.DefaultReportDir = prevReportDir }()
	raw := validVerdictJSON(t, "o/r", 5, "correctness", "approve")
	withVerdictDispatchState(t, review.DispatchState{Pending: []review.PendingReview{
		pendingVerdict("o/r", 5, review.PerspectiveCorrectness, "reviewer"),
	}})

	for name, tc := range map[string]struct {
		req     ReviewRequest
		wantBad bool
	}{
		"verdict only":   {ReviewRequest{Repo: "o/r", Number: 5, Event: ReviewEventRecordVerdict, Report: raw, Agent: "reviewer"}, false},
		"missing report": {ReviewRequest{Repo: "o/r", Number: 5, Event: ReviewEventRecordVerdict, Agent: "reviewer"}, true},
		"unknown event":  {ReviewRequest{Repo: "o/r", Number: 5, Event: "merge_it", Report: raw, Agent: "reviewer"}, true},
	} {
		path, err := WriteReviewRequest(dir, tc.req)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		c := &Client{logger: testLogger(), reviewAuthz: func(string, int) error { return nil }}
		reviewRequestDirForTest = dir
		c.ProcessReviewRequestsOnce(t.Context())
		_, badErr := os.Stat(path + ".bad")
		gotBad := badErr == nil
		if gotBad != tc.wantBad {
			t.Fatalf("%s: quarantined=%v want %v", name, gotBad, tc.wantBad)
		}
		os.Remove(path)
		os.Remove(path + ".bad")
	}
	reviewRequestDirForTest = ""
}

// A replica is review-capable when its base is a reviewer, so the
// dispatch-less path must refuse a verdict from any lane of the authoring
// family: alpha-2 may not approve a PR alpha opened (hivecommons/hive#13558).
func TestAdvisoryVerdictRejectsSiblingReplicaOfAuthor(t *testing.T) {
	dir := t.TempDir()
	auditPath := filepath.Join(dir, "audit.jsonl")
	oldAuditPath := reviewVerdictAuditPath
	reviewVerdictAuditPath = auditPath
	t.Cleanup(func() { reviewVerdictAuditPath = oldAuditPath })
	line := `{"ts":"` + time.Now().UTC().Format(time.RFC3339) + `","action":"agent_pr_created","detail":"repo=o/r, number=1, author=hive[bot]","agent":"alpha"}` + "\n"
	if err := os.WriteFile(auditPath, []byte(line), 0o644); err != nil {
		t.Fatalf("write audit fixture: %v", err)
	}
	bases := map[string]string{"alpha-2": "alpha"}
	c := &Client{logger: testLogger(), reviewerAgent: func(string) bool { return true }}
	c.SetAgentBaseFunc(func(agent string) string {
		if base, ok := bases[agent]; ok {
			return base
		}
		return agent
	})
	report := review.PerspectiveReport{Repo: "o/r", Number: 1, Perspective: review.PerspectiveCorrectness, HeadSHA: "abc123"}

	if auth := c.advisoryVerdictAuthorized(report, ReviewRequest{Repo: "o/r", Number: 1, Agent: "alpha-2"}); auth.OK || auth.Reason != "author_self_approval" {
		t.Fatalf("alpha-2 on alpha-authored PR: ok=%v reason=%q, want rejected author_self_approval", auth.OK, auth.Reason)
	}
	if auth := c.advisoryVerdictAuthorized(report, ReviewRequest{Repo: "o/r", Number: 1, Agent: "beta"}); !auth.OK {
		t.Fatalf("beta on alpha-authored PR rejected: %q", auth.Reason)
	}

	reportDir := filepath.Join(dir, "reports")
	withVerdictDispatchState(t, review.DispatchState{})
	c.recordReviewVerdict(context.Background(), ReviewRequest{Repo: "o/r", Number: 1, Agent: "alpha-2", Report: validVerdictJSONWithHead(t, "o/r", 1, "correctness", "approve", "abc123")}, reportDir)
	if matches, _ := filepath.Glob(filepath.Join(reportDir, "*")); len(matches) != 0 {
		t.Fatalf("sibling-replica self-approval verdict was recorded: %v", matches)
	}
}

func TestLogVerdictDispatchRefusalLevel(t *testing.T) {
	tests := []struct {
		reason    string
		wantLevel string
	}{
		{"author_self_approval", "level=INFO"},
		{"missing_head_sha_without_dispatch", "level=INFO"},
		{"non_reviewer_without_dispatch", "level=WARN"},
		{"dispatch_state_unavailable", "level=WARN"},
	}
	for _, tt := range tests {
		t.Run(tt.reason, func(t *testing.T) {
			var logBuf bytes.Buffer
			c := &Client{logger: slog.New(slog.NewTextHandler(&logBuf, nil))}
			c.logVerdictDispatchRefusal(context.Background(), ReviewRequest{Repo: "o/r", Number: 1, Agent: "reviewer"}, review.PerspectiveReport{}, tt.reason)
			if !strings.Contains(logBuf.String(), tt.wantLevel) {
				t.Fatalf("log = %q, want %s", logBuf.String(), tt.wantLevel)
			}
		})
	}
}

func TestRecordReviewVerdictStampsAttributionVersions(t *testing.T) {
	cases := []struct {
		name        string
		meta        InvocationMeta
		wantHarness string
	}{
		{
			name: "tool preferred over backend",
			meta: InvocationMeta{
				Agent:       "reviewer",
				Backend:     "claude",
				Model:       "claude-opus-5",
				Tool:        "claude-cli",
				ToolVersion: "2.1.337",
				HiveVersion: "v6.1.0",
			},
			wantHarness: "claude-cli",
		},
		{
			name: "backend fallback when tool empty",
			meta: InvocationMeta{
				Agent:       "reviewer",
				Backend:     "codex",
				Model:       "gpt-5.4",
				ToolVersion: "0.42.0",
				HiveVersion: "v6.1.0",
			},
			wantHarness: "codex",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			c := &Client{logger: testLogger()}
			c.SetAttributionHooks(AttributionHooks{
				Resolve: func(string) InvocationMeta { return tc.meta },
			})
			pending := pendingVerdict("o/r", 1, review.PerspectiveCorrectness, "reviewer")
			pending.HeadSHA = "abc123"
			withVerdictDispatchState(t, review.DispatchState{Pending: []review.PendingReview{pending}})

			raw := validVerdictJSON(t, "o/r", 1, "correctness", "approve")
			if recorded := c.recordReviewVerdict(context.Background(), ReviewRequest{Repo: "o/r", Number: 1, Agent: "reviewer", Report: raw}, dir); len(recorded) != 1 {
				t.Fatalf("recordReviewVerdict recorded %d reports, want 1", len(recorded))
			}
			matches, err := filepath.Glob(filepath.Join(dir, review.ReviewReportFilePrefix+"*"+review.ReviewReportFileSuffix))
			if err != nil || len(matches) != 1 {
				t.Fatalf("matches = %v, err = %v", matches, err)
			}
			data, err := os.ReadFile(matches[0])
			if err != nil {
				t.Fatalf("read verdict: %v", err)
			}
			var got review.PerspectiveReport
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatalf("unmarshal verdict: %v", err)
			}
			if got.ReviewModel != tc.meta.Model || got.HarnessName != tc.wantHarness ||
				got.HarnessVersion != tc.meta.ToolVersion || got.HiveVersion != tc.meta.HiveVersion {
				t.Fatalf("stamped report = (%q, %q, %q, %q), want (%q, %q, %q, %q)",
					got.ReviewModel, got.HarnessName, got.HarnessVersion, got.HiveVersion,
					tc.meta.Model, tc.wantHarness, tc.meta.ToolVersion, tc.meta.HiveVersion)
			}
		})
	}
}
