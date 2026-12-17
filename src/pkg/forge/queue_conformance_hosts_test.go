package forge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	bzfake "github.com/hivecommons/hive/pkg/forge/testdata/buzzsaw/fake"
	bztest "github.com/hivecommons/hive/pkg/forge/testdata/buzzsaw/forgetest"
)

const (
	qcGitLabRoot    = "/api/v4/projects/g/p" // the adapter sends g%2Fp; the server sees it decoded
	qcFirstScratchM = 5000
	qcGitHubRoot    = "/api/v3/repos/o/r"
)

type qcScratchMR struct{ source, target string }

// qcGitLabMock serves the GitLab v4 subset the adapter uses.
type qcGitLabMock struct {
	f      *bzfake.Forge
	mu     sync.Mutex
	mrs    map[int]qcScratchMR
	nextMR int
	tokens []string
	paths  []string
}

func (m *qcGitLabMock) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tokens = append(m.tokens, r.Header.Get("PRIVATE-TOKEN"))
	m.paths = append(m.paths, r.URL.EscapedPath())
	re := func(p string) *regexp.Regexp { return regexp.MustCompile("^" + qcGitLabRoot + p + "$") }
	var (
		branch = re(`/repository/branches/(.+)`)
		mrList = re(`/merge_requests`)
		mrMerg = re(`/merge_requests/(\d+)/merge`)
		mrOne  = re(`/merge_requests/(\d+)`)
		notes  = re(`/merge_requests/(\d+)/notes`)
	)
	out := func(code int, v any) { bztest.WriteJSON(w, code, v) }
	p := r.URL.Path
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	s := func(k string) string { v, _ := body[k].(string); return v }
	num := func(re *regexp.Regexp) int { n, _ := strconv.Atoi(re.FindStringSubmatch(p)[1]); return n }
	switch {
	case r.Method == "GET" && branch.MatchString(p):
		bztest.ServeBranch(w, m.f, branch.FindStringSubmatch(p)[1])
	case r.Method == "GET" && p == qcGitLabRoot+"/repository/branches":
		bztest.ServeBranchList(w, m.f, "name")
	case r.Method == "POST" && p == qcGitLabRoot+"/repository/branches":
		if !m.f.CreateRef(s("branch"), s("ref")) {
			out(400, map[string]string{"message": "Branch already exists"})
			return
		}
		out(201, nil)
	case r.Method == "DELETE" && branch.MatchString(p):
		bztest.ServeDeleteBranch(w, m.f, branch.FindStringSubmatch(p)[1])
	case p == qcGitLabRoot+"/repository/merge_base":
		refs := r.URL.Query()["refs[]"]
		id := "0"
		switch {
		case m.f.Contains(refs[1], refs[0]):
			id = refs[0]
		case m.f.Contains(refs[0], refs[1]):
			id = refs[1]
		}
		out(200, map[string]string{"id": id})
	case r.Method == "POST" && mrList.MatchString(p):
		m.nextMR++
		m.mrs[m.nextMR] = qcScratchMR{s("source_branch"), s("target_branch")}
		out(201, map[string]int{"iid": m.nextMR})
	case r.Method == "PUT" && mrMerg.MatchString(p):
		mr := m.mrs[num(mrMerg)]
		head, _ := m.f.RefSHA(mr.source)
		// Emulates the "fast-forward merge" project setting.
		if m.f.FastForward(context.Background(), mr.target, head) == nil {
			out(200, nil)
			return
		}
		if _, ok := m.f.MergeInto(mr.target, head); !ok {
			out(406, map[string]string{"message": "Branch cannot be merged"})
			return
		}
		out(200, nil)
	case r.Method == "GET" && mrList.MatchString(p):
		var list []map[string]any
		for _, st := range m.f.PRStates(qcBase) {
			labels := []string{}
			for _, l := range []struct {
				on   bool
				name string
			}{{st.Queued, "queue"}, {st.Failed, "queue/failed"}, {st.Priority > 0, "queue/hotfix"}} {
				if l.on {
					labels = append(labels, l.name)
				}
			}
			list = append(list, map[string]any{"iid": st.Number, "title": "change", "draft": st.Hold, "sha": st.Head, "labels": labels})
		}
		out(200, list)
	case p == qcGitLabRoot+"/pipelines":
		st := m.f.StatusOf(r.URL.Query().Get("sha"))
		out(200, []map[string]any{{"id": 2, "status": map[int]string{0: "running", 1: "success", 2: "failed"}[int(st.State)]},
			{"id": 1, "status": "canceled"}})
	case r.Method == "POST" && notes.MatchString(p):
		_ = m.f.Comment(context.Background(), num(notes), s("body"))
		out(201, nil)
	case r.Method == "GET" && mrOne.MatchString(p):
		sha, _ := m.f.RefSHA(m.mrs[num(mrOne)].source)
		out(200, map[string]string{"detailed_merge_status": "mergeable", "sha": sha})
	case r.Method == "PUT" && mrOne.MatchString(p):
		if strings.Contains(s("add_labels"), "failed") {
			m.f.MarkFailed(num(mrOne))
		}
		out(200, nil)
	default:
		out(404, map[string]string{"message": r.Method + " " + p})
	}
}

