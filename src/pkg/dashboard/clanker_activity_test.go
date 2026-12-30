package dashboard

import (
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/governor"
)

// The roster says what the hive's own ledgers know a Clanker is doing: an open
// scheduled turn, a lane claim, a repair. A worker with nothing open stays
// idle.

// A scheduled run opens no socket and sends no heartbeat. While its turn is
// open it is a row of its own beside the idle long-lived worker of the role,
// and it is gone, with its outcome kept, once the turn ends.
func TestScheduledTurnIsListedWhileItRuns(t *testing.T) {
	s := cadenceServer(t, governor.ModeBusy)
	if rec := presenceRequest(t, s, "alice", `{"role":"quality","instance":"quality-long-lived","items":[]}`); rec.Code != http.StatusOK {
		t.Fatalf("presence = %d %s", rec.Code, rec.Body.String())
	}
	turn := producerAllowed(t, s, "role=quality", "alice")
	if turn.TurnID == "" {
		t.Fatalf("producer-allowed = %+v, want a turn", turn)
	}

	allowed := rosterGet(t, s)
	rosterCountsAgree(t, allowed)
	run := rosterRow(t, allowed, clankerScheduledRunInstance)
	if run.State != clankerStateProducing || run.Login != "alice" || run.Role != "quality" || run.Since == "" || run.NotAuthorized ||
		len(run.Items) != 1 || run.Items[0].Kind != clankerItemKindTurn || run.Items[0].Source != clankerItemSourceTurn || run.Items[0].Since != run.Since {
		t.Fatalf("scheduled run row = %+v, want alice's quality turn, producing since its start", run)
	}
	if idle := rosterRow(t, allowed, "quality-long-lived"); idle.State != clankerStateIdle || len(idle.Items) != 0 {
		t.Fatalf("long-lived row = %+v, want idle: the turn is not its", idle)
	}

	// The worker names itself with its start report; a name outside the
	// presence alphabet is ignored.
	for _, instance := range []string{"clanker-produce-quality-1", "not a <name>"} {
		if code, resp := postRoleTurn(t, s, "alice", map[string]any{"role": "quality", "turn_id": turn.TurnID, "phase": "started", "instance": instance}); code != http.StatusOK || !resp.Recorded || resp.Turn.Instance != "clanker-produce-quality-1" {
			t.Fatalf("start report = %d %+v, want the turn under the worker's name", code, resp)
		}
	}
	named := rosterRow(t, rosterGet(t, s), "clanker-produce-quality-1")
	if named.State != clankerStateProducing {
		t.Fatalf("named run = %+v, want producing", named)
	}

	// The status payload carries the same row.
	now := time.Now()
	served := s.statusForDashboard(&StatusPayload{HiveID: "h"}, now, s.clankerStatusRows(now))
	if row := rosterRow(t, ClankerRosterResponse{Agents: served.ClankerAgents}, "clanker-produce-quality-1"); row.State != clankerStateProducing || row.Cadence != "30m" {
		t.Fatalf("status row = %+v, want the run with its role's cadence", row)
	}
	for _, u := range s.unregisteredClankerRoles(now) {
		if u.Role == "quality" {
			t.Fatal("a role whose scheduled turn runs is listed as having no runner")
		}
	}

	if code, resp := postRoleTurn(t, s, "alice", map[string]any{"role": "quality", "turn_id": turn.TurnID, "phase": "finished", "status": "ok", "issues_filed": 1}); code != http.StatusOK || !resp.Recorded {
		t.Fatalf("finish report = %d %+v", code, resp)
	}
	after := rosterGet(t, s)
	if after.Count != 1 || after.Agents[0].Instance != "quality-long-lived" {
		t.Fatalf("after the turn the roster = %+v, want only the long-lived worker", after.Agents)
	}

	// The next turn does not hide what the finished one yielded.
	backdateTurn(t, s, "quality", time.Hour)
	producerAllowed(t, s, "role=quality", "alice")
	for _, info := range s.clankerRoleCadences(nil, now) {
		if info.Role != "quality" {
			continue
		}
		if done := info.LastFinishedTurn; done == nil || done.TurnID != turn.TurnID || done.IssuesFiled != 1 || info.LastTurn.TurnID == turn.TurnID {
			t.Fatalf("cadence entry = %+v, want the running turn and the finished one before it", info)
		}
		return
	}
	t.Fatal("no cadence entry for quality")
}

