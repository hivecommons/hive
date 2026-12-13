package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// reworkFixtureNow anchors the fixture's timestamps.
var reworkFixtureNow = time.Date(2026, 12, 13, 14, 30, 0, 0, time.UTC)

func reworkAt(minutes int) *time.Time {
	t := reworkFixtureNow.Add(time.Duration(minutes) * time.Minute)
	return &t
}

// reworkFixtureItems is the 2026-12-13 shape from hivecommons/hive#23601: three
// contributor PRs at 072 waiting on their authors with a take-over ahead, plus
// one of every other rework situation and rows the card must leave out.
func reworkFixtureItems() []StageTrackerItem {
	return []StageTrackerItem{
		{ // CI failed, waiting on an offline clanker, nobody running a fix.
			Repo: "hivecommons/hive", Number: 23570, Kind: "pr", Title: "fix A", Author: "alice", AuthorKind: authorKindClanker,
			Stage: trackerNumberReturned, StageSince: reworkAt(-40), Reason: "required-check-failing:unit", NudgeCount: 2,
			LinkedIssues: []StageTrackerLinkedIssue{{Number: 23500, State: "open"}, {Number: 23499, Via: "refs"}},
			CIActivity:   &StageTrackerActivity{State: "failing", ChecksFailing: []string{"unit", "lint"}},
			Rework:       &StageTrackerRework{State: reworkStateRequested, Actor: "alice", RequestedAt: reworkAt(-45)},
			Adoption:     &StageTrackerAdoption{Author: "alice", Nudges: 2, AuthorRegistered: true, AuthorOnline: false, AutoAdoptAt: reworkAt(20)},
			Takeover:     &StageTrackerTakeover{Author: "alice", AdoptNow: true},
		},
		{ // Conflicts, a person's PR, take-over from the person-takeover notice.
			Repo: "hivecommons/hive", Number: 23573, Kind: "pr", Title: "fix B", Author: "Bob", AuthorKind: authorKindHuman,
			Stage: trackerNumberNeedsAuthor, StageSince: reworkAt(-60), Reason: "conflicting",
			PersonTakeover: &StageTrackerPersonTakeover{At: reworkAt(36)},
		},
		{ // Needs rebase, the author pushed since the return.
			Repo: "hivecommons/hive", Number: 23579, Kind: "pr", Title: "fix C", Author: "carol", AuthorKind: authorKindClanker,
			Stage: trackerNumberReturned, StageSince: reworkAt(-30), Reason: "label:needs-rebase",
			Rework:   &StageTrackerRework{State: reworkStatePushed, Actor: "carol", Head: "abc1234"},
			Presence: &StageTrackerPresence{Login: "carol", State: "online", Kind: authorKindClanker},
		},
		{ // Changes requested, rerouted to dave's clanker, which runs the fix now.
			Repo: "hivecommons/hive", Number: 23580, Kind: "pr", Title: "fix D", Author: "erin", AuthorKind: authorKindClanker,
			Stage: trackerNumberReturned, StageSince: reworkAt(-10), Reason: "reviewer-verdict:changes_requested",
		},
		{ // A hive PR the hive is fixing.
			Repo: "hivecommons/hive", Number: 23590, Kind: "pr", Title: "hive fix", Author: "hivecommons-hive[bot]", AuthorKind: authorKindHive,
			Stage: trackerNumberFixing, StageSince: reworkAt(-5), Reason: "ci-red",
		},
		{ // Adopted by the hive in place.
			Repo: "hivecommons/hive", Number: 23591, Kind: "pr", Title: "adopted", Author: "frank", AuthorKind: authorKindClanker,
			Stage: trackerNumberAdopted, StageSince: reworkAt(-15), Reason: "conflicting",
		},
		// Left out: a PR in review, an adopted original folded into its copy,
		// and an issue mirroring its PR's 072.
		{Repo: "hivecommons/hive", Number: 23600, Kind: "pr", Title: "in review", Stage: trackerNumberReviewPending},
		{Repo: "hivecommons/hive", Number: 23592, Kind: "pr", Title: "original", Stage: trackerNumberReturned, SupersededBy: 23591},
		{Repo: "hivecommons/hive", Number: 23500, Kind: "issue", Title: "issue", Stage: trackerNumberReturned, Mirrored: true},
	}
}

