package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	standbypkg "github.com/hivecommons/hive/pkg/standby"
)

// hivecommons/hive#26157: one issue, one worker, whichever way it was taken.
// Measured 2026-12-22: four issues were each worked twice, by a relay that
// task selection assigned and by a second session of the same login that
// claimed on the role-work lane, because neither path read the other.

const (
	oneWorkerRepo = "myorg/repo1"
	oneWorkerFarm = "alice"
	// The race test delays selection by 0..oneWorkerRaceStagger-1 steps of
	// oneWorkerRaceYields scheduler yields each.
	oneWorkerRaceStagger = 8
	oneWorkerRaceYields  = 400
)

func TestFilterCloseIncapableRoleWorkUsesAdmissionClassification(t *testing.T) {
	hub := &ContributeWSHub{closeCapabilities: map[string]closeCapabilityObservation{
		closeCapabilityKey("acme/widgets", "alice"): {verified: time.Now()},
	}}
	items := []clankerRoleWorkItem{
		{Repo: "acme/widgets", Number: 1, priorityLabels: []string{ghpkg.AlreadyDoneLabel}},
		{
			Repo: "acme/widgets", Number: 2,
			OwnerDirection: "finish the remaining work",
			priorityLabels: []string{ghpkg.AlreadyDoneLabel},
		},
	}
	kept, withheld := filterCloseIncapableRoleWork(hub, "alice", items, nil)
	if len(kept) != 1 || kept[0].Number != 2 {
		t.Fatalf("kept = %+v, want only ordinary item 2", kept)
	}
	if len(withheld) != 1 || withheld[0].Number != 1 || withheld[0].Reason != withheldReasonClosePermission {
		t.Fatalf("withheld = %+v, want close_permission for item 1", withheld)
	}
}

func oneWorkerIssue(number int) map[string]any {
	return map[string]any{
		"number": float64(number), "title": fmt.Sprintf("ordinary bug %d", number), "author": "bob",
		"url":    fmt.Sprintf("https://github.com/%s/issues/%d", oneWorkerRepo, number),
		"labels": []any{"stage/010-actionable"},
	}
}

// oneWorkerServer is a server with a granted scanner farm login, a real hub
// wired as the server's own, and the given issues in the scanner lane.
func oneWorkerServer(t *testing.T, numbers ...int) (*Server, *ContributeWSHub) {
	t.Helper()
	issues := make([]map[string]any, 0, len(numbers))
	for _, n := range numbers {
		issues = append(issues, oneWorkerIssue(n))
	}
	s := roleWorkTestServer(t, issues...)
	hub := NewContributeWSHub(s.logger, s)
	t.Cleanup(hub.Close)
	s.contributeHub = hub
	return s, hub
}

// oneWorkerRelay registers a relay connection of login under connID.
func oneWorkerRelay(hub *ContributeWSHub, login, connID string) *ContributorConnection {
	c := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: login, ContributorID: "c-" + login, TrustTier: "contributor"},
		connID:   connID,
		lastPong: time.Now(),
	}
	hub.mu.Lock()
	hub.connections[connID] = c
	hub.mu.Unlock()
	return c
}

func oneWorkerLaneClaim(t *testing.T, s *Server, instance string, number int) (int, map[string]any) {
	t.Helper()
	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", oneWorkerFarm,
		map[string]any{"role": "scanner", "repo": oneWorkerRepo, "number": number, "instance": instance})
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode claim answer: %v (body %s)", err, rec.Body.String())
	}
	return rec.Code, body
}

func oneWorkerLane(t *testing.T, s *Server) clankerRoleWorkResponse {
	t.Helper()
	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=scanner", oneWorkerFarm)
	if rec.Code != http.StatusOK {
		t.Fatalf("lane listing = %d %s", rec.Code, rec.Body.String())
	}
	var resp clankerRoleWorkResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode lane: %v", err)
	}
	return resp
}

// relayHoldsIssue reports whether c's current task is repo#number.
func relayHoldsIssue(c *ContributorConnection, number int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.currentTask != nil && c.currentTask.Number == number
}

