package dashboard

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// The fixing lane's ownership, parked-reason and claim-exclusivity suite.
//
// Measured on the production hive (2026-12-22 05:33Z): every pull request at
// stage 070 had no fixer and appeared on no worker's lane. Three defects kept
// them there even with the lane in place, and each has its pin here:
//
//  1. evidence that somebody once picked a row up kept withholding it as
//     fixing_already_taken after the board itself captioned the row
//     "unclaimed" (no live holder);
//  2. the parked reasons production rows actually carry (`check-failure`,
//     `label:needs-rebase`, `reviewer-verdict:changes_requested`, and the
//     router's `conflicting` / `not-mergeable` / `check-failing:<name>`) were
//     not all parsed, so the row read "no fixable signal";
//  3. a claim was keyed by role, so two roles reading the same fixing rows
//     could each hold the same PR and both push.

// fixingRedRow is a 070 row whose head went red an hour ago.
func fixingRedRow(number int, now time.Time) StageTrackerItem {
	row := fixingBoardRow(number, "zoe", authorKindClanker)
	row.CIActivity = &StageTrackerActivity{
		Head: fixingTestHead, State: "failing", ChecksFailing: []string{"unit"}, Since: timePtr(now.Add(-time.Hour)),
	}
	return row
}

// fixingLaneQualityServer is fixingLaneTestServer with a second issue-lane
// role: bob holds a quality grant, so two roles read the same fixing rows.
func fixingLaneQualityServer(t *testing.T) *Server {
	t.Helper()
	s := fixingLaneTestServer(t)
	cfg := s.deps.Config
	cfg.Agents["quality"] = config.AgentConfig{Role: "quality", Enabled: true, LaneKeywords: []string{"quality"}}
	cfg.Hub.ClankerAgentRoles = append(cfg.Hub.ClankerAgentRoles, "quality")
	cfg.Hub.ClankerAgentGrants = append(cfg.Hub.ClankerAgentGrants, config.ClankerAgentGrant{Login: "bob", Role: "quality"})
	return s
}

// TestFixingLaneOffersRowBehindDeadClaimEvidence is defect 1. A clanker's
// claim ledger row lands after the red signal and nobody holds the item: the
// board says "Needs remediation · unclaimed" while keeping the evidence on
// the row. The lane used to read that evidence as an owner and withhold the
// row as fixing_already_taken for as long as the record existed. The same
// evidence WITH a live roster holder still withholds.
func TestFixingLaneOffersRowBehindDeadClaimEvidence(t *testing.T) {
	s := fixingLaneTestServer(t)
	now := time.Now()
	claimed := now.Add(-9 * time.Minute)

	dead := fixingRedRow(260, now)
	dead.Claimant = &StageTrackerClaimant{Kind: claimantKindClanker, Login: "carol", Source: claimantSourceClaimLedger, Since: &claimed}
	stageTrackerApplyRemediation(&dead, review.DispatchState{}, nil, "scanner", now)
	if dead.Remediation == nil || dead.Remediation.Source != claimantSourceClaimLedger {
		t.Fatalf("fixture: the board must keep the claim evidence on the row: %+v", dead.Remediation)
	}
	if dead.CodeActivity == nil || dead.CodeActivity.State != codeStateUnassigned || dead.CodeActivity.Source != "no-live-holder" {
		t.Fatalf("fixture: the board must read the row as having no live holder: %+v", dead.CodeActivity)
	}

	live := fixingRedRow(261, now)
	live.Claimant = &StageTrackerClaimant{Kind: claimantKindClanker, Login: "carol", Source: claimantSourceClaimLedger, Since: &claimed}
	roster := &StatusPayload{ClankerAgents: []FrontendClankerAgent{{
		Login: "carol", Role: "scanner", Transport: ClankerTransportRelay, InstanceID: "c-carol-1",
		Items: []FrontendClankerAgentItem{{Repo: live.Repo, Number: live.Number, Kind: taskKindFixPR, State: "working"}},
	}}}
	stageTrackerApplyRemediation(&live, review.DispatchState{}, roster, "scanner", now)
	if live.CodeActivity == nil || live.CodeActivity.State != codeStateRemediating || !live.CodeActivity.Active {
		t.Fatalf("fixture: the board must read the row as held by a live runner: %+v", live.CodeActivity)
	}

	installFixingBoard(t, s, dead, live)
	resp := laneGet(t, s, "alice")
	if _, offered := laneItemsByNumber(resp)[260]; !offered {
		t.Fatalf("a row whose only owner is a dead claim record must be offered; items=%+v withheld=%+v", resp.Items, resp.Withheld)
	}
	if w, withheld := laneWithheldByNumber(resp)[260]; withheld {
		t.Fatalf("a dead claim record must not withhold the row: %+v", w)
	}
	if rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 260}); !strings.Contains(rec.Body.String(), `"claimed"`) {
		t.Fatalf("claim of the row behind a dead claim = %d %s, want claimed", rec.Code, rec.Body.String())
	}
	w, withheld := laneWithheldByNumber(resp)[261]
	if _, offered := laneItemsByNumber(resp)[261]; offered || !withheld || w.Reason != fixingWithheldTaken {
		t.Fatalf("a row a live runner holds must be withheld as %q; items=%+v withheld=%+v", fixingWithheldTaken, resp.Items, resp.Withheld)
	}
	if !strings.Contains(w.Short, "@carol's clanker") || w.Filtered != filterInFlight {
		t.Errorf("withheld row = %+v, want it to name the holder and count as in flight", w)
	}
}

