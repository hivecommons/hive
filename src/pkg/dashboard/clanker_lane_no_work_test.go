package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#25979: a pull request whose change had already landed was
// offered to fixer after fixer, because "close it" is not an agent's action
// and a turn that found nothing to push left no record against the head.
// These tests pin the release outcomes that record one, the hive's own check
// of a superseded report, and the lanes' named withhold until the head moves.

// noWorkLaneTestServer is the author-owned lane fixture with a scanner grant
// for alice, so the release route can be driven over HTTP. #25724 (head aaa)
// and #25813 (head bbb) are offerable rework.
func noWorkLaneTestServer(t *testing.T) *Server {
	t.Helper()
	s := authorOwnedLaneTestServer(t)
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "scanner"}, {Login: "alice", Role: "reviewer"}}
	writeContributorProfileForTest(t, &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted"})
	return s
}

// noWorkLane reads the scanner lane and indexes it by number.
func noWorkLane(t *testing.T, s *Server) (offered map[int]clankerRoleWorkItem, withheld map[int]clankerRoleWorkWithheld) {
	t.Helper()
	items, rows, _, _, _ := s.clankerUnclaimedItems(context.Background(), "scanner", 0)
	offered, withheld = map[int]clankerRoleWorkItem{}, map[int]clankerRoleWorkWithheld{}
	for _, it := range items {
		offered[it.Number] = it
	}
	for _, w := range rows {
		withheld[w.Number] = w
	}
	return offered, withheld
}

// noWorkRelease claims #number as alice's worker and releases it with body's
// extra fields, returning the release answer's "no_work" object (nil when the
// answer carries none).
func noWorkRelease(t *testing.T, s *Server, number int, extra map[string]any) map[string]any {
	t.Helper()
	body := map[string]any{"role": "scanner", "repo": "hivecommons/hive", "number": number, "instance": "w1"}
	if rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice", body); rec.Code != http.StatusOK {
		t.Fatalf("claim #%d = %d %s", number, rec.Code, rec.Body.String())
	}
	for k, v := range extra {
		body[k] = v
	}
	rec := roleWorkPost(t, s, "/api/contribute/role-work/release", "alice", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("release #%d = %d %s", number, rec.Code, rec.Body.String())
	}
	var answer map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode release answer: %v (%s)", err, rec.Body.String())
	}
	noWork, _ := answer["no_work"].(map[string]any)
	return noWork
}

// supersededCall is one call the lane made to the forge check.
type supersededCall struct {
	repo   string
	number int
	byRepo string
	by     int
}

// stubSupersededResolver replaces the forge check with a fixed answer and
// records the calls.
func stubSupersededResolver(t *testing.T, res ghpkg.FixerSupersededClaim, err error) *[]supersededCall {
	t.Helper()
	calls := &[]supersededCall{}
	t.Cleanup(func() { fixerSupersededResolveOverride = nil })
	fixerSupersededResolveOverride = func(_ context.Context, repo string, number int, byRepo string, by int) (ghpkg.FixerSupersededClaim, error) {
		*calls = append(*calls, supersededCall{repo, number, byRepo, by})
		return res, err
	}
	return calls
}

// fixerSupersededAudit lists the fixer-superseded audit actions recorded so far.
func fixerSupersededAudit(s *Server) []string {
	var out []string
	for _, e := range s.audit.RecentWithPrefixSince(time.Time{}, ghpkg.FixerSupersededAuditPrefix) {
		out = append(out, e.Action)
	}
	return out
}

