package dashboard

// Tests for the Flow panel's worker and CI runner health line
// (hivecommons/hive#28746). The issue names the cases that must hold:
// no workers with work waiting, no workers with none waiting, an old report
// is dropped, a report from somebody who may not send it, and a hive with
// no report.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// resetWorkerFleetReports empties the package-level report store for one
// test and restores the empty state afterwards.
func resetWorkerFleetReports(t *testing.T) {
	t.Helper()
	workerFleetReports.Store(nil)
	t.Cleanup(func() { workerFleetReports.Store(nil) })
}

// fleetReportRequest posts body as login straight to the handler.
func fleetReportRequest(t *testing.T, s *Server, login, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/contribute/worker-fleet-report", strings.NewReader(body))
	if login != "" {
		req.Header.Set("X-Hive-User", login)
	}
	rec := httptest.NewRecorder()
	s.handleWorkerFleetReport(rec, req)
	return rec
}

// flowHealthGet reads the health line straight from the handler.
func flowHealthGet(t *testing.T, s *Server) flowWorkerHealthView {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/flow-worker-health", nil)
	rec := httptest.NewRecorder()
	s.handleFlowWorkerHealth(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("flow worker health status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var view flowWorkerHealthView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decoding flow worker health: %v", err)
	}
	return view
}

// setFlowTestCIPressure publishes a per-repo CI pressure signal for one
// test and clears it afterwards.
func setFlowTestCIPressure(t *testing.T, byRepo map[string]github.CIPressureStatus) {
	t.Helper()
	github.SetCIPressure(byRepo)
	t.Cleanup(func() { github.SetCIPressure(nil) })
}

// The line the issue names, built from what the hive knows: the roster's
// workers by role, and the CI queue.
func TestFlowWorkerHealthLineFromKnownFacts(t *testing.T) {
	view := buildFlowWorkerHealth(flowWorkerHealthInput{
		Workers: map[string]int{"reviewer": 6, "producer": 3},
		CI:      &flowCIQueue{Waiting: 12, Oldest: 14 * time.Minute, Repos: 3},
	})
	want := "Workers: 6 reviewers, 3 producers. CI queue: 12 waiting, oldest 14 min."
	if view.Line != want {
		t.Fatalf("line = %q, want %q", view.Line, want)
	}
	if view.FleetReport != nil {
		t.Fatalf("fleet report = %+v, want none", view.FleetReport)
	}
	if view.CIQueue == nil || view.CIQueue.Waiting != 12 || view.CIQueue.Oldest != "14 min" {
		t.Fatalf("ci queue = %+v, want 12 waiting, oldest 14 min", view.CIQueue)
	}
	if view.Limit != "" || len(view.WaitingWithoutWorkers) != 0 {
		t.Fatalf("limit = %q (%+v), want none", view.Limit, view.WaitingWithoutWorkers)
	}
}

// With a fleet report the workers half reads "6 of 8 reviewers, 2 evicted
// for disk" for the roles the report covers; roles it does not cover keep
// the roster count.
func TestFlowWorkerHealthLineWithFleetReport(t *testing.T) {
	view := buildFlowWorkerHealth(flowWorkerHealthInput{
		Workers: map[string]int{"producer": 3},
		Report: &workerFleetReport{
			From:       "autoscaler",
			ReceivedAt: time.Now().UTC(),
			ExpiresAt:  time.Now().UTC().Add(10 * time.Minute),
			Roles: []workerFleetRoleReport{{
				Role: "reviewer", Wanted: 8, Ready: 6,
				Evictions: []workerFleetEviction{{Count: 2, Reason: "disk"}},
			}},
		},
		CI: &flowCIQueue{Waiting: 12, Oldest: 14 * time.Minute},
	})
	want := "Workers: 6 of 8 reviewers, 2 evicted for disk, 3 producers. CI queue: 12 waiting, oldest 14 min."
	if view.Line != want {
		t.Fatalf("line = %q, want %q", view.Line, want)
	}
	if view.FleetReport == nil || len(view.FleetReport.Roles) != 1 || view.FleetReport.Roles[0].Role != "reviewer" {
		t.Fatalf("fleet report = %+v, want the reviewer row", view.FleetReport)
	}
}

// No workers with work waiting: the sentence that names that stage says so,
// and there is never a second sentence — the role with the most work
// waiting is the one named.
func TestFlowWorkerHealthNoWorkersWithWorkWaiting(t *testing.T) {
	view := buildFlowWorkerHealth(flowWorkerHealthInput{
		Waiting: map[string]int{"reviewer": 21, "scanner": 5},
	})
	want := "Review is the limit: 21 changes wait and no reviewer is running."
	if view.Limit != want {
		t.Fatalf("limit = %q, want %q", view.Limit, want)
	}
	if len(view.WaitingWithoutWorkers) != 2 {
		t.Fatalf("waiting without workers = %+v, want reviewer and scanner", view.WaitingWithoutWorkers)
	}
	if view.WaitingWithoutWorkers[0].Role != "reviewer" || view.WaitingWithoutWorkers[1].Role != "scanner" {
		t.Fatalf("waiting without workers = %+v, want most waiting first", view.WaitingWithoutWorkers)
	}
	if !strings.Contains(view.Line, "Workers: none.") {
		t.Fatalf("line = %q, want the workers half to say none", view.Line)
	}
}

