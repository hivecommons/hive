package dashboard

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The owner-direction regression suite (hivecommons/hive#25980). Measured on
// the hive's own hive, 2026-12-22: quorum-companion#160, #148 and #185 each
// took an owner direction at 04:49-04:51Z and at 05:20Z none had a claimant,
// a branch or a pull request. Each is a `roadmap` tracker, and #185 was also
// withheld by a no_work_needed verdict citing merged PR #188 that predated
// the direction. A standing direction now makes the issue lane offer the
// issue with the direction text; everything recorded after the direction,
// and every tracker without one, is withheld exactly as before.

const ownerDirectionRepo = "hivecommons/quorum-companion"

// ownerDirectionAt is when the owner's direction was recorded in the suite. It
// is relative to now: claims in the suite merge before it, and a fixed date
// lets them age past ghpkg.SettledClaimStaleAfter and change withheld reason.
var ownerDirectionAt = time.Now().UTC().Truncate(time.Second).Add(-24 * time.Hour)

// ownerDirectionLaneServer is a scanner lane over one repository whose
// actionable issues are the given rows, with an isolated stage store the
// test books directions on, as the issue stage sweep does.
func ownerDirectionLaneServer(t *testing.T, issues ...map[string]any) (*Server, *stagelabels.Store) {
	t.Helper()
	s := localClankerTestServer(t)
	cfg := s.deps.Config
	cfg.Agents["scanner"] = config.AgentConfig{Role: "scanner", Enabled: true}
	cfg.Hub.ClankerAgentRoles = []string{"scanner"}
	cfg.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "scanner"}}
	store := stagelabels.NewStore("", nil)
	s.stageStore = store
	writeContributorProfileForTest(t, &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted"})
	setMultiRepoStatus(s, map[string][]map[string]any{ownerDirectionRepo: issues})
	return s, store
}

// directedTrackerRow is a `roadmap` tracker at stage/010-actionable carrying
// the owner's direction text, the row the enumeration serves once the stage
// sweep has staged the directed tracker as work.
func directedTrackerRow(number int, direction string) map[string]any {
	row := map[string]any{
		"number": float64(number), "title": "Companion follow-ups", "author": "dana",
		"url":        "https://x/" + strconv.Itoa(number),
		"is_tracker": true,
		"labels":     []any{"roadmap", "stage/010-actionable"},
	}
	if direction != "" {
		row["labels"] = []any{"roadmap", "approved-direction", "stage/010-actionable"}
		row["unpark_decision"] = direction
	}
	return row
}

func ownerDirectionLane(t *testing.T, s *Server) (map[int]clankerRoleWorkItem, map[int]clankerRoleWorkWithheld) {
	t.Helper()
	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=scanner", "alice")
	if rec.Code != http.StatusOK {
		t.Fatalf("role-work status %d: %s", rec.Code, rec.Body.String())
	}
	var resp clankerRoleWorkResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode lane: %v", err)
	}
	items := map[int]clankerRoleWorkItem{}
	for _, it := range resp.Items {
		items[it.Number] = it
	}
	return items, roleWorkWithheldByNumber(resp)
}

// A tracker the owner gave a standing direction on is offered on the scanner
// lane with the direction text; the same tracker without a direction, one
// whose direction a later pull request already answered, and one that still
// has an open sub-issue stay withheld as trackers.
func TestScannerLaneOffersDirectedTrackerWithTheDirection(t *testing.T) {
	const direction = "ship the remaining follow-ups in one PR"
	withChildren := directedTrackerRow(191, direction)
	withChildren["children"] = map[string]any{"total": float64(3), "completed": float64(1)}
	s, store := ownerDirectionLaneServer(t,
		directedTrackerRow(160, direction),
		directedTrackerRow(153, ""),
		directedTrackerRow(190, direction),
		withChildren,
	)
	store.NoteDirection(stagelabels.Key(ownerDirectionRepo, 160), ownerDirectionAt, false)
	store.NoteDirection(stagelabels.Key(ownerDirectionRepo, 190), ownerDirectionAt, true)
	store.NoteDirection(stagelabels.Key(ownerDirectionRepo, 191), ownerDirectionAt, false)

	items, withheld := ownerDirectionLane(t, s)
	offered, ok := items[160]
	if !ok {
		t.Fatalf("the directed tracker #160 was not offered; withheld: %+v", withheld[160])
	}
	if offered.OwnerDirection != direction {
		t.Fatalf("owner_direction = %q, want the direction text %q on the offered item", offered.OwnerDirection, direction)
	}
	for number, why := range map[int]string{
		153: "no direction: the tracker rule is unchanged",
		190: "a pull request opened after the direction already covered it",
		191: "a parent with open sub-issues is held for them whatever was said",
	} {
		if _, ok := items[number]; ok {
			t.Fatalf("#%d was offered; %s", number, why)
		}
		if got := withheld[number].Reason; got != withheldReasonTracker {
			t.Fatalf("#%d withheld reason = %q, want %q (%s)", number, got, withheldReasonTracker, why)
		}
	}
}

