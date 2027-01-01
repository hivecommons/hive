package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/convergence"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// ── #6902: one ladder, one vocabulary, asserted on both surfaces ──────────────
//
// The acceptance criterion this file exists for: for EVERY exclusion cause, one
// table row asserts all three of
//
//	(a) selectTask does not assign the item,
//	(b) it is absent from the Ready queue, and
//	(c) it appears in Withheld with the expected reason.
//
// (a) and (b) are the invariant — this feature explains admission, it must
// never change it — and (c) is the feature. Asserting them together is what
// makes the two loops unable to diverge silently: a gate added to selectTask
// but not to admissionQueueSnapshot fails (b) or (c); a reason wired into the
// diagnostics but not actually enforced fails (a).
//
// #700 is the untouched control in every row. It must stay offerable and
// selectable no matter what withholds #601, so a single withheld candidate can
// never be mistaken for a stalled queue.

// withheldHub builds the two-issue fixture the dependency tests use, then lets
// a case decorate #601's issue map with whatever the gate under test reads
// (labels, assignees, is_tracker, updated_at).
func withheldHub(t *testing.T, decorate func(issue map[string]any)) (*ContributeWSHub, *Server) {
	t.Helper()
	hub, s := covK2Hub(t)
	issue601 := map[string]any{
		"number": float64(601),
		"title":  "dependent work",
		"url":    "https://github.com/projectbluefin/dakota/issues/601",
		"author": "someone",
	}
	if decorate != nil {
		decorate(issue601)
	}
	s.statusMu.Lock()
	s.status = &StatusPayload{
		Repos: []FrontendRepo{{
			Name: "dakota",
			Full: "projectbluefin/dakota",
			ActionableIssues: []any{
				issue601,
				map[string]any{
					"number": float64(700),
					"title":  "unrelated ready work",
					"url":    "https://github.com/projectbluefin/dakota/issues/700",
					"author": "someone",
				},
			},
		}},
	}
	s.statusMu.Unlock()
	return hub, s
}

const withheldKey601 = "projectbluefin/dakota#601"

// findWithheld returns the withheld row for a key, or false when the ladder did
// not record one.
func findWithheld(items []AdmissionWithheldItem, key string) (AdmissionWithheldItem, bool) {
	for _, item := range items {
		if item.Key == key {
			return item, true
		}
	}
	return AdmissionWithheldItem{}, false
}

type withheldCase struct {
	name   string
	reason string
	// decorate mutates #601's issue map before the hub is built, for gates that
	// read the issue itself.
	decorate func(issue map[string]any)
	// arrange puts the hub/server into the state the gate refuses on.
	arrange func(t *testing.T, hub *ContributeWSHub, s *Server)
	// evidence asserts the reason-specific fields, when the gate has any.
	evidence func(t *testing.T, item AdmissionWithheldItem)
}

