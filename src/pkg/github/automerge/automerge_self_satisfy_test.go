package automerge

// Eligibility, soak, idempotency and per-pass-cap tests for the Prow
// merge-gate self-satisfaction pass (P0-1). The fake label writer asserts the
// exact labels and that only a PR whose current head was inspected is
// labelled.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
)

func boolPtr(v bool) *bool { return &v }

func TestSelfSatisfySkipReasonEligibilityMatrix(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	old := now.Add(-time.Hour)
	base := selfSatisfyFacts{
		State:            "open",
		BaseRef:          "v5",
		DefaultBranch:    "v5",
		Labels:           []string{"author/hive"},
		CreatedAt:        old,
		HeadPushedAt:     old,
		Now:              now,
		Soak:             15 * time.Minute,
		HeadSHA:          "head1",
		MergeableState:   "clean",
		Mergeable:        boolPtr(true),
		RequireMergeable: true,
	}
	tests := []struct {
		name   string
		mutate func(*selfSatisfyFacts)
		want   string
	}{
		{name: "hive authored, clean, soaked", want: ""},
		{name: "trusted role", mutate: func(f *selfSatisfyFacts) { f.Labels = []string{"role/trusted"} }, want: ""},
		{name: "closed", mutate: func(f *selfSatisfyFacts) { f.State = "closed" }, want: "not-open"},
		{name: "draft", mutate: func(f *selfSatisfyFacts) { f.Draft = true }, want: "draft"},
		{name: "missing base", mutate: func(f *selfSatisfyFacts) { f.BaseRef = "" }, want: "missing-base"},
		{name: "not default branch", mutate: func(f *selfSatisfyFacts) { f.BaseRef = "release-1" }, want: "not-default-branch"},
		{name: "unknown default branch is rechecked later", mutate: func(f *selfSatisfyFacts) { f.DefaultBranch = "" }, want: ""},
		{name: "contributor author", mutate: func(f *selfSatisfyFacts) { f.Labels = []string{"author/clanker"} }, want: "untrusted-author"},
		{name: "no author labels", mutate: func(f *selfSatisfyFacts) { f.Labels = nil }, want: "untrusted-author"},
		{name: "do not merge", mutate: func(f *selfSatisfyFacts) { f.Labels = append(f.Labels, "do-not-merge/hold") }, want: "label:do-not-merge/hold"},
		{name: "hold", mutate: func(f *selfSatisfyFacts) { f.Labels = append(f.Labels, "hold") }, want: "label:hold"},
		{name: "needs human", mutate: func(f *selfSatisfyFacts) { f.Labels = append(f.Labels, "needs-human") }, want: "label:needs-human"},
		{name: "045 decision", mutate: func(f *selfSatisfyFacts) { f.Labels = append(f.Labels, "stage/045-needs-decision") }, want: "label:stage/045-needs-decision"},
		{name: "085 decision", mutate: func(f *selfSatisfyFacts) { f.Labels = append(f.Labels, "stage/085-needs-decision") }, want: "label:stage/085-needs-decision"},
		{name: "overlap conflict", mutate: func(f *selfSatisfyFacts) { f.Labels = append(f.Labels, "conflicts-with-open-pr") }, want: "label:conflicts-with-open-pr"},
		{name: "WIP", mutate: func(f *selfSatisfyFacts) { f.Labels = append(f.Labels, "WIP") }, want: "label:wip"},
		{name: "WIP prefix", mutate: func(f *selfSatisfyFacts) { f.Labels = append(f.Labels, "WIP: do not review") }, want: "label:wip: do not review"},
		{name: "already satisfied", mutate: func(f *selfSatisfyFacts) { f.Labels = append(f.Labels, "lgtm", "approved") }, want: "already-satisfied"},
		{name: "applied for this head", mutate: func(f *selfSatisfyFacts) { f.LastAppliedHead = "head1" }, want: "applied-for-head"},
		{name: "PR soaking", mutate: func(f *selfSatisfyFacts) {
			f.CreatedAt = now.Add(-time.Minute)
			f.HeadPushedAt = old
		}, want: "soaking"},
		{name: "head soaking", mutate: func(f *selfSatisfyFacts) {
			f.CreatedAt = old
			f.HeadPushedAt = now.Add(-time.Minute)
		}, want: "head-soaking"},
		{name: "blocked is the missing-label state, not a conflict", mutate: func(f *selfSatisfyFacts) { f.MergeableState = "blocked" }, want: ""},
		{name: "unstable is Tide pending, not a conflict", mutate: func(f *selfSatisfyFacts) { f.MergeableState = "unstable" }, want: ""},
		{name: "conflicting", mutate: func(f *selfSatisfyFacts) { f.MergeableState = "dirty" }, want: "not-mergeable"},
		{name: "behind", mutate: func(f *selfSatisfyFacts) { f.MergeableState = "behind" }, want: "not-mergeable"},
		{name: "unknown on the fresh read", mutate: func(f *selfSatisfyFacts) { f.MergeableState = "unknown" }, want: "not-mergeable"},
		{name: "mergeable false", mutate: func(f *selfSatisfyFacts) { f.Mergeable = boolPtr(false) }, want: "not-mergeable"},
		{name: "mergeable absent on the fresh read", mutate: func(f *selfSatisfyFacts) { f.Mergeable = nil }, want: "not-mergeable"},
		{name: "other state on the fresh read", mutate: func(f *selfSatisfyFacts) { f.MergeableState = "has_hooks" }, want: "not-mergeable"},
		{name: "list payload without mergeable state is rechecked later", mutate: func(f *selfSatisfyFacts) {
			f.MergeableState = ""
			f.Mergeable = nil
			f.RequireMergeable = false
		}, want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := base
			if tc.mutate != nil {
				tc.mutate(&f)
			}
			if got := selfSatisfySkipReason(f); got != tc.want {
				t.Fatalf("selfSatisfySkipReason() = %q, want %q", got, tc.want)
			}
		})
	}
}

