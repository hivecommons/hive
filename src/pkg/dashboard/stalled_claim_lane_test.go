package dashboard

import (
	"context"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// The stalled-claim takeover suite (hivecommons/hive). Measured live on the
// hivecommons/hive hub (2026-12-21): issues sat at stage/020-claimed with no
// live claim behind them while the scanner lane offered nothing, because a
// claimed row is not in the board's actionable band. The scanner is the fleet's
// workhorse for a 20+ merges/hr target: a lapsed claim must come back to it,
// through the claim registry's own TTL and liveness, never a second clock.

// claimedBoardRow is one board row at a claimed stage.
func claimedBoardRow(number, stage int, author, authorKind string) StageTrackerItem {
	row := fixingBoardRow(number, author, authorKind)
	row.Kind = "issue"
	row.Stage = stage
	switch stage {
	case trackerNumberClaimed:
		row.StageSlug = "020-claimed"
	case trackerNumberPRInProgress:
		row.StageSlug = "030-pr-in-progress"
	}
	row.Head = ""
	row.ReviewActivity = nil
	row.CIActivity = nil
	return row
}

func TestStaleClaimClosePermission(t *testing.T) {
	s := fixingLaneTestServer(t)
	hub := NewContributeWSHub(s.logger, s)
	t.Cleanup(hub.Close)
	s.contributeHub = hub
	row := claimedBoardRow(395, trackerNumberClaimed, "dana", authorKindClanker)
	row.Labels = []string{github.VerifyCloseLabel}
	installFixingBoard(t, s, row)
	key := closeCapabilityKey(row.Repo, "alice")
	setPermission := func(allowed bool) {
		hub.closeCapabilitiesMu.Lock()
		defer hub.closeCapabilitiesMu.Unlock()
		hub.closeCapabilities = map[string]closeCapabilityObservation{
			key: {verified: time.Now(), allowed: allowed},
		}
	}
	claim := map[string]any{"role": "scanner", "repo": row.Repo, "number": row.Number}

	setPermission(false)
	refused := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice", claim)
	if refused.Code != http.StatusConflict {
		t.Fatalf("close-only claim without permission = %d %s, want conflict", refused.Code, refused.Body.String())
	}
	if _, live := s.clankerLaneClaims().liveClaim("scanner", row.Repo, row.Number); live {
		t.Fatal("refused claim was written to the ledger")
	}

	setPermission(true)
	allowed := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice", claim)
	if !strings.Contains(allowed.Body.String(), `"claimed"`) {
		t.Fatalf("close-only claim with permission = %d %s, want claimed", allowed.Code, allowed.Body.String())
	}
}

// laneOrder indexes a lane answer's offered rows by number and returns their
// order.
func laneOrder(resp clankerRoleWorkResponse) []int {
	out := make([]int, 0, len(resp.Items))
	for _, it := range resp.Items {
		out = append(out, it.Number)
	}
	return out
}

// indexOfNumber reports n's position in order, or -1.
func indexOfNumber(order []int, n int) int {
	for i, got := range order {
		if got == n {
			return i
		}
	}
	return -1
}

// TestStaleClaimLapsedIssueIsOfferedBack pins the takeover: a claimed-stage
// issue whose claim has lapsed — the registry holds nothing, or holds a claim
// whose TTL has passed, or names a holder with no relay on this hive — is
// offered to the scanner again and is claimable; a claim that is live (its
// holder is a registered relay) keeps the issue.
func TestStaleClaimLapsedIssueIsOfferedBack(t *testing.T) {
	s := fixingLaneTestServer(t)
	// A registered relay: its presence is Registered, so a live claim stands
	// even while the relay is momentarily offline.
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: "ken", ContributorID: "c-ken", TrustTier: "trusted",
	})
	past := timePtr(time.Now().Add(-time.Hour))
	future := timePtr(time.Now().Add(time.Hour))

	lapsedNothing := claimedBoardRow(301, trackerNumberClaimed, "dana", authorKindClanker)
	// No Claimant at all: every claim source the hive reads is empty.
	lapsedTTL := claimedBoardRow(302, trackerNumberClaimed, "dana", authorKindClanker)
	lapsedTTL.Claimant = &StageTrackerClaimant{Kind: claimantKindClanker, Login: "dana", ExpiresAt: past, Source: claimantSourceClaimLedger}
	// A holder with no relay here: no connection, no registered profile.
	noRelay := claimedBoardRow(304, trackerNumberClaimed, "dana", authorKindClanker)
	noRelay.Claimant = &StageTrackerClaimant{Kind: claimantKindClanker, Login: "ghost", ExpiresAt: future, Source: claimantSourceClaimLedger}
	// A live claim, holder registered: stays held.
	live := claimedBoardRow(303, trackerNumberClaimed, "dana", authorKindClanker)
	live.Claimant = &StageTrackerClaimant{Kind: claimantKindClanker, Login: "ken", ExpiresAt: future, Source: claimantSourceClaimLedger}
	installFixingBoard(t, s, lapsedNothing, lapsedTTL, noRelay, live)

	resp := laneGet(t, s, "alice")
	items := laneItemsByNumber(resp)
	for _, n := range []int{301, 302, 304} {
		it, ok := items[n]
		if !ok {
			t.Fatalf("a stalled claim's issue #%d must be offered back to the scanner; lane = %+v", n, resp.Items)
		}
		if it.Source != clankerLaneSourceStaleClaim || it.FailingReason == "" {
			t.Errorf("#%d = %+v, want source %q and the staleness reason", n, it, clankerLaneSourceStaleClaim)
		}
	}
	if _, offered := items[303]; offered {
		t.Fatal("a live claim (registered holder) must keep its issue: the scanner must not steal held work")
	}

	// The offered row is claimable through the same registry and semantics.
	claimRec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 301})
	if !strings.Contains(claimRec.Body.String(), `"claimed"`) {
		t.Fatalf("claim of a re-offered issue = %d %s, want claimed", claimRec.Code, claimRec.Body.String())
	}
	// The board agrees: the row it drew had no live holder (Claimant nil),
	// which is what the lane read; after the claim the lane shows the holder.
	if got := laneItemsByNumber(laneGet(t, s, "alice"))[301]; got.ClaimedBy != "alice" {
		t.Fatalf("the claimed row should read held by alice: %+v", got)
	}
}

