package dashboard

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// The fixing-lane regression suite (hivecommons/hive). Measured live on the
// hivecommons/hive hub (2026-12-21): twelve pull requests sat at
// stage/070-fixing — changes requested, merge conflicts, needs-rebase, red
// checks — while GET /api/contribute/role-work?role=scanner answered items: 0
// and every scanner seat was idle. The scanner lane offered issues only; the
// fix-queue half of the lane is fed by nudges and reroutes, so a PR the stage
// engine parked at 070 without a nudge never reached it. The lane must offer
// the board's 070 rows that need remediation, with the same claim semantics as
// every other lane, and must not offer work that is not the hive's to do.

// fixingTestHead is the head SHA every fixture PR is on.
const fixingTestHead = "abc1234def5678"

// fixingBoardRow is one board row at 070-fixing as the tracker encodes it.
// A clanker row is drawn as the registry rule classifies one (the author is a
// contributor registered on this hive), the only clanker kind the lane trusts
// as non-human (fixingLaneIdentityBound); the trailer-only spoof has its own
// case in TestFixingLaneWithholdsTrailerOnlyClanker.
func fixingBoardRow(number int, author, authorKind string) StageTrackerItem {
	row := StageTrackerItem{
		Repo:       "myorg/repo1",
		Number:     number,
		Kind:       "pr",
		Title:      "Rework the retry budget",
		URL:        "https://example.test/pr/" + strconv.Itoa(number),
		Author:     author,
		AuthorKind: authorKind,
		Head:       fixingTestHead,
		BaseRef:    "v6",
		Stage:      trackerNumberFixing,
		StageSlug:  "070-fixing",
		StageSince: timePtr(time.Now().Add(-3 * time.Hour)),
		CreatedAt:  timePtr(time.Now().Add(-26 * time.Hour)),
	}
	if authorKind == authorKindClanker {
		row.AuthorKindSource = authorKindSrcRegistry
	}
	return row
}

// installFixingBoard installs the board's tracker body (the memoised
// /api/stage-tracker payload the lane and the board both read) for the test
// server, and makes sure the server has a status so the payload is readable.
// A board installed mid-case also drops the lane's shared snapshot: the
// listing is served from it for the snapshot TTL, so a test that reinstalls
// the board (a moved head, a row that left it) would otherwise be answered
// from the lane the old board built — the same invalidation recordNoWork and
// a settled release perform when they change what the lane offers.
func installFixingBoard(t *testing.T, s *Server, items ...StageTrackerItem) {
	t.Helper()
	body, err := json.Marshal(struct {
		Items []StageTrackerItem `json:"items"`
	}{Items: items})
	if err != nil {
		t.Fatalf("marshal tracker body: %v", err)
	}
	s.statusMu.Lock()
	if s.status == nil {
		s.status = &StatusPayload{}
	}
	s.statusMu.Unlock()
	s.stageTrackerCacheMu.Lock()
	s.stageTrackerCache = stageTrackerCache{body: body, etag: "test", generatedAt: time.Now()}
	s.stageTrackerCacheMu.Unlock()
	s.laneSnapshots().invalidate()
}

// decodeLaneBody reads one role-work response body.
func decodeLaneBody(t *testing.T, body []byte) clankerRoleWorkResponse {
	t.Helper()
	var resp clankerRoleWorkResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode lane: %v (body %s)", err, string(body))
	}
	return resp
}

// laneGet reads the scanner lane for user.
func laneGet(t *testing.T, s *Server, user string) clankerRoleWorkResponse {
	t.Helper()
	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=scanner", user)
	if rec.Code != http.StatusOK {
		t.Fatalf("lane status %d: %s", rec.Code, rec.Body.String())
	}
	return decodeLaneBody(t, rec.Body.Bytes())
}

// fixingLaneTestServer is the scanner-granted server every case uses.
func fixingLaneTestServer(t *testing.T) *Server {
	t.Helper()
	s := roleWorkTestServer(t)
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: "bob", ContributorID: "c-bob", TrustTier: "trusted",
	})
	s.deps.Config.Hub.ClankerAgentGrants = append(s.deps.Config.Hub.ClankerAgentGrants,
		config.ClankerAgentGrant{Login: "bob", Role: "scanner"})
	return s
}

// laneItemsByNumber indexes a lane answer's offered items.
func laneItemsByNumber(resp clankerRoleWorkResponse) map[int]clankerRoleWorkItem {
	out := map[int]clankerRoleWorkItem{}
	for _, it := range resp.Items {
		out[it.Number] = it
	}
	return out
}

// laneWithheldByNumber indexes a lane answer's withheld rows.
func laneWithheldByNumber(resp clankerRoleWorkResponse) map[int]clankerRoleWorkWithheld {
	out := map[int]clankerRoleWorkWithheld{}
	for _, w := range resp.Withheld {
		out[w.Number] = w
	}
	return out
}

