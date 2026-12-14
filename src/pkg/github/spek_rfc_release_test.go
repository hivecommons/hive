package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/spekmarker"
)

const (
	spekReleaseBot      = "hive-app[bot]"
	spekReleaseRFC      = 10
	spekReleaseArtifact = "hive/spec/diamond"
	spekReleaseUmbrella = "<!-- spek:publish name=diamond artifact_id=hive/spec/diamond target=github -->"
)

type spekFakeIssue struct {
	Number int
	ID     int64
	Title  string
	Body   string
	State  string
	Labels []string
	Author string
}

// spekReleaseServer is a minimal GitHub for the release pass: issues,
// sub-issues, blocked-by links and labels in one repo, o/r.
type spekReleaseServer struct {
	t         *testing.T
	srv       *httptest.Server
	mu        sync.Mutex
	issues    map[int]*spekFakeIssue
	next      int
	subs      map[int][]int
	blockedBy map[int][]int64
	created   []int
	rfcEdits  int
	requests  int
	// repoLabels are the labels GET /repos/o/r/labels lists.
	repoLabels []string
	// failBlockedBy makes that many blocked-by POSTs fail with 422.
	failBlockedBy int
	// blockedByPosts counts blocked-by POSTs that succeeded.
	blockedByPosts int
}

func newSpekReleaseServer(t *testing.T) *spekReleaseServer {
	t.Helper()
	s := &spekReleaseServer{t: t, issues: map[int]*spekFakeIssue{}, next: 100, subs: map[int][]int{}, blockedBy: map[int][]int64{}}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *spekReleaseServer) add(is spekFakeIssue) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if is.ID == 0 {
		is.ID = int64(is.Number) * 1000
	}
	if is.State == "" {
		is.State = "open"
	}
	if is.Author == "" {
		is.Author = spekReleaseBot
	}
	s.issues[is.Number] = &is
}

func (s *spekReleaseServer) json(is *spekFakeIssue) map[string]any {
	labels := make([]map[string]any, 0, len(is.Labels))
	for _, l := range is.Labels {
		labels = append(labels, map[string]any{"name": l})
	}
	return map[string]any{
		"number": is.Number, "id": is.ID, "title": is.Title, "body": is.Body, "state": is.State,
		"labels": labels, "user": map[string]any{"login": is.Author},
		"html_url":       "https://github.com/o/r/issues/" + strconv.Itoa(is.Number),
		"repository_url": "https://api.github.com/repos/o/r",
	}
}

