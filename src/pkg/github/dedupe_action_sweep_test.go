package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stageengine/stageenginetest"
)

// dedupeActionT0 is the fixed "now" the dedupe-action sweep tests run at.
var dedupeActionT0 = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

const dedupeActionChecklistNumber = 900

// daIssue is one issue-shaped item the fixture serves.
type daIssue struct {
	Number     int
	State      string
	Body       string
	Author     string
	AuthorType string
	Labels     []string
	Assignees  []string
	CreatedAt  time.Time
	// PullRequest marks the item a pull request on the issues API.
	PullRequest bool
}

// daPR is one pull request the fixture serves.
type daPR struct {
	Number    int
	State     string
	Body      string
	Author    string
	Human     bool // carries author/human
	Labels    []string
	Base      string
	CreatedAt time.Time
	UpdatedAt time.Time
	Checks    string // "green", "red", "pending", "" (none)
	// Files maps path to patch; nil means a PR the row never gets to diff.
	Files map[string]string
}

// daComment is one comment on an issue-shaped item.
type daComment struct {
	Author     string
	AuthorType string
	Body       string
	CreatedAt  time.Time
}

// dedupeActionFixture fakes the REST surface the dedupe-action sweep reads:
// one searchable checklist issue, a set of issues and PRs, per-item comments,
// and the writes the sweep may take.
type dedupeActionFixture struct {
	t  *testing.T
	mu sync.Mutex

	checklist   daIssue
	issues      map[int]*daIssue
	prs         map[int]*daPR
	comments    map[int][]daComment
	searchHits  []int
	searchFails bool
	// wantClosed flips an issue-row guard case to expect the close: the
	// guard's input is old enough that acting over it is correct.
	wantClosed bool

	postedComments map[int][]string
	addedLabels    map[int][]string
	// closedIssues maps a closed issue or PR number to its state_reason
	// ("" when the PATCH carried none).
	closedIssues map[int]string
	unexpected   []string
}

func newDedupeActionFixture(t *testing.T) *dedupeActionFixture {
	return &dedupeActionFixture{
		t: t,
		checklist: daIssue{
			Number:     dedupeActionChecklistNumber,
			State:      "open",
			Author:     "hive-app[bot]",
			AuthorType: "Bot",
			CreatedAt:  dedupeActionT0.Add(-2 * time.Hour),
			Body: "<!-- hive:dedupe-checklist repo=o/r -->\nDecision required: yes\n\n" +
				"## Near-duplicates: close one\n\n| Keep | Merge into it | Reason |\n|---|---|---|\n\n",
		},
		issues:         map[int]*daIssue{},
		prs:            map[int]*daPR{},
		comments:       map[int][]daComment{},
		postedComments: map[int][]string{},
		addedLabels:    map[int][]string{},
		closedIssues:   map[int]string{},
	}
}

func (f *dedupeActionFixture) user(login, typ string) map[string]string {
	if login == "" {
		login = "hive-app[bot]"
	}
	if typ == "" {
		typ = "Bot"
	}
	return map[string]string{"login": login, "type": typ}
}

func (f *dedupeActionFixture) issueJSON(it *daIssue) map[string]any {
	labels := make([]map[string]string, 0, len(it.Labels))
	for _, l := range it.Labels {
		labels = append(labels, map[string]string{"name": l})
	}
	assignees := make([]map[string]string, 0, len(it.Assignees))
	for _, a := range it.Assignees {
		assignees = append(assignees, map[string]string{"login": a})
	}
	created := it.CreatedAt
	if created.IsZero() {
		created = dedupeActionT0.Add(-3 * time.Hour)
	}
	out := map[string]any{
		"number": it.Number, "state": it.State, "body": it.Body, "title": fmt.Sprintf("item %d", it.Number),
		"created_at": created.Format(time.RFC3339), "labels": labels, "assignees": assignees,
		"user": f.user(it.Author, it.AuthorType),
	}
	if it.PullRequest {
		out["pull_request"] = map[string]any{"url": "x"}
	}
	return out
}

