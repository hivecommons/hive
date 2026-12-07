package dashboard

import (
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

const (
	defaultStaleDays = 14
	hoursPerDay      = 24
	// goodFirstIssueLabel mirrors gfi.Label (asserted equal in gfi_test.go);
	// kept local so pkg/dashboard does not import pkg/gfi.
	goodFirstIssueLabel = "good first issue"
)

// needsDecisionLabel is the issue park signal (hivecommons/hive#12683): the
// issue stage label itself, stage/045-needs-decision. prNeedsDecisionLabel
// is the PR parking stage, stage/085-needs-decision (on an issue, the
// pre-045 spelling). The retired `needs-decision` word stays recognised in
// the band and signal checks until the reconciler has migrated it.
const (
	needsDecisionLabel   = github.NeedsDecisionStageLabel
	prNeedsDecisionLabel = github.PRNeedsDecisionStageLabel
)

// labelsNeedDecision reports whether a lower-cased label set says a human
// decision is owed.
func labelsNeedDecision(labels map[string]bool) bool {
	return labels[needsDecisionLabel] || labels[prNeedsDecisionLabel] || labels["needs-decision"] || labels["2-discussing"]
}

var (
	defaultIssueWaitingLabels = []string{"blocked", needsDecisionLabel, prNeedsDecisionLabel, "needs-decision", "2-discussing", "Epic", "needs-human", "needs-triage"}
	// The retired `🐝 covered by PR` / `hive/covered-by-pr` spellings stay
	// here for one migration cycle (hivecommons/hive#12436); their stage
	// successor, stage/040-covered-by-pr and every PR stage past it, is
	// matched structurally by issueStageCovered.
	defaultIssueDoneLabels = []string{"hive/already-done", "🐝 covered by PR", "hive/covered-by-pr", "hive/likely-done"}
	prHumanGateLabels      = []string{"needs-human", prNeedsDecisionLabel, "needs-decision", "2-discussing"}
	issueBandOrder         = []string{"ready", "in-progress", "agent-filed", "waiting", "done"}
	prBandOrder            = []string{"waiting", "eligible", "blocked", "in-review", "open", "draft"}
	holdLabelSpellings     = []string{"hold", "on-hold", "hold/review"}
)

type Signal struct {
	Glyph string `json:"glyph,omitempty"`
	Role  string `json:"role,omitempty"`
	Label string `json:"label"`
}

type IssueBandInfo struct {
	Band         string `json:"band"`
	Role         string `json:"role,omitempty"`
	Acknowledged bool   `json:"acknowledged"`
	Held         bool   `json:"held"`
	HoldReason   string `json:"hold_reason,omitempty"`
	Stale        bool   `json:"stale"`
	// LabelPriority is the resolved label priority (urgent/high/medium/
	// low) that ranks the issue inside tier 0 via
	// governor.labels.priority (hivecommons/hive#22215); empty when the
	// issue carries no ranked label. Named label_priority, not priority,
	// because overviewStatusIssue embeds github.Issue too and its native
	// worksource priority already owns the "priority" JSON key.
	LabelPriority string   `json:"label_priority,omitempty"`
	Signals       []Signal `json:"signals"`
}

type PRBandInfo struct {
	Band       string   `json:"band"`
	Role       string   `json:"role,omitempty"`
	Held       bool     `json:"held"`
	HoldReason string   `json:"hold_reason,omitempty"`
	Stale      bool     `json:"stale"`
	Signals    []Signal `json:"signals"`
	// WaitingForYou is set when a held PR already carries a trusted human
	// approval at its current head: nothing is left for an agent, and the
	// text names the hold label the operator removes to let it continue
	// (hivecommons/hive#20452).
	WaitingForYou string `json:"waiting_for_you,omitempty"`
}

type BandSpec struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Short string `json:"short,omitempty"`
	Rule  string `json:"rule"`
	Count int    `json:"count"`
}

type normalizedIssueBandConfig struct {
	WaitingLabels []string
	DoneLabels    []string
	StaleDays     int
}