func withheldCases() []withheldCase {
	return []withheldCase{
		{
			name:     "tracker",
			reason:   withheldReasonTracker,
			decorate: func(issue map[string]any) { issue["is_tracker"] = true },
		},
		{
			name:   "umbrella label",
			reason: withheldReasonUmbrella,
			decorate: func(issue map[string]any) {
				issue["labels"] = []any{"epic"}
			},
		},
		{
			name:   "umbrella body marker",
			reason: withheldReasonUmbrella,
			decorate: func(issue map[string]any) {
				issue["body"] = "plan\n<!-- hive:umbrella -->\n"
			},
		},
		{
			name:   "umbrella task list of two",
			reason: withheldReasonUmbrella,
			decorate: func(issue map[string]any) {
				issue["body"] = "- [ ] #11\n- [ ] #12\n"
			},
		},
		{
			// A parent with open sub-issues is the tracker rule's case
			// (contributeTrackerHoldFor), not an umbrella.
			name:   "parent with open sub-issues",
			reason: withheldReasonTracker,
			decorate: func(issue map[string]any) {
				issue["children"] = map[string]any{"total": float64(3), "completed": float64(1)}
			},
			evidence: func(t *testing.T, item AdmissionWithheldItem) {
				if !strings.Contains(item.Detail, "has 2 open sub-issues") {
					t.Errorf("detail = %q, want the open sub-issue count", item.Detail)
				}
			},
		},
		{
			name:   "human-only label",
			reason: withheldReasonHumanOnly,
			decorate: func(issue map[string]any) {
				issue["labels"] = []any{"human-only"}
			},
		},
		{
			name:   "completion cooldown",
			reason: withheldReasonCooldown,
			arrange: func(t *testing.T, hub *ContributeWSHub, s *Server) {
				hub.completedMu.Lock()
				hub.completedTasks[withheldKey601] = time.Now()
				hub.completedMu.Unlock()
			},
			evidence: func(t *testing.T, item AdmissionWithheldItem) {
				if item.CooldownUntil == "" {
					t.Error("a cooldown refusal must carry the expiry the gate enforces")
				}
				if _, err := time.Parse(time.RFC3339, item.CooldownUntil); err != nil {
					t.Errorf("cooldown_until %q is not RFC3339: %v", item.CooldownUntil, err)
				}
			},
		},
		{
			name:   "failure cooldown",
			reason: withheldReasonFailureCooldown,
			arrange: func(t *testing.T, hub *ContributeWSHub, s *Server) {
				hub.completedMu.Lock()
				hub.failedTasks[withheldKey601] = time.Now()
				hub.completedMu.Unlock()
			},
			evidence: func(t *testing.T, item AdmissionWithheldItem) {
				if item.CooldownUntil == "" {
					t.Error("a failure-cooldown refusal must carry its expiry")
				}
			},
		},
		{
			// #23488: a remembered live-gate refusal withholds the issue from
			// the queue with the gate's own reason, exactly as selectTask
			// skips it — the snapshot must not advertise it as ready while
			// every assignment pass refuses it at the live check.
			name:   "live gate refusal",
			reason: withheldReasonLiveGate,
			arrange: func(t *testing.T, hub *ContributeWSHub, s *Server) {
				hub.markAssignBlocked(withheldKey601, time.Now(), assignGateBlockedTTL, "awaiting triage: needs one of triage/accepted")
			},
			evidence: func(t *testing.T, item AdmissionWithheldItem) {
				if item.CooldownUntil == "" {
					t.Error("a live-gate refusal must carry the expiry the gate enforces")
				}
				if !strings.Contains(item.Detail, "awaiting triage") {
					t.Errorf("detail = %q, want the live gate's refusal reason", item.Detail)
				}
			},
		},
		{
			name:   "no_work_needed verdict",
			reason: withheldReasonNoWorkNeeded,
			// The verdict is voided by activity NEWER than the verdict, and
			// fails OPEN when the issue's updated_at is unknown — so the gate
			// only bites with a timestamp that predates the record.
			decorate: func(issue map[string]any) {
				issue["updated_at"] = time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)
			},
			arrange: func(t *testing.T, hub *ContributeWSHub, s *Server) {
				hub.completedMu.Lock()
				hub.noWorkVerdicts[withheldKey601] = noWorkVerdictRecord{RecordedAt: time.Now()}
				hub.completedMu.Unlock()
			},
		},
		{
			name:   "in flight",
			reason: withheldReasonInFlight,
			arrange: func(t *testing.T, hub *ContributeWSHub, s *Server) {
				hub.mu.Lock()
				hub.connections["busy"] = &ContributorConnection{
					profile:  &ContributorProfile{GitHubUsername: "busy", ContributorID: "c-busy"},
					lastPong: time.Now(),
					currentTask: &WSTaskAssign{
						TaskID: "ct-busy",
						Kind:   "issue",
						Repo:   "projectbluefin/dakota",
						Number: 601,
					},
				}
				hub.mu.Unlock()
			},
		},
		{
			// #8380: a live issue claim on the issue itself, read off the
			// enumerator's envelope. Only honoured while claims are enabled.
			name:   "issue claim",
			reason: contributorAdmissionReasonIssueClaim,
			decorate: func(issue map[string]any) {
				issue["claimed_by"] = "claimant"
				issue["claim_expires_at"] = time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
			},
			arrange: func(t *testing.T, hub *ContributeWSHub, s *Server) {
				s.deps.Config.Governor.Claims.Enabled = true
			},
			evidence: func(t *testing.T, item AdmissionWithheldItem) {
				if item.ClaimedBy != "claimant" {
					t.Errorf("claimed_by = %q, want claimant", item.ClaimedBy)
				}
				if item.ClaimExpiresAt == "" {
					t.Error("claim_expires_at must name when the claim lapses")
				}
			},
		},
		{
			name:   "open PR claim",
			reason: contributorAdmissionReasonOpenPRClaim,
			arrange: func(t *testing.T, hub *ContributeWSHub, s *Server) {
				s.deps.IssueClaimed = func(repo string, number int) (ghpkg.IssueClaim, bool) {
					if number == 601 {
						return ghpkg.IssueClaim{
							PRNumber: 999,
							PRURL:    "https://github.com/projectbluefin/dakota/pull/999",
							PRAuthor: "claimer",
						}, true
					}
					return ghpkg.IssueClaim{}, false
				}
			},
			evidence: func(t *testing.T, item AdmissionWithheldItem) {
				if item.ClaimURL != "https://github.com/projectbluefin/dakota/pull/999" {
					t.Errorf("claim_url = %q, want the claiming PR's URL", item.ClaimURL)
				}
				if item.ClaimAuthor != "claimer" {
					t.Errorf("claim_author = %q, want claimer", item.ClaimAuthor)
				}
			},
		},
		{
			// hivecommons/hive#14799: the ledger is one eval cycle old; the
			// live guard sees a PR opened by hand minutes ago and the lane
			// skips the claim with the PR as evidence.
			name:   "open PR linked (live guard)",
			reason: contributorAdmissionReasonOpenPRLinked,
			arrange: func(t *testing.T, hub *ContributeWSHub, s *Server) {
				s.deps.IssueClaimed = func(string, int) (ghpkg.IssueClaim, bool) { return ghpkg.IssueClaim{}, false }
				s.deps.OpenPRLinkingIssue = func(repo string, number int, labels []string) (ghpkg.OpenPRLink, bool) {
					if number == 601 {
						return ghpkg.OpenPRLink{
							Issue:    601,
							PRNumber: 14775,
							PRURL:    "https://github.com/projectbluefin/dakota/pull/14775",
							PRAuthor: "clubanderson",
						}, true
					}
					return ghpkg.OpenPRLink{}, false
				}
			},
			evidence: func(t *testing.T, item AdmissionWithheldItem) {
				if item.ClaimURL != "https://github.com/projectbluefin/dakota/pull/14775" {
					t.Errorf("claim_url = %q, want the linking PR's URL", item.ClaimURL)
				}
				if item.ClaimAuthor != "clubanderson" {
					t.Errorf("claim_author = %q, want clubanderson", item.ClaimAuthor)
				}
				if !strings.Contains(item.Detail, "#14775") {
					t.Errorf("detail = %q, want the linking PR number", item.Detail)
				}
			},
		},
		{
			// #8003: chairlift#55 — fixed by merged #133 four days ago, still
			// open, re-offered every 72h. Withheld under its own reason that
			// asks the maintainer to close it, not as "an open PR claims it".
			name:   "merged claim stale — maintainer must close",
			reason: contributorAdmissionReasonMergedClaimStale,
			arrange: func(t *testing.T, hub *ContributeWSHub, s *Server) {
				mergedAt := time.Now().Add(-(ghpkg.SettledClaimStaleAfter + 24*time.Hour))
				s.deps.IssueClaimed = func(repo string, number int) (ghpkg.IssueClaim, bool) {
					if number == 601 {
						return ghpkg.IssueClaim{
							PRNumber: 133,
							PRURL:    "https://github.com/projectbluefin/dakota/pull/133",
							PRAuthor: "mendezr",
							MergedPR: true, MergedAt: mergedAt,
							ObservedAt: mergedAt, FirstObservedAt: mergedAt,
						}, true
					}
					return ghpkg.IssueClaim{}, false
				}
			},
			evidence: func(t *testing.T, item AdmissionWithheldItem) {
				if item.ClaimURL != "https://github.com/projectbluefin/dakota/pull/133" {
					t.Errorf("claim_url = %q, want the merged PR's URL", item.ClaimURL)
				}
				if !strings.Contains(item.Detail, "merged PR #133") || !strings.Contains(item.Detail, "days ago") ||
					!strings.Contains(item.Detail, "close it or say what remains") {
					t.Errorf("detail = %q, want the question put to the maintainer", item.Detail)
				}
			},
		},
		{
			// A verdict citing a PR that really merged is settled evidence:
			// stale after SettledClaimStaleAfter, and the prose names the
			// merged PR, as before.
			name:   "merged-PR verdict claim stale",
			reason: contributorAdmissionReasonMergedClaimStale,
			arrange: func(t *testing.T, hub *ContributeWSHub, s *Server) {
				mergedAt := time.Now().Add(-(ghpkg.SettledClaimStaleAfter + 24*time.Hour))
				s.deps.IssueClaimed = func(repo string, number int) (ghpkg.IssueClaim, bool) {
					if number == 601 {
						return ghpkg.IssueClaim{
							PRNumber: 544,
							PRURL:    "https://github.com/octo/demo/pull/544",
							PRAuthor: "mendezr",
							MergedPR: true, MergedAt: mergedAt,
							ObservedAt: mergedAt, FirstObservedAt: mergedAt,
							Source: ghpkg.ClaimSourceVerdict,
						}, true
					}
					return ghpkg.IssueClaim{}, false
				}
			},
			evidence: func(t *testing.T, item AdmissionWithheldItem) {
				if !strings.Contains(item.Detail, "verdict citing merged PR #544") {
					t.Errorf("detail = %q, want the merged PR the verdict cited", item.Detail)
				}
			},
		},
		{
			// A verified no_work_needed verdict citing a PR that merged a day
			// ago is settled evidence: withheld exactly as before, but the PR
			// is merged, so the row must not call it open or "existing".
			name:   "fresh merged-PR verdict claim is not an open PR",
			reason: contributorAdmissionReasonMergedPRClaim,
			arrange: func(t *testing.T, hub *ContributeWSHub, s *Server) {
				mergedAt := time.Now().Add(-26 * time.Hour)
				s.deps.IssueClaimed = func(repo string, number int) (ghpkg.IssueClaim, bool) {
					if number == 601 {
						return ghpkg.IssueClaim{
							PRNumber: 544,
							PRURL:    "https://github.com/octo/demo/pull/544",
							PRAuthor: "mendezr",
							MergedPR: true, MergedAt: mergedAt,
							ObservedAt: time.Now(), FirstObservedAt: mergedAt,
							Source: ghpkg.ClaimSourceVerdict, SourceReporter: "ct-1",
						}, true
					}
					return ghpkg.IssueClaim{}, false
				}
			},
			evidence: func(t *testing.T, item AdmissionWithheldItem) {
				if item.ClaimURL != "https://github.com/octo/demo/pull/544" {
					t.Errorf("claim_url = %q, want the merged PR's URL", item.ClaimURL)
				}
				if item.ClaimAuthor != "mendezr" {
					t.Errorf("claim_author = %q, want mendezr", item.ClaimAuthor)
				}
				for _, want := range []string{"verdict citing merged PR #544", "1 day ago", "waiting for the issue to be closed", "After 7 days"} {
					if !strings.Contains(item.Detail, want) {
						t.Errorf("detail = %q, want it to contain %q", item.Detail, want)
					}
				}
				if lower := strings.ToLower(item.Detail); strings.Contains(lower, "existing pull request") || strings.Contains(lower, "open") {
					t.Errorf("detail = %q, must not describe a merged PR as open or existing", item.Detail)
				}
			},
		},
		{
			// The scan's own merged closing claim, inside the window before
			// merged_claim_stale: same hold, merged wording.
			name:   "fresh merged closing claim is not an open PR",
			reason: contributorAdmissionReasonMergedPRClaim,
			arrange: func(t *testing.T, hub *ContributeWSHub, s *Server) {
				mergedAt := time.Now().Add(-2 * time.Hour)
				s.deps.IssueClaimed = func(repo string, number int) (ghpkg.IssueClaim, bool) {
					if number == 601 {
						return ghpkg.IssueClaim{
							PRNumber: 133,
							PRURL:    "https://github.com/octo/demo/pull/133",
							PRAuthor: "hive-bot",
							Closing:  true, MergedPR: true, MergedAt: mergedAt,
							ObservedAt: time.Now(), FirstObservedAt: mergedAt,
						}, true
					}
					return ghpkg.IssueClaim{}, false
				}
			},
			evidence: func(t *testing.T, item AdmissionWithheldItem) {
				if !strings.HasPrefix(item.Detail, "Fixed by merged PR #133 less than a day ago; waiting for the issue to be closed") {
					t.Errorf("detail = %q, want the merged PR and its age", item.Detail)
				}
			},
		},
		{
			// An external author's merged closing PR is not settled: it never
			// becomes merged_claim_stale, so its row must not promise that a
			// maintainer will be asked.
			name:   "merged external claim says merged and promises nothing",
			reason: contributorAdmissionReasonMergedPRClaim,
			arrange: func(t *testing.T, hub *ContributeWSHub, s *Server) {
				mergedAt := time.Now().Add(-(ghpkg.SettledClaimStaleAfter + 24*time.Hour))
				s.deps.IssueClaimed = func(repo string, number int) (ghpkg.IssueClaim, bool) {
					if number == 601 {
						return ghpkg.IssueClaim{
							PRNumber:       77,
							PRURL:          "https://github.com/octo/demo/pull/77",
							PRAuthor:       "contributor",
							ExternalAuthor: true, Closing: true,
							MergedPR: true, MergedAt: mergedAt,
							ObservedAt: time.Now(), FirstObservedAt: mergedAt,
						}, true
					}
					return ghpkg.IssueClaim{}, false
				}
			},
			evidence: func(t *testing.T, item AdmissionWithheldItem) {
				if !strings.Contains(item.Detail, "merged PR #77") || strings.Contains(item.Detail, "After ") {
					t.Errorf("detail = %q, want the merged PR and no promise of merged_claim_stale", item.Detail)
				}
			},
		},
		{
			// A verdict citing an OPEN PR (one that later closed unmerged
			// in the case behind this fix) is a weak external claim, not settled evidence. However long it has
			// covered the issue it is an open-PR claim, never
			// merged_claim_stale, and never described as a merge.
			name:   "open-PR verdict claim never goes stale",
			reason: contributorAdmissionReasonOpenPRClaim,
			arrange: func(t *testing.T, hub *ContributeWSHub, s *Server) {
				verdictAt := time.Now().Add(-(ghpkg.SettledClaimStaleAfter + 24*time.Hour))
				s.deps.IssueClaimed = func(repo string, number int) (ghpkg.IssueClaim, bool) {
					if number == 601 {
						return ghpkg.IssueClaim{
							PRNumber:  544,
							PRURL:     "https://github.com/octo/demo/pull/544",
							PRAuthor:  "claimer",
							PRState:   ghpkg.PRStateOpen,
							Reference: true, ExternalAuthor: true,
							ObservedAt: time.Now(), FirstObservedAt: verdictAt,
							Source: ghpkg.ClaimSourceVerdict,
						}, true
					}
					return ghpkg.IssueClaim{}, false
				}
			},
			evidence: func(t *testing.T, item AdmissionWithheldItem) {
				if item.ClaimURL != "https://github.com/octo/demo/pull/544" {
					t.Errorf("claim_url = %q, want the open PR's URL", item.ClaimURL)
				}
				if strings.Contains(strings.ToLower(item.Detail), "merged") {
					t.Errorf("detail = %q, must not describe an open PR as merged", item.Detail)
				}
			},
		},
		{
			// governor.labels.stage.abandon_after: the ledger's covering PR
			// is flagged abandoned. The issue stays locked (a, b); only the
			// reason and its detail change (c).
			name:   "covering PR stalled (ledger claim)",
			reason: contributorAdmissionReasonCoveringPRStalled,
			arrange: func(t *testing.T, hub *ContributeWSHub, s *Server) {
				hub.stageStore = abandonedCoveringStore(t, coveringStalledRepo, 4242, true)
				s.deps.IssueClaimed = coveringClaim(601, coveringStalledRepo, 4242, false)
			},
			evidence: func(t *testing.T, item AdmissionWithheldItem) {
				if item.ClaimURL != coveringStalledURL(4242) {
					t.Errorf("claim_url = %q, want the stalled PR's URL", item.ClaimURL)
				}
				for _, want := range []string{"Open PR #4242 stalled 9d", "close it or take it over", "the owner decides", "check-failing:unit"} {
					if !strings.Contains(item.Detail, want) {
						t.Errorf("detail = %q, want it to contain %q", item.Detail, want)
					}
				}
			},
		},
		{
			name:   "covering PR stalled (live link)",
			reason: contributorAdmissionReasonCoveringPRStalled,
			arrange: func(t *testing.T, hub *ContributeWSHub, s *Server) {
				hub.stageStore = abandonedCoveringStore(t, coveringStalledRepo, 4243, true)
				s.deps.IssueClaimed = func(string, int) (ghpkg.IssueClaim, bool) { return ghpkg.IssueClaim{}, false }
				s.deps.OpenPRLinkingIssue = coveringLink(601, coveringStalledRepo, 4243)
			},
			evidence: func(t *testing.T, item AdmissionWithheldItem) {
				if item.ClaimURL != coveringStalledURL(4243) || item.ClaimAuthor != "contributor" {
					t.Errorf("claim = %q by %q, want the stalled PR", item.ClaimURL, item.ClaimAuthor)
				}
				if !strings.Contains(item.Detail, "Open PR #4243 stalled") {
					t.Errorf("detail = %q, want the stalled PR named", item.Detail)
				}
			},
		},
		{
			name:   "issue churn needs maintainer triage",
			reason: contributorAdmissionReasonIssueChurn,
			arrange: func(t *testing.T, hub *ContributeWSHub, s *Server) {
				s.deps.IssueChurn = churnedIssue(601)
			},
			evidence: func(t *testing.T, item AdmissionWithheldItem) {
				if item.ChurnMerged != 2 || item.ChurnClosed != 2 {
					t.Errorf("churn = %d merged / %d closed, want 2 / 2", item.ChurnMerged, item.ChurnClosed)
				}
				if len(item.ChurnPRs) != 4 {
					t.Errorf("churn_prs = %v, want the four PRs a maintainer has to look at", item.ChurnPRs)
				}
				if !strings.Contains(item.Detail, "2 merged and 2 closed") {
					t.Errorf("detail = %q, want the counts — they ARE the question being asked of the maintainer", item.Detail)
				}
			},
		},
		{
			name:     "workflow blocked label",
			reason:   contributorAdmissionReasonWorkflowBlocked,
			decorate: func(issue map[string]any) { issue["labels"] = []any{"blocked"} },
		},
		{
			name:     "contributor title filter",
			reason:   withheldReasonContributorFilter,
			decorate: func(issue map[string]any) { issue["title"] = "WIP do not touch" },
			arrange: func(t *testing.T, hub *ContributeWSHub, s *Server) {
				s.deps.Config.Hub.ContributeDenyTitles = []string{"WIP"}
			},
			evidence: func(t *testing.T, item AdmissionWithheldItem) {
				if item.Filter != "title" {
					t.Errorf("filter = %q, want title — the operator has to know WHICH filter matched", item.Filter)
				}
			},
		},
		{
			name:     "assigned to another contributor",
			reason:   withheldReasonAssignedToOther,
			decorate: func(issue map[string]any) { issue["assignees"] = []any{"someone-else"} },
			arrange: func(t *testing.T, hub *ContributeWSHub, s *Server) {
				s.deps.Config.Hub.ContributeSkipAssignedToOthers = true
			},
			evidence: func(t *testing.T, item AdmissionWithheldItem) {
				if len(item.Assignees) != 1 || item.Assignees[0] != "someone-else" {
					t.Errorf("assignees = %v, want [someone-else]", item.Assignees)
				}
			},
		},
	}
}