// A merged-pull-request claim (here a verified no_work_needed verdict citing
// a merged PR, the #185 shape) recorded before the direction does not
// withhold the issue; the same claim recorded after the direction does, and
// so does an open pull request whenever it was opened.
func TestScannerLaneDirectionOutranksOnlyOlderMergedClaims(t *testing.T) {
	const direction = "the merged PR missed the settings page; finish it"
	s, store := ownerDirectionLaneServer(t,
		directedTrackerRow(185, direction),
		directedTrackerRow(186, direction),
		directedTrackerRow(187, direction),
		directedTrackerRow(188, ""),
	)
	for _, n := range []int{185, 186, 187} {
		store.NoteDirection(stagelabels.Key(ownerDirectionRepo, n), ownerDirectionAt, false)
	}
	verdict := func(number int, recorded time.Time) ghpkg.IssueClaim {
		return ghpkg.IssueClaim{Repo: ownerDirectionRepo, Issue: number, PRNumber: 900 + number, PRRepo: ownerDirectionRepo,
			MergedPR: true, MergedAt: ownerDirectionAt.Add(-72 * time.Hour), Source: ghpkg.ClaimSourceVerdict,
			FirstObservedAt: recorded, ObservedAt: recorded}
	}
	s.deps.IssueClaimed = func(repo string, number int) (ghpkg.IssueClaim, bool) {
		if repo != ownerDirectionRepo {
			return ghpkg.IssueClaim{}, false
		}
		switch number {
		case 185:
			return verdict(number, ownerDirectionAt.Add(-24*time.Hour)), true
		case 186:
			return verdict(number, ownerDirectionAt.Add(10*time.Minute)), true
		case 187:
			// An open PR opened before the direction is still on the issue.
			return ghpkg.IssueClaim{Repo: repo, Issue: number, PRNumber: 1087, PRRepo: repo, PROpenedAt: ownerDirectionAt.Add(-24 * time.Hour), ObservedAt: ownerDirectionAt}, true
		case 188:
			return verdict(number, ownerDirectionAt.Add(-24*time.Hour)), true
		}
		return ghpkg.IssueClaim{}, false
	}

	items, withheld := ownerDirectionLane(t, s)
	if it, ok := items[185]; !ok || it.OwnerDirection != direction {
		t.Fatalf("#185 (verdict older than the direction) must be offered with the direction; item=%+v withheld=%+v", it, withheld[185])
	}
	if _, ok := items[186]; ok || withheld[186].Reason != contributorAdmissionReasonMergedPRClaim {
		t.Fatalf("#186 (verdict recorded after the direction) must stay withheld as %s, got offered=%v reason=%q", contributorAdmissionReasonMergedPRClaim, ok, withheld[186].Reason)
	}
	if _, ok := items[187]; ok || withheld[187].Reason != contributorAdmissionReasonOpenPRClaim {
		t.Fatalf("#187 (an open PR is on it) must stay withheld as %s, got offered=%v reason=%q", contributorAdmissionReasonOpenPRClaim, ok, withheld[187].Reason)
	}
	if _, ok := items[188]; ok {
		t.Fatal("#188 has no direction: the tracker and its merged claim keep it withheld")
	}
}