func TestRoleTurnOpenHasABound(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	rec := func(ago time.Duration, reported bool) roleTurnRecord {
		return roleTurnRecord{Role: "quality", TurnID: "q", StartedAt: now.Add(-ago), Reported: reported}
	}
	finished := rec(time.Minute, true)
	finished.FinishedAt = now
	for name, tc := range map[string]struct {
		rec  roleTurnRecord
		open bool
	}{
		"confirmed":                {rec(roleTurnRunningFor-time.Second, true), true},
		"past the job's deadline":  {rec(roleTurnRunningFor, true), false},
		"allowed":                  {rec(roleTurnUnconfirmedFor-time.Second, false), true},
		"never confirmed":          {rec(roleTurnUnconfirmedFor, false), false},
		"finished":                 {finished, false},
		"only asked, never a turn": {roleTurnRecord{Role: "quality", LastAskedAt: now}, false},
	} {
		if got := roleTurnOpen(tc.rec, now); got != tc.open {
			t.Errorf("%s: open = %v, want %v", name, got, tc.open)
		}
	}
}

func TestLastFinishedTurnSurvivesARestartAndIsNilSafe(t *testing.T) {
	ledger := filepath.Join(t.TempDir(), roleTurnsFileName)
	st, now := newRoleTurnStore(ledger), time.Now().UTC()
	turn := st.start("quality", roleTurnTransportOneShot, "alice", now)
	st.noteDetail("quality", "another-turn", roleTurnDetail{Instance: "w1"})
	st.noteDetail("quality", turn.TurnID, roleTurnDetail{Instance: "not a <name>", Repo: "no-owner", Issues: []string{"#1"}})
	if rec, _ := st.get("quality"); rec.Instance != "" {
		t.Fatalf("a name for another turn was recorded: %+v", rec)
	}
	st.noteDetail("quality", turn.TurnID, roleTurnDetail{Instance: "w1"})
	st.reportFinished("quality", turn.TurnID, "ok", 2, 2, now)
	if rec, ok := newRoleTurnStore(ledger).lastFinished("quality"); !ok || rec.IssuesFiled != 2 || rec.Instance != "w1" {
		t.Fatalf("after a restart the last finished turn = %+v %v", rec, ok)
	}
	var none *roleTurnStore
	none.noteDetail("quality", "q", roleTurnDetail{Instance: "w1"})
	if _, ok := none.lastFinished("quality"); ok {
		t.Fatal("a nil store has a finished turn")
	}
}