func qcGitLabEnv(t *testing.T) (qcEnv, *qcGitLabMock) {
	var m *qcGitLabMock
	e := qcNewEnv(t, KindGitLab, "g/p", "", func(f *bzfake.Forge) http.Handler {
		m = &qcGitLabMock{f: f, mrs: map[int]qcScratchMR{}, nextMR: qcFirstScratchM}
		return m
	})
	return e, m
}

func TestQueueGitLabConforms(t *testing.T) {
	var m *qcGitLabMock
	bztest.Run(t, func(t *testing.T) bztest.Harness {
		var e qcEnv
		e, m = qcGitLabEnv(t)
		return e.harness()
	})
	if len(m.tokens) == 0 || m.tokens[0] != "tok" {
		t.Fatalf("PRIVATE-TOKEN header = %v", m.tokens)
	}
	if !strings.Contains(m.paths[0], "/projects/g%2Fp/") {
		t.Fatalf("project path must be url-encoded, got %s", m.paths[0])
	}
}

func TestQueueGitLabScratchBranchesAreCleanedUp(t *testing.T) {
	e, _ := qcGitLabEnv(t)
	qcLandOne(t, e)
}

// qcGitHubMock serves the GitHub REST subset the adapter uses.
func qcGitHubMock(f *bzfake.Forge) http.Handler {
	re := func(p string) *regexp.Regexp { return regexp.MustCompile("^" + qcGitHubRoot + p + "$") }
	var (
		refGet  = re(`/git/ref/heads/(.+)`)
		refs    = re(`/git/refs`)
		refMut  = re(`/git/refs/heads/(.+)`)
		matches = re(`/git/matching-refs/heads/(.+)`)
		merges  = re(`/merges`)
		status  = re(`/commits/([0-9a-f]+)/status`)
		checks  = re(`/commits/([0-9a-f]+)/check-runs`)
		pulls   = re(`/pulls`)
		cmts    = re(`/issues/(\d+)/comments`)
		labels  = re(`/issues/(\d+)/labels`)
		labelDe = re(`/issues/(\d+)/labels/(.+)`)
	)
	out := func(w http.ResponseWriter, code int, v any) { bztest.WriteJSON(w, code, v) }
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		s := func(k string) string { v, _ := body[k].(string); return v }
		num := func(re *regexp.Regexp) int { n, _ := strconv.Atoi(re.FindStringSubmatch(p)[1]); return n }
		switch {
		case r.Method == "GET" && refGet.MatchString(p):
			sha, ok := f.RefSHA(refGet.FindStringSubmatch(p)[1])
			if !ok {
				out(w, 404, nil)
				return
			}
			out(w, 200, map[string]any{"object": map[string]string{"sha": sha}})
		case r.Method == "GET" && matches.MatchString(p):
			names, _ := f.ListRefs(context.Background(), matches.FindStringSubmatch(p)[1])
			var list []map[string]string
			for _, n := range names {
				list = append(list, map[string]string{"ref": "refs/heads/" + n})
			}
			out(w, 200, list)
		case r.Method == "POST" && refs.MatchString(p):
			if !f.CreateRef(strings.TrimPrefix(s("ref"), "refs/heads/"), s("sha")) {
				out(w, 422, map[string]string{"message": "Reference already exists"})
				return
			}
			out(w, 201, nil)
		case r.Method == "PATCH" && refMut.MatchString(p):
			if err := f.FastForward(context.Background(), refMut.FindStringSubmatch(p)[1], s("sha")); err != nil {
				out(w, 422, map[string]string{"message": "Update is not a fast forward"})
				return
			}
			out(w, 200, nil)
		case r.Method == "DELETE" && refMut.MatchString(p):
			_ = f.DeleteRef(context.Background(), refMut.FindStringSubmatch(p)[1])
			out(w, 204, nil)
		case r.Method == "POST" && merges.MatchString(p):
			before, _ := f.RefSHA(s("base"))
			sha, ok := f.MergeInto(s("base"), s("head"))
			switch {
			case !ok:
				out(w, 409, map[string]string{"message": "Merge conflict"})
			case sha == before:
				out(w, 204, nil)
			default:
				out(w, 201, map[string]string{"sha": sha})
			}
		case status.MatchString(p):
			st := f.StatusOf(status.FindStringSubmatch(p)[1])
			state := map[int]string{0: "pending", 1: "success", 2: "failure"}[int(st.State)]
			out(w, 200, map[string]any{"state": state, "statuses": []map[string]string{{"context": "ci", "state": state}}})
		case checks.MatchString(p):
			out(w, 200, map[string]any{"check_runs": []any{}})
		case r.Method == "GET" && pulls.MatchString(p):
			var list []map[string]any
			for _, st := range f.PRStates(r.URL.Query().Get("base")) {
				var ls []map[string]string
				for _, l := range []struct {
					on   bool
					name string
				}{{st.Queued, "queue"}, {st.Failed, "queue/failed"}, {st.Hold, "hold"}, {st.Priority > 0, "queue/hotfix"}} {
					if l.on {
						ls = append(ls, map[string]string{"name": l.name})
					}
				}
				list = append(list, map[string]any{"number": st.Number, "head": map[string]any{"sha": st.Head, "ref": "feat/x",
					"repo": map[string]string{"full_name": "o/r"}}, "labels": ls})
			}
			out(w, 200, list)
		case r.Method == "POST" && cmts.MatchString(p):
			_ = f.Comment(context.Background(), num(cmts), s("body"))
			out(w, 201, nil)
		case r.Method == "POST" && labels.MatchString(p):
			f.MarkFailed(num(labels))
			out(w, 200, nil)
		case r.Method == "DELETE" && labelDe.MatchString(p):
			f.SetQueued(num(labelDe), false)
			out(w, 200, nil)
		default:
			out(w, 404, map[string]string{"message": r.Method + " " + p})
		}
	})
}