type selfSatisfyLabelCall struct {
	Repo   string
	Number int
	Labels []string
}

type selfSatisfyTransport struct {
	client  *hgithub.Client
	repos   []string
	mu      sync.Mutex
	calls   []selfSatisfyLabelCall
	failAdd error
}

func (t *selfSatisfyTransport) GoGitHub() *gh.Client   { return t.client.GoGitHub() }
func (t *selfSatisfyTransport) Repositories() []string { return t.repos }
func (t *selfSatisfyTransport) SplitRepo(repo string) (string, string) {
	parts := strings.SplitN(repo, "/", 2)
	if len(parts) != 2 {
		return "acme", repo
	}
	return parts[0], parts[1]
}
func (t *selfSatisfyTransport) AutoMergeLabel() string                                  { return "auto-merge" }
func (t *selfSatisfyTransport) AppBotLogin() string                                     { return testHiveAppBotLogin }
func (t *selfSatisfyTransport) IsExemptLabels([]string) bool                            { return false }
func (t *selfSatisfyTransport) IsHeldLabels([]string) bool                              { return false }
func (t *selfSatisfyTransport) UpdateBranch(context.Context, string, int) error         { return nil }
func (t *selfSatisfyTransport) RecordPRMergedAudit(string, int, string, string, string) {}
func (t *selfSatisfyTransport) AddLabels(_ context.Context, repo string, number int, labels []string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.failAdd != nil {
		return t.failAdd
	}
	t.calls = append(t.calls, selfSatisfyLabelCall{Repo: repo, Number: number, Labels: append([]string(nil), labels...)})
	return nil
}

type selfSatisfyPRSpec struct {
	Number        int
	State         string
	Draft         bool
	BaseRef       string
	BaseBranch    string
	Labels        []string
	Head          string
	Author        string
	CreatedAt     time.Time
	UpdatedAt     time.Time
	Mergeable     string
	MergeableBool *bool
	Files         []string
	CheckStatus   string
	CheckConc     string
}

func (s selfSatisfyPRSpec) head() string {
	if s.Head != "" {
		return s.Head
	}
	return fmt.Sprintf("head%d", s.Number)
}

func (s selfSatisfyPRSpec) listJSON() map[string]any {
	baseRef := s.BaseRef
	if baseRef == "" {
		baseRef = "v5"
	}
	state := s.State
	if state == "" {
		state = "open"
	}
	labels := make([]map[string]string, 0, len(s.Labels))
	for _, l := range s.Labels {
		labels = append(labels, map[string]string{"name": l})
	}
	mergeable := true
	if s.MergeableBool != nil {
		mergeable = *s.MergeableBool
	}
	return map[string]any{
		"number":          s.Number,
		"state":           state,
		"draft":           s.Draft,
		"user":            map[string]string{"login": s.Author},
		"head":            map[string]string{"sha": s.head()},
		"base":            map[string]string{"ref": baseRef},
		"labels":          labels,
		"created_at":      s.CreatedAt,
		"updated_at":      s.UpdatedAt,
		"mergeable":       mergeable,
		"mergeable_state": s.Mergeable,
	}
}