func reworkFixtureFleet() FleetSnapshot {
	return FleetSnapshot{
		Clankers: []FleetClanker{{ContributorID: "dave-laptop", GitHubUsername: "dave", CLIBackend: "omp", Model: "claude-opus"}},
		Work: []FleetWorkItem{{
			TaskID: "fix-23580", Kind: "fix-pr", Repo: "HiveCommons/Hive", Number: 23580, ContributorID: "dave-laptop",
			GitHubUsername: "dave", CLIBackend: "omp", Status: "in-progress", WorkKind: FleetWorkKindRework,
		}},
	}
}

func reworkRowByNumber(t *testing.T, snap contributeReworkSnapshot, number int) ContributeReworkRow {
	t.Helper()
	for _, g := range snap.Groups {
		for _, row := range g.Rows {
			if row.Number == number {
				return row
			}
		}
	}
	t.Fatalf("#%d is not on the rework queue: %+v", number, snap.Groups)
	return ContributeReworkRow{}
}

func TestContributeReworkQueueGroupsEveryReworkStage(t *testing.T) {
	workers := map[string]stageTrackerWorker{"hivecommons/hive#23590": {Agent: "fixer-1", At: reworkFixtureNow}}
	snap := buildContributeReworkQueue(contributeReworkRows(reworkFixtureItems(), reworkFixtureFleet(), workers, nil))

	if !snap.Available || snap.Total != 6 {
		t.Fatalf("total = %d (available %v), want the 6 open rework PRs", snap.Total, snap.Available)
	}
	var order []string
	members := map[string][]int{}
	for _, g := range snap.Groups {
		order = append(order, g.Group)
		if g.Count != len(g.Rows) {
			t.Errorf("group %s count %d != %d rows", g.Group, g.Count, len(g.Rows))
		}
		for _, row := range g.Rows {
			members[g.Group] = append(members[g.Group], row.Number)
		}
	}
	if !slices.Equal(order, []string{reworkGroupWaiting, reworkGroupReworking, reworkGroupHive}) {
		t.Fatalf("group order = %v", order)
	}
	// Longest wait first: #23573 entered 60m ago, #23570's request went out 45m ago.
	if want := []int{23573, 23570}; !slices.Equal(members[reworkGroupWaiting], want) {
		t.Errorf("waiting on author = %v, want %v", members[reworkGroupWaiting], want)
	}
	if want := []int{23579, 23580}; !slices.Equal(members[reworkGroupReworking], want) {
		t.Errorf("reworking = %v, want %v", members[reworkGroupReworking], want)
	}
	if want := []int{23591, 23590}; !slices.Equal(members[reworkGroupHive], want) {
		t.Errorf("hive fixing = %v, want %v", members[reworkGroupHive], want)
	}
}

