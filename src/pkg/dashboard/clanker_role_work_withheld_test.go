package dashboard

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The role-work offerable-depth regression suite. Measured live on a hosted
// hive (2026-12-20):
// GET /api/contribute/role-work?role=scanner returned a claimed issue and an
// issue covered by an open PR as its items, the cluster autoscaler kept
// scanner replicas up for them, and the dispatcher refused both - while an
// eligible unclaimed item in a second repository was silently absent from
// the relay's "N listed items were not offered to you" summary, so it was
// never dispatched either. The lane must report OFFERABLE depth, not raw lane
// size, and account for every item: offered, or withheld with its reason.

// roleWorkWithheldTestServer builds the live incident's shape: a first
// repository with a claimed issue, an issue covered by an open PR and a
// tracker, and a second repository (the buzzsaw shape) with one eligible
// unclaimed issue the dispatcher would happily assign.
func roleWorkWithheldTestServer(t *testing.T) *Server {
	t.Helper()
	s := localClankerTestServer(t)
	cfg := s.deps.Config
	cfg.Agents["scanner"] = config.AgentConfig{Role: "scanner", Enabled: true, LaneKeywords: []string{"bug"}}
	cfg.Hub.ClankerAgentRoles = []string{"scanner"}
	cfg.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "scanner"}}
	// The issue claim on #1 is read off the enumerated issue map, which only
	// carries claim fields while the claims ledger is enabled.
	cfg.Governor.Claims.Enabled = true
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted",
	})
	// #2 is covered by an external contributor's open PR (#900): the
	// duplicate-PR claim ledger's signal (#3768).
	s.deps.IssueClaimed = func(repo string, number int) (ghpkg.IssueClaim, bool) {
		if repo == "myorg/repo1" && number == 2 {
			return externalClaim(repo, number), true
		}
		return ghpkg.IssueClaim{}, false
	}
	expires := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	// The scanner lane matches the board's actionable band, not keywords
	// (#25683): every fixture carries stage/010-actionable the way real
	// scanner work does. The claimed issue additionally carries the
	// enumerator's claim_advisory — the deliberately-not-honoured-claim shape
	// (#13579) — which keeps it IN the band (scannerLaneClaimable skips the
	// claim check for advisory claims) while the admission ladder still
	// withholds it: exactly the incident's row, actionable-looking but not
	// offerable.
	scannerBand := []any{"stage/010-actionable"}
	s.statusMu.Lock()
	s.status = &StatusPayload{
		Repos: []FrontendRepo{
			{
				Name: "repo1",
				Full: "myorg/repo1",
				ActionableIssues: []any{
					map[string]any{
						"number": 1.0, "title": "bug claimed by a contributor", "author": "bob",
						"url": "https://github.com/myorg/repo1/issues/1",
						// A live issue claim (#8380): Karibhou is on it.
						"claimed_by": "Karibhou", "claim_expires_at": expires,
						"claim_advisory": "cool-off",
						"labels":         scannerBand,
					},
					map[string]any{
						"number": 2.0, "title": "bug covered by an open PR", "author": "bob",
						"url":    "https://github.com/myorg/repo1/issues/2",
						"labels": scannerBand,
					},
					map[string]any{
						"number": 3.0, "title": "bug that is really a tracker", "author": "bob",
						"url": "https://github.com/myorg/repo1/issues/3",
						// The enumerator's tracker flag: coordination-only,
						// its children carry the work.
						"is_tracker": true,
						"labels":     scannerBand,
					},
				},
			},
			{
				Name: "buzzsaw",
				Full: "hivecommons/buzzsaw",
				ActionableIssues: []any{
					map[string]any{
						"number": 14.0, "title": "ordinary bug in the saw", "author": "bob",
						"url":    "https://github.com/hivecommons/buzzsaw/issues/14",
						"labels": scannerBand,
					},
				},
			},
		},
	}
	s.statusMu.Unlock()
	return s
}

// roleWorkWithheldByNumber indexes the response's withheld rows by number.
func roleWorkWithheldByNumber(resp clankerRoleWorkResponse) map[int]clankerRoleWorkWithheld {
	out := map[int]clankerRoleWorkWithheld{}
	for _, w := range resp.Withheld {
		out[w.Number] = w
	}
	return out
}