// boardCodeActivity runs the board's own remediation rendering on a row, the
// step buildStageTracker performs, so a test can assert the board and the lane
// agree on the same row.
func boardCodeActivity(it StageTrackerItem, laneClaim *StageTrackerRemediation, now time.Time) StageTrackerItem {
	got := it
	stageTrackerApplyRemediationWithLane(&got, review.DispatchState{}, nil, "scanner", laneClaim, now)
	return got
}

// TestFixingLaneOffersChangesRequestedPRAndItIsClaimable is the incident pin:
// a PR the board shows at 070 with a changes-requested review is offered on
// the scanner lane with what a fixer needs, and the claim lifecycle is the one
// every other lane uses — first worker claims, the item reads held, a second
// worker is refused by name, and the board reads Remediating meanwhile.
func TestFixingLaneOffersChangesRequestedPRAndItIsClaimable(t *testing.T) {
	s := fixingLaneTestServer(t)
	row := fixingBoardRow(201, "zoe", authorKindClanker)
	row.ReviewActivity = &StageTrackerActivity{
		Head: fixingTestHead, State: "changes_requested",
		Caption: "2 findings: the retry budget is unbounded; no test covers the backoff",
	}
	installFixingBoard(t, s, row)

	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=scanner", "alice")
	if rec.Code != http.StatusOK {
		t.Fatalf("lane status %d: %s", rec.Code, rec.Body.String())
	}
	resp := decodeLaneBody(t, rec.Body.Bytes())
	it, ok := laneItemsByNumber(resp)[201]
	if !ok {
		t.Fatalf("a changes_requested PR at stage 70 must be offered; lane = %+v", resp.Items)
	}
	if it.Source != clankerLaneSourceFixReview || it.FixReason != fixingReasonChangesRequested {
		t.Errorf("source/fix_reason = %q/%q, want %q/%q", it.Source, it.FixReason, clankerLaneSourceFixReview, fixingReasonChangesRequested)
	}
	if it.HeadSHA != fixingTestHead {
		t.Errorf("head_sha = %q, want the board row's head %q (a fixer needs the exact head)", it.HeadSHA, fixingTestHead)
	}
	if !strings.Contains(it.FailingReason, "requested changes") {
		t.Errorf("failing_reason = %q, want the review ask named", it.FailingReason)
	}
	if !strings.Contains(it.ReviewSummary, "unbounded") {
		t.Errorf("review_summary = %q, want the review track's findings summary", it.ReviewSummary)
	}
	if !it.BranchWritable {
		t.Error("branch_writable must be true on an offered PR: the hive can push the base branch")
	}
	// The board shows the same row unclaimed and claimable.
	now := time.Now()
	if got := boardCodeActivity(row, nil, now); got.CodeActivity == nil || got.CodeActivity.State != codeStateUnassigned {
		t.Errorf("board state before the claim = %+v, want %q (claimable)", got.CodeActivity, codeStateUnassigned)
	}

	// Claim it: the board and the lane must both flip to in progress.
	claimRec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 201})
	var claimBody map[string]any
	if err := json.Unmarshal(claimRec.Body.Bytes(), &claimBody); err != nil {
		t.Fatalf("decode claim: %v", err)
	}
	if claimBody["status"] != "claimed" {
		t.Fatalf("claim of an offered fixing PR = %v (%s)", claimBody["status"], claimRec.Body.String())
	}

	rec = roleWorkGet(t, s, "/api/contribute/role-work?role=scanner", "alice")
	held := laneItemsByNumber(decodeLaneBody(t, rec.Body.Bytes()))[201]
	if held.ClaimedBy != "alice" || held.ClaimExpiresAt.IsZero() {
		t.Fatalf("claimed fixing PR should read held by alice: %+v", held)
	}
	claim, ok := s.clankerLaneClaims().LiveFixClaim("myorg/repo1", 201)
	if !ok {
		t.Fatal("the lane claim registry must hold the claim")
	}
	got := boardCodeActivity(row, s.stageTrackerLaneClaim(row.Repo, row.Number), now)
	if got.Remediation == nil || got.Remediation.Kind != remediationKindClaim || got.Remediation.Source != stageTrackerLaneClaimSource {
		t.Fatalf("board remediation = %+v, want claim evidence from the role-work lane", got.Remediation)
	}
	if got.CodeActivity == nil || got.CodeActivity.State != codeStateRemediating || !strings.HasPrefix(got.CodeActivity.Caption, "Remediating") {
		t.Fatalf("board state after the claim = %+v, want %q (in progress)", got.CodeActivity, codeStateRemediating)
	}
	if !strings.Contains(got.Remediation.Actor, claim.Holder) {
		t.Errorf("board names %q, want the claim holder %q", got.Remediation.Actor, claim.Holder)
	}

	// A second worker's claim is refused by name, exactly as on every lane.
	rec = roleWorkPost(t, s, "/api/contribute/role-work/claim", "bob",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 201})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "alice") {
		t.Fatalf("second claim = %d %s, want 409 naming alice", rec.Code, rec.Body.String())
	}
}