// A lane claim on an issue makes task selection skip it and hand out the next
// issue, for a relay of another login and for a relay of the SAME login, and
// the Ready-work queue withholds it as in flight, naming the lane holder.
func TestOneIssueOneWorker_LaneClaimMakesSelectionSkipToTheNextIssue(t *testing.T) {
	s, hub := oneWorkerServer(t, 1, 2, 3)
	if code, body := oneWorkerLaneClaim(t, s, "farm-w1", 1); code != http.StatusOK || body["status"] != "claimed" {
		t.Fatalf("lane claim on #1 = %d %v, want claimed", code, body)
	}

	other := oneWorkerRelay(hub, "worker", "conn-worker")
	msg := hub.selectTask(other)
	if msg == nil || msg.Type != "task_assign" || msg.Number != 2 {
		t.Fatalf("relay of another login was handed %+v, want #2 (the next issue nobody holds)", msg)
	}
	// The same login is a second worker, not the holder: it is skipped past
	// #1 too.
	same := oneWorkerRelay(hub, oneWorkerFarm, "conn-alice")
	msg = hub.selectTask(same)
	if msg == nil || msg.Type != "task_assign" || msg.Number != 3 {
		t.Fatalf("relay of the lane holder's own login was handed %+v, want #3", msg)
	}
	// Nothing is left: the lane-held issue is counted as in flight, not
	// handed out.
	third := oneWorkerRelay(hub, "third", "conn-third")
	msg = hub.selectTask(third)
	if msg == nil || msg.Type != "task_unavailable" || msg.Filtered[filterInFlight] == 0 {
		t.Fatalf("third relay got %+v, want task_unavailable counting the lane-held issue in_flight", msg)
	}
	if relayHoldsIssue(third, 1) {
		t.Fatal("the lane-held issue was committed to a relay")
	}

	snap := hub.admissionQueueSnapshot(readyQueueDefaultLimit, withheldAll)
	for _, item := range snap.queue {
		if item.Number == 1 {
			t.Fatalf("lane-held issue #1 is offered in the ready queue: %+v", snap.queue)
		}
	}
	row, ok := findWithheld(snap.withheld, oneWorkerRepo+"#1")
	if !ok || row.Reason != withheldReasonInFlight || !strings.Contains(row.Detail, issueHoldLaneClaim+"alice#farm-w1") {
		t.Fatalf("ready-queue withheld row for #1 = %+v (found %v), want in_flight naming the lane holder", row, ok)
	}
}

// A relay's live task on an issue makes a lane claim answer 409 held, naming
// the relay; the lane listing names the same holder on the issue's row; and
// another issue stays claimable.
func TestOneIssueOneWorker_RelayTaskRefusesLaneClaimByName(t *testing.T) {
	s, hub := oneWorkerServer(t, 1, 2)
	relay := oneWorkerRelay(hub, "worker", "conn-worker")
	msg := hub.selectTask(relay)
	if msg == nil || msg.Type != "task_assign" || msg.Number != 1 {
		t.Fatalf("relay was handed %+v, want #1", msg)
	}

	code, body := oneWorkerLaneClaim(t, s, "farm-w1", 1)
	if code != http.StatusConflict || body["status"] != "held" {
		t.Fatalf("lane claim on the relay's issue = %d %v, want 409 held", code, body)
	}
	if body["held_by"] != "worker#conn-worker" {
		t.Fatalf("held_by = %v, want the relay (worker#conn-worker)", body["held_by"])
	}
	if reason, _ := body["reason"].(string); !strings.Contains(reason, "task selection") || !strings.Contains(reason, "worker#conn-worker") {
		t.Fatalf("held reason = %q, want it to name the relay and task selection", reason)
	}
	if _, live := s.clankerLaneClaims().liveClaim("scanner", oneWorkerRepo, 1); live {
		t.Fatal("a refused lane claim was written to the ledger")
	}

	resp := oneWorkerLane(t, s)
	for _, item := range resp.Items {
		if item.Number == 1 {
			t.Fatalf("the relay's issue is offered in the lane: %+v", item)
		}
	}
	row, ok := roleWorkWithheldByNumber(resp)[1]
	if !ok || row.Reason != withheldReasonInFlight || row.ClaimedBy != "worker#conn-worker" {
		t.Fatalf("lane row for #1 = %+v (found %v), want in_flight with claimed_by the relay", row, ok)
	}

	if code, body := oneWorkerLaneClaim(t, s, "farm-w1", 2); code != http.StatusOK || body["status"] != "claimed" {
		t.Fatalf("lane claim on the free issue #2 = %d %v, want claimed", code, body)
	}
}