// TestWithheld_EveryExclusionCauseIsExplainedAndStillEnforced is the shared
// ladder regression: each cause is asserted on the assignment path AND both
// queue surfaces in one row, so the two loops cannot drift apart unnoticed.
func TestWithheld_EveryExclusionCauseIsExplainedAndStillEnforced(t *testing.T) {
	for _, tc := range withheldCases() {
		t.Run(tc.name, func(t *testing.T) {
			hub, s := withheldHub(t, tc.decorate)
			if tc.arrange != nil {
				tc.arrange(t, hub, s)
			}

			// (b) absent from Ready — and the control is untouched.
			assertQueue(t, hub, 700)

			// (a) still refused at assignment. selectTask is the authority; if
			// it handed out #601 the explanation would be a lie.
			assertAssigns(t, hub, 700)

			// (c) explained, with the expected reason.
			snap := hub.admissionQueueSnapshot(readyQueueDefaultLimit, withheldAll)
			item, ok := findWithheld(snap.withheld, withheldKey601)
			if !ok {
				t.Fatalf("#601 is withheld but unexplained; collected %v", snap.withheld)
			}
			if item.Reason != tc.reason {
				t.Fatalf("reason = %q, want %q", item.Reason, tc.reason)
			}
			if item.Detail == "" {
				t.Error("every withheld row needs operator-facing prose, not just a code")
			}
			if item.Title == "" || item.URL == "" {
				t.Error("a withheld row must carry enough metadata to be a link")
			}
			// The control is never explained: it is not withheld.
			if _, present := findWithheld(snap.withheld, "projectbluefin/dakota#700"); present {
				t.Error("the offerable control must not appear in the withheld list")
			}
			if tc.evidence != nil {
				tc.evidence(t, item)
			}
		})
	}
}