func TestContributeReworkRowFacts(t *testing.T) {
	workers := map[string]stageTrackerWorker{"hivecommons/hive#23590": {Agent: "fixer-1", At: reworkFixtureNow}}
	snap := buildContributeReworkQueue(contributeReworkRows(reworkFixtureItems(), reworkFixtureFleet(), workers, nil))

	// Waiting on an author with no agent running: listed, nobody reworking.
	a := reworkRowByNumber(t, snap, 23570)
	if a.Reworker != nil {
		t.Errorf("#23570 reworker = %+v, want nobody yet", a.Reworker)
	}
	if a.OwedBy != (ContributeReworkParty{Kind: reworkPartyClanker, Login: "alice"}) {
		t.Errorf("#23570 owed_by = %+v", a.OwedBy)
	}
	if a.Why != reworkWhyCIFailed || !slices.Equal(a.ChecksFailing, []string{"unit", "lint"}) {
		t.Errorf("#23570 why = %q checks %v", a.Why, a.ChecksFailing)
	}
	if a.Since == nil || !a.Since.Equal(*reworkAt(-45)) || a.Nudges != 2 {
		t.Errorf("#23570 since %v nudges %d, want the request time and 2 nudges", a.Since, a.Nudges)
	}
	if a.TakeoverAt == nil || !a.TakeoverAt.Equal(*reworkAt(20)) || a.Presence != reworkPresenceOffline || !a.AdoptNow {
		t.Errorf("#23570 takeover %v presence %q adopt_now %v", a.TakeoverAt, a.Presence, a.AdoptNow)
	}
	if len(a.Issues) != 1 || a.Issues[0].Number != 23500 {
		t.Errorf("#23570 issues = %+v, want only the closing link #23500", a.Issues)
	}

	b := reworkRowByNumber(t, snap, 23573)
	if b.Why != reworkWhyConflicts || b.OwedBy.Kind != reworkPartyPerson || b.TakeoverAt == nil || !b.TakeoverAt.Equal(*reworkAt(36)) {
		t.Errorf("#23573 = why %q owed %+v takeover %v", b.Why, b.OwedBy, b.TakeoverAt)
	}

	c := reworkRowByNumber(t, snap, 23579)
	if c.Why != reworkWhyRebase || c.ReworkState != reworkStatePushed || c.Presence != reworkPresenceOnline || c.Reworker != nil {
		t.Errorf("#23579 = why %q state %q presence %q reworker %+v", c.Why, c.ReworkState, c.Presence, c.Reworker)
	}

	// Rerouted: erin owes the fix, dave's clanker is running it.
	d := reworkRowByNumber(t, snap, 23580)
	if d.OwedBy.Login != "erin" || d.Why != reworkWhyChanges {
		t.Errorf("#23580 owed %+v why %q", d.OwedBy, d.Why)
	}
	want := ContributeReworkAgent{Kind: reworkPartyClanker, Login: "dave", Hive: "dave-laptop", Backend: "omp", Model: "claude-opus", TaskID: "fix-23580"}
	if d.Reworker == nil || *d.Reworker != want {
		t.Errorf("#23580 reworker = %+v, want %+v", d.Reworker, want)
	}

	h := reworkRowByNumber(t, snap, 23590)
	if h.OwedBy.Kind != reworkPartyHive || h.Reworker == nil || h.Reworker.Kind != reworkPartyHive || h.Reworker.Agent != "fixer-1" {
		t.Errorf("#23590 owed %+v reworker %+v, want the hive and its busy agent", h.OwedBy, h.Reworker)
	}
	if h.TakeoverAt != nil {
		t.Errorf("a hive row has no take-over: %v", h.TakeoverAt)
	}
	if r := reworkRowByNumber(t, snap, 23591); r.OwedBy.Kind != reworkPartyHive || r.Reworker != nil {
		t.Errorf("#23591 owed %+v reworker %+v, want the hive with nobody running yet", r.OwedBy, r.Reworker)
	}
}

// TestContributeReworkInProgressWithoutFleetRow: the tracker says the relay
// holds the fix task although Fleet work lists nothing (the socket is stale);
// the row is Reworking and names that relay.
func TestContributeReworkInProgressWithoutFleetRow(t *testing.T) {
	it := StageTrackerItem{Repo: "o/r", Number: 5, Kind: "pr", Author: "zoe", AuthorKind: authorKindClanker, Stage: trackerNumberReturned,
		Rework: &StageTrackerRework{State: reworkStateInProgress, Actor: "zoe", Since: reworkAt(-3)}}
	rows := contributeReworkRows([]StageTrackerItem{it}, FleetSnapshot{}, nil, nil)
	if len(rows) != 1 || rows[0].Group != reworkGroupReworking || rows[0].Reworker == nil || rows[0].Reworker.Login != "zoe" {
		t.Fatalf("rows = %+v, want one Reworking row run by zoe", rows)
	}
}

