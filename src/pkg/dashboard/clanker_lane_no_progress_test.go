package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Lane turns that end without a new head (hivecommons/hive#25999).
//
// The fixture is the row measured on the hive's own hive on 2026-12-22: one
// author-owned rework pull request at stage 072, conflicting, with review
// findings on its head, that three scanner farm workers claimed at the same
// head within 22 minutes. Each released "completed" with no head and the lane
// offered the head to the next worker at once.

const (
	noProgressFixtureRepo   = "hivecommons/pluk"
	noProgressFixtureNumber = 642
	noProgressFixtureHead   = "88fe6f5b3437e3809c64d7a211993afe72bf00c2"
	noProgressFixtureAuthor = "hanthor"
)

// noProgressFixtureRow is the measured tracker row. rebaseExhausted false is
// the row as it was read (the rebase loop still "waiting for scanner");
// true is the row once that loop gives up, which is when the lane offers the
// head again. The waiting attempt was handed to its scanner by a delivered
// kick, so it is Delivered and the loop holds the head
// (hivecommons/hive#26488: an attempt only counted or routed holds nothing).
func noProgressFixtureRow(rebaseExhausted bool) StageTrackerItem {
	rebase := &StageTrackerRebase{Attempt: 2, Max: 2, Head: "88fe6f5", Text: "Rebasing · attempt 2/2 · waiting for scanner 65m", Delivered: true}
	if rebaseExhausted {
		rebase.Exhausted = true
		rebase.Delivered = false
		rebase.Text = "Rebase failed · 2/2 — needs a person"
	}
	return StageTrackerItem{
		Kind: "pr", Repo: noProgressFixtureRepo, Number: noProgressFixtureNumber,
		Title:  "feat: drive libghostty sessions as well as tmux ones",
		Author: noProgressFixtureAuthor, AuthorKind: authorKindClanker,
		Head:       noProgressFixtureHead,
		Stage:      stagelabels.ReturnedToContributor.Number(),
		StageLabel: "stage/072-returned-to-contributor",
		Reason:     "label:needs-rebase",
		Labels:     []string{"size/XXL", "needs-rebase", "dco", "stage/072-returned-to-contributor"},
		Modifiers:  []string{"needs-rebase"},
		CIActivity: &StageTrackerActivity{Head: noProgressFixtureHead, State: "passing"},
		ReviewActivity: &StageTrackerActivity{
			Head: noProgressFixtureHead, State: "changes_requested",
		},
		Rework: &StageTrackerRework{
			State: reworkStatePushed, Actor: noProgressFixtureAuthor, Evidence: reworkEvidenceCommit,
			Head: noProgressFixtureHead, OwedBy: reworkOwedByAuthor, Reasked: true,
		},
		Rebase: rebase,
	}
}

// noProgressFixtureServer is a hive where the fixture's author is an owner
// identity with a registered relay that is offline, as measured.
func noProgressFixtureServer(t *testing.T) *Server {
	t.Helper()
	s := localClankerTestServer(t)
	s.deps.OwnerLogin = func(login string) bool { return login == noProgressFixtureAuthor }
	s.presenceLookup = func(string) (automerge.ContributorPresence, bool) {
		return automerge.ContributorPresence{Registered: true, Online: false}, true
	}
	return s
}

// noProgressTurn is one worker turn as the farm ran it: claim, the head the
// claim was taken at, then a release with the given outcome and reason and no
// pushed head.
func noProgressTurn(t *testing.T, st *clankerLaneClaimStore, holder, head, outcome, reason string) {
	t.Helper()
	if _, status, _ := st.Claim("scanner", noProgressFixtureRepo, noProgressFixtureNumber, string(clankerLaneIssues), holder); status != "claimed" {
		t.Fatalf("claim by %s = %q, want claimed", holder, status)
	}
	st.bindClaimHead("scanner", noProgressFixtureRepo, noProgressFixtureNumber, holder, head)
	if status, _, settled := st.ReleaseWithOutcome("scanner", noProgressFixtureRepo, noProgressFixtureNumber, holder, outcome, reason, ""); status != "released" || settled {
		t.Fatalf("release by %s = %q settled=%v, want released and not settled", holder, status, settled)
	}
}

// The measured loop, replayed against the lane's one admission verdict: the
// head is offered for the first turns, then withheld under its own reason,
// refused at claim time, and offered again only when the head moves.
func TestNoProgressBoundsReofferOfTheMeasuredRow(t *testing.T) {
	s := noProgressFixtureServer(t)
	claims := s.clankerLaneClaims()
	presence := s.stageTrackerPresence()
	row := noProgressFixtureRow(true)
	verdict := func() authorOwnedLaneVerdict {
		return s.authorOwnedReworkLaneVerdict(row, "scanner", presence, claims)
	}

	if v := verdict(); !v.admitted {
		t.Fatalf("before any turn the row must be offered: %+v", v)
	}
	if !s.stageTrackerPoolOffered(row) {
		t.Fatal("before any turn the board must say the lane offers the row")
	}

	// 05:32Z: the first worker finishes without a push.
	noProgressTurn(t, claims, "clubanderson#farm-1", noProgressFixtureHead, clankerLaneOutcomeCompleted, "")
	if v := verdict(); !v.admitted {
		t.Fatalf("one turn without a push is below the default cap of %d: %+v", config.DefaultClankerLaneNoProgressCap, v)
	}
	if rec, exhausted, ok := claims.noProgressAt("scanner", noProgressFixtureRepo, noProgressFixtureNumber, noProgressFixtureHead); !ok || exhausted || rec.Turns != 1 {
		t.Fatalf("after one turn: rec=%+v exhausted=%v ok=%v, want 1 turn, not exhausted", rec, exhausted, ok)
	}

	// 05:48Z: the second worker does the same. The 05:54Z claim must not happen.
	noProgressTurn(t, claims, "clubanderson#farm-2", noProgressFixtureHead, clankerLaneOutcomeCompleted, "")
	v := verdict()
	if v.admitted || v.skip || v.withheldReason != withheldReasonNoProgress {
		t.Fatalf("after %d turns without a push the head must be withheld as %q, got %+v", config.DefaultClankerLaneNoProgressCap, withheldReasonNoProgress, v)
	}
	if !strings.Contains(v.detail, "2 clanker turns") || !strings.Contains(v.detail, "88fe6f5") {
		t.Fatalf("detail = %q, want the turn count and the short head", v.detail)
	}
	if s.stageTrackerPoolOffered(row) {
		t.Fatal("the board still says the lane offers a head the lane withholds")
	}
	// A different role's lane has its own count.
	if v := s.authorOwnedReworkLaneVerdict(row, "strategist", presence, claims); !v.admitted {
		t.Fatalf("another role's lane must not inherit the scanner lane's count: %+v", v)
	}

	// A new head is new work: the count does not carry over.
	moved := row
	moved.Head = "0123456789abcdef0123456789abcdef01234567"
	moved.Rework, moved.Rebase = nil, nil
	if v := s.authorOwnedReworkLaneVerdict(moved, "scanner", presence, claims); !v.admitted {
		t.Fatalf("a new head must be offered again: %+v", v)
	}
	if !s.stageTrackerPoolOffered(moved) {
		t.Fatal("the board must say the lane offers the new head")
	}
}

// The same bound holds a hive-authored rework row (the release answer reports
// it for every issue role's lane, so the verdict the listing and the claim
// re-check read must withhold what the answer says the lane withholds): the
// head leaves the lane by name and a claim on it is refused with that reason,
// exactly as an author-owned row is.
func TestNoProgressBoundsHiveAuthoredReworkToo(t *testing.T) {
	s, _ := hiveReworkTestServer(t, nil)
	claims := s.clankerLaneClaims()
	head := hiveReworkHead(hiveReworkRedCheck)

	// Two scanner turns end without a push on the hive-authored row.
	for i, holder := range []string{"clubanderson#farm-1", "clubanderson#farm-2"} {
		if _, status, _ := claims.Claim("scanner", oneFixerRepo, hiveReworkRedCheck, string(clankerLaneIssues), holder); status != "claimed" {
			t.Fatalf("claim %d by %s = %q, want claimed", i+1, holder, status)
		}
		claims.bindClaimHead("scanner", oneFixerRepo, hiveReworkRedCheck, holder, head)
		if status, _, settled := claims.ReleaseWithOutcome("scanner", oneFixerRepo, hiveReworkRedCheck, holder, clankerLaneOutcomeCompleted, "", ""); status != "released" || settled {
			t.Fatalf("release by %s = %q settled=%v, want released and not settled", holder, status, settled)
		}
	}

	hiveReworkRefreshBoard(s)
	items, held, _ := hiveReworkLane(t, s)
	if _, offered := items[hiveReworkRedCheck]; offered {
		t.Fatal("the lane still offers a hive-authored head its turns were spent on")
	}
	row, ok := held[hiveReworkRedCheck]
	if !ok || row.Reason != withheldReasonNoProgress {
		t.Fatalf("withheld row for #%d = %+v ok=%v, want reason %q", hiveReworkRedCheck, row, ok, withheldReasonNoProgress)
	}
	// The claim-time re-check refuses the head by the same reason, so the
	// release answer's no_progress_withheld and the lane cannot disagree.
	code, body := oneFixerLaneClaim(t, s, "farm-w3", hiveReworkRedCheck)
	if code == http.StatusOK || body["ok"] != false || body["withheld_reason"] != withheldReasonNoProgress {
		t.Fatalf("claim on the spent hive-authored head = %d %v, want a refusal with withheld_reason %q", code, body, withheldReasonNoProgress)
	}
	if reason, _ := body["reason"].(string); !strings.Contains(reason, "without a push") {
		t.Fatalf("refusal reason = %q, want the no-progress detail", reason)
	}
}

// The row exactly as measured is held by the rebase loop the hive still
// counts as in hand; the no-progress reason must not replace that hold.
func TestNoProgressDoesNotReplaceAnInHandHold(t *testing.T) {
	s := noProgressFixtureServer(t)
	claims := s.clankerLaneClaims()
	noProgressTurn(t, claims, "clubanderson#farm-1", noProgressFixtureHead, clankerLaneOutcomeCompleted, "")
	noProgressTurn(t, claims, "clubanderson#farm-2", noProgressFixtureHead, clankerLaneOutcomeCompleted, "")
	v := s.authorOwnedReworkLaneVerdict(noProgressFixtureRow(false), "scanner", s.stageTrackerPresence(), claims)
	if v.withheldReason != withheldReasonInFlight {
		t.Fatalf("a row its rebase loop holds reads in_flight first, got %+v", v)
	}
}

// What counts as a turn that ended without a head, and what does not.
func TestNoProgressCountsOnlyFinishedTurnsOnTheClaimedHead(t *testing.T) {
	const otherHead = "ffffffffffffffffffffffffffffffffffffffff"
	cases := []struct {
		name          string
		run           func(t *testing.T, st *clankerLaneClaimStore)
		wantTurns     int
		wantExhausted bool
		wantOK        bool
	}{
		{
			name: "a completed turn with no head counts",
			run: func(t *testing.T, st *clankerLaneClaimStore) {
				noProgressTurn(t, st, "w1", noProgressFixtureHead, clankerLaneOutcomeCompleted, "")
			},
			wantTurns: 1, wantOK: true,
		},
		{
			name: "a failed turn counts",
			run: func(t *testing.T, st *clankerLaneClaimStore) {
				noProgressTurn(t, st, "w1", noProgressFixtureHead, clankerLaneOutcomeFailed, "")
			},
			wantTurns: 1, wantOK: true,
		},
		{
			name: "the relay's explicit no_head counts whatever the outcome says",
			run: func(t *testing.T, st *clankerLaneClaimStore) {
				noProgressTurn(t, st, "w1", noProgressFixtureHead, "", clankerLaneReleaseNoHead)
			},
			wantTurns: 1, wantOK: true,
		},
		{
			name: "an abandoned turn is not a finished turn",
			run: func(t *testing.T, st *clankerLaneClaimStore) {
				noProgressTurn(t, st, "w1", noProgressFixtureHead, "abandoned", "")
				noProgressTurn(t, st, "w2", noProgressFixtureHead, "abandoned", "")
				noProgressTurn(t, st, "w3", noProgressFixtureHead, "", "")
			},
		},
		{
			name: "a claim with no recorded head (an issue) is never counted",
			run: func(t *testing.T, st *clankerLaneClaimStore) {
				noProgressTurn(t, st, "w1", "", clankerLaneOutcomeCompleted, "")
				noProgressTurn(t, st, "w2", "", clankerLaneOutcomeCompleted, "")
			},
		},
		{
			name: "not_writable withholds the head in one release",
			run: func(t *testing.T, st *clankerLaneClaimStore) {
				noProgressTurn(t, st, "w1", noProgressFixtureHead, clankerLaneOutcomeCompleted, clankerLaneReleaseNotWritable)
			},
			wantTurns: 1, wantExhausted: true, wantOK: true,
		},
		{
			name: "two finished turns reach the default cap",
			run: func(t *testing.T, st *clankerLaneClaimStore) {
				noProgressTurn(t, st, "w1", noProgressFixtureHead, clankerLaneOutcomeCompleted, "")
				noProgressTurn(t, st, "w2", noProgressFixtureHead, clankerLaneOutcomeFailed, "")
			},
			wantTurns: 2, wantExhausted: true, wantOK: true,
		},
		{
			name: "a release that reports a pushed head clears the count",
			run: func(t *testing.T, st *clankerLaneClaimStore) {
				noProgressTurn(t, st, "w1", noProgressFixtureHead, clankerLaneOutcomeCompleted, "")
				st.Claim("scanner", noProgressFixtureRepo, noProgressFixtureNumber, string(clankerLaneIssues), "w2")
				st.bindClaimHead("scanner", noProgressFixtureRepo, noProgressFixtureNumber, "w2", noProgressFixtureHead)
				if _, _, settled := st.ReleaseWithOutcome("scanner", noProgressFixtureRepo, noProgressFixtureNumber, "w2", clankerLaneOutcomeCompleted, clankerLaneReleaseHeadPushed, otherHead); !settled {
					t.Fatal("a head_pushed release must settle")
				}
			},
		},
		{
			name: "a turn on a new head starts from one",
			run: func(t *testing.T, st *clankerLaneClaimStore) {
				noProgressTurn(t, st, "w1", otherHead, clankerLaneOutcomeCompleted, "")
				noProgressTurn(t, st, "w2", otherHead, clankerLaneOutcomeCompleted, "")
				noProgressTurn(t, st, "w3", noProgressFixtureHead, clankerLaneOutcomeCompleted, "")
			},
			wantTurns: 1, wantOK: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := newClankerLaneClaimStore()
			tc.run(t, st)
			rec, exhausted, ok := st.noProgressAt("scanner", noProgressFixtureRepo, noProgressFixtureNumber, noProgressFixtureHead)
			if ok != tc.wantOK || exhausted != tc.wantExhausted || rec.Turns != tc.wantTurns {
				t.Fatalf("noProgressAt = %+v exhausted=%v ok=%v, want turns=%d exhausted=%v ok=%v", rec, exhausted, ok, tc.wantTurns, tc.wantExhausted, tc.wantOK)
			}
			if _, any := st.noProgressExhaustedAnyRole(noProgressFixtureRepo, noProgressFixtureNumber, noProgressFixtureHead); any != tc.wantExhausted {
				t.Fatalf("any-role exhausted = %v, want %v", any, tc.wantExhausted)
			}
		})
	}
}

