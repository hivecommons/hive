package github

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/config"
)

// Active stacking: re-target after a closed-unmerged layer
// (hivecommons/hive#22847).

const retargetAppLogin = "hive-app[bot]"

var retargetEditAt = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

type fakeRetargetGitHub struct {
	mu        sync.Mutex
	pulls     map[int]map[string]any // GET /pulls/{n}
	checkRuns []map[string]any
	comments  []map[string]any
	writes    []string
	gets      int
	// CI re-trigger (stacked_prs_retarget_reopen.go): reopenFails is how
	// many reopens fail before one succeeds; noBranch makes branch reads
	// 404; closed is the closed-issue list.
	reopenFails int
	noBranch    bool
	closed      []map[string]any
}

func (f *fakeRetargetGitHub) record(r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.writes = append(f.writes, r.Method+" "+strings.TrimPrefix(r.URL.Path, "/repos/acme/widget")+" "+string(body))
}

func (f *fakeRetargetGitHub) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/acme/widget/pulls/{n}", func(w http.ResponseWriter, r *http.Request) {
		var n int
		fmt.Sscanf(r.PathValue("n"), "%d", &n)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.gets++
		pr, ok := f.pulls[n]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		_ = json.NewEncoder(w).Encode(pr)
	})
	mux.HandleFunc("PATCH /repos/acme/widget/pulls/{n}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		body, _ := io.ReadAll(r.Body)
		f.writes = append(f.writes, "PATCH /pulls/"+r.PathValue("n")+" "+string(body))
		if strings.Contains(string(body), `"state":"open"`) && f.reopenFails > 0 {
			f.reopenFails--
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprint(w, `{"message":"cannot reopen"}`)
			return
		}
		fmt.Fprintf(w, `{"number":%s,"updated_at":%q}`, r.PathValue("n"), retargetEditAt.Format(time.RFC3339))
	})
	mux.HandleFunc("PATCH /repos/acme/widget/issues/comments/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var c map[string]any
		_ = json.NewDecoder(r.Body).Decode(&c)
		f.writes = append(f.writes, "PATCH /issues/comments/"+r.PathValue("id")+" "+fmt.Sprint(c["body"]))
		for _, cm := range f.comments {
			if fmt.Sprint(cm["id"]) == r.PathValue("id") {
				cm["body"] = c["body"]
			}
		}
		_ = json.NewEncoder(w).Encode(c)
	})
	mux.HandleFunc("GET /repos/acme/widget/branches/{b...}", func(w http.ResponseWriter, r *http.Request) {
		if f.noBranch {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Branch not found"}`)
			return
		}
		fmt.Fprintf(w, `{"name":%q}`, r.PathValue("b"))
	})
	mux.HandleFunc("GET /repos/acme/widget/issues", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(f.closed)
	})
	mux.HandleFunc("GET /repos/acme/widget/issues/{n}/comments", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(f.comments)
	})
	mux.HandleFunc("/repos/acme/widget/issues/", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.record(r)
		fmt.Fprint(w, `[]`)
	})
	mux.HandleFunc("/repos/acme/widget/labels/", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"name":"x"}`)
	})
	mux.HandleFunc("GET /repos/acme/widget/commits/{sha}/check-runs", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(f.checkRuns), "check_runs": f.checkRuns})
	})
	return mux
}

func retargetBranch(ref, sha string) map[string]any {
	return map[string]any{"ref": ref, "sha": sha, "repo": map[string]any{"full_name": "acme/widget", "default_branch": "main"}}
}

// closedLayer is the GET payload of the bottom layer #10 (head b10 on main).
func closedLayer(author string, merged bool) map[string]any {
	return map[string]any{
		"number": 10, "state": "closed", "merged": merged,
		"user": map[string]any{"login": author},
		"head": retargetBranch("b10", "H10"),
		"base": retargetBranch("main", "M"),
	}
}

// nextLayer is the open layer #11, built on b10 by the hive.
func nextLayer(author string, labels ...string) *gh.PullRequest {
	pr := &gh.PullRequest{
		Number: gh.Ptr(11),
		State:  gh.Ptr("open"),
		Body:   gh.Ptr("Fixes #5\n\nStacked on #10"),
		User:   &gh.User{Login: gh.Ptr(author)},
		Head:   &gh.PullRequestBranch{Ref: gh.Ptr("b11"), SHA: gh.Ptr("H11"), Repo: &gh.Repository{FullName: gh.Ptr("acme/widget")}},
		Base:   &gh.PullRequestBranch{Ref: gh.Ptr("b10"), Repo: &gh.Repository{FullName: gh.Ptr("acme/widget"), DefaultBranch: gh.Ptr("main")}},
	}
	for _, l := range labels {
		pr.Labels = append(pr.Labels, &gh.Label{Name: gh.Ptr(l)})
	}
	return pr
}

func newRetargetClient(t *testing.T, f *fakeRetargetGitHub) *Client {
	t.Helper()
	srv := httptest.NewServer(f.handler())
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv, "acme", []string{"widget"})
	c.SetAppBotLogin(retargetAppLogin)
	return c
}

func retargetPolicy(mode string) config.StackedPRsPolicy {
	return config.StackedPRsConfig{StackedPRsRepo: config.StackedPRsRepo{Mode: mode}}.PolicyFor("acme/widget")
}

func TestStackRetarget_ClosedUnmergedBottomRetargetsNextLayer(t *testing.T) {
	for _, mode := range []string{config.StackModeDependent, config.StackModeFamily} {
		f := &fakeRetargetGitHub{pulls: map[int]map[string]any{10: closedLayer(retargetAppLogin, false)}}
		c := newRetargetClient(t, f)
		c.sweepStackRetargets(t.Context(), "acme", "widget", []*gh.PullRequest{nextLayer(retargetAppLogin)}, retargetPolicy(mode))
		joined := strings.Join(f.writes, "\n")
		label := strings.Index(joined, "POST /issues/11/labels")
		edit := strings.Index(joined, `PATCH /pulls/11 {"base":"main"}`)
		note := strings.Index(joined, "POST /issues/11/comments")
		if label < 0 || edit < 0 || note < 0 {
			t.Fatalf("mode %s: want label, base edit to main and a note on #11:\n%s", mode, joined)
		}
		if label > edit {
			t.Errorf("mode %s: label added after the base edit; it must come first so the layer is refused throughout:\n%s", mode, joined)
		}
		if !strings.Contains(joined, StackRetargetedLabel) || !strings.Contains(joined, "closed without merging") ||
			!strings.Contains(joined, "at="+retargetEditAt.Format(time.RFC3339)) {
			t.Errorf("mode %s: label or note text missing:\n%s", mode, joined)
		}

		// Idempotent: the next pass sees #11 on main and writes nothing.
		f.writes = nil
		moved := nextLayer(retargetAppLogin, StackRetargetedLabel)
		moved.Base.Ref = gh.Ptr("main")
		f.checkRuns = nil
		c.sweepStackRetargets(t.Context(), "acme", "widget", []*gh.PullRequest{moved}, retargetPolicy(mode))
		if len(f.writes) != 0 {
			t.Errorf("mode %s: second pass wrote %v", mode, f.writes)
		}
	}
}

func TestStackRetarget_LabelStaysUntilFreshGreenAtNewBase(t *testing.T) {
	f := &fakeRetargetGitHub{pulls: map[int]map[string]any{}}
	c := newRetargetClient(t, f)
	withRetargetClock(t, retargetEditAt.Add(time.Minute))
	// A re-target an earlier process made: only the marker comment says when.
	f.comments = []map[string]any{{
		"id": 1, "user": map[string]any{"login": retargetAppLogin},
		"body": fmt.Sprintf("%s#10 base=main at=%s -->\nRe-targeted", stackRetargetMarkerPrefix, retargetEditAt.Format(time.RFC3339)),
	}}
	pr := nextLayer(retargetAppLogin, StackRetargetedLabel)
	pr.Base.Ref = gh.Ptr("main")
	run := func(name, status, conclusion string, started time.Time) map[string]any {
		return map[string]any{"id": 1, "name": name, "status": status, "conclusion": conclusion, "started_at": started.Format(time.RFC3339)}
	}
	before, after := retargetEditAt.Add(-time.Hour), retargetEditAt.Add(time.Minute)
	steps := []struct {
		name    string
		runs    []map[string]any
		release bool
	}{
		{"no runs", nil, false},
		{"old-base green", []map[string]any{run("test", "completed", "success", before)}, false},
		{"one fresh, one old green", []map[string]any{run("test", "completed", "success", after), run("lint", "completed", "success", before)}, false},
		{"fresh but running", []map[string]any{run("test", "in_progress", "", after)}, false},
		{"fresh red", []map[string]any{run("test", "completed", "failure", after)}, false},
		{"fresh green", []map[string]any{run("test", "completed", "success", after), run("lint", "completed", "skipped", after)}, true},
	}
	for _, st := range steps {
		f.writes, f.checkRuns = nil, st.runs
		c.sweepStackRetargets(t.Context(), "acme", "widget", []*gh.PullRequest{pr}, retargetPolicy(config.StackModeDependent))
		removed := strings.Contains(strings.Join(f.writes, "\n"), "DELETE /issues/11/labels/")
		if removed != st.release {
			t.Errorf("%s: label removed = %v, want %v (writes %v)", st.name, removed, st.release, f.writes)
		}
	}
	// Mode turned off later still releases a labelled layer.
	f.writes = nil
	c.sweepStackRetargets(t.Context(), "acme", "widget", []*gh.PullRequest{pr}, retargetPolicy(config.StackModeOff))
	if !strings.Contains(strings.Join(f.writes, "\n"), "DELETE /issues/11/labels/") {
		t.Errorf("mode off: labelled layer not released: %v", f.writes)
	}
}

func TestStackRetarget_LeavesOtherStacksAlone(t *testing.T) {
	cases := []struct {
		name     string
		mode     string
		below    map[string]any
		layer    *gh.PullRequest
		wantGets bool
	}{
		{"merged bottom: GitHub re-stacks", config.StackModeDependent, closedLayer(retargetAppLogin, true), nextLayer(retargetAppLogin), true},
		{"person-built bottom", config.StackModeDependent, closedLayer("alice", false), nextLayer(retargetAppLogin), true},
		{"person-built layer", config.StackModeDependent, closedLayer(retargetAppLogin, false), nextLayer("alice"), false},
		{"mode off", config.StackModeOff, closedLayer(retargetAppLogin, false), nextLayer(retargetAppLogin), false},
	}
	for _, tc := range cases {
		f := &fakeRetargetGitHub{pulls: map[int]map[string]any{10: tc.below}}
		c := newRetargetClient(t, f)
		for range 2 {
			c.sweepStackRetargets(t.Context(), "acme", "widget", []*gh.PullRequest{tc.layer}, retargetPolicy(tc.mode))
		}
		if len(f.writes) != 0 {
			t.Errorf("%s: wrote %v", tc.name, f.writes)
		}
		// A decided layer is not read again; mode off and a person's layer
		// are never read at all.
		want := 0
		if tc.wantGets {
			want = 1
		}
		if f.gets != want {
			t.Errorf("%s: GETs = %d, want %d", tc.name, f.gets, want)
		}
	}

	// A layer still stacked on an open layer is not an orphan.
	f := &fakeRetargetGitHub{pulls: map[int]map[string]any{10: closedLayer(retargetAppLogin, false)}}
	c := newRetargetClient(t, f)
	bottom := nextLayer(retargetAppLogin)
	bottom.Number, bottom.Head.Ref, bottom.Base.Ref = gh.Ptr(10), gh.Ptr("b10"), gh.Ptr("main")
	c.sweepStackRetargets(t.Context(), "acme", "widget", []*gh.PullRequest{bottom, nextLayer(retargetAppLogin)}, retargetPolicy(config.StackModeDependent))
	if len(f.writes) != 0 || f.gets != 0 {
		t.Errorf("open stack: writes %v, GETs %d", f.writes, f.gets)
	}
}

// withRetargetClock sets the re-trigger's clock for one test.
func withRetargetClock(t *testing.T, now time.Time) {
	t.Helper()
	prev := stackRetargetNow
	stackRetargetNow = func() time.Time { return now }
	t.Cleanup(func() { stackRetargetNow = prev })
}