func TestQueueGitHubConforms(t *testing.T) {
	// A GHE-style base URL proves the adapter is not hard-wired to api.github.com.
	bztest.Run(t, func(t *testing.T) bztest.Harness {
		return qcNewEnv(t, KindGitHub, "o/r", "/api/v3", qcGitHubMock).harness()
	})
}

func qcGitHubStub(t *testing.T, h http.HandlerFunc, qopts QueueOptions) QueueForge {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	q, err := NewQueueForge(KindGitHub, "", Options{BaseURL: srv.URL}, "o/r", qopts)
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func TestQueueGitHubRefStatusIgnoresCancelledDuplicate(t *testing.T) {
	runs := `[{"name":"ci-gate","status":"completed","conclusion":"success"},{"name":"ci-gate","status":"completed","conclusion":"cancelled"}]`
	q := qcGitHubStub(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/status") {
			_, _ = w.Write([]byte(`{"statuses":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"check_runs":` + runs + `}`))
	}, QueueOptions{RequiredChecks: []string{"ci-gate"}})
	ctx := context.Background()
	if st, err := q.RefStatus(ctx, "r", "sha"); err != nil || st.State != QueueSuccess {
		t.Fatalf("a superseded cancelled run must not fail the commit: %+v %v", st, err)
	}
	runs = `[{"name":"ci-gate","status":"completed","conclusion":"cancelled"}]`
	if st, _ := q.RefStatus(ctx, "r", "sha"); st.State != QueuePending {
		t.Fatalf("only a cancelled run is no verdict: %+v", st)
	}
	runs = `[{"name":"other","status":"in_progress"}]`
	if st, _ := q.RefStatus(ctx, "r", "sha"); st.State != QueuePending {
		t.Fatalf("a running check and a missing required check are pending: %+v", st)
	}
}

func TestQueueGitHubRefStatusFailureInCancelledSuite(t *testing.T) {
	suiteConclusion := "cancelled"
	q := qcGitHubStub(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/status"):
			_, _ = w.Write([]byte(`{"statuses":[]}`))
		case strings.HasSuffix(r.URL.Path, "/check-suites"):
			_, _ = w.Write([]byte(`{"check_suites":[{"id":1,"status":"completed","conclusion":"` + suiteConclusion + `"}]}`))
		default:
			_, _ = w.Write([]byte(`{"check_runs":[{"name":"ci-gate","status":"completed","conclusion":"failure","check_suite":{"id":1}}]}`))
		}
	}, QueueOptions{})
	ctx := context.Background()
	if st, _ := q.RefStatus(ctx, "r", "sha"); st.State != QueuePending {
		t.Fatalf("a failure inside a cancelled run is no verdict: %+v", st)
	}
	suiteConclusion = "failure"
	if st, _ := q.RefStatus(ctx, "r", "sha"); st.State != QueueFailure {
		t.Fatalf("a failure in a finished run is a failure: %+v", st)
	}
	suiteConclusion = ""
	if st, _ := q.RefStatus(ctx, "r", "sha"); st.State != QueuePending {
		t.Fatalf("a failure in an unfinished run is pending: %+v", st)
	}
}