// The record speaks only for the head it names, an unknown head keeps it, and
// it lapses after the retention window.
func TestNoProgressRecordScope(t *testing.T) {
	st := newClankerLaneClaimStore()
	now := time.Date(2026, 12, 22, 5, 32, 0, 0, time.UTC)
	st.now = func() time.Time { return now }
	noProgressTurn(t, st, "w1", noProgressFixtureHead, clankerLaneOutcomeCompleted, "")
	noProgressTurn(t, st, "w2", noProgressFixtureHead, clankerLaneOutcomeCompleted, "")

	if _, exhausted, ok := st.noProgressAt("scanner", noProgressFixtureRepo, noProgressFixtureNumber, "aaaa"); ok || exhausted {
		t.Fatal("a record for another head must not withhold the current one")
	}
	if _, any := st.noProgressExhaustedAnyRole(noProgressFixtureRepo, noProgressFixtureNumber, "aaaa"); any {
		t.Fatal("any-role: a record for another head must not withhold the current one")
	}
	if _, exhausted, ok := st.noProgressAt("scanner", noProgressFixtureRepo, noProgressFixtureNumber, ""); !ok || !exhausted {
		t.Fatal("an unknown current head keeps the record: silence is not new work")
	}
	if _, exhausted, ok := st.noProgressAt("scanner", "HiveCommons/Pluk", noProgressFixtureNumber, strings.ToUpper(noProgressFixtureHead)); !ok || !exhausted {
		t.Fatal("repo and head spelling must not open a second count")
	}
	if _, any := st.noProgressExhaustedAnyRole(noProgressFixtureRepo, noProgressFixtureNumber+1, noProgressFixtureHead); any {
		t.Fatal("another item must not be withheld")
	}
	if _, any := st.noProgressExhaustedAnyRole("hivecommons/other", noProgressFixtureNumber, noProgressFixtureHead); any {
		t.Fatal("the same number in another repository must not be withheld")
	}

	now = now.Add(clankerLaneNoProgressRetention - time.Second)
	if _, exhausted, _ := st.noProgressAt("scanner", noProgressFixtureRepo, noProgressFixtureNumber, noProgressFixtureHead); !exhausted {
		t.Fatal("inside the retention window the head stays withheld")
	}
	now = now.Add(time.Second)
	if _, exhausted, ok := st.noProgressAt("scanner", noProgressFixtureRepo, noProgressFixtureNumber, noProgressFixtureHead); ok || exhausted {
		t.Fatal("at the retention window the record lapses")
	}
	if _, any := st.noProgressExhaustedAnyRole(noProgressFixtureRepo, noProgressFixtureNumber, noProgressFixtureHead); any {
		t.Fatal("any-role: at the retention window the record lapses")
	}
	if got := st.livingNoProgressLocked(now); len(got) != 0 {
		t.Fatalf("a lapsed record must not be persisted: %+v", got)
	}
}