func (s selfSatisfyPRSpec) detailJSON() map[string]any {
	out := s.listJSON()
	baseRef := s.BaseRef
	if baseRef == "" {
		baseRef = "v5"
	}
	defaultBranch := s.BaseBranch
	if defaultBranch == "" {
		defaultBranch = "v5"
	}
	out["base"] = map[string]any{
		"ref":  baseRef,
		"repo": map[string]string{"full_name": "acme/widget", "default_branch": defaultBranch},
	}
	return out
}

type selfSatisfyAPI struct {
	mu    sync.Mutex
	specs map[int]selfSatisfyPRSpec
	heads map[int]string
}

func (a *selfSatisfyAPI) server(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		path := r.URL.Path
		switch {
		case r.Method == http.MethodGet && path == "/repos/acme/widget/pulls":
			var out []map[string]any
			for _, number := range sortedSpecNumbers(a.specs) {
				out = append(out, a.specs[number].listJSON())
			}
			_ = json.NewEncoder(w).Encode(out)
			return
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/acme/widget/pulls/"):
			rest := strings.TrimPrefix(path, "/repos/acme/widget/pulls/")
			if strings.HasSuffix(rest, "/files") {
				number, _ := strconv.Atoi(strings.TrimSuffix(rest, "/files"))
				spec := a.specs[number]
				var files []map[string]string
				for _, f := range spec.Files {
					files = append(files, map[string]string{"filename": f})
				}
				_ = json.NewEncoder(w).Encode(files)
				return
			}
			number, err := strconv.Atoi(rest)
			if err != nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			spec := a.specs[number]
			// Simulate a push between the list and the fresh read when a
			// test sets heads[number].
			if head, ok := a.heads[number]; ok && head != "" {
				spec.Head = head
			}
			_ = json.NewEncoder(w).Encode(spec.detailJSON())
			return
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/acme/widget/rules/branches/"):
			_ = json.NewEncoder(w).Encode([]map[string]any{})
			return
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/acme/widget/branches/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name":      strings.TrimPrefix(path, "/repos/acme/widget/branches/"),
				"protected": true,
				"protection": map[string]any{
					"required_status_checks": map[string]any{
						"contexts": []string{"build"},
						"checks":   []map[string]any{{"context": "build"}},
					},
				},
			})
			return
		case r.Method == http.MethodGet && strings.Contains(path, "/commits/") && strings.HasSuffix(path, "/status"):
			_ = json.NewEncoder(w).Encode(map[string]any{"state": "success", "total_count": 0, "statuses": []any{}})
			return
		case r.Method == http.MethodGet && strings.Contains(path, "/commits/") && strings.HasSuffix(path, "/check-runs"):
			number := numberFromCheckRunsPath(path, a.specs)
			spec := a.specs[number]
			status := spec.CheckStatus
			if status == "" {
				status = "completed"
			}
			conclusion := spec.CheckConc
			if conclusion == "" {
				conclusion = "success"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total_count": 1,
				"check_runs": []map[string]any{{
					"id": 1, "name": "build", "head_sha": spec.head(), "status": status,
					"conclusion": conclusion, "started_at": spec.UpdatedAt, "completed_at": spec.UpdatedAt,
				}},
			})
			return
		}
		t.Errorf("unexpected request %s %s", r.Method, path)
		w.WriteHeader(http.StatusNotFound)
	}))
}

func sortedSpecNumbers(specs map[int]selfSatisfyPRSpec) []int {
	out := make([]int, 0, len(specs))
	for n := range specs {
		out = append(out, n)
	}
	sort.Ints(out)
	return out
}

func numberFromCheckRunsPath(path string, specs map[int]selfSatisfyPRSpec) int {
	for n, spec := range specs {
		if strings.Contains(path, "/commits/"+spec.head()+"/") {
			return n
		}
	}
	return 0
}