// TestStaleClaimExclusionsHold pins the shapes that are not scanner work
// whatever their claim: a hold, a cover by an open PR (at 030 and at 020
// alike — the tracker links a covering PR to its issue whatever its stage),
// a row waiting on a person, and an advisory note.
func TestStaleClaimExclusionsHold(t *testing.T) {
	s := fixingLaneTestServer(t)
	held := claimedBoardRow(311, trackerNumberClaimed, "dana", authorKindClanker)
	held.Labels = []string{"hold"}
	held.Modifiers = []string{modHold}
	covered := claimedBoardRow(312, trackerNumberPRInProgress, "dana", authorKindClanker)
	covered.LinkedPR = 900
	// The 020 half of the cover rule (the 2026-12-22 review finding): a row
	// still at claimed whose issue an open PR already carries must not come
	// back through the takeover — the PR owns the work, and a second scanner
	// on the same issue would race it.
	coveredAtClaimed := claimedBoardRow(316, trackerNumberClaimed, "dana", authorKindClanker)
	coveredAtClaimed.LinkedPR = 901
	waiting := claimedBoardRow(313, trackerNumberClaimed, "dana", authorKindClanker)
	waiting.NeedsHuman = true
	advisory := claimedBoardRow(314, trackerNumberClaimed, "dana", authorKindClanker)
	advisory.Advisory = &StageTrackerAdvisory{}
	// A 030 row with no PR at all IS offered: the in-progress flag is stale,
	// not the work.
	orphan := claimedBoardRow(315, trackerNumberPRInProgress, "dana", authorKindClanker)
	installFixingBoard(t, s, held, covered, coveredAtClaimed, waiting, advisory, orphan)

	items := laneItemsByNumber(laneGet(t, s, "alice"))
	for _, n := range []int{311, 312, 313, 314, 316} {
		if _, offered := items[n]; offered {
			t.Errorf("#%d must not be offered: it is a hold, a PR cover (at 020 or 030), a person's wait or an advisory note", n)
		}
	}
	it, ok := items[315]
	if !ok {
		t.Fatalf("a 030 row with no open PR is stalled work and must be offered; lane = %+v", items)
	}
	if it.FailingReason == "" {
		t.Errorf("#315 should say why it is back on the lane: %+v", it)
	}
}