// The cap is the operator's knob: the live source wins, then the fixed value,
// then the default; a non-positive value never disables the bound.
func TestNoProgressCapIsConfigurable(t *testing.T) {
	if got := clankerLaneNoProgressCapFromConfig(nil); got != config.DefaultClankerLaneNoProgressCap {
		t.Fatalf("nil config cap = %d, want the default %d", got, config.DefaultClankerLaneNoProgressCap)
	}
	cfg := &config.Config{}
	if got := clankerLaneNoProgressCapFromConfig(cfg); got != config.DefaultClankerLaneNoProgressCap {
		t.Fatalf("unset cap = %d, want the default", got)
	}
	cfg.Hub.ClankerLaneNoProgressCap = -3
	if got := clankerLaneNoProgressCapFromConfig(cfg); got != config.DefaultClankerLaneNoProgressCap {
		t.Fatalf("negative cap = %d, want the default", got)
	}
	cfg.Hub.ClankerLaneNoProgressCap = 5
	if got := clankerLaneNoProgressCapFromConfig(cfg); got != 5 {
		t.Fatalf("configured cap = %d, want 5", got)
	}

	var nilStore *clankerLaneClaimStore
	if got := nilStore.noProgressCapValue(); got != config.DefaultClankerLaneNoProgressCap {
		t.Fatalf("nil store cap = %d", got)
	}
	st := newClankerLaneClaimStore()
	st.noProgressCap = 3
	if got := st.noProgressCapValue(); got != 3 {
		t.Fatalf("fixed cap = %d, want 3", got)
	}
	live := 1
	st.noProgressCapSource = func() int { return live }
	noProgressTurn(t, st, "w1", noProgressFixtureHead, clankerLaneOutcomeCompleted, "")
	if _, exhausted, _ := st.noProgressAt("scanner", noProgressFixtureRepo, noProgressFixtureNumber, noProgressFixtureHead); !exhausted {
		t.Fatal("cap 1: one turn withholds the head")
	}
	// Hot reload: a raised cap applies to the next read, no restart.
	live = 3
	if _, exhausted, ok := st.noProgressAt("scanner", noProgressFixtureRepo, noProgressFixtureNumber, noProgressFixtureHead); !ok || exhausted {
		t.Fatal("cap 3: one turn is still offered")
	}
	// A source that answers zero falls back to the fixed value.
	live = 0
	if got := st.noProgressCapValue(); got != 3 {
		t.Fatalf("zero source cap = %d, want the fixed 3", got)
	}
}