// TestRoleWorkWithheldListsEveryRefusedItem is the fix's pin: a
// claimed-by-another, a PR-covered and a tracker item each appear in
// role-work's withheld list with the right reason and are excluded from
// items, while the eligible unclaimed item in the second repository is
// offered - and both totals say which is which.
func TestRoleWorkWithheldListsEveryRefusedItem(t *testing.T) {
	s := roleWorkWithheldTestServer(t)
	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=scanner", "alice")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var resp clankerRoleWorkResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Items) != 1 || resp.Items[0].Repo != "hivecommons/buzzsaw" || resp.Items[0].Number != 14 {
		t.Fatalf("items = %+v, want only the offerable buzzsaw #14", resp.Items)
	}
	if resp.OfferableTotal != 1 {
		t.Fatalf("offerable_total = %d, want 1", resp.OfferableTotal)
	}
	if resp.LaneTotal != 4 || resp.Total != 4 {
		t.Fatalf("lane_total = %d, total = %d, want 4/4 (3 withheld + 1 offerable)", resp.LaneTotal, resp.Total)
	}
	withheld := roleWorkWithheldByNumber(resp)
	if len(withheld) != 3 {
		t.Fatalf("withheld = %+v, want the three refused items", resp.Withheld)
	}
	// Claimed by another worker: the relay prints claimed_by_pr.
	w := withheld[1]
	if w.Reason != contributorAdmissionReasonIssueClaim || w.Filtered != filterAdmission {
		t.Fatalf("#1 withheld = %+v, want reason %q / filtered %q", w, contributorAdmissionReasonIssueClaim, filterAdmission)
	}
	if w.Short != "claimed by @Karibhou" || w.ClaimedBy != "Karibhou" {
		t.Fatalf("#1 withheld short = %q, claimed_by = %q, want claimed by @Karibhou", w.Short, w.ClaimedBy)
	}
	// Covered by an open PR: the same filtered key, the covering PR named.
	w = withheld[2]
	if w.Reason != contributorAdmissionReasonOpenPRClaim || w.Filtered != filterAdmission {
		t.Fatalf("#2 withheld = %+v, want reason %q / filtered %q", w, contributorAdmissionReasonOpenPRClaim, filterAdmission)
	}
	if w.Short != "covered by #900" || !strings.Contains(w.ClaimURL, "/pull/900") {
		t.Fatalf("#2 withheld short = %q, claim_url = %q, want covered by #900", w.Short, w.ClaimURL)
	}
	// Tracker: the excluded key, not claimed_by_pr.
	w = withheld[3]
	if w.Reason != withheldReasonTracker || w.Filtered != filterExcluded || w.Short != "tracker" {
		t.Fatalf("#3 withheld = %+v, want reason %q / filtered %q / short %q", w, withheldReasonTracker, filterExcluded, "tracker")
	}
}

// TestRoleWorkAndDispatcherAgreeOnOfferable pins the agreement the live
// incident broke: the item the lane offers is the item the dispatcher
// assigns, and an item the dispatcher drops for a repository-level reason is
// never silently absent - it is counted in the refused-ready summary and
// listed in the lane's withheld rows.
func TestRoleWorkAndDispatcherAgreeOnOfferable(t *testing.T) {
	s := roleWorkWithheldTestServer(t)
	hub := s.contributeHub
	conn := &ContributorConnection{
		profile:      &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted"},
		role:         "scanner",
		clankerAgent: true,
		lastPong:     time.Now(),
	}
	// The offered set: the dispatcher assigns exactly the buzzsaw item the
	// lane offers.
	msg := hub.selectTask(conn)
	if msg == nil || msg.Type != "task_assign" || msg.Number != 14 || msg.Repo != "hivecommons/buzzsaw" {
		t.Fatalf("selectTask = %+v, want task_assign of hivecommons/buzzsaw#14", msg)
	}

	// The repository goes unmintable (renamed, dropped from the App
	// installation): the dispatcher skips it, and the skip must be COUNTED -
	// measured live, this is the drop that made an eligible item invisible.
	hub.markRepoUnmintable("hivecommons/buzzsaw", time.Now())
	fresh := &ContributorConnection{
		profile:      &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted"},
		role:         "scanner",
		clankerAgent: true,
		lastPong:     time.Now(),
	}
	msg = hub.selectTask(fresh)
	if msg == nil || msg.Type != "task_unavailable" {
		t.Fatalf("selectTask after unmintable = %+v, want task_unavailable", msg)
	}
	if msg.Filtered[taskUnavailableRepoUnmintable] == 0 {
		t.Fatalf("filtered = %v, want %s > 0 so the relay's not-offered summary accounts for buzzsaw", msg.Filtered, taskUnavailableRepoUnmintable)
	}
	if msg.Filtered[filterAdmission] < 2 || msg.Filtered[filterExcluded] != 1 {
		t.Fatalf("filtered = %v, want the claimed and tracker drops counted too", msg.Filtered)
	}

	// And the lane says the same thing: buzzsaw #14 moves from items to
	// withheld with the repository's reason, never vanishing.
	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=scanner", "alice")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var resp clankerRoleWorkResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, it := range resp.Items {
		if it.Repo == "hivecommons/buzzsaw" {
			t.Fatalf("unmintable repo's item still offered: %+v", it)
		}
	}
	w, ok := roleWorkWithheldByNumber(resp)[14]
	if !ok {
		t.Fatalf("buzzsaw #14 silently dropped from the lane: items %+v withheld %+v", resp.Items, resp.Withheld)
	}
	if w.Reason != withheldReasonRepoUnmintable || w.Filtered != taskUnavailableRepoUnmintable {
		t.Fatalf("buzzsaw #14 withheld = %+v, want reason %q", w, withheldReasonRepoUnmintable)
	}
}

