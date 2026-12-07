package forge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// fakeGitLabCreates is a fake GitLab API for the create paths. It records
// every request body by "METHOD path", mirroring fakeForgejoWrites so the
// two adapters' create contracts stay in step (hivecommons/hive#22081).
type fakeGitLabCreates struct {
	mu          sync.Mutex
	bodies      map[string][]map[string]any
	openMRs     string
	issues      string
	issuesPage2 string
	createFail  bool
	labelsFail  bool
}

func newFakeGitLabCreates() *fakeGitLabCreates {
	return &fakeGitLabCreates{
		bodies:  map[string][]map[string]any{},
		openMRs: `[]`,
		issues: `[
			{"iid": 4, "description": "no marker here", "web_url": "u4"},
			{"iid": 5, "description": "x <!-- m:abc --> y", "web_url": "u5"}]`,
		issuesPage2: `[]`,
	}
}

func (f *fakeGitLabCreates) record(r *http.Request) {
	data, _ := io.ReadAll(r.Body)
	var m map[string]any
	_ = json.Unmarshal(data, &m)
	f.mu.Lock()
	defer f.mu.Unlock()
	key := r.Method + " " + r.URL.EscapedPath()
	f.bodies[key] = append(f.bodies[key], m)
}

func (f *fakeGitLabCreates) calls(key string) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bodies[key]
}

func (f *fakeGitLabCreates) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("PRIVATE-TOKEN"); got != "test-token" {
			t.Errorf("%s %s: PRIVATE-TOKEN = %q", r.Method, r.URL.Path, got)
		}
		f.record(r)
		const repo = "/api/v4/projects/acme%2Fwidgets"
		switch {
		case r.Method == http.MethodGet && r.URL.EscapedPath() == repo:
			_, _ = w.Write([]byte(`{"path_with_namespace": "acme/widgets", "path": "widgets", "default_branch": "trunk"}`))
		case r.Method == http.MethodGet && r.URL.EscapedPath() == repo+"/merge_requests":
			_, _ = w.Write([]byte(f.openMRs))
		case r.Method == http.MethodGet && r.URL.EscapedPath() == repo+"/issues":
			if r.URL.Query().Get("page") == "2" {
				_, _ = w.Write([]byte(f.issuesPage2))
				return
			}
			_, _ = w.Write([]byte(f.issues))
		case r.Method == http.MethodPost && (r.URL.EscapedPath() == repo+"/issues" || r.URL.EscapedPath() == repo+"/merge_requests"):
			if f.createFail {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"message":"bad"}`))
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"iid": 42, "web_url": "https://gl.example/acme/widgets/-/x/42"}`))
		case r.Method == http.MethodPut && (r.URL.EscapedPath() == repo+"/issues/42" || r.URL.EscapedPath() == repo+"/merge_requests/42"):
			if f.labelsFail {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"message":"label does not exist"}`))
				return
			}
			_, _ = w.Write([]byte(`{"iid": 42}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.EscapedPath())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestGitLabImplementsCreateSeams mirrors TestGiteaFamilyImplementsCreateSeams:
// the GitLab adapter now carries the optional create seams, so the forge
// request relay's writer assert passes on a GitLab-only hive (#22081).
func TestGitLabImplementsCreateSeams(t *testing.T) {
	f, err := NewForge(KindGitLab, "t", Options{BaseURL: "https://git.example"})
	if err != nil {
		t.Fatalf("NewForge: %v", err)
	}
	if _, ok := f.(IssueSeam); !ok {
		t.Error("the GitLab adapter does not implement IssueSeam")
	}
	if _, ok := f.(ChangeRequestCreator); !ok {
		t.Error("the GitLab adapter does not implement ChangeRequestCreator")
	}
}

func TestGitLabCreateIssueAddsLabelsByName(t *testing.T) {
	fake := newFakeGitLabCreates()
	f := newTestGitLab(t, fake.server(t).URL, "acme")

	ref, err := f.(IssueCreator).CreateIssue(context.Background(), "widgets", "Title", "Body", []string{"kind/bug"})
	if err != nil {
		t.Fatalf("CreateIssue: %v", err)
	}
	if ref.Number != 42 || ref.URL != "https://gl.example/acme/widgets/-/x/42" {
		t.Errorf("ref = %+v", ref)
	}
	creates := fake.calls("POST /api/v4/projects/acme%2Fwidgets/issues")
	if len(creates) != 1 || creates[0]["title"] != "Title" || creates[0]["description"] != "Body" {
		t.Fatalf("create bodies = %v", creates)
	}
	labels := fake.calls("PUT /api/v4/projects/acme%2Fwidgets/issues/42")
	if len(labels) != 1 {
		t.Fatalf("label calls = %v", labels)
	}
	want := "kind/bug," + config.OriginLabel(config.OriginSourceForge)
	if got := labels[0]["add_labels"]; got != want {
		t.Errorf("add_labels = %v, want %v", got, want)
	}
}

func TestGitLabCreateIssueLabelFailureKeepsRef(t *testing.T) {
	fake := newFakeGitLabCreates()
	fake.labelsFail = true
	f := newTestGitLab(t, fake.server(t).URL, "acme")

	ref, err := f.(IssueCreator).CreateIssue(context.Background(), "widgets", "Title", "", nil)
	if !errors.Is(err, ErrLabelsNotApplied) {
		t.Fatalf("err = %v, want ErrLabelsNotApplied", err)
	}
	if ref.Number != 42 {
		t.Errorf("ref = %+v, want the created issue so the caller does not file twice", ref)
	}
}