// bindClaimHead records the head once, for the claim's own holder only.
func TestBindClaimHeadIsHolderOwnedAndSticky(t *testing.T) {
	st := newClankerLaneClaimStore()
	st.bindClaimHead("scanner", noProgressFixtureRepo, noProgressFixtureNumber, "w1", noProgressFixtureHead) // no claim: nothing to bind
	if _, ok := st.claimRecord("scanner", noProgressFixtureRepo, noProgressFixtureNumber); ok {
		t.Fatal("binding a head must not create a claim")
	}
	st.Claim("scanner", noProgressFixtureRepo, noProgressFixtureNumber, string(clankerLaneIssues), "w1")
	st.bindClaimHead("scanner", noProgressFixtureRepo, noProgressFixtureNumber, "intruder", "ffff")
	st.bindClaimHead("scanner", noProgressFixtureRepo, noProgressFixtureNumber, "w1", "  ")
	if rec, _ := st.claimRecord("scanner", noProgressFixtureRepo, noProgressFixtureNumber); rec.HeadSHA != "" {
		t.Fatalf("another holder or a blank head bound %q", rec.HeadSHA)
	}
	st.bindClaimHead("scanner", noProgressFixtureRepo, noProgressFixtureNumber, "w1", noProgressFixtureHead)
	// A renewal after the worker's own push must not move the head the turn
	// started from.
	st.bindClaimHead("scanner", noProgressFixtureRepo, noProgressFixtureNumber, "w1", "ffff")
	if rec, _ := st.claimRecord("scanner", noProgressFixtureRepo, noProgressFixtureNumber); rec.HeadSHA != noProgressFixtureHead {
		t.Fatalf("bound head = %q, want the first one %q", rec.HeadSHA, noProgressFixtureHead)
	}
	var nilStore *clankerLaneClaimStore
	nilStore.bindClaimHead("scanner", noProgressFixtureRepo, noProgressFixtureNumber, "w1", noProgressFixtureHead) // must not panic
}