// TestStageTrackerMarksWithheldIssues pins the board half: an issue the ONE
// admission ladder withholds while its stage still reads actionable carries
// its reason on the row, and the caption stops claiming "waiting for the
// scanner" for work nobody will be handed.
func TestStageTrackerMarksWithheldIssues(t *testing.T) {
	_, s := covK2Hub(t)
	cfg := s.deps.Config
	cfg.Governor.Claims.Enabled = true
	expires := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	s.statusMu.Lock()
	s.status = &StatusPayload{
		Repos: []FrontendRepo{{
			Name: "repo1",
			Full: "myorg/repo1",
			ActionableIssues: []any{
				map[string]any{
					"number": 7.0, "title": "bug claimed by a contributor", "author": "bob",
					"claimed_by": "Karibhou", "claim_expires_at": expires,
				},
				map[string]any{
					"number": 8.0, "title": "ordinary bug", "author": "bob",
				},
				map[string]any{
					"number": 9.0, "title": "bug that is really a tracker", "author": "bob",
					"is_tracker": true,
				},
			},
		}},
	}
	s.statusMu.Unlock()
	qualify := func(r string) string { return r }
	items := []StageTrackerItem{
		{Kind: "issue", Repo: "myorg/repo1", Number: 7, Stage: stagelabels.Actionable.Number(),
			Caption: "Triaged and eligible; waiting for the scanner to pick it up", Actor: "scanner"},
		{Kind: "issue", Repo: "myorg/repo1", Number: 8, Stage: stagelabels.Actionable.Number(),
			Caption: "Triaged and eligible; waiting for the scanner to pick it up", Actor: "scanner"},
		{Kind: "issue", Repo: "myorg/repo1", Number: 9, Stage: stagelabels.Actionable.Number(),
			Caption: "Triaged and eligible; waiting for the scanner to pick it up", Actor: "scanner"},
	}
	s.stageTrackerApplyWithheld(items, s.status, qualify)
	if items[0].Withheld == nil {
		t.Fatal("#7 (claimed by @Karibhou) carries no withheld reason")
	}
	if got := items[0].Withheld.Short; got != "claimed by @Karibhou" {
		t.Fatalf("#7 short = %q, want claimed by @Karibhou", got)
	}
	if items[0].Withheld.Filtered != filterAdmission {
		t.Fatalf("#7 filtered = %q, want %q", items[0].Withheld.Filtered, filterAdmission)
	}
	// The row's own caption no longer says the scanner will pick it up
	// (hivecommons/hive#26501): the withheld reason rides the payload (the
	// board draws its chip from it) AND rewrites the caption, actor and
	// next-move line that would otherwise claim scanner work.
	if items[1].Withheld != nil {
		t.Fatalf("#8 (offerable) wrongly withheld: %+v", items[1].Withheld)
	}
	if !strings.Contains(items[0].Caption, "Withheld from agents") || strings.Contains(items[0].Caption, "waiting for the scanner") {
		t.Fatalf("#7 caption = %q, want the withheld reason, not a scanner wait", items[0].Caption)
	}
	if items[2].Withheld == nil || items[2].Withheld.Reason != withheldReasonTracker || items[2].Withheld.Short != "tracker" {
		t.Fatalf("#9 withheld = %+v, want the tracker reason", items[2].Withheld)
	}
}

