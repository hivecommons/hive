package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
)

func TestMixedForgeIssueStages(t *testing.T) {
	t.Setenv(forgejoTestTokenEnv, forgejoTestToken)
	var mu sync.Mutex
	var requests []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		call := r.Method + " " + r.URL.Path
		requests = append(requests, call)
		switch call {
		case "GET /api/v1/repos/acme/widgets/issues/7":
			fmt.Fprint(w, `{"number":7,"state":"open","created_at":"2026-01-02T03:04:05Z","labels":[{"id":42,"name":"stage/020-claimed"},{"id":19,"name":"keep"}]}`)
		case "GET /api/v1/repos/acme/widgets/issues/7/labels":
			fmt.Fprint(w, `[{"id":42,"name":"stage/020-claimed"},{"id":19,"name":"keep"}]`)
		case "DELETE /api/v1/repos/acme/widgets/issues/7/labels/42":
			w.WriteHeader(http.StatusNoContent)
		case "POST /api/v1/repos/acme/widgets/issues/7/labels":
			fmt.Fprint(w, `[{"name":"stage/010-actionable"},{"name":"keep"}]`)
		default:
			t.Errorf("unexpected forge request: %s", call)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfg := mixedHiveConfig(srv.URL)
	cfg.Governor.WorkSource.RunStages = true
	result := &github.ActionableResult{Issues: github.IssueResultFromItems([]github.Issue{
		{Repo: "widgets", Number: 7},
		{Repo: "widgets", Number: 8, SourceType: "github_projects"},
		{Repo: "gh-repo", Number: 9},
	}), Hold: github.HoldResult{Items: []github.HoldItem{
		{Repo: "widgets", Type: "pr", Number: 10, Labels: []string{"hold", "stage/050-review-pending"}},
	}}}
	gh := fakeGitHubClient(t)
	gh.SetWritebackGate(writeback.New(cfg.WritebackPolicy(), cfg.WritebackGateDeps(), ""))
	logger := discardLogger()
	stageEngineReconciler(cfg, gh, logger)
	store := stagelabels.NewStore("", nil)
	r := gh.StageReconciler(store, stageEngineOptions(cfg, logger), logger)
	run := func() {
		t.Helper()
		if err := reconcileForgeIssueStages(t.Context(), cfg, result, r, store); err != nil {
			t.Fatal(err)
		}
	}
	enabled := false
	cfg.Governor.Labels.Stage.Enabled = &enabled
	run()
	enabled = true
	cfg.Governor.Labels.Stage.Engine.Mode = "shadow"
	run()
	cfg.Governor.Labels.Stage.Engine.Mode = "enforce"
	result.StaleRepos = []string{"widgets"}
	run()
	mu.Lock()
	if len(requests) != 0 {
		t.Errorf("disabled, shadow or stale pass made forge requests: %v", requests)
	}
	mu.Unlock()

	result.StaleRepos = nil
	// No opt-in: the item is re-read, but even its stale stage is not removed.
	run()
	mu.Lock()
	if !slices.Equal(requests, []string{"GET /api/v1/repos/acme/widgets/issues/7"}) {
		t.Errorf("write-back gate refusal made requests %v", requests)
	}
	requests = nil
	mu.Unlock()
	level := writeback.DefaultMinLevel
	cfg.ACMMLevel = &level
	cfg.Review.RequireLabels = []string{"keep"}
	run()
	mu.Lock()
	defer mu.Unlock()
	want := []string{
		"GET /api/v1/repos/acme/widgets/issues/7",
		"DELETE /api/v1/repos/acme/widgets/issues/7/labels/42",
		"POST /api/v1/repos/acme/widgets/issues/7/labels",
	}
	if !slices.Equal(requests, want) {
		t.Errorf("forge requests = %v, want %v", requests, want)
	}
	key := "forgejo:acme/widgets#7"
	if rec, ok := store.Get(key); !ok || rec.Stage != stagelabels.Actionable {
		t.Errorf("source-qualified stage record: %+v, found %t", rec, ok)
	}
}

type fakeForgeLabeler struct {
	labels []string
	addErr error
	added  []string
}

func (l *fakeForgeLabeler) Labels(context.Context, string, string, int) ([]string, error) {
	return append([]string(nil), l.labels...), nil
}

func (l *fakeForgeLabeler) AddLabels(_ context.Context, _, _ string, _ int, labels []string) error {
	if l.addErr != nil {
		return l.addErr
	}
	l.added = append(l.added, labels...)
	return nil
}

func (l *fakeForgeLabeler) RemoveLabel(context.Context, string, string, int, string) error {
	return nil
}

// The selector keeps GitHub refs on GitHub. A forge ref resolves its labeler
// only when Enforce reads, a resolver error fails the write, and a gate
// refusal comes back as a suppressed outcome.
func TestForgeStageSelectorLazyResolve(t *testing.T) {
	ctx := t.Context()
	ref := stageengine.Ref{Source: "forgejo", Owner: "acme", Repo: "widgets", Number: 7, Kind: stagelabels.IssueItem}
	want := stagelabels.Desired{Stage: stagelabels.PRInProgress}
	fake := &fakeForgeLabeler{labels: []string{"bug"}}
	resolved := 0
	var resolveErr error
	resolve := func(r stageengine.Ref) (stagelabels.Labeler, error) {
		resolved++
		if r.Key() != ref.Key() {
			t.Fatalf("resolved %s", r.Key())
		}
		return fake, resolveErr
	}
	sel := github.StageLabelerSelector(func(r stageengine.Ref) stagelabels.Labeler {
		if r.IsDefaultSource() {
			return nil
		}
		return &forgeStageIO{ref: r, resolve: resolve}
	})
	if l := forgeStageSelector(nil, nil)(stageengine.Ref{Owner: "acme", Repo: "gh", Number: 1}); l != nil {
		t.Fatalf("GitHub ref selected %T", l)
	}
	w := github.NewForgeStageWriter(sel)

	if _, err := w.Apply(ctx, ref, []string{"stage/030-pr-in-progress"}, want); err != nil || resolved != 0 {
		t.Fatalf("settled hint should not resolve the labeler: err=%v resolved=%d", err, resolved)
	}
	out, err := w.Apply(ctx, ref, nil, want)
	if err != nil || resolved != 1 || strings.Join(fake.added, ",") != "stage/030-pr-in-progress" || !out.Reread || out.Suppressed {
		t.Fatalf("forge apply: out=%+v err=%v added=%v resolved=%d", out, err, fake.added, resolved)
	}

	fake.labels, fake.added, fake.addErr = []string{"bug"}, nil, writeback.ErrSuppressed
	out, err = w.Apply(ctx, ref, nil, want)
	if err != nil || !out.Suppressed || len(out.Added) != 0 {
		t.Fatalf("suppressed forge write: out=%+v err=%v", out, err)
	}

	resolveErr = errors.New("no credentials")
	if _, err := w.Apply(ctx, ref, nil, want); !errors.Is(err, resolveErr) {
		t.Fatalf("resolver error: %v", err)
	}
}

func TestForgePRStageLabel(t *testing.T) {
	for _, tc := range []struct {
		name     string
		eligible bool
		verdict  string
		ci       string
		want     string
	}{
		{"review pending", false, "", "pending", "stage/050-review-pending"},
		{"reviewed", false, forgePRVerdictApproved, "pending", "stage/060-reviewed"},
		{"awaiting admission", false, forgePRVerdictAdmitted, "success", "stage/080-awaiting-merge-admission"},
		{"merge queue", true, forgePRVerdictAdmitted, "success", "stage/100-merge-queue"},
		{"fixing", false, "", "failure", "stage/070-fixing"},
		{"red CI outranks a plain approval", false, forgePRVerdictApproved, "failure", "stage/070-fixing"},
		{"admission still needs green CI", false, forgePRVerdictAdmitted, "pending", "stage/060-reviewed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := forgePRStage(tc.eligible, tc.verdict, tc.ci, stagelabels.Fixing).Label()
			if got != tc.want {
				t.Errorf("stage label = %q, want %q", got, tc.want)
			}
		})
	}
}