// TestNoWorkNeededOutcomeWithholdsUnchangedHead: a fixer releases a pull
// request as no_work_needed. The lane stops offering that head, names why,
// refuses a claim on it with the same reason, and the board stops promising a
// pickup.
func TestNoWorkNeededOutcomeWithholdsUnchangedHead(t *testing.T) {
	s := noWorkLaneTestServer(t)
	if offered, _ := noWorkLane(t, s); offered[25724].HeadSHA != "aaa" {
		t.Fatalf("fixture: #25724 not offered at head aaa: %+v", offered)
	}
	boardRow := StageTrackerItem{Kind: "pr", Repo: "hivecommons/hive", Number: 25724, Head: "aaa", Author: "clubanderson", Stage: 72}
	if !s.stageTrackerPoolOffered(boardRow) {
		t.Fatal("fixture: the board does not say the pool offers #25724")
	}
	noWork := noWorkRelease(t, s, 25724, map[string]any{"outcome": " No_Work_Needed ", "reason": "checks are green on this head"})
	if noWork["withheld"] != true || noWork["withheld_reason"] != withheldReasonPRNoWorkNeeded || noWork["head_sha"] != "aaa" {
		t.Fatalf("no_work = %v, want withheld pr_no_work_needed at head aaa", noWork)
	}
	offered, withheld := noWorkLane(t, s)
	if _, ok := offered[25724]; ok {
		t.Fatal("#25724 was offered again on the head a fixer found nothing to do on")
	}
	row, ok := withheld[25724]
	if !ok || row.Reason != withheldReasonPRNoWorkNeeded || row.Filtered != filterNoWorkVerdict || row.Short != "nothing to push at this head" {
		t.Fatalf("withheld row = %+v, want pr_no_work_needed / no_work_verdict", row)
	}
	if !strings.Contains(row.Detail, "checks are green on this head") || !strings.Contains(row.Detail, "offered again when its head moves") {
		t.Fatalf("withheld detail = %q, want the worker's note and what lifts it", row.Detail)
	}
	if _, ok := offered[25813]; !ok {
		t.Fatal("#25813, which carries no outcome, left the lane too")
	}
	// The claim route refuses it by the same name.
	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "hivecommons/hive", "number": 25724, "instance": "w2"})
	var refusal map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &refusal)
	if rec.Code != http.StatusConflict || refusal["status"] != "not_in_lane" || refusal["withheld_reason"] != withheldReasonPRNoWorkNeeded {
		t.Fatalf("claim of a withheld head = %d %v, want 409 not_in_lane pr_no_work_needed", rec.Code, refusal)
	}
	// The board's "the pool will pick this up" caption follows the lane.
	if s.stageTrackerPoolOffered(boardRow) {
		t.Fatal("the board still says the pool offers the withheld head")
	}
}

// TestNoWorkOutcomeLiftsOnNewHead: the record is about one head. A pull
// request whose head has moved is offered again; an unknown current head keeps
// the withhold; a record with no head is never stored.
func TestNoWorkOutcomeLiftsOnNewHead(t *testing.T) {
	s := noWorkLaneTestServer(t)
	claims := s.clankerLaneClaims()
	// Recorded on an older head than the one the lane lists (aaa).
	if !claims.recordNoWork("hivecommons/hive", 25724, clankerLaneNoWork{HeadSHA: "old", Outcome: clankerLaneOutcomeNoWorkNeeded}) {
		t.Fatal("record refused")
	}
	offered, withheld := noWorkLane(t, s)
	if _, ok := offered[25724]; !ok {
		t.Fatalf("#25724 not offered after its head moved; withheld=%+v", withheld[25724])
	}
	if _, ok := claims.noWorkAtHead("hivecommons/hive", 25724, ""); ok {
		t.Fatal("the lifted record is still stored")
	}

	if !claims.recordNoWork("HiveCommons/Hive", 25724, clankerLaneNoWork{HeadSHA: " AAA ", Outcome: clankerLaneOutcomeSuperseded}) {
		t.Fatal("record refused")
	}
	if rec, ok := claims.noWorkAtHead("hivecommons/hive", 25724, ""); !ok || rec.HeadSHA != "AAA" || rec.At.IsZero() {
		t.Fatalf("unknown current head = %+v,%v, want the record kept", rec, ok)
	}
	if _, ok := claims.noWorkAtHead("hivecommons/hive", 25724, "aaa"); !ok {
		t.Fatal("the same head in another case lifted the record")
	}
	if _, ok := claims.noWorkAtHead("hivecommons/hive", 25813, "bbb"); ok {
		t.Fatal("a record on one pull request withheld another")
	}

	if claims.recordNoWork("hivecommons/hive", 25813, clankerLaneNoWork{HeadSHA: "  ", Outcome: clankerLaneOutcomeNoWorkNeeded}) {
		t.Fatal("a record with no head was stored: it could never lift")
	}
	var none *clankerLaneClaimStore
	if none.recordNoWork("o/r", 1, clankerLaneNoWork{HeadSHA: "a"}) {
		t.Fatal("nil store recorded")
	}
	if _, ok := none.noWorkAtHead("o/r", 1, "a"); ok {
		t.Fatal("nil store answered")
	}
}