// A cadence-lane turn is a claim: the row says producing (working for a role
// that produces nothing), and the finished turn carries the worker's reason.
func TestCadenceLaneTurnReadsAsATurnAndKeepsItsReason(t *testing.T) {
	s := roleWorkTestServer(t)
	item := map[string]any{"role": "strategist", "repo": clankerCadenceTurnRepo, "number": clankerCadenceTurnNumber, "instance": "pod-1-worker-1"}
	if rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice", item); rec.Code != http.StatusOK {
		t.Fatalf("claim = %d %s", rec.Code, rec.Body.String())
	}
	// No heartbeat at all: the claim alone puts the worker on the roster.
	row := rosterRow(t, rosterGet(t, s), "pod-1-worker-1")
	if row.State != clankerStateProducing || len(row.Items) != 1 || row.Items[0].State != clankerStateProducing || row.Items[0].URL != "" || row.Mismatch != "" {
		t.Fatalf("lane turn row = %+v, want producing with no link and no flag", row)
	}
	item["outcome"], item["reason"] = "no_work_needed", "every direction is covered"
	if rec := roleWorkPost(t, s, "/api/contribute/role-work/release", "alice", item); rec.Code != http.StatusOK {
		t.Fatalf("release = %d %s", rec.Code, rec.Body.String())
	}
	if got := rosterGet(t, s); got.Count != 0 {
		t.Fatalf("after the release the roster = %+v, want nobody", got.Agents)
	}
	done := s.lastFinishedTurnView("strategist")
	if done == nil || done.Status != "no_work_needed" || done.Reason != "every direction is covered" {
		t.Fatalf("last finished turn = %+v, want the outcome and the reason", done)
	}
	// The next turn's worker vanishes: its release is not this turn's reason.
	claims := s.clankerLaneClaims()
	claims.mu.Lock()
	unlockLedger := claims.lockLedgerLocked()
	claims.recordReleaseLocked(clankerLaneReleaseRecord{Role: "strategist", Repo: clankerCadenceTurnRepo, Number: clankerCadenceTurnNumber,
		Reason: clankerLaneReleaseHolderAbsent, At: time.Now().Add(time.Minute)})
	claims.persistLocked()
	if unlockLedger != nil {
		unlockLedger()
	}
	claims.mu.Unlock()
	if done := s.lastFinishedTurnView("strategist"); done == nil || done.Reason != "every direction is covered" {
		t.Fatalf("last finished turn = %+v, want its own reason, not a later release's", done)
	}
	if s.lastFinishedTurnView("quality") != nil {
		t.Fatal("a role with no finished turn has one")
	}

	s.roleTurns().start("dedupe", roleTurnTransportOneShot, "alice", time.Now())
	if row := rosterRow(t, rosterGet(t, s), clankerScheduledRunInstance); row.State != clankerStateWorking || row.Items[0].State != clankerStateWorking {
		t.Fatalf("dedupe run = %+v, want working: the role produces nothing", row)
	}
}

// The lane worker announces and claims under two names, and calls every item
// "working": the claim is still paired with its row before the first heartbeat
// that names the item, and a repair reads as one, with a link.
func TestLaneWorkerClaimIsPairedWithItsRow(t *testing.T) {
	const pod = "clanker-scanner-5c7b9d6f4-abcde"
	at := time.Now()
	claim := func(role, repo string, number int, source, holder, head string) clankerLaneClaim {
		return clankerLaneClaim{Role: role, Repo: repo, Number: number, Source: source, Holder: holder, HeadSHA: head,
			ClaimKey: clankerLaneClaimKey(role, repo, number), ClaimedAt: at, ExpiresAt: at.Add(time.Minute)}
	}
	issues := string(clankerLaneIssues)
	row := func(instance string, items ...FrontendClankerAgentItem) FrontendClankerAgent {
		return FrontendClankerAgent{Login: "alice", Role: "scanner", Transport: clankerTransportExtName, Instance: instance, Items: items, State: clankerStateIdle}
	}
	claims := []clankerLaneClaim{
		// The worker id is cut to fit the claim name.
		claim("scanner", "acme/widgets", 7, issues, "alice#"+pod+"-worker-clanker-scanner-5c7b9", "0a1b2c3"),
		claim("scanner", "acme/widgets", 8, issues, "alice#laptop-worker-2", ""),
		claim("scanner", "acme/widgets", 9, string(clankerLaneCIQueue), "alice#laptop-worker-3", ""),
		// Nobody on the roster is this one.
		claim("scanner", "acme/widgets", 10, issues, "alice#gone-worker-9", ""),
	}
	stale := claim("scanner", "acme/widgets", 11, issues, "alice#dead-worker-4", "")
	stale.ClaimedAt = at.Add(-time.Minute)
	stale.ExpiresAt = at.Add(time.Second)
	claims = append(claims, stale)

	s := rosterTestServer(t)
	rows := reconcileClankerRosterWithLedger([]FrontendClankerAgent{
		row("scanner-" + pod), row("scanner-2"),
		row("scanner-3", FrontendClankerAgentItem{Repo: "acme/widgets", Number: 9, Kind: "ci", State: "working"}),
		row("scanner-4"), row("scanner-5"),
	}, claims)
	got := s.clankerRowsWithActivity(rows, claims, at)
	if len(got) != 6 {
		t.Fatalf("rows = %+v, want the five workers and the one claim nobody shows", got)
	}
	want := []struct {
		instance, state, url string
	}{
		{"scanner-" + pod, codeStateRemediating, "https://github.com/acme/widgets/pull/7"},
		{"scanner-2", clankerStateWorking, "https://github.com/acme/widgets/issues/8"},
		{"scanner-3", codeStateRemediating, "https://github.com/acme/widgets/pull/9"},
		{"gone-worker-9", clankerStateWorking, "https://github.com/acme/widgets/issues/10"},
	}
	resp := ClankerRosterResponse{Agents: got}
	for _, w := range want {
		r := rosterRow(t, resp, w.instance)
		if r.State != w.state || len(r.Items) != 1 || r.Items[0].URL != w.url {
			t.Errorf("%s = %+v, want %s on %s", w.instance, r, w.state, w.url)
		}
	}
	if r := rosterRow(t, resp, "scanner-5"); r.State != clankerStateIdle || len(r.Items) != 0 {
		t.Errorf("scanner-5 = %+v, want idle: it holds nothing", r)
	}

	if !clankerClaimNamesLaneWorker("ci-worker-pod-worker-ci-worker-p", "scanner", "scanner-ci-worker-pod") {
		t.Error("a pod whose own name carries the mark was not matched")
	}
	for _, bad := range [][3]string{
		{"laptop-worker-2", "scanner", "reviewer-2"},
		{"laptop-worker-2", "scanner", "scanner-"},
		{"laptop", "scanner", "scanner-2"},
		{"laptop-worker-", "scanner", "scanner-2"},
		{"laptop-worker-2", "scanner", "scanner-22"},
		{"-worker-2", "scanner", "scanner-22"},
	} {
		if clankerClaimNamesLaneWorker(bad[0], bad[1], bad[2]) {
			t.Errorf("claim name %q was taken for %s worker %q", bad[0], bad[1], bad[2])
		}
	}
}