// TestFixingLaneOwnershipIsLiveness pins every leg of the ownership test on
// its own row: what holds a row is somebody on it NOW, in the board's own
// reading; a record of an earlier pickup, an exhausted rebase loop and a
// rework push the hive already answered hold nothing.
func TestFixingLaneOwnershipIsLiveness(t *testing.T) {
	now := time.Now()
	since := timePtr(now.Add(-5 * time.Minute))
	row := func(mutate func(*StageTrackerItem)) StageTrackerItem {
		it := fixingRedRow(270, now)
		mutate(&it)
		return it
	}
	cases := []struct {
		name      string
		row       StageTrackerItem
		wantOwner string
	}{
		{"kick history with no live holder", row(func(it *StageTrackerItem) {
			it.Remediation = &StageTrackerRemediation{Actor: "scanner", Kind: remediationKindKick, Source: claimantSourceKickHistory, Since: since}
			it.CodeActivity = &StageTrackerActivity{Head: fixingTestHead, State: codeStateUnassigned, Source: "no-live-holder"}
		}), ""},
		{"claim comment with no live holder", row(func(it *StageTrackerItem) {
			it.Remediation = &StageTrackerRemediation{Actor: "@carol's clanker", Kind: remediationKindClaim, Source: claimantSourceClaimComment, Since: since}
			it.CodeActivity = &StageTrackerActivity{Head: fixingTestHead, State: codeStateUnassigned, Source: "no-live-holder"}
		}), ""},
		{"claim evidence the board draws but not as active", row(func(it *StageTrackerItem) {
			it.Remediation = &StageTrackerRemediation{Actor: "@carol's clanker", Kind: remediationKindClaim, Source: claimantSourceClaimLedger, Since: since}
			it.CodeActivity = &StageTrackerActivity{Head: fixingTestHead, State: codeStateRemediating, Source: claimantSourceClaimLedger}
		}), ""},
		{"claim evidence with a live roster holder", row(func(it *StageTrackerItem) {
			it.Remediation = &StageTrackerRemediation{Actor: "@carol's clanker", Kind: remediationKindClaim, Source: claimantSourceClaimLedger, Since: since}
			it.CodeActivity = &StageTrackerActivity{Head: fixingTestHead, State: codeStateRemediating, Source: claimantSourceClaimLedger, Active: true}
		}), "@carol's clanker"},
		{"hive fix dispatch", row(func(it *StageTrackerItem) {
			it.Remediation = &StageTrackerRemediation{Actor: "scanner", Kind: remediationKindKick, Source: remediationSourceFixDispatch, Since: since}
		}), "scanner (hive fix kick)"},
		{"hive agent working it now", row(func(it *StageTrackerItem) {
			it.Remediation = &StageTrackerRemediation{Actor: "scanner", Kind: remediationKindKick, Source: remediationSourceAgentNow, Since: since}
		}), "scanner (hive fix kick)"},
		{"hive code worker with no evidence row", row(func(it *StageTrackerItem) {
			it.CodeActivity = &StageTrackerActivity{Head: fixingTestHead, State: codeStateHiveFixing, Actor: "scanner", Active: true}
		}), "scanner"},
		{"unnamed live holder", row(func(it *StageTrackerItem) {
			it.CodeActivity = &StageTrackerActivity{Head: fixingTestHead, State: codeStateRemediating, Active: true}
		}), fixingUnnamedOwner},
		{"head pushed after the red signal", row(func(it *StageTrackerItem) {
			it.Remediation = &StageTrackerRemediation{Actor: "@zoe", Kind: remediationKindPush, Source: "recorded-push", Head: fixingTestHead, Since: since}
		}), "@zoe (pushed abc1234)"},
		{"rework push the hive has not answered", row(func(it *StageTrackerItem) {
			it.Rework = &StageTrackerRework{State: reworkStatePushed, Actor: "zoe", Head: fixingTestHead, OwedBy: reworkOwedByHiveReviewer}
			it.Remediation = &StageTrackerRemediation{Actor: "@zoe", Kind: remediationKindPush, Source: remediationSourceReworkCommit, Head: fixingTestHead}
		}), "@zoe's rework lane"},
		{"rework push the hive already answered", row(func(it *StageTrackerItem) {
			it.Rework = &StageTrackerRework{State: reworkStatePushed, Actor: "zoe", Head: fixingTestHead, Reasked: true, OwedBy: reworkOwedByAuthor}
			it.Remediation = &StageTrackerRemediation{Actor: "@zoe", Kind: remediationKindPush, Source: remediationSourceReworkCommit, Head: fixingTestHead}
		}), ""},
		{"rework held with no actor named", row(func(it *StageTrackerItem) {
			it.Rework = &StageTrackerRework{State: reworkStateInProgress}
		}), "the author's rework lane"},
		{"hive rebase loop still has the head", row(func(it *StageTrackerItem) {
			it.Rebase = &StageTrackerRebase{Attempt: 1, Max: 2, Delivered: true}
		}), "the hive's rebase loop"},
		{"rebase attempt queued, no worker holds it yet", row(func(it *StageTrackerItem) {
			it.Rebase = &StageTrackerRebase{Attempt: 1, Max: 2}
		}), ""},
		{"hive rebase loop gave up", row(func(it *StageTrackerItem) {
			it.Rebase = &StageTrackerRebase{Attempt: 2, Max: 2, Exhausted: true}
		}), ""},
		{"this lane's own claim", row(func(it *StageTrackerItem) {
			it.Remediation = &StageTrackerRemediation{Actor: "@alice's clanker", Kind: remediationKindClaim, Source: stageTrackerLaneClaimSource, Since: since}
			it.CodeActivity = &StageTrackerActivity{Head: fixingTestHead, State: codeStateRemediating, Source: stageTrackerLaneClaimSource, Active: true}
		}), ""},
		{"this lane's own claim beside another source's caption", row(func(it *StageTrackerItem) {
			it.Remediation = &StageTrackerRemediation{Actor: "@alice's clanker", Kind: remediationKindClaim, Source: stageTrackerLaneClaimSource, Since: since}
			it.CodeActivity = &StageTrackerActivity{Head: fixingTestHead, State: codeStateRemediating, Source: claimantSourceClaimLedger, Active: true}
		}), ""},
		{"no evidence at all", row(func(*StageTrackerItem) {}), ""},
	}
	for _, tc := range cases {
		if got := stageTrackerFixingOtherOwner(tc.row); got != tc.wantOwner {
			t.Errorf("%s: owner = %q, want %q", tc.name, got, tc.wantOwner)
		}
		v := fixingLaneVerdictFor(tc.row)
		if tc.wantOwner == "" {
			if !v.Offer || v.Withheld != "" {
				t.Errorf("%s: verdict = %+v, want the row offered", tc.name, v)
			}
			continue
		}
		if v.Offer || v.Withheld != fixingWithheldTaken || v.TakenBy != tc.wantOwner {
			t.Errorf("%s: verdict = %+v, want withheld %q taken by %q", tc.name, v, fixingWithheldTaken, tc.wantOwner)
		}
	}
}