func TestReworkWhyClassifiesTheReason(t *testing.T) {
	cases := []struct {
		name string
		it   StageTrackerItem
		want string
	}{
		{"conflicting", StageTrackerItem{Reason: "conflicting"}, reworkWhyConflicts},
		{"not mergeable", StageTrackerItem{Reason: "not-mergeable"}, reworkWhyConflicts},
		{"rebase label", StageTrackerItem{Reason: "label:needs-rebase"}, reworkWhyRebase},
		{"rebase modifier", StageTrackerItem{Reason: "fixer", Modifiers: []string{modNeedsRebase}}, reworkWhyRebase},
		{"signoff", StageTrackerItem{Reason: stagelabels.LaneReasonDCOMissing}, reworkWhySignoff},
		{"swarm changes", StageTrackerItem{Reason: "reviewer-verdict:changes_requested"}, reworkWhyChanges},
		{"check failing", StageTrackerItem{Reason: "check-failing:unit"}, reworkWhyCIFailed},
		{"ci red", StageTrackerItem{Reason: "ci-red"}, reworkWhyCIFailed},
		{"red head, other reason", StageTrackerItem{Reason: "fixer", CIActivity: &StageTrackerActivity{State: "failing", ChecksFailing: []string{"e2e"}}}, reworkWhyCIFailed},
		{"unknown", StageTrackerItem{Reason: "", Caption: "Returned to contributor"}, reworkWhyOther},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, text, _ := reworkWhy(tc.it)
			if got != tc.want || text == "" {
				t.Fatalf("reworkWhy = %q %q, want %q with words", got, text, tc.want)
			}
		})
	}
}

// reworkTestServer serves the fixture through the memoised tracker, with
// acme/public the hive's only public repository.
func reworkTestServer(t *testing.T, items []StageTrackerItem) *Server {
	t.Helper()
	t.Setenv("HIVE_PUBLIC_REPOS", "")
	s := newTestServer()
	s.stageStore = stagelabels.NewStore("", func() time.Time { return reworkFixtureNow })
	s.deps = &Dependencies{Config: &config.Config{
		Project: config.ProjectConfig{Org: "acme", PrimaryRepo: "public", Repos: []string{"public"}},
		Hub:     config.HubConfig{IsPublic: true},
	}}
	s.stageTrackerBuildFn = func(_ *StatusPayload, _ *stagelabels.Store, at time.Time) StageTrackerResponse {
		return StageTrackerResponse{GeneratedAt: at, Items: items}
	}
	s.statusMu.Lock()
	s.status = minimalPayload()
	s.statusMu.Unlock()
	return s
}