// TestNoWorkOutcomeSurvivesRestartAndIsBounded: the record is in the durable
// ledger, so a second store on the same file (a restart) withholds the same
// head, and the oldest records are dropped past the cap.
func TestNoWorkOutcomeSurvivesRestartAndIsBounded(t *testing.T) {
	path := filepath.Join(t.TempDir(), clankerLaneClaimsFileName)
	first := newClankerLaneClaimStore()
	first.setLedgerPath(path)
	if !first.recordNoWork("o/r", 7, clankerLaneNoWork{HeadSHA: "h7", Outcome: clankerLaneOutcomeSuperseded, SupersededBy: "o/r#9", Resolution: ghpkg.FixerSupersededActionParked}) {
		t.Fatal("record refused")
	}
	second := newClankerLaneClaimStore()
	second.setLedgerPath(path)
	rec, ok := second.noWorkAtHead("o/r", 7, "h7")
	if !ok || rec.Outcome != clankerLaneOutcomeSuperseded || rec.SupersededBy != "o/r#9" || rec.Resolution != ghpkg.FixerSupersededActionParked {
		t.Fatalf("after a restart = %+v,%v, want the superseded record", rec, ok)
	}
	// A claim and release through the restarted store must not drop it.
	second.Claim("scanner", "o/r", 8, clankerLaneSourceIssue, "alice")
	second.Release("scanner", "o/r", 8, "alice")
	third := newClankerLaneClaimStore()
	third.setLedgerPath(path)
	if _, ok := third.noWorkAtHead("o/r", 7, "h7"); !ok {
		t.Fatal("an unrelated release erased the record from the ledger")
	}

	bounded := newClankerLaneClaimStore()
	at := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	bounded.now = func() time.Time { at = at.Add(time.Second); return at }
	for n := 1; n <= clankerLaneNoWorkMax+2; n++ {
		bounded.recordNoWork("o/r", n, clankerLaneNoWork{HeadSHA: fmt.Sprintf("h%d", n), Outcome: clankerLaneOutcomeNoWorkNeeded})
	}
	if len(bounded.noWork) != clankerLaneNoWorkMax {
		t.Fatalf("records = %d, want the cap %d", len(bounded.noWork), clankerLaneNoWorkMax)
	}
	if _, ok := bounded.noWorkAtHead("o/r", 2, ""); ok {
		t.Fatal("the oldest records were kept past the cap")
	}
	if _, ok := bounded.noWorkAtHead("o/r", 3, ""); !ok {
		t.Fatal("a record inside the cap was dropped")
	}
}