// TestLaneOrdersExternalFirstThenAge pins the ordering contract: an external
// contributor's row outranks our own relay's row whatever the age, and inside
// one author class the older row leads. The rank is the repository's own
// actionable-issue classification, read from the board frame's author_kind.
func TestLaneOrdersExternalFirstThenAge(t *testing.T) {
	s := fixingLaneTestServer(t)
	// Our own relay's row carries the LOWEST number, so the number tie-break
	// alone would put it first: only the author class can move it back.
	oldInternal := claimedBoardRow(320, trackerNumberClaimed, "relayone", authorKindClanker)
	oldInternal.CreatedAt = timePtr(time.Now().Add(-30 * time.Hour))
	oldInternal.StageSince = oldInternal.CreatedAt
	newExternal := claimedBoardRow(321, trackerNumberClaimed, "pat", authorKindHuman)
	newExternal.CreatedAt = timePtr(time.Now().Add(-1 * time.Hour))
	newExternal.StageSince = newExternal.CreatedAt
	olderExternal := claimedBoardRow(322, trackerNumberClaimed, "lee", authorKindHuman)
	olderExternal.CreatedAt = timePtr(time.Now().Add(-20 * time.Hour))
	olderExternal.StageSince = olderExternal.CreatedAt
	installFixingBoard(t, s, oldInternal, newExternal, olderExternal)

	order := laneOrder(laneGet(t, s, "alice"))
	i320, i321, i322 := indexOfNumber(order, 320), indexOfNumber(order, 321), indexOfNumber(order, 322)
	if i320 < 0 || i321 < 0 || i322 < 0 {
		t.Fatalf("all three stale claims must be offered, got order %v", order)
	}
	if i321 > i320 {
		t.Fatalf("external #321 (1h) was offered after our own relay's #320 (30h): order %v: a relay-authored row must never lead an external contributor's", order)
	}
	if i322 > i321 {
		t.Fatalf("older external #322 (20h) was offered after newer external #321 (1h): order %v", order)
	}
}

// TestLaneOrdersPriorityLabelFirst pins the label half of the order: inside
// one author class and equal age, the priority-labelled row leads the
// unlabelled one, for our own relay's work as well as a person's.
func TestLaneOrdersPriorityLabelFirst(t *testing.T) {
	s := fixingLaneTestServer(t)
	age := timePtr(time.Now().Add(-6 * time.Hour))
	// The labelled row carries the HIGHER number, so only the label can put
	// it ahead of the plain row of equal age.
	labelled := claimedBoardRow(332, trackerNumberClaimed, "relayone", authorKindClanker)
	labelled.Labels = []string{"priority/important-soon"}
	labelled.CreatedAt, labelled.StageSince = age, age
	plain := claimedBoardRow(331, trackerNumberClaimed, "relayone", authorKindClanker)
	plain.CreatedAt, plain.StageSince = age, age
	installFixingBoard(t, s, plain, labelled)

	order := laneOrder(laneGet(t, s, "alice"))
	i331, i332 := indexOfNumber(order, 331), indexOfNumber(order, 332)
	if i331 < 0 || i332 < 0 {
		t.Fatalf("both rows must be offered, got %v", order)
	}
	if i331 < i332 {
		t.Fatalf("priority-labelled #332 was offered after unlabelled #331 of equal age: order %v", order)
	}
	// Both rank in the same author class: the label is what decided.
	labelledRank, plainRank := trackerUnclaimedRank(labelled, 360), trackerUnclaimedRank(plain, 360)
	if !labelledRank.PriorityLabel || labelledRank.PriorityTier != plainRank.PriorityTier {
		t.Fatalf("ranks = %+v / %+v, want the same tier and a priority label on the labelled row", labelledRank, plainRank)
	}
}