// The lane's own decision under the exclusion lock: a relay that took the
// issue after the claim's admission read (here: during the claim's forge
// read) still refuses the claim, by name.
func TestOneIssueOneWorker_RelayCommittedAfterAdmissionStillRefusesTheClaim(t *testing.T) {
	s, hub := oneWorkerServer(t, 1)
	relay := oneWorkerRelay(hub, "worker", "conn-worker")
	s.clankerLaneClaims().issueDispatchGate = func(context.Context, string, int) (string, error) {
		relay.mu.Lock()
		relay.currentTask = &WSTaskAssign{TaskID: "ct-late", Kind: "issue", Repo: oneWorkerRepo, Number: 1}
		relay.lastLeaseRenew = time.Now()
		relay.mu.Unlock()
		return "", nil
	}
	code, body := oneWorkerLaneClaim(t, s, "farm-w1", 1)
	if code != http.StatusConflict || body["status"] != "held" || body["held_by"] != "worker#conn-worker" {
		t.Fatalf("claim racing a relay commit = %d %v, want 409 held by the relay", code, body)
	}
	if reason, _ := body["reason"].(string); !strings.Contains(reason, "task selection") {
		t.Fatalf("held reason = %q, want it to say the relay works it from task selection", reason)
	}
	if _, live := s.clankerLaneClaims().liveClaim("scanner", oneWorkerRepo, 1); live {
		t.Fatal("the lane claim was written although a relay holds the issue")
	}
}

// Selection's own decision under the exclusion lock: a lane claim that lands
// after the candidate scan (here: during selection's live gate) wins, nothing
// is committed for that issue, and the same ready hands out the next one.
func TestOneIssueOneWorker_LaneClaimAfterTheScanWinsAndSelectionRescans(t *testing.T) {
	s, hub := oneWorkerServer(t, 1, 2)
	relay := oneWorkerRelay(hub, "worker", "conn-worker")
	claimed := false
	hub.assignGate = func(_ context.Context, repo string, number int) (ghpkg.IssueAssignGate, error) {
		if number == 1 && !claimed {
			claimed = true
			if _, status, _ := s.clankerLaneClaims().Claim("scanner", repo, 1, string(clankerLaneIssues), "alice#farm-w1"); status != "claimed" {
				t.Errorf("lane claim during the live gate = %q, want claimed", status)
			}
		}
		return ghpkg.IssueAssignGate{}, nil
	}
	msg := hub.selectTask(relay)
	if !claimed {
		t.Fatal("the live gate never read #1: the test did not reach the commit")
	}
	if msg == nil || msg.Type != "task_assign" || msg.Number != 2 {
		t.Fatalf("relay was handed %+v, want #2 after the lane took #1 at commit", msg)
	}
	if claim, live := s.clankerLaneClaims().liveClaim("scanner", oneWorkerRepo, 1); !live || claim.Holder != "alice#farm-w1" {
		t.Fatalf("lane claim on #1 = %+v (live %v), want the farm worker's", claim, live)
	}
}

// When the rescans are spent the relay is told there is no matching work,
// counted as in flight; before that the issue is remembered and the scan runs
// again.
func TestOneIssueOneWorker_HeldAtCommitRetriesThenGivesUp(t *testing.T) {
	_, hub := oneWorkerServer(t, 1)
	holder := clankerLaneClaim{Role: "scanner", Holder: "alice#farm-w1"}
	pass := &selectPassState{}
	if msg := hub.issueLaneHeldAtCommit(nil, pass, oneWorkerRepo, 1, oneWorkerRepo+"#1", holder); msg != nil {
		t.Fatalf("first refusal answered %+v, want a rescan (nil)", msg)
	}
	if !pass.retry || pass.refusedAtCommit[oneWorkerRepo+"#1"] != laneIssueHoldName(holder) {
		t.Fatalf("pass = %+v, want the issue remembered and a retry", pass)
	}
	spent := &selectPassState{refusedAtCommit: map[string]string{}}
	for i := 0; i < maxRefusedAtCommitRetries; i++ {
		spent.refusedAtCommit[fmt.Sprintf("k%d", i)] = "x"
	}
	msg := hub.issueLaneHeldAtCommit(nil, spent, oneWorkerRepo, 1, oneWorkerRepo+"#1", holder)
	if msg == nil || msg.Type != "task_unavailable" || msg.Filtered[filterInFlight] != 1 || spent.retry {
		t.Fatalf("spent pass answered %+v (retry %v), want task_unavailable in_flight and no retry", msg, spent.retry)
	}
}