// A disabled repository refuses every candidate at once, above the per-issue
// ladder, so it is the one cause whose control also disappears — asserted on
// its own rather than bent into the table.
func TestWithheld_DisabledRepositoryExplainsEveryCandidate(t *testing.T) {
	hub, s := withheldHub(t, nil)
	s.deps.Config.Hub.DisabledRepos = []string{"projectbluefin/dakota"}

	assertQueue(t, hub)
	if msg := hub.selectTask(depTestConn()); msg != nil && msg.Type == "task_assign" {
		t.Fatalf("a disabled repository must assign nothing, got #%d", msg.Number)
	}

	snap := hub.admissionQueueSnapshot(readyQueueDefaultLimit, withheldAll)
	if len(snap.withheld) != 2 {
		t.Fatalf("want both candidates explained, got %d: %v", len(snap.withheld), snap.withheld)
	}
	for _, item := range snap.withheld {
		if item.Reason != withheldReasonDisabledRepo {
			t.Errorf("%s reason = %q, want %q", item.Key, item.Reason, withheldReasonDisabledRepo)
		}
	}
}

// Operator holds stay their OWN group. They are the operator's decision, they
// keep the existing on-hold treatment in the queue, and conflating them with
// automatic withholding would tell an operator the hive refused something they
// refused themselves.
func TestWithheld_OperatorHoldIsNotWithheld(t *testing.T) {
	hub, s := withheldHub(t, nil)
	s.deps.Config.Hub.ContributeQueueHold = []string{withheldKey601}
	s.deps.Config.Hub.ContributeQueueHoldReasons = map[string]string{withheldKey601: "waiting on design review"}

	assertQueue(t, hub, 700)
	assertAssigns(t, hub, 700)

	snap := hub.admissionQueueSnapshot(readyQueueDefaultLimit, withheldAll)
	if _, present := findWithheld(snap.withheld, withheldKey601); present {
		t.Fatal("a manually held issue must not be reported as automatically withheld")
	}
	var held *ReadyQueueItem
	for i := range snap.queue {
		if snap.queue[i].Key == withheldKey601 {
			held = &snap.queue[i]
		}
	}
	if held == nil || !held.Held {
		t.Fatal("a held issue must still be surfaced in the queue with Held set")
	}
	if held.HeldReason != "waiting on design review" {
		t.Errorf("held reason = %q, want the operator's note", held.HeldReason)
	}
}