func TestLaneItemLinkFollowsTheRepositorysForge(t *testing.T) {
	cfg := &config.Config{}
	item := FrontendClankerAgentItem{Repo: "acme/widgets", Number: 4, Kind: clankerItemKindReview}
	if got := clankerLaneItemURL(cfg, item); got != "https://github.com/acme/widgets/pull/4" {
		t.Errorf("review link = %q", got)
	}
	for name, bad := range map[string]FrontendClankerAgentItem{
		"no owner":  {Repo: "widgets", Number: 4},
		"no number": {Repo: "acme/widgets"},
		"turn":      {Repo: clankerCadenceTurnRepo, Number: clankerCadenceTurnNumber},
	} {
		if got := clankerLaneItemURL(cfg, bad); got != "" {
			t.Errorf("%s: link = %q, want none", name, got)
		}
	}
	if clankerLaneItemURL(nil, item) != "" {
		t.Error("a link was made with no config")
	}
	cfg.Project.RepoPolicies = []config.RepoPolicy{{Repo: "acme/widgets", Forge: config.ForgeGitLab, ForgeURL: "https://git.example"}}
	if got := clankerLaneItemURL(cfg, item); !strings.HasPrefix(got, "https://git.example/acme/widgets/-/merge_requests/") {
		t.Errorf("GitLab link = %q", got)
	}
}