// The count lives in the durable ledger: a restart must not hand the head out
// again, and the bound head survives with its claim.
func TestNoProgressSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), clankerLaneClaimsFileName)
	first := newClankerLaneClaimStore()
	first.setLedgerPath(path)
	noProgressTurn(t, first, "w1", noProgressFixtureHead, clankerLaneOutcomeCompleted, "")
	noProgressTurn(t, first, "w2", noProgressFixtureHead, clankerLaneOutcomeCompleted, "")
	first.Claim("scanner", noProgressFixtureRepo, noProgressFixtureNumber+1, string(clankerLaneIssues), "w3")
	first.bindClaimHead("scanner", noProgressFixtureRepo, noProgressFixtureNumber+1, "w3", "abc123")

	second := newClankerLaneClaimStore()
	second.setLedgerPath(path)
	rec, exhausted, ok := second.noProgressAt("scanner", noProgressFixtureRepo, noProgressFixtureNumber, noProgressFixtureHead)
	if !ok || !exhausted || rec.Turns != 2 || rec.Holder != "w2" {
		t.Fatalf("after restart: rec=%+v exhausted=%v ok=%v, want 2 turns, exhausted, last holder w2", rec, exhausted, ok)
	}
	if claim, ok := second.claimRecord("scanner", noProgressFixtureRepo, noProgressFixtureNumber+1); !ok || claim.HeadSHA != "abc123" {
		t.Fatalf("bound head after restart = %+v ok=%v", claim, ok)
	}
}

// The withheld row and the board speak the lane's vocabulary.
func TestNoProgressWithheldVocabulary(t *testing.T) {
	if got := withheldFilteredKey(withheldReasonNoProgress); got != filterExcluded {
		t.Fatalf("filtered key = %q, want %q", got, filterExcluded)
	}
	if got := withheldShortPhrase(AdmissionWithheldItem{Reason: withheldReasonNoProgress}); got != "no progress on this head" {
		t.Fatalf("short phrase = %q", got)
	}
	if withheldReasonLabels[withheldReasonNoProgress] == "" || withheldReasonTags[withheldReasonNoProgress] == "" {
		t.Fatal("no_progress needs a label and a tag")
	}
	turns := clankerLaneNoProgressDetail(clankerLaneNoProgress{HeadSHA: noProgressFixtureHead, Turns: 2})
	cannot := clankerLaneNoProgressDetail(clankerLaneNoProgress{HeadSHA: noProgressFixtureHead, Turns: 1, CannotAct: true})
	if !strings.Contains(turns, "2 clanker turns") || strings.Contains(turns, "cannot push") {
		t.Fatalf("turns detail = %q", turns)
	}
	if !strings.Contains(cannot, "cannot push") || !strings.Contains(cannot, "88fe6f5") {
		t.Fatalf("cannot-act detail = %q", cannot)
	}
	if a, b := stageTrackerLaneNoProgressText(clankerLaneNoProgress{Turns: 2}), stageTrackerLaneNoProgressText(clankerLaneNoProgress{Turns: 1, CannotAct: true}); !strings.Contains(a, "2 clanker turns") || !strings.Contains(b, "cannot push") {
		t.Fatalf("row text = %q / %q", a, b)
	}
}

