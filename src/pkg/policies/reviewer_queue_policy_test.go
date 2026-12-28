package policies

import (
	"strings"
	"testing"
)

// TestReviewerQueuePolicyShips guards the failure that motivated shipping this
// template: the reviewer's only policy files lived on a single spoke's PVC
// (/data/policies), nothing in the repo referenced them, and the agent was
// configured to the stale "Advisory Mode" copy which told it that it had no
// GitHub write access and must not comment — while the kick built by
// pkg/review/prompts.go simultaneously ordered it to post a comment. The agent
// received both instructions in one context for hours.
func TestReviewerQueuePolicyShips(t *testing.T) {
	data, err := DefaultPolicies.ReadFile("defaults/reviewer-queue.md")
	if err != nil {
		t.Fatalf("reviewer-queue.md must ship as an embedded default: %v", err)
	}
	body := string(data)

	for _, want := range []string{"${GH_AUTH}", "${KNOWLEDGE}"} {
		if !strings.Contains(body, want) {
			t.Errorf("reviewer-queue.md is missing the %s placeholder", want)
		}
	}

	// The template must agree with the relay it is told to use: pkg/review
	// builds a kick that permits only --comment, and the review request
	// watcher submits it under the App installation.
	if !strings.Contains(body, "hive-review") {
		t.Error("reviewer-queue.md must direct publishing through the hive-review relay")
	}
	if !strings.Contains(body, "COMMENT") {
		t.Error("reviewer-queue.md must name the COMMENT event as its product")
	}

	// The kick built by pkg/review/prompts.go demands a structured JSON
	// verdict ("Return exactly one JSON object ... Allowed verdicts: approve,
	// changes_requested, requires_human, reject") in the same context as this
	// policy. A policy that describes the verdict as superseded suppresses the
	// artifact the routing chain runs on: verdicts feed review.Collect into
	// review-verdicts.json, which drives the aggregate, the fix dispatch, and
	// finally the requires_human holds that applyHumanDecisionLabels turns
	// into a triage label. With the verdict dropped, that chain is starved
	// from its head and no pull request is ever routed to a human.
	for _, want := range []string{
		"requires_human",
		"changes_requested",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("reviewer-queue.md must name the %q verdict the kick requires", want)
		}
	}
	for _, banned := range []string{
		"Your verdict was computed and discarded",
		"nothing ever read it",
	} {
		if strings.Contains(body, banned) {
			t.Errorf("reviewer-queue.md tells the agent its verdict is pointless (%q) while the kick requires one", banned)
		}
	}

	// Naming the verdict is not enough — the policy must say how to DELIVER it.
	// The original text said the verdict was "returned in your kick output",
	// which is nowhere: the agent cannot write the hive's metrics dir, so a
	// verdict that is merely printed is discarded. Measured on a live spoke:
	// 117 reviews posted, review-verdicts.json still empty, zero PRs routed.
	for _, want := range []string{
		"--verdict-file",
		"--record-verdict",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("reviewer-queue.md never tells the agent to deliver its verdict with %q; printing it delivers nothing", want)
		}
	}
	if strings.Contains(body, "returned in your kick output") {
		t.Error("reviewer-queue.md still claims the verdict is delivered by returning it in kick output; it is not read from there")
	}

	if !strings.Contains(body, "Text of the form `<redacted:…>` marks a place where a secret-shaped literal was masked before you saw it.") {
		t.Error("reviewer-queue.md must explain typed redaction markers to prevent reasoning about masked code")
	}

	// It must not re-acquire the contradictions of the advisory copy.
	for _, banned := range []string{
		"no GitHub write access",
		"not get the PR body",
		"do not wake on a schedule",
	} {
		if strings.Contains(body, banned) {
			t.Errorf("reviewer-queue.md contains stale advisory-mode claim %q", banned)
		}
	}
}