// TestSupersededOutcomeVerifiedCloses: a true report is checked by the hive
// (never taken on the worker's word) and closed. The check is asked about the
// pull request the report named; the closed pull request needs no withhold.
func TestSupersededOutcomeVerifiedCloses(t *testing.T) {
	s := noWorkLaneTestServer(t)
	calls := stubSupersededResolver(t, ghpkg.FixerSupersededClaim{Action: ghpkg.FixerSupersededActionClosed, Reason: "closed-already-landed", HeadSHA: "aaa", SupersededBy: 25857, Verified: true}, nil)
	noWork := noWorkRelease(t, s, 25724, map[string]any{"outcome": "superseded", "superseded_by": "hivecommons/hive#25857"})
	if len(*calls) != 1 || (*calls)[0] != (supersededCall{"hivecommons/hive", 25724, "hivecommons/hive", 25857}) {
		t.Fatalf("forge check calls = %+v, want one for hivecommons/hive#25724 against hivecommons/hive#25857", *calls)
	}
	if noWork["resolution"] != ghpkg.FixerSupersededActionClosed || noWork["verified"] != true || noWork["withheld"] != false || noWork["superseded_by"] != "hivecommons/hive#25857" {
		t.Fatalf("no_work = %v, want closed, verified, not withheld", noWork)
	}
	if _, ok := s.clankerLaneClaims().noWorkAtHead("hivecommons/hive", 25724, ""); ok {
		t.Fatal("a closed pull request left a withhold record behind")
	}
	if got := fixerSupersededAudit(s); len(got) != 1 || got[0] != ghpkg.FixerSupersededAuditPrefix+ghpkg.FixerSupersededActionClosed {
		t.Fatalf("audit = %v, want one fixer-superseded-closed", got)
	}
}

// TestSupersededOutcomeFalseReportIsParkedAndWithheld: the hive checked the
// report and did not close (the named pull request is not merged). The pull
// request is surfaced (the audit row, the withheld row with the reason) and
// is not handed to the next worker on the same head.
func TestSupersededOutcomeFalseReportIsParkedAndWithheld(t *testing.T) {
	for _, action := range []string{ghpkg.FixerSupersededActionParked, ghpkg.FixerSupersededActionAlreadyParked, ghpkg.FixerSupersededActionSuppressed, ghpkg.FixerSupersededActionKept} {
		t.Run(action, func(t *testing.T) {
			s := noWorkLaneTestServer(t)
			stubSupersededResolver(t, ghpkg.FixerSupersededClaim{Action: action, Reason: "superseding-pr-not-merged", HeadSHA: "aaa", SupersededBy: 25857}, nil)
			noWork := noWorkRelease(t, s, 25724, map[string]any{"outcome": "superseded", "superseded_by": "#25857"})
			if noWork["resolution"] != action || noWork["verified"] != false || noWork["withheld"] != true || noWork["withheld_reason"] != withheldReasonPRSuperseded {
				t.Fatalf("no_work = %v, want %s, unverified, withheld pr_superseded", noWork, action)
			}
			offered, withheld := noWorkLane(t, s)
			if _, ok := offered[25724]; ok {
				t.Fatal("#25724 was offered again after a superseded report on the same head")
			}
			row := withheld[25724]
			if row.Reason != withheldReasonPRSuperseded || row.Short != "reported superseded" || !strings.Contains(row.Detail, "superseded by #25857") || !strings.Contains(row.Detail, "superseding-pr-not-merged") {
				t.Fatalf("withheld row = %+v, want pr_superseded naming #25857 and the reason", row)
			}
			if got := fixerSupersededAudit(s); len(got) != 1 || got[0] != ghpkg.FixerSupersededAuditPrefix+action {
				t.Fatalf("audit = %v, want fixer-superseded-%s", got, action)
			}
		})
	}
}