// A lane claim and a selection of the same issue at the same instant end with
// exactly one holder, every round.
func TestOneIssueOneWorker_SameInstantClaimAndSelectionHaveOneHolder(t *testing.T) {
	const rounds = 120
	s, hub := oneWorkerServer(t)
	laneWins, relayWins := 0, 0
	for round := 1; round <= rounds; round++ {
		number := 1000 + round
		setStatusIssues(s, oneWorkerIssue(number))
		relay := oneWorkerRelay(hub, fmt.Sprintf("worker%d", round), fmt.Sprintf("conn-%d", round))
		var (
			wg       sync.WaitGroup
			start    = make(chan struct{})
			laneCode int
			laneBody map[string]any
			msg      *WSMessage
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			laneCode, laneBody = oneWorkerLaneClaim(t, s, fmt.Sprintf("farm-w%d", round), number)
		}()
		go func() {
			defer wg.Done()
			<-start
			// The claim travels through the HTTP handler and its admission
			// read, so the bare selection is staggered across that window:
			// the rounds then cover both orders and the overlap between.
			// Yields, not a sleep: the stagger only has to vary the order.
			for i := 0; i < (round%oneWorkerRaceStagger)*oneWorkerRaceYields; i++ {
				runtime.Gosched()
			}
			msg = hub.selectTask(relay)
		}()
		close(start)
		wg.Wait()

		laneHolds := laneCode == http.StatusOK && laneBody["status"] == "claimed"
		relayHolds := msg != nil && msg.Type == "task_assign" && msg.Number == number
		if relayHolds != relayHoldsIssue(relay, number) {
			t.Fatalf("round %d: the relay's answer (%+v) and its current task disagree", round, msg)
		}
		_, laneLive := s.clankerLaneClaims().liveClaim("scanner", oneWorkerRepo, number)
		if laneHolds != laneLive {
			t.Fatalf("round %d: the claim answer (%d %v) and the ledger (live %v) disagree", round, laneCode, laneBody, laneLive)
		}
		if laneHolds == relayHolds {
			t.Fatalf("round %d: lane holds=%v (%d %v), relay holds=%v (%+v): want exactly one holder",
				round, laneHolds, laneCode, laneBody, relayHolds, msg)
		}
		if laneHolds {
			laneWins++
		} else {
			relayWins++
			if laneBody["status"] != "held" {
				t.Fatalf("round %d: the losing lane claim answered %v, want held", round, laneBody)
			}
		}
	}
	t.Logf("lane won %d, relay won %d of %d rounds", laneWins, relayWins, rounds)
}

// A lane claim on an issue is decided by the listing's own admission ladder:
// an issue an open pull request covers, a tracker and an operator-held issue
// are refused with the listing's reason, and an offerable issue is claimed.
func TestOneIssueOneWorker_ClaimRefusedWhenTheListingWithholdsTheIssue(t *testing.T) {
	s := roleWorkWithheldTestServer(t)
	s.deps.Config.Hub.ContributeQueueHold = []string{"hivecommons/buzzsaw#14"}
	claim := func(repo string, number int) (int, map[string]any) {
		rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", oneWorkerFarm,
			map[string]any{"role": "scanner", "repo": repo, "number": number, "instance": "farm-w1"})
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return rec.Code, body
	}
	for _, tc := range []struct {
		repo   string
		number int
		reason string
	}{
		{"myorg/repo1", 2, contributorAdmissionReasonOpenPRClaim},
		{"myorg/repo1", 3, withheldReasonTracker},
		{"hivecommons/buzzsaw", 14, filterOperatorHold},
	} {
		code, body := claim(tc.repo, tc.number)
		if code != http.StatusConflict || body["status"] != "not_in_lane" || body["withheld_reason"] != tc.reason {
			t.Fatalf("claim on %s#%d = %d %v, want 409 not_in_lane withheld_reason %s", tc.repo, tc.number, code, body, tc.reason)
		}
		row, ok := body["withheld"].(map[string]any)
		if !ok || row["reason"] != tc.reason {
			t.Fatalf("claim on %s#%d carries withheld row %v, want the listing's row", tc.repo, tc.number, body["withheld"])
		}
		if _, live := s.clankerLaneClaims().liveClaim("scanner", tc.repo, tc.number); live {
			t.Fatalf("withheld %s#%d was claimed", tc.repo, tc.number)
		}
	}
	// The covering pull request is named, as the listing names it.
	_, covered := claim("myorg/repo1", 2)
	if row, _ := covered["withheld"].(map[string]any); row["claim_url"] == "" || row["claim_url"] == nil {
		t.Fatalf("covered issue's refusal does not name the pull request: %v", covered)
	}

	s.deps.Config.Hub.ContributeQueueHold = nil
	if code, body := claim("hivecommons/buzzsaw", 14); code != http.StatusOK || body["status"] != "claimed" {
		t.Fatalf("claim on the offerable issue = %d %v, want claimed", code, body)
	}
}