func normalizeIssueBandsConfig(cfg config.DashboardIssueBandsConfig) normalizedIssueBandConfig {
	staleDays := cfg.StaleDays
	if staleDays <= 0 {
		staleDays = defaultStaleDays
	}
	return normalizedIssueBandConfig{
		WaitingLabels: uniqueLabels(cfg.WaitingLabels, defaultIssueWaitingLabels),
		DoneLabels:    uniqueLabels(cfg.DoneLabels, defaultIssueDoneLabels),
		StaleDays:     staleDays,
	}
}

func uniqueLabels(labels, fallback []string) []string {
	source := labels
	if len(source) == 0 {
		source = fallback
	}
	out := make([]string, 0, len(source))
	seen := map[string]bool{}
	for _, label := range source {
		trimmed := strings.TrimSpace(label)
		if trimmed == "" {
			continue
		}
		key := strings.ToLower(trimmed)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, trimmed)
	}
	return out
}

func IssueBand(issue github.Issue, held bool, cfg config.DashboardIssueBandsConfig, now time.Time, selfAuthorizationHoldActive ...func(string) bool) IssueBandInfo {
	norm := normalizeIssueBandsConfig(cfg)
	labels := labelSet(issue.Labels)
	role := issueAgentRole(issue.Labels)
	acknowledged := issue.HumanAcknowledged || labels["approved-direction"]
	linked := issueLinkedPRState(issue)
	done := hasAnyLabel(labels, norm.DoneLabels) || linked.merged || issueStageCovered(issue.Labels)
	waiting := hasAnyLabel(labels, norm.WaitingLabels)
	inProgress := len(issue.Assignees) > 0 || issueClaimed(issue.Labels) || linked.open
	selfAuthorizationHeld := true
	if len(selfAuthorizationHoldActive) > 0 && selfAuthorizationHoldActive[0] != nil {
		selfAuthorizationHeld = selfAuthorizationHoldActive[0](issue.Repo)
	}
	agentFiled := role != "" && !acknowledged && selfAuthorizationHeld

	band := "ready"
	switch {
	case done:
		band = "done"
	case waiting:
		band = "waiting"
	case inProgress:
		band = "in-progress"
	case agentFiled:
		band = "agent-filed"
	}

	signals := make([]Signal, 0)
	if labels["blocked"] {
		signals = append(signals, Signal{Glyph: "⛔", Label: "blocked"})
	}
	if labelsNeedDecision(labels) {
		signals = append(signals, Signal{Glyph: "❓", Label: "needs decision"})
	}
	if labels["needs-human"] {
		signals = append(signals, Signal{Glyph: "⚠", Label: "needs human review"})
	}
	if labels["epic"] {
		signals = append(signals, Signal{Glyph: "◆", Label: "epic"})
	}
	if labels[goodFirstIssueLabel] {
		signals = append(signals, Signal{Glyph: "🌱", Label: "good first issue — curated for new contributors"})
	}
	if inProgress {
		signals = append(signals, Signal{Glyph: "👤", Label: "assigned or claimed"})
	}
	if linked.open {
		signals = append(signals, Signal{Glyph: "🔗", Label: "open PR references this issue"})
	}
	if done {
		label := "already done"
		if linked.merged {
			label = "merged PR references this issue"
		}
		signals = append(signals, Signal{Glyph: "✓", Label: label})
	}
	if cc := issue.ClaimContext; cc != nil && cc.Decision == github.ClaimDecisionReopenedAfterMerge {
		signals = append(signals, Signal{Glyph: "↺", Label: fmt.Sprintf("reopened after PR #%d merged; re-queued for work", cc.PRNumber)})
	}
	if role != "" {
		ack := ", not yet acknowledged"
		if acknowledged {
			ack = ", acknowledged by a human"
		}
		signals = append(signals, Signal{Role: role, Label: "agent-filed by " + role + ack})
	}
	stale := issueStale(issue.CreatedAt, issue.UpdatedAt, norm.StaleDays, now)
	if stale {
		signals = append(signals, Signal{Glyph: "🕒", Label: fmt.Sprintf("stale: no activity > %dd", norm.StaleDays)})
	}
	return IssueBandInfo{Band: band, Role: role, Acknowledged: acknowledged, Held: held, HoldReason: heldReason(issue.Labels, false, ""), Stale: stale, LabelPriority: github.ActionableIssuePriority(issue), Signals: signals}
}