// TestSupersededReportKeepsTheClaimUntilItIsRecorded: the hive's check of a
// superseded report reads the forge and can take seconds. The claim is what
// keeps the pull request from the fix queue in that time. Observed 2026-12-29 on
// hivecommons/hive#28009 (hive v6): a relay was given the head six seconds
// before the report was recorded (hivecommons/hive#28029).
func TestSupersededReportKeepsTheClaimUntilItIsRecorded(t *testing.T) {
	s := noWorkLaneTestServer(t)
	held := false
	t.Cleanup(func() { fixerSupersededResolveOverride = nil })
	fixerSupersededResolveOverride = func(_ context.Context, repo string, number int, _ string, by int) (ghpkg.FixerSupersededClaim, error) {
		_, held = s.clankerLaneClaims().claimRecord("scanner", repo, number)
		return ghpkg.FixerSupersededClaim{Action: ghpkg.FixerSupersededActionParked, Reason: "has-diff", HeadSHA: "aaa", SupersededBy: by}, nil
	}
	noWork := noWorkRelease(t, s, 25724, map[string]any{"outcome": "superseded", "superseded_by": "#25857"})
	if !held {
		t.Fatal("the claim was released before the superseded report was recorded")
	}
	if noWork["withheld"] != true {
		t.Fatalf("no_work = %v, want withheld", noWork)
	}
	if _, still := s.clankerLaneClaims().claimRecord("scanner", "hivecommons/hive", 25724); still {
		t.Fatal("the claim was not released after the report was recorded")
	}
}

// TestSupersededOutcomeUsesForgeHead: the head the check ran on is the one the
// record is tied to, so a report checked on a head the lane has not caught up
// with does not withhold the lane's (different) head.
func TestSupersededOutcomeUsesForgeHead(t *testing.T) {
	s := noWorkLaneTestServer(t)
	stubSupersededResolver(t, ghpkg.FixerSupersededClaim{Action: ghpkg.FixerSupersededActionParked, Reason: "has-diff", HeadSHA: "forge-head"}, nil)
	if noWork := noWorkRelease(t, s, 25724, map[string]any{"outcome": "superseded", "superseded_by": "25857"}); noWork["head_sha"] != "forge-head" {
		t.Fatalf("no_work = %v, want the forge's head", noWork)
	}
	if rec, ok := s.clankerLaneClaims().noWorkAtHead("hivecommons/hive", 25724, "forge-head"); !ok || rec.HeadSHA != "forge-head" {
		t.Fatalf("record = %+v,%v, want it on the forge's head", rec, ok)
	}
}

// TestSupersededOutcomeForgeErrorStaysOnOffer: when the forge could not be
// read the report is not settled: nothing is recorded, the pull request stays
// on offer, and the failure is on the audit log.
func TestSupersededOutcomeForgeErrorStaysOnOffer(t *testing.T) {
	s := noWorkLaneTestServer(t)
	stubSupersededResolver(t, ghpkg.FixerSupersededClaim{}, errors.New("502 from the forge"))
	noWork := noWorkRelease(t, s, 25724, map[string]any{"outcome": "superseded", "superseded_by": "#25857"})
	if noWork["withheld"] != false || noWork["error"] != "502 from the forge" {
		t.Fatalf("no_work = %v, want not withheld with the error", noWork)
	}
	if offered, _ := noWorkLane(t, s); offered[25724].Number != 25724 {
		t.Fatal("#25724 was hidden on a report nobody verified")
	}
	if got := fixerSupersededAudit(s); len(got) != 1 || got[0] != ghpkg.FixerSupersededAuditPrefix+"error" {
		t.Fatalf("audit = %v, want fixer-superseded-error", got)
	}
}

// TestSupersededOutcomeWithoutForgeClient: a hive with no forge client cannot
// check or close anything. The report is recorded as unverified and the head
// is withheld rather than re-offered.
func TestSupersededOutcomeWithoutForgeClient(t *testing.T) {
	s := noWorkLaneTestServer(t)
	s.deps.GHClient = nil
	noWork := noWorkRelease(t, s, 25724, map[string]any{"outcome": "superseded", "superseded_by": "#25857"})
	if noWork["resolution"] != clankerLaneNoWorkUnverified || noWork["withheld"] != true {
		t.Fatalf("no_work = %v, want unverified and withheld", noWork)
	}
	if _, has := noWork["verified"]; has {
		t.Fatalf("no_work = %v: an unchecked report must not carry a verified answer", noWork)
	}
	_, withheld := noWorkLane(t, s)
	if row := withheld[25724]; row.Reason != withheldReasonPRSuperseded || !strings.Contains(row.Detail, "no forge client") {
		t.Fatalf("withheld row = %+v, want pr_superseded saying it was not checked", row)
	}
}