// TestRemediationLiveHiveKick pins the one test the board's holder decision
// and the lane's ownership test share.
func TestRemediationLiveHiveKick(t *testing.T) {
	cases := []struct {
		ev   *StageTrackerRemediation
		want bool
	}{
		{nil, false},
		{&StageTrackerRemediation{Kind: remediationKindKick, Source: remediationSourceFixDispatch}, true},
		{&StageTrackerRemediation{Kind: remediationKindKick, Source: remediationSourceAgentNow}, true},
		{&StageTrackerRemediation{Kind: remediationKindKick, Source: claimantSourceKickHistory}, false},
		{&StageTrackerRemediation{Kind: remediationKindKick, Source: claimantSourceClaimLedger}, false},
		{&StageTrackerRemediation{Kind: remediationKindClaim, Source: remediationSourceFixDispatch}, false},
	}
	for _, tc := range cases {
		if got := remediationLiveHiveKick(tc.ev); got != tc.want {
			t.Errorf("remediationLiveHiveKick(%+v) = %v, want %v", tc.ev, got, tc.want)
		}
	}
}

// TestFixingLaneOffersEveryParkedReason is defect 2. A 070 row the stage
// engine parked before the tracker read any activity on its head carries
// only its reason. Each reason below names a red a fixer can repair and must
// be offered, with the source a worker routes on. The first three are the
// reasons every stuck production row carried on 2026-12-22.
func TestFixingLaneOffersEveryParkedReason(t *testing.T) {
	cases := []struct {
		reason     string
		wantSource string
		wantFix    string
		wantChecks []string
	}{
		{"check-failure", clankerLaneSourceFixCI, fixingReasonCheckFailing, nil},
		{"label:needs-rebase", clankerLaneSourceFixConflict, fixingReasonConflicting, nil},
		{"reviewer-verdict:changes_requested", clankerLaneSourceFixReview, fixingReasonChangesRequested, nil},
		{"conflicting", clankerLaneSourceFixConflict, fixingReasonConflicting, nil},
		{"not-mergeable", clankerLaneSourceFixConflict, fixingReasonConflicting, nil},
		{"merge conflict with the base branch", clankerLaneSourceFixConflict, fixingReasonConflicting, nil},
		{"check-failing:Build", clankerLaneSourceFixCI, fixingReasonCheckFailing, []string{"Build"}},
		// The suffix is one check name, not a list: producers append exactly
		// one name, and a matrix name ("build (linux, arm64)") carries its
		// own comma — splitting on commas would mangle it.
		{"check-failing:build (linux, arm64)", clankerLaneSourceFixCI, fixingReasonCheckFailing, []string{"build (linux, arm64)"}},
		{"required-check-failing:Build, Unit Tests", clankerLaneSourceFixCI, fixingReasonCheckFailing, []string{"Build, Unit Tests"}},
		// A red check whose NAME says "conflict" is still a red check, not a
		// rebase: the CI spelling owns the reason before the loose conflict
		// substring is consulted.
		{"check-failing:conflict-detector", clankerLaneSourceFixCI, fixingReasonCheckFailing, []string{"conflict-detector"}},
		{"required-check-failing:Smoke", clankerLaneSourceFixCI, fixingReasonCheckFailing, []string{"Smoke"}},
		{"optional-check-failing:lint", clankerLaneSourceFixCI, fixingReasonCheckFailing, []string{"lint"}},
		{"status-error", clankerLaneSourceFixCI, fixingReasonCheckFailing, nil},
		{"ci-red", clankerLaneSourceFixCI, fixingReasonCheckFailing, nil},
		{"Check-Failure", clankerLaneSourceFixCI, fixingReasonCheckFailing, nil},
		{"reviewer-verdict:reject", clankerLaneSourceFixReview, fixingReasonChangesRequested, nil},
	}
	for _, tc := range cases {
		row := fixingBoardRow(280, "zoe", authorKindClanker)
		row.Reason = tc.reason
		v := fixingLaneVerdictFor(row)
		if !v.InLane || !v.Offer || v.Withheld != "" {
			t.Errorf("reason %q: verdict = %+v, want the row offered", tc.reason, v)
			continue
		}
		if v.Source != tc.wantSource || v.FixReason != tc.wantFix {
			t.Errorf("reason %q: source/fix_reason = %q/%q, want %q/%q", tc.reason, v.Source, v.FixReason, tc.wantSource, tc.wantFix)
		}
		if strings.Join(v.Checks, "|") != strings.Join(tc.wantChecks, "|") {
			t.Errorf("reason %q: failing checks = %q, want %q", tc.reason, v.Checks, tc.wantChecks)
		}
		if v.FailingReason == "" {
			t.Errorf("reason %q: the offered row must say what to fix", tc.reason)
		}
		if (tc.wantFix == fixingReasonConflicting) != v.Conflicting {
			t.Errorf("reason %q: conflicting = %v", tc.reason, v.Conflicting)
		}
	}
}