func (s *spekReleaseServer) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests++
	w.Header().Set("Content-Type", "application/json")
	const prefix = "/repos/o/r/"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, prefix), "/")
	switch {
	case len(parts) == 1 && parts[0] == "labels" && r.Method == http.MethodGet:
		out := []map[string]any{}
		for _, l := range s.repoLabels {
			out = append(out, map[string]any{"name": l})
		}
		_ = json.NewEncoder(w).Encode(out)
	case parts[0] == "labels":
		_ = json.NewEncoder(w).Encode(map[string]any{"name": strings.Join(parts[1:], "/")})
	case len(parts) == 1 && parts[0] == "issues" && r.Method == http.MethodGet:
		state := r.URL.Query().Get("state")
		if state == "" {
			state = "open"
		}
		out := []map[string]any{}
		for n := 1; n <= s.next; n++ {
			if is, ok := s.issues[n]; ok && (state == "all" || is.State == state) {
				out = append(out, s.json(is))
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	case len(parts) == 1 && parts[0] == "issues" && r.Method == http.MethodPost:
		var req struct {
			Title  string   `json:"title"`
			Body   string   `json:"body"`
			Labels []string `json:"labels"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		s.next++
		is := &spekFakeIssue{Number: s.next, ID: int64(s.next) * 1000, Title: req.Title, Body: req.Body, State: "open", Labels: req.Labels, Author: spekReleaseBot}
		s.issues[is.Number] = is
		s.created = append(s.created, is.Number)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(s.json(is))
	case len(parts) >= 2 && parts[0] == "issues":
		n, _ := strconv.Atoi(parts[1])
		is, ok := s.issues[n]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch {
		case len(parts) == 2 && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(s.json(is))
		case len(parts) == 2 && r.Method == http.MethodPatch:
			var req struct {
				Body *string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Body != nil {
				is.Body = *req.Body
			}
			if n == spekReleaseRFC {
				s.rfcEdits++
			}
			_ = json.NewEncoder(w).Encode(s.json(is))
		case len(parts) == 3 && parts[2] == "sub_issues" && r.Method == http.MethodGet:
			out := []map[string]any{}
			for _, c := range s.subs[n] {
				out = append(out, s.json(s.issues[c]))
			}
			_ = json.NewEncoder(w).Encode(out)
		case len(parts) == 3 && parts[2] == "sub_issues" && r.Method == http.MethodPost:
			var req struct {
				SubIssueID int64 `json:"sub_issue_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			s.subs[n] = append(s.subs[n], s.numberOfID(req.SubIssueID))
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(s.json(is))
		case len(parts) == 4 && parts[2] == "dependencies" && parts[3] == "blocked_by" && r.Method == http.MethodGet:
			out := []map[string]any{}
			for _, id := range s.blockedBy[n] {
				if b, ok := s.issues[s.numberOfID(id)]; ok {
					out = append(out, s.json(b))
				}
			}
			_ = json.NewEncoder(w).Encode(out)
		case len(parts) == 4 && parts[2] == "dependencies" && parts[3] == "blocked_by" && r.Method == http.MethodPost:
			if s.failBlockedBy > 0 {
				s.failBlockedBy--
				w.WriteHeader(http.StatusUnprocessableEntity)
				_ = json.NewEncoder(w).Encode(map[string]any{"message": "dependency write refused"})
				return
			}
			var req struct {
				IssueID int64 `json:"issue_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			s.blockedBy[n] = append(s.blockedBy[n], req.IssueID)
			s.blockedByPosts++
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(s.json(is))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (s *spekReleaseServer) numberOfID(id int64) int {
	for n, is := range s.issues {
		if is.ID == id {
			return n
		}
	}
	return 0
}

// taskOf returns the plan task id an issue's Spek child marker names.
func (s *spekReleaseServer) taskOf(n int) string {
	m, ok := spekmarker.Parse(s.issues[n].Body)
	if !ok || !m.IsChild() || m.ArtifactID != spekReleaseArtifact {
		return ""
	}
	return m.Task
}

// diamondPlan is a -> {b, c} -> d, listed out of dependency order.
func diamondPlan() []spekmarker.PlanTask {
	return []spekmarker.PlanTask{
		{ID: "d", Title: "Task D", Body: "Build D.", DependsOn: []string{"b", "c"}},
		{ID: "b", Title: "Task B", Body: "Build B.", DependsOn: []string{"a"}, Acceptance: []string{"B works"}},
		{ID: "a", Title: "Task A", Body: "Build A."},
		{ID: "c", Title: "Task C", Body: "Build C.", DependsOn: []string{"a"}},
	}
}

func diamondRFCBody(t *testing.T) string {
	t.Helper()
	block, err := spekmarker.FormatPlan(diamondPlan())
	if err != nil {
		t.Fatal(err)
	}
	return "## Overview\n\nDiamond.\n\n## Children\n\n- [ ] `d` — Task D\n- [ ] `b` — Task B\n- [ ] `a` — Task A\n- [ ] `c` — Task C\n\n" +
		spekReleaseUmbrella + "\n\n" + block
}

func newSpekReleaseClient(t *testing.T, s *spekReleaseServer) *Client {
	t.Helper()
	prev := SplitParentsPath
	SplitParentsPath = filepath.Join(t.TempDir(), "split-parents.json")
	t.Cleanup(func() { SplitParentsPath = prev })
	spekRFCReleaseState.Lock()
	spekRFCReleaseState.settled = map[string]time.Time{}
	spekRFCReleaseState.Unlock()
	c := NewClientForTest(s.srv.URL, "o", []string{"r"}, testLogger())
	c.SetAppBotLogin(spekReleaseBot)
	return c
}

func spekReleaseResult(labels ...string) *ActionableResult {
	result := &ActionableResult{}
	result.Issues = IssueResultFromItems([]Issue{{Repo: "o/r", Number: spekReleaseRFC, Labels: labels}})
	return result
}

func runSpekRelease(t *testing.T, c *Client, labels ...string) SpekRFCReleaseResult {
	t.Helper()
	return ReleaseSpekRFCs(context.Background(), c, spekReleaseResult(labels...), testLogger())
}

// A released RFC files one child per task, in dependency order, each a
// sub-issue of the RFC with blocked-by links to its dependencies' children;
// the RFC's checklist names the issues and the family is marked separate.
// A second pass files nothing and edits nothing.
func TestReleaseSpekRFCs_DiamondFilesChildrenInOrder(t *testing.T) {
	s := newSpekReleaseServer(t)
	s.add(spekFakeIssue{Number: spekReleaseRFC, Title: "[dashboard] RFC: Diamond", Body: diamondRFCBody(t), Labels: []string{HumanAckLabel}})
	c := newSpekReleaseClient(t, s)

	res := runSpekRelease(t, c, HumanAckLabel)
	if res.Filed != 4 || res.Errors != 0 || res.Edited != 1 {
		t.Fatalf("result = %+v, want 4 filed, 1 RFC edit, no errors", res)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	byTask := map[string]int{}
	pos := map[string]int{}
	for i, n := range s.created {
		task := s.taskOf(n)
		if task == "" {
			t.Fatalf("child #%d carries no Spek child marker for the artifact: %q", n, s.issues[n].Body)
		}
		byTask[task], pos[task] = n, i
		if parentRepo, p := ParseParentMarkerRef(s.issues[n].Body); p != spekReleaseRFC || parentRepo != "" {
			t.Fatalf("child #%d parent marker = %q#%d, want #%d", n, parentRepo, p, spekReleaseRFC)
		}
		if got := ParseCreditMarker(s.issues[n].Body); len(got) != 1 || got[0] != CreditSpektacular {
			t.Fatalf("child #%d credit = %v, want [spektacular]", n, got)
		}
	}
	if len(byTask) != 4 {
		t.Fatalf("children by task = %v, want a, b, c, d once each", byTask)
	}
	if !(pos["a"] < pos["b"] && pos["a"] < pos["c"] && pos["b"] < pos["d"] && pos["c"] < pos["d"]) {
		t.Fatalf("filing order = %v, want a before b and c, both before d", pos)
	}
	if got := s.subs[spekReleaseRFC]; len(got) != 4 {
		t.Fatalf("RFC sub-issues = %v, want all four children", got)
	}
	id := func(task string) int64 { return s.issues[byTask[task]].ID }
	wantBlockers := map[string][]int64{"a": nil, "b": {id("a")}, "c": {id("a")}, "d": {id("b"), id("c")}}
	for task, want := range wantBlockers {
		got := s.blockedBy[byTask[task]]
		if len(got) != len(want) {
			t.Fatalf("task %s blocked by ids %v, want %v", task, got, want)
		}
		for _, w := range want {
			found := false
			for _, g := range got {
				found = found || g == w
			}
			if !found {
				t.Fatalf("task %s blocked by ids %v, want %v", task, got, want)
			}
		}
	}
	if got := s.issues[byTask["a"]].Title; got != "[spektacular] Task A" {
		t.Fatalf("task a's child title = %q, want the readable [spektacular] tag", got)
	}
	if !strings.Contains(s.issues[byTask["b"]].Body, "- [ ] B works") {
		t.Fatalf("task b's child body lost its acceptance criteria: %q", s.issues[byTask["b"]].Body)
	}
	rfcBody := s.issues[spekReleaseRFC].Body
	for task, line := range map[string]string{"a": "Task A", "b": "Task B", "c": "Task C", "d": "Task D"} {
		want := "- [ ] #" + strconv.Itoa(byTask[task]) + " — " + line
		if !strings.Contains(rfcBody, want) {
			t.Fatalf("RFC checklist missing %q:\n%s", want, rfcBody)
		}
	}
	if ParseBundleDirective(rfcBody) != BundleDirectiveSeparate {
		t.Fatalf("RFC is not marked separate:\n%s", rfcBody)
	}
	if !spekmarker.IsUmbrella(rfcBody) {
		t.Fatalf("RFC lost its umbrella marker:\n%s", rfcBody)
	}
	s.mu.Unlock()

	again := runSpekRelease(t, c, HumanAckLabel)
	s.mu.Lock()
	if again.Filed != 0 || again.Edited != 0 || again.Errors != 0 || len(s.created) != 4 || s.rfcEdits != 1 {
		t.Fatalf("rerun = %+v, created %d, RFC edits %d; want nothing new", again, len(s.created), s.rfcEdits)
	}
}

// Until the RFC is released (approved-direction, no hold) nothing is read
// or filed; a released RFC the hive did not file is read but never filed.
func TestReleaseSpekRFCs_UnreleasedFilesNothing(t *testing.T) {
	cases := []struct {
		name   string
		labels []string
		author string
	}{
		{name: "no decision", labels: []string{"proposal"}},
		{name: "held", labels: []string{HumanAckLabel, "hold"}},
		{name: "not hive-filed", labels: []string{HumanAckLabel}, author: "someone"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newSpekReleaseServer(t)
			s.add(spekFakeIssue{Number: spekReleaseRFC, Title: "[dashboard] RFC: Diamond", Body: diamondRFCBody(t), Labels: tc.labels, Author: tc.author})
			c := newSpekReleaseClient(t, s)
			res := runSpekRelease(t, c, tc.labels...)
			s.mu.Lock()
			defer s.mu.Unlock()
			if res.Filed != 0 || len(s.created) != 0 || s.rfcEdits != 0 || len(s.subs[spekReleaseRFC]) != 0 {
				t.Fatalf("result = %+v, created %v, RFC edits %d; want nothing filed", res, s.created, s.rfcEdits)
			}
		})
	}
}

// A family interrupted mid-way completes without duplicates: a linked child
// is kept as is, a child filed but never linked is adopted by its marker,
// and only the missing tasks are filed.
func TestReleaseSpekRFCs_PartialFamilyCompletes(t *testing.T) {
	s := newSpekReleaseServer(t)
	s.add(spekFakeIssue{Number: spekReleaseRFC, Title: "[dashboard] RFC: Diamond", Body: diamondRFCBody(t), Labels: []string{HumanAckLabel}})
	childMarker := func(task string) string {
		return "<!-- spek:publish name=diamond artifact_id=hive/spec/diamond target=github task=" + task + " -->"
	}
	s.add(spekFakeIssue{Number: 50, Title: "[dashboard] Task A", Body: "Build A.\n\n" + childMarker("a")})
	s.add(spekFakeIssue{Number: 51, Title: "[dashboard] Task B", Body: "Build B.\n\n" + childMarker("b")})
	s.mu.Lock()
	s.subs[spekReleaseRFC] = []int{50}
	s.mu.Unlock()
	c := newSpekReleaseClient(t, s)

	res := runSpekRelease(t, c, HumanAckLabel)
	if res.Errors != 0 || res.Filed != 3 {
		t.Fatalf("result = %+v, want b adopted plus c and d filed, no errors", res)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.created) != 2 {
		t.Fatalf("created %v, want only c and d", s.created)
	}
	tasks := map[string]int{}
	for _, n := range s.subs[spekReleaseRFC] {
		tasks[s.taskOf(n)]++
	}
	if len(tasks) != 4 || tasks["a"] != 1 || tasks["b"] != 1 || tasks["c"] != 1 || tasks["d"] != 1 {
		t.Fatalf("RFC sub-issues by task = %v, want a, b, c, d once each", tasks)
	}
	if s.issues[50].Body != "Build A.\n\n"+childMarker("a") || s.issues[51].Body != "Build B.\n\n"+childMarker("b") {
		t.Fatal("an existing child was edited")
	}
	if len(s.blockedBy[50]) != 0 {
		t.Fatalf("the already-linked child got new blocked-by links: %v", s.blockedBy[50])
	}
	var d int
	for _, n := range s.created {
		if s.taskOf(n) == "d" {
			d = n
		}
	}
	if got := s.blockedBy[d]; len(got) != 2 {
		t.Fatalf("task d blocked by %v, want b's and c's children", got)
	}
}

// An open issue that only shares a task's title is never adopted.
func TestReleaseSpekRFCs_SameTitleWithoutMarkerIsNotAdopted(t *testing.T) {
	s := newSpekReleaseServer(t)
	s.add(spekFakeIssue{Number: spekReleaseRFC, Title: "[dashboard] RFC: Diamond", Body: diamondRFCBody(t), Labels: []string{HumanAckLabel}})
	s.add(spekFakeIssue{Number: 60, Title: "[dashboard] Task A", Body: "unrelated"})
	c := newSpekReleaseClient(t, s)
	res := runSpekRelease(t, c, HumanAckLabel)
	s.mu.Lock()
	defer s.mu.Unlock()
	if res.Errors != 1 || res.Filed != 0 || len(s.subs[spekReleaseRFC]) != 0 {
		t.Fatalf("result = %+v, sub-issues %v; want the pass stopped before linking #60", res, s.subs[spekReleaseRFC])
	}
}

func TestSpekRFCReleasedBody_RewritesOnlyFiledChecklistIDs(t *testing.T) {
	plan := []spekmarker.PlanTask{{ID: "a"}, {ID: "b"}}
	body := "- [ ] `a` — Task A\n- [x] `b` — Task B\n```\n- [ ] `a` — in code\n```\n- [ ] `zz` — not a task\n- [ ] see `a`"
	got := spekRFCReleasedBody(body, plan, map[string]int{"a": 7})
	want := "- [ ] #7 — Task A\n- [x] `b` — Task B\n```\n- [ ] `a` — in code\n```\n- [ ] `zz` — not a task\n- [ ] see `a`\n\n" + BundleDirectiveMarker(BundleDirectiveSeparate)
	if got != want {
		t.Fatalf("body =\n%s\nwant\n%s", got, want)
	}
	if again := spekRFCReleasedBody(got, plan, map[string]int{"a": 7}); again != got {
		t.Fatalf("second rewrite changed the body:\n%s", again)
	}
}