// TestOrdinaryReleaseRecordsNoOutcome: only the two outcomes are acted on, and
// only on a lane that carries fix work. Every other release is unchanged.
func TestOrdinaryReleaseRecordsNoOutcome(t *testing.T) {
	s := noWorkLaneTestServer(t)
	// Two finished turns without a push would reach the default no-progress
	// cap (hivecommons/hive#25999) and take the head off the lane for that
	// reason. This test is about the no-work outcomes alone, so the cap is
	// raised out of its way; clanker_lane_no_progress_test.go pins the bound.
	const noProgressCapOutOfTheWay = 10
	s.deps.Config.Hub.ClankerLaneNoProgressCap = noProgressCapOutOfTheWay
	calls := stubSupersededResolver(t, ghpkg.FixerSupersededClaim{Action: ghpkg.FixerSupersededActionClosed}, nil)
	for _, outcome := range []string{"completed", "failed", "abandoned", ""} {
		if noWork := noWorkRelease(t, s, 25724, map[string]any{"outcome": outcome}); noWork != nil {
			t.Fatalf("outcome %q answered no_work = %v, want none", outcome, noWork)
		}
	}
	if offered, _ := noWorkLane(t, s); offered[25724].Number != 25724 {
		t.Fatal("an ordinary release took #25724 off the lane")
	}
	// A release that did not release anything (no claim held) acts on nothing.
	rec := roleWorkPost(t, s, "/api/contribute/role-work/release", "alice",
		map[string]any{"role": "scanner", "repo": "hivecommons/hive", "number": 25724, "instance": "w1", "outcome": "superseded", "superseded_by": "#25857"})
	if strings.Contains(rec.Body.String(), "no_work") || len(*calls) != 0 {
		t.Fatalf("an unheld release was acted on: %s calls=%v", rec.Body.String(), *calls)
	}
	// The reviewer lane carries no fix work: the outcome is only a word there.
	req := clankerRoleClaimRequest{Role: "reviewer", Repo: "hivecommons/hive", Number: 25724, Outcome: "superseded", SupersededBy: "#25857"}
	if got := s.recordLaneNoWorkOutcome(context.Background(), "reviewer", "hivecommons/hive", req, "alice#w1"); got != nil || len(*calls) != 0 {
		t.Fatalf("reviewer-lane release = %v calls=%v, want nothing", got, *calls)
	}
	// An item the lanes do not know as a pull request is not recorded: its
	// head is unknown, so the record could never lift.
	req = clankerRoleClaimRequest{Role: "scanner", Repo: "hivecommons/hive", Number: 4242, Outcome: "no_work_needed"}
	got := s.recordLaneNoWorkOutcome(context.Background(), "scanner", "hivecommons/hive", req, "alice#w1")
	if got["withheld"] != false {
		t.Fatalf("unknown item = %v, want not withheld", got)
	}
	if _, has := got["withheld_reason"]; has {
		t.Fatalf("unknown item = %v, want no withheld reason", got)
	}
}