// TestFixingLaneParkedReasonsThatAreNotFixes is the negative half: a reason
// that names nothing a push repairs stays withheld, under its own code.
func TestFixingLaneParkedReasonsThatAreNotFixes(t *testing.T) {
	cases := []struct {
		reason string
		want   string
	}{
		{"human-changes-requested", fixingWithheldNoFixableSignal},
		{"reviewer-verdict:approve", fixingWithheldNoFixableSignal},
		{"check-pending", fixingWithheldNoFixableSignal},
		{"dco-missing", fixingWithheldNoFixableSignal},
		{"required-check-pending:Smoke", fixingWithheldCINotReady},
		{"check-runs", fixingWithheldCINotReady},
		{"base-branch-red:Smoke", fixingWithheldBaseRed},
		{"fork-guard:Smoke", fixingWithheldInfraGate},
		{"shared-ci-incident:42", fixingWithheldSharedCI},
	}
	for _, tc := range cases {
		row := fixingBoardRow(281, "zoe", authorKindClanker)
		row.Reason = tc.reason
		if v := fixingLaneVerdictFor(row); v.Offer || v.Withheld != tc.want {
			t.Errorf("reason %q: verdict = %+v, want withheld %q and not offered", tc.reason, v, tc.want)
		}
	}
	if changes, conflict, check := fixingLaneReasonSignals(""); changes || conflict || check {
		t.Errorf("an empty reason names no red: %v %v %v", changes, conflict, check)
	}
	if got := fixingLaneReasonChecks("check-failure"); got != nil {
		t.Errorf("a bare gate token names no checks: %q", got)
	}
	if got := fixingLaneReasonChecks("check-failing: , "); len(got) != 0 {
		t.Errorf("empty check names are dropped: %q", got)
	}
}

// TestFixingLaneOffersTheProductionReasonsOnTheLane takes the three reasons
// the stuck production rows carried through the real endpoints: each is
// listed in items, and each can be claimed. The rows are a contributor
// clanker's, not the hive's own: the hive's PRs are the rework path's rows
// (contribute_hive_authored_rework.go, #26253), never board fixing rows.
func TestFixingLaneOffersTheProductionReasonsOnTheLane(t *testing.T) {
	s := fixingLaneTestServer(t)
	reasons := map[int]string{
		290: "check-failure",
		291: "label:needs-rebase",
		292: "reviewer-verdict:changes_requested",
	}
	rows := make([]StageTrackerItem, 0, len(reasons))
	for number, reason := range reasons {
		row := fixingBoardRow(number, "zoe", authorKindClanker)
		row.Reason = reason
		// The production rows carry the author as the claimant, which is
		// authorship, never pickup.
		row.Claimant = &StageTrackerClaimant{Kind: claimantKindHiveAgent, Agent: "scanner", Source: "author", Since: row.StageSince}
		stageTrackerApplyRemediation(&row, review.DispatchState{}, nil, "scanner", time.Now())
		rows = append(rows, row)
	}
	installFixingBoard(t, s, rows...)
	resp := laneGet(t, s, "alice")
	items := laneItemsByNumber(resp)
	for number, reason := range reasons {
		if _, offered := items[number]; !offered {
			t.Errorf("a 070 row parked on %q must be offered; items=%+v withheld=%+v", reason, resp.Items, resp.Withheld)
			continue
		}
		rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
			map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": number, "instance": "w" + reason[:1]})
		if !strings.Contains(rec.Body.String(), `"claimed"`) {
			t.Errorf("claim of the row parked on %q = %d %s, want claimed", reason, rec.Code, rec.Body.String())
		}
	}
}

