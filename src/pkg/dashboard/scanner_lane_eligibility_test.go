package dashboard

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The scanner-lane eligibility regression suite. Measured live on
// hosted-kubestellar-hive-ojv6 (2026-12-20 15:43Z): GET
// /api/contribute/role-work?role=scanner returned total: 2 — an issue already
// covered by PR #25679 and an unstaged ("New · waiting for the stage-label
// pass") issue — while the board listed five genuinely eligible, unclaimed,
// uncovered stage/010-actionable issues ("Triaged and eligible; waiting for
// the scanner to pick it up"). The lane's keyword matcher had selected work
// by the scanner role's lane_keywords / detect_keywords, so a plain
// actionable issue whose title says none of those words was invisible to the
// scanner while a covered or unstaged issue whose title carried one was
// offered. The lane must agree with the board's actionable band.

// scannerIncidentIssues is the live incident's shape, titles chosen to carry
// NONE of the scanner role's default keywords (bug, triage, typo, fix,
// scanner, issue) so the suite proves the band, not a keyword.
func scannerIncidentIssues() map[string][]map[string]any {
	return map[string][]map[string]any{
		"hivecommons/benchmarks": {
			// #105 and #106: stage/010-actionable, unclaimed, uncovered, no
			// scanner keyword anywhere — the board's "Triaged and eligible"
			// rows the lane omitted.
			{"number": float64(105), "title": "Document the retry budget knobs in the tuning guide", "author": "dana",
				"labels": []any{"stage/010-actionable"}, "age_minutes": float64(90), "url": "https://x/105"},
			{"number": float64(106), "title": "Dashboard tile for replica lag drifts after a reconnect", "author": "dana",
				"labels": []any{"stage/010-actionable"}, "age_minutes": float64(300), "url": "https://x/106"},
			// #108: stage 0 — the board's "New · waiting for the stage-label
			// pass" row the lane nonetheless offered.
			{"number": float64(108), "title": "Add a card for overnight sweep durations", "author": "dana",
				"age_minutes": float64(15), "url": "https://x/108"},
		},
		"hivecommons/pluk": {
			{"number": float64(554), "title": "Adopters page lists a moved repository", "author": "lee",
				"labels": []any{"stage/010-actionable"}, "age_minutes": float64(120), "url": "https://x/554"},
		},
		"hivecommons/hive": {
			{"number": float64(23833), "title": "Relay status row loses the hive name after a rename", "author": "dana",
				"labels": []any{"stage/010-actionable"}, "age_minutes": float64(600), "url": "https://x/23833"},
			// #25677: covered by PR #25679 — the board's "An open PR covers
			// this issue" row the lane offered anyway.
			{"number": float64(25677), "title": "Role-work lane lists covered work", "author": "dana",
				"labels": []any{"stage/040-covered-by-pr"}, "age_minutes": float64(45), "url": "https://x/25677"},
		},
	}
}

// setMultiRepoStatus installs a status with one FrontendRepo per entry, so a
// test can shape the cross-repository board the live incident showed.
func setMultiRepoStatus(s *Server, repos map[string][]map[string]any) {
	frontend := make([]FrontendRepo, 0, len(repos))
	for full, issues := range repos {
		anyIssues := make([]any, len(issues))
		for i, iss := range issues {
			anyIssues[i] = iss
		}
		name := full
		if i := strings.LastIndex(full, "/"); i >= 0 {
			name = full[i+1:]
		}
		frontend = append(frontend, FrontendRepo{Name: name, Full: full, ActionableIssues: anyIssues})
	}
	s.statusMu.Lock()
	s.status = &StatusPayload{Repos: frontend}
	s.statusMu.Unlock()
}