// A role other than the reviewer is named by its own word, and its waiting
// work items.
func TestFlowWorkerHealthNoWorkerSentenceForOtherRoles(t *testing.T) {
	got := flowNoWorkerSentence("scanner", 5)
	want := "Scanner is the limit: 5 items wait and no scanner is running."
	if got != want {
		t.Fatalf("sentence = %q, want %q", got, want)
	}
}

// No workers with none waiting: nothing is named, the line states the facts
// it has and no problem.
func TestFlowWorkerHealthNoWorkersWithNoneWaiting(t *testing.T) {
	view := buildFlowWorkerHealth(flowWorkerHealthInput{
		Waiting: map[string]int{"reviewer": 0},
	})
	if view.Limit != "" || len(view.WaitingWithoutWorkers) != 0 {
		t.Fatalf("limit = %q (%+v), want none", view.Limit, view.WaitingWithoutWorkers)
	}
	if view.Line != "Workers: none." {
		t.Fatalf("line = %q, want %q", view.Line, "Workers: none.")
	}
}

// A report saying the cluster has workers ready counts as running: the
// cluster's truth is the worker's own, so the stage is not named.
func TestFlowWorkerHealthReportReadyCountsAsRunning(t *testing.T) {
	view := buildFlowWorkerHealth(flowWorkerHealthInput{
		Waiting: map[string]int{"reviewer": 21},
		Report: &workerFleetReport{
			ExpiresAt: time.Now().UTC().Add(10 * time.Minute),
			Roles:     []workerFleetRoleReport{{Role: "reviewer", Wanted: 8, Ready: 6}},
		},
	})
	if view.Limit != "" || len(view.WaitingWithoutWorkers) != 0 {
		t.Fatalf("limit = %q (%+v), want none while the report has ready reviewers", view.Limit, view.WaitingWithoutWorkers)
	}
}

// An old report is dropped: past its TTL the store answers none, and the
// line falls back to the counts the hive knows.
func TestFlowWorkerHealthOldReportDropped(t *testing.T) {
	resetWorkerFleetReports(t)
	now := time.Now().UTC()
	stale := &workerFleetReport{
		From:       "autoscaler",
		ReceivedAt: now.Add(-2 * time.Hour),
		ExpiresAt:  now.Add(-time.Hour),
		Roles:      []workerFleetRoleReport{{Role: "reviewer", Wanted: 8, Ready: 6}},
	}
	workerFleetReports.Store(stale)
	if got := workerFleetReports.Get(now); got != nil {
		t.Fatalf("old report = %+v, want it dropped", got)
	}
	view := buildFlowWorkerHealth(flowWorkerHealthInput{
		Workers: map[string]int{"reviewer": 2},
		Report:  workerFleetReports.Get(now),
	})
	if view.FleetReport != nil {
		t.Fatalf("fleet report = %+v, want none", view.FleetReport)
	}
	if !strings.Contains(view.Line, "Workers: 2 reviewers.") {
		t.Fatalf("line = %q, want the roster count", view.Line)
	}
	// Before its TTL the same report is still the live one.
	fresh := &workerFleetReport{
		From:       "autoscaler",
		ReceivedAt: now,
		ExpiresAt:  now.Add(10 * time.Minute),
		Roles:      []workerFleetRoleReport{{Role: "reviewer", Wanted: 8, Ready: 6}},
	}
	workerFleetReports.Store(fresh)
	if got := workerFleetReports.Get(now); got != fresh {
		t.Fatalf("live report = %+v, want the stored one", got)
	}
}

// A hive with no report shows the first line and says nothing about what
// it cannot know.
func TestFlowWorkerHealthHiveWithNoReport(t *testing.T) {
	view := buildFlowWorkerHealth(flowWorkerHealthInput{
		Workers: map[string]int{"reviewer": 6, "producer": 3},
		CI:      &flowCIQueue{Waiting: 12, Oldest: 14 * time.Minute},
	})
	if view.FleetReport != nil {
		t.Fatalf("fleet report = %+v, want none", view.FleetReport)
	}
	want := "Workers: 6 reviewers, 3 producers. CI queue: 12 waiting, oldest 14 min."
	if view.Line != want {
		t.Fatalf("line = %q, want %q", view.Line, want)
	}
}

