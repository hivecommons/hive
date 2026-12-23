package dashboard

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The 2026-12-21 role-work lane exhaustiveness regression suite.
//
// Measured live on hivecommons/hive: GET /api/contribute/role-work?role=scanner
// answered items=0, withheld=4 while the board counted 10 actionable issues.
// Three actionable issues appeared in NEITHER list:
//
//   - hivecommons/hive#25484 (triage/accepted, blocked, approved-direction,
//     hive/selfreport)
//   - hivecommons/quorum-companion#148 (needs-human, partially-addressed,
//     approved-direction, agent/strategist, agent/unknown, roadmap)
//   - hivecommons/hive#23833 (meta-tracker, help wanted, verified-open,
//     partially-addressed)
//
// The board read "triaged and eligible, waiting for the scanner to pick it
// up" on all three; the lane's role-band matcher dropped them before the
// admission ladder ran, so the operator saw no reason at all. The lane must be
// exhaustive over the board's actionable set: every row is offered or
// withheld with a named reason, and actionable_total says how many rows the
// board counted.

// exhaustiveLaneServer builds a scanner-granted server with the three silent
// refusals plus one genuinely claimable issue.
func exhaustiveLaneServer(t *testing.T) *Server {
	t.Helper()
	s := roleWorkTestServer(t)
	s.stageStore = stagelabels.NewStore("", nil)
	band := []any{"stage/010-actionable"}
	s.statusMu.Lock()
	s.status = &StatusPayload{Repos: []FrontendRepo{
		{
			Name: "hive",
			Full: "hivecommons/hive",
			ActionableIssues: []any{
				map[string]any{
					"number": float64(25484), "author": "dana",
					"title":  "Governor self-report: workflow blocked on the release gate",
					"url":    "https://github.com/hivecommons/hive/issues/25484",
					"labels": []any{"triage/accepted", "blocked", "approved-direction", "hive/selfreport"},
				},
				map[string]any{
					"number": float64(23833), "author": "dana",
					"title":  "Relay status tracker",
					"url":    "https://github.com/hivecommons/hive/issues/23833",
					"labels": []any{"meta-tracker", "help wanted", "verified-open", "partially-addressed"},
				},
				map[string]any{
					"number": float64(25500), "author": "dana",
					"title":  "Document the retry budget knobs",
					"url":    "https://github.com/hivecommons/hive/issues/25500",
					"labels": band,
				},
			},
		},
		{
			Name: "quorum-companion",
			Full: "hivecommons/quorum-companion",
			ActionableIssues: []any{
				map[string]any{
					"number": float64(148), "author": "lee",
					"title": "Decide how the companion records meeting quorum",
					"url":   "https://github.com/hivecommons/quorum-companion/issues/148",
					"labels": []any{"needs-human", "partially-addressed", "approved-direction",
						"agent/strategist", "agent/unknown", "roadmap"},
				},
			},
		},
	}}
	s.statusMu.Unlock()
	return s
}

// TestRoleWorkLaneNamesTheThreeSilentRefusals is the live incident's pin: each
// of the three actionable issues the operator could not find appears in
// withheld with its named reason, the claimable issue is offered, and the
// totals split the board's four actionable rows 1 offerable + 3 withheld.
func TestRoleWorkLaneNamesTheThreeSilentRefusals(t *testing.T) {
	s := exhaustiveLaneServer(t)
	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=scanner", "alice")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var resp clankerRoleWorkResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if len(resp.Items) != 1 || resp.Items[0].Repo != "hivecommons/hive" || resp.Items[0].Number != 25500 {
		t.Fatalf("items = %+v, want only the claimable hivecommons/hive#25500", resp.Items)
	}
	if resp.OfferableTotal != len(resp.Items) || resp.OfferableTotal != 1 {
		t.Fatalf("offerable_total = %d, want len(items) = %d", resp.OfferableTotal, len(resp.Items))
	}
	if resp.ActionableTotal != 4 {
		t.Fatalf("actionable_total = %d, want 4 (the board's rows)", resp.ActionableTotal)
	}
	if got := len(resp.Items) + len(resp.Withheld); got != resp.ActionableTotal {
		t.Fatalf("items + withheld = %d, actionable_total = %d: the lane is not exhaustive", got, resp.ActionableTotal)
	}

	withheld := roleWorkWithheldByNumber(resp)
	want := map[int]string{
		25484: withheldReasonBlocked,
		148:   withheldReasonNeedsHuman,
		23833: withheldReasonMetaTracker,
	}
	for number, reason := range want {
		w, ok := withheld[number]
		if !ok {
			t.Fatalf("#%d is actionable on the board but absent from items and withheld: %+v", number, resp.Withheld)
		}
		if w.Reason != reason {
			t.Fatalf("#%d reason = %q (%q), want %q", number, w.Reason, w.Detail, reason)
		}
		if strings.TrimSpace(w.Short) == "" || strings.Contains(w.Short, "_") {
			t.Fatalf("#%d short = %q, want words, not a raw code", number, w.Short)
		}
		if w.Filtered != filterExcluded {
			t.Fatalf("#%d filtered = %q, want %q", number, w.Filtered, filterExcluded)
		}
	}
}