// TestFixingLaneClaimIsExclusiveAcrossRoles is defect 3 on the real
// endpoints: the scanner and the quality role read the same fixing row; once
// one holds it the other is refused by name, sees the holder on its own lane,
// and can take the row only after the holder lets go.
func TestFixingLaneClaimIsExclusiveAcrossRoles(t *testing.T) {
	s := fixingLaneQualityServer(t)
	row := fixingRedRow(300, time.Now())
	installFixingBoard(t, s, row)
	claim := func(user, role string) (int, string) {
		rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", user,
			map[string]any{"role": role, "repo": "myorg/repo1", "number": 300})
		return rec.Code, rec.Body.String()
	}
	quality := func() clankerRoleWorkItem {
		rec := roleWorkGet(t, s, "/api/contribute/role-work?role=quality", "bob")
		if rec.Code != http.StatusOK {
			t.Fatalf("quality lane status %d: %s", rec.Code, rec.Body.String())
		}
		it, ok := laneItemsByNumber(decodeLaneBody(t, rec.Body.Bytes()))[300]
		if !ok {
			t.Fatalf("the quality lane must list the fixing row: %s", rec.Body.String())
		}
		return it
	}
	if it := quality(); it.ClaimedBy != "" {
		t.Fatalf("an unclaimed row must read free on the quality lane: %+v", it)
	}
	if code, body := claim("alice", "scanner"); code != http.StatusOK || !strings.Contains(body, `"claimed"`) {
		t.Fatalf("scanner claim = %d %s, want claimed", code, body)
	}
	code, body := claim("bob", "quality")
	if code != http.StatusConflict || !strings.Contains(body, `"held"`) || !strings.Contains(body, `"held_by":"alice"`) {
		t.Fatalf("quality claim of a PR the scanner holds = %d %s, want 409 held by alice", code, body)
	}
	if it := quality(); it.ClaimedBy != "alice" || !it.ClaimExpiresAt.After(time.Now()) {
		t.Fatalf("the quality lane must name the scanner's live holder: %+v", it)
	}
	claims := s.clankerLaneClaims()
	if _, held := claims.liveClaim("quality", "myorg/repo1", 300); held {
		t.Fatal("the refused role must hold no claim record on the PR")
	}
	// The holder's own renewal is never refused by its own claim.
	if code, body := claim("alice", "scanner"); code != http.StatusOK || !strings.Contains(body, `"renewed"`) {
		t.Fatalf("holder's renewal = %d %s, want renewed", code, body)
	}
	if status, _ := claims.Release("scanner", "myorg/repo1", 300, "alice"); status != "released" {
		t.Fatalf("release = %q", status)
	}
	if code, body := claim("bob", "quality"); code != http.StatusOK || !strings.Contains(body, `"claimed"`) {
		t.Fatalf("quality claim after the scanner released = %d %s, want claimed", code, body)
	}
	if code, body := claim("alice", "scanner"); code != http.StatusConflict || !strings.Contains(body, `"held_by":"bob"`) {
		t.Fatalf("scanner claim of a PR quality now holds = %d %s, want 409 held by bob", code, body)
	}
}

// TestFixingLanePageNamesOnlyAFixHolder pins what the lane page may name on a
// fixing row it cut from the shared snapshot: a reviewer reading the head is
// not fixing it, so a review-lane claim on the same PR must leave the row free
// on a fixing role's lane, while a fix claim in another role is named.
func TestFixingLanePageNamesOnlyAFixHolder(t *testing.T) {
	s := fixingLaneQualityServer(t)
	row := fixingRedRow(302, time.Now())
	installFixingBoard(t, s, row)
	quality := func() clankerRoleWorkItem {
		rec := roleWorkGet(t, s, "/api/contribute/role-work?role=quality", "bob")
		if rec.Code != http.StatusOK {
			t.Fatalf("quality lane status %d: %s", rec.Code, rec.Body.String())
		}
		it, ok := laneItemsByNumber(decodeLaneBody(t, rec.Body.Bytes()))[302]
		if !ok {
			t.Fatalf("the quality lane must list the fixing row: %s", rec.Body.String())
		}
		return it
	}
	claims := s.clankerLaneClaims()
	if _, status, _ := claims.Claim("reviewer", "myorg/repo1", 302, string(clankerLaneReviewQueue), "carol"); status != "claimed" {
		t.Fatalf("seed review claim = %q", status)
	}
	if it := quality(); it.ClaimedBy != "" {
		t.Fatalf("a review-lane claim is not a fix and must not hold the fixing row: %+v", it)
	}
	if _, status, _ := claims.Claim("scanner", "myorg/repo1", 302, clankerLaneSourceIssue, "alice"); status != "claimed" {
		t.Fatalf("seed fix claim = %q", status)
	}
	if it := quality(); it.ClaimedBy != "alice" || !it.ClaimExpiresAt.After(time.Now()) {
		t.Fatalf("a fix claim in another role must be named on the fixing row: %+v", it)
	}
}

// TestFixingLaneSettlesAcrossRoles pins the other half of one-fixer-per-PR: a
// head one role pushed and released is settling with CI and the re-review,
// so no other role's lane hands it out either.
func TestFixingLaneSettlesAcrossRoles(t *testing.T) {
	s := fixingLaneQualityServer(t)
	row := fixingRedRow(301, time.Now())
	installFixingBoard(t, s, row)
	claims := s.clankerLaneClaims()
	if _, status, _ := claims.Claim("scanner", "myorg/repo1", 301, clankerLaneSourceIssue, "alice"); status != "claimed" {
		t.Fatalf("seed claim = %q", status)
	}
	if status, _, settled := claims.ReleaseWithOutcome("scanner", "myorg/repo1", 301, "alice", "completed", clankerLaneReleaseHeadPushed, fixingTestHead); status != "released" || !settled {
		t.Fatalf("release = %q settled=%v", status, settled)
	}
	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=quality", "bob")
	if _, offered := laneItemsByNumber(decodeLaneBody(t, rec.Body.Bytes()))[301]; offered {
		t.Fatalf("a head the scanner just pushed must not be offered to quality while it settles: %s", rec.Body.String())
	}
	if rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "bob",
		map[string]any{"role": "quality", "repo": "myorg/repo1", "number": 301}); rec.Code != http.StatusConflict {
		t.Fatalf("quality claim of a settling head = %d %s, want 409", rec.Code, rec.Body.String())
	}
}