func newSelfSatisfyEngine(t *testing.T, specs []selfSatisfyPRSpec, policy SelfSatisfyPolicy) (*Engine, *selfSatisfyTransport, *selfSatisfyAPI, *[]SelfSatisfyEvent) {
	t.Helper()
	hgithub.ResetREST404NegativeCacheForTest()
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	api := &selfSatisfyAPI{specs: map[int]selfSatisfyPRSpec{}, heads: map[int]string{}}
	for _, s := range specs {
		if s.CreatedAt.IsZero() {
			s.CreatedAt = now.Add(-time.Hour)
		}
		if s.UpdatedAt.IsZero() {
			s.UpdatedAt = now.Add(-time.Hour)
		}
		if s.Author == "" {
			s.Author = "hive[bot]"
		}
		api.specs[s.Number] = s
	}
	srv := api.server(t)
	t.Cleanup(srv.Close)
	client := hgithub.NewClient("token", "acme", []string{"widget"}, nil, srv.URL)
	client.SetAppBotLogin(testHiveAppBotLogin)
	transport := &selfSatisfyTransport{client: client, repos: []string{"acme/widget"}}
	events := &[]SelfSatisfyEvent{}
	engine := New(transport, Options{
		MinHeadAge:        0,
		Now:               func() time.Time { return now },
		SelfSatisfyPolicy: func() SelfSatisfyPolicy { return policy },
		SelfSatisfyAudit:  func(e SelfSatisfyEvent) { *events = append(*events, e) },
	})
	return engine, transport, api, events
}

func TestSelfSatisfyPassAppliesExactLabels(t *testing.T) {
	engine, transport, _, events := newSelfSatisfyEngine(t, []selfSatisfyPRSpec{{
		Number: 7, Labels: []string{"author/hive"}, Mergeable: "clean",
	}}, SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: 3})
	result, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("pass error = %v", err)
	}
	if result.Applied != 1 {
		t.Fatalf("applied = %d, want 1", result.Applied)
	}
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if len(transport.calls) != 1 {
		t.Fatalf("label writes = %d, want 1", len(transport.calls))
	}
	call := transport.calls[0]
	if call.Repo != "acme/widget" || call.Number != 7 || len(call.Labels) != 2 || call.Labels[0] != "lgtm" || call.Labels[1] != "approved" {
		t.Fatalf("label call = %+v, want acme/widget#7 [lgtm approved]", call)
	}
	if len(*events) != 1 || (*events)[0].HeadSHA != "head7" || (*events)[0].Repo != "acme/widget" {
		t.Fatalf("audit events = %+v, want one naming acme/widget#7 head7", *events)
	}
}

// A green PR on a protected Prow branch reads `blocked` while it waits for
// lgtm/approved and `unstable` while only Tide is pending; neither is a
// conflict. The mergeable boolean is the conflict test.
func TestSelfSatisfyPassMergeabilityStates(t *testing.T) {
	tests := []struct {
		name      string
		state     string
		mergeable *bool
		wantCalls int
	}{
		{name: "clean", state: "clean", wantCalls: 1},
		{name: "blocked waiting on labels", state: "blocked", wantCalls: 1},
		{name: "unstable waiting on Tide", state: "unstable", wantCalls: 1},
		{name: "dirty", state: "dirty", wantCalls: 0},
		{name: "behind", state: "behind", wantCalls: 0},
		{name: "unknown", state: "unknown", wantCalls: 0},
		{name: "mergeable false", state: "blocked", mergeable: boolPtr(false), wantCalls: 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			engine, transport, _, _ := newSelfSatisfyEngine(t, []selfSatisfyPRSpec{{
				Number: 7, Labels: []string{"author/hive"}, Mergeable: tc.state, MergeableBool: tc.mergeable,
			}}, SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: 3})
			if _, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{}); err != nil {
				t.Fatalf("pass error = %v", err)
			}
			transport.mu.Lock()
			defer transport.mu.Unlock()
			if len(transport.calls) != tc.wantCalls {
				t.Fatalf("label writes = %d, want %d (state=%q mergeable=%v)", len(transport.calls), tc.wantCalls, tc.state, tc.mergeable)
			}
		})
	}
}