// A turn that was already running when the hive starts is on the roster from
// the first read: the turn ledger outlives the process.
func TestRunningTurnIsListedAfterARestart(t *testing.T) {
	s := cadenceServer(t, governor.ModeBusy)
	ledger := filepath.Join(t.TempDir(), roleTurnsFileName)
	before := newRoleTurnStore(ledger)
	started := time.Now().UTC().Add(-20 * time.Minute).Truncate(time.Second)
	turn := before.start("quality", roleTurnTransportOneShot, "alice", started)
	before.reportStarted("quality", turn.TurnID, roleTurnTransportOneShot, "alice", time.Now().UTC())
	before.noteDetail("quality", turn.TurnID, roleTurnDetail{Instance: "run-1", Repo: "acme/widgets"})

	s.roleTurns()
	s.roleTurnStore = newRoleTurnStore(ledger)
	resp := rosterGet(t, s)
	row := rosterRow(t, resp, "run-1")
	if row.State != clankerStateProducing || row.Items[0].Repo != "acme/widgets" || row.Items[0].Since != clankerRosterTime(started) {
		t.Fatalf("row after a restart = %+v, want the turn from its own start, with its focus", row)
	}
	// The hover's record is in the same answer.
	if len(resp.RoleCadences) != 1 || resp.RoleCadences[0].LastTurn == nil || resp.RoleCadences[0].LastTurn.TurnID != turn.TurnID ||
		resp.RoleCadences[0].LastTurn.Status != roleTurnStatusRunning {
		t.Fatalf("role cadences = %+v, want the running turn of the row", resp.RoleCadences)
	}
	// Past the time it can still run, neither says it does.
	late := s.clankerRoster(started.Add(roleTurnRunningFor))
	if late.Count != 0 || len(late.RoleCadences) != 1 || late.RoleCadences[0].LastTurn.Status != roleTurnNoEndStatus {
		t.Fatalf("roster past the deadline = %+v / %+v, want no row and no running turn", late.Agents, late.RoleCadences)
	}
}

// The items a turn opened are kept by name, linked, and only when well formed.
func TestFinishedTurnNamesWhatItOpened(t *testing.T) {
	s := cadenceServer(t, governor.ModeBusy)
	turn := producerAllowed(t, s, "role=quality", "alice")
	many := make([]string, 0, roleTurnMaxRefs+1)
	for i := 1; i <= roleTurnMaxRefs+1; i++ {
		many = append(many, "acme/widgets#"+strconv.Itoa(i))
	}
	if got := roleTurnRefs(many); len(got) != roleTurnMaxRefs {
		t.Fatalf("kept %d refs, want %d", len(got), roleTurnMaxRefs)
	}
	if code, resp := postRoleTurn(t, s, "alice", map[string]any{"role": "quality", "turn_id": turn.TurnID, "phase": "finished", "status": "ok", "issues_filed": 2,
		"issues": []string{"acme/widgets#481", "acme/widgets#481", "widgets#1", "acme/widgets#0", "acme/widgets", "a/b#<x>"},
		"pulls":  []string{"acme/widgets#484"}}); code != http.StatusOK || !resp.Recorded {
		t.Fatalf("finish report = %d %+v", code, resp)
	}
	done := s.lastFinishedTurnView("quality")
	if done == nil || len(done.Issues) != 1 || done.Issues[0] != (roleTurnItemView{Ref: "acme/widgets#481", URL: "https://github.com/acme/widgets/issues/481"}) ||
		len(done.Pulls) != 1 || done.Pulls[0] != (roleTurnItemView{Ref: "acme/widgets#484", URL: "https://github.com/acme/widgets/pull/484"}) {
		t.Fatalf("last finished turn = %+v, want its one issue and its pull request, linked", done)
	}

	// A lane worker names them as it releases the turn, and the counts it
	// repeats as a reason are not one.
	lane := roleWorkTestServer(t)
	item := map[string]any{"role": "strategist", "repo": clankerCadenceTurnRepo, "number": clankerCadenceTurnNumber, "instance": "w1"}
	if rec := roleWorkPost(t, lane, "/api/contribute/role-work/claim", "alice", item); rec.Code != http.StatusOK {
		t.Fatalf("claim = %d %s", rec.Code, rec.Body.String())
	}
	item["outcome"], item["reason"], item["issues_filed"], item["issues"] = "completed", "filed=1 verified=1", 1, []string{"acme/widgets#7"}
	if rec := roleWorkPost(t, lane, "/api/contribute/role-work/release", "alice", item); rec.Code != http.StatusOK {
		t.Fatalf("release = %d %s", rec.Code, rec.Body.String())
	}
	if done := lane.lastFinishedTurnView("strategist"); done == nil || done.Reason != "" || len(done.Issues) != 1 || done.Issues[0].Ref != "acme/widgets#7" {
		t.Fatalf("lane turn = %+v, want its issue and no reason", done)
	}
}