// TestFixingLaneOffersConflictingPR pins the conflict half: a PR the board
// files at 070 because its branch conflicts (the needs-rebase label or
// modifier) is offered with the rebase named, and claimable.
func TestFixingLaneOffersConflictingPR(t *testing.T) {
	s := fixingLaneTestServer(t)
	row := fixingBoardRow(202, "zoe", authorKindClanker)
	row.Modifiers = []string{modNeedsRebase}
	row.Labels = []string{"stage/070-fixing", "needs-rebase"}
	installFixingBoard(t, s, row)

	resp := laneGet(t, s, "alice")
	it, ok := laneItemsByNumber(resp)[202]
	if !ok {
		t.Fatalf("a conflicting PR at stage 70 must be offered; lane = %+v", resp.Items)
	}
	if it.Source != clankerLaneSourceFixConflict || it.FixReason != fixingReasonConflicting {
		t.Errorf("source/fix_reason = %q/%q, want %q/%q", it.Source, it.FixReason, clankerLaneSourceFixConflict, fixingReasonConflicting)
	}
	if !it.Conflicting || !strings.Contains(it.FailingReason, "rebase") {
		t.Errorf("conflicting=%v failing_reason=%q, want the rebase named", it.Conflicting, it.FailingReason)
	}
	claimRec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 202})
	if !strings.Contains(claimRec.Body.String(), `"claimed"`) {
		t.Fatalf("claim of a conflicting PR = %d %s, want claimed", claimRec.Code, claimRec.Body.String())
	}
}

// TestFixingLaneWithholdsSharedCIInfrastructure pins the infrastructure
// exclusion: a head the hive deferred to a shared-CI incident (the shared
// FOSSA/license outage class) is not offered, does not count toward the lane's
// offerable total, and cannot be claimed.
func TestFixingLaneWithholdsSharedCIInfrastructure(t *testing.T) {
	s := fixingLaneTestServer(t)
	row := fixingBoardRow(203, "zoe", authorKindClanker)
	row.CIActivity = &StageTrackerActivity{Head: fixingTestHead, State: "failing", ChecksFailing: []string{"license/fossa"}}
	row.Deferral = &StageTrackerDeferral{Actor: "scanner", Head: fixingTestHead, Incident: 42, IncidentURL: "https://example.test/42"}
	// A second row the board leaves waiting on EXTERNAL CI (the stale rule's
	// finisher): also not the hive's to repair by pushing this branch.
	external := fixingBoardRow(211, "zoe", authorKindClanker)
	external.CIActivity = &StageTrackerActivity{Head: fixingTestHead, State: "failing", ChecksFailing: []string{"e2e-upstream"}}
	external.Finisher = finisherElsewhere
	external.FinisherReason = hivePRFixExternalCIReason
	installFixingBoard(t, s, row, external)

	resp := laneGet(t, s, "alice")
	if _, offered := laneItemsByNumber(resp)[203]; offered {
		t.Fatalf("a shared-CI infrastructure failure must not be offered: %+v", resp.Items)
	}
	w, ok := laneWithheldByNumber(resp)[203]
	if !ok || w.Reason != fixingWithheldSharedCI {
		t.Fatalf("withheld = %+v, want reason %q", resp.Withheld, fixingWithheldSharedCI)
	}
	if w, ok := laneWithheldByNumber(resp)[211]; !ok || w.Reason != fixingWithheldInfraGate {
		t.Fatalf("external-CI withheld = %+v, want reason %q", resp.Withheld, fixingWithheldInfraGate)
	}
	if resp.OfferableTotal != 0 {
		t.Errorf("offerable_total = %d, want 0: an infrastructure failure is not actionable work", resp.OfferableTotal)
	}
	if rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 203}); rec.Code != http.StatusConflict {
		t.Fatalf("claim of a withheld PR = %d %s, want 409", rec.Code, rec.Body.String())
	}
	// The board agrees: the row's own deferral is what the lane read, and the
	// board renders it as deferred, not unassigned.
	got := row
	got.Deferral = row.Deferral
	stageTrackerApplyRemediationWithLane(&got, review.DispatchState{}, nil, "scanner", nil, time.Now())
	if got.CodeActivity == nil || got.CodeActivity.State != codeStateDeferred {
		t.Fatalf("board state = %+v, want %q", got.CodeActivity, codeStateDeferred)
	}
}