// fixingLaneCIServer is fixingLaneTestServer with the CI lane's role: bob
// holds a ci-maintainer grant, so the same 070 PR is reachable from the issue
// lane (alice, scanner) and the CI queue (bob, ci-maintainer).
func fixingLaneCIServer(t *testing.T) *Server {
	t.Helper()
	s := fixingLaneTestServer(t)
	cfg := s.deps.Config
	cfg.Agents["ci-maintainer"] = config.AgentConfig{Role: "ci-maintainer", Enabled: true}
	cfg.Hub.ClankerAgentRoles = append(cfg.Hub.ClankerAgentRoles, "ci-maintainer")
	cfg.Hub.ClankerAgentGrants = append(cfg.Hub.ClankerAgentGrants, config.ClankerAgentGrant{Login: "bob", Role: "ci-maintainer"})
	return s
}

// seedCIQueueSnapshot installs the actionable snapshot the CI lane reads, with
// one red PR on head, so the ci-maintainer lane lists it and its claim-time
// re-check admits it.
func seedCIQueueSnapshot(t *testing.T, s *Server, number int, head string) {
	t.Helper()
	sched := scheduler.New(s.deps.Config, s.logger)
	sched.SetLastActionable(&ghpkg.ActionableResult{
		GeneratedAt: time.Now(),
		PRs: ghpkg.PRResult{Items: []ghpkg.PullRequest{{
			Repo: "myorg/repo1", Number: number, Title: "Rework the retry budget",
			Author: "zoe", HeadSHA: head, CIStatus: "failure", FailingChecks: []string{"unit"},
		}}},
	})
	s.deps.Scheduler = sched
}

// TestFixingLaneClaimIsExclusiveWithTheCILane pins the cross-lane half of
// one-fixer-per-PR: a 070 PR with a failing check is a candidate on the
// ci-maintainer's CI queue as well as on every issue lane (the CI queue
// selects by red state, not by stage), and the two lanes' claims must exclude
// each other in BOTH directions — otherwise a scanner and a ci-maintainer can
// each hold the same PR and push competing fixes to one branch.
func TestFixingLaneClaimIsExclusiveWithTheCILane(t *testing.T) {
	s := fixingLaneCIServer(t)
	row := fixingRedRow(320, time.Now())
	installFixingBoard(t, s, row)
	seedCIQueueSnapshot(t, s, 320, fixingTestHead)

	ciLane := func() clankerRoleWorkItem {
		rec := roleWorkGet(t, s, "/api/contribute/role-work?role=ci-maintainer", "bob")
		if rec.Code != http.StatusOK {
			t.Fatalf("CI lane status %d: %s", rec.Code, rec.Body.String())
		}
		it, ok := laneItemsByNumber(decodeLaneBody(t, rec.Body.Bytes()))[320]
		if !ok {
			t.Fatalf("the CI lane must list the red 070 PR: %s", rec.Body.String())
		}
		return it
	}
	claim := func(user, role string) (int, string) {
		rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", user,
			map[string]any{"role": role, "repo": "myorg/repo1", "number": 320})
		return rec.Code, rec.Body.String()
	}

	if it := ciLane(); it.ClaimedBy != "" {
		t.Fatalf("an unclaimed PR must read free on the CI lane: %+v", it)
	}
	// The scanner takes the fixing row on the issue lane first.
	if code, body := claim("alice", "scanner"); code != http.StatusOK || !strings.Contains(body, `"claimed"`) {
		t.Fatalf("scanner claim = %d %s, want claimed", code, body)
	}
	// The CI lane names the holder instead of a free row its claim would be
	// refused on...
	if it := ciLane(); it.ClaimedBy != "alice" {
		t.Fatalf("the CI lane must name the scanner's live fix claim: %+v", it)
	}
	// ...and the ci-maintainer's claim is refused by name.
	code, body := claim("bob", "ci-maintainer")
	if code != http.StatusConflict || !strings.Contains(body, `"held"`) || !strings.Contains(body, `"held_by":"alice"`) {
		t.Fatalf("ci-maintainer claim of a PR the scanner holds = %d %s, want 409 held by alice", code, body)
	}
	// The reverse direction, which used to be the open one: once the CI lane
	// holds the PR, the scanner's fixing claim is refused the same way.
	claims := s.clankerLaneClaims()
	if status, _ := claims.Release("scanner", "myorg/repo1", 320, "alice"); status != "released" {
		t.Fatalf("release = %q", status)
	}
	if code, body := claim("bob", "ci-maintainer"); code != http.StatusOK || !strings.Contains(body, `"claimed"`) {
		t.Fatalf("ci-maintainer claim after the release = %d %s, want claimed", code, body)
	}
	if code, body := claim("alice", "scanner"); code != http.StatusConflict || !strings.Contains(body, `"held_by":"bob"`) {
		t.Fatalf("scanner claim of a PR the ci-maintainer holds = %d %s, want 409 held by bob", code, body)
	}
	// The CI worker's claim is itself a fix claim: the board's live-claim
	// read names it, so the PR reads Remediating while either lane holds it.
	if claim, held := claims.LiveFixClaim("myorg/repo1", 320); !held || claim.Holder != "bob" {
		t.Fatalf("LiveFixClaim = %+v held=%v, want bob's CI-lane claim to count as the fix", claim, held)
	}
}