// The last-moment forge read: an open pull request that closes the issue
// refuses the claim although the hive's snapshot does not know it yet, and
// the listing then withholds the issue; a failed read admits; and the
// holder's own renewal is never judged by it.
func TestOneIssueOneWorker_LiveCoverReadRefusesTheClaim(t *testing.T) {
	s, _ := oneWorkerServer(t, 1, 2, 3)
	var asked []int
	s.clankerLaneClaims().issueDispatchGate = func(_ context.Context, repo string, number int) (string, error) {
		if repo != oneWorkerRepo {
			t.Errorf("gate asked for %q, want the canonical repository", repo)
		}
		asked = append(asked, number)
		switch number {
		case 1:
			return ghpkg.ClaimBlockReasonOpenPRPrefix + "77", nil
		case 2:
			return "", errors.New("forge unavailable")
		}
		return "", nil
	}

	code, body := oneWorkerLaneClaim(t, s, "farm-w1", 1)
	if code != http.StatusConflict || body["status"] != "not_in_lane" || body["withheld_reason"] != contributorAdmissionReasonOpenPRLinked {
		t.Fatalf("claim on the covered issue = %d %v, want 409 not_in_lane open_pr_linked", code, body)
	}
	if reason, _ := body["reason"].(string); !strings.Contains(reason, "#77") {
		t.Fatalf("refusal reason = %q, want it to name the covering pull request", reason)
	}
	if _, live := s.clankerLaneClaims().liveClaim("scanner", oneWorkerRepo, 1); live {
		t.Fatal("the covered issue was claimed")
	}
	// The refusal is remembered: the listing withholds the issue, and the
	// next claim is refused by the ladder without another forge read.
	s.laneSnapshots().invalidate()
	if row, ok := roleWorkWithheldByNumber(oneWorkerLane(t, s))[1]; !ok || row.Reason != withheldReasonLiveGate {
		t.Fatalf("lane row for the covered issue = %+v (found %v), want withheld live_gate", row, ok)
	}
	if code, body := oneWorkerLaneClaim(t, s, "farm-w2", 1); code != http.StatusConflict || body["withheld_reason"] != withheldReasonLiveGate {
		t.Fatalf("second claim on the covered issue = %d %v, want 409 live_gate", code, body)
	}
	if len(asked) != 1 {
		t.Fatalf("forge reads = %v, want one for the covered issue", asked)
	}

	// A failed read is not a refusal.
	if code, body := oneWorkerLaneClaim(t, s, "farm-w1", 2); code != http.StatusOK || body["status"] != "claimed" {
		t.Fatalf("claim with the forge unreadable = %d %v, want claimed", code, body)
	}

	// The holder re-claiming its own item renews; it is not judged again.
	if code, body := oneWorkerLaneClaim(t, s, "farm-w3", 3); code != http.StatusOK || body["status"] != "claimed" {
		t.Fatalf("claim on #3 = %d %v, want claimed", code, body)
	}
	before := len(asked)
	s.clankerLaneClaims().issueDispatchGate = func(context.Context, string, int) (string, error) {
		asked = append(asked, -1)
		return ghpkg.ClaimBlockReasonOpenPRPrefix + "88", nil
	}
	if code, body := oneWorkerLaneClaim(t, s, "farm-w3", 3); code != http.StatusOK || body["status"] != "renewed" {
		t.Fatalf("own re-claim = %d %v, want renewed (the open pull request is the holder's own)", code, body)
	}
	if len(asked) != before {
		t.Fatal("the holder's renewal ran the live cover read")
	}
}