// TestRoleWorkLaneTotalCountsPastTheWithheldPageCap pins the totals' honesty:
// the withheld array is one page (capped at clankerLaneWorkMaxLimit rows),
// but lane_total and total count every withheld item, so a lane with more
// withheld work than one page still reports its true depth instead of
// silently shrinking.
func TestRoleWorkLaneTotalCountsPastTheWithheldPageCap(t *testing.T) {
	s := roleWorkTestServer(t)
	// One disabled repository holding more actionable issues than the
	// withheld page carries: every one of them is withheld for the same
	// repository-level reason.
	s.deps.Config.Hub.DisabledRepos = []string{"myorg/repo1"}
	issues := make([]any, 0, clankerLaneWorkMaxLimit+5)
	for i := 1; i <= clankerLaneWorkMaxLimit+5; i++ {
		issues = append(issues, map[string]any{
			"number": float64(i), "title": "bug in a disabled repository", "author": "bob",
			// The scanner lane matches the board's actionable band (#25683).
			"labels": []any{"stage/010-actionable"},
		})
	}
	s.statusMu.Lock()
	s.status.Repos[0].ActionableIssues = issues
	s.statusMu.Unlock()

	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=scanner", "alice")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var resp clankerRoleWorkResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Items) != 0 || resp.OfferableTotal != 0 {
		t.Fatalf("items = %d (offerable_total %d), want nothing offerable in a disabled repository", len(resp.Items), resp.OfferableTotal)
	}
	if len(resp.Withheld) != clankerLaneWorkMaxLimit {
		t.Fatalf("withheld page = %d rows, want the %d-row cap", len(resp.Withheld), clankerLaneWorkMaxLimit)
	}
	want := clankerLaneWorkMaxLimit + 5
	if resp.LaneTotal != want || resp.Total != want {
		t.Fatalf("lane_total = %d, total = %d, want %d: the totals must count past the page cap", resp.LaneTotal, resp.Total, want)
	}
	if resp.Withheld[0].Reason != withheldReasonDisabledRepo || resp.Withheld[0].Filtered != filterDisabledRepo {
		t.Fatalf("withheld row = %+v, want the disabled-repository reason", resp.Withheld[0])
	}
}

// TestWithheldShortPhraseCoversTheWholeVocabulary pins that every reason
// code the ladder or the dispatcher's filtered map can emit renders a short
// phrase — words, never the raw snake_case code — so a future code cannot
// reach the lane and the board in a different register than the Withheld
// panel (the completeness rule withheldReasonTags already carries). The
// filteredMapKeys set is included because repoRefusal reasons ARE filtered
// keys: missing_forgejo_credential reached the lane as its own raw code
// until this test's set covered it.
func TestWithheldShortPhraseCoversTheWholeVocabulary(t *testing.T) {
	vocabulary := map[string]bool{}
	for reason := range withheldReasonLabels {
		vocabulary[reason] = true
	}
	for reason := range withheldReasonTags {
		vocabulary[reason] = true
	}
	for reason := range filteredMapKeys {
		vocabulary[reason] = true
	}
	if len(vocabulary) == 0 {
		t.Fatal("no reason vocabulary to check")
	}
	for reason := range vocabulary {
		got := withheldShortPhrase(AdmissionWithheldItem{Reason: reason})
		if strings.TrimSpace(got) == "" {
			t.Errorf("reason %q renders an empty short phrase", reason)
			continue
		}
		if strings.Contains(got, "_") {
			t.Errorf("reason %q renders its raw code %q as the short phrase; give it words", reason, got)
		}
	}
}

// TestStageTrackerCoveredIssueWord pins the covering-PR clause the
// "Needs remediation · unclaimed" chevron carries: a red PR nobody holds
// names the issues it holds back, so the operator reading that word beside a
// non-empty role-work lane can tell the work is not on offer.
func TestStageTrackerCoveredIssueWord(t *testing.T) {
	if got := stageTrackerCoveredIssueWord(&StageTrackerItem{}); got != "" {
		t.Fatalf("no linked issues = %q, want empty", got)
	}
	pr := &StageTrackerItem{Kind: "pr", LinkedIssues: []StageTrackerLinkedIssue{
		{Number: 25244, State: "open"}, {Number: 25245, State: "open"}, {Number: 25246, State: "open"},
	}}
	if got := stageTrackerCoveredIssueWord(pr); got != "covers #25244, #25245 +1" {
		t.Fatalf("covered word = %q, want covers #25244, #25245 +1", got)
	}
	pr.LinkedIssues = append(pr.LinkedIssues, StageTrackerLinkedIssue{Number: 25247, State: "closed"})
	if got := stageTrackerCoveredIssueWord(pr); got != "covers #25244, #25245 +1" {
		t.Fatalf("covered word with a closed issue = %q, want closed issues ignored", got)
	}
}
