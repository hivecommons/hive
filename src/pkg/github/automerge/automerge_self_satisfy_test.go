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
	"github.com/hivecommons/hive/pkg/reviewgate"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

func boolPtr(v bool) *bool { return &v }

// selfSatisfyTestStage is the stage of a PR the hive reviewed and approved
// at its current head with only the merge left.
const selfSatisfyTestStage = "stage/080-awaiting-merge-admission"

// selfSatisfyTestNow is the fixed clock every self-satisfy engine test runs
// under (newSelfSatisfyEngine); the lane-author record tests note their
// records at the same instant so they read as fresh.
var selfSatisfyTestNow = time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

func TestSelfSatisfySkipReasonEligibilityMatrix(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	old := now.Add(-time.Hour)
	base := selfSatisfyFacts{
		State:            "open",
		BaseRef:          "v5",
		DefaultBranch:    "v5",
		Labels:           []string{"author/hive", selfSatisfyTestStage},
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
		{name: "trusted role", mutate: func(f *selfSatisfyFacts) { f.Labels = []string{"role/trusted", selfSatisfyTestStage} }, want: ""},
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
		{name: "WIP", mutate: func(f *selfSatisfyFacts) { f.Labels = append(f.Labels, "WIP") }, want: "label:wip"},
		{name: "WIP prefix", mutate: func(f *selfSatisfyFacts) { f.Labels = append(f.Labels, "WIP: do not review") }, want: "label:wip: do not review"},
		{name: "size XL", mutate: func(f *selfSatisfyFacts) { f.Labels = append(f.Labels, "size/XL") }, want: "label:size/xl"},
		{name: "size xl lowercase", mutate: func(f *selfSatisfyFacts) { f.Labels = append(f.Labels, "size/xl") }, want: "label:size/xl"},
		{name: "size XXL", mutate: func(f *selfSatisfyFacts) { f.Labels = append(f.Labels, "size/XXL") }, want: "label:size/xxl"},
		{name: "size L is not oversize", mutate: func(f *selfSatisfyFacts) { f.Labels = append(f.Labels, "size/L") }, want: ""},
		{name: "needs owner merge", mutate: func(f *selfSatisfyFacts) { f.Labels = append(f.Labels, "needs-owner-merge") }, want: "label:needs-owner-merge"},
		{name: "no stage", mutate: func(f *selfSatisfyFacts) { f.Labels = []string{"author/hive"} }, want: "stage:none"},
		{name: "050 review pending", mutate: func(f *selfSatisfyFacts) { f.Labels = []string{"role/trusted", "stage/050-review-pending"} }, want: "stage:stage/050-review-pending"},
		{name: "060 reviewed, gate pending", mutate: func(f *selfSatisfyFacts) { f.Labels = []string{"role/trusted", "stage/060-reviewed"} }, want: "stage:stage/060-reviewed"},
		{name: "070 fixing", mutate: func(f *selfSatisfyFacts) { f.Labels = []string{"author/hive", "stage/070-fixing"} }, want: "stage:stage/070-fixing"},
		{name: "072 returned to contributor", mutate: func(f *selfSatisfyFacts) { f.Labels = []string{"role/trusted", "stage/072-returned-to-contributor"} }, want: "stage:stage/072-returned-to-contributor"},
		{name: "090 ready for human merge", mutate: func(f *selfSatisfyFacts) { f.Labels = []string{"role/trusted", "stage/090-ready-for-human-merge"} }, want: "stage:stage/090-ready-for-human-merge"},
		{name: "095 pre-merge soak", mutate: func(f *selfSatisfyFacts) { f.Labels = []string{"author/hive", "stage/095-pre-merge-soak"} }, want: ""},
		{name: "100 merge queue", mutate: func(f *selfSatisfyFacts) { f.Labels = []string{"author/hive", "stage/100-merge-queue"} }, want: ""},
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
	// NoTide leaves the `tide` commit status off the head.
	NoTide bool
	// Events are the PR's issue events (label history).
	Events []map[string]any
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
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/acme/widget/issues/") && strings.HasSuffix(path, "/events"):
			number, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(path, "/repos/acme/widget/issues/"), "/events"))
			events := a.specs[number].Events
			if events == nil {
				events = []map[string]any{}
			}
			_ = json.NewEncoder(w).Encode(events)
			return
		case r.Method == http.MethodGet && strings.Contains(path, "/commits/") && strings.HasSuffix(path, "/status"):
			statuses := []map[string]any{}
			if spec, ok := a.specs[numberFromCheckRunsPath(path, a.specs)]; ok && !spec.NoTide {
				statuses = append(statuses, map[string]any{"context": "tide", "state": "pending", "creator": map[string]string{"login": "prow-bot"}})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"state": "pending", "total_count": len(statuses), "statuses": statuses})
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