// TestScannerLaneReturnsTheBoardsActionableBand is the incident pin: the
// scanner lane lists exactly the issues the board shows as actionable and
// uncovered, across every repository, and never a PR-covered or unstaged one.
func TestScannerLaneReturnsTheBoardsActionableBand(t *testing.T) {
	s := localClankerTestServer(t)
	cfg := s.deps.Config
	cfg.Agents["scanner"] = config.AgentConfig{Role: "scanner", Enabled: true, LaneKeywords: []string{"bug"}}
	cfg.Hub.ClankerAgentRoles = []string{"scanner"}
	cfg.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "scanner"}}
	// An isolated stage store: the record-vs-label precedence below must not
	// read (or write) the process-wide one.
	s.stageStore = stagelabels.NewStore("", nil)
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted",
	})
	setMultiRepoStatus(s, scannerIncidentIssues())

	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=scanner", "alice")
	if rec.Code != http.StatusOK {
		t.Fatalf("role-work status %d: %s", rec.Code, rec.Body.String())
	}
	var resp clankerRoleWorkResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode lane: %v", err)
	}
	want := map[string]bool{
		"hivecommons/benchmarks#105": false,
		"hivecommons/benchmarks#106": false,
		"hivecommons/pluk#554":       false,
		"hivecommons/hive#23833":     false,
	}
	for _, it := range resp.Items {
		key := it.Repo + "#" + strconv.Itoa(it.Number)
		if _, listed := want[key]; !listed {
			t.Errorf("lane offered %s, which the board does not show as actionable-and-uncovered", key)
			continue
		}
		want[key] = true
	}
	for key, listed := range want {
		if !listed {
			t.Errorf("lane omitted %s, which the board shows as actionable-and-uncovered", key)
		}
	}
	// The lane offers the board's actionable band, but its totals describe the
	// WHOLE actionable set: every row is offered or withheld with a reason
	// (#25812). Here the covered #25677 and the unstaged #108 are withheld, so
	// six actionable rows split 4 offerable + 2 withheld.
	if resp.OfferableTotal != len(want) {
		t.Fatalf("offerable_total = %d, want %d (the actionable band)", resp.OfferableTotal, len(want))
	}
	if resp.ActionableTotal != 6 || resp.Total != 6 || resp.LaneTotal != 6 {
		t.Fatalf("actionable_total = %d, total = %d, lane_total = %d, want 6/6/6 (4 offerable + 2 withheld)",
			resp.ActionableTotal, resp.Total, resp.LaneTotal)
	}
	withheld := roleWorkWithheldByNumber(resp)
	for _, n := range []int{108, 25677} {
		w, ok := withheld[n]
		if !ok {
			t.Fatalf("#%d is actionable on the board but absent from items and withheld: %+v", n, resp.Withheld)
		}
		if w.Reason != filterRoleMismatch {
			t.Fatalf("#%d withheld reason = %q, want %q", n, w.Reason, filterRoleMismatch)
		}
		if w.Detail == "" || w.Detail == w.Reason {
			t.Errorf("#%d detail = %q, want a sentence and not the raw code", n, w.Detail)
		}
	}
}

// TestScannerLanePredicate pins the predicate's three rules on the incident's
// own shapes: (a) a plain stage/010-actionable issue with no open PR is IN,
// (b) a PR-covered issue is NOT — by label and by stage record — and
// (c) an unstaged (stage 0) issue is NOT, whatever its title says.
func TestScannerLanePredicate(t *testing.T) {
	hub, s := scannerClankerHub(t, []string{"bug"})
	s.stageStore = stagelabels.NewStore("", nil)

	actionable := map[string]any{
		"number": float64(105), "title": "Document the retry budget knobs in the tuning guide",
		"labels": []any{"stage/010-actionable"},
	}
	if !hub.issueMatchesAgentRole("scanner", "hivecommons/benchmarks", actionable) {
		t.Fatal("(a) an unlabelled-except-stage/010-actionable issue with no open PR must be in the scanner lane")
	}

	coveredByLabel := map[string]any{
		"number": float64(25677), "title": "Role-work lane lists covered work",
		"labels": []any{"stage/040-covered-by-pr"},
	}
	if hub.issueMatchesAgentRole("scanner", "hivecommons/hive", coveredByLabel) {
		t.Fatal("(b) a PR-covered issue (stage/040-covered-by-pr) must not be in the scanner lane")
	}

	// The same coverage known only to the stage store (the label write has
	// not landed): the board reads the record, so the lane must too.
	coveredByRecord := map[string]any{
		"number": float64(25678), "title": "Covered work whose label write has not landed",
		"labels": []any{"stage/010-actionable"},
	}
	s.stageStore.Observe(stagelabels.Key("hivecommons/hive", 25678), stagelabels.CoveredByPR, "open pr")
	if hub.issueMatchesAgentRole("scanner", "hivecommons/hive", coveredByRecord) {
		t.Fatal("(b) an issue whose stage RECORD says covered-by-pr must not be in the scanner lane")
	}

	unstaged := map[string]any{
		"number": float64(108), "title": "Add a card for overnight sweep durations",
	}
	if hub.issueMatchesAgentRole("scanner", "hivecommons/benchmarks", unstaged) {
		t.Fatal("(c) an unstaged (stage 0) issue must not be in the scanner lane")
	}
	// A title that carries a scanner keyword changes nothing: the band is the
	// stage, not the words.
	unstagedKeyword := map[string]any{
		"number": float64(109), "title": "ordinary bug in the parser",
	}
	if hub.issueMatchesAgentRole("scanner", "hivecommons/benchmarks", unstagedKeyword) {
		t.Fatal("(c) an unstaged issue must not enter the lane on a title keyword")
	}
}