// TestFixingLaneWithholdsUnpushableFork pins the writability rule: a fork
// branch the hive cannot push is never offered, while a fork whose author
// allowed maintainer edits is (the App token pushes it through the same branch
// push surface).
func TestFixingLaneWithholdsUnpushableFork(t *testing.T) {
	s := fixingLaneTestServer(t)
	locked := fixingBoardRow(204, "zoe", authorKindClanker)
	locked.FromFork = true
	locked.MaintainerCanModify = false
	locked.ReviewActivity = &StageTrackerActivity{Head: fixingTestHead, State: "changes_requested", Caption: "needs a guard"}
	editable := fixingBoardRow(205, "zoe", authorKindClanker)
	editable.FromFork = true
	editable.MaintainerCanModify = true
	editable.ReviewActivity = &StageTrackerActivity{Head: fixingTestHead, State: "changes_requested", Caption: "needs a guard"}
	installFixingBoard(t, s, locked, editable)

	resp := laneGet(t, s, "alice")
	items := laneItemsByNumber(resp)
	if _, offered := items[204]; offered {
		t.Fatal("a fork branch without maintainer_can_modify must not be offered: the hive cannot push it")
	}
	if w, ok := laneWithheldByNumber(resp)[204]; !ok || w.Reason != fixingWithheldForkUnpushable {
		t.Fatalf("withheld = %+v, want reason %q", resp.Withheld, fixingWithheldForkUnpushable)
	}
	fork, ok := items[205]
	if !ok {
		t.Fatalf("a fork the maintainer allowed edits on must be offered; lane = %+v", resp.Items)
	}
	if !fork.BranchWritable || !fork.FromFork {
		t.Errorf("offered fork row = %+v, want from_fork=true branch_writable=true", fork)
	}
	if v := fixingLaneVerdictFor(locked); v.BranchWritable || v.Offer {
		t.Errorf("locked fork verdict = %+v, want not writable and not offered", v)
	}
}

// TestFixingLaneWithholdsEngagedHumanAuthor pins the author-engagement
// exclusion: a person who pushed the current head is working their own PR, so
// the lane does not offer it; the same PR with an idle human author is
// withheld too, because the hive does not push to PRs a person opened unless
// an operator adopts them (stage/074).
func TestFixingLaneWithholdsEngagedHumanAuthor(t *testing.T) {
	s := fixingLaneTestServer(t)
	engaged := fixingBoardRow(206, "pat", authorKindHuman)
	engaged.ReviewActivity = &StageTrackerActivity{Head: fixingTestHead, State: "changes_requested", Caption: "needs a guard"}
	engaged.Push = &StageTrackerPush{State: pushStatePushed, Login: "pat", Since: timePtr(time.Now().Add(-20 * time.Minute)), Sha: fixingTestHead}
	idle := fixingBoardRow(207, "pat", authorKindHuman)
	idle.ReviewActivity = &StageTrackerActivity{Head: fixingTestHead, State: "changes_requested", Caption: "needs a guard"}
	installFixingBoard(t, s, engaged, idle)

	resp := laneGet(t, s, "alice")
	items := laneItemsByNumber(resp)
	if _, offered := items[206]; offered {
		t.Fatal("a PR whose human author just pushed the current head must not be offered: the lane must not race them")
	}
	if w, ok := laneWithheldByNumber(resp)[206]; !ok || w.Reason != fixingWithheldAuthorEngaged {
		t.Fatalf("withheld = %+v, want reason %q", resp.Withheld, fixingWithheldAuthorEngaged)
	}
	if _, ok := items[207]; ok {
		t.Fatal("a human-authored PR the hive has not adopted must not be offered: the hive does not push to PRs it did not author")
	}
	if w, ok := laneWithheldByNumber(resp)[207]; !ok || w.Reason != fixingWithheldHumanAuthor {
		t.Fatalf("withheld = %+v, want reason %q", resp.Withheld, fixingWithheldHumanAuthor)
	}
	// The board agrees on WHY: the same push is pickup evidence, so the row
	// reads a fix pushed by the author, not "Unassigned".
	got := boardCodeActivity(engaged, nil, time.Now())
	if got.Remediation == nil || got.Remediation.Kind != remediationKindPush {
		t.Fatalf("board remediation = %+v, want the author's push", got.Remediation)
	}
}

// TestFixingLaneWithholdsTrailerOnlyClanker pins the identity binding of the
// fixing_human_author gate (hivecommons/hive#25807 security review): the
// tracker reads a PR as clanker-authored from the `-- hive:` trailer in its
// body, which anyone can paste, so a stranger's red PR wearing the trailer —
// or an author/clanker label stamped from that same inference — must still be
// withheld as human-authored. Only a login registered on this hive makes a
// clanker row the lane's to fix.
func TestFixingLaneWithholdsTrailerOnlyClanker(t *testing.T) {
	s := fixingLaneTestServer(t)
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: "zed", ContributorID: "c-zed", TrustTier: "trusted",
	})
	red := func(number int, author, source string) StageTrackerItem {
		row := fixingBoardRow(number, author, authorKindClanker)
		row.AuthorKindSource = source
		row.CIActivity = &StageTrackerActivity{Head: fixingTestHead, State: "failing", ChecksFailing: []string{"unit"}}
		return row
	}
	spoofed := red(290, "mallory", authorKindSrcInfer)
	labelled := red(291, "mallory", authorKindSrcLabel)
	bound := red(292, "zed", authorKindSrcInfer)
	installFixingBoard(t, s, spoofed, labelled, bound)

	resp := laneGet(t, s, "alice")
	items := laneItemsByNumber(resp)
	withheld := laneWithheldByNumber(resp)
	for _, n := range []int{290, 291} {
		if _, offered := items[n]; offered {
			t.Fatalf("#%d: a clanker kind no registered identity backs must not be offered: anyone can paste the attribution trailer", n)
		}
		if w, ok := withheld[n]; !ok || w.Reason != fixingWithheldHumanAuthor {
			t.Fatalf("#%d withheld = %+v, want reason %q", n, resp.Withheld, fixingWithheldHumanAuthor)
		}
	}
	if _, offered := items[292]; !offered {
		t.Fatalf("a clanker row whose author is registered on this hive must be offered; withheld = %+v", resp.Withheld)
	}
	// The claim re-reads the same verdict, so the spoofed row is refused there
	// too, not only hidden from the listing.
	if rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 290}); rec.Code != http.StatusConflict {
		t.Fatalf("claim of a trailer-only clanker row = %d %s, want 409 refused", rec.Code, rec.Body.String())
	}
}

