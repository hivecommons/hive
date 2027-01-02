package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// claimedRow is hivecommons/hive#26111: an issue a contributor's relay holds,
// with what its session and its holder have shown.
func claimedRow(now time.Time, facts claimProgressFacts, holders ...stageTrackerHolder) StageTrackerItem {
	const holder = "sam"
	opened := now.Add(-6 * 24 * time.Hour)
	it := StageTrackerItem{Repo: "acme/api", Number: 26111, Kind: "issue", Stage: stagelabels.Claimed.Number(), CreatedAt: &opened,
		Claimant: &StageTrackerClaimant{Kind: claimantKindClanker, Login: holder, Source: claimantSourceClaimLedger, Since: timePtr(facts.claimedAt)}}
	if len(holders) == 0 {
		// The relay is on the roster from the moment it is handed the task.
		holders = []stageTrackerHolder{{kind: workKindClanker, login: holder, since: facts.claimedAt, live: true, listed: true}}
	}
	it.Work = stageTrackerWorkOf(it, holders, now)
	it.Work.Claim = claimProgressOf(facts, now)
	return it
}

func settledRow(mode string, now time.Time, it StageTrackerItem) StageTrackerSimple {
	cfg := &config.Config{}
	cfg.Decisions.OneRule = &config.OneRuleConfig{Mode: mode}
	resp := StageTrackerResponse{GeneratedAt: now, Items: []StageTrackerItem{it}}
	(&Server{deps: &Dependencies{Config: cfg}}).stageTrackerApplyConsistency(&resp)
	return *resp.Items[0].Simple
}

func TestClaimedNeedsLiveWork(t *testing.T) {
	now := time.Now()
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	const window = claimProgressTestWindow
	for _, tc := range []struct {
		name  string
		it    StageTrackerItem
		stage string
		claim string
		says  string
	}{
		{"handed to a relay seconds ago, no session and no activity",
			claimedRow(now, claimProgressFacts{claimedAt: ago(10 * time.Second), window: window}), simpleStageClaimed, simpleClaimWaiting, "no worker has started"},
		{"the relay's last report is from the task before this one",
			claimedRow(now, claimProgressFacts{claimedAt: ago(time.Minute), report: ago(5 * time.Minute), window: window}), simpleStageClaimed, simpleClaimWaiting, "no worker has started"},
		{"its session reports on the task",
			claimedRow(now, claimProgressFacts{claimedAt: ago(5 * time.Minute), report: ago(time.Minute), window: window}), simpleStageClaimed, simpleClaimStarting, "Last visible output: none yet."},
		{"a worker's own heartbeat names the issue",
			claimedRow(now, claimProgressFacts{claimedAt: ago(5 * time.Minute), window: window}, stageTrackerHolder{kind: workKindClanker, login: "sam", live: true}), simpleStageClaimed, simpleClaimStarting, "Held by sam."},
		{"the holder commented inside the window",
			claimedRow(now, claimProgressFacts{claimedAt: ago(time.Hour), sign: ago(4 * time.Minute), signKind: claimSignComment, window: window}), simpleStageClaimed, "", ""},
		{"a person who just claimed it",
			claimedRow(now, claimProgressFacts{claimedAt: ago(5 * time.Minute), person: true, window: window}), simpleStageClaimed, "", ""},
		{"past the window with nothing to show, though the session still reports",
			claimedRow(now, claimProgressFacts{claimedAt: ago(45 * time.Minute), report: ago(time.Minute), window: window}), simpleStageActionable, simpleClaimReleasing, "taking it back"},
	} {
		for _, mode := range []string{config.OneRuleModeOff, config.OneRuleModeReport, config.OneRuleModeEnforce} {
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				row := settledRow(mode, now, tc.it)
				if row.Stage != tc.stage || row.Claim != tc.claim {
					t.Fatalf("row reads %q, claim %q; want %q, %q", row.Stage, row.Claim, tc.stage, tc.claim)
				}
				if !strings.Contains(row.Why, tc.says) || strings.Contains(row.Why, "@") {
					t.Fatalf("why = %q, want it to say %q", row.Why, tc.says)
				}
				if row.Outcome != nil && tc.claim != "" && row.Outcome.Line != row.Why {
					t.Fatalf("the hover says %q and the row %q", row.Outcome.Line, row.Why)
				}
			})
		}
	}
}

func TestAStuckItemNeverReadsClaimed(t *testing.T) {
	stuck := &StageTrackerOutcome{State: string(askpolicy.StateStuck), Line: "Stuck: a worker could not move it"}
	it := StageTrackerItem{Kind: "issue", Work: &StageTrackerWork{heartbeat: true}, Simple: &StageTrackerSimple{Stage: simpleStageClaimed, Outcome: stuck}}
	stageTrackerSettleClaimed(&it, time.Now())
	if it.Simple.Stage != simpleStageActionable || it.Simple.Claim != "" || it.Simple.Outcome.Line != stuck.Line {
		t.Fatalf("a stuck item reads %+v", *it.Simple)
	}
}