func (f *dedupeActionFixture) prJSON(pr *daPR) map[string]any {
	labels := []map[string]any{}
	if pr.Human {
		labels = append(labels, map[string]any{"name": duplicateFixHumanLabel})
	}
	for _, l := range pr.Labels {
		labels = append(labels, map[string]any{"name": l})
	}
	state := pr.State
	if state == "" {
		state = "open"
	}
	base := pr.Base
	if base == "" {
		base = "main"
	}
	created, updated := pr.CreatedAt, pr.UpdatedAt
	if created.IsZero() {
		created = dedupeActionT0.Add(-2 * time.Hour)
	}
	if updated.IsZero() {
		updated = created
	}
	typ := "Bot"
	if !strings.HasSuffix(pr.Author, "[bot]") && pr.Author != "" {
		typ = "User"
	}
	return map[string]any{
		"number": pr.Number, "state": state, "title": fmt.Sprintf("fix %d", pr.Number), "body": pr.Body,
		"created_at": created.Format(time.RFC3339), "updated_at": updated.Format(time.RFC3339),
		"user":   f.user(pr.Author, typ),
		"base":   map[string]any{"ref": base},
		"head":   map[string]any{"sha": fmt.Sprintf("sha%d", pr.Number), "ref": fmt.Sprintf("branch-%d", pr.Number)},
		"labels": labels, "changed_files": len(pr.Files), "html_url": fmt.Sprintf("https://github.com/o/r/pull/%d", pr.Number),
	}
}