// TestStaleClaimMarksPriorityLabelledRows pins the marking half of the
// correctness review's priority finding (2026-12-23): the lane's own sort
// already reads the label through trackerUnclaimedRank, but arrangeLanePriority
// reads the item's internal priorityLabels, which the board-derived
// construction never set — so the row led on the lane while carrying
// priority: false, disagreeing with the api-reference's "every row that is a
// priority item carries priority: true" and with the board's own stamp.
func TestStaleClaimMarksPriorityLabelledRows(t *testing.T) {
	s := fixingLaneTestServer(t)
	plain := claimedBoardRow(335, trackerNumberClaimed, "dana", authorKindClanker)
	labelled := claimedBoardRow(336, trackerNumberClaimed, "dana", authorKindClanker)
	labelled.Labels = []string{"priority/important-soon"}
	installFixingBoard(t, s, plain, labelled)

	resp := laneGet(t, s, "alice")
	it, ok := laneItemsByNumber(resp)[336]
	if !ok {
		t.Fatalf("the labelled lapsed claim must be offered; lane = %+v", resp.Items)
	}
	if !it.Priority || !slices.Equal(it.PriorityReasons, []string{github.PriorityReasonHighPriority}) {
		t.Fatalf("labelled row = priority:%v reasons:%v, want priority:true [%s]", it.Priority, it.PriorityReasons, github.PriorityReasonHighPriority)
	}
	if other := laneItemsByNumber(resp)[335]; other.Priority || other.PriorityReasons != nil {
		t.Fatalf("the unlabelled row must stay ordinary: %+v", other)
	}
}

// TestStaleClaimLaneAppliesAdmissionLadder pins the ladder gap the security
// review found: a claimed-stage row sits OUTSIDE the board's actionable band,
// so the ONE admission ladder never classified it, and the lane used to offer
// it on staleness alone. An umbrella, an owner-only issue and a tracker are not
// scanner work because nobody holds them: they are reported withheld and cannot
// be claimed.
func TestStaleClaimLaneAppliesAdmissionLadder(t *testing.T) {
	s := fixingLaneTestServer(t)
	umbrella := claimedBoardRow(350, trackerNumberClaimed, "dana", authorKindClanker)
	umbrella.Umbrella = "label:epic"
	ownerOnly := claimedBoardRow(351, trackerNumberClaimed, "dana", authorKindClanker)
	ownerOnly.OwnerOnly = "label:owner-only"
	tracker := claimedBoardRow(352, trackerNumberClaimed, "dana", authorKindClanker)
	tracker.IsTracker = true

	installFixingBoard(t, s, umbrella, ownerOnly, tracker)

	resp := laneGet(t, s, "alice")
	items := laneItemsByNumber(resp)
	withheld := laneWithheldByNumber(resp)
	want := map[int]string{
		350: withheldReasonUmbrella,
		351: withheldReasonHumanOnly,
		352: withheldReasonTracker,
	}
	for n, reason := range want {
		if _, offered := items[n]; offered {
			t.Errorf("#%d must not be offered: it is not contributor work whatever its claim", n)
		}
		if w, ok := withheld[n]; !ok || w.Reason != reason {
			t.Errorf("#%d withheld = %+v, want reason %q", n, w, reason)
		}
		rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
			map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": n})
		if rec.Code != http.StatusConflict {
			t.Errorf("claim of withheld #%d = %d %s, want 409", n, rec.Code, rec.Body.String())
		}
	}
}