// TestFixingLaneIdentityBound pins the downgrade table on its own: only an
// unbacked clanker kind changes, and it changes to human.
func TestFixingLaneIdentityBound(t *testing.T) {
	registered := func(login string) bool { return login == "zed" }
	cases := []struct {
		name, author, kind, source, want string
		isRegistered                     func(string) bool
	}{
		{"trailer-only clanker reads human", "mallory", authorKindClanker, authorKindSrcInfer, authorKindHuman, registered},
		{"label-only clanker reads human", "mallory", authorKindClanker, authorKindSrcLabel, authorKindHuman, registered},
		{"no registry reads human", "zed", authorKindClanker, authorKindSrcInfer, authorKindHuman, nil},
		{"registered login stays clanker", "zed", authorKindClanker, authorKindSrcInfer, authorKindClanker, registered},
		{"registry source stays clanker", "mallory", authorKindClanker, authorKindSrcRegistry, authorKindClanker, registered},
		{"human unchanged", "pat", authorKindHuman, authorKindSrcInfer, authorKindHuman, registered},
		{"hive unchanged", "hive-app[bot]", authorKindHive, authorKindSrcInfer, authorKindHive, registered},
		{"bot unchanged", "dependabot[bot]", "", "", "", registered},
	}
	for _, tc := range cases {
		it := StageTrackerItem{Author: tc.author, AuthorKind: tc.kind, AuthorKindSource: tc.source}
		if got := fixingLaneIdentityBound(it, tc.isRegistered).AuthorKind; got != tc.want {
			t.Errorf("%s: kind = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestFixingLaneDoesNotOfferWorkSomethingElseOwns pins the ownership rule: a
// hive fix kick or a relay's rework task owns the row and the lane stays off
// it, while the lane's OWN claim is never such evidence (a claimed row stays
// offered, marked with its holder, so the claim endpoint refuses a second
// worker by name).
func TestFixingLaneDoesNotOfferWorkSomethingElseOwns(t *testing.T) {
	s := fixingLaneTestServer(t)
	kicked := fixingBoardRow(208, "zoe", authorKindClanker)
	kicked.CIActivity = &StageTrackerActivity{Head: fixingTestHead, State: "failing", ChecksFailing: []string{"unit"}}
	kicked.Remediation = &StageTrackerRemediation{Actor: "scanner", Kind: remediationKindKick, Source: "fix-dispatch", Since: timePtr(time.Now().Add(-5 * time.Minute))}
	installFixingBoard(t, s, kicked)

	resp := laneGet(t, s, "alice")
	if _, offered := laneItemsByNumber(resp)[208]; offered {
		t.Fatal("a PR a hive fix kick already owns must not be offered")
	}
	if w, ok := laneWithheldByNumber(resp)[208]; !ok || w.Reason != fixingWithheldTaken {
		t.Fatalf("withheld = %+v, want reason %q", resp.Withheld, fixingWithheldTaken)
	}

	// The lane's own claim is not ownership evidence: the row is still
	// offered, marked with its holder.
	row := fixingBoardRow(209, "zoe", authorKindClanker)
	row.CIActivity = &StageTrackerActivity{Head: fixingTestHead, State: "failing", ChecksFailing: []string{"unit"}}
	installFixingBoard(t, s, row)
	if rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 209}); !strings.Contains(rec.Body.String(), `"claimed"`) {
		t.Fatalf("claim = %d %s, want claimed", rec.Code, rec.Body.String())
	}
	held := row
	held.Remediation = s.stageTrackerLaneClaim(row.Repo, row.Number)
	if v := fixingLaneVerdictFor(held); !v.Offer {
		t.Fatalf("verdict = %+v, want the row still offered while THIS lane holds it", v)
	}
}

// TestFixingLaneClaimReReadsTheBoard pins the claim gate: a claim is only
// honoured for a PR still offered at claim time, so a PR that left 070 between
// the list and the claim is refused instead of handed out.
func TestFixingLaneClaimReReadsTheBoard(t *testing.T) {
	s := fixingLaneTestServer(t)
	row := fixingBoardRow(210, "zoe", authorKindClanker)
	row.ReviewActivity = &StageTrackerActivity{Head: fixingTestHead, State: "changes_requested", Caption: "needs a guard"}
	installFixingBoard(t, s, row)
	if rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 210}); !strings.Contains(rec.Body.String(), `"claimed"`) {
		t.Fatalf("first claim = %d %s", rec.Code, rec.Body.String())
	}
	// The PR leaves 070 (merged, or a new head went green).
	gone := row
	gone.Stage = trackerNumberReviewPending
	gone.StageSlug = "050-review-pending"
	installFixingBoard(t, s, gone)
	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "bob",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 210})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "not_in_lane") {
		t.Fatalf("claim of a PR that left 070 = %d %s, want 409 not_in_lane", rec.Code, rec.Body.String())
	}
}