func serveRework(t *testing.T, s *Server, role string) contributeReworkSnapshot {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/contribute/rework", nil)
	if role != "" {
		req.Header.Set("X-Hive-Role", role)
	}
	rec := httptest.NewRecorder()
	s.handleContributeRework(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var snap contributeReworkSnapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return snap
}

func TestContributeReworkEndpointLimitsAnonymousViewersToPublicRepos(t *testing.T) {
	items := []StageTrackerItem{
		{Repo: "acme/public", Number: 1, Kind: "pr", Stage: trackerNumberReturned, Modifiers: []string{}},
		{Repo: "acme/private", Number: 2, Kind: "pr", Stage: trackerNumberReturned, Modifiers: []string{}},
	}
	s := reworkTestServer(t, items)
	s.authToken = "configured"

	anon := serveRework(t, s, "")
	if anon.Total != 1 || anon.Groups[0].Count != 1 || anon.Groups[0].Rows[0].Repo != "acme/public" {
		t.Fatalf("anonymous snapshot = %+v, want only the public repository's PR", anon)
	}
	reader := serveRework(t, s, config.RoleRead)
	if reader.Total != 2 {
		t.Fatalf("dashboard reader snapshot total = %d, want both PRs", reader.Total)
	}
}

func TestContributeReworkEndpointWithoutTracker(t *testing.T) {
	s := newTestServer()
	snap := serveRework(t, s, config.RoleOwner)
	if snap.Available || snap.Total != 0 || len(snap.Groups) != len(reworkGroupOrder) {
		t.Fatalf("snapshot = %+v, want an unavailable shell with every group", snap)
	}
}

func TestDeriveTriageLevelRework(t *testing.T) {
	open := &prLinkStatus{Number: 9, State: prLinkStateOpen}
	merged := &prLinkStatus{Number: 9, State: prLinkStateMerged}
	for _, tc := range []struct {
		name string
		sig  triageSignals
		want string
	}{
		{"returned PR is rework, not reviewing", triageSignals{prLink: open, rework: true}, triageRework},
		{"rework without a resolved link", triageSignals{rework: true}, triageRework},
		{"a clanker on the issue is implementing", triageSignals{prLink: open, rework: true, inFleet: true}, triageImplementing},
		{"merged wins", triageSignals{prLink: merged, rework: true}, triageClosed},
		{"open PR without rework stays reviewing", triageSignals{prLink: open}, triageReviewing},
	} {
		if got := deriveTriageLevel(tc.sig); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestReworkIssueIndexFollowsTheResolvedPR(t *testing.T) {
	idx := newReworkIssueIndex([]ContributeReworkRow{{
		Repo: "o/r", Number: 20, Group: reworkGroupWaiting,
		Issues: []StageTrackerLinkedIssue{{Number: 10, State: "open"}, {Number: 11, State: "closed"}},
	}})
	if g := idx.group("o/r", 10, nil); g != reworkGroupWaiting {
		t.Errorf("issue closed by the rework PR = %q", g)
	}
	if g := idx.group("o/r", 11, nil); g != "" {
		t.Errorf("a closed issue must not read rework: %q", g)
	}
	if g := idx.group("o/r", 10, &prLinkStatus{Number: 21, State: prLinkStateOpen}); g != "" {
		t.Errorf("another open PR in review must keep the issue reviewing: %q", g)
	}
	if g := idx.group("o/r", 99, &prLinkStatus{Number: 20, State: prLinkStateOpen}); g != reworkGroupWaiting {
		t.Errorf("resolved link to the rework PR = %q", g)
	}
}

// TestTriageIssueWithReturnedPRIsOnRework: the lifecycle card puts an issue
// whose PR came back for a fix on the Rework rung, tagged with its group, and
// leaves unrelated issues where they were.
func TestTriageIssueWithReturnedPRIsOnRework(t *testing.T) {
	hub, s := withheldHub(t, func(issue map[string]any) { issue["is_tracker"] = true })
	s.contributeHub = hub
	s.stageTrackerBuildFn = func(_ *StatusPayload, _ *stagelabels.Store, at time.Time) StageTrackerResponse {
		return StageTrackerResponse{GeneratedAt: at, Items: []StageTrackerItem{{
			Repo: "projectbluefin/dakota", Number: 900, Kind: "pr", Stage: trackerNumberReturned, Modifiers: []string{},
			LinkedIssues: []StageTrackerLinkedIssue{{Number: 601, State: "open"}},
		}}}
	}
	snap := s.buildTriageSnapshot(context.Background())

	it, ok := findTriageIssue(snap, "projectbluefin/dakota", 601)
	if !ok || it.Level != triageRework || it.ReworkGroup != reworkGroupWaiting {
		t.Fatalf("#601 = %+v (found %v), want Rework / waiting", it, ok)
	}
	if it.WithheldReason != "" {
		t.Fatalf("a Rework row carries no Held back reason: %+v", it)
	}
	if ctl, ok := findTriageIssue(snap, "projectbluefin/dakota", 700); !ok || ctl.Level != triageReady {
		t.Fatalf("control #700 = %+v (found %v), want Ready", ctl, ok)
	}
	for _, g := range snap.Groups {
		if g.Level == triageReviewing && g.Count != 0 {
			t.Fatalf("Reviewing counts %d, want the returned PR's issue kept out", g.Count)
		}
	}
}

func TestContributeReworkCardRenders(t *testing.T) {
	body := renderContributePage(t)
	for _, want := range []string{
		`id="cc-rework-card"`,
		`data-ops-card="rework"`,
		`<h3>Rework queue</h3>`,
		`id="cc-rework-groups"`,
		`/api/contribute/rework`,
		`function ccReworkPoll(`,
		`function ccRenderRework(`,
		`try{ccReworkPoll();}catch(e){console.error('ccReworkPoll failed',e);}`,
		`['rework','Rework']`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("rendered page missing rework marker %q", want)
		}
	}
}