// TestStaleClaimClaimReReadsFreshLedger pins the lease-renewal window: the
// board payload the claim path re-reads is memoised, so a holder who renewed
// their ledger lease after it was built would still look lapsed. The worker
// ledger is read FRESH on the claim path, so a live claim refuses the claim
// whatever the cached row says.
func TestStaleClaimClaimReReadsFreshLedger(t *testing.T) {
	s := fixingLaneTestServer(t)
	row := claimedBoardRow(360, trackerNumberClaimed, "dana", authorKindClanker)
	// The cached board row carries no claimant: it was built before the
	// original holder renewed.
	installFixingBoard(t, s, row)

	// The live registry now holds a fresh claim for someone else.
	l, err := claims.New(filepath.Join(t.TempDir(), "claims.json"), claims.DefaultPolicy(), claims.Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	s.deps.IssueClaims = l
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 360, Holder: "dana", Kind: claims.KindAgent}); err != nil {
		t.Fatalf("seed ledger claim: %v", err)
	}

	if s.stageTrackerLedgerClaim("myorg/repo1", 360) == nil {
		t.Fatal("the test must be able to read the live ledger claim")
	}
	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 360})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "not_in_lane") {
		t.Fatalf("claim while the ledger holds a live claim = %d %s, want 409 not_in_lane", rec.Code, rec.Body.String())
	}
}

// TestTrackerPriorityLabelUsesEffectiveMapping pins the ordering-key fix: the
// "priority-labelled row leads" key must read the SAME label set the tier
// beside it reads (github.EffectivePriorityLabels, honouring
// governor.labels.priority), not the env-only default set. With a custom
// mapping installed, a row wearing the custom label ranks in tier 0 and carries
// the label key, so the comparator cannot silently disagree with itself.
func TestTrackerPriorityLabelUsesEffectiveMapping(t *testing.T) {
	github.SetLabelPriorityMapping([]config.LabelPriorityConfig{
		{Label: "priority/custom-now", Priority: github.PriorityHigh},
	})
	t.Cleanup(func() { github.SetLabelPriorityMapping(nil) })

	row := claimedBoardRow(370, trackerNumberClaimed, "relayone", authorKindClanker)
	row.Labels = []string{"priority/custom-now"}
	if !github.IssueHasPriorityLabel(row.Labels) {
		t.Fatal("a label in the installed governor.labels.priority mapping must carry the priority key")
	}
	rank := trackerUnclaimedRank(row, 60)
	if !rank.PriorityLabel {
		t.Fatalf("rank = %+v, want the priority label key: the same label set the tier reads must set it", rank)
	}
	// The tier and the key agree in the sense that matters: both read the
	// installed mapping, so a labelled row leads an unlabelled one of equal
	// age in the same author class.
	plain := claimedBoardRow(371, trackerNumberClaimed, "relayone", authorKindClanker)
	if !unclaimedLess(rank, trackerUnclaimedRank(plain, 60)) {
		t.Fatalf("labelled rank %+v did not lead the unlabelled rank %+v", rank, trackerUnclaimedRank(plain, 60))
	}
	// The env-only default set must not be the source: "priority/important-soon"
	// is a default label, and it is NOT in the installed mapping.
	if github.IssueHasPriorityLabel([]string{"priority/important-soon"}) {
		t.Fatal("the installed mapping must replace the default set, not add to it")
	}
}