func newSelfSatisfyEngine(t *testing.T, specs []selfSatisfyPRSpec, policy SelfSatisfyPolicy, extra ...func(*Options)) (*Engine, *selfSatisfyTransport, *selfSatisfyAPI, *[]SelfSatisfyEvent) {
	t.Helper()
	hgithub.ResetREST404NegativeCacheForTest()
	now := selfSatisfyTestNow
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
	opts := Options{
		MinHeadAge:        0,
		Now:               func() time.Time { return now },
		SelfSatisfyPolicy: func() SelfSatisfyPolicy { return policy },
		SelfSatisfyAudit:  func(e SelfSatisfyEvent) { *events = append(*events, e) },
	}
	for _, edit := range extra {
		edit(&opts)
	}
	engine := New(transport, opts)
	return engine, transport, api, events
}

func TestSelfSatisfyPassAppliesExactLabels(t *testing.T) {
	engine, transport, _, events := newSelfSatisfyEngine(t, []selfSatisfyPRSpec{{
		Number: 7, Labels: []string{"author/hive", selfSatisfyTestStage}, Mergeable: "clean",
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
				Number: 7, Labels: []string{"author/hive", selfSatisfyTestStage}, Mergeable: tc.state, MergeableBool: tc.mergeable,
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
		Number: 7, Labels: []string{"author/hive", selfSatisfyTestStage}, Mergeable: "clean",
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
				Number: 7, Labels: []string{"author/hive", selfSatisfyTestStage}, Mergeable: "clean",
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
		{Number: 7, Labels: []string{"author/hive", selfSatisfyTestStage, "lgtm", "approved"}, Mergeable: "clean"},
		{Number: 8, Labels: []string{"author/hive", selfSatisfyTestStage}, Mergeable: "clean"},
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
		specs = append(specs, selfSatisfyPRSpec{Number: i, Labels: []string{"author/hive", selfSatisfyTestStage}, Mergeable: "clean"})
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
		{name: "needs human", spec: selfSatisfyPRSpec{Number: 1, Labels: []string{"author/hive", selfSatisfyTestStage, "needs-human"}, Mergeable: "clean"}},
		{name: "hold", spec: selfSatisfyPRSpec{Number: 1, Labels: []string{"author/hive", selfSatisfyTestStage, "hold"}, Mergeable: "clean"}},
		{name: "draft", spec: selfSatisfyPRSpec{Number: 1, Labels: []string{"author/hive", selfSatisfyTestStage}, Mergeable: "clean", Draft: true}},
		{name: "not clean", spec: selfSatisfyPRSpec{Number: 1, Labels: []string{"author/hive", selfSatisfyTestStage}, Mergeable: "dirty"}},
		{name: "red required check", spec: selfSatisfyPRSpec{Number: 1, Labels: []string{"author/hive", selfSatisfyTestStage}, Mergeable: "clean", CheckConc: "failure"}},
		{name: "pending required check", spec: selfSatisfyPRSpec{Number: 1, Labels: []string{"author/hive", selfSatisfyTestStage}, Mergeable: "clean", CheckStatus: "in_progress"}},
		{name: "ADOPTERS", spec: selfSatisfyPRSpec{Number: 1, Labels: []string{"author/hive", selfSatisfyTestStage}, Mergeable: "clean", Files: []string{"ADOPTERS.md"}}},
		{name: "not default branch", spec: selfSatisfyPRSpec{Number: 1, Labels: []string{"author/hive", selfSatisfyTestStage}, Mergeable: "clean", BaseRef: "release-1", BaseBranch: "v5", CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour)}},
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
		Number: 7, Labels: []string{"author/hive", selfSatisfyTestStage}, Mergeable: "clean",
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

// An enabled pass reports itself at INFO once per pass — seen/skipped/applied,
// the repos it swept and the stage-050 knob state — even when it applied
// nothing, so a knob enabled on a hive that does not watch the target repo
// cannot look dead (hivecommons/hive#24861). A disabled pass stays silent.
func TestSelfSatisfyPassCompletionLineAtInfo(t *testing.T) {
	const review = "stage/050-review-pending"
	run := func(enabled bool) string {
		engine, _, _, _ := newSelfSatisfyEngine(t, []selfSatisfyPRSpec{{
			Number: 7, Labels: []string{"role/trusted", review}, Mergeable: "blocked",
		}}, SelfSatisfyPolicy{Enabled: enabled, Soak: 15 * time.Minute, MaxPerPass: 3, Stage050: false})
		var logs bytes.Buffer
		engine.logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
		if _, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{}); err != nil {
			t.Fatalf("pass error = %v", err)
		}
		return logs.String()
	}
	enabled := run(true)
	for _, want := range []string{
		`msg="self-satisfy merge gate pass complete"`,
		"seen=1", "skipped=1", "applied=0",
		"repos=acme/widget", "stage_050=false",
	} {
		if !strings.Contains(enabled, want) {
			t.Fatalf("enabled pass log = %q, want it to contain %s", enabled, want)
		}
	}
	if disabled := run(false); strings.Contains(disabled, "pass complete") {
		t.Fatalf("disabled pass log = %q, want no completion line", disabled)
	}
}

// The pass records, once per PR head, why it declined a PR that otherwise
// looks eligible — the live miss was a green trusted stage/050 PR skipped
// silently with the knob off (hivecommons/hive#24861). Routine refusals
// (a draft, an untrusted author) stay DEBUG-only.
func TestSelfSatisfyPassSkipReasonLoggedOncePerHead(t *testing.T) {
	const review = "stage/050-review-pending"
	engine, transport, api, _ := newSelfSatisfyEngine(t, []selfSatisfyPRSpec{{
		Number: 7, Labels: []string{"role/trusted", review}, Mergeable: "blocked",
	}}, SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: 3})
	var logs bytes.Buffer
	engine.logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	countSkips := func() int {
		return strings.Count(logs.String(), `msg="self-satisfy merge gate skipped PR"`)
	}
	for i := 0; i < 2; i++ {
		if _, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{}); err != nil {
			t.Fatalf("pass %d error = %v", i, err)
		}
	}
	if got := countSkips(); got != 1 {
		t.Fatalf("skip lines after two passes on the same head = %d, want 1:\n%s", got, logs.String())
	}
	if !strings.Contains(logs.String(), "reason=stage:"+review) {
		t.Fatalf("skip line does not name the stage reason:\n%s", logs.String())
	}
	transport.mu.Lock()
	calls := len(transport.calls)
	transport.mu.Unlock()
	if calls != 0 {
		t.Fatalf("label writes = %d, want none with the knob off", calls)
	}
	// A new push re-arms the record for the new head.
	api.mu.Lock()
	spec := api.specs[7]
	spec.Head = "head7-new"
	api.specs[7] = spec
	api.mu.Unlock()
	logs.Reset()
	if _, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{}); err != nil {
		t.Fatalf("pass error = %v", err)
	}
	if got := countSkips(); got != 1 {
		t.Fatalf("skip lines on a new head = %d, want 1:\n%s", got, logs.String())
	}
	// Routine refusals are not recorded: a draft and a contributor PR never
	// produce the INFO skip line.
	logs.Reset()
	engine2, _, _, _ := newSelfSatisfyEngine(t, []selfSatisfyPRSpec{
		{Number: 8, Labels: []string{"author/hive", review}, Mergeable: "blocked", Draft: true},
		{Number: 9, Labels: []string{"author/clanker", review}, Mergeable: "blocked"},
	}, SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: 3})
	engine2.logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if _, err := engine2.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{}); err != nil {
		t.Fatalf("pass error = %v", err)
	}
	if got := strings.Count(logs.String(), `msg="self-satisfy merge gate skipped PR"`); got != 0 {
		t.Fatalf("routine refusals logged at INFO:\n%s", logs.String())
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
		Number: 7, Labels: []string{"author/hive", selfSatisfyTestStage, "sentinel-alert"}, Mergeable: "clean",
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
		Number: 7, Labels: []string{"author/hive", selfSatisfyTestStage}, Mergeable: "clean",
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

// An open change request refuses the label write by design: the pass skips
// the PR below WARN, so it is not reported as a repeated runtime error
// (hivecommons/hive#29322). A failed review read is still warned.
func TestSelfSatisfyPassChangeRequestRefusalIsNotWarned(t *testing.T) {
	engine, transport, _, _ := newSelfSatisfyEngine(t, []selfSatisfyPRSpec{{
		Number: 7, Labels: []string{"author/hive", selfSatisfyTestStage}, Mergeable: "clean",
	}}, SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: 3})
	var logs bytes.Buffer
	engine.logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
	transport.failAdd = &reviewgate.BlockedError{Repo: "acme/widget", Number: 7, Blocks: []reviewgate.Block{{Reviewer: "alice", ReviewID: 12}}}
	result, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("pass error = %v", err)
	}
	if result.Applied != 0 || result.Skipped == 0 {
		t.Fatalf("result = %+v, want the PR skipped", result)
	}
	if strings.Contains(logs.String(), "could not apply labels") {
		t.Fatalf("change-request refusal logged as a WARN: %s", logs.String())
	}

	logs.Reset()
	transport.failAdd = &reviewgate.BlockedError{Repo: "acme/widget", Number: 7, Cause: fmt.Errorf("boom")}
	if _, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{}); err != nil {
		t.Fatalf("pass error = %v", err)
	}
	if !strings.Contains(logs.String(), "could not apply labels") {
		t.Fatalf("logs = %q, want the unreadable refusal warned", logs.String())
	}
}