// Displaying a withheld row must not make it assignable. This is the acceptance
// criterion that says the feature explains admission rather than widening it.
func TestWithheld_CollectingDoesNotChangeAdmission(t *testing.T) {
	for _, tc := range withheldCases() {
		t.Run(tc.name, func(t *testing.T) {
			hub, s := withheldHub(t, tc.decorate)
			if tc.arrange != nil {
				tc.arrange(t, hub, s)
			}
			// The queue a caller asking for explanations gets must be the same
			// queue a caller not asking for them gets.
			plain := hub.admissionQueueSnapshot(readyQueueDefaultLimit, withheldNone)
			full := hub.admissionQueueSnapshot(readyQueueDefaultLimit, withheldAll)
			if len(plain.queue) != len(full.queue) {
				t.Fatalf("queue length changed with diagnostics on: %d vs %d", len(plain.queue), len(full.queue))
			}
			for i := range plain.queue {
				if plain.queue[i].Key != full.queue[i].Key {
					t.Fatalf("queue order changed with diagnostics on at %d: %q vs %q",
						i, plain.queue[i].Key, full.queue[i].Key)
				}
			}
			if plain.offerableTotal != full.offerableTotal {
				t.Fatalf("offerable total changed with diagnostics on: %d vs %d",
					plain.offerableTotal, full.offerableTotal)
			}
			if plain.withheld != nil {
				t.Fatalf("withheldNone must collect nothing, got %v", plain.withheld)
			}
		})
	}
}

// The withheld list is bounded exactly like the queue, so a pathological
// population cannot blow out the payload.
func TestWithheld_IsBoundedByTheQueueLimit(t *testing.T) {
	hub, s := covK2Hub(t)
	issues := make([]any, 0, 20)
	for i := 1; i <= 20; i++ {
		issues = append(issues, map[string]any{
			"number":     float64(i),
			"title":      "tracker",
			"url":        "https://example.test/i",
			"is_tracker": true,
		})
	}
	s.statusMu.Lock()
	s.status = &StatusPayload{Repos: []FrontendRepo{{Name: "r", Full: "acme/r", ActionableIssues: issues}}}
	s.statusMu.Unlock()

	snap := hub.admissionQueueSnapshot(5, withheldAll)
	if len(snap.withheld) != 5 {
		t.Fatalf("withheld = %d rows, want the limit (5)", len(snap.withheld))
	}
}

// The #4246 shadow surface keeps its exact membership: convergence judgments
// only. #6902 broadened the vocabulary the ladder RECORDS, and that must not
// leak into a payload whose contract predates it.
func TestWithheld_ConvergenceScopeExcludesTheNewReasons(t *testing.T) {
	hub, s := withheldHub(t, func(issue map[string]any) { issue["is_tracker"] = true })
	diagShadow(t, s)

	shadow := hub.admissionQueueSnapshot(readyQueueDefaultLimit, withheldConvergence)
	if _, present := findWithheld(shadow.withheld, withheldKey601); present {
		t.Fatalf("a tracker refusal is not a convergence diagnostic: %v", shadow.withheld)
	}
	full := hub.admissionQueueSnapshot(readyQueueDefaultLimit, withheldAll)
	if _, present := findWithheld(full.withheld, withheldKey601); !present {
		t.Fatal("the operator surface must still explain the tracker refusal")
	}
}