// TestClaimFixingExclusiveStore pins the store's take on its own: the
// cross-role refusal, what does not count as a fix claim, repository
// spelling, and that the plain role-keyed take is unchanged for everything
// that is not a fixing row.
func TestClaimFixingExclusiveStore(t *testing.T) {
	st := newClankerLaneClaimStore()
	base := time.Now()
	st.now = func() time.Time { return base }
	take := func(role, repo, holder string) (string, *clankerLaneClaim) {
		_, status, blocked, _, _ := st.ClaimFixingExclusive(role, repo, 7, clankerLaneSourceIssue, holder, 0, holder, 0)
		return status, blocked
	}
	// A reviewer reading the head is not a fixer and blocks nobody.
	if _, status, _ := st.Claim(clankerReviewRole, "myorg/repo1", 7, string(clankerLaneReviewQueue), "rita"); status != "claimed" {
		t.Fatalf("seed review claim = %q", status)
	}
	if _, held := st.LiveFixClaim("myorg/repo1", 7); held {
		t.Fatal("a review-lane claim is not a fix claim")
	}
	if status, _ := take("scanner", "myorg/repo1", "alice"); status != "claimed" {
		t.Fatalf("first fix claim beside a review claim = %q, want claimed", status)
	}
	// Another role is refused by name, under either repository spelling.
	for _, repo := range []string{"myorg/repo1", "repo1", "MyOrg/Repo1"} {
		status, blocked := take("quality", repo, "bob")
		if status != "held" || blocked == nil || blocked.Holder != "alice" || blocked.Role != "scanner" {
			t.Fatalf("quality take as %q = %q blocked=%+v, want held by alice's scanner claim", repo, status, blocked)
		}
	}
	// A different number, and a different repository, are different PRs.
	if _, status, _, _, _ := st.ClaimFixingExclusive("quality", "myorg/repo1", 8, clankerLaneSourceIssue, "bob", 0, "bob", 0); status != "claimed" {
		t.Fatalf("another PR = %q, want claimed", status)
	}
	if _, status, _, _, _ := st.ClaimFixingExclusive("quality", "myorg/other", 7, clankerLaneSourceIssue, "bob", 0, "bob", 0); status != "claimed" {
		t.Fatalf("the same number in another repository = %q, want claimed", status)
	}
	// The holder renews; the instance cap still applies to a new take.
	if status, _ := take("scanner", "myorg/repo1", "alice"); status != "renewed" {
		t.Fatalf("holder's second take = %q, want renewed", status)
	}
	if _, status, _, running, _ := st.ClaimFixingExclusive("scanner", "myorg/repo1", 9, clankerLaneSourceIssue, "alice", 1, "alice", 0); status != "at_cap" || running != 1 {
		t.Fatalf("take past the instance cap = %q running=%d, want at_cap 1", status, running)
	}
	// An expired fix claim blocks nobody.
	base = base.Add(clankerLaneClaimTTL + time.Minute)
	if status, _ := take("quality", "myorg/repo1", "bob"); status != "claimed" {
		t.Fatalf("take after the other role's claim lapsed = %q, want claimed", status)
	}
	if claim, held := st.LiveFixClaim("repo1", 7); !held || claim.Holder != "bob" {
		t.Fatalf("LiveFixClaim = %+v held=%v, want bob's claim under the short spelling", claim, held)
	}
	if _, held := st.LiveFixClaim("myorg/repo1", 0); held {
		t.Fatal("no item number is no claim")
	}
	var none *clankerLaneClaimStore
	if _, held := none.LiveFixClaim("myorg/repo1", 7); held {
		t.Fatal("a nil store holds nothing")
	}
	// The role-keyed take is unchanged: two roles may each hold an ISSUE of
	// the same number, which the fixing rule deliberately does not touch.
	if _, status, _ := st.Claim("scanner", "myorg/repo1", 11, clankerLaneSourceIssue, "alice"); status != "claimed" {
		t.Fatalf("issue claim = %q", status)
	}
	if _, status, _ := st.Claim("quality", "myorg/repo1", 11, clankerLaneSourceIssue, "bob"); status != "claimed" {
		t.Fatalf("a second role's issue claim = %q, want claimed (role-keyed, unchanged)", status)
	}
}

// TestLiveFixClaimNamesTheMostRecentHolder pins the deterministic answer when
// older role-keyed claims on one number exist side by side.
func TestLiveFixClaimNamesTheMostRecentHolder(t *testing.T) {
	st := newClankerLaneClaimStore()
	base := time.Now()
	st.now = func() time.Time { return base }
	if _, status, _ := st.Claim("scanner", "myorg/repo1", 5, clankerLaneSourceIssue, "alice"); status != "claimed" {
		t.Fatalf("seed = %q", status)
	}
	base = base.Add(time.Minute)
	if _, status, _ := st.Claim("quality", "myorg/repo1", 5, clankerLaneSourceIssue, "bob"); status != "claimed" {
		t.Fatalf("seed = %q", status)
	}
	for i := 0; i < 20; i++ {
		if claim, held := st.LiveFixClaim("myorg/repo1", 5); !held || claim.Holder != "bob" {
			t.Fatalf("LiveFixClaim = %+v held=%v, want the most recently active holder bob", claim, held)
		}
	}
}