// The labels stand for the hive's approval of the current head and are only
// worth writing where Tide merges: a PR still in review, one the review sent
// back, a person's merge, a repository without Tide, and a head whose labels
// someone else already took back are never labelled (hivecommons/hive#22476).
func TestSelfSatisfyPassRequiresHiveApprovalAndTide(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	pushed := now.Add(-time.Hour)
	labelEvent := func(event, label, actor string, at time.Time) map[string]any {
		return map[string]any{"event": event, "label": map[string]string{"name": label}, "actor": map[string]string{"login": actor}, "created_at": at}
	}
	tests := []struct {
		name         string
		spec         selfSatisfyPRSpec
		autoMergeOff bool
		wantCalls    int
	}{
		{name: "080 with tide is labelled", spec: selfSatisfyPRSpec{Number: 1, Labels: []string{"role/trusted", selfSatisfyTestStage}, Mergeable: "blocked"}, wantCalls: 1},
		{name: "050 review pending without a verdict", spec: selfSatisfyPRSpec{Number: 1, Labels: []string{"role/trusted", "stage/050-review-pending"}, Mergeable: "blocked"}},
		{name: "072 returned to contributor", spec: selfSatisfyPRSpec{Number: 1, Labels: []string{"role/trusted", "stage/072-returned-to-contributor"}, Mergeable: "blocked"}},
		{name: "060 reviewed with a gate pending", spec: selfSatisfyPRSpec{Number: 1, Labels: []string{"role/trusted", "stage/060-reviewed"}, Mergeable: "blocked"}},
		{name: "090 ready for human merge", spec: selfSatisfyPRSpec{Number: 1, Labels: []string{"role/trusted", "stage/090-ready-for-human-merge"}, Mergeable: "blocked"}},
		{name: "needs-owner-merge", spec: selfSatisfyPRSpec{Number: 1, Labels: []string{"role/trusted", selfSatisfyTestStage, "needs-owner-merge"}, Mergeable: "blocked"}},
		{name: "repository auto-merge off", spec: selfSatisfyPRSpec{Number: 1, Labels: []string{"role/trusted", selfSatisfyTestStage}, Mergeable: "blocked"}, autoMergeOff: true},
		{name: "no tide status on the head", spec: selfSatisfyPRSpec{Number: 1, Labels: []string{"role/trusted", selfSatisfyTestStage}, Mergeable: "blocked", NoTide: true}},
		{name: "lgtm removed by someone else after the App applied it on this head", spec: selfSatisfyPRSpec{
			Number: 1, Labels: []string{"role/trusted", selfSatisfyTestStage}, Mergeable: "blocked",
			Events: []map[string]any{
				labelEvent("labeled", "lgtm", testHiveAppBotLogin, pushed.Add(20*time.Minute)),
				labelEvent("labeled", "approved", testHiveAppBotLogin, pushed.Add(20*time.Minute)),
				labelEvent("unlabeled", "approved", "maintainer", pushed.Add(21*time.Minute)),
				labelEvent("unlabeled", "lgtm", "prow-bot", pushed.Add(21*time.Minute)),
			},
		}},
		{name: "labels removed on an earlier head do not block the new head", spec: selfSatisfyPRSpec{
			Number: 1, Labels: []string{"role/trusted", selfSatisfyTestStage}, Mergeable: "blocked",
			Events: []map[string]any{
				labelEvent("labeled", "lgtm", testHiveAppBotLogin, pushed.Add(-2*time.Hour)),
				labelEvent("unlabeled", "lgtm", "prow-bot", pushed.Add(-time.Hour-time.Minute)),
			},
		}, wantCalls: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.spec.CreatedAt = pushed
			tc.spec.UpdatedAt = pushed
			engine, transport, _, _ := newSelfSatisfyEngine(t, []selfSatisfyPRSpec{tc.spec}, SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: 3})
			if tc.autoMergeOff {
				engine.repoAutoMergeEnabled = func(string) bool { return false }
			}
			if _, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{}); err != nil {
				t.Fatalf("pass error = %v", err)
			}
			transport.mu.Lock()
			defer transport.mu.Unlock()
			if len(transport.calls) != tc.wantCalls {
				t.Fatalf("label writes = %+v, want %d", transport.calls, tc.wantCalls)
			}
		})
	}
}