func (f *dedupeActionFixture) server() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		path := r.URL.Path
		switch {
		case r.Method == http.MethodGet && path == "/search/issues":
			if f.searchFails {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			hits := f.searchHits
			if hits == nil {
				hits = []int{f.checklist.Number}
			}
			items := make([]map[string]any, 0, len(hits))
			for _, n := range hits {
				items = append(items, map[string]any{"number": n, "repository_url": "https://api.github.com/repos/o/r"})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(items), "items": items})
		case r.Method == http.MethodGet && path == "/repos/o/r/pulls":
			out := []map[string]any{}
			for _, pr := range f.prs {
				if strings.EqualFold(pr.State, "open") || pr.State == "" {
					out = append(out, f.prJSON(pr))
				}
			}
			_ = json.NewEncoder(w).Encode(out)
		case strings.HasPrefix(path, "/repos/o/r/pulls/"):
			rest := strings.TrimPrefix(path, "/repos/o/r/pulls/")
			parts := strings.Split(rest, "/")
			n, _ := strconv.Atoi(parts[0])
			pr, ok := f.prs[n]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if len(parts) == 2 && parts[1] == "files" {
				files := []map[string]any{}
				for path, patch := range pr.Files {
					files = append(files, map[string]any{"filename": path, "patch": patch})
				}
				_ = json.NewEncoder(w).Encode(files)
				return
			}
			_ = json.NewEncoder(w).Encode(f.prJSON(pr))
		case strings.HasPrefix(path, "/repos/o/r/issues/"):
			rest := strings.TrimPrefix(path, "/repos/o/r/issues/")
			parts := strings.Split(rest, "/")
			n, _ := strconv.Atoi(parts[0])
			switch {
			case len(parts) == 1 && r.Method == http.MethodGet:
				if n == f.checklist.Number {
					_ = json.NewEncoder(w).Encode(f.issueJSON(&f.checklist))
					return
				}
				it, ok := f.issues[n]
				if !ok {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				_ = json.NewEncoder(w).Encode(f.issueJSON(it))
			case len(parts) == 1 && r.Method == http.MethodPatch:
				var req struct {
					State       *string `json:"state"`
					StateReason *string `json:"state_reason"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				if req.State != nil && *req.State == "closed" {
					reason := ""
					if req.StateReason != nil {
						reason = *req.StateReason
					}
					f.closedIssues[n] = reason
				}
				_, _ = w.Write([]byte(`{}`))
			case len(parts) == 2 && parts[1] == "comments" && r.Method == http.MethodGet:
				out := []map[string]any{}
				for i, cm := range f.comments[n] {
					out = append(out, map[string]any{
						"id": i + 1, "body": cm.Body, "created_at": cm.CreatedAt.Format(time.RFC3339),
						"user": f.user(cm.Author, cm.AuthorType),
					})
				}
				_ = json.NewEncoder(w).Encode(out)
			case len(parts) == 2 && parts[1] == "comments" && r.Method == http.MethodPost:
				var c struct{ Body string }
				_ = json.NewDecoder(r.Body).Decode(&c)
				f.postedComments[n] = append(f.postedComments[n], c.Body)
				_, _ = w.Write([]byte(`{"id":99}`))
			case len(parts) == 2 && parts[1] == "labels" && r.Method == http.MethodPost:
				var names []string
				_ = json.NewDecoder(r.Body).Decode(&names)
				f.addedLabels[n] = append(f.addedLabels[n], names...)
				_, _ = w.Write([]byte(`[]`))
			case len(parts) == 2 && parts[1] == "labels" && r.Method == http.MethodDelete:
				w.WriteHeader(http.StatusNotFound)
			case len(parts) == 3 && parts[1] == "labels" && r.Method == http.MethodDelete:
				// The close path best-effort removes the reporter-confirmation
				// label from every issue it closes; the fixture's issues never
				// carry it, so the honest answer is 404 (tolerated upstream).
				w.WriteHeader(http.StatusNotFound)
			default:
				f.unexpected = append(f.unexpected, r.Method+" "+path)
				w.WriteHeader(http.StatusNotFound)
			}
		case strings.HasPrefix(path, "/repos/o/r/commits/"):
			sha := strings.TrimSuffix(strings.TrimPrefix(path, "/repos/o/r/commits/"), "/check-runs")
			n, _ := strconv.Atoi(strings.TrimPrefix(sha, "sha"))
			pr, ok := f.prs[n]
			runs := []map[string]any{}
			if ok {
				switch pr.Checks {
				case "green":
					runs = append(runs, map[string]any{"id": 1, "name": "build", "status": "completed", "conclusion": "success"})
				case "red":
					runs = append(runs, map[string]any{"id": 1, "name": "build", "status": "completed", "conclusion": "failure"})
				case "pending":
					runs = append(runs, map[string]any{"id": 1, "name": "build", "status": "in_progress"})
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "check_runs": runs})
		case strings.HasPrefix(path, "/repos/o/r/labels/"):
			_, _ = w.Write([]byte(`{"name":"x"}`))
		default:
			f.unexpected = append(f.unexpected, r.Method+" "+path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

func (f *dedupeActionFixture) run(t *testing.T, mutate func(*DedupeActionSweepOptions)) *DedupeActionSweepResult {
	t.Helper()
	srv := f.server()
	defer srv.Close()
	c := newTestClient(t, srv, "o", []string{"r"})
	c.SetAppBotLogin("hive-app[bot]")
	// A recording sink, so the escalate path's park does not drive the real
	// stage engine into label writes the fixture does not model.
	c.SetStageFactSink(&stageenginetest.Recorder{})
	opts := DedupeActionSweepOptions{Now: func() time.Time { return dedupeActionT0 }}
	if mutate != nil {
		mutate(&opts)
	}
	res, err := c.SweepDedupeChecklistActions(context.Background(), opts)
	if err != nil {
		t.Fatalf("SweepDedupeChecklistActions: %v", err)
	}
	if len(f.unexpected) > 0 {
		t.Fatalf("unexpected requests: %v", f.unexpected)
	}
	return res
}

func (f *dedupeActionFixture) issueRow(subject, survivor int) {
	f.checklist.Body += fmt.Sprintf("- [ ] #%d — close as superseded by #%d\n", subject, survivor)
}

func (f *dedupeActionFixture) prRow(subject, survivor int) {
	f.checklist.Body += fmt.Sprintf("- [ ] PR #%d — close as superseded by PR #%d\n", subject, survivor)
}

func TestParseDedupeActionRows(t *testing.T) {
	body := "<!-- hive:dedupe-checklist repo=o/r -->\nDecision required: yes\n\n" +
		"- [ ] #12 — close as superseded by #13\n" +
		"- [x] #14 — close as superseded by #15\n" +
		"- [ ] PR #16 — close as superseded by PR #17\n" +
		"- [ ] PR #18 - close as superseded by PR #19\n" +
		"- [ ] PR #20 – close as superseded by PR #21\n" +
		"- [ ] PR #22 — close as superseded by #23\n" +
		"- [ ] #24 — close as superseded by #24\n" +
		"- [ ] #1267 and #1276 — same unguarded filter; one PR can close both\n" +
		"- [ ] PR #1733 fixes exactly the error #1432 reports — add `Fixes #1432` to the PR body\n" +
		"- [ ] #1444 — reporter says it is fixed now\n" +
		"- #1753 and #1708 — related but distinct\n"
	got := ParseDedupeActionRows(body)
	want := []DedupeActionRow{
		{Kind: DedupeActionRowIssue, Line: 3, Subject: 12, Survivor: 13},
		{Kind: DedupeActionRowPull, Line: 5, Subject: 16, Survivor: 17},
		{Kind: DedupeActionRowPull, Line: 6, Subject: 18, Survivor: 19},
		{Kind: DedupeActionRowPull, Line: 7, Subject: 20, Survivor: 21},
	}
	if len(got) != len(want) {
		t.Fatalf("rows = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("row %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestDuplicateFixAddsNothing(t *testing.T) {
	for _, tc := range []struct {
		name          string
		dup, survivor map[string]string
		want          bool
	}{
		{"identical", map[string]string{"a": "+1"}, map[string]string{"a": "+1"}, true},
		{"survivor is a superset", map[string]string{"a": "+1"}, map[string]string{"a": "+1", "b": "+2"}, true},
		{"dup adds a file", map[string]string{"a": "+1", "c": "+3"}, map[string]string{"a": "+1", "b": "+2"}, false},
		{"dup patch differs", map[string]string{"a": "+1"}, map[string]string{"a": "+2"}, false},
		{"withheld patch is not evidence", map[string]string{"a": ""}, map[string]string{"a": ""}, false},
		{"empty maps", map[string]string{}, map[string]string{"a": "+1"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := duplicateFixAddsNothing(tc.dup, tc.survivor); got != tc.want {
				t.Fatalf("duplicateFixAddsNothing = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSweepDedupeChecklistActions_PRRowClosesThroughDuplicateFixPath(t *testing.T) {
	f := newDedupeActionFixture(t)
	f.checklist.Body += "## PR twins that name no common issue\n\n"
	f.prRow(31, 30)
	f.prs[30] = &daPR{Number: 30, Author: "hive-app[bot]", Checks: "green",
		Files: map[string]string{"src/a.go": "@@ -1 +1 @@\n+fix", "src/b.go": "@@ -1 +1 @@\n+also"}}
	f.prs[31] = &daPR{Number: 31, Author: "hive-app[bot]", Checks: "green",
		Files: map[string]string{"src/a.go": "@@ -1 +1 @@\n+fix", "src/b.go": "@@ -1 +1 @@\n+also"}}

	res := f.run(t, nil)
	if res.Rows != 1 || res.Closed != 1 || res.Actions != 1 || res.Skipped != 0 {
		t.Fatalf("result = %+v, want one closed PR row", res)
	}
	if reason := f.closedIssues[31]; reason != "" {
		t.Fatalf("PR close carried state_reason %q, want none", reason)
	}
	if got := f.addedLabels[31]; len(got) != 1 || got[0] != SupersededLabel {
		t.Fatalf("labels on 31 = %v, want [%s]", got, SupersededLabel)
	}
	cs := f.postedComments[31]
	if len(cs) != 1 || !strings.Contains(cs[0], duplicateFixMarker) ||
		!strings.Contains(cs[0], "Superseded by #30") || !strings.Contains(cs[0], "dedupe checklist #900") {
		t.Fatalf("comments on 31 = %v", cs)
	}
	if _, closed := f.closedIssues[30]; closed {
		t.Fatal("the survivor must stay open")
	}
}

func TestSweepDedupeChecklistActions_PRRowWithOwnContentNotActedOn(t *testing.T) {
	for _, tc := range []struct {
		name string
		dup  map[string]string
	}{
		{"an extra file", map[string]string{"src/a.go": "+fix", "src/c.go": "+mine"}},
		{"a different hunk", map[string]string{"src/a.go": "+different"}},
		{"a withheld patch", map[string]string{"src/a.go": ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDedupeActionFixture(t)
			f.prRow(31, 30)
			f.prs[30] = &daPR{Number: 30, Author: "hive-app[bot]", Checks: "green", Files: map[string]string{"src/a.go": "+fix"}}
			f.prs[31] = &daPR{Number: 31, Author: "hive-app[bot]", Checks: "green", Files: tc.dup}
			res := f.run(t, nil)
			if res.Closed != 0 || res.Actions != 0 || res.Skipped != 1 {
				t.Fatalf("result = %+v, want the row left for a person", res)
			}
			if len(f.postedComments[31]) != 0 || len(f.closedIssues) != 0 {
				t.Fatalf("comments=%v closed=%v, want nothing written", f.postedComments[31], f.closedIssues)
			}
		})
	}
}

func TestSweepDedupeChecklistActions_PRRowGuards(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mutate   func(*dedupeActionFixture)
		wantSkip bool
	}{
		{"different base branch", func(f *dedupeActionFixture) { f.prs[30].Base = "release-1.0" }, true},
		{"subject closed", func(f *dedupeActionFixture) { f.prs[31].State = "closed" }, true},
		{"survivor closed", func(f *dedupeActionFixture) { f.prs[30].State = "closed" }, true},
		{"held subject", func(f *dedupeActionFixture) { f.prs[31].Labels = []string{"hold"} }, true},
		{"adoption pair", func(f *dedupeActionFixture) { f.prs[31].Body = "Supersedes #30" }, true},
		{"already commented", func(f *dedupeActionFixture) {
			f.comments[31] = []daComment{{Author: "hive-app[bot]", AuthorType: "Bot", Body: duplicateFixMarker + "\nSuperseded by #30.", CreatedAt: dedupeActionT0.Add(-time.Hour)}}
		}, true},
		{"human subject commented not closed", func(f *dedupeActionFixture) { f.prs[31].Human = true; f.prs[31].Author = "alice" }, false},
		{"survivor red, subject green escalates", func(f *dedupeActionFixture) { f.prs[30].Checks = "red"; f.prs[31].Checks = "green" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDedupeActionFixture(t)
			f.prRow(31, 30)
			f.prs[30] = &daPR{Number: 30, Author: "hive-app[bot]", Checks: "green", Files: map[string]string{"a": "+1"}}
			f.prs[31] = &daPR{Number: 31, Author: "hive-app[bot]", Checks: "pending", Files: map[string]string{"a": "+1"}}
			tc.mutate(f)
			res := f.run(t, nil)
			if res.Rows != 1 {
				t.Fatalf("rows = %d, want 1", res.Rows)
			}
			if tc.wantSkip {
				if res.Skipped != 1 || res.Actions != 0 {
					t.Fatalf("result = %+v, want one skip and no write", res)
				}
				if len(f.postedComments[31]) != 0 || len(f.closedIssues) != 0 {
					t.Fatalf("comments=%v closed=%v, want nothing written", f.postedComments[31], f.closedIssues)
				}
				return
			}
			// An action through the duplicate-fix path: never a raw close of
			// the row without the sweep's own comment.
			if len(f.postedComments[31]) != 1 || !strings.Contains(f.postedComments[31][0], duplicateFixMarker) {
				t.Fatalf("comments on 31 = %v, want the duplicate-fix notice", f.postedComments[31])
			}
			switch tc.name {
			case "human subject commented not closed":
				if _, closed := f.closedIssues[31]; closed {
					t.Fatal("a person's PR must never be closed")
				}
				if !strings.Contains(f.postedComments[31][0], "Leaving open") {
					t.Fatalf("comment = %q, want the human flavour", f.postedComments[31][0])
				}
				if res.Commented != 1 || res.Closed != 0 {
					t.Fatalf("result = %+v, want one comment and no close", res)
				}
			case "survivor red, subject green escalates":
				if _, closed := f.closedIssues[31]; closed {
					t.Fatal("an escalated pair is parked, not closed")
				}
				if got := f.addedLabels[31]; len(got) == 0 {
					t.Fatal("the escalated PR must be parked with labels")
				}
				if !strings.Contains(f.postedComments[31][0], "#30 is the survivor") {
					t.Fatalf("comment = %q, want the survivor named for the park release", f.postedComments[31][0])
				}
				if res.Escalated != 1 || res.Closed != 0 {
					t.Fatalf("result = %+v, want one escalation and no close", res)
				}
			}
		})
	}
}

func TestSweepDedupeChecklistActions_IssueRowClosesHiveFiledIssue(t *testing.T) {
	f := newDedupeActionFixture(t)
	f.issueRow(51, 52)
	f.issues[51] = &daIssue{Number: 51, State: "open", Author: "hive-app[bot]", AuthorType: "Bot", Body: "fix the flake"}
	f.issues[52] = &daIssue{Number: 52, State: "open", Author: "hive-app[bot]", AuthorType: "Bot", Body: "fix the flake, broader"}

	res := f.run(t, nil)
	if res.Rows != 1 || res.Closed != 1 || res.Actions != 1 || res.Skipped != 0 {
		t.Fatalf("result = %+v, want one closed issue row", res)
	}
	if reason := f.closedIssues[51]; reason != IssueStateReasonNotPlanned {
		t.Fatalf("state_reason = %q, want %q", reason, IssueStateReasonNotPlanned)
	}
	cs := f.postedComments[51]
	if len(cs) != 1 || !strings.Contains(cs[0], dedupeActionCloseMarker) || !strings.Contains(cs[0], "superseded by #52") {
		t.Fatalf("comments on 51 = %v", cs)
	}
	if _, closed := f.closedIssues[52]; closed {
		t.Fatal("the survivor must stay open")
	}
}

func TestSweepDedupeChecklistActions_IssueRowGuards(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*dedupeActionFixture)
	}{
		{"a person's issue is never closed", func(f *dedupeActionFixture) {
			f.issues[51] = &daIssue{Number: 51, State: "open", Author: "alice", AuthorType: "User"}
		}},
		{"another bot's issue is never closed", func(f *dedupeActionFixture) {
			f.issues[51] = &daIssue{Number: 51, State: "open", Author: "renovate[bot]", AuthorType: "Bot"}
		}},
		{"assignee is a claim", func(f *dedupeActionFixture) {
			f.issues[51].Assignees = []string{"alice"}
		}},
		{"claimed-by-human label is a claim", func(f *dedupeActionFixture) {
			f.issues[51].Labels = []string{claimedByHumanLabel}
		}},
		{"an open pull request", func(f *dedupeActionFixture) {
			f.prs[60] = &daPR{Number: 60, Author: "hive-app[bot]", Body: "Fixes #51"}
		}},
		{"a hold label", func(f *dedupeActionFixture) {
			f.issues[51].Labels = []string{"hold"}
		}},
		{"a person's comment newer than the checklist", func(f *dedupeActionFixture) {
			f.comments[51] = []daComment{{Author: "alice", AuthorType: "User", Body: "still reproduces", CreatedAt: dedupeActionT0.Add(-1 * time.Hour)}}
		}},
		{"a person's comment older than the checklist is fine to act over", func(f *dedupeActionFixture) {
			f.comments[51] = []daComment{{Author: "alice", AuthorType: "User", Body: "also seen on :next", CreatedAt: dedupeActionT0.Add(-48 * time.Hour)}}
			f.wantClosed = true
		}},
		{"reopened after a hive close", func(f *dedupeActionFixture) {
			f.comments[51] = []daComment{{Author: "hive-app[bot]", AuthorType: "Bot", Body: dedupeActionCloseMarker + "\nclosed before", CreatedAt: dedupeActionT0.Add(-90 * time.Minute)}}
		}},
		{"survivor closed", func(f *dedupeActionFixture) {
			f.issues[52].State = "closed"
		}},
		{"row names a pull request", func(f *dedupeActionFixture) {
			f.issues[51].PullRequest = true
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDedupeActionFixture(t)
			f.issueRow(51, 52)
			f.issues[51] = &daIssue{Number: 51, State: "open", Author: "hive-app[bot]", AuthorType: "Bot", Body: "fix the flake"}
			f.issues[52] = &daIssue{Number: 52, State: "open", Author: "hive-app[bot]", AuthorType: "Bot", Body: "broader"}
			tc.mutate(f)
			res := f.run(t, nil)
			if f.wantClosed {
				if res.Closed != 1 {
					t.Fatalf("result = %+v, want the old comment acted over", res)
				}
				return
			}
			if res.Closed != 0 || res.Actions != 0 || res.Skipped != 1 {
				t.Fatalf("result = %+v, want the row left for a person", res)
			}
			if len(f.postedComments[51]) != 0 || len(f.closedIssues) != 0 {
				t.Fatalf("comments=%v closed=%v, want nothing written", f.postedComments[51], f.closedIssues)
			}
		})
	}
}

func TestSweepDedupeChecklistActions_ChecklistByAnyoneElseIsIgnored(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*dedupeActionFixture)
	}{
		{"a person wrote it", func(f *dedupeActionFixture) {
			f.checklist.Author, f.checklist.AuthorType = "alice", "User"
		}},
		{"another bot wrote it", func(f *dedupeActionFixture) {
			f.checklist.Author, f.checklist.AuthorType = "renovate[bot]", "Bot"
		}},
		{"the marker is not the first line", func(f *dedupeActionFixture) {
			f.checklist.Body = "notes first\n" + f.checklist.Body
		}},
		{"a person closed the checklist", func(f *dedupeActionFixture) {
			f.checklist.State = "closed"
		}},
		{"the marker names another repo", func(f *dedupeActionFixture) {
			f.checklist.Body = strings.Replace(f.checklist.Body, "repo=o/r", "repo=o/other", 1)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDedupeActionFixture(t)
			f.issueRow(51, 52)
			f.prRow(31, 30)
			f.issues[51] = &daIssue{Number: 51, State: "open", Author: "hive-app[bot]", AuthorType: "Bot"}
			f.issues[52] = &daIssue{Number: 52, State: "open", Author: "hive-app[bot]", AuthorType: "Bot"}
			f.prs[30] = &daPR{Number: 30, Author: "hive-app[bot]", Checks: "green", Files: map[string]string{"a": "+1"}}
			f.prs[31] = &daPR{Number: 31, Author: "hive-app[bot]", Checks: "green", Files: map[string]string{"a": "+1"}}
			tc.mutate(f)
			res := f.run(t, nil)
			if res.Checklists != 0 || res.Rows != 0 || res.Actions != 0 {
				t.Fatalf("result = %+v, want the checklist ignored", res)
			}
			if len(f.postedComments) != 0 || len(f.closedIssues) != 0 {
				t.Fatalf("comments=%v closed=%v, want nothing written", f.postedComments, f.closedIssues)
			}
		})
	}
}

func TestSweepDedupeChecklistActions_NonParsingRowStaysARecommendation(t *testing.T) {
	f := newDedupeActionFixture(t)
	f.checklist.Body += "- [ ] #51 looks like a duplicate of #52, consider closing\n" +
		"- [ ] PR #31 and PR #30 say the same thing\n"
	f.issues[51] = &daIssue{Number: 51, State: "open", Author: "hive-app[bot]", AuthorType: "Bot"}
	res := f.run(t, nil)
	if res.Rows != 0 || res.Actions != 0 || res.Skipped != 0 {
		t.Fatalf("result = %+v, want no parsed rows", res)
	}
	if len(f.postedComments) != 0 || len(f.closedIssues) != 0 {
		t.Fatal("a row that does not parse must not be acted on")
	}
}

func TestSweepDedupeChecklistActions_TickedRowIsDone(t *testing.T) {
	f := newDedupeActionFixture(t)
	f.checklist.Body += "- [x] #51 — close as superseded by #52\n"
	f.issues[51] = &daIssue{Number: 51, State: "open", Author: "hive-app[bot]", AuthorType: "Bot"}
	res := f.run(t, nil)
	if res.Rows != 0 || res.Actions != 0 {
		t.Fatalf("result = %+v, want the ticked row to cost nothing", res)
	}
}

func TestSweepDedupeChecklistActions_CapBoundsWritesPerSweep(t *testing.T) {
	f := newDedupeActionFixture(t)
	f.issueRow(51, 52)
	f.issueRow(53, 52)
	f.issues[51] = &daIssue{Number: 51, State: "open", Author: "hive-app[bot]", AuthorType: "Bot"}
	f.issues[53] = &daIssue{Number: 53, State: "open", Author: "hive-app[bot]", AuthorType: "Bot"}
	f.issues[52] = &daIssue{Number: 52, State: "open", Author: "hive-app[bot]", AuthorType: "Bot"}
	res := f.run(t, func(opts *DedupeActionSweepOptions) { opts.MaxActions = 1 })
	if res.Closed != 1 || res.Actions != 1 {
		t.Fatalf("result = %+v, want exactly one action under the cap", res)
	}
}

func TestSweepDedupeChecklistActions_SearchFailureSurfacesAndIsNoWrite(t *testing.T) {
	f := newDedupeActionFixture(t)
	f.issueRow(51, 52)
	f.issues[51] = &daIssue{Number: 51, State: "open", Author: "hive-app[bot]", AuthorType: "Bot"}
	f.searchFails = true
	srv := f.server()
	defer srv.Close()
	c := newTestClient(t, srv, "o", []string{"r"})
	c.SetAppBotLogin("hive-app[bot]")
	if _, err := c.SweepDedupeChecklistActions(context.Background(), DedupeActionSweepOptions{Now: func() time.Time { return dedupeActionT0 }}); err == nil {
		t.Fatal("want the search failure surfaced")
	}
	if len(f.closedIssues) != 0 || len(f.postedComments) != 0 {
		t.Fatal("a failed search must not write")
	}
}

func TestSweepDedupeChecklistActions_NilClientErrors(t *testing.T) {
	var c *Client
	if _, err := c.SweepDedupeChecklistActions(context.Background(), DedupeActionSweepOptions{}); err == nil {
		t.Fatal("nil client must error")
	}
}