// TestRoleWorkLaneIsExhaustiveOverEveryActionableRow is the structural
// property: over a fixture mixing every refusal shape - a standing label, the
// admission ladder, a role-band mismatch, an accounting row for a closed,
// unreadable or duplicated row, and one genuinely offerable issue - every
// board-counted row appears in exactly one of items/withheld.
func TestRoleWorkLaneIsExhaustiveOverEveryActionableRow(t *testing.T) {
	s := roleWorkWithheldTestServer(t)
	s.stageStore = stagelabels.NewStore("", nil)
	expires := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	band := []any{"stage/010-actionable"}
	rows := []any{
		// 1: a live issue claim (the ladder's issue_claim).
		map[string]any{
			"number": float64(1), "title": "bug claimed by a contributor", "author": "bob",
			"claimed_by": "Karibhou", "claim_expires_at": expires, "claim_advisory": "cool-off",
			"labels": band,
		},
		// 2: covered by an open PR (the ladder's open_pr_claim).
		map[string]any{"number": float64(2), "title": "bug covered by an open PR", "author": "bob", "labels": band},
		// 3: the enumerator's tracker flag (the existing tracker reason).
		map[string]any{"number": float64(3), "title": "tracker row", "author": "bob", "is_tracker": true, "labels": band},
		// 4: an umbrella label (the existing umbrella reason).
		map[string]any{"number": float64(4), "title": "umbrella row", "author": "bob", "labels": []any{"umbrella"}},
		// 5-8: the four standing labels named by this fix.
		map[string]any{"number": float64(5), "title": "blocked row", "author": "bob", "labels": []any{"blocked"}},
		map[string]any{"number": float64(6), "title": "needs human row", "author": "bob", "labels": []any{"needs-human"}},
		map[string]any{"number": float64(7), "title": "standing tracker", "author": "bob", "labels": []any{"meta-tracker"}},
		map[string]any{"number": float64(8), "title": "partial row", "author": "bob", "labels": []any{"partially-addressed"}},
		// 9: outside the scanner band with no named label (role_mismatch).
		map[string]any{"number": float64(9), "title": "unstaged row", "author": "bob"},
		// 10: genuinely claimable, listed twice (duplicate_row).
		map[string]any{"number": float64(10), "title": "claimable bug", "author": "bob", "labels": band},
		map[string]any{"number": float64(10), "title": "claimable bug", "author": "bob", "labels": band},
		// 11: the board counted a closed row (closed_row).
		map[string]any{"number": float64(11), "title": "closed row", "author": "bob", "state": "closed"},
		// 12: a row that cannot be decoded (unreadable_row).
		make(chan int),
	}
	s.statusMu.Lock()
	s.status = &StatusPayload{Repos: []FrontendRepo{{
		Name: "repo1", Full: "myorg/repo1", ActionableIssues: rows,
	}}}
	s.statusMu.Unlock()

	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=scanner", "alice")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var resp clankerRoleWorkResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if resp.ActionableTotal != len(rows) {
		t.Fatalf("actionable_total = %d, want %d", resp.ActionableTotal, len(rows))
	}
	if got := len(resp.Items) + len(resp.Withheld); got != resp.ActionableTotal {
		t.Fatalf("items + withheld = %d, actionable_total = %d: a row vanished", got, resp.ActionableTotal)
	}
	if resp.OfferableTotal != len(resp.Items) {
		t.Fatalf("offerable_total = %d, want len(items) = %d", resp.OfferableTotal, len(resp.Items))
	}
	if len(resp.Items) != 1 || resp.Items[0].Number != 10 {
		t.Fatalf("items = %+v, want only #10", resp.Items)
	}

	wantReasons := map[int]string{
		1:  contributorAdmissionReasonIssueClaim,
		2:  contributorAdmissionReasonOpenPRClaim,
		3:  withheldReasonTracker,
		4:  withheldReasonUmbrella,
		5:  withheldReasonBlocked,
		6:  withheldReasonNeedsHuman,
		7:  withheldReasonMetaTracker,
		8:  withheldReasonPartiallyAddressed,
		9:  withheldReasonRoleMismatch,
		10: withheldReasonDuplicateRow,
		11: withheldReasonClosedRow,
	}
	withheld := roleWorkWithheldByNumber(resp)
	for number, reason := range wantReasons {
		w, ok := withheld[number]
		if !ok {
			t.Errorf("#%d absent from withheld: %+v", number, resp.Withheld)
			continue
		}
		if w.Reason != reason {
			t.Errorf("#%d reason = %q (%q), want %q", number, w.Reason, w.Detail, reason)
		}
	}
	// The undecodable row has no number; it still must be counted.
	unreadable := 0
	for _, w := range resp.Withheld {
		if w.Reason == withheldReasonUnreadableRow {
			unreadable++
		}
	}
	if unreadable != 1 {
		t.Fatalf("unreadable rows = %d, want 1: %+v", unreadable, resp.Withheld)
	}
}