// governor.merge_gate_self_satisfy_stage_050 (hivecommons/hive#24363) admits
// stage/050-review-pending and nothing else: every other stage and every
// exclusion keeps its skip reason with the opt-in on.
func TestSelfSatisfySkipReasonStage050OptIn(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	old := now.Add(-time.Hour)
	const review = "stage/050-review-pending"
	base := selfSatisfyFacts{
		State:            "open",
		BaseRef:          "v5",
		DefaultBranch:    "v5",
		Labels:           []string{"author/hive", review},
		CreatedAt:        old,
		HeadPushedAt:     old,
		Now:              now,
		Soak:             15 * time.Minute,
		HeadSHA:          "head1",
		MergeableState:   "blocked",
		Mergeable:        boolPtr(true),
		RequireMergeable: true,
	}
	tests := []struct {
		name   string
		off    bool
		mutate func(*selfSatisfyFacts)
		want   string
	}{
		{name: "knob off keeps 050 a skip", off: true, want: "stage:" + review},
		{name: "hive authored at 050", want: ""},
		{name: "trusted role at 050", mutate: func(f *selfSatisfyFacts) { f.Labels = []string{"role/trusted", review} }, want: ""},
		{name: "080 still eligible", mutate: func(f *selfSatisfyFacts) { f.Labels = []string{"author/hive", selfSatisfyTestStage} }, want: ""},
		{name: "060 still a skip", mutate: func(f *selfSatisfyFacts) { f.Labels = []string{"author/hive", "stage/060-reviewed"} }, want: "stage:stage/060-reviewed"},
		{name: "070 still a skip", mutate: func(f *selfSatisfyFacts) { f.Labels = []string{"author/hive", "stage/070-fixing"} }, want: "stage:stage/070-fixing"},
		{name: "090 still a skip", mutate: func(f *selfSatisfyFacts) { f.Labels = []string{"author/hive", "stage/090-ready-for-human-merge"} }, want: "stage:stage/090-ready-for-human-merge"},
		{name: "no stage still a skip", mutate: func(f *selfSatisfyFacts) { f.Labels = []string{"author/hive"} }, want: "stage:none"},
		{name: "contributor", mutate: func(f *selfSatisfyFacts) { f.Labels = []string{"author/clanker", review} }, want: "untrusted-author"},
		{name: "draft", mutate: func(f *selfSatisfyFacts) { f.Draft = true }, want: "draft"},
		{name: "size XL", mutate: func(f *selfSatisfyFacts) { f.Labels = append(f.Labels, "size/XL") }, want: "label:size/xl"},
		{name: "size XXL", mutate: func(f *selfSatisfyFacts) { f.Labels = append(f.Labels, "size/XXL") }, want: "label:size/xxl"},
		{name: "085 decision", mutate: func(f *selfSatisfyFacts) { f.Labels = append(f.Labels, "stage/085-needs-decision") }, want: "label:stage/085-needs-decision"},
		{name: "do not merge", mutate: func(f *selfSatisfyFacts) { f.Labels = append(f.Labels, "do-not-merge/hold") }, want: "label:do-not-merge/hold"},
		{name: "hold", mutate: func(f *selfSatisfyFacts) { f.Labels = append(f.Labels, "hold") }, want: "label:hold"},
		{name: "needs owner merge", mutate: func(f *selfSatisfyFacts) { f.Labels = append(f.Labels, "needs-owner-merge") }, want: "label:needs-owner-merge"},
		{name: "conflicting", mutate: func(f *selfSatisfyFacts) { f.MergeableState = "dirty" }, want: "not-mergeable"},
		{name: "mergeable false", mutate: func(f *selfSatisfyFacts) { f.Mergeable = boolPtr(false) }, want: "not-mergeable"},
		{name: "soaking", mutate: func(f *selfSatisfyFacts) { f.CreatedAt = now.Add(-time.Minute) }, want: "soaking"},
		{name: "already satisfied", mutate: func(f *selfSatisfyFacts) { f.Labels = append(f.Labels, "lgtm", "approved") }, want: "already-satisfied"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := base
			f.Labels = append([]string(nil), base.Labels...)
			f.AllowReviewPending = !tc.off
			if tc.mutate != nil {
				tc.mutate(&f)
			}
			if got := selfSatisfySkipReason(f); got != tc.want {
				t.Fatalf("selfSatisfySkipReason() = %q, want %q", got, tc.want)
			}
		})
	}
}