// Default GET /api/contribute/queue is unchanged for existing clients; the
// full explanation set is opt-in.
//
// Pinned to mode=off explicitly since #7260 moved the DEFAULT to shadow: this
// test is about the ?withheld=1 opt-in, not about which mode a fresh hive
// starts in, and under shadow the payload legitimately carries convergence
// diagnostics.
func TestWithheld_QueueEndpointOptIn(t *testing.T) {
	t.Setenv(config.ConvergenceModeEnvVar, "off")
	hub, s := withheldHub(t, func(issue map[string]any) { issue["is_tracker"] = true })
	s.contributeHub = hub

	decode := func(t *testing.T, target string) map[string]json.RawMessage {
		t.Helper()
		rec := httptest.NewRecorder()
		s.handleContributeQueue(rec, httptest.NewRequest(http.MethodGet, target, nil))
		var resp map[string]json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("bad queue JSON: %v", err)
		}
		return resp
	}

	base := decode(t, "/api/contribute/queue")
	if _, ok := base["withheld"]; ok {
		t.Fatal("the default payload must not gain a withheld field")
	}
	if _, ok := base["withheld_total"]; ok {
		t.Fatal("the default payload must not gain withheld_total")
	}

	opted := decode(t, "/api/contribute/queue?withheld=1")
	raw, ok := opted["withheld"]
	if !ok {
		t.Fatal("?withheld=1 must return the withheld collection")
	}
	var items []AdmissionWithheldItem
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatalf("withheld did not decode: %v", err)
	}
	item, found := findWithheld(items, withheldKey601)
	if !found {
		t.Fatalf("?withheld=1 did not explain #601: %v", items)
	}
	if item.Reason != withheldReasonTracker {
		t.Errorf("reason = %q, want %q", item.Reason, withheldReasonTracker)
	}
	// The queue itself is identical either way — opting into the explanation
	// must not change what is on offer.
	if string(base["queue"]) != string(opted["queue"]) {
		t.Error("?withheld=1 changed the queue payload; it must only add an explanation")
	}
}

// Every reason the ladder can emit has operator-facing prose. A code with no
// label renders as a bare identifier in the UI, which is the failure this
// vocabulary exists to prevent.
func TestWithheld_EveryReasonHasALabel(t *testing.T) {
	reasons := []string{
		contributorAdmissionReasonOpenPRClaim,
		contributorAdmissionReasonOpenPRLinked,
		contributorAdmissionReasonWorkflowBlocked,
		contributorAdmissionReasonLabelSkipped,
		contributorAdmissionReasonDependencyBlocked,
		contributorAdmissionReasonDependencyUnknown,
		withheldReasonDisabledRepo,
		filterUnsupportedForge,
		withheldReasonRepoUnmintable,
		withheldReasonTracker,
		withheldReasonUmbrella,
		withheldReasonHumanOnly,
		withheldReasonCooldown,
		withheldReasonNoWorkNeeded,
		withheldReasonFailureCooldown,
		withheldReasonInFlight,
		withheldReasonHumanClaim,
		withheldReasonContributorFilter,
		withheldReasonAssignedToOther,
		withheldReasonLiveGate,
		contributorAdmissionReasonIssueChurn,
		contributorAdmissionReasonMergedClaimStale,
		contributorAdmissionReasonMergedPRClaim,
		contributorAdmissionReasonClosesOnNextRun,
		contributorAdmissionReasonIssueClaim,
		contributorAdmissionReasonOwnerGrace,
		contributorAdmissionReasonCoveringPRStalled,
		contributorAdmissionReasonHeld,
		contributorAdmissionReasonAwaitingTriage,
	}
	for _, reason := range reasons {
		if label, ok := withheldReasonLabels[reason]; !ok || label == "" {
			t.Errorf("reason %q has no operator-facing label", reason)
		}
	}
}

// Every reason the ladder can emit has a short tag for the lifecycle card's
// Held back rows. Iterating withheldReasonLabels (rather than a copied list)
// means a new reason that ships with its label but not its tag fails here. The
// convergence reasons a dependency row carries verbatim and the card's own
// codes are checked too. No tag may contain an em or en dash.
func TestWithheldReasonTag_EveryReasonHasATag(t *testing.T) {
	reasons := []string{
		convergence.ReasonWaitingForDependency,
		convergence.ReasonDependencyUnknown,
		convergence.ReasonObserverUnavailable,
	}
	for reason := range withheldReasonLabels {
		reasons = append(reasons, reason)
	}
	for _, reason := range reasons {
		tag, ok := withheldReasonTags[reason]
		if !ok || tag == "" {
			t.Errorf("reason %q has no Held back tag", reason)
			continue
		}
		if got := withheldReasonTag(AdmissionWithheldItem{Reason: reason}, config.HubConfig{}); got != tag {
			t.Errorf("withheldReasonTag(%q) = %q, want %q", reason, got, tag)
		}
	}
	for code, td := range triageHeldTags {
		if td[0] == "" || td[1] == "" {
			t.Errorf("card code %q needs both a tag and hover text, got %q", code, td)
		}
	}
	all := []string{withheldOtherTagPrefix, withheldUnrecordedTag, withheldLabelNote("needs-triage")}
	for _, tag := range withheldReasonTags {
		all = append(all, tag)
	}
	for _, td := range triageHeldTags {
		all = append(all, td[0], td[1])
	}
	for _, s := range all {
		if strings.ContainsAny(s, "\u2014\u2013@") {
			t.Errorf("tag text %q contains an em/en dash or @", s)
		}
	}
}

// An unknown reason is never blank: a dependency row from a degraded observer
// falls back on its Ready condition, any other code is shown as "Other: <code>",
// and a row with no code reads "Reason not recorded".
func TestWithheldReasonTag_UnknownFallsBack(t *testing.T) {
	hub := config.HubConfig{}
	cases := []struct {
		item AdmissionWithheldItem
		want string
	}{
		{AdmissionWithheldItem{Reason: "SomeObserverDown", Ready: "Unknown"}, "Dependency unclear"},
		{AdmissionWithheldItem{Reason: "SomeOtherBlock", Ready: "False"}, "Waiting on another issue"},
		{AdmissionWithheldItem{Reason: "brand_new_gate"}, "Other: brand_new_gate"},
		{AdmissionWithheldItem{}, withheldUnrecordedTag},
	}
	for _, tc := range cases {
		if got := withheldReasonTag(tc.item, hub); got != tc.want {
			t.Errorf("withheldReasonTag(%+v) = %q, want %q", tc.item, got, tc.want)
		}
	}
}