// A no_work_needed verdict the hub recorded before the direction does not
// withhold; one recorded after it does. The issue's updated_at predates both
// verdicts, so the hub's own "activity voids the verdict" rule is not what
// decides either row.
func TestScannerLaneDirectionOutranksOnlyOlderNoWorkVerdicts(t *testing.T) {
	const direction = "do the migration now"
	older, newer := directedTrackerRow(192, direction), directedTrackerRow(193, direction)
	now := time.Now()
	directionAt := now.Add(-30 * time.Minute)
	for _, row := range []map[string]any{older, newer} {
		row["updated_at"] = now.Add(-3 * time.Hour).UTC().Format(time.RFC3339)
	}
	s, store := ownerDirectionLaneServer(t, older, newer)
	store.NoteDirection(stagelabels.Key(ownerDirectionRepo, 192), directionAt, false)
	store.NoteDirection(stagelabels.Key(ownerDirectionRepo, 193), directionAt, false)
	hub := s.laneAdmissionHub()
	if hub == nil {
		t.Fatal("the lane has no admission hub")
	}
	hub.completedMu.Lock()
	hub.noWorkVerdicts[noPRKey(ownerDirectionRepo, 192)] = noWorkVerdictRecord{RecordedAt: now.Add(-2 * time.Hour), Reporter: "bob", Reason: "already merged"}
	hub.noWorkVerdicts[noPRKey(ownerDirectionRepo, 193)] = noWorkVerdictRecord{RecordedAt: now.Add(-5 * time.Minute), Reporter: "bob", Reason: "nothing left after the direction"}
	hub.completedMu.Unlock()

	items, withheld := ownerDirectionLane(t, s)
	if _, ok := items[192]; !ok {
		t.Fatalf("#192: a verdict older than the direction must not withhold it; withheld=%+v", withheld[192])
	}
	if _, ok := items[193]; ok || withheld[193].Reason != withheldReasonNoWorkNeeded {
		t.Fatalf("#193: a verdict recorded after the direction must withhold it as %s, got offered=%v reason=%q", withheldReasonNoWorkNeeded, ok, withheld[193].Reason)
	}
	if hub.noWorkVerdictPredatesDirection(noPRKey(ownerDirectionRepo, 192), time.Time{}) {
		t.Fatal("with no direction no verdict predates it")
	}
	if hub.noWorkVerdictPredatesDirection(noPRKey(ownerDirectionRepo, 999), directionAt) {
		t.Fatal("an issue with no verdict has none to set aside")
	}
	var nilHub *ContributeWSHub
	if nilHub.noWorkVerdictPredatesDirection("k", directionAt) || !nilHub.standingDirectionAt(ownerDirectionRepo, 192).IsZero() {
		t.Fatal("a nil hub knows no verdict and no direction")
	}
}

// The churn hold asks a maintainer what is left; a standing direction is the
// answer for the pull requests that came before it. A churned issue with a
// later direction is offered, one without a direction stays held, and one
// that churned again through pull requests opened after the direction is
// held again.
func TestScannerLaneDirectionAnswersOnlyTheChurnBeforeIt(t *testing.T) {
	directed, plain, again := directedTrackerRow(194, "finish the last slice"), directedTrackerRow(195, ""), directedTrackerRow(196, "finish the last slice")
	plain["is_tracker"] = false
	s, store := ownerDirectionLaneServer(t, directed, plain, again)
	store.NoteDirection(stagelabels.Key(ownerDirectionRepo, 194), ownerDirectionAt, false)
	store.NoteDirection(stagelabels.Key(ownerDirectionRepo, 196), ownerDirectionAt, false)
	s.deps.IssueChurn = func(repo string, number int) (ghpkg.IssueChurn, bool) {
		if repo != ownerDirectionRepo {
			return ghpkg.IssueChurn{}, false
		}
		opened := ownerDirectionAt.Add(-48 * time.Hour)
		state := ghpkg.PRStateMerged
		if number == 196 {
			// Two attempts opened after the direction and closed unmerged.
			opened, state = ownerDirectionAt.Add(time.Hour), ghpkg.PRStateClosed
		}
		records := []ghpkg.IssuePRRecord{
			{Repo: repo, Issue: number, PRNumber: 701, PRRepo: repo, State: state, PROpenedAt: opened},
			{Repo: repo, Issue: number, PRNumber: 702, PRRepo: repo, State: state, PROpenedAt: opened},
		}
		if number == 196 {
			return ghpkg.IssueChurn{Repo: repo, Issue: number, ClosedUnmerged: records}, true
		}
		return ghpkg.IssueChurn{Repo: repo, Issue: number, Merged: records}, true
	}

	items, withheld := ownerDirectionLane(t, s)
	if _, ok := items[194]; !ok {
		t.Fatalf("#194: the direction answers the churn before it; withheld=%+v", withheld[194])
	}
	if _, ok := items[195]; ok || withheld[195].Reason != contributorAdmissionReasonIssueChurn {
		t.Fatalf("#195: without a direction the churn hold stands, got offered=%v reason=%q", ok, withheld[195].Reason)
	}
	if _, ok := items[196]; ok || withheld[196].Reason != contributorAdmissionReasonIssueChurn {
		t.Fatalf("#196: churn after the direction holds the issue again, got offered=%v reason=%q", ok, withheld[196].Reason)
	}
}