// The board row says the lane gave up, and only on the row it applies to.
func TestNoProgressIsVisibleOnTheTrackerRow(t *testing.T) {
	s := noProgressFixtureServer(t)
	claims := s.clankerLaneClaims()
	row := noProgressFixtureRow(true)
	row.Adoption = &StageTrackerAdoption{Author: noProgressFixtureAuthor, BlockedBy: stagelabels.AdoptBlockedAuthorPerson, Text: "author-owned"}

	s.stageTrackerApplyLaneNoProgress(&row)
	if row.Adoption.LaneNoProgress != "" || row.Adoption.Text != "author-owned" {
		t.Fatalf("a head the lane still offers must not be marked: %+v", row.Adoption)
	}

	noProgressTurn(t, claims, "clubanderson#farm-1", noProgressFixtureHead, clankerLaneOutcomeCompleted, "")
	noProgressTurn(t, claims, "clubanderson#farm-2", noProgressFixtureHead, clankerLaneOutcomeCompleted, "")
	s.stageTrackerApplyLaneNoProgress(&row)
	if !strings.Contains(row.Adoption.LaneNoProgress, "2 clanker turns ended on this head without a push") {
		t.Fatalf("lane_no_progress = %q", row.Adoption.LaneNoProgress)
	}
	if !strings.HasPrefix(row.Adoption.Text, "author-owned; ") || !strings.Contains(row.Adoption.Text, "a person decides") {
		t.Fatalf("text = %q, want the pill to keep its words and add the give-up", row.Adoption.Text)
	}

	bare := noProgressFixtureRow(true)
	bare.Adoption = &StageTrackerAdoption{}
	s.stageTrackerApplyLaneNoProgress(&bare)
	if bare.Adoption.Text != bare.Adoption.LaneNoProgress || bare.Adoption.Text == "" {
		t.Fatalf("an empty pill takes the sentence as it is: %+v", bare.Adoption)
	}

	// The simple lane never withholds on this count (hivecommons/hive#28233).
	simpleMode(s, true)
	offered := noProgressFixtureRow(true)
	offered.Adoption = &StageTrackerAdoption{Text: "x"}
	s.stageTrackerApplyLaneNoProgress(&offered)
	if offered.Adoption.LaneNoProgress != "" || offered.Adoption.Text != "x" {
		t.Fatalf("simple workflow: %+v, want no give-up sentence", offered.Adoption)
	}
	simpleMode(s, false)

	// Rows the rule does not cover are left alone.
	stranger := noProgressFixtureRow(true)
	stranger.Author = "stranger"
	stranger.Adoption = &StageTrackerAdoption{Text: "x"}
	issue := noProgressFixtureRow(true)
	issue.Kind = "issue"
	issue.Adoption = &StageTrackerAdoption{Text: "x"}
	otherStage := noProgressFixtureRow(true)
	otherStage.Stage = stagelabels.NeedsAuthor.Number()
	otherStage.Adoption = &StageTrackerAdoption{Text: "x"}
	for name, it := range map[string]*StageTrackerItem{"not author-owned": &stranger, "an issue": &issue, "another stage": &otherStage} {
		s.stageTrackerApplyLaneNoProgress(it)
		if it.Adoption.LaneNoProgress != "" || it.Adoption.Text != "x" {
			t.Fatalf("%s: marked %+v", name, it.Adoption)
		}
	}
	noAdoption := noProgressFixtureRow(true)
	s.stageTrackerApplyLaneNoProgress(&noAdoption) // must not panic
	s.stageTrackerApplyLaneNoProgress(nil)
}

// A hive-authored rework row (stage 070) carries no adoption pill, so the
// caption is where the give-up is told — the visibility cue the stage-labels
// doc promises for it. An author-owned row at 070 is not lane work (the
// author-owned lane carries 072 rows) and stays unmarked.
func TestNoProgressHiveAuthoredRowTellsItInTheCaption(t *testing.T) {
	s := noProgressFixtureServer(t)
	claims := s.clankerLaneClaims()

	hive := noProgressFixtureRow(true)
	hive.Stage = stagelabels.Fixing.Number()
	hive.StageLabel = "stage/070-fixing"
	hive.AuthorKind = authorKindHive
	s.stageTrackerApplyLaneNoProgress(&hive)
	if hive.Caption != "" {
		t.Fatalf("a head the lane still offers must not be marked: %q", hive.Caption)
	}

	noProgressTurn(t, claims, "clubanderson#farm-1", noProgressFixtureHead, clankerLaneOutcomeCompleted, "")
	noProgressTurn(t, claims, "clubanderson#farm-2", noProgressFixtureHead, clankerLaneOutcomeCompleted, "")
	s.stageTrackerApplyLaneNoProgress(&hive)
	if !strings.Contains(hive.Caption, "2 clanker turns ended on this head without a push") || !strings.Contains(hive.Caption, "a person decides") {
		t.Fatalf("caption = %q, want the give-up told in the caption", hive.Caption)
	}

	owned := noProgressFixtureRow(true)
	owned.Stage = stagelabels.Fixing.Number()
	owned.StageLabel = "stage/070-fixing"
	s.stageTrackerApplyLaneNoProgress(&owned)
	if owned.Caption != "" {
		t.Fatalf("an author-owned 070 row is not lane work and must stay unmarked: %q", owned.Caption)
	}
}