func TestClaimShownWithoutALedgerClaim(t *testing.T) {
	now := time.Now()
	taken := timePtr(now.Add(-time.Hour))
	for _, tc := range []struct {
		name string
		work *StageTrackerWork
		want string
	}{
		{"no answer to who is on it", nil, simpleClaimWaiting},
		{"the hive's agent is busy with it", &StageTrackerWork{Kind: workKindHive, Active: true, heartbeat: true}, ""},
		{"the live roster lists its worker", &StageTrackerWork{Kind: workKindClanker, Active: true, listed: true}, ""},
		{"the hive's agent took it and has not started", &StageTrackerWork{Kind: workKindHive, Active: true, Since: taken}, simpleClaimWaiting},
		{"it moved since the agent took it", &StageTrackerWork{Kind: workKindHive, Active: true, Since: taken, LastProgressAt: timePtr(now)}, ""},
		{"a person who took it lately", &StageTrackerWork{Kind: workKindPerson, Active: true, Since: taken}, ""},
		{"an assignee who has not moved it", &StageTrackerWork{Kind: workKindPerson, Idle: workIdleNoPush}, simpleClaimWaiting},
	} {
		if got := stageTrackerClaimShown(StageTrackerItem{Kind: "issue", Work: tc.work}); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	held := StageTrackerItem{Kind: "issue", Simple: &StageTrackerSimple{Stage: simpleStageClaimed, Marker: simpleMarkerHold}}
	stageTrackerSettleClaimed(&held, now)
	if held.Simple.Claim != "" || held.Simple.Stage != simpleStageClaimed {
		t.Fatalf("a held row says its hold: %+v", *held.Simple)
	}
	asking := StageTrackerItem{Kind: "issue", Simple: &StageTrackerSimple{Stage: simpleStageClaimed, NeedsDecision: true, Why: "the ask"}}
	stageTrackerSettleClaimed(&asking, now)
	if asking.Simple.Why != "the ask" || asking.Simple.Claim != simpleClaimWaiting {
		t.Fatalf("a row that asks keeps its words: %+v", *asking.Simple)
	}
	if who := stageTrackerClaimHolder(StageTrackerItem{Work: &StageTrackerWork{Login: "@sam"}}); who != "sam" {
		t.Fatalf("holder = %q", who)
	}
	if who := stageTrackerClaimHolder(StageTrackerItem{}); who != "a worker" {
		t.Fatalf("holder = %q", who)
	}
}

// The four rows that all read plain "Claimed" at 01:59 UTC on 2026-12-29, on a
// hive whose no-evidence window was 45 minutes.
func TestClaimedSaysWhatTheClaimHasShown(t *testing.T) {
	const window = 45 * time.Minute
	now := time.Date(2026, 12, 29, 1, 59, 0, 0, time.UTC)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	quietAfter := config.ClaimsConfig{NoEvidenceReleaseS: int(window / time.Second)}.EffectiveQuietAfter()
	for _, tc := range []struct {
		name  string
		facts claimProgressFacts
		claim string
		line  string
	}{
		{"buzzsaw 424: a commit 8 minutes ago", claimProgressFacts{claimedAt: ago(time.Hour), sign: ago(8 * time.Minute), signKind: claimSignCommit, report: ago(time.Minute)},
			"", "Held by sam. Last visible output: 8m ago. The hive takes it back at 02:36 UTC unless more appears."},
		{"hive 27710: just started", claimProgressFacts{claimedAt: ago(3 * time.Minute), report: ago(2 * time.Minute)},
			simpleClaimStarting, "Held by sam. Last visible output: none yet. The hive takes it back at 02:41 UTC unless more appears."},
		{"hive 27747: 8 minutes in, nothing yet", claimProgressFacts{claimedAt: ago(8 * time.Minute), report: ago(time.Minute)},
			simpleClaimStarting, "Held by sam. Last visible output: none yet. The hive takes it back at 02:36 UTC unless more appears."},
		{"hive 27827: 32 minutes of silence, relay still reporting", claimProgressFacts{claimedAt: ago(32 * time.Minute), report: ago(time.Minute)},
			simpleClaimQuiet, "Held by sam. Last visible output: none yet. The hive takes it back at 02:12 UTC unless more appears."},
		{"hive 29473: the relay renewed the claim and then vanished", claimProgressFacts{claimedAt: ago(32 * time.Minute), renewed: ago(20 * time.Minute), relay: true},
			simpleClaimStalled, "Held by sam; its relay renewed the claim and then lost its heartbeat, so no live connection works the item. Last visible output: none yet. The claim's own expiry and the liveness reaper take it back."},
		{"hive 29473: the relay paused its task, so the pause sweep renews the claim", claimProgressFacts{claimedAt: ago(32 * time.Minute), renewed: ago(5 * time.Minute), relay: true, parked: true},
			simpleClaimQuiet, "Held by sam. Last visible output: none yet. The hive takes it back at 02:12 UTC unless more appears."},
	} {
		tc.facts.window, tc.facts.quietAfter = window, quietAfter
		for _, mode := range []string{config.OneRuleModeOff, config.OneRuleModeReport, config.OneRuleModeEnforce} {
			row := settledRow(mode, now, claimedRow(now, tc.facts))
			if row.Stage != simpleStageClaimed || row.Claim != tc.claim || row.Why != tc.line {
				t.Errorf("%s, %s: %q, claim %q, %q; want claim %q, %q", tc.name, mode, row.Stage, row.Claim, row.Why, tc.claim, tc.line)
			}
		}
	}
	for want, p := range map[string]*StageTrackerClaimProgress{
		" Last visible output: a branch or pull request. The hive does not take it back while that stands.": claimProgressOf(claimProgressFacts{claimedAt: now, hasPR: true, window: window}, now),
		" Last visible output: none yet. The hive sets no time to take it back.":                            claimProgressOf(claimProgressFacts{claimedAt: now}, now),
		" Last visible output: none yet.": claimProgressOf(claimProgressFacts{claimedAt: ago(time.Hour), window: window}, now),
	} {
		if got := stageTrackerClaimFactsLine(StageTrackerItem{Work: &StageTrackerWork{Claim: p}}, now); got != want {
			t.Errorf("facts = %q, want %q", got, want)
		}
	}
}