// TestClaimFixingExclusiveAcrossProcesses pins the ledger half: two stores
// sharing one ledger file (two processes) cannot each hand the same PR to a
// different role, because the refusal is decided after the ledger is re-read
// under its file lock.
func TestClaimFixingExclusiveAcrossProcesses(t *testing.T) {
	path := filepath.Join(t.TempDir(), clankerLaneClaimsFileName)
	a := newClankerLaneClaimStore()
	a.setLedgerPath(path)
	b := newClankerLaneClaimStore()
	b.setLedgerPath(path)
	if _, status, _, _, _ := a.ClaimFixingExclusive("scanner", "myorg/repo1", 7, clankerLaneSourceIssue, "alice", 0, "alice", 0); status != "claimed" {
		t.Fatalf("first process's claim = %q", status)
	}
	_, status, blocked, _, _ := b.ClaimFixingExclusive("quality", "myorg/repo1", 7, clankerLaneSourceIssue, "bob", 0, "bob", 0)
	if status != "held" || blocked == nil || blocked.Holder != "alice" {
		t.Fatalf("second process's claim in another role = %q blocked=%+v, want held by alice", status, blocked)
	}
	if claim, held := b.LiveFixClaim("myorg/repo1", 7); !held || claim.Holder != "alice" {
		t.Fatalf("second process's read = %+v held=%v, want alice from the shared ledger", claim, held)
	}
	c := newClankerLaneClaimStore()
	c.setLedgerPath(path)
	if _, held := c.liveClaim("quality", "myorg/repo1", 7); held {
		t.Fatal("the refused claim must not have been persisted")
	}
}

// TestFixingWithheldReasonsAreRegistered pins the lane to the one registered
// withheld vocabulary: every code the lane can emit has its operator
// sentence, its tag, a short phrase in words and a relay filtered key, and
// every withheld verdict the lane produces uses a listed code.
func TestFixingWithheldReasonsAreRegistered(t *testing.T) {
	listed := map[string]bool{}
	for _, reason := range fixingWithheldReasons {
		listed[reason] = true
		if label := withheldReasonLabels[reason]; label == "" {
			t.Errorf("fixing reason %q has no operator sentence in withheldReasonLabels", reason)
		}
		if tag := withheldReasonTags[reason]; tag == "" {
			t.Errorf("fixing reason %q has no tag in withheldReasonTags", reason)
		}
		want := filterExcluded
		if reason == fixingWithheldTaken {
			want = filterInFlight
		}
		if got := withheldFilteredKey(reason); got != want {
			t.Errorf("withheldFilteredKey(%q) = %q, want %q", reason, got, want)
		}
	}
	now := time.Now()
	rows := map[string]StageTrackerItem{}
	add := func(reason string, mutate func(*StageTrackerItem)) {
		it := fixingRedRow(310, now)
		mutate(&it)
		rows[reason] = it
	}
	add(fixingWithheldSharedCI, func(it *StageTrackerItem) { it.Reason = "shared-ci-incident:42" })
	add(fixingWithheldBaseRed, func(it *StageTrackerItem) { it.Reason = "base-branch-red:Smoke" })
	add(fixingWithheldInfraGate, func(it *StageTrackerItem) { it.Reason = "fork-guard:Smoke" })
	add(fixingWithheldCINotReady, func(it *StageTrackerItem) { it.Reason = "check-runs" })
	add(fixingWithheldForkUnpushable, func(it *StageTrackerItem) { it.FromFork = true })
	add(fixingWithheldAuthorEngaged, func(it *StageTrackerItem) {
		it.AuthorKind = authorKindHuman
		it.Claimant = &StageTrackerClaimant{Kind: claimantKindPerson, Login: it.Author}
	})
	add(fixingWithheldHumanAuthor, func(it *StageTrackerItem) {
		it.AuthorKind = authorKindHuman
	})
	add(fixingWithheldBotAuthor, func(it *StageTrackerItem) { it.Author, it.AuthorKind = "dependabot[bot]", "" })
	add(fixingWithheldHeld, func(it *StageTrackerItem) { it.OnHold = true })
	add(fixingWithheldTaken, func(it *StageTrackerItem) { it.Rebase = &StageTrackerRebase{Attempt: 1, Max: 2, Delivered: true} })
	add(fixingWithheldNoFixableSignal, func(it *StageTrackerItem) { it.CIActivity, it.Reason = nil, "human-changes-requested" })
	if len(rows) != len(fixingWithheldReasons) {
		t.Fatalf("the fixture covers %d reasons, the lane lists %d: add the missing one", len(rows), len(fixingWithheldReasons))
	}
	for want, it := range rows {
		v := fixingLaneVerdictFor(it)
		if v.Withheld != want || v.Offer {
			t.Errorf("fixture for %q: verdict = %+v", want, v)
			continue
		}
		row := clankerFixingWithheldRow(it, v)
		if !listed[row.Reason] || row.Short == "" || row.Detail == "" || row.Filtered != withheldFilteredKey(row.Reason) {
			t.Errorf("withheld row for %q is not registered or not explainable: %+v", want, row)
		}
	}
}
