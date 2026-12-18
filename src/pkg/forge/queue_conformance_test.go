package forge

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	bzfake "github.com/hivecommons/hive/pkg/forge/testdata/buzzsaw/fake"
	bz "github.com/hivecommons/hive/pkg/forge/testdata/buzzsaw/forge"
	bztest "github.com/hivecommons/hive/pkg/forge/testdata/buzzsaw/forgetest"
)

// The buzzsaw conformance suite under testdata/buzzsaw is a pinned copy (see
// testdata/buzzsaw/PIN.md). It speaks buzzsaw's contract types, so qcBridge
// maps QueueForge onto them; the suite then drives each adapter over a REST
// mock backed by the suite's in-memory git model. testdata packages are not
// matched by ./..., so the pinned code is built only for these tests.

const (
	qcMockTimeout = time.Millisecond
	qcBase        = "main"
)

type qcBridge struct{ q QueueForge }

func (b qcBridge) Kind() string { return b.q.Kind() }

func (b qcBridge) ListQueued(ctx context.Context, base string) ([]bz.PR, error) {
	prs, err := b.q.ListQueued(ctx, base)
	out := make([]bz.PR, len(prs))
	for i, p := range prs {
		out[i] = bz.PR{Number: p.Number, HeadSHA: p.HeadSHA, Priority: p.Priority, Hold: p.Hold, EnqueuedAt: p.EnqueuedAt, Files: p.Files}
	}
	return out, err
}

func (b qcBridge) BaseTip(ctx context.Context, base string) (string, error) {
	return b.q.BaseTip(ctx, base)
}

func (b qcBridge) CreateTempRef(ctx context.Context, name, parent string, members []bz.PR) (string, error) {
	ms := make([]QueuePR, len(members))
	for i, p := range members {
		ms[i] = QueuePR{Number: p.Number, HeadSHA: p.HeadSHA, Priority: p.Priority, Hold: p.Hold, EnqueuedAt: p.EnqueuedAt, Files: p.Files}
	}
	sha, err := b.q.CreateTempRef(ctx, name, parent, ms)
	var ce *QueueConflictError
	if errors.As(err, &ce) {
		return "", &bz.ConflictError{PR: ce.PR}
	}
	return sha, err
}

func (b qcBridge) RefStatus(ctx context.Context, name, sha string) (bz.Status, error) {
	st, err := b.q.RefStatus(ctx, name, sha)
	return bz.Status{State: bz.State(st.State), Detail: st.Detail}, err
}

func (b qcBridge) FastForward(ctx context.Context, base, sha string) error {
	err := b.q.FastForward(ctx, base, sha)
	if errors.Is(err, ErrQueueBaseMoved) {
		return bz.ErrBaseMoved
	}
	return err
}

func (b qcBridge) DeleteRef(ctx context.Context, name string) error { return b.q.DeleteRef(ctx, name) }

func (b qcBridge) Comment(ctx context.Context, n int, body string) error {
	return b.q.Comment(ctx, n, body)
}

func (b qcBridge) Dequeue(ctx context.Context, n int, reason string) error {
	return b.q.Dequeue(ctx, n, reason)
}

func (b qcBridge) ListRefs(ctx context.Context, prefix string) ([]string, error) {
	return b.q.ListRefs(ctx, prefix)
}

var (
	_ bz.Forge     = qcBridge{}
	_ bz.RefLister = qcBridge{}
)

// qcEnv is one fresh mock host plus the adapter under test.
type qcEnv struct {
	f   *bzfake.Forge
	q   QueueForge
	now *time.Time
	srv *httptest.Server
}

func (e qcEnv) harness() bztest.Harness {
	return bztest.FakeHarness(e.f, qcBridge{e.q}, e.now)
}

// qcNewEnv serves handler(f) and opens kind's adapter against it. suffix is the
// API prefix the host expects after the base URL (GitHub Enterprise style).
func qcNewEnv(t *testing.T, kind Kind, repo, suffix string, handler func(f *bzfake.Forge) http.Handler) qcEnv {
	t.Helper()
	now := time.Unix(0, 0)
	f := bzfake.New(qcBase, func() time.Time { return now }, 12*time.Minute)
	srv := httptest.NewServer(handler(f))
	t.Cleanup(srv.Close)
	q, err := NewQueueForge(kind, "tok", Options{BaseURL: srv.URL + suffix}, repo, QueueOptions{Priority: map[string]int{"queue/hotfix": 100}})
	if err != nil {
		t.Fatal(err)
	}
	switch v := q.(type) {
	case *queueGitea:
		v.retryPause = qcMockTimeout
	case *queueGitLab:
		v.retryPause = qcMockTimeout
	}
	return qcEnv{f: f, q: q, now: &now, srv: srv}
}