// End to end through the pass: with the knob off a green trusted PR at
// stage/050 is left alone; with it on it gets lgtm+approved once and the
// audit record names its stage, while every exclusion the pass applies at
// 080 (red CI, conflict, draft, size/XL, 085, sentinel, do-not-merge,
// ADOPTERS, no Tide) still holds at 050 (hivecommons/hive#24363).
func TestSelfSatisfyPassStage050OptIn(t *testing.T) {
	const review = "stage/050-review-pending"
	tests := []struct {
		name      string
		stage050  bool
		spec      selfSatisfyPRSpec
		wantCalls int
	}{
		{name: "knob off leaves 050 alone", spec: selfSatisfyPRSpec{Number: 7, Labels: []string{"role/trusted", review}, Mergeable: "blocked"}},
		{name: "knob on labels trusted 050", stage050: true, spec: selfSatisfyPRSpec{Number: 7, Labels: []string{"role/trusted", review}, Mergeable: "blocked"}, wantCalls: 1},
		{name: "knob on labels hive 050", stage050: true, spec: selfSatisfyPRSpec{Number: 7, Labels: []string{"author/hive", review}, Mergeable: "clean"}, wantCalls: 1},
		{name: "knob on, contributor", stage050: true, spec: selfSatisfyPRSpec{Number: 7, Labels: []string{"author/clanker", review}, Mergeable: "clean"}},
		{name: "knob on, red CI", stage050: true, spec: selfSatisfyPRSpec{Number: 7, Labels: []string{"author/hive", review}, Mergeable: "clean", CheckConc: "failure"}},
		{name: "knob on, pending CI", stage050: true, spec: selfSatisfyPRSpec{Number: 7, Labels: []string{"author/hive", review}, Mergeable: "clean", CheckStatus: "in_progress"}},
		{name: "knob on, conflicting", stage050: true, spec: selfSatisfyPRSpec{Number: 7, Labels: []string{"author/hive", review}, Mergeable: "dirty"}},
		{name: "knob on, draft", stage050: true, spec: selfSatisfyPRSpec{Number: 7, Labels: []string{"author/hive", review}, Mergeable: "clean", Draft: true}},
		{name: "knob on, size XL", stage050: true, spec: selfSatisfyPRSpec{Number: 7, Labels: []string{"author/hive", review, "size/XL"}, Mergeable: "clean"}},
		{name: "knob on, size XXL", stage050: true, spec: selfSatisfyPRSpec{Number: 7, Labels: []string{"author/hive", review, "size/XXL"}, Mergeable: "clean"}},
		{name: "knob on, 085 decision", stage050: true, spec: selfSatisfyPRSpec{Number: 7, Labels: []string{"author/hive", review, "stage/085-needs-decision"}, Mergeable: "clean"}},
		{name: "knob on, sentinel", stage050: true, spec: selfSatisfyPRSpec{Number: 7, Labels: []string{"author/hive", review, "sentinel-alert"}, Mergeable: "clean"}},
		{name: "knob on, do-not-merge", stage050: true, spec: selfSatisfyPRSpec{Number: 7, Labels: []string{"author/hive", review, "do-not-merge/hold"}, Mergeable: "clean"}},
		{name: "knob on, ADOPTERS", stage050: true, spec: selfSatisfyPRSpec{Number: 7, Labels: []string{"author/hive", review}, Mergeable: "clean", Files: []string{"ADOPTERS.md"}}},
		{name: "knob on, no tide", stage050: true, spec: selfSatisfyPRSpec{Number: 7, Labels: []string{"author/hive", review}, Mergeable: "clean", NoTide: true}},
		{name: "knob on, 060 still skipped", stage050: true, spec: selfSatisfyPRSpec{Number: 7, Labels: []string{"author/hive", "stage/060-reviewed"}, Mergeable: "clean"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			engine, transport, _, events := newSelfSatisfyEngine(t, []selfSatisfyPRSpec{tc.spec}, SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: 3, Stage050: tc.stage050})
			result, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{})
			if err != nil {
				t.Fatalf("pass error = %v", err)
			}
			transport.mu.Lock()
			defer transport.mu.Unlock()
			if len(transport.calls) != tc.wantCalls || result.Applied != tc.wantCalls {
				t.Fatalf("label writes = %+v applied = %d, want %d", transport.calls, result.Applied, tc.wantCalls)
			}
			if tc.wantCalls == 0 {
				return
			}
			call := transport.calls[0]
			if call.Number != 7 || len(call.Labels) != 2 || call.Labels[0] != "lgtm" || call.Labels[1] != "approved" {
				t.Fatalf("label call = %+v, want #7 [lgtm approved]", call)
			}
			if len(*events) != 1 || (*events)[0].Stage != review || (*events)[0].HeadSHA != "head7" {
				t.Fatalf("audit events = %+v, want one naming head7 at %s", *events, review)
			}
		})
	}
}