type linkedPRState struct{ open, merged bool }

func issueLinkedPRState(github.Issue) linkedPRState { return linkedPRState{} }

func PRBand(pr github.PullRequest, held bool, cfg config.DashboardIssueBandsConfig, now time.Time) PRBandInfo {
	return prBand(pr, nil, held, cfg, now, github.AutoMergeQueuedLabel, "")
}

func prBand(pr github.PullRequest, verdict *github.MergeVerdict, held bool, cfg config.DashboardIssueBandsConfig, now time.Time, autoMergeLabel, hiveID string) PRBandInfo {
	norm := normalizeIssueBandsConfig(cfg)
	labels := labelSet(pr.Labels)
	role := prAgentRole(pr)
	review := prGitHubReview(pr)
	waiting := held || hasAnyLabel(labels, append(append([]string{}, prHumanGateLabels...), norm.WaitingLabels...)) || len(holdLabels(pr.Labels, hiveID)) > 0
	ciFailing := prCIFailing(pr)
	// Red CI outranks the queued label: a queued PR with red CI is blocked,
	// not merge-eligible (hivecommons/hive#20361). An eligible sweep verdict
	// still wins, because the sweep returns eligible for a PR red only on
	// non-required checks and merges it.
	eligible := (verdict != nil && verdict.State == github.MergeVerdictEligible) || (prQueued(labels, autoMergeLabel) && !ciFailing)
	blocked := (verdict != nil && verdict.State == github.MergeVerdictBlocked) || pr.Mergeable == github.MergeableNo || ciFailing
	inReview := (verdict != nil && verdict.State == github.MergeVerdictOutstanding) || pr.ReviewURL != "" || review != nil

	band := "open"
	switch {
	case waiting:
		band = "waiting"
	case eligible:
		band = "eligible"
	case blocked:
		band = "blocked"
	case inReview:
		band = "in-review"
	case pr.Draft:
		band = "draft"
	}

	signals := make([]Signal, 0)
	if role != "" {
		signals = append(signals, Signal{Role: role, Label: "agent-authored by " + role})
	}
	if labels["needs-human"] {
		reason := "needs human review"
		if pr.ReporterTrustReason != "" {
			reason = pr.ReporterTrustReason
		}
		signals = append(signals, Signal{Glyph: "⚠", Label: reason})
	}
	if labelsNeedDecision(labels) {
		signals = append(signals, Signal{Glyph: "❓", Label: "needs decision"})
	}
	if held || len(holdLabels(pr.Labels, hiveID)) > 0 {
		signals = append(signals, Signal{Glyph: "⏸", Label: "held"})
	}
	waitingForYou := prHeldApprovedAtHead(pr, held, hiveID)
	if waitingForYou != "" {
		signals = append(signals, Signal{Glyph: "🙋", Label: waitingForYou})
	}
	if eligible {
		label := "merge-eligible"
		if prQueued(labels, autoMergeLabel) {
			label = "queued or merge-eligible"
		}
		signals = append(signals, Signal{Glyph: "✓", Label: label})
	}
	if inReview {
		signals = append(signals, Signal{Glyph: "◐", Label: "in review or outstanding"})
	}
	if review != nil {
		signals = append(signals, Signal{Glyph: review.glyph, Label: review.label})
	}
	if requested := prRequestedReviews(pr); len(requested) > 0 {
		signals = append(signals, Signal{Glyph: "👥", Label: "review requested from " + strings.Join(requested, ", ")})
	}
	if total, label := prConversation(pr); total > 0 {
		signals = append(signals, Signal{Glyph: fmt.Sprintf("🗨 %d", total), Label: label})
	}
	if prCIFailing(pr) {
		checks := strings.Join(pr.FailingChecks, ", ")
		if checks == "" {
			checks = "check failure"
		}
		signals = append(signals, Signal{Glyph: "✗ CI", Label: "failing CI: " + checks})
	}
	if pr.Mergeable == github.MergeableNo {
		label := "not mergeable"
		if pr.MergeableState != "" {
			label += ": " + pr.MergeableState
		}
		signals = append(signals, Signal{Glyph: "⑂", Label: label})
	}
	if prQueued(labels, autoMergeLabel) {
		signals = append(signals, Signal{Glyph: "🔀", Label: "queued for auto-merge"})
	}
	stale := issueStale(pr.CreatedAt, pr.UpdatedAt, norm.StaleDays, now)
	if stale {
		signals = append(signals, Signal{Glyph: "🕒", Label: fmt.Sprintf("stale: no activity > %dd", norm.StaleDays)})
	}
	return PRBandInfo{Band: band, Role: role, Held: held, HoldReason: heldReason(pr.Labels, pr.HiveAttributed, hiveID, pr.ReporterTrustReason), Stale: stale, Signals: signals, WaitingForYou: waitingForYou}
}