// Label refusals name the label: the default skip labels read as words, the
// hive's configured already-done label is recognised whatever it is, and any
// other label is shown as itself.
func TestWithheldReasonTag_NamesTheLabel(t *testing.T) {
	custom := config.HubConfig{ContributeAlreadyDoneLabel: "status/done"}
	cases := []struct {
		reason, label string
		hub           config.HubConfig
		want          string
	}{
		{contributorAdmissionReasonLabelSkipped, "needs-triage", config.HubConfig{}, "Needs triage"},
		{contributorAdmissionReasonLabelSkipped, "Needs-Triage", config.HubConfig{}, "Needs triage"},
		{contributorAdmissionReasonLabelSkipped, config.DefaultContributeAlreadyDoneLabel, config.HubConfig{}, "Marked already done"},
		{contributorAdmissionReasonLabelSkipped, "status/done", custom, "Marked already done"},
		{contributorAdmissionReasonLabelSkipped, config.DefaultNeedsDecisionLabel, config.HubConfig{}, "Needs a decision"},
		{contributorAdmissionReasonLabelSkipped, config.LegacyNeedsDecisionLabel, config.HubConfig{}, "Needs a decision"},
		{contributorAdmissionReasonLabelSkipped, "epic", config.HubConfig{}, "Epic or tracker"},
		{contributorAdmissionReasonLabelSkipped, "tracking", config.HubConfig{}, "Epic or tracker"},
		{contributorAdmissionReasonLabelSkipped, "discussion", config.HubConfig{}, "Discussion"},
		{contributorAdmissionReasonLabelSkipped, "question", config.HubConfig{}, "Question"},
		{contributorAdmissionReasonLabelSkipped, "wayfinder:grilling", config.HubConfig{}, "Label: wayfinder:grilling"},
		{contributorAdmissionReasonLabelSkipped, "", config.HubConfig{}, "Skip label"},
		{contributorAdmissionReasonWorkflowBlocked, "blocked", config.HubConfig{}, "Blocked"},
		{contributorAdmissionReasonWorkflowBlocked, "", config.HubConfig{}, "Blocked"},
	}
	for _, tc := range cases {
		item := AdmissionWithheldItem{Reason: tc.reason, SkippedLabel: tc.label}
		if got := withheldReasonTag(item, tc.hub); got != tc.want {
			t.Errorf("%s label %q: tag = %q, want %q", tc.reason, tc.label, got, tc.want)
		}
	}
}

// rejectingContributorFilter must agree with the original filter ladder except
// that a verified-done skip label survives to the close-permission gate.
func TestRejectingContributorFilter(t *testing.T) {
	hub := config.HubConfig{
		ContributeDenyTitles:  []string{"WIP"},
		ContributeDenyAuthors: []string{"botty"},
		ContributeDenyLabels:  []string{"wontfix"},
		ContributeRepoFilters: map[string]config.ContributeRepoFilter{
			"org/repo": {LabelsMode: config.FilterModeDeny, DenyLabels: []string{"2-discussing"}},
		},
	}
	cases := []struct {
		name   string
		title  string
		author string
		labels []string
		want   string
	}{
		{name: "all pass", title: "fix thing", author: "human", labels: []string{"bug"}, want: ""},
		{name: "title", title: "WIP thing", author: "human", want: "title"},
		{name: "author", title: "fix thing", author: "botty", want: "author"},
		{name: "label", title: "fix thing", author: "human", labels: []string{"wontfix"}, want: "label"},
		{name: "repo label", title: "fix thing", author: "human", labels: []string{"2-discussing"}, want: "label"},
		{name: "verified done reaches permission gate", title: "fix thing", author: "human", labels: []string{config.DefaultContributeAlreadyDoneLabel}, want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := rejectingContributorFilter(hub, "org/repo", tc.title, tc.author, tc.labels, false); got.Filter != tc.want {
				t.Fatalf("rejectingContributorFilter filter = %q, want %q", got.Filter, tc.want)
			}
		})
	}
}

func TestRejectingContributorFilterPreservesCloseLabelFilters(t *testing.T) {
	done := config.DefaultContributeAlreadyDoneLabel
	for _, tc := range []struct {
		name string
		hub  config.HubConfig
		want bool
	}{
		{
			name: "explicit deny still wins",
			hub:  config.HubConfig{ContributeDenyLabels: []string{done}},
		},
		{
			name: "explicit allow still sees label",
			hub: config.HubConfig{
				ContributeLabelsMode: config.FilterModeAllow,
				ContributeDenyLabels: []string{done},
			},
			want: true,
		},
		{
			name: "custom already-done label reaches permission gate",
			hub:  config.HubConfig{ContributeAlreadyDoneLabel: "status/done"},
			want: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			labels := []string{done}
			if tc.hub.ContributeAlreadyDoneLabel != "" {
				labels = []string{tc.hub.ContributeAlreadyDoneLabel}
			}
			got := rejectingContributorFilter(tc.hub, "org/repo", "fix", "human", labels, false)
			if got.Admitted() != tc.want {
				t.Fatalf("decision = %+v, admitted want %v", got, tc.want)
			}
		})
	}
}

func TestWithheldRepoFilterItemNamesRepoOverride(t *testing.T) {
	cand := withheldCandidate{repoFull: "org/repo", title: "fix"}
	item := withheldFilterItem(cand, config.ContributeFilterDecision{
		Scope:  "repo",
		Repo:   "org/repo",
		Filter: "label",
		Mode:   config.FilterModeDeny,
		Match:  "2-discussing",
	})
	if item.FilterScope != "repo" || item.FilterMatch != "2-discussing" {
		t.Fatalf("filter evidence not exposed: %+v", item)
	}
	if !strings.Contains(item.Detail, "Repo filter label \"2-discussing\" denied for org/repo") {
		t.Fatalf("detail = %q", item.Detail)
	}
}