// End to end over the HTTP surface a farm worker uses: two claim / release
// rounds with no head on an author-owned rework row, then the lane withholds
// it by name and the claim endpoint refuses it.
func TestRoleWorkNoProgressOverHTTP(t *testing.T) {
	s := authorOwnedLaneTestServer(t)
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "scanner"}}
	writeContributorProfileForTest(t, &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted"})
	const repo, number = "hivecommons/hive", 25724
	if got := s.lanePRHead(context.Background(), repo, number); got != "aaa" {
		t.Fatalf("lanePRHead = %q, want the tracker's head aaa", got)
	}
	if got := s.lanePRHead(context.Background(), repo, 4242); got != "" {
		t.Fatalf("lanePRHead of an unknown item = %q, want empty", got)
	}

	turn := func(instance string, wantTurns int, wantWithheld bool) {
		t.Helper()
		body := map[string]any{"role": "scanner", "repo": repo, "number": number, "instance": instance}
		if rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice", body); rec.Code != http.StatusOK {
			t.Fatalf("claim by %s: %d %s", instance, rec.Code, rec.Body.String())
		}
		if claim, ok := s.clankerLaneClaims().claimRecord("scanner", repo, number); !ok || claim.HeadSHA != "aaa" {
			t.Fatalf("claim by %s did not record the head it was taken at: %+v ok=%v", instance, claim, ok)
		}
		body["outcome"] = clankerLaneOutcomeCompleted
		rec := roleWorkPost(t, s, "/api/contribute/role-work/release", "alice", body)
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("release by %s: %d %s (%v)", instance, rec.Code, rec.Body.String(), err)
		}
		if out["no_progress_turns"] != float64(wantTurns) || out["no_progress_withheld"] != wantWithheld || out["no_progress_head"] != "aaa" {
			t.Fatalf("release answer by %s = %v, want %d turn(s), withheld=%v at head aaa", instance, out, wantTurns, wantWithheld)
		}
	}
	turn("farm-1", 1, false)
	if resp := readLane(t, s, "alice"); !laneOffers(resp, number) {
		t.Fatalf("one turn without a push must leave the head on offer: %+v", resp.Items)
	}
	turn("farm-2", 2, true)

	resp := readLane(t, s, "alice")
	if laneOffers(resp, number) {
		t.Fatalf("the head was offered a third time: %+v", resp.Items)
	}
	var row *clankerRoleWorkWithheld
	for i := range resp.Withheld {
		if resp.Withheld[i].Number == number {
			row = &resp.Withheld[i]
		}
	}
	if row == nil || row.Reason != withheldReasonNoProgress || row.Filtered != filterExcluded {
		t.Fatalf("withheld row = %+v, want reason %q filtered %q", row, withheldReasonNoProgress, filterExcluded)
	}
	// The other offerable row is untouched.
	if !laneOffers(resp, 25813) {
		t.Fatalf("an unrelated row left the lane: %+v", resp.Items)
	}
	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": repo, "number": number, "instance": "farm-3"})
	var refused map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &refused); err != nil || rec.Code != http.StatusConflict {
		t.Fatalf("third claim = %d %s (%v), want 409", rec.Code, rec.Body.String(), err)
	}
	if refused["status"] != "not_in_lane" || refused["withheld_reason"] != withheldReasonNoProgress {
		t.Fatalf("third claim = %v, want not_in_lane with withheld_reason %q", refused, withheldReasonNoProgress)
	}
}

// The claim refusal names the code the listing's withheld row carries for
// every withheld rework row, and nothing for an item that is not one.
func TestAuthorOwnedReworkWithheldReasonOnClaim(t *testing.T) {
	s := authorOwnedLaneTestServer(t)
	cases := []struct {
		name   string
		repo   string
		number int
		want   string
	}{
		{"offerable row", "hivecommons/hive", 25724, ""},
		{"live owner is working it", "hivecommons/hive", 25460, withheldReasonOwnerWorking},
		{"pushed head still settling", "hivecommons/hive", 25600, withheldReasonInFlight},
		{"external contributor", "hivecommons/hive", 25500, ""},
		{"unknown item", "hivecommons/hive", 99999, ""},
		{"same number in another repository", "hivecommons/other", 25460, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := s.authorOwnedReworkWithheldReason(context.Background(), "scanner", tc.repo, tc.number); got != tc.want {
				t.Fatalf("withheld reason = %q, want %q", got, tc.want)
			}
			if _, withheld, inLane, _, laneErr := s.claimInLane(context.Background(), "alice", "scanner", tc.repo, tc.number); laneErr != nil || withheld != tc.want || (inLane && withheld != "") {
				t.Fatalf("claimInLane withheld=%q inLane=%v err=%v, want %q", withheld, inLane, laneErr, tc.want)
			}
		})
	}
}

// A release that says not_writable never settles, whatever head it carries:
// the worker pushed nothing, so the head is withheld at once instead of being
// handed to CI and re-offered when the settle window lapses.
func TestNotWritableReleaseWithAHeadDoesNotSettle(t *testing.T) {
	st := newClankerLaneClaimStore()
	st.Claim("scanner", noProgressFixtureRepo, noProgressFixtureNumber, string(clankerLaneIssues), "w1")
	st.bindClaimHead("scanner", noProgressFixtureRepo, noProgressFixtureNumber, "w1", noProgressFixtureHead)
	status, _, settled := st.ReleaseWithOutcome("scanner", noProgressFixtureRepo, noProgressFixtureNumber, "w1", clankerLaneOutcomeCompleted, clankerLaneReleaseNotWritable, noProgressFixtureHead)
	if status != "released" || settled {
		t.Fatalf("release = %q settled=%v, want released and not settled", status, settled)
	}
	if st.settledFor("scanner", noProgressFixtureRepo, noProgressFixtureNumber, noProgressFixtureHead) {
		t.Fatal("a not_writable release settled the item")
	}
	if rec, exhausted, ok := st.noProgressAt("scanner", noProgressFixtureRepo, noProgressFixtureNumber, noProgressFixtureHead); !ok || !exhausted || !rec.CannotAct {
		t.Fatalf("rec=%+v exhausted=%v ok=%v, want the head withheld at once", rec, exhausted, ok)
	}
}

