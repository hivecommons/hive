package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestContributeRunsPRAuthors pins #24967's data path end to end: a fix-pr
// run recorded for a PR authored by someone else carries that author on the
// row served by GET /api/contribute/runs, a run on the contributor's own PR
// carries their login (from which the row is marked "own"), and an older
// record written before the field existed returns none and still renders.
func TestContributeRunsPRAuthors(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, taskRunLogFileName)
	s := &Server{authToken: "secret", contributeHub: &ContributeWSHub{taskRunLogFile: path}}
	hub := s.contributeHub
	alice := &ContributorConnection{profile: &ContributorProfile{GitHubUsername: "alice"}}
	now := time.Now()

	// An older rework record without the field: the reader must not invent
	// authors for it. Seeded first: WriteFile replaces the log, so the
	// recorded runs below must append after it.
	old := TaskRunRecord{TaskID: "fix-old", Kind: taskKindFixPR, Username: "alice",
		TS: now.Add(-3 * time.Hour).UTC().Format(time.RFC3339), Outcome: outcomeFailed, FixPRs: []string{"org/one#40"}}
	line, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, fixTaskRunLogFileName), append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	// A rework run by alice on bob's PR, and one on alice's own PR, both
	// through the recording path a settled fix-pr dispatch takes.
	hub.recordFixTaskRun(alice, "fix-bobs", []WSFixPR{{Repo: "org/one", Number: 10, Author: "bob"}},
		now.Add(-time.Hour), fixRunResult{Outcome: outcomeCompleted, Push: fixPushPushed})
	hub.recordFixTaskRun(alice, "fix-own", []WSFixPR{{Repo: "org/one", Number: 30, Author: "Alice"}},
		now.Add(-2*time.Hour), fixRunResult{Outcome: outcomeCompleted, Push: fixPushNone})

	req := httptest.NewRequest(http.MethodGet, "/api/contribute/runs?username=alice", nil)
	w := httptest.NewRecorder()
	s.handleContributeRuns(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("run history: %d %s", w.Code, w.Body.String())
	}
	var got struct {
		Runs []TaskRunRecord `json:"runs"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	authors := map[string][]string{}
	for _, r := range got.Runs {
		authors[r.TaskID] = r.FixPRAuthors
	}
	// Bob's PR names bob; the own PR names the contributor (the render marks
	// it "(own PR)" from exactly this); the older record has no field.
	if want := []string{"bob"}; !equalStrings(authors["fix-bobs"], want) {
		t.Errorf("fix-bobs pr_authors = %v, want %v", authors["fix-bobs"], want)
	}
	if want := []string{"Alice"}; !equalStrings(authors["fix-own"], want) {
		t.Errorf("fix-own pr_authors = %v, want %v", authors["fix-own"], want)
	}
	if authors["fix-old"] != nil {
		t.Errorf("fix-old pr_authors = %v, want none (record written before the field existed)", authors["fix-old"])
	}
	// The field is named pr_authors on the wire, as the issue specifies.
	if !strings.Contains(w.Body.String(), `"pr_authors"`) {
		t.Error("response does not carry the pr_authors field")
	}

	// A rerouted fix records where the PR came from, so the row can say
	// "rerouted from @x" instead of a bare author.
	hub.recordFixTaskRun(alice, "fix-rerouted", []WSFixPR{{Repo: "org/one", Number: 50, Author: "erin", RerouteFrom: "erin"}},
		now.Add(-30*time.Minute), fixRunResult{Outcome: outcomeFailed})
	req = httptest.NewRequest(http.MethodGet, "/api/contribute/runs?username=alice", nil)
	w = httptest.NewRecorder()
	s.handleContributeRuns(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("run history after reroute: %d %s", w.Code, w.Body.String())
	}
	got = struct {
		Runs []TaskRunRecord `json:"runs"`
	}{}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	for _, r := range got.Runs {
		if r.TaskID == "fix-rerouted" {
			if want := []string{"erin"}; !equalStrings(r.FixPRAuthors, want) {
				t.Errorf("fix-rerouted pr_authors = %v, want %v", r.FixPRAuthors, want)
			}
			if want := []string{"erin"}; !equalStrings(r.FixPRRerouteFrom, want) {
				t.Errorf("fix-rerouted pr_rerouted_from = %v, want %v", r.FixPRRerouteFrom, want)
			}
		}
	}
}

// TestFixTaskRunRecordsPRAuthors covers the per-PR bookkeeping on the record
// itself: authors stay parallel to the PR refs, a PR whose author is unknown
// keeps its slot empty, and a run where no PR has an author omits the field
// entirely (older readers see no change).
func TestFixTaskRunRecordsPRAuthors(t *testing.T) {
	dir := t.TempDir()
	hub := &ContributeWSHub{taskRunLogFile: filepath.Join(dir, taskRunLogFileName)}
	alice := &ContributorConnection{profile: &ContributorProfile{GitHubUsername: "alice"}}
	hub.recordFixTaskRun(alice, "fix-mixed", []WSFixPR{
		{Repo: "org/one", Number: 1, Author: "bob"},
		{Repo: "org/two", Number: 2},
	}, time.Now().Add(-time.Hour), fixRunResult{Outcome: outcomeCompleted})
	hub.recordFixTaskRun(alice, "fix-none", []WSFixPR{
		{Repo: "org/three", Number: 3},
	}, time.Now().Add(-30*time.Minute), fixRunResult{Outcome: outcomeFailed})

	data, err := os.ReadFile(filepath.Join(dir, fixTaskRunLogFileName))
	if err != nil {
		t.Fatal(err)
	}
	var rows []TaskRunRecord
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var rec TaskRunRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("unmarshal %q: %v", line, err)
		}
		rows = append(rows, rec)
	}
	if len(rows) != 2 {
		t.Fatalf("recorded %d rows, want 2", len(rows))
	}
	var mixed, none *TaskRunRecord
	for i := range rows {
		switch rows[i].TaskID {
		case "fix-mixed":
			mixed = &rows[i]
		case "fix-none":
			none = &rows[i]
		}
	}
	if mixed == nil || none == nil {
		t.Fatalf("rows missing: %+v", rows)
	}
	if want := []string{"bob", ""}; !equalStrings(mixed.FixPRAuthors, want) {
		t.Errorf("fix-mixed pr_authors = %v, want %v (parallel to fix_prs, empty for the unknown author)", mixed.FixPRAuthors, want)
	}
	if len(mixed.FixPRs) != 2 || mixed.FixPRs[0] != "org/one#1" || mixed.FixPRs[1] != "org/two#2" {
		t.Errorf("fix-mixed fix_prs = %v", mixed.FixPRs)
	}
	if none.FixPRAuthors != nil {
		t.Errorf("fix-none pr_authors = %v, want omitted (no PR has a known author)", none.FixPRAuthors)
	}
}