// While a train pull request is open on a base, a label from this pass would
// have Tide merge a pull request on that base and void the train
// (hivecommons/hive#27654). The pass labels nothing there: not a member, not
// a pull request waiting behind the train, not the train pull request itself.
// Once the train is gone it labels as before.
func TestSelfSatisfyPassWaitsForOpenTrainPullRequest(t *testing.T) {
	const (
		base        = "v5"
		member      = 7
		bystander   = 8
		trainNumber = 90
	)
	specs := []selfSatisfyPRSpec{
		{Number: member, Labels: []string{"author/hive", selfSatisfyTestStage}, Mergeable: "clean", BaseRef: base, BaseBranch: base},
		{Number: bystander, Labels: []string{"author/hive", selfSatisfyTestStage}, Mergeable: "clean", BaseRef: base, BaseBranch: base},
		{Number: trainNumber, Labels: []string{"author/hive", selfSatisfyTestStage}, Mergeable: "clean", BaseRef: base, BaseBranch: base},
	}
	engine, transport, _, _ := newSelfSatisfyEngine(t, specs, SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: len(specs)})
	key := trainPRSessionKey("acme", "widget", base)
	engine.trainPRSetSession(key, &trainPRSession{Number: trainNumber, Base: base, Members: []trainPRMemberRef{{PR: member, Head: "head7"}}})

	if got, want := engine.trainPRBaseHoldReason("acme", "widget", base), "train-pr:open#90"; got != want {
		t.Fatalf("hold reason = %q, want %q", got, want)
	}
	if got := engine.trainPRBaseHoldReason("acme", "widget", "other"); got != "" {
		t.Fatalf("hold reason on a base with no train = %q, want none", got)
	}
	result, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("pass error = %v", err)
	}
	if result.Applied != 0 || result.Skipped != len(specs) {
		t.Fatalf("applied = %d, skipped = %d while the train is open, want 0 and %d", result.Applied, result.Skipped, len(specs))
	}
	transport.mu.Lock()
	writes := len(transport.calls)
	transport.mu.Unlock()
	if writes != 0 {
		t.Fatalf("label writes while the train is open = %d, want none", writes)
	}

	engine.trainPRClearSession(key)
	result, err = engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("pass error after the train = %v", err)
	}
	if result.Applied != len(specs) {
		t.Fatalf("applied after the train = %d, want %d", result.Applied, len(specs))
	}
}