// TestStaleClaimPresenceUsesTheHubRead pins the liveness source: the lane asks
// the same hub presence the adoption engine reads, so a relay that is merely
// offline but registered keeps its claim.
func TestStaleClaimPresenceUsesTheHubRead(t *testing.T) {
	s := fixingLaneTestServer(t)
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: "ken", ContributorID: "c-ken", TrustTier: "trusted",
	})
	future := timePtr(time.Now().Add(time.Hour))
	registered := claimedBoardRow(341, trackerNumberClaimed, "dana", authorKindClanker)
	registered.Claimant = &StageTrackerClaimant{Kind: claimantKindClanker, Login: "ken", ExpiresAt: future, Source: claimantSourceClaimLedger}
	stranger := claimedBoardRow(342, trackerNumberClaimed, "dana", authorKindClanker)
	stranger.Claimant = &StageTrackerClaimant{Kind: claimantKindClanker, Login: "nobody-here", ExpiresAt: future, Source: claimantSourceClaimLedger}

	presence := s.stageTrackerPresence()
	if presence == nil {
		t.Fatal("the test server must expose the hub's presence lookup")
	}
	now := time.Now()
	if offer, why := staleClaimTakeover(registered, presence, now); offer {
		t.Fatalf("a registered relay's live claim must stand: %s", why)
	}
	if offer, why := staleClaimTakeover(stranger, presence, now); !offer || !strings.Contains(why, "no live relay") {
		t.Fatalf("a claim held by a login with no relay must be taken back: offer=%v why=%q", offer, why)
	}
	// The presence shape is the adopt engine's, read through the hub.
	if p, ok := presence("ken"); !ok || !p.Registered || p.Online {
		t.Fatalf("presence(ken) = %+v/%v, want registered and offline", p, ok)
	}
}

// TestStaleClaimLaneHonorsOperatorQueueHold pins the security review's gate-0
// finding: the operator's #queue-hold (hub.contribute_queue_hold) is a
// person's park the tracker's hold pill never sees, so a claimed-stage row
// whose claim lapsed must not come back through the takeover. It is reported
// withheld under the issue lane's operator_hold code and refused at claim
// time — the gate runs on the listing path and, through the claim-time
// re-read, on the claim path too.
func TestStaleClaimLaneHonorsOperatorQueueHold(t *testing.T) {
	s := fixingLaneTestServer(t)
	row := claimedBoardRow(380, trackerNumberClaimed, "dana", authorKindClanker)
	installFixingBoard(t, s, row)
	s.deps.Config.Hub.ContributeQueueHold = []string{"myorg/repo1#380"}
	s.deps.Config.Hub.ContributeQueueHoldReasons = map[string]string{"myorg/repo1#380": "waiting on the migration"}

	resp := laneGet(t, s, "alice")
	if _, offered := laneItemsByNumber(resp)[380]; offered {
		t.Fatal("an issue the operator parked with #queue-hold must not be offered through the takeover")
	}
	w, ok := laneWithheldByNumber(resp)[380]
	if !ok || w.Reason != filterOperatorHold {
		t.Fatalf("withheld = %+v, want reason %q: the park must be reported, not silent", resp.Withheld, filterOperatorHold)
	}
	if !strings.Contains(w.Detail, "waiting on the migration") {
		t.Errorf("withheld detail = %q, want the operator's note named", w.Detail)
	}
	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 380})
	if rec.Code != http.StatusConflict {
		t.Fatalf("claim of an operator-held issue = %d %s, want 409", rec.Code, rec.Body.String())
	}
}