// The release answer reads the record against the head the tracker holds now:
// a head that moved during the turn is not reported as withheld.
func TestReleaseAnswerNoProgressFollowsTheCurrentHead(t *testing.T) {
	s := authorOwnedLaneTestServer(t)
	claims := s.clankerLaneClaims()
	const repo, number = "hivecommons/hive", 25724 // tracker head: aaa
	turn := func(holder, head string) {
		claims.Claim("scanner", repo, number, string(clankerLaneIssues), holder)
		claims.bindClaimHead("scanner", repo, number, holder, head)
		claims.ReleaseWithOutcome("scanner", repo, number, holder, clankerLaneOutcomeCompleted, "", "")
	}
	turn("w1", "aaa")
	extra := map[string]any{}
	s.addNoProgressToReleaseAnswer(context.Background(), extra, claims, "scanner", repo, number)
	if extra["no_progress_turns"] != 1 || extra["no_progress_head"] != "aaa" || extra["no_progress_withheld"] != false {
		t.Fatalf("answer on the current head = %v", extra)
	}
	// The turn was claimed at a head the PR no longer carries.
	turn("w2", "older")
	turn("w3", "older")
	moved := map[string]any{}
	s.addNoProgressToReleaseAnswer(context.Background(), moved, claims, "scanner", repo, number)
	if len(moved) != 0 {
		t.Fatalf("a record for a head the PR no longer carries was reported: %v", moved)
	}
}

// A release that pushed a head answers with no no-progress fields.
func TestRoleWorkReleaseAfterPushHasNoNoProgressFields(t *testing.T) {
	s := authorOwnedLaneTestServer(t)
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "scanner"}}
	writeContributorProfileForTest(t, &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted"})
	body := map[string]any{"role": "scanner", "repo": "hivecommons/hive", "number": 25724}
	if rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice", body); rec.Code != http.StatusOK {
		t.Fatalf("claim: %d %s", rec.Code, rec.Body.String())
	}
	body["outcome"], body["reason"], body["head_sha"] = clankerLaneOutcomeCompleted, clankerLaneReleaseHeadPushed, "newhead"
	rec := roleWorkPost(t, s, "/api/contribute/role-work/release", "alice", body)
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out["settled"] != true {
		t.Fatalf("release = %d %s", rec.Code, rec.Body.String())
	}
	if _, has := out["no_progress_turns"]; has {
		t.Fatalf("a pushed head is progress: %v", out)
	}
}

// An abandoned turn after counted ones answers without no-progress fields: the
// release itself added nothing to the count.
func TestRoleWorkAbandonedReleaseHasNoNoProgressFields(t *testing.T) {
	s := authorOwnedLaneTestServer(t)
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "scanner"}}
	writeContributorProfileForTest(t, &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted"})
	body := map[string]any{"role": "scanner", "repo": "hivecommons/hive", "number": 25724}
	for _, outcome := range []string{clankerLaneOutcomeCompleted, "abandoned"} {
		if rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice", body); rec.Code != http.StatusOK {
			t.Fatalf("claim: %d %s", rec.Code, rec.Body.String())
		}
		body["outcome"] = outcome
		rec := roleWorkPost(t, s, "/api/contribute/role-work/release", "alice", body)
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out["status"] != "released" {
			t.Fatalf("release (%s) = %d %s", outcome, rec.Code, rec.Body.String())
		}
		if _, has := out["no_progress_turns"]; has != (outcome == clankerLaneOutcomeCompleted) {
			t.Fatalf("release (%s) no-progress fields present=%v: %v", outcome, has, out)
		}
		delete(body, "outcome")
	}
	if rec, _, _ := s.clankerLaneClaims().noProgressAt("scanner", "hivecommons/hive", 25724, "aaa"); rec.Turns != 1 {
		t.Fatalf("turns = %d, want 1: the abandoned turn must not be counted", rec.Turns)
	}
}

// The reviewer lane records its result as a verdict, never as a pushed head:
// a reviewer's claim must not bind a head, or every review would count as a
// turn without progress.
func TestReviewerLaneClaimIsNeverCountedAsNoProgress(t *testing.T) {
	s := reviewerLaneAdmissionTestServer(t)
	const repo = "myorg/repo1"
	// The tracker knows the PR and its head, exactly as it does for a
	// rework row: only the lane kind keeps the head off the claim.
	status := minimalPayload()
	status.Repos = []FrontendRepo{{Name: "repo1", Full: repo, OpenPrs: []any{
		FrontendPR{PullRequest: ghpkg.PullRequest{Number: admissionPRGreen050, Title: "green at 050", Author: "alice", HeadSHA: "h1"}},
	}}}
	s.UpdateStatus(status)
	if s.lanePRHead(context.Background(), repo, admissionPRGreen050) == "" {
		t.Fatal("fixture: the tracker must know the reviewed PR's head, or this test proves nothing")
	}
	body := map[string]any{"role": "reviewer", "repo": repo, "number": admissionPRGreen050, "instance": "w1"}
	if rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", admissionReviewer, body); rec.Code != http.StatusOK {
		t.Fatalf("claim: %d %s", rec.Code, rec.Body.String())
	}
	if claim, ok := s.clankerLaneClaims().claimRecord("reviewer", repo, admissionPRGreen050); !ok || claim.HeadSHA != "" {
		t.Fatalf("reviewer claim bound a head: %+v ok=%v", claim, ok)
	}
	body["outcome"] = clankerLaneOutcomeCompleted
	rec := roleWorkPost(t, s, "/api/contribute/role-work/release", admissionReviewer, body)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "no_progress") {
		t.Fatalf("reviewer release = %d %s, want no no-progress fields", rec.Code, rec.Body.String())
	}
	if _, _, ok := s.clankerLaneClaims().noProgressAt("reviewer", repo, admissionPRGreen050, ""); ok {
		t.Fatal("a completed review was counted as a turn without progress")
	}
}

func laneOffers(resp clankerRoleWorkResponse, number int) bool {
	for _, it := range resp.Items {
		if it.Number == number {
			return true
		}
	}
	return false
}