func TestQueueGitHubListQueuedExcludesForwardMergeAndForks(t *testing.T) {
	h := func(w http.ResponseWriter, r *http.Request) {
		pr := func(n int, ref, repo string) string {
			return `{"number":` + strconv.Itoa(n) + `,"head":{"sha":"s` + strconv.Itoa(n) + `","ref":"` + ref + `","repo":{"full_name":"` + repo + `"}},"labels":[{"name":"queue"}]}`
		}
		_, _ = w.Write([]byte("[" + strings.Join([]string{pr(1, "feat/a", "o/r"), pr(2, "sync/v5-to-v6", "o/r"),
			pr(3, "topup/x", "o/r"), pr(4, "feat/b", "evil/r")}, ",") + "]"))
	}
	got, err := qcGitHubStub(t, h, QueueOptions{}).ListQueued(context.Background(), qcBase)
	if err != nil || len(got) != 1 || got[0].Number != 1 {
		t.Fatalf("only the same-repo non-forward-merge PR is admitted: %+v %v", got, err)
	}
	lifted := QueueOptions{AllowForks: true, ExcludeBranchPrefixes: []string{}}
	if got, _ := qcGitHubStub(t, h, lifted).ListQueued(context.Background(), qcBase); len(got) != 4 {
		t.Fatalf("exclusions can be lifted: %+v", got)
	}
}

func TestQueueAPIErrorKeepsStatus(t *testing.T) {
	q := qcGitHubStub(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "nope", http.StatusTeapot) }, QueueOptions{})
	_, err := q.BaseTip(context.Background(), qcBase)
	if queueStatus(err) != http.StatusTeapot || !strings.Contains(err.Error(), "418") {
		t.Fatalf("error must carry the HTTP status: %v", err)
	}
}

// TestQueueAdaptersSurfaceHostFailures drives every method against hosts that
// answer 500 or a malformed 200 body, so each adapter must return an error
// instead of inventing a tip, a status or an empty queue.
func TestQueueAdaptersSurfaceHostFailures(t *testing.T) {
	hosts := map[string]http.HandlerFunc{
		"server error": func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, `{"message":"boom"}`, http.StatusInternalServerError)
		},
		"malformed body": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("not json"))
		},
	}
	for _, kind := range []Kind{KindGitHub, KindGitLab, KindGitea, KindForgejo} {
		for name, h := range hosts {
			t.Run(string(kind)+"/"+name, func(t *testing.T) {
				srv := httptest.NewServer(h)
				t.Cleanup(srv.Close)
				q, err := NewQueueForge(kind, "tok", Options{BaseURL: srv.URL}, "o/r", QueueOptions{})
				if err != nil {
					t.Fatal(err)
				}
				switch v := q.(type) {
				case *queueGitea:
					v.retryPause = qcMockTimeout
				case *queueGitLab:
					v.retryPause = qcMockTimeout
				}
				ctx := context.Background()
				members := []QueuePR{{Number: 1, HeadSHA: "abc"}}
				checks := map[string]error{}
				_, checks["ListQueued"] = q.ListQueued(ctx, "main")
				_, checks["BaseTip"] = q.BaseTip(ctx, "main")
				_, checks["CreateTempRef"] = q.CreateTempRef(ctx, "hive/queue-1", "abc", members)
				_, checks["RefStatus"] = q.RefStatus(ctx, "hive/queue-1", "abc")
				checks["FastForward"] = q.FastForward(ctx, "main", "abc")
				checks["Comment"] = q.Comment(ctx, 1, "hello")
				checks["Dequeue"] = q.Dequeue(ctx, 1, "why")
				_, checks["ListRefs"] = q.ListRefs(ctx, "hive/queue-")
				for method, err := range checks {
					if err == nil {
						t.Errorf("%s returned nil against a failing host", method)
					}
				}
				_ = q.DeleteRef(ctx, "hive/queue-1")
			})
		}
	}
}