// TestStaleClaimAdmissionMirrorsTheLaddersPerIssueGates pins the hand-mirror
// coupling directly (the finding on the same function): the operator
// #queue-hold, the remembered live-gate refusal and the live issue hold are
// per-issue gates a claimed-stage row never met — it sits outside the
// actionable band, so the ladder never classified it — and each must withhold
// the row exactly as classifyIssue would, while a row no gate names stays
// offerable.
func TestStaleClaimAdmissionMirrorsTheLaddersPerIssueGates(t *testing.T) {
	s := fixingLaneTestServer(t)
	hub := s.laneAdmissionHub()
	now := time.Now()
	hub.markAssignBlocked("myorg/repo1#382", now, time.Hour, "issue is closed")
	ladder := &admissionLadder{
		hub:    hub,
		now:    now,
		held:   map[string]struct{}{"myorg/repo1#381": {}},
		active: map[string]string{"myorg/repo1#383": "relay task (alice)", "myorg/repo1#385": claims.HumanClaimReason("claimed in the ledger", "erin")},
	}
	cases := []struct {
		number int
		reason string
	}{
		{381, filterOperatorHold},
		{382, withheldReasonLiveGate},
		{383, withheldReasonInFlight},
		// A person's claim keeps its own reason here too (#25982).
		{385, withheldReasonHumanClaim},
	}
	for _, tc := range cases {
		it := claimedBoardRow(tc.number, trackerNumberClaimed, "dana", authorKindClanker)
		w, refused := staleClaimAdmission(ladder, hub, it, now)
		if !refused {
			t.Errorf("#%d must be withheld: the ladder refuses it on every other surface", tc.number)
			continue
		}
		if w.Reason != tc.reason {
			t.Errorf("#%d withheld reason = %q, want %q", tc.number, w.Reason, tc.reason)
		}
		if w.Detail == "" {
			t.Errorf("#%d withheld detail is empty: an operator reads why", tc.number)
		}
	}
	// A row no gate names is offered: the mirror withholds nothing the
	// ladder would not.
	it := claimedBoardRow(384, trackerNumberClaimed, "dana", authorKindClanker)
	if _, refused := staleClaimAdmission(ladder, hub, it, now); refused {
		t.Error("a row no ladder gate names must stay offerable")
	}
}

// TestStaleClaimLaneAppliesStepFiveAdmission pins the claim-path gap the
// review found on #25807: the ladder's step 5 (the contributor-neutral
// admission decision) and the contribute filters never met a claimed-stage
// row — it sits outside the actionable band, issueLaneClaimAdmission
// classifies only that band, and the takeover used to offer it on staleness
// alone. A merged covering pull request, issue churn, an owner-grace window
// and an operator's contribute filter each withhold the row with the
// ladder's own reason, on the listing and at claim time alike, while a row
// no gate names stays offered.
func TestStaleClaimLaneAppliesStepFiveAdmission(t *testing.T) {
	s := fixingLaneTestServer(t)
	merged := claimedBoardRow(385, trackerNumberClaimed, "dana", authorKindClanker)
	churned := claimedBoardRow(386, trackerNumberClaimed, "dana", authorKindClanker)
	grace := claimedBoardRow(387, trackerNumberClaimed, "dana", authorKindClanker)
	filtered := claimedBoardRow(388, trackerNumberClaimed, "dana", authorKindClanker)
	filtered.Title = "Rework the secret budget"
	plain := claimedBoardRow(389, trackerNumberClaimed, "dana", authorKindClanker)
	installFixingBoard(t, s, merged, churned, grace, filtered, plain)

	s.deps.IssueClaimed = func(repo string, number int) (github.IssueClaim, bool) {
		if number == 385 {
			return github.IssueClaim{
				Repo: "myorg/repo1", Issue: 385, PRRepo: "myorg/repo1", PRNumber: 95,
				PRURL: "https://example.test/pr/95", PRAuthor: "zoe", PRState: "merged",
				MergedPR: true, ObservedAt: time.Now(),
			}, true
		}
		return github.IssueClaim{}, false
	}
	s.deps.IssueChurn = func(repo string, number int) (github.IssueChurn, bool) {
		if number == 386 {
			return github.IssueChurn{Repo: repo, Issue: number,
				Merged: []github.IssuePRRecord{{}, {}}}, true
		}
		return github.IssueChurn{}, false
	}
	s.deps.ContributorHold = func(repo string, number int, createdAt time.Time) string {
		if number == 387 {
			return "owner grace: filed by an owner 2m ago"
		}
		return ""
	}
	s.deps.Config.Hub.ContributeDenyTitles = []string{"secret budget"}

	resp := laneGet(t, s, "alice")
	items := laneItemsByNumber(resp)
	withheld := laneWithheldByNumber(resp)
	want := map[int]string{
		385: contributorAdmissionReasonMergedPRClaim,
		386: contributorAdmissionReasonIssueChurn,
		387: contributorAdmissionReasonOwnerGrace,
		388: withheldReasonContributorFilter,
	}
	for n, reason := range want {
		if _, offered := items[n]; offered {
			t.Errorf("#%d must not be offered: the ladder's step 5 refuses it whatever its claim", n)
		}
		if w, ok := withheld[n]; !ok || w.Reason != reason {
			t.Errorf("#%d withheld = %+v, want reason %q", n, w, reason)
		}
		rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
			map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": n})
		if rec.Code != http.StatusConflict {
			t.Errorf("claim of withheld #%d = %d %s, want 409", n, rec.Code, rec.Body.String())
		}
	}
	if _, offered := items[389]; !offered {
		t.Fatalf("an ordinary lapsed claim the ladder admits must stay offered; withheld = %+v", resp.Withheld)
	}
}