func TestRepoContributeFiltersAgreeBetweenSelectionAndWithheld(t *testing.T) {
	hub := config.HubConfig{
		ContributeSkipLabels: []string{"blocked"},
		ContributeLabelsMode: config.FilterModeDeny,
		ContributeDenyLabels: []string{"hold"},
		ContributeRepoFilters: map[string]config.ContributeRepoFilter{
			"org/a": {LabelsMode: config.FilterModeDeny, DenyLabels: []string{"2-discussing"}},
			"org/c": {LabelsMode: config.FilterModeAllow, DenyLabels: []string{"3-clanker-queue"}},
		},
	}
	cases := []struct {
		name       string
		repo       string
		labels     []string
		wantAdmit  bool
		wantScope  string
		wantMatch  string
		wantDetail string
	}{
		{
			name:       "repo deny narrows only that repo",
			repo:       "org/a",
			labels:     []string{"2-discussing"},
			wantScope:  "repo",
			wantMatch:  "2-discussing",
			wantDetail: "Repo filter label \"2-discussing\" denied for org/a",
		},
		{
			name:      "sibling repo not narrowed by deny override",
			repo:      "org/b",
			labels:    []string{"2-discussing"},
			wantAdmit: true,
		},
		{
			name:       "hive deny still wins over repo allow",
			repo:       "org/c",
			labels:     []string{"hold", "3-clanker-queue"},
			wantScope:  "hive",
			wantMatch:  "hold",
			wantDetail: "Rejected by the contributor label filter",
		},
		{
			name:       "repo allow narrows matching repo",
			repo:       "org/c",
			labels:     []string{"bug"},
			wantScope:  "repo",
			wantMatch:  "3-clanker-queue",
			wantDetail: "Repo filter label \"3-clanker-queue\" required for org/c",
		},
		{
			name:      "repo allow admits matching repo label",
			repo:      "org/c",
			labels:    []string{"3-clanker-queue"},
			wantAdmit: true,
		},
		{
			name:      "repo allow does not affect siblings",
			repo:      "org/b",
			labels:    []string{"bug"},
			wantAdmit: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			selectionDecision := hub.EvaluateContributeFilters(tc.repo, "fix", "human", tc.labels)
			withheldDecision := rejectingContributorFilter(hub, tc.repo, "fix", "human", tc.labels, false)
			if selectionDecision != withheldDecision {
				t.Fatalf("selection decision %+v disagrees with withheld decision %+v", selectionDecision, withheldDecision)
			}
			if selectionDecision.Admitted() != tc.wantAdmit {
				t.Fatalf("admitted = %v, want %v (decision %+v)", selectionDecision.Admitted(), tc.wantAdmit, selectionDecision)
			}
			if tc.wantAdmit {
				return
			}
			if selectionDecision.Scope != tc.wantScope || selectionDecision.Match != tc.wantMatch {
				t.Fatalf("scope/match = %q/%q, want %q/%q", selectionDecision.Scope, selectionDecision.Match, tc.wantScope, tc.wantMatch)
			}
			item := withheldFilterItem(withheldCandidate{repoFull: tc.repo, title: "fix"}, withheldDecision)
			if item.FilterScope != tc.wantScope || item.FilterMatch != tc.wantMatch {
				t.Fatalf("withheld item = %+v, want scope %q match %q", item, tc.wantScope, tc.wantMatch)
			}
			if item.Detail != tc.wantDetail {
				t.Fatalf("detail = %q, want %q", item.Detail, tc.wantDetail)
			}
		})
	}
}

// TestMergedPRClaimDetail_NamesTheMergeNotAnOpenPR pins the merged_pr_claim
// sentence: what fixed the issue, how long ago it merged, that the hold waits
// for the issue to close, and (for a settled claim only) when a maintainer is
// asked. It never says "open" or "existing" about a merged PR.
func TestMergedPRClaimDetail_NamesTheMergeNotAnOpenPR(t *testing.T) {
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name  string
		claim ghpkg.IssueClaim
		want  string
	}{
		{"merged PR today", ghpkg.IssueClaim{PRNumber: 133, MergedPR: true, MergedAt: now.Add(-3 * time.Hour)},
			"Fixed by merged PR #133 less than a day ago; waiting for the issue to be closed. After 7 days a maintainer is asked to close it or say what remains"},
		{"merged-PR verdict", ghpkg.IssueClaim{PRNumber: 544, MergedPR: true, MergedAt: now.Add(-50 * time.Hour), Source: ghpkg.ClaimSourceVerdict},
			"Fixed by a verified no_work_needed verdict citing merged PR #544 2 days ago; waiting for the issue to be closed. After 7 days a maintainer is asked to close it or say what remains"},
		{"commit verdict", ghpkg.IssueClaim{MergedPR: true, MergedAt: now.Add(-25 * time.Hour), Source: ghpkg.ClaimSourceVerdict},
			"Fixed by a verified no_work_needed verdict 1 day ago; waiting for the issue to be closed. After 7 days a maintainer is asked to close it or say what remains"},
		{"external merged PR", ghpkg.IssueClaim{PRNumber: 77, ExternalAuthor: true, Closing: true, MergedPR: true, MergedAt: now.Add(-3 * time.Hour)},
			"Fixed by merged PR #77 less than a day ago; waiting for the issue to be closed"},
		{"no merge time recorded", ghpkg.IssueClaim{PRNumber: 78, ExternalAuthor: true, MergedPR: true},
			"Fixed by merged PR #78; waiting for the issue to be closed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := mergedPRClaimDetail(tc.claim, now)
			if got != tc.want {
				t.Fatalf("detail = %q, want %q", got, tc.want)
			}
			if strings.ContainsAny(got, "\u2014\u2013@") {
				t.Fatalf("detail = %q contains an em/en dash or @", got)
			}
		})
	}
}

// mergedClaimStaleDetail says "merged" only when the ledger records a merge
// (a verdict citing an open PR that later closed unmerged used to read
// "citing merged PR #N"). Merged-PR, commit and plain merged claims keep their text.
func TestMergedClaimStaleDetail_SaysMergedOnlyForAMerge(t *testing.T) {
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	at := now.Add(-9 * 24 * time.Hour)
	cases := []struct {
		name  string
		claim ghpkg.IssueClaim
		want  string
	}{
		{"merged PR", ghpkg.IssueClaim{PRNumber: 133, MergedPR: true, MergedAt: at}, "Fixed by merged PR #133 9 days ago"},
		{"merged-PR verdict", ghpkg.IssueClaim{PRNumber: 544, MergedPR: true, MergedAt: at, Source: ghpkg.ClaimSourceVerdict}, "Fixed by a verified no_work_needed verdict citing merged PR #544 9 days ago"},
		{"commit verdict", ghpkg.IssueClaim{MergedPR: true, MergedAt: at, Source: ghpkg.ClaimSourceVerdict}, "Fixed by a verified no_work_needed verdict 9 days ago"},
		// Unreachable through admission (an open-PR verdict is never
		// settled, so never stale); only the merge wording is pinned.
		{"open-PR verdict", ghpkg.IssueClaim{PRNumber: 544, Reference: true, ExternalAuthor: true, FirstObservedAt: at, Source: ghpkg.ClaimSourceVerdict}, "citing PR #544"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := mergedClaimStaleDetail(tc.claim, now)
			if tc.claim.MergedPR {
				if !strings.HasPrefix(got, tc.want) {
					t.Fatalf("detail = %q, want prefix %q", got, tc.want)
				}
				return
			}
			if !strings.Contains(got, tc.want) || strings.Contains(strings.ToLower(got), "merged") {
				t.Fatalf("detail = %q, want %q and no mention of a merge", got, tc.want)
			}
		})
	}
}