// isolateForgePRStageFacts points the eligible list and the verdict
// artifact at an empty temp dir so a live hive on the same machine cannot
// change a projected stage.
func isolateForgePRStageFacts(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	origMerge, origVerdicts := mergeEligiblePath, review.ReviewVerdictsPath
	origLegacy := review.LegacyReviewVerdictsPath
	mergeEligiblePath = filepath.Join(dir, "merge-eligible.json")
	review.ReviewVerdictsPath = filepath.Join(dir, "review-verdicts.json")
	review.LegacyReviewVerdictsPath = review.ReviewVerdictsPath
	t.Cleanup(func() {
		mergeEligiblePath, review.ReviewVerdictsPath, review.LegacyReviewVerdictsPath = origMerge, origVerdicts, origLegacy
	})
}

// TestForgePRAdvancement pins the pass's direction rule: a PR advances as
// facts settle and walks back when a fact it rested on changes for good (a
// new head, red CI), but a snapshot gap (unreadable verdicts, no CI status,
// the eligible list not republished) never reads as a regression.
func TestForgePRAdvancement(t *testing.T) {
	isolateForgePRStageFacts(t)
	now := time.Now()
	approved := review.Artifact{Items: []review.Aggregate{
		{Repo: "acme/widgets", Number: 12, HeadSHA: "abc123", Verdict: review.VerdictApprove, MergeEligible: true, RecordedAt: now},
	}}
	pr := func(sha, ci string, labels ...string) github.PullRequest {
		return github.PullRequest{Repo: "acme/widgets", Number: 12, HeadSHA: sha, CIStatus: ci, Labels: labels}
	}
	cases := []struct {
		name   string
		art    review.Artifact
		known  bool
		pr     github.PullRequest
		want   stagelabels.Stage
		wantOK bool
	}{
		{"unstaged advances", review.Artifact{}, true, pr("abc123", "pending"), stagelabels.ReviewPending, true},
		{"already there", review.Artifact{}, true, pr("abc123", "pending", "stage/050-review-pending"), stagelabels.ReviewPending, false},
		{"admitted and green advances", approved, true, pr("abc123", "success", "stage/060-reviewed"), stagelabels.AwaitingMergeAdmission, true},
		{"new head walks 080 back to 050", approved, true, pr("moved999", "pending", "stage/080-awaiting-merge-admission"), stagelabels.ReviewPending, true},
		{"CI re-run on the same head does not walk 080 back", approved, true, pr("abc123", "pending", "stage/080-awaiting-merge-admission"), stagelabels.Reviewed, false},
		{"red CI walks 080 back", approved, true, pr("abc123", "failure", "stage/080-awaiting-merge-admission"), stagelabels.FixingStageFor(false, authorkind.Human), true},
		{"unreadable verdicts never walk back", review.Artifact{}, false, pr("abc123", "success", "stage/080-awaiting-merge-admission"), stagelabels.ReviewPending, false},
		{"no CI status never walks back", approved, true, pr("moved999", "", "stage/080-awaiting-merge-admission"), stagelabels.ReviewPending, false},
		{"unpublished eligible list leaves 100", approved, true, pr("abc123", "success", "stage/100-merge-queue"), stagelabels.AwaitingMergeAdmission, false},
	}
	for _, c := range cases {
		got, ok := forgePRAdvancement(c.art, c.known, c.pr)
		if got != c.want || ok != c.wantOK {
			t.Errorf("%s: got (%v, %v), want (%v, %v)", c.name, got, ok, c.want, c.wantOK)
		}
	}
}