// Two repositories that share a short name are judged by their own issues:
// a tracker numbered like the claimed issue in the other organisation's
// repository does not refuse the claim, and a bare repository name still
// resolves.
func TestOneIssueOneWorker_ClaimIsJudgedByItsOwnRepository(t *testing.T) {
	s, _ := oneWorkerServer(t)
	tracker := oneWorkerIssue(5)
	tracker["is_tracker"] = true
	s.statusMu.Lock()
	s.status = &StatusPayload{Repos: []FrontendRepo{
		{Name: "repo1", Full: "otherorg/repo1", ActionableIssues: []any{tracker}},
		{Name: "repo1", Full: oneWorkerRepo, ActionableIssues: []any{oneWorkerIssue(5)}},
		{Name: "solo", Full: "myorg/solo", ActionableIssues: []any{tracker}},
	}}
	s.statusMu.Unlock()

	if refusal := s.issueLaneClaimAdmission(context.Background(), "scanner", oneWorkerRepo, 5, "alice#farm-w1"); refusal != nil {
		t.Fatalf("claim on %s#5 was judged by another repository's issue: %+v", oneWorkerRepo, refusal.withheld)
	}
	refusal := s.issueLaneClaimAdmission(context.Background(), "scanner", "otherorg/repo1", 5, "alice#farm-w1")
	if refusal == nil || refusal.withheld == nil || refusal.withheld.Reason != withheldReasonTracker {
		t.Fatalf("claim on the tracker otherorg/repo1#5 = %+v, want withheld as a tracker", refusal)
	}
	// A bare name resolves by name.
	refusal = s.issueLaneClaimAdmission(context.Background(), "scanner", "solo", 5, "alice#farm-w1")
	if refusal == nil || refusal.withheld == nil || refusal.withheld.Reason != withheldReasonTracker || refusal.withheld.Repo != "myorg/solo" {
		t.Fatalf("claim by bare repository name = %+v, want the tracker in myorg/solo", refusal)
	}
	// An item that is not an actionable issue (a rework pull request) is not
	// the ladder's to judge.
	if refusal := s.issueLaneClaimAdmission(context.Background(), "scanner", oneWorkerRepo, 999, "alice#farm-w1"); refusal != nil {
		t.Fatalf("an item that is not an actionable issue was refused: %+v", refusal)
	}
}

// A lane claim that lapsed holds nothing: selection hands the issue out.
func TestOneIssueOneWorker_LapsedLaneClaimDoesNotBlockSelection(t *testing.T) {
	s, hub := oneWorkerServer(t, 1)
	store := s.clankerLaneClaims()
	now := time.Now()
	store.now = func() time.Time { return now }
	if code, body := oneWorkerLaneClaim(t, s, "farm-w1", 1); code != http.StatusOK || body["status"] != "claimed" {
		t.Fatalf("lane claim = %d %v", code, body)
	}
	relay := oneWorkerRelay(hub, "worker", "conn-worker")
	if msg := hub.selectTask(relay); msg == nil || msg.Type != "task_unavailable" {
		t.Fatalf("selection beside a live lane claim = %+v, want task_unavailable", msg)
	}
	if got := hub.laneIssueHolds(s.status.Repos); got[oneWorkerRepo+"#1"] != issueHoldLaneClaim+"alice#farm-w1 (scanner lane)" {
		t.Fatalf("lane holds = %v, want #1 named by its holder", got)
	}

	now = now.Add(store.claimTTL() + time.Second)
	if got := hub.laneIssueHolds(s.status.Repos); len(got) != 0 {
		t.Fatalf("lane holds after the claim lapsed = %v, want none", got)
	}
	msg := hub.selectTask(relay)
	if msg == nil || msg.Type != "task_assign" || msg.Number != 1 {
		t.Fatalf("selection after the lane claim lapsed = %+v, want #1", msg)
	}
}

// A relay that is gone holds nothing: once its connection and its lease are
// gone the issue is claimable. While only its resumable lease remains the
// listing shows the issue in flight, so the claim is refused as withheld (the
// claim never grants what the listing withholds), not as held by a relay.
func TestOneIssueOneWorker_DeadRelayDoesNotBlockALaneClaim(t *testing.T) {
	s, hub := oneWorkerServer(t, 1)
	relay := oneWorkerRelay(hub, "worker", "conn-worker")
	msg := hub.selectTask(relay)
	if msg == nil || msg.Type != "task_assign" || msg.Number != 1 {
		t.Fatalf("relay was handed %+v, want #1", msg)
	}
	if code, body := oneWorkerLaneClaim(t, s, "farm-w1", 1); code != http.StatusConflict || body["status"] != "held" {
		t.Fatalf("claim beside the live relay = %d %v, want 409 held", code, body)
	}

	// The socket is gone; the lease it left is still resumable.
	hub.mu.Lock()
	delete(hub.connections, "conn-worker")
	hub.mu.Unlock()
	if _, held := hub.relayIssueHolder(oneWorkerRepo, 1); held {
		t.Fatal("a disconnected relay is still reported as the holder")
	}
	code, body := oneWorkerLaneClaim(t, s, "farm-w1", 1)
	if code != http.StatusConflict || body["status"] != "not_in_lane" || body["withheld_reason"] != withheldReasonInFlight {
		t.Fatalf("claim while the relay's lease is resumable = %d %v, want 409 not_in_lane in_flight", code, body)
	}

	// The lease is gone too: nothing holds the issue.
	hub.revokeLease(identityOf(relay), msg.TaskID)
	if code, body := oneWorkerLaneClaim(t, s, "farm-w1", 1); code != http.StatusOK || body["status"] != "claimed" {
		t.Fatalf("claim after the relay and its lease are gone = %d %v, want claimed", code, body)
	}
}