// prHeldApprovedAtHead returns the "waiting for you" text for a held PR whose
// latest trusted human review is an approval submitted against the PR's
// current head, or "" otherwise (hivecommons/hive#20452). The hold guard
// does not read reviews, so such a PR stays held until a person removes the
// hold label; without this the dashboard shows it only as held. The review
// facts are trusted-human only (bots, the hive's own logins and untrusted
// associations never set them), and an approval at an older head does not
// count, because the hold may be guarding the commits pushed after it. A
// standing change request from any reviewer also suppresses it: the approval
// does not settle an open objection, so lifting the hold is not yet advised.
func prHeldApprovedAtHead(pr github.PullRequest, held bool, hiveID string) string {
	labels := holdLabels(pr.Labels, hiveID)
	if !held && len(labels) == 0 {
		return ""
	}
	f := pr.Protection
	if f == nil || f.LatestHumanReviewState != github.ReviewDecisionApproved || len(f.ChangesRequestedBy) > 0 {
		return ""
	}
	head := strings.TrimSpace(pr.HeadSHA)
	commit := strings.TrimSpace(f.LatestHumanReviewCommit)
	if head == "" || commit == "" || !strings.EqualFold(head, commit) {
		return ""
	}
	who := "a maintainer"
	if login := strings.TrimSpace(f.LatestHumanReviewBy); login != "" {
		who = "@" + login
	}
	action := "release the hold from the dashboard"
	if len(labels) > 0 {
		quoted := make([]string, 0, len(labels))
		for _, label := range labels {
			quoted = append(quoted, "`"+label+"`")
		}
		action = "remove " + strings.Join(quoted, ", ") + " (or release the hold from the dashboard)"
	}
	return "waiting for you: approved by " + who + " at the current head; " + action + " to let it merge"
}

type prReviewInfo struct{ glyph, label string }