// An in-band issue wearing a standing label the ladder does not itself refuse
// (partially-addressed) is withheld by the listing, so the claim must refuse it
// too: the listing and the claim share one answer.
func TestRoleWorkClaimRefusesStandingLabelIssueTheListingWithholds(t *testing.T) {
	s := roleWorkWithheldTestServer(t)
	s.stageStore = stagelabels.NewStore("", nil)
	band := []any{"stage/010-actionable"}
	s.statusMu.Lock()
	s.status = &StatusPayload{Repos: []FrontendRepo{{
		Name: "repo1", Full: "myorg/repo1", ActionableIssues: []any{
			map[string]any{"number": float64(8), "title": "partial row", "author": "bob",
				"labels": []any{"stage/010-actionable", "hive/partially-addressed"}},
			map[string]any{"number": float64(10), "title": "claimable bug", "author": "bob", "labels": band},
		},
	}}}
	s.statusMu.Unlock()

	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 8})
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if rec.Code != http.StatusConflict || out["status"] != "not_in_lane" ||
		out["withheld_reason"] != withheldReasonPartiallyAddressed {
		t.Fatalf("claim of a partially-addressed issue = %d %+v, want 409 not_in_lane partially_addressed", rec.Code, out)
	}
	rec = roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 10})
	if rec.Code != http.StatusOK {
		t.Fatalf("claim of the offerable issue = %d, want 200: %s", rec.Code, rec.Body.String())
	}
}

// Two distinct external-source rows in one repository share Number 0; the
// second must be classified, not reported as a duplicate of the first.
func TestRoleWorkLaneDoesNotCallDistinctExternalRowsDuplicates(t *testing.T) {
	s := roleWorkWithheldTestServer(t)
	s.stageStore = stagelabels.NewStore("", nil)
	band := []any{"stage/010-actionable"}
	s.statusMu.Lock()
	s.status = &StatusPayload{Repos: []FrontendRepo{{
		Name: "repo1", Full: "myorg/repo1", ActionableIssues: []any{
			map[string]any{"source_type": "linear", "external_id": "ACME-1", "title": "one", "author": "bob", "labels": band},
			map[string]any{"source_type": "linear", "external_id": "ACME-2", "title": "two", "author": "bob", "labels": band},
			map[string]any{"source_type": "linear", "external_id": "ACME-2", "title": "two", "author": "bob", "labels": band},
		},
	}}}
	s.statusMu.Unlock()
	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=scanner", "alice")
	var resp clankerRoleWorkResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	dups := 0
	for _, w := range resp.Withheld {
		if w.Reason == withheldReasonDuplicateRow {
			dups++
		}
	}
	if dups != 1 || resp.ActionableTotal != 3 || len(resp.Items)+len(resp.Withheld) != 3 {
		t.Fatalf("duplicates=%d actionable=%d items=%d withheld=%+v, want exactly the repeated ACME-2 as the one duplicate", dups, resp.ActionableTotal, len(resp.Items), resp.Withheld)
	}
}