func TestSelfSatisfyPassDoesNotLabelMovedHead(t *testing.T) {
	engine, transport, api, _ := newSelfSatisfyEngine(t, []selfSatisfyPRSpec{{
		Number: 7, Labels: []string{"author/hive"}, Mergeable: "clean",
	}}, SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: 3})
	// The list says head7; the fresh read says head-pushed.
	api.heads[7] = "head-pushed"
	if _, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{}); err != nil {
		t.Fatalf("pass error = %v", err)
	}
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if len(transport.calls) != 0 {
		t.Fatalf("label writes = %d, want 0 on a head that moved between list and read", len(transport.calls))
	}
}

func TestSelfSatisfyPassSoak(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name      string
		createdAt time.Time
		wantCalls int
	}{
		{name: "within soak", createdAt: now.Add(-5 * time.Minute), wantCalls: 0},
		{name: "past soak", createdAt: now.Add(-20 * time.Minute), wantCalls: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			engine, transport, _, _ := newSelfSatisfyEngine(t, []selfSatisfyPRSpec{{
				Number: 7, Labels: []string{"author/hive"}, Mergeable: "clean",
				CreatedAt: tc.createdAt, UpdatedAt: tc.createdAt,
			}}, SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: 3})
			if _, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{}); err != nil {
				t.Fatalf("pass error = %v", err)
			}
			transport.mu.Lock()
			defer transport.mu.Unlock()
			if len(transport.calls) != tc.wantCalls {
				t.Fatalf("label writes = %d, want %d", len(transport.calls), tc.wantCalls)
			}
		})
	}
}

func TestSelfSatisfyPassIdempotent(t *testing.T) {
	engine, transport, _, _ := newSelfSatisfyEngine(t, []selfSatisfyPRSpec{
		{Number: 7, Labels: []string{"author/hive", "lgtm", "approved"}, Mergeable: "clean"},
		{Number: 8, Labels: []string{"author/hive"}, Mergeable: "clean"},
	}, SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: 3})
	for i := 0; i < 2; i++ {
		if _, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{}); err != nil {
			t.Fatalf("pass %d error = %v", i, err)
		}
	}
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if len(transport.calls) != 1 || transport.calls[0].Number != 8 {
		t.Fatalf("label calls = %+v, want exactly one on #8", transport.calls)
	}
}

func TestSelfSatisfyPassPerPassCap(t *testing.T) {
	var specs []selfSatisfyPRSpec
	for i := 1; i <= 5; i++ {
		specs = append(specs, selfSatisfyPRSpec{Number: i, Labels: []string{"author/hive"}, Mergeable: "clean"})
	}
	engine, transport, _, _ := newSelfSatisfyEngine(t, specs, SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: 2})
	result, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("pass error = %v", err)
	}
	if result.Applied != 2 {
		t.Fatalf("applied = %d, want 2", result.Applied)
	}
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if len(transport.calls) != 2 {
		t.Fatalf("label writes = %d, want 2", len(transport.calls))
	}
}

func TestSelfSatisfyPassSkipsIneligiblePRs(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name string
		spec selfSatisfyPRSpec
	}{
		{name: "contributor author", spec: selfSatisfyPRSpec{Number: 1, Labels: []string{"author/clanker"}, Mergeable: "clean"}},
		{name: "needs human", spec: selfSatisfyPRSpec{Number: 1, Labels: []string{"author/hive", "needs-human"}, Mergeable: "clean"}},
		{name: "hold", spec: selfSatisfyPRSpec{Number: 1, Labels: []string{"author/hive", "hold"}, Mergeable: "clean"}},
		{name: "draft", spec: selfSatisfyPRSpec{Number: 1, Labels: []string{"author/hive"}, Mergeable: "clean", Draft: true}},
		{name: "not clean", spec: selfSatisfyPRSpec{Number: 1, Labels: []string{"author/hive"}, Mergeable: "dirty"}},
		{name: "red required check", spec: selfSatisfyPRSpec{Number: 1, Labels: []string{"author/hive"}, Mergeable: "clean", CheckConc: "failure"}},
		{name: "pending required check", spec: selfSatisfyPRSpec{Number: 1, Labels: []string{"author/hive"}, Mergeable: "clean", CheckStatus: "in_progress"}},
		{name: "ADOPTERS", spec: selfSatisfyPRSpec{Number: 1, Labels: []string{"author/hive"}, Mergeable: "clean", Files: []string{"ADOPTERS.md"}}},
		{name: "not default branch", spec: selfSatisfyPRSpec{Number: 1, Labels: []string{"author/hive"}, Mergeable: "clean", BaseRef: "release-1", BaseBranch: "v5", CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour)}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.spec.CreatedAt.IsZero() {
				tc.spec.CreatedAt = now.Add(-time.Hour)
			}
			if tc.spec.UpdatedAt.IsZero() {
				tc.spec.UpdatedAt = now.Add(-time.Hour)
			}
			engine, transport, _, _ := newSelfSatisfyEngine(t, []selfSatisfyPRSpec{tc.spec}, SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: 3})
			if _, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{}); err != nil {
				t.Fatalf("pass error = %v", err)
			}
			transport.mu.Lock()
			defer transport.mu.Unlock()
			if len(transport.calls) != 0 {
				t.Fatalf("label writes = %+v, want none", transport.calls)
			}
		})
	}
}