// A pull request in line for a merge train (it wears the hive's hold label,
// on a base the hive lands with trains) is not handed to Tide
// (hivecommons/hive#27720). One the hive did not put in line keeps the pass,
// on the same base, and so does a labelled one once trains are off.
func TestSelfSatisfyPassLeavesAPullRequestInLineForATrainAlone(t *testing.T) {
	const base = "v5"
	inLine := selfSatisfyPRSpec{Number: 7, Labels: []string{"author/hive", selfSatisfyTestStage, hgithub.TrainTideHoldLabel}, Mergeable: "clean", BaseRef: base, BaseBranch: base}
	other := selfSatisfyPRSpec{Number: 8, Labels: []string{"author/hive", selfSatisfyTestStage}, Mergeable: "clean", BaseRef: base, BaseBranch: base}
	engine, transport, _, _ := newSelfSatisfyEngine(t, []selfSatisfyPRSpec{inLine, other}, SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: 3})
	engine.trainPullRequestPolicy = func() TrainPullRequestPolicy {
		return TrainPullRequestPolicy{Enabled: true, Repos: map[string]bool{"acme/widget": true}}
	}
	result, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("pass error = %v", err)
	}
	transport.mu.Lock()
	calls := append([]selfSatisfyLabelCall(nil), transport.calls...)
	transport.mu.Unlock()
	if result.Applied != 1 || len(calls) != 1 || calls[0].Number != 8 {
		t.Fatalf("applied = %d, label writes = %+v, want only #8, which is not in line for a train", result.Applied, calls)
	}
	engine.trainPullRequestPolicy = nil
	result, err = engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("pass error with trains off = %v", err)
	}
	if result.Applied != 1 {
		t.Fatalf("applied with trains off = %d, want #7 labelled now", result.Applied)
	}
}

// An ADOPTERS change the pass leaves to a person is recorded as that merge
// kind for its head, only where Tide gates the merge (hivecommons/hive#27747).
func TestSelfSatisfyPassRecordsTheAdoptersMergeKind(t *testing.T) {
	for _, noTide := range []bool{false, true} {
		engine, _, _, _ := newSelfSatisfyEngine(t, []selfSatisfyPRSpec{{
			Number: 7, Labels: []string{"author/hive", selfSatisfyTestStage}, Mergeable: "clean",
			Files: []string{"ADOPTERS.md"}, NoTide: noTide,
		}}, SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: 3})
		store := stagelabels.NewStore("", nil)
		key := stagelabels.Key("acme/widget", 7)
		store.Observe(key, stagelabels.AwaitingMergeAdmission, "")
		engine.stageStore = store
		if _, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{}); err != nil {
			t.Fatalf("pass error = %v", err)
		}
		want := "adopters-file"
		if noTide {
			want = ""
		}
		rec, _ := store.Get(key)
		if got := rec.MergeKindFor("head7"); got != want {
			t.Fatalf("noTide=%v: merge kind = %q, want %q", noTide, got, want)
		}
	}
}