func prGitHubReview(pr github.PullRequest) *prReviewInfo {
	if pr.Protection == nil {
		return nil
	}
	changes := pr.Protection.ChangesRequestedBy
	approvals := pr.Protection.ApprovalsGiven
	who := ""
	if len(changes) > 0 {
		prefixed := make([]string, 0, len(changes))
		for _, login := range changes {
			prefixed = append(prefixed, "@"+login)
		}
		who = " by " + strings.Join(prefixed, ", ")
	}
	given := ""
	if approvals > 0 {
		given = fmt.Sprintf("%d approval", approvals)
		if approvals != 1 {
			given += "s"
		}
	}
	switch strings.ToUpper(string(pr.Protection.ReviewDecision)) {
	case "APPROVED":
		label := "approved on GitHub"
		if given != "" {
			label += " (" + given + ")"
		}
		return &prReviewInfo{glyph: "👍", label: label}
	case "CHANGES_REQUESTED":
		if addressed := stageTrackerChangesAddressedBy(pr); len(addressed) > 0 {
			return &prReviewInfo{glyph: "🔁", label: changesAddressedWord + who}
		}
		return &prReviewInfo{glyph: "👎", label: "changes requested" + who}
	case "REVIEW_REQUIRED":
		label := "approving review required by branch protection"
		if given != "" {
			label += " (" + given + " given)"
		}
		return &prReviewInfo{glyph: "👀", label: label}
	}
	if len(changes) > 0 {
		return &prReviewInfo{glyph: "👎", label: "changes requested" + who + " — no review decision from GitHub"}
	}
	if approvals > 0 {
		return &prReviewInfo{glyph: "👍", label: given + " on GitHub — no review decision"}
	}
	return nil
}

func IssueBandSpecs(cfg config.DashboardIssueBandsConfig) []BandSpec {
	out := make([]BandSpec, 0, len(issueBandOrder))
	for _, key := range issueBandOrder {
		out = append(out, issueBandSpec(key, cfg))
	}
	return out
}

func PRBandSpecs(cfg config.DashboardIssueBandsConfig) []BandSpec {
	out := make([]BandSpec, 0, len(prBandOrder))
	for _, key := range prBandOrder {
		out = append(out, prBandSpec(key, cfg))
	}
	return out
}

func issueBandSpec(key string, cfg config.DashboardIssueBandsConfig) BandSpec {
	norm := normalizeIssueBandsConfig(cfg)
	switch key {
	case "in-progress":
		return BandSpec{Key: key, Label: "Claimed", Short: "claimed", Rule: "assigned or claimed by an agent — nothing needed unless it stalls"}
	case "agent-filed":
		return BandSpec{Key: key, Label: "Needs triage", Short: "triage", Rule: "filed by an agent (agent/<role> label) with no approved-direction label, no human assignee, and self-authorization hold is on for the repo (ACMM < 6 or github.self_authorization_hold=true) — add the label, assign a human, or close it. A human comment also acknowledges for #5117 but is not in the snapshot, so a commented-on proposal still shows here"}
	case "waiting":
		return BandSpec{Key: key, Label: "Needs human", Short: "needs human", Rule: "labelled " + strings.Join(norm.WaitingLabels, ", ") + " — a human must unblock or decide before agents continue"}
	case "done":
		return BandSpec{Key: key, Label: "Confirm & close", Short: "close?", Rule: "an agent applied " + strings.Join(norm.DoneLabels, ", ") + " — verify the work landed and close the issue"}
	default:
		return BandSpec{Key: "ready", Label: "Unclaimed", Short: "unclaimed", Rule: "no other band matched — nobody is assigned, nothing claimed it, and no human gate applies; this does not by itself mean agents will pick it up"}
	}
}

func prBandSpec(key string, cfg config.DashboardIssueBandsConfig) BandSpec {
	norm := normalizeIssueBandsConfig(cfg)
	switch key {
	case "waiting":
		labels := uniqueLowerLabels(append(append([]string{}, prHumanGateLabels...), norm.WaitingLabels...))
		return BandSpec{Key: key, Label: "Needs human", Rule: "held, or labelled " + strings.Join(labels, ", ") + " — a human must review, decide, or release the hold before automation continues"}
	case "eligible":
		return BandSpec{Key: key, Label: "Merge-eligible", Rule: "sweep verdict eligible, or queued for Hive auto-merge with CI not failing; nothing needed, it merges once CI is green"}
	case "blocked":
		return BandSpec{Key: key, Label: "Blocked", Rule: "blocked sweep verdict, merge conflicts, or failing CI — read the verdict, rebase, or fix the checks"}
	case "in-review":
		return BandSpec{Key: key, Label: "In review", Rule: "outstanding sweep verdict, a Hive review posted, or a GitHub review decision — nothing needed until the review resolves"}
	case "draft":
		return BandSpec{Key: key, Label: "Draft", Rule: "draft on GitHub — nothing needed until it is marked ready for review"}
	default:
		return BandSpec{Key: "open", Label: "Open", Rule: "no verdict, review, hold, or draft flag yet — an ordinary open PR"}
	}
}