// TestStaleClaimClaimRunsLiveCoverRead pins the live forge read on the claim
// path (#25807 review): the tracker payload links only OPEN pull requests,
// so a cover the payload has not seen yet must not be claimable, exactly as
// an issue-lane claim is refused by issueLaneCoverRefusal. The refusal is
// remembered, so the ladder's gate 2 withholds the row on the next listing.
// A claim taken while the gate was clean keeps renewing after a cover
// appears: the holder's re-claim is its renewal, the same carve-out the
// issue lane gives.
func TestStaleClaimClaimRunsLiveCoverRead(t *testing.T) {
	s := fixingLaneTestServer(t)
	refused := claimedBoardRow(395, trackerNumberClaimed, "dana", authorKindClanker)
	renewed := claimedBoardRow(396, trackerNumberClaimed, "dana", authorKindClanker)
	installFixingBoard(t, s, refused, renewed)

	gateCovers := map[int]bool{395: true}
	s.clankerLaneClaims().issueDispatchGate = func(_ context.Context, repo string, number int) (string, error) {
		if gateCovers[number] {
			return "open pull request already links this issue", nil
		}
		return "", nil
	}
	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 395})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "not_in_lane") {
		t.Fatalf("claim the live cover read refuses = %d %s, want 409 not_in_lane", rec.Code, rec.Body.String())
	}
	// The refusal is remembered the way the issue lane's is, so the next
	// listing withholds the row as a remembered live-gate refusal.
	if _, until, blocked := s.laneAdmissionHub().assignBlockedRefusal("myorg/repo1#395", time.Now()); !blocked || until.IsZero() {
		t.Fatalf("the live refusal must be remembered and expire: blocked=%v until=%v", blocked, until)
	}
	w, withheldRow := staleClaimAdmission(nil, s.laneAdmissionHub(), refused, time.Now())
	if !withheldRow || w.Reason != withheldReasonLiveGate {
		t.Fatalf("staleClaimAdmission after the live refusal = %+v withheld=%v, want live_gate", w, withheldRow)
	}

	// The clean gate admits a claim on the second row...
	rec = roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 396})
	if !strings.Contains(rec.Body.String(), `"claimed"`) {
		t.Fatalf("claim with a clean gate = %d %s, want claimed", rec.Code, rec.Body.String())
	}
	// ...and once a cover appears, the holder's re-claim still renews: the
	// cover read never judges the row this role already holds.
	gateCovers[396] = true
	rec = roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 396})
	if !strings.Contains(rec.Body.String(), `"renewed"`) {
		t.Fatalf("the holder's renewal after a cover appeared = %d %s, want renewed", rec.Code, rec.Body.String())
	}
}