// TestFixingLaneInfrastructureClassification pins each branch of the
// infrastructure test on its own row, so a mutation that flips one of them
// fails a test: a shared-CI wait named by the staleness finisher, an external-CI
// deferral named the same way, and a standalone shared-CI incident deferral
// (no finisher at all).
func TestFixingLaneInfrastructureClassification(t *testing.T) {
	finder := fixingBoardRow(220, "zoe", authorKindClanker)
	finder.Finisher = finisherElsewhere
	finder.FinisherReason = sharedCIIncidentWaitPrefix + "42"
	external := fixingBoardRow(221, "zoe", authorKindClanker)
	external.Finisher = finisherElsewhere
	external.FinisherReason = hivePRFixExternalCIReason
	incident := fixingBoardRow(222, "zoe", authorKindClanker)
	incident.Deferral = &StageTrackerDeferral{Actor: "scanner", Head: fixingTestHead, Incident: 9}

	cases := []struct {
		name string
		row  StageTrackerItem
		want string
	}{
		{"shared-CI finisher", finder, fixingWithheldSharedCI},
		{"external-CI finisher", external, fixingWithheldInfraGate},
		{"shared-CI incident deferral", incident, fixingWithheldSharedCI},
	}
	for _, tc := range cases {
		if code, _, _ := stageTrackerFixingInfrastructure(tc.row, strings.ToLower(tc.row.FinisherReason)); code != tc.want {
			t.Errorf("%s: infrastructure code = %q, want %q", tc.name, code, tc.want)
		}
		if v := fixingLaneVerdictFor(tc.row); v.Offer || v.Withheld != tc.want {
			t.Errorf("%s: verdict = %+v, want withheld %q and not offered", tc.name, v, tc.want)
		}
	}
}

// TestFixingLaneWithholdsUnparsedParkedReason pins the "board and lane agree on
// every row" gap: a 070 row parked on a token the lane does not parse (a bare
// human changes-requested, a required-check-never-reported) has no red the lane
// can offer, and used to appear in NEITHER items nor withheld. It is now
// reported withheld as waiting on a person, and cannot be claimed.
func TestFixingLaneWithholdsUnparsedParkedReason(t *testing.T) {
	s := fixingLaneTestServer(t)
	row := fixingBoardRow(230, "zoe", authorKindClanker)
	row.Reason = "human-changes-requested"
	installFixingBoard(t, s, row)

	resp := laneGet(t, s, "alice")
	if _, offered := laneItemsByNumber(resp)[230]; offered {
		t.Fatal("a row parked on a human signal must not be offered to a fixer")
	}
	if w, ok := laneWithheldByNumber(resp)[230]; !ok || w.Reason != fixingWithheldNoFixableSignal {
		t.Fatalf("withheld = %+v, want reason %q: the row must be reported, not dropped", resp.Withheld, fixingWithheldNoFixableSignal)
	}
	if rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 230}); rec.Code != http.StatusConflict {
		t.Fatalf("claim of an unparsed parked row = %d %s, want 409", rec.Code, rec.Body.String())
	}
}

// TestFixingLaneWithholdsEmptyParkedReason pins the empty-reason edge of the
// same agreement: a 070 row whose Reason is empty and whose head carries no
// CI or review verdict used to be dropped at the !InLane guard with no
// withheld code, so it appeared in NEITHER items nor withheld while the board
// drew it at Fixing. It is now reported withheld like every other parked row.
func TestFixingLaneWithholdsEmptyParkedReason(t *testing.T) {
	s := fixingLaneTestServer(t)
	row := fixingBoardRow(233, "zoe", authorKindClanker)
	installFixingBoard(t, s, row)

	resp := laneGet(t, s, "alice")
	if _, offered := laneItemsByNumber(resp)[233]; offered {
		t.Fatal("a row with no red on its head must not be offered to a fixer")
	}
	w, ok := laneWithheldByNumber(resp)[233]
	if !ok || w.Reason != fixingWithheldNoFixableSignal {
		t.Fatalf("withheld = %+v, want reason %q: the row must be reported, not dropped", resp.Withheld, fixingWithheldNoFixableSignal)
	}
	if !strings.Contains(w.Detail, "no reason recorded") {
		t.Errorf("withheld detail = %q, want it to name the empty reason", w.Detail)
	}
	if rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 233}); rec.Code != http.StatusConflict {
		t.Fatalf("claim of an empty-reason parked row = %d %s, want 409", rec.Code, rec.Body.String())
	}
}