// TestNoWorkOutcomeWithholdsFixQueueItem: a fix-queue pull request with a
// recorded outcome on its head is withheld by name on the REST lane (and not
// re-listed as rework), and the websocket dispatcher does not hand it out
// either. A person's reroute still goes out, and a new head lifts it.
func TestNoWorkOutcomeWithholdsFixQueueItem(t *testing.T) {
	s := noWorkLaneTestServer(t)
	s.contributeHub.fixQueue().Enqueue("", fixqueue.Item{
		Repo: "hivecommons/hive", Number: 25813, HeadSHA: "bbb", Title: "conflicting",
		Cause: fixqueue.Cause{Signature: "check-failing:b"},
	})
	if got := s.lanePRHead(context.Background(), "hivecommons/hive", 25813); got != "bbb" {
		t.Fatalf("lane head = %q, want the fix queue's bbb", got)
	}
	s.clankerLaneClaims().recordNoWork("hivecommons/hive", 25813, clankerLaneNoWork{HeadSHA: "bbb", Outcome: clankerLaneOutcomeNoWorkNeeded})
	offered, withheld := noWorkLane(t, s)
	if _, ok := offered[25813]; ok {
		t.Fatalf("#25813 offered (source %q) despite the recorded outcome", offered[25813].Source)
	}
	if row := withheld[25813]; row.Reason != withheldReasonPRNoWorkNeeded || row.Title != "conflicting" {
		t.Fatalf("withheld row = %+v, want pr_no_work_needed", row)
	}
	items, rows, _, _, _ := s.clankerUnclaimedItems(context.Background(), "scanner", 0)
	seen := 0
	for _, it := range items {
		if it.Number == 25813 {
			seen++
		}
	}
	for _, w := range rows {
		if w.Number == 25813 {
			seen++
		}
	}
	if seen != 1 {
		t.Fatalf("#25813 appears %d times across items and withheld, want once", seen)
	}
}

// TestNoWorkOutcomeNotDispatchedOverWebsocket is the relay channel's half: the
// fix queue keeps the item, and no relay is handed the head.
func TestNoWorkOutcomeNotDispatchedOverWebsocket(t *testing.T) {
	hub, s := covK2Hub(t)
	hub.fixPushAccessHook = fixAccessByLogin(nil, fixAccessAllowed)
	hub.fixQueue().Enqueue("", fixqueue.Item{Repo: "org/r", Number: 5, HeadSHA: "abc", OpenedAt: time.Now().Add(-time.Hour)})
	s.clankerLaneClaims().recordNoWork("org/r", 5, clankerLaneNoWork{HeadSHA: "abc", Outcome: clankerLaneOutcomeSuperseded})
	relay := fixConn(hub, "writer", fixCaps(capFixPRInterrupt), time.Now())
	if msg := hub.selectFixTask(relay); msg != nil {
		t.Fatalf("the relay was handed a head with a recorded outcome: %+v", msg)
	}
	if queued := hub.fixQueue().Queued(""); len(queued) != 1 || queued[0].Number != 5 {
		t.Fatalf("queued = %+v, want the item still queued", queued)
	}
	// A new head on the queued item lifts the withhold.
	s.clankerLaneClaims().recordNoWork("org/r", 5, clankerLaneNoWork{HeadSHA: "older", Outcome: clankerLaneOutcomeSuperseded})
	msg := hub.selectFixTask(relay)
	if msg == nil || msg.Kind != taskKindFixPR || len(msg.FixPRs) != 1 || msg.FixPRs[0].Number != 5 {
		t.Fatalf("ready after the head moved = %+v, want the fix", msg)
	}
}

// TestNoWorkOutcomeRerouteStillDispatched: a person who reroutes the pull
// request to a relay has decided; the recorded outcome does not overrule them.
func TestNoWorkOutcomeRerouteStillDispatched(t *testing.T) {
	hub, s := covK2Hub(t)
	hub.fixPushAccessHook = fixAccessByLogin(nil, fixAccessAllowed)
	hub.fixQueue().Enqueue("", fixqueue.Item{Repo: "org/r", Number: 7, HeadSHA: "abc", OpenedAt: time.Now().Add(-time.Hour),
		RerouteFrom: "carol", RerouteBy: "op", RerouteReason: "please take this"})
	s.clankerLaneClaims().recordNoWork("org/r", 7, clankerLaneNoWork{HeadSHA: "abc", Outcome: clankerLaneOutcomeNoWorkNeeded})
	msg := hub.selectFixTask(fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now()))
	if msg == nil || len(msg.FixPRs) != 1 || msg.FixPRs[0].Number != 7 {
		t.Fatalf("ready = %+v, want the rerouted fix", msg)
	}
}