func uniqueLowerLabels(labels []string) []string {
	out := make([]string, 0, len(labels))
	seen := map[string]bool{}
	for _, label := range labels {
		lower := strings.ToLower(strings.TrimSpace(label))
		if lower == "" || seen[lower] {
			continue
		}
		seen[lower] = true
		out = append(out, lower)
	}
	return out
}

func labelSet(labels []string) map[string]bool {
	out := make(map[string]bool, len(labels))
	for _, label := range labels {
		out[strings.ToLower(label)] = true
	}
	return out
}

func hasAnyLabel(set map[string]bool, labels []string) bool {
	for _, label := range labels {
		if set[strings.ToLower(label)] {
			return true
		}
	}
	return false
}

func issueAgentRole(labels []string) string {
	for _, label := range labels {
		if strings.HasPrefix(strings.ToLower(label), "agent/") {
			parts := strings.SplitN(label, "/", 2)
			if len(parts) == 2 {
				return strings.TrimSpace(parts[1])
			}
		}
	}
	return ""
}

// Stage-family ordinals the band logic needs (hivecommons/hive#12436). The
// numbers are the `stage/NNN-` prefix of the labels pkg/stagelabels emits;
// bands_inprogress_test.go pins them to that table so pkg/dashboard does not
// import the package.
const (
	stageNumberClaimed      = 20
	stageNumberPRInProgress = 30
	stageNumberCoveredByPR  = 40
	stageLabelPrefix        = "stage/"
)

// stageNumber returns the ordinal of a `stage/NNN-slug` label, or 0 for any
// other label (including the health markers stage/stalled|regressed).
func stageNumber(label string) int {
	rest, ok := strings.CutPrefix(strings.ToLower(strings.TrimSpace(label)), stageLabelPrefix)
	if !ok {
		return 0
	}
	digits, _, found := strings.Cut(rest, "-")
	if !found || digits == "" {
		return 0
	}
	n := 0
	for _, r := range digits {
		if r < '0' || r > '9' {
			return 0
		}
		n = n*10 + int(r-'0')
	}
	return n
}

// issueStageCovered reports whether the issue carries stage/040-covered-by-pr
// (or, until the reconciler's next pass, a PR stage an older build mirrored
// past it) — the stage successor of the retired covered-by-PR labels, so the
// issue files under "done" the same way.
func issueStageCovered(labels []string) bool {
	for _, label := range labels {
		if stageNumber(label) >= stageNumberCoveredByPR {
			return true
		}
	}
	return false
}

// issueClaimed reports whether labels say someone holds the issue: the
// stage/020-claimed and stage/030-pr-in-progress stages, the
// `hive/claimed-by-<who>` modifier, or (migration cycle only) the retired
// `claimed` / `hive/in-progress` labels.
func issueClaimed(labels []string) bool {
	for _, label := range labels {
		lower := strings.ToLower(label)
		if lower == claims.LegacyLabelClaimed || lower == claims.LegacyLabelInProgress || strings.HasPrefix(lower, "hive/claimed-by-") {
			return true
		}
		if n := stageNumber(lower); n == stageNumberClaimed || n == stageNumberPRInProgress {
			return true
		}
	}
	return false
}

func prAgentRole(pr github.PullRequest) string {
	if strings.TrimSpace(pr.HiveAgent) != "" {
		return strings.TrimSpace(pr.HiveAgent)
	}
	if role := issueAgentRole(pr.Labels); role != "" {
		return role
	}
	if pr.AppAuthored {
		return "app"
	}
	return ""
}