const (
	qcGiteaRoot     = "/api/v1/repos/o/r"
	qcFirstScratch  = 10000
	qcLabelQueue    = 1
	qcLabelFailedID = 2
	qcLabelHold     = 3
)

type qcScratchPR struct{ head, base string }

// qcGiteaMock serves the Gitea/Forgejo API subset the adapter uses.
type qcGiteaMock struct {
	f      *bzfake.Forge
	mu     sync.Mutex
	pulls  map[int]qcScratchPR
	nextPR int
	labels map[string]int
	auth   []string
}

func newQCGiteaMock(f *bzfake.Forge) *qcGiteaMock {
	return &qcGiteaMock{f: f, pulls: map[int]qcScratchPR{}, nextPR: qcFirstScratch,
		labels: map[string]int{"queue": qcLabelQueue, "hold": qcLabelHold}}
}

func (m *qcGiteaMock) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.auth = append(m.auth, r.Header.Get("Authorization"))
	re := func(p string) *regexp.Regexp { return regexp.MustCompile("^" + qcGiteaRoot + p + "$") }
	var (
		branch  = re(`/branches/(.+)`)
		pulls   = re(`/pulls`)
		merge   = re(`/pulls/(\d+)/merge`)
		status  = re(`/commits/([0-9a-f]+)/status`)
		cmts    = re(`/issues/(\d+)/comments`)
		issueLb = re(`/issues/(\d+)/labels`)
		issueLd = re(`/issues/(\d+)/labels/(\d+)`)
		labels  = re(`/labels`)
		compare = re(`/compare/(.+)\.\.\.([0-9a-f]+)`)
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
	case r.Method == "GET" && compare.MatchString(p):
		sub := compare.FindStringSubmatch(p)
		tip, _ := m.f.RefSHA(sub[1])
		total := 1
		if m.f.Contains(tip, sub[2]) {
			total = 0
		}
		out(200, map[string]int{"total_commits": total})
	case r.Method == "GET" && p == qcGiteaRoot+"/branches":
		bztest.ServeBranchList(w, m.f, "name")
	case r.Method == "POST" && p == qcGiteaRoot+"/branches":
		from := s("old_ref_name")
		if sha, ok := m.f.RefSHA(from); ok {
			from = sha
		}
		if !m.f.CreateRef(s("new_branch_name"), from) {
			out(409, map[string]string{"message": "branch already exists"})
			return
		}
		out(201, nil)
	case r.Method == "DELETE" && branch.MatchString(p):
		bztest.ServeDeleteBranch(w, m.f, branch.FindStringSubmatch(p)[1])
	case r.Method == "POST" && pulls.MatchString(p):
		head, _ := m.f.RefSHA(s("head"))
		tip, _ := m.f.RefSHA(s("base"))
		if m.f.Contains(tip, head) {
			out(422, map[string]string{"message": "no changes between head and base"})
			return
		}
		m.nextPR++
		m.pulls[m.nextPR] = qcScratchPR{s("head"), s("base")}
		out(201, map[string]int{"number": m.nextPR})
	case r.Method == "POST" && merge.MatchString(p):
		pr := m.pulls[num(merge)]
		head, _ := m.f.RefSHA(pr.head)
		var ok bool
		if s("Do") == "fast-forward-only" {
			ok = m.f.FastForward(context.Background(), pr.base, head) == nil
		} else {
			_, ok = m.f.MergeInto(pr.base, head)
		}
		if !ok {
			out(405, map[string]string{"message": "not mergeable"})
			return
		}
		out(200, nil)
	case r.Method == "GET" && pulls.MatchString(p):
		var list []map[string]any
		for _, st := range m.f.PRStates(qcBase) {
			var ls []map[string]string
			for _, l := range []struct {
				on   bool
				name string
			}{{st.Queued, "queue"}, {st.Failed, "queue/failed"}, {st.Hold, "hold"}, {st.Priority > 0, "queue/hotfix"}} {
				if l.on {
					ls = append(ls, map[string]string{"name": l.name})
				}
			}
			list = append(list, map[string]any{"number": st.Number, "title": "change", "head": map[string]string{"sha": st.Head},
				"base": map[string]string{"ref": qcBase}, "labels": ls})
		}
		out(200, list)
	case status.MatchString(p):
		st := m.f.StatusOf(status.FindStringSubmatch(p)[1])
		state := map[int]string{0: "pending", 1: "success", 2: "failure"}[int(st.State)]
		out(200, map[string]any{"statuses": []map[string]string{{"context": "ci", "status": state}}})
	case r.Method == "POST" && cmts.MatchString(p):
		_ = m.f.Comment(context.Background(), num(cmts), s("body"))
		out(201, nil)
	case r.Method == "GET" && labels.MatchString(p):
		var ls []map[string]any
		for n, id := range m.labels {
			ls = append(ls, map[string]any{"id": id, "name": n})
		}
		out(200, ls)
	case r.Method == "POST" && labels.MatchString(p):
		m.labels[s("name")] = qcLabelFailedID
		out(201, map[string]int{"id": qcLabelFailedID})
	case r.Method == "POST" && issueLb.MatchString(p):
		m.f.MarkFailed(num(issueLb))
		out(200, nil)
	case r.Method == "DELETE" && issueLd.MatchString(p):
		m.f.SetQueued(num(issueLd), false)
		out(204, nil)
	default:
		out(404, map[string]string{"message": r.Method + " " + p})
	}
}