// The listing names the relay on an issue the snapshot still offers (the relay
// took it after the snapshot was built), keeps a live ledger holder, replaces
// a lapsed one, and leaves pull request rows and unheld issues alone.
func TestOneIssueOneWorker_ListingNamesTheRelayOnAStaleOfferedRow(t *testing.T) {
	s, hub := oneWorkerServer(t, 1, 2, 3)
	relay := oneWorkerRelay(hub, "worker", "conn-worker")
	renewed := time.Now()
	relay.mu.Lock()
	relay.session = "s1"
	relay.currentTask = &WSTaskAssign{TaskID: "ct-1", Kind: "issue", Repo: oneWorkerRepo, Number: 1, BundleKeys: []string{oneWorkerRepo + "#2"}}
	relay.lastLeaseRenew = renewed
	relay.mu.Unlock()

	live := time.Now().Add(time.Hour)
	items := []clankerRoleWorkItem{
		{Source: clankerLaneSourceIssue, Repo: oneWorkerRepo, Number: 1},
		{Source: clankerLaneSourceIssue, Repo: oneWorkerRepo, Number: 2, ClaimedBy: "alice#farm-w9", ClaimExpiresAt: live},
		{Source: clankerLaneSourceIssue, Repo: oneWorkerRepo, Number: 3},
		{Source: clankerLaneSourceRework, Repo: oneWorkerRepo, Number: 1},
		{Source: clankerLaneSourceIssue, Repo: "repo1", Number: 1, ClaimedBy: "alice#old", ClaimExpiresAt: time.Now().Add(-time.Minute)},
	}
	withheld := []clankerRoleWorkWithheld{
		{Repo: oneWorkerRepo, Number: 1, Reason: withheldReasonInFlight},
		{Repo: oneWorkerRepo, Number: 2, Reason: withheldReasonCooldown},
		{Repo: oneWorkerRepo, Number: 2, Reason: withheldReasonInFlight, ClaimedBy: "someone"},
	}
	s.markRelayIssueHolders(items, withheld)

	// The session names the instance when the relay has one.
	if items[0].ClaimedBy != "worker#s1" || !items[0].ClaimExpiresAt.Equal(renewed.Add(wsTaskTimeout)) {
		t.Fatalf("offered row of the relay's issue = %+v, want claimed_by worker#s1 until its lease lapses", items[0])
	}
	if items[1].ClaimedBy != "alice#farm-w9" || !items[1].ClaimExpiresAt.Equal(live) {
		t.Fatalf("a live ledger holder was overwritten: %+v", items[1])
	}
	if items[2].ClaimedBy != "" {
		t.Fatalf("an issue nobody holds was given a holder: %+v", items[2])
	}
	if items[3].ClaimedBy != "" {
		t.Fatalf("a pull request row was given the issue's holder: %+v", items[3])
	}
	// A short repository spelling resolves, and a lapsed record gives way.
	if items[4].ClaimedBy != "worker#s1" {
		t.Fatalf("lapsed ledger record on the relay's issue = %+v, want the relay", items[4])
	}
	if withheld[0].ClaimedBy != "worker#s1" {
		t.Fatalf("in-flight row = %+v, want claimed_by the relay", withheld[0])
	}
	if withheld[1].ClaimedBy != "" {
		t.Fatalf("a row withheld for another reason was given a holder: %+v", withheld[1])
	}
	if withheld[2].ClaimedBy != "someone" {
		t.Fatalf("a named in-flight holder was overwritten: %+v", withheld[2])
	}

	// No relay on anything: nothing is written.
	relay.mu.Lock()
	relay.currentTask = nil
	relay.mu.Unlock()
	clean := []clankerRoleWorkItem{{Source: clankerLaneSourceIssue, Repo: oneWorkerRepo, Number: 1}}
	s.markRelayIssueHolders(clean, nil)
	if clean[0].ClaimedBy != "" {
		t.Fatalf("an idle relay was named as a holder: %+v", clean[0])
	}
}