// TestFixingLaneBoundsInfrastructureDetail pins the same hardening on the
// infrastructure withhold details: the parked reason's suffix names checks a
// contributor's PR can influence (base-branch-red, fork-guard,
// required-check-pending), so the detail an operator reads is capped and
// stripped like every other lane text, not embedded raw.
func TestFixingLaneBoundsInfrastructureDetail(t *testing.T) {
	fill := strings.Repeat("q", fixingTextMaxFailingReason+200)
	cases := []struct {
		name   string
		reason string
		want   string
	}{
		{"base-branch-red", "base-branch-red:ci-a,ci-b," + fill + "\x00\x07", fixingWithheldBaseRed},
		{"fork-guard", "fork-guard:guard-check," + fill + "\x00\x07", fixingWithheldInfraGate},
		{"required-check-pending", "required-check-pending:" + fill + "\x00\x07", fixingWithheldCINotReady},
	}
	for _, tc := range cases {
		row := fixingBoardRow(234, "zoe", authorKindClanker)
		row.Reason = tc.reason
		v := fixingLaneVerdictFor(row)
		if v.Offer {
			t.Fatalf("%s: verdict offered: %+v", tc.name, v)
		}
		if v.Withheld != tc.want {
			t.Fatalf("%s: withheld = %q, want %q", tc.name, v.Withheld, tc.want)
		}
		if strings.ContainsAny(v.WithheldDetail, "\x00\x07") {
			t.Errorf("%s: withheld detail %q still carries control characters", tc.name, v.WithheldDetail)
		}
		if got := len([]rune(v.WithheldDetail)); got > fixingTextMaxFailingReason+120 {
			t.Errorf("%s: withheld detail is %d runes, want it bounded near the failing-reason cap", tc.name, got)
		}
	}
}

// TestFixingLaneBoundsContributorInfluencedText pins the injection guard: a
// check name is defined by the PR's own workflow and a reviewer summary is
// reviewer text, so both are contributor-influenceable. The lane caps their
// length and strips control characters before a worker reads them.
func TestFixingLaneBoundsContributorInfluencedText(t *testing.T) {
	long := strings.Repeat("x", fixingTextMaxCheckName+50) + "\x00\x07\nDROP TABLE"
	row := fixingBoardRow(231, "zoe", authorKindClanker)
	row.CIActivity = &StageTrackerActivity{Head: fixingTestHead, State: "failing", ChecksFailing: []string{long}}

	v := fixingLaneVerdictFor(row)
	if !v.Offer {
		t.Fatalf("a red-check PR must be offered: %+v", v)
	}
	if len(v.Checks) != 1 {
		t.Fatalf("checks = %v, want the one failing check", v.Checks)
	}
	check := v.Checks[0]
	if strings.ContainsAny(check, "\x00\x07\n") {
		t.Errorf("check name %q still carries control characters", check)
	}
	if len([]rune(check)) > fixingTextMaxCheckName+1 {
		t.Errorf("check name is %d runes, want at most %d plus the ellipsis", len([]rune(check)), fixingTextMaxCheckName)
	}
	if len([]rune(v.FailingReason)) > fixingTextMaxFailingReason+1 {
		t.Errorf("failing_reason is %d runes, want it bounded", len([]rune(v.FailingReason)))
	}

	// The reviewer's own words, the same way.
	rev := fixingBoardRow(232, "zoe", authorKindClanker)
	rev.ReviewActivity = &StageTrackerActivity{
		Head: fixingTestHead, State: "changes_requested",
		Caption: strings.Repeat("y", fixingTextMaxReviewSummary+100) + "\x1b[31mred",
	}
	if got := fixingLaneVerdictFor(rev).ReviewSummary; len([]rune(got)) > fixingTextMaxReviewSummary+1 || strings.ContainsRune(got, 0x1b) {
		t.Errorf("review summary = %q, want it bounded and stripped", got)
	}
}

// TestLiveFixClaimIgnoresReviewLaneClaims pins the caption fix: a
// reviewer-lane claim is a review in progress, not remediation, so it must not
// draw a PR as Remediating. A non-review claim on the same item still does.
func TestLiveFixClaimIgnoresReviewLaneClaims(t *testing.T) {
	s := fixingLaneTestServer(t)
	claims := s.clankerLaneClaims()
	if _, status, _ := claims.Claim(clankerReviewRole, "myorg/repo1", 240, string(clankerLaneReviewQueue), "carol"); status != "claimed" {
		t.Fatalf("seed review claim = %q", status)
	}
	if claim, held := claims.LiveFixClaim("myorg/repo1", 240); held {
		t.Fatalf("a review-lane claim must not read as remediation evidence: %+v", claim)
	}
	if _, status, _ := claims.Claim("scanner", "myorg/repo1", 240, clankerLaneSourceFixCI, "alice"); status != "claimed" {
		t.Fatalf("seed fix claim = %q", status)
	}
	if claim, held := claims.LiveFixClaim("myorg/repo1", 240); !held || claim.Holder != "alice" {
		t.Fatalf("a fix-lane claim must read as remediation: %+v held=%v", claim, held)
	}
}