// Where the forge adapter reports no CI queue, that half of the line is
// left out — never an error and never a 0.
func TestFlowWorkerHealthCIHalfLeftOut(t *testing.T) {
	view := buildFlowWorkerHealth(flowWorkerHealthInput{
		Workers: map[string]int{"reviewer": 6},
	})
	if view.CIQueue != nil {
		t.Fatalf("ci queue = %+v, want none", view.CIQueue)
	}
	if view.Line != "Workers: 6 reviewers." {
		t.Fatalf("line = %q, want the workers half only", view.Line)
	}
	empty := buildFlowWorkerHealth(flowWorkerHealthInput{
		Workers: map[string]int{"reviewer": 6},
		CI:      &flowCIQueue{Waiting: 0, Repos: 2},
	})
	if empty.CIQueue != nil || empty.Line != "Workers: 6 reviewers." {
		t.Fatalf("line = %q ci=%+v, want no CI half with nothing waiting", empty.Line, empty.CIQueue)
	}
}

// A report from somebody who may not send it is refused whole, and a report
// mixing roles the caller may and may not send keeps only the permitted
// rows, with the dropped ones named.
func TestWorkerFleetReportFromSomebodyWhoMayNotSendIt(t *testing.T) {
	resetWorkerFleetReports(t)
	s := presenceTestServer(t,
		[]string{"reviewer", "scanner"},
		[]config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}},
	)

	// mallory holds no grant and is not the owner: refused, nothing stored.
	rec := fleetReportRequest(t, s, "mallory",
		`{"roles":[{"role":"reviewer","wanted":8,"ready":6}]}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("unauthorized sender status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if got := workerFleetReports.Get(time.Now()); got != nil {
		t.Fatalf("store = %+v, want nothing from a refused sender", got)
	}

	// alice may report reviewer but not scanner: the reviewer row is kept,
	// the scanner row is dropped and named.
	rec = fleetReportRequest(t, s, "alice",
		`{"roles":[{"role":"reviewer","wanted":8,"ready":6,"evictions":[{"count":2,"reason":"disk"}]},{"role":"scanner","wanted":4,"ready":1}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("partly authorized sender status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		StoredRoles  []string `json:"stored_roles"`
		DroppedRoles []string `json:"dropped_roles"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decoding report response: %v", err)
	}
	if len(resp.StoredRoles) != 1 || resp.StoredRoles[0] != "reviewer" {
		t.Fatalf("stored roles = %v, want [reviewer]", resp.StoredRoles)
	}
	if len(resp.DroppedRoles) != 1 || resp.DroppedRoles[0] != "scanner" {
		t.Fatalf("dropped roles = %v, want [scanner]", resp.DroppedRoles)
	}
	rep := workerFleetReports.Get(time.Now())
	if rep == nil || len(rep.Roles) != 1 || rep.Roles[0].Role != "reviewer" {
		t.Fatalf("stored report = %+v, want only the reviewer row", rep)
	}
	if len(rep.Roles[0].Evictions) != 1 || rep.Roles[0].Evictions[0].Reason != "disk" {
		t.Fatalf("stored evictions = %+v, want 2 evicted for disk", rep.Roles[0].Evictions)
	}
}

// The hive owner may report every role.
func TestWorkerFleetReportOwnerMayReportAnyRole(t *testing.T) {
	resetWorkerFleetReports(t)
	s := presenceTestServer(t, []string{"reviewer", "scanner"}, nil)
	s.deps.Config.Dashboard.AuthorizedUsers = []string{"alice"}

	rec := fleetReportRequest(t, s, "alice",
		`{"roles":[{"role":"reviewer","wanted":8,"ready":6},{"role":"scanner","wanted":4,"ready":4}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner status = %d, body=%s", rec.Code, rec.Body.String())
	}
	rep := workerFleetReports.Get(time.Now())
	if rep == nil || len(rep.Roles) != 2 {
		t.Fatalf("stored report = %+v, want both roles", rep)
	}
}

// A report body that is not a fleet the hive can state is refused before
// anything is stored.
func TestWorkerFleetReportValidation(t *testing.T) {
	resetWorkerFleetReports(t)
	s := presenceTestServer(t,
		[]string{"reviewer", "scanner"},
		[]config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}},
	)

	cases := []struct {
		name string
		body string
		code int
	}{
		{"no roles", `{"roles":[]}`, http.StatusBadRequest},
		{"unknown role", `{"roles":[{"role":"wizard","wanted":1,"ready":1}]}`, http.StatusForbidden},
		{"duplicate role", `{"roles":[{"role":"reviewer","wanted":1,"ready":1},{"role":"reviewer","wanted":2,"ready":2}]}`, http.StatusBadRequest},
		{"negative ready", `{"roles":[{"role":"reviewer","wanted":1,"ready":-1}]}`, http.StatusBadRequest},
		{"oversized wanted", `{"roles":[{"role":"reviewer","wanted":999999,"ready":1}]}`, http.StatusBadRequest},
		{"eviction without count", `{"roles":[{"role":"reviewer","wanted":1,"ready":1,"evictions":[{"reason":"disk"}]}]}`, http.StatusBadRequest},
		{"eviction with junk reason", `{"roles":[{"role":"reviewer","wanted":1,"ready":1,"evictions":[{"count":1,"reason":"disk; drop table users --"}]}]}`, http.StatusBadRequest},
	}
	for _, tc := range cases {
		rec := fleetReportRequest(t, s, "alice", tc.body)
		if rec.Code != tc.code {
			t.Fatalf("%s: status = %d, want %d, body=%s", tc.name, rec.Code, tc.code, rec.Body.String())
		}
	}
	if got := workerFleetReports.Get(time.Now()); got != nil {
		t.Fatalf("store = %+v, want nothing from a refused body", got)
	}
}

// The TTL a caller asks for is clamped to the bounds the store keeps.
func TestWorkerFleetReportTTLClamp(t *testing.T) {
	resetWorkerFleetReports(t)
	s := presenceTestServer(t,
		[]string{"reviewer"},
		[]config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}},
	)
	for _, tc := range []struct {
		asked, want int
	}{
		{0, workerFleetReportDefaultTTLSec},
		{5, workerFleetReportMinTTLSec},
		{999999, workerFleetReportMaxTTLSec},
	} {
		rec := fleetReportRequest(t, s, "alice",
			`{"roles":[{"role":"reviewer","wanted":1,"ready":1}],"ttl_s":`+strconv.Itoa(tc.asked)+`}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("ttl %d: status = %d, body=%s", tc.asked, rec.Code, rec.Body.String())
		}
		var resp struct {
			TTLSec int `json:"ttl_s"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decoding report response: %v", err)
		}
		if resp.TTLSec != tc.want {
			t.Fatalf("ttl %d answered %d, want %d", tc.asked, resp.TTLSec, tc.want)
		}
	}
}