// TestForgePRStageKeepsRoleAndStalled pins that a stage write carries the
// tier and health labels over instead of planning their removal.
func TestForgePRStageKeepsRoleAndStalled(t *testing.T) {
	labels := []string{"stage/060-reviewed", "role/trusted", stagelabels.StalledLabel, "size/L"}
	_, remove := stagelabels.Plan(labels, stagelabels.Desired{Stage: stagelabels.AwaitingMergeAdmission, Role: stagelabels.RoleOf(labels), Stalled: slices.Contains(labels, stagelabels.StalledLabel)})
	for _, r := range remove {
		if r == "role/trusted" || r == stagelabels.StalledLabel {
			t.Errorf("stage write would remove %q", r)
		}
	}
}

// TestSyncForgePRStagesAgainstFakeForgejo drives the whole pass against a
// real Forgejo adapter over a fake server, the shape of test that would
// have caught the first cut routing PR refs through the issue labeler
// (whose fresh read rejects pull requests). The read must hit the pull
// request endpoint, the write the label endpoint, and a PR already at its
// projected stage must not be written again.
func TestSyncForgePRStagesAgainstFakeForgejo(t *testing.T) {
	isolateForgePRStageFacts(t)
	t.Setenv(forgejoTestTokenEnv, forgejoTestToken)
	var mu sync.Mutex
	var requests []string
	prLabels := `[{"id":50,"name":"size/L"}]`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		call := r.Method + " " + r.URL.Path
		requests = append(requests, call)
		switch call {
		case "GET /api/v1/repos/acme/widgets/pulls/12":
			fmt.Fprintf(w, `{"number":12,"state":"open","created_at":"2026-01-02T03:04:05Z","labels":%s,"user":{"login":"octocat"},"head":{"ref":"b","sha":"abc123"},"base":{"ref":"main"}}`, prLabels)
		case "POST /api/v1/repos/acme/widgets/issues/12/labels":
			fmt.Fprint(w, `[{"name":"stage/050-review-pending"},{"name":"size/L"}]`)
		default:
			t.Errorf("unexpected forge request: %s", call)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := forgejoOnlyConfig(srv.URL)
	enabled := true
	cfg.Governor.Labels.Stage.Enabled = &enabled
	// The write-back gate's opt-in: the PR carries the required label.
	level := writeback.DefaultMinLevel
	cfg.ACMMLevel = &level
	cfg.Review.RequireLabels = []string{"size/L"}
	gate := writeback.New(cfg.WritebackPolicy(), cfg.WritebackGateDeps(), "")
	// No verdicts and no eligible list: an unstaged PR lands at 050.
	result := &github.ActionableResult{PRs: github.PRResult{Items: []github.PullRequest{
		{Repo: "widgets", Number: 12, HeadSHA: "abc123", CIStatus: "pending", Labels: []string{"size/L"}},
	}}}
	syncForgePRStages(t.Context(), cfg, result, gate, discardLogger())
	mu.Lock()
	want := []string{
		"GET /api/v1/repos/acme/widgets/pulls/12",
		"POST /api/v1/repos/acme/widgets/issues/12/labels",
	}
	if !slices.Equal(requests, want) {
		mu.Unlock()
		t.Fatalf("forge requests = %v, want %v", requests, want)
	}
	requests = nil
	mu.Unlock()

	// The fresh read now reports the stage label: no further write.
	prLabels = `[{"id":50,"name":"size/L"},{"id":51,"name":"stage/050-review-pending"}]`
	syncForgePRStages(t.Context(), cfg, result, gate, discardLogger())
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(requests, []string{"GET /api/v1/repos/acme/widgets/pulls/12"}) {
		t.Fatalf("settled PR made requests %v, want only the read", requests)
	}
}

// TestSyncForgePRStagesSkipsMergedChangeRequest pins the shape of
// hivecommons/hive#28032: the automerge sweep runs on its own ticker, so a
// change request can merge between the enumeration snapshot this pass
// walks and the fresh read its label write re-reads. A change request the
// read reports as closed has no rung on the open ladder — the pass must
// treat it as no work to do (read only, no label write, no warning), not
// as a failed label write it warns about on every cycle the snapshot still
// carries it.
func TestSyncForgePRStagesSkipsMergedChangeRequest(t *testing.T) {
	isolateForgePRStageFacts(t)
	t.Setenv(forgejoTestTokenEnv, forgejoTestToken)
	var mu sync.Mutex
	var requests []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		call := r.Method + " " + r.URL.Path
		requests = append(requests, call)
		switch call {
		case "GET /api/v1/repos/acme/widgets/pulls/12":
			fmt.Fprint(w, `{"number":12,"state":"closed","merged":true,"created_at":"2026-01-02T03:04:05Z","labels":[{"id":50,"name":"size/L"}],"user":{"login":"octocat"},"head":{"ref":"b","sha":"abc123"},"base":{"ref":"main"}}`)
		default:
			t.Errorf("unexpected forge request: %s", call)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := forgejoOnlyConfig(srv.URL)
	enabled := true
	cfg.Governor.Labels.Stage.Enabled = &enabled
	level := writeback.DefaultMinLevel
	cfg.ACMMLevel = &level
	cfg.Review.RequireLabels = []string{"size/L"}
	gate := writeback.New(cfg.WritebackPolicy(), cfg.WritebackGateDeps(), "")
	// The enumeration saw #12 open and unstaged; the fresh read reports it
	// merged, the race the report's diagnostics show.
	result := &github.ActionableResult{PRs: github.PRResult{Items: []github.PullRequest{
		{Repo: "widgets", Number: 12, HeadSHA: "abc123", CIStatus: "pending", Labels: []string{"size/L"}},
	}}}
	var logs capturingHandler
	syncForgePRStages(t.Context(), cfg, result, gate, slog.New(&logs))
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(requests, []string{"GET /api/v1/repos/acme/widgets/pulls/12"}) {
		t.Fatalf("forge requests = %v, want only the fresh read of the merged change request", requests)
	}
	if logs.sawMessage("forge PR stages: label not applied") {
		t.Errorf("merged change request warned about: %v", logs.messages)
	}
}

// TestSyncForgePRStagesReadsRealVerdicts pins the verdict source: the
// reviewer's recorded aggregate decides the rung, keyed by repo, number and
// head, so an approve for another repo's PR #12 does not stage this one.
func TestSyncForgePRStagesReadsRealVerdicts(t *testing.T) {
	now := time.Now()
	artifact := review.Artifact{Items: []review.Aggregate{
		{Repo: "acme/widgets", Number: 12, HeadSHA: "abc123", Verdict: review.VerdictApprove, MergeEligible: false, RecordedAt: now},
		{Repo: "acme/other", Number: 12, HeadSHA: "abc123", Verdict: review.VerdictApprove, MergeEligible: true, RecordedAt: now},
		{Repo: "acme/widgets", Number: 13, HeadSHA: "def456", Verdict: review.VerdictChangesRequested, RecordedAt: now},
	}}
	if got := forgePRReviewVerdict(artifact, "widgets", 12, "abc123"); got != forgePRVerdictApproved {
		t.Errorf("verdict for widgets#12 = %q, want %q", got, forgePRVerdictApproved)
	}
	if got := forgePRReviewVerdict(artifact, "other-org/widgets", 12, "abc123"); got != "" {
		t.Errorf("verdict for another org's widgets#12 = %q, want none", got)
	}
	if got := forgePRReviewVerdict(artifact, "widgets", 12, "moved999"); got != "" {
		t.Errorf("verdict for a moved head = %q, want none", got)
	}
	if got := forgePRReviewVerdict(artifact, "widgets", 13, "def456"); got != "" {
		t.Errorf("changes-requested verdict = %q, want none", got)
	}
	// The latest recorded verdict for the same (repo, number, head) wins.
	artifact.Items = append(artifact.Items, review.Aggregate{Repo: "acme/widgets", Number: 12, HeadSHA: "abc123", Verdict: review.VerdictApprove, MergeEligible: true, RecordedAt: now.Add(time.Minute)})
	if got := forgePRReviewVerdict(artifact, "widgets", 12, "abc123"); got != forgePRVerdictAdmitted {
		t.Errorf("latest verdict = %q, want %q", got, forgePRVerdictAdmitted)
	}
}

// TestSyncForgePRStagesSkipsWhatItMustNotTouch pins the pass's guards: a
// dry-run hive (engine.mode: shadow), a Gitea-kind repo (no change-request
// labeler), and a parked (held) PR all make no forge request at all.
func TestSyncForgePRStagesSkipsWhatItMustNotTouch(t *testing.T) {
	isolateForgePRStageFacts(t)
	t.Setenv(forgejoTestTokenEnv, forgejoTestToken)
	var mu sync.Mutex
	var requests []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.Method+" "+r.URL.Path)
		mu.Unlock()
		http.NotFound(w, r)
	}))
	defer srv.Close()

	newCfg := func() (*config.Config, *writeback.Gate) {
		cfg := forgejoOnlyConfig(srv.URL)
		enabled := true
		cfg.Governor.Labels.Stage.Enabled = &enabled
		level := writeback.DefaultMinLevel
		cfg.ACMMLevel = &level
		return cfg, writeback.New(cfg.WritebackPolicy(), cfg.WritebackGateDeps(), "")
	}
	pr := github.PullRequest{Repo: "widgets", Number: 12, HeadSHA: "abc123", CIStatus: "pending"}
	items := &github.ActionableResult{PRs: github.PRResult{Items: []github.PullRequest{pr}}}
	held := &github.ActionableResult{PRs: github.PRResult{Held: []github.PullRequest{pr}}}

	cfg, gate := newCfg()
	cfg.Governor.Labels.Stage.Engine.Mode = string(stageengine.ModeShadow)
	syncForgePRStages(t.Context(), cfg, items, gate, discardLogger())

	cfg, gate = newCfg()
	cfg.Project.Forge = config.ForgeGitea
	syncForgePRStages(t.Context(), cfg, items, gate, discardLogger())

	cfg, gate = newCfg()
	syncForgePRStages(t.Context(), cfg, held, gate, discardLogger())

	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 0 {
		t.Fatalf("guarded passes made forge requests: %v", requests)
	}
}

func TestForgePRReviewVerdictBlankHeadNeverMatches(t *testing.T) {
	a := review.Artifact{Items: []review.Aggregate{{Repo: "acme/widgets", Number: 12, Verdict: review.VerdictApprove, MergeEligible: true, RecordedAt: time.Now()}}}
	if got := forgePRReviewVerdict(a, "widgets", 12, ""); got != "" {
		t.Errorf("blank head inherited verdict %q", got)
	}
}