func TestGitLabCreateIssueRefusals(t *testing.T) {
	fake := newFakeGitLabCreates()
	fake.createFail = true
	f := newTestGitLab(t, fake.server(t).URL, "acme")
	c := f.(IssueCreator)
	if _, err := c.CreateIssue(context.Background(), "widgets", "  ", "", nil); err == nil {
		t.Error("empty title accepted")
	}
	if _, err := c.CreateIssue(context.Background(), "widgets", "T", "", nil); err == nil || !strings.Contains(err.Error(), "status 422") {
		t.Errorf("err = %v, want the forge's 422", err)
	}
}

func TestGitLabFindIssueByMarker(t *testing.T) {
	fake := newFakeGitLabCreates()
	f := newTestGitLab(t, fake.server(t).URL, "acme").(IssueFinder)

	ref, ok, err := f.FindIssueByMarker(context.Background(), "widgets", "<!-- m:abc -->")
	if err != nil || !ok || ref.Number != 5 || ref.URL != "u5" {
		t.Fatalf("got %+v, %v, %v; want #5", ref, ok, err)
	}
	if _, ok, err := f.FindIssueByMarker(context.Background(), "widgets", "<!-- none -->"); ok || err != nil {
		t.Errorf("missing marker: ok=%v err=%v", ok, err)
	}
	if _, _, err := f.FindIssueByMarker(context.Background(), "widgets", ""); err == nil {
		t.Error("empty marker accepted")
	}
}

// A full first page forces the scan onto the second, where the marker sits,
// and an empty second page ends it inside the bound.
func TestGitLabFindIssueByMarkerScansPages(t *testing.T) {
	fake := newFakeGitLabCreates()
	page1 := make([]string, markerLookupPerPage)
	for i := range page1 {
		page1[i] = fmt.Sprintf(`{"iid": %d, "description": "no marker here"}`, i+1)
	}
	fake.issues = "[" + strings.Join(page1, ",") + "]"
	fake.issuesPage2 = `[{"iid": 500, "description": "x <!-- m:z9 --> y", "web_url": "u500"}]`
	f := newTestGitLab(t, fake.server(t).URL, "acme").(IssueFinder)

	ref, ok, err := f.FindIssueByMarker(context.Background(), "widgets", "<!-- m:z9 -->")
	if err != nil || !ok || ref.Number != 500 {
		t.Fatalf("got %+v, %v, %v; want #500 from the second page", ref, ok, err)
	}
}

func TestGitLabCreateChangeRequest(t *testing.T) {
	fake := newFakeGitLabCreates()
	f := newTestGitLab(t, fake.server(t).URL, "acme").(ChangeRequestCreator)

	ref, err := f.CreateChangeRequest(context.Background(), "widgets", ChangeRequestSpec{
		Head: "fix-1", Title: "fix: one", Body: "Fixes #1", Labels: []string{"ready-for-review"},
	})
	if err != nil {
		t.Fatalf("CreateChangeRequest: %v", err)
	}
	if ref.Number != 42 || ref.AlreadyExisted {
		t.Errorf("ref = %+v", ref)
	}
	creates := fake.calls("POST /api/v4/projects/acme%2Fwidgets/merge_requests")
	if len(creates) != 1 || creates[0]["source_branch"] != "fix-1" || creates[0]["target_branch"] != "trunk" || creates[0]["description"] != "Fixes #1" {
		t.Fatalf("create bodies = %v, want base resolved to the default branch", creates)
	}
	labels := fake.calls("PUT /api/v4/projects/acme%2Fwidgets/merge_requests/42")
	if len(labels) != 1 || labels[0]["add_labels"] != "ready-for-review" {
		t.Errorf("label calls = %v, want the merge request tree, not the issue tree", labels)
	}
}

func TestGitLabCreateChangeRequestReusesOpenHead(t *testing.T) {
	fake := newFakeGitLabCreates()
	fake.openMRs = `[{"iid": 9, "web_url": "u9", "source_branch": "fix-1", "target_branch": "trunk", "state": "opened"}]`
	f := newTestGitLab(t, fake.server(t).URL, "acme").(ChangeRequestCreator)

	ref, err := f.CreateChangeRequest(context.Background(), "widgets", ChangeRequestSpec{Head: "fix-1", Title: "t"})
	if err != nil {
		t.Fatalf("CreateChangeRequest: %v", err)
	}
	if ref.Number != 9 || !ref.AlreadyExisted {
		t.Errorf("ref = %+v, want the open !9", ref)
	}
	if creates := fake.calls("POST /api/v4/projects/acme%2Fwidgets/merge_requests"); len(creates) != 0 {
		t.Errorf("opened a second merge request: %v", creates)
	}
}

func TestGitLabCreateChangeRequestRefusals(t *testing.T) {
	fake := newFakeGitLabCreates()
	fake.createFail = true
	f := newTestGitLab(t, fake.server(t).URL, "acme").(ChangeRequestCreator)
	ctx := context.Background()
	if _, err := f.CreateChangeRequest(ctx, "widgets", ChangeRequestSpec{Title: "t"}); err == nil {
		t.Error("missing head accepted")
	}
	if _, err := f.CreateChangeRequest(ctx, "widgets", ChangeRequestSpec{Head: "h", Base: "trunk", Title: "t"}); err == nil || !strings.Contains(err.Error(), "status 422") {
		t.Errorf("err = %v, want the forge's 422", err)
	}
}