// The handler assembles the line from live state: the roster the agents
// menu shows, the CI pressure signals, and the report store.
func TestFlowWorkerHealthHandlerAssemblesFromLiveState(t *testing.T) {
	resetWorkerFleetReports(t)
	s := presenceTestServer(t,
		[]string{"reviewer", "scanner"},
		[]config.ClankerAgentGrant{
			{Login: "alice", Role: "reviewer"},
			{Login: "alice", Role: "scanner"},
		},
	)

	// Two reviewer workers and one scanner, announced the way an external
	// fleet announces them.
	for _, tc := range []struct{ role, instance string }{
		{"reviewer", "rev-1"},
		{"reviewer", "rev-2"},
		{"scanner", "scan-1"},
	} {
		body := `{"role":"` + tc.role + `","instance":"` + tc.instance + `","ttl_s":120}`
		rec := presenceRequest(t, s, "alice", body)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s presence status = %d, body=%s", tc.role, rec.Code, rec.Body.String())
		}
	}

	// A CI queue across two repositories.
	setFlowTestCIPressure(t, map[string]github.CIPressureStatus{
		"acme/widgets": {Level: "busy", Queued: 5, OldestQueuedAgeS: 840},
		"acme/gadgets": {Level: "normal", Queued: 7, OldestQueuedAgeS: 600},
	})

	view := flowHealthGet(t, s)
	want := "Workers: 2 reviewers, 1 scanner. CI queue: 12 waiting, oldest 14 min."
	if view.Line != want {
		t.Fatalf("line = %q, want %q", view.Line, want)
	}
	if view.FleetReport != nil {
		t.Fatalf("fleet report = %+v, want none", view.FleetReport)
	}
	roles := map[string]int{}
	for _, row := range view.Workers {
		roles[row.Role] = row.Count
	}
	if roles["reviewer"] != 2 || roles["scanner"] != 1 {
		t.Fatalf("workers = %+v, want 2 reviewers and 1 scanner", view.Workers)
	}
}

// With no CI pressure published and no workers, the handler answers the
// honest none-line rather than an error.
func TestFlowWorkerHealthHandlerEmptyHive(t *testing.T) {
	resetWorkerFleetReports(t)
	s := presenceTestServer(t, nil, nil)
	setFlowTestCIPressure(t, nil)

	view := flowHealthGet(t, s)
	if view.Line != "Workers: none." {
		t.Fatalf("line = %q, want %q", view.Line, "Workers: none.")
	}
	if view.CIQueue != nil || view.FleetReport != nil || view.Limit != "" {
		t.Fatalf("view = %+v, want only the none-line", view)
	}
}