func TestStandingDirectionAtReadsTheStageRecord(t *testing.T) {
	s, store := ownerDirectionLaneServer(t)
	hub := s.laneAdmissionHub()
	key := stagelabels.Key(ownerDirectionRepo, 160)
	if !hub.standingDirectionAt(ownerDirectionRepo, 160).IsZero() {
		t.Fatal("no record: no direction")
	}
	store.NoteDirection(key, ownerDirectionAt, false)
	if got := hub.standingDirectionAt(ownerDirectionRepo, 160); !got.Equal(ownerDirectionAt) {
		t.Fatalf("standing direction = %v, want %v", got, ownerDirectionAt)
	}
	if !hub.standingDirectionAt(ownerDirectionRepo, 0).IsZero() || !hub.standingDirectionAt("", 160).IsZero() {
		t.Fatal("an item with no number or no repository has no direction")
	}
	store.NoteDirection(key, ownerDirectionAt, true)
	if !hub.standingDirectionAt(ownerDirectionRepo, 160).IsZero() {
		t.Fatal("an answered direction no longer stands")
	}
}

func TestClaimPredatesDirection(t *testing.T) {
	older, newer := ownerDirectionAt.Add(-time.Hour), ownerDirectionAt.Add(time.Hour)
	cases := []struct {
		name  string
		claim ghpkg.IssueClaim
		at    time.Time
		want  bool
	}{
		{"merged PR opened before the direction", ghpkg.IssueClaim{MergedPR: true, PROpenedAt: older}, ownerDirectionAt, true},
		{"merged PR opened after the direction", ghpkg.IssueClaim{MergedPR: true, PROpenedAt: newer}, ownerDirectionAt, false},
		{"open PR opened before the direction still withholds", ghpkg.IssueClaim{PROpenedAt: older}, ownerDirectionAt, false},
		{"no direction", ghpkg.IssueClaim{MergedPR: true, PROpenedAt: older}, time.Time{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := claimPredatesDirection(tc.claim, tc.at); got != tc.want {
				t.Fatalf("claimPredatesDirection = %v, want %v", got, tc.want)
			}
		})
	}
}

// The board row of a directed tracker says why it is actionable; ordinary
// actionable work and a pull request keep their captions.
func TestStageTrackerCaptionNamesTheOwnerDirection(t *testing.T) {
	directed := stageengine.DeriveIssue(stageengine.Facts{
		Ref:   stageengine.Ref{Owner: "hivecommons", Repo: "quorum-companion", Number: 160, Kind: stagelabels.IssueItem},
		Open:  true,
		Issue: &stageengine.IssueFacts{Bucket: stageengine.BucketActionable, RemainderCovered: true, StandingDirection: true},
	})
	if directed.Stage != stagelabels.Actionable {
		t.Fatalf("stage = %v, want 010", directed.Stage)
	}
	caption, actor := stageTrackerCaption(directed.Stage, directed.Reason, "dana", "issue", false, stagelabels.Record{}, false, 0, "")
	if caption != stageTrackerOwnerDirectionCaption || actor != "scanner" {
		t.Fatalf("caption = %q actor = %q, want the owner-direction caption for the scanner", caption, actor)
	}
	plain, _ := stageTrackerCaption(stagelabels.Actionable, "actionable", "dana", "issue", false, stagelabels.Record{}, false, 0, "")
	if plain == stageTrackerOwnerDirectionCaption || !strings.HasPrefix(plain, "Triaged and eligible") {
		t.Fatalf("ordinary actionable caption = %q", plain)
	}
	onPR, _ := stageTrackerCaption(stagelabels.Actionable, directed.Reason, "dana", "pr", false, stagelabels.Record{}, false, 0, "")
	if onPR == stageTrackerOwnerDirectionCaption {
		t.Fatal("the owner-direction caption is an issue caption")
	}
}

// The assignment path applies the same rule as the lane: a directed tracker
// is assigned with the direction in the prompt, an undirected one is not.
func TestSelectTaskAssignsDirectedTrackerWithTheDirection(t *testing.T) {
	const direction = "ship the remaining follow-ups in one PR"
	hub, s := scannerClankerHub(t, nil)
	store := stagelabels.NewStore("", nil)
	s.stageStore = store
	setMultiRepoStatus(s, map[string][]map[string]any{ownerDirectionRepo: {directedTrackerRow(160, direction)}})

	if msg := hub.selectTask(scannerClankerConn()); msg != nil && msg.Type == "task_assign" {
		t.Fatalf("before the stage sweep books the direction the tracker rule still holds it, got %+v", msg)
	}
	store.NoteDirection(stagelabels.Key(ownerDirectionRepo, 160), ownerDirectionAt, false)
	msg := hub.selectTask(scannerClankerConn())
	if msg == nil || msg.Type != "task_assign" || msg.Number != 160 {
		t.Fatalf("the directed tracker must be assigned, got %+v", msg)
	}
	if !strings.Contains(msg.Prompt, direction) {
		t.Fatalf("the assigned prompt must carry the direction:\n%s", msg.Prompt)
	}
}