func TestParseSupersededBy(t *testing.T) {
	cases := []struct {
		raw    string
		repo   string
		number int
	}{
		{"hivecommons/hive#25857", "hivecommons/hive", 25857},
		{" #25857 ", "", 25857},
		{"25857", "", 25857},
		{"https://github.com/hivecommons/buzzsaw/pull/263", "hivecommons/buzzsaw", 263},
		{"https://github.com/hivecommons/buzzsaw/pull/263/", "hivecommons/buzzsaw", 263},
		{"hivecommons/hive25857", "", 0},
		{"the merged one", "", 0},
		{"#12 and #13", "", 0},
		{"", "", 0},
		{"#99999999999999999999999", "", 0},
	}
	for _, tc := range cases {
		if repo, n := parseSupersededBy(tc.raw); repo != tc.repo || n != tc.number {
			t.Errorf("parseSupersededBy(%q) = %q,%d, want %q,%d", tc.raw, repo, n, tc.repo, tc.number)
		}
	}
}

// TestNoWorkDetailSaysWhatHappened pins the words on a withheld row for each
// way a superseded report can end, and that both reasons are registered with a
// label and a tag.
func TestNoWorkDetailSaysWhatHappened(t *testing.T) {
	cases := []struct {
		rec  clankerLaneNoWork
		want string
	}{
		{clankerLaneNoWork{Outcome: clankerLaneOutcomeNoWorkNeeded}, "A fixer found nothing to change at this head. It is offered again"},
		{clankerLaneNoWork{Outcome: clankerLaneOutcomeSuperseded, SupersededBy: "o/r#9", Resolution: ghpkg.FixerSupersededActionParked, Reason: "has-diff"}, "superseded by o/r#9; the hive did not close it and asked the owner (has-diff)"},
		{clankerLaneNoWork{Outcome: clankerLaneOutcomeSuperseded, Resolution: ghpkg.FixerSupersededActionSuppressed, Reason: "has-diff"}, "superseded by another pull request; the hive did not close it, and its settings keep the owner question off the forge"},
		{clankerLaneNoWork{Outcome: clankerLaneOutcomeSuperseded, SupersededBy: "#9", Resolution: ghpkg.FixerSupersededActionKept, Reason: "held"}, "the hive left it as it is (held)"},
		{clankerLaneNoWork{Outcome: clankerLaneOutcomeSuperseded, SupersededBy: "#9"}, "the hive is checking the report"},
	}
	for _, tc := range cases {
		if got := tc.rec.detail(); !strings.Contains(got, tc.want) {
			t.Errorf("detail(%+v) = %q, want it to contain %q", tc.rec, got, tc.want)
		}
	}
	for _, reason := range []string{withheldReasonPRSuperseded, withheldReasonPRNoWorkNeeded} {
		if withheldReasonLabel(reason) == reason || withheldReasonTags[reason] == "" {
			t.Errorf("reason %q is missing its label or tag", reason)
		}
	}
}

// TestSupersededResolverDefaultsToForgeClient: with no test seam the server
// uses the forge client's check, and has none without a client.
func TestSupersededResolverDefaultsToForgeClient(t *testing.T) {
	s := noWorkLaneTestServer(t)
	s.deps.GHClient = nil
	if s.supersededResolver() != nil {
		t.Fatal("a server with no forge client has a resolver")
	}
	var none *Server
	if none.supersededResolver() != nil {
		t.Fatal("nil server has a resolver")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	defer srv.Close()
	s.deps.GHClient = ghpkg.NewClientForTest(srv.URL, "o", []string{"r"}, s.logger)
	resolve := s.supersededResolver()
	if resolve == nil {
		t.Fatal("a server with a forge client has no resolver")
	}
	if _, err := resolve(context.Background(), "o/r", 1, "", 2); err == nil {
		t.Fatal("the forge client's check was not the one called")
	}
}