func prQueued(labels map[string]bool, autoMergeLabel string) bool {
	want := strings.ToLower(strings.TrimSpace(autoMergeLabel))
	if want == "" {
		want = github.AutoMergeQueuedLabel
	}
	return labels[want]
}

// prCIFailing reports red CI. The GitHub client sets CIStatus to "failure"
// (see github.PullRequest.HasFailingRequiredCheck); "failing" is still
// accepted for older callers and fixtures (hivecommons/hive#20361).
func prCIFailing(pr github.PullRequest) bool {
	if pr.HasFailingRequiredCheck() {
		return true
	}
	return strings.ToLower(pr.CIStatus) == "failing" && len(pr.FailingChecks) > 0
}

func prRequestedReviews(pr github.PullRequest) []string {
	out := make([]string, 0, len(pr.RequestedReviewers)+len(pr.RequestedTeams))
	for _, login := range pr.RequestedReviewers {
		out = append(out, "@"+login)
	}
	for _, team := range pr.RequestedTeams {
		out = append(out, "team "+team)
	}
	return out
}

func prConversation(pr github.PullRequest) (int, string) {
	comments := pr.CommentCount
	threads := pr.ReviewThreadCount
	if comments == 0 && threads == 0 {
		return 0, ""
	}
	parts := make([]string, 0, 2)
	if comments > 0 {
		parts = append(parts, plural(comments, "comment"))
	}
	if threads > 0 {
		parts = append(parts, plural(threads, "review thread"))
	}
	return comments + threads, strings.Join(parts, ", ")
}

func plural(n int, word string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, word)
	}
	return fmt.Sprintf("%d %ss", n, word)
}

func issueStale(createdAt, updatedAt time.Time, staleDays int, now time.Time) bool {
	activity := updatedAt
	if activity.IsZero() {
		activity = createdAt
	}
	if activity.IsZero() {
		return false
	}
	return now.Sub(activity) > time.Duration(staleDays*hoursPerDay)*time.Hour
}

func holdLabels(labels []string, hiveID string) []string {
	canonical := strings.ToLower(github.CanonicalHiveHoldLabel(hiveID))
	out := make([]string, 0)
	for _, label := range labels {
		lower := strings.ToLower(label)
		if lower == canonical || lower == "do-not-merge" || strings.HasPrefix(lower, "do-not-merge/") || containsAnyHoldLabel(lower, holdLabelSpellings) || github.IsHiveGateLabel(label) {
			out = append(out, label)
		}
	}
	return out
}

func containsAnyHoldLabel(s string, needles []string) bool {
	for _, needle := range needles {
		if strings.Contains(s, needle) {
			return true
		}
	}
	return false
}

func heldReason(labels []string, hiveAttributed bool, hiveID string, evidence ...string) string {
	held := holdLabels(labels, hiveID)
	parts := make([]string, 0, 3)
	labelText := ""
	if len(held) > 0 {
		quoted := make([]string, 0, len(held))
		for _, label := range held {
			quoted = append(quoted, "`"+label+"`")
		}
		labelText = " — label " + strings.Join(quoted, ", ")
	}
	parts = append(parts, "On hold"+labelText+": agents will not act on this until the hold label is removed")
	if len(evidence) > 0 && evidence[0] != "" {
		parts = append(parts, evidence[0]+", a maintainer must review this")
		return strings.Join(parts, "; ")
	}
	if hiveAttributed {
		parts = append(parts, "opened by a hive agent — a generic `hold` here is usually the ACMM level gate; the dashboard hive-pause hold is only removed by an operator")
	}
	for _, label := range labels {
		if label == "needs-human" {
			parts = append(parts, "needs-human: automated fix attempts exhausted, a human must review this")
			break
		}
	}
	return strings.Join(parts, "; ")
}

func issueBandRank(band string) int { return bandRank(issueBandOrder, band) }
func prBandRank(band string) int    { return bandRank(prBandOrder, band) }

func bandRank(order []string, band string) int {
	for i, key := range order {
		if key == band {
			return i
		}
	}
	return len(order)
}