func qcGiteaEnv(t *testing.T, kind Kind) (qcEnv, *qcGiteaMock) {
	var m *qcGiteaMock
	e := qcNewEnv(t, kind, "o/r", "", func(f *bzfake.Forge) http.Handler { m = newQCGiteaMock(f); return m })
	return e, m
}

func TestQueueForgejoConforms(t *testing.T) {
	bztest.Run(t, func(t *testing.T) bztest.Harness { e, _ := qcGiteaEnv(t, KindForgejo); return e.harness() })
}

func TestQueueGiteaConformsAndSendsToken(t *testing.T) {
	var m *qcGiteaMock
	var kind string
	bztest.Run(t, func(t *testing.T) bztest.Harness {
		var e qcEnv
		e, m = qcGiteaEnv(t, KindGitea)
		kind = e.q.Kind()
		return e.harness()
	})
	if kind != "gitea" {
		t.Fatalf("kind = %q", kind)
	}
	if len(m.auth) == 0 || m.auth[0] != "token tok" {
		t.Fatalf("Authorization = %v", m.auth)
	}
}

func TestQueueGiteaScratchBranchesAreCleanedUp(t *testing.T) {
	e, _ := qcGiteaEnv(t, KindForgejo)
	qcLandOne(t, e)
}

// qcLandOne queues one PR, builds a temp ref, lands it and checks no scratch
// branch is left behind.
func qcLandOne(t *testing.T, e qcEnv) {
	t.Helper()
	ctx := context.Background()
	h := e.harness()
	h.AddQueuedPR(1, map[string]string{"a": "1"})
	prs, err := e.q.ListQueued(ctx, qcBase)
	if err != nil {
		t.Fatal(err)
	}
	tip, _ := e.q.BaseTip(ctx, qcBase)
	sha, err := e.q.CreateTempRef(ctx, "hive/queue/t", tip, prs)
	if err != nil {
		t.Fatal(err)
	}
	h.FinishCI()
	if err := e.q.FastForward(ctx, qcBase, sha); err != nil {
		t.Fatal(err)
	}
	for _, r := range e.f.Refs() {
		if strings.HasPrefix(r, queueScratchPrefix) {
			t.Fatalf("scratch ref leaked: %s", r)
		}
	}
}

func TestAsQueueForgeRejectsUnsupportedForge(t *testing.T) {
	if _, err := AsQueueForge(nil, "o/r", QueueOptions{}); err == nil {
		t.Fatal("a nil forge must not yield a QueueForge")
	}
	if _, err := NewQueueForge(KindGitea, "", Options{}, "", QueueOptions{}); err == nil {
		t.Fatal("an empty repo must be refused")
	}
	if _, err := NewQueueForge(Kind("nope"), "", Options{}, "o/r", QueueOptions{}); err == nil {
		t.Fatal("an unknown kind must be refused")
	}
}