// The policy must carry the verdict schema itself and the skip rule for PRs
// already judged at their current head. Without the first the reviewer
// invented a four-key shape every verdict of which was rejected; without the
// second it re-commented the same PR on every kick.
func TestReviewerQueuePolicy_SchemaAndSkipRule(t *testing.T) {
	data, err := DefaultPolicies.ReadFile("defaults/reviewer-queue.md")
	if err != nil {
		t.Fatal(err)
	}
	body := string(data)
	for _, want := range []string{
		`"lane":"review-swarm"`,
		`"kind":"review"`,
		`"perspective":"correctness"`,
		`"prs_opened":[]`,
		`"beads_filed":[]`,
		"[hive-reviewed:",
		"${REVIEW_PERSPECTIVES}",
		"one object per perspective below",
		"every perspective,\nevery time",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("reviewer-queue.md must contain %q", want)
		}
	}
	if strings.Contains(body, "Your kick names the exact schema") {
		t.Error("reviewer-queue.md still defers the schema to a kick that never carried it")
	}
	// "A whole-PR judgement is `correctness`" is what produced single-object
	// verdicts on clean PRs; the template must not offer that shortcut.
	if strings.Contains(body, "whole-PR judgement is") {
		t.Error("reviewer-queue.md still invites a single-perspective verdict for the whole PR")
	}
}

// The per-kick budget (40 tool calls, 8 comments) was sized for depth on a few
// PRs, so one XL/XXL diff consumed a whole kick while small PRs queued behind
// it: 3 verdicts in 7 hours against 12 arrivals in 6.5 (#22902). The policy
// must name which PRs get a breadth review, keep the full treatment for trust,
// security, verify, workflow and policy surfaces, and tell the reviewer to
// cover breadth PRs before spending the rest of the kick on one large PR.
func TestReviewerQueuePolicy_BreadthReviewRule(t *testing.T) {
	data, err := DefaultPolicies.ReadFile("defaults/reviewer-queue.md")
	if err != nil {
		t.Fatal(err)
	}
	body := string(data)
	budget := body[strings.Index(body, "## Budget"):]
	if end := strings.Index(budget, "## What NOT to do"); end > 0 {
		budget = budget[:end]
	}
	for _, want := range []string{
		"### Breadth review versus full review",
		"**Breadth review** applies only when **all** of these hold",
		"only docs",
		"only tests",
		"trust, security, verify, workflow or policy surface",
		"**verdict plus a single short comment**",
		"No per-perspective treatment",
		"one object per perspective",
		"Cover several breadth PRs first",
		"then spend the remaining budget on **one** full review",
	} {
		if !strings.Contains(budget, want) {
			t.Errorf("reviewer-queue.md Budget section must contain %q (#22902)", want)
		}
	}
}

// Only out-of-hive reviewer workers have hive-pr-read.sh, and the endpoint
// behind it refuses an in-hive agent. A policy that names the helper as the
// only path sent the in-hive reviewer looking for the script and then for a
// token, and trajectory review paused the lane (#27717).
func TestReviewerQueuePolicy_ReadsWithoutPRReadHelper(t *testing.T) {
	data, err := DefaultPolicies.ReadFile("defaults/reviewer-queue.md")
	if err != nil {
		t.Fatal(err)
	}
	body := string(data)
	for _, want := range []string{
		"command -v hive-pr-read.sh",
		"hive-gh pr diff <N> --repo <owner/repo>",
		"hive-gh pr checks <N> --repo <owner/repo>",
		"hive-gh pr view <N> --repo <owner/repo> --json title,author,baseRefName,headRefOid,files\n",
		"Do NOT search the filesystem for the helper",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("reviewer-queue.md must contain %q (#27717)", want)
		}
	}
	if strings.Contains(body, "`bin/hive-pr-read.sh") {
		t.Error("reviewer-queue.md names hive-pr-read.sh by a repository path the in-hive reviewer does not have (#27717)")
	}
}