func TestSelfSatisfyPassDisabled(t *testing.T) {
	engine, transport, _, _ := newSelfSatisfyEngine(t, []selfSatisfyPRSpec{{
		Number: 7, Labels: []string{"author/hive"}, Mergeable: "clean",
	}}, SelfSatisfyPolicy{Enabled: false, Soak: 15 * time.Minute, MaxPerPass: 3})
	if _, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{}); err != nil {
		t.Fatalf("pass error = %v", err)
	}
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if len(transport.calls) != 0 {
		t.Fatalf("label writes = %d, want none with the pass disabled", len(transport.calls))
	}
}

func TestSelfSatisfyPassSkipsProtectedRepo(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	hgithub.ResetREST404NegativeCacheForTest()
	client := hgithub.NewClient("token", "llm-d", []string{"hive"}, nil, "https://api.github.com/")
	transport := &selfSatisfyTransport{client: client, repos: []string{"llm-d/hive"}}
	engine := New(transport, Options{
		Now: func() time.Time { return now },
		SelfSatisfyPolicy: func() SelfSatisfyPolicy {
			return SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: 3}
		},
	})
	result, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("pass error = %v", err)
	}
	if result.Seen != 0 || len(transport.calls) != 0 {
		t.Fatalf("protected repo was touched: seen=%d calls=%v", result.Seen, transport.calls)
	}
}

// A sentinel alert label blocks Hive approval by design: the pass must skip
// the PR without attempting the label write, and a write the label gate
// refuses for the sentinel is an expected skip logged below WARN, not a
// repeated runtime error (hivecommons/hive#21964).
func TestSelfSatisfyPassSkipsSentinelAlertPR(t *testing.T) {
	engine, transport, _, _ := newSelfSatisfyEngine(t, []selfSatisfyPRSpec{{
		Number: 7, Labels: []string{"author/hive", "sentinel-alert"}, Mergeable: "clean",
	}}, SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: 3})
	result, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("pass error = %v", err)
	}
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if len(transport.calls) != 0 || result.Applied != 0 {
		t.Fatalf("label writes = %+v applied = %d, want none on a sentinel-labelled PR", transport.calls, result.Applied)
	}
}

func TestSelfSatisfyPassSentinelRefusalIsNotWarned(t *testing.T) {
	engine, transport, _, _ := newSelfSatisfyEngine(t, []selfSatisfyPRSpec{{
		Number: 7, Labels: []string{"author/hive"}, Mergeable: "clean",
	}}, SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: 3})
	var logs bytes.Buffer
	engine.logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
	transport.failAdd = fmt.Errorf("github: add labels to acme/widget#7: approval label on acme/widget#7: %w", hgithub.ErrSentinelAlertBlocksApproval)
	result, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("pass error = %v", err)
	}
	if result.Applied != 0 || result.Skipped == 0 {
		t.Fatalf("result = %+v, want the PR skipped", result)
	}
	if strings.Contains(logs.String(), "could not apply labels") {
		t.Fatalf("sentinel refusal logged as a WARN: %s", logs.String())
	}

	// Any other write failure is still a warning.
	logs.Reset()
	transport.failAdd = fmt.Errorf("boom")
	if _, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{}); err != nil {
		t.Fatalf("pass error = %v", err)
	}
	if !strings.Contains(logs.String(), "could not apply labels") {
		t.Fatalf("logs = %q, want the write failure warned", logs.String())
	}
}