// The edges of the two reads: no hub, no number, external work.
func TestOneIssueOneWorker_NothingToCollideWith(t *testing.T) {
	var nilHub *ContributeWSHub
	if _, held := nilHub.relayIssueHolder(oneWorkerRepo, 1); held {
		t.Fatal("a nil hub reported a holder")
	}
	if got := nilHub.relayIssueHolders(); got != nil {
		t.Fatalf("a nil hub listed holders: %v", got)
	}
	unlock, holder := nilHub.lockIssueForRelay(oneWorkerRepo, 1)
	unlock()
	if holder != nil {
		t.Fatal("a nil hub reported a lane holder")
	}

	s, hub := oneWorkerServer(t, 1)
	if _, held := hub.relayIssueHolder(oneWorkerRepo, 0); held {
		t.Fatal("an item with no number reported a holder")
	}
	if _, held := hub.relayIssueHolder(" ", 1); held {
		t.Fatal("an empty repository reported a holder")
	}
	// External work has no issue number: no lane to collide with, no lock.
	unlock, holder = hub.lockIssueForRelay(oneWorkerRepo, 0)
	if holder != nil {
		t.Fatal("external work reported a lane holder")
	}
	unlock()
	if !s.clankerLaneClaims().fixerExclusionMu.TryLock() {
		t.Fatal("external work took the exclusion lock")
	}
	s.clankerLaneClaims().fixerExclusionMu.Unlock()

	// A held issue: the holder is reported, and unlock releases exactly once.
	if _, status, _ := s.clankerLaneClaims().Claim("scanner", oneWorkerRepo, 1, string(clankerLaneIssues), "alice#farm-w1"); status != "claimed" {
		t.Fatalf("claim = %q", status)
	}
	unlock, holder = hub.lockIssueForRelay("repo1", 1)
	if holder == nil || holder.Holder != "alice#farm-w1" {
		t.Fatalf("lane holder = %+v, want the farm worker (short repository spelling)", holder)
	}
	if s.clankerLaneClaims().fixerExclusionMu.TryLock() {
		t.Fatal("the exclusion lock was not held while the relay decides")
	}
	unlock()
	unlock()
	if !s.clankerLaneClaims().fixerExclusionMu.TryLock() {
		t.Fatal("unlock did not release the exclusion lock")
	}
	s.clankerLaneClaims().fixerExclusionMu.Unlock()

	// A nil server answers nothing.
	var nilServer *Server
	if nilServer.issueLaneClaimAdmission(context.Background(), "scanner", oneWorkerRepo, 1, "alice") != nil {
		t.Fatal("a nil server refused a claim")
	}
	nilServer.markRelayIssueHolders([]clankerRoleWorkItem{{}}, nil)
}

// A standby dispatch is a relay assignment too: a lane-held issue is not
// handed to a standby contributor, and nothing is committed.
func TestOneIssueOneWorker_StandbyDispatchRespectsALaneClaim(t *testing.T) {
	s, hub := oneWorkerServer(t, 1)
	if _, status, _ := s.clankerLaneClaims().Claim("scanner", oneWorkerRepo, 1, string(clankerLaneIssues), "alice#farm-w1"); status != "claimed" {
		t.Fatalf("claim = %q", status)
	}
	relay := oneWorkerRelay(hub, "worker", "conn-worker")
	item := ReadyQueueItem{Repo: oneWorkerRepo, Number: 1, Key: oneWorkerRepo + "#1", Title: "ordinary bug 1"}
	_, err := hub.assignStandbyTask(relay, item, "scanner", standbypkg.Tier(""), StandbyConnectionState{})
	if err == nil || !strings.Contains(err.Error(), issueHoldLaneClaim+"alice#farm-w1") {
		t.Fatalf("standby dispatch of a lane-held issue: err = %v, want it refused naming the lane holder", err)
	}
	if relayHoldsIssue(relay, 1) {
		t.Fatal("the lane-held issue was committed to the standby relay")
	}
	if !hub.selectMu.TryLock() {
		t.Fatal("the refused standby dispatch left the selection lock held")
	}
	hub.selectMu.Unlock()
	if !s.clankerLaneClaims().fixerExclusionMu.TryLock() {
		t.Fatal("the refused standby dispatch left the exclusion lock held")
	}
	s.clankerLaneClaims().fixerExclusionMu.Unlock()
}