// TestFixingLaneWithholdsStandingNoWorkRecord pins the re-offer loop the
// correctness review named (2026-12-23): every other surface that hands a PR to
// a fixer withholds a head a fixer reported nothing to push on
// (hivecommons/hive#25979) — the fix queue, the author-owned lane, the board's
// own caption — so the board-derived 070 rows must honour the same record, on
// the listing and the claim-time re-read alike, or the lane re-offers the row
// every cycle and the lane and the board disagree on a row the board captions
// "withheld from fixers".
func TestFixingLaneWithholdsStandingNoWorkRecord(t *testing.T) {
	s := fixingLaneTestServer(t)
	row := fixingBoardRow(242, "zoe", authorKindClanker)
	row.ReviewActivity = &StageTrackerActivity{
		Head: fixingTestHead, State: "changes_requested",
		Caption: "1 finding: a stale doc claim",
	}
	installFixingBoard(t, s, row)
	if _, ok := laneItemsByNumber(laneGet(t, s, "alice"))[242]; !ok {
		t.Fatal("baseline: the changes_requested row must be offered before any outcome is recorded")
	}

	// A fixer judged this head nothing-to-push and released it. The record
	// stands until the head moves or a new signal arrives.
	if !s.clankerLaneClaims().recordNoWork("myorg/repo1", 242, clankerLaneNoWork{HeadSHA: fixingTestHead, Outcome: clankerLaneOutcomeNoWorkNeeded}) {
		t.Fatal("recording the outcome must succeed")
	}
	resp := laneGet(t, s, "alice")
	if _, offered := laneItemsByNumber(resp)[242]; offered {
		t.Fatal("#242 offered despite a standing nothing-to-push record at its head: the lane must not re-offer it (#25979)")
	}
	if w, ok := laneWithheldByNumber(resp)[242]; !ok || w.Reason != withheldReasonPRNoWorkNeeded {
		t.Fatalf("withheld row = %+v, want reason %q", resp.Withheld, withheldReasonPRNoWorkNeeded)
	}

	// The claim-time re-read refuses it with the record's own reason, so a
	// worker that raced the record cannot pick the row up anyway.
	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 242})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "not_in_lane") ||
		!strings.Contains(rec.Body.String(), withheldReasonPRNoWorkNeeded) {
		t.Fatalf("claim = %d %s, want 409 not_in_lane naming %q", rec.Code, rec.Body.String(), withheldReasonPRNoWorkNeeded)
	}

	// A new head lifts the record — the pull request changed, so the earlier
	// finding says nothing about it — and the row is offered again.
	moved := fixingBoardRow(242, "zoe", authorKindClanker)
	moved.Head = "fedcba0987654"
	moved.ReviewActivity = &StageTrackerActivity{
		Head: moved.Head, State: "changes_requested",
		Caption: "1 finding: a stale doc claim",
	}
	installFixingBoard(t, s, moved)
	if _, ok := laneItemsByNumber(laneGet(t, s, "alice"))[242]; !ok {
		t.Fatal("a moved head must be offered again: the record no longer stands for it")
	}
}

// TestFixingLaneMarksPriorityLabelledRows pins the priority half of the
// correctness review: arrangeLanePriority reads the item's internal
// priorityLabels, which the board-derived constructions never set, so a
// priority-labelled 070 row was never marked priority: true nor lifted into
// the priority band while the fix queue's rows and the board's own were. The
// lane answer must match the documented one (api-reference: "every row that is
// a priority item carries priority: true").
func TestFixingLaneMarksPriorityLabelledRows(t *testing.T) {
	s := fixingLaneTestServer(t)
	plain := fixingBoardRow(244, "zoe", authorKindClanker)
	plain.ReviewActivity = &StageTrackerActivity{
		Head: fixingTestHead, State: "changes_requested",
		Caption: "needs a guard",
	}
	labelled := fixingBoardRow(245, "zoe", authorKindClanker)
	labelled.ReviewActivity = plain.ReviewActivity
	labelled.Labels = []string{"priority/important-soon"}
	installFixingBoard(t, s, plain, labelled)

	resp := laneGet(t, s, "alice")
	it, ok := laneItemsByNumber(resp)[245]
	if !ok {
		t.Fatalf("the labelled row must be offered; lane = %+v", resp.Items)
	}
	if !it.Priority || !slices.Equal(it.PriorityReasons, []string{github.PriorityReasonHighPriority}) {
		t.Fatalf("labelled row = priority:%v reasons:%v, want priority:true [%s]", it.Priority, it.PriorityReasons, github.PriorityReasonHighPriority)
	}
	if other := laneItemsByNumber(resp)[244]; other.Priority {
		t.Fatalf("the unlabelled row must stay ordinary: %+v", other)
	}
	// The priority band leads: the labelled row is offered before the plain
	// one whatever their number order (245 > 244).
	if i, j := indexOfNumber(laneOrder(resp), 245), indexOfNumber(laneOrder(resp), 244); i > j {
		t.Fatalf("priority-labelled #245 offered after plain #244: order %v", laneOrder(resp))
	}
}