// TestScannerLanePredicateClaimAndTriage pins the two remaining board rules:
// a live claim takes an issue out of the band (the board promotes the row to
// Claimed), and stage/015-triage-needed stays in it (the scanner claims from
// 015 exactly as from 010; see the TriageNeeded entry in stagelabels.Table).
func TestScannerLanePredicateClaimAndTriage(t *testing.T) {
	hub, s := scannerClankerHub(t, nil)
	s.stageStore = stagelabels.NewStore("", nil)
	s.deps.Config.Governor.Claims.Enabled = true

	claimed := map[string]any{
		"number": float64(110), "title": "Document the retry budget knobs in the tuning guide",
		"labels":     []any{"stage/010-actionable"},
		"claimed_by": "karim", "claim_source": "marker",
		"claim_expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	}
	if hub.issueMatchesAgentRole("scanner", "hivecommons/benchmarks", claimed) {
		t.Fatal("a live-claimed issue must not be in the scanner lane: the board shows it Claimed")
	}

	triageNeeded := map[string]any{
		"number": float64(111), "title": "Add a card for overnight sweep durations",
		"labels": []any{"stage/015-triage-needed"},
	}
	if !hub.issueMatchesAgentRole("scanner", "hivecommons/benchmarks", triageNeeded) {
		t.Fatal("a stage/015-triage-needed issue must be in the scanner lane: the scanner claims from 015 exactly as from 010")
	}

	// ClaimAdvisory is the enumerator's signal that the live-claim filter
	// deliberately did NOT honour the claim: the issue stays actionable.
	advisory := map[string]any{
		"number": float64(112), "title": "Add a card for overnight sweep durations",
		"labels":     []any{"stage/010-actionable"},
		"claimed_by": "karim", "claim_source": "marker",
		"claim_expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		"claim_advisory":   "contributor-cooloff",
	}
	if !hub.issueMatchesAgentRole("scanner", "hivecommons/benchmarks", advisory) {
		t.Fatal("a claim the live-claim filter did not honour (claim_advisory) must leave the issue in the band")
	}
}

// TestScannerSelectTaskReachesActionableWork pins the relay half of the
// incident: the websocket selector, which reads the same matcher, hands a
// scanner relay one of the board's actionable issues instead of answering
// no_matching_work beside a board that says work is waiting.
func TestScannerSelectTaskReachesActionableWork(t *testing.T) {
	hub, s := scannerClankerHub(t, []string{"bug"})
	s.stageStore = stagelabels.NewStore("", nil)
	setMultiRepoStatus(s, scannerIncidentIssues())
	msg := hub.selectTask(scannerClankerConn())
	if msg == nil || msg.Type != "task_assign" {
		t.Fatalf("scanner relay should receive one of the board's actionable issues, got %+v", msg)
	}
	switch msg.Number {
	case 105, 106, 554, 23833:
		// One of the eligible rows.
	default:
		t.Fatalf("scanner relay was assigned #%d, which the board does not show as actionable-and-uncovered", msg.Number)
	}
}
