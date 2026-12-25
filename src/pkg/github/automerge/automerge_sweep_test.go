package automerge

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/effects"
	hgithub "github.com/hivecommons/hive/pkg/github"
)

const testHiveAppBotLogin = "kubestellar-hive[bot]"

type sweepPR struct {
	nodeID            string
	number            int
	author            string
	queuedBy          string
	reviewAuthor      string
	reviewState       string
	headSHA           string
	baseRef           string
	baseSHA           string
	protectionUnknown bool
	reviewCommitID    *string
	label             bool
	extraLabels       []string
	draft             bool
	mergeableState    string
	statusState       string
	checkStatus       string
	checkConclusion   string
	headRepo          string
}

func issueLabels(primary string, extra []string) []map[string]string {
	labels := make([]map[string]string, 0, 1+len(extra))
	if primary != "" {
		labels = append(labels, map[string]string{"name": primary})
	}
	for _, label := range extra {
		labels = append(labels, map[string]string{"name": label})
	}
	return labels
}

func TestReleaseHoldActiveReadsTipStatus(t *testing.T) {
	now := time.Date(2026, 10, 6, 15, 45, 0, 0, time.UTC)
	for _, tc := range []struct {
		name      string
		state     string
		updatedAt time.Time
		wantHeld  bool
	}{
		{name: "pending fresh hold blocks", state: "pending", updatedAt: now.Add(-time.Minute), wantHeld: true},
		{name: "success clears hold", state: "success", updatedAt: now.Add(-time.Minute)},
		{name: "stale pending hold is ignored", state: "pending", updatedAt: now.Add(-releaseInProgressMaxAge - time.Minute)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newAutoMergeSweepAPI(t, hgithub.AutoMergeQueuedLabel, nil, &[]int{}, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/branches/v5":
					json.NewEncoder(w).Encode(map[string]any{"name": "v5", "commit": map[string]string{"sha": "tipsha"}})
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/tipsha/status":
					json.NewEncoder(w).Encode(map[string]any{
						"state":       tc.state,
						"total_count": 1,
						"statuses": []map[string]string{{
							"context":    releaseInProgressStatusContext,
							"state":      tc.state,
							"updated_at": tc.updatedAt.Format(time.RFC3339),
						}},
					})
				default:
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL.String())
				}
			})
			defer api.Close()
			c := newAutoMergeSweepClient(api.URL)
			c.now = func() time.Time { return now }
			held, reason, err := c.releaseHoldActive(context.Background(), "acme", "widget", "v5")
			if err != nil {
				t.Fatalf("releaseHoldActive returned error: %v", err)
			}
			if held != tc.wantHeld {
				t.Fatalf("held = %v, want %v", held, tc.wantHeld)
			}
			if held && reason != releaseInProgressStatusContext {
				t.Fatalf("reason = %q, want %q", reason, releaseInProgressStatusContext)
			}
		})
	}
}

func TestSweepQueuedAutoMergesMergesLabelledGreenPRAudits(t *testing.T) {
	var audits []AutoMergeSweepEvent
	var merged []int
	api := newAutoMergeSweepAPI(t, hgithub.AutoMergeQueuedLabel, []sweepPR{{
		number:          7,
		author:          "alice",
		queuedBy:        "bob",
		label:           true,
		mergeableState:  "clean",
		statusState:     "success",
		checkStatus:     "completed",
		checkConclusion: "success",
	}}, &merged)
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	result, err := c.SweepQueuedAutoMerges(context.Background(), AutoMergeSweepOptions{
		Audit: func(event AutoMergeSweepEvent) { audits = append(audits, event) },
	})
	if err != nil {
		t.Fatalf("SweepQueuedAutoMerges returned error: %v", err)
	}

	if len(result.Merged) != 1 || len(merged) != 1 || merged[0] != 7 {
		t.Fatalf("merged result=%v merge calls=%v, want PR 7 merged", result.Merged, merged)
	}
	if len(audits) != 1 || audits[0].Repo != "widget" || audits[0].Number != 7 || audits[0].QueuedBy != "bob" {
		t.Fatalf("audit events = %#v, want PR 7 queued by bob", audits)
	}
	if audits[0].HeadSHA != "sha7" {
		t.Fatalf("audit head SHA = %q, want sha7", audits[0].HeadSHA)
	}
}

func TestSweepQueuedAutoMergesInaccessibleRepo(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		wantErr    bool
		wantMerged bool
	}{
		{name: "not found", status: http.StatusNotFound, wantMerged: true},
		{name: "server error", status: http.StatusInternalServerError, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var merged []int
			var apiURL string
			api := newAutoMergeSweepAPI(t, hgithub.AutoMergeQueuedLabel, []sweepPR{{
				number: 7, author: "alice", queuedBy: "bob", label: true,
				mergeableState: "clean", statusState: "success",
				checkStatus: "completed", checkConclusion: "success",
			}}, &merged, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/repos/acme/missing/issues" {
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL.String())
				}
				if r.URL.Query().Get("page") == "" {
					w.Header().Set("Link", `<`+apiURL+`/repos/acme/missing/issues?page=2>; rel="next"`)
					_, _ = w.Write([]byte(`[{"number":42,"pull_request":{"url":"pr-url"}}]`))
					return
				}
				http.Error(w, "repository unavailable", tc.status)
			})
			defer api.Close()
			apiURL = api.URL
			var logs bytes.Buffer
			client := hgithub.NewClient("token", "acme", []string{"missing", "widget"}, nil, api.URL)
			client.SetAppBotLogin(testHiveAppBotLogin)
			c := New(client, Options{
				Logger:          slog.New(slog.NewTextHandler(&logs, nil)),
				BasePreparation: NewBasePreparationStore(""),
				HeadFirstSeen:   NewHeadFirstSeenTracker(),
				MergerAuthorizer: func(login string) bool {
					return testTrustedMergers[strings.ToLower(strings.TrimSpace(login))]
				},
			})
			result, err := c.SweepQueuedAutoMerges(context.Background(), AutoMergeSweepOptions{})
			if (err != nil) != tc.wantErr {
				t.Fatalf("sweep error = %v, want error %v", err, tc.wantErr)
			}
			if tc.wantMerged {
				if len(result.Merged) != 1 || len(merged) != 1 || merged[0] != 7 {
					t.Fatalf("merged result=%v calls=%v, want PR 7", result.Merged, merged)
				}
				if !strings.Contains(logs.String(), "missing") || !strings.Contains(logs.String(), "404") {
					t.Fatalf("missing repository and 404 must be logged: %s", logs.String())
				}
			} else if len(merged) != 0 {
				t.Fatalf("merged %v after server error", merged)
			}
		})
	}
}

func TestSweepTrustedAuthorAutoMergesEligibility(t *testing.T) {
	for _, tc := range []struct {
		name              string
		pr                sweepPR
		roleAllowed       bool
		permission        string
		roleName          string
		permissionStatus  int
		requirePermission bool
		wantMerged        bool
		wantSkipped       int
	}{
		{
			name:        "happy path",
			pr:          sweepPR{number: 7, author: "alice", mergeableState: "clean", statusState: "success", checkStatus: "completed", checkConclusion: "success"},
			roleAllowed: true, permission: "write", roleName: "maintain", requirePermission: true, wantMerged: true,
		},
		{
			name:       "role missing",
			pr:         sweepPR{number: 7, author: "alice", mergeableState: "clean", statusState: "success", checkStatus: "completed", checkConclusion: "success"},
			permission: "write", requirePermission: true, wantSkipped: 1,
		},
		{
			name:        "github permission missing",
			pr:          sweepPR{number: 7, author: "alice", mergeableState: "clean", statusState: "success", checkStatus: "completed", checkConclusion: "success"},
			roleAllowed: true, permission: "read", requirePermission: true, wantSkipped: 1,
		},
		{
			name:        "permission api error fails closed",
			pr:          sweepPR{number: 7, author: "alice", mergeableState: "clean", statusState: "success", checkStatus: "completed", checkConclusion: "success"},
			roleAllowed: true, permissionStatus: http.StatusInternalServerError, requirePermission: true, wantSkipped: 1,
		},
		{
			name:        "fork non-member",
			pr:          sweepPR{number: 7, author: "alice", mergeableState: "clean", statusState: "success", checkStatus: "completed", checkConclusion: "success", headRepo: "alice/widget"},
			roleAllowed: true, permission: "read", requirePermission: false, wantSkipped: 1,
		},
		{
			name:        "label excluded",
			pr:          sweepPR{number: 7, author: "alice", extraLabels: []string{"needs-human"}, mergeableState: "clean", statusState: "success", checkStatus: "completed", checkConclusion: "success"},
			roleAllowed: true, permission: "write", requirePermission: true, wantSkipped: 1,
		},
		{
			name:        "changes requested",
			pr:          sweepPR{number: 7, author: "alice", reviewAuthor: "reviewer", reviewState: "CHANGES_REQUESTED", mergeableState: "clean", statusState: "success", checkStatus: "completed", checkConclusion: "success"},
			roleAllowed: true, permission: "write", requirePermission: true, wantSkipped: 1,
		},
		{
			name:        "ci red without successful check evidence",
			pr:          sweepPR{number: 7, author: "alice", mergeableState: "clean", statusState: "failure", checkStatus: "completed", checkConclusion: "failure"},
			roleAllowed: true, permission: "write", requirePermission: true, wantSkipped: 1,
		},
		{
			name:        "draft",
			pr:          sweepPR{number: 7, author: "alice", draft: true, mergeableState: "clean", statusState: "success", checkStatus: "completed", checkConclusion: "success"},
			roleAllowed: true, permission: "write", requirePermission: true, wantSkipped: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var merged []int
			commented := false
			api := newAutoMergeSweepAPI(t, hgithub.AutoMergeQueuedLabel, []sweepPR{tc.pr}, &merged, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/collaborators/alice/permission":
					if tc.permissionStatus != 0 {
						http.Error(w, "permission error", tc.permissionStatus)
						return
					}
					json.NewEncoder(w).Encode(map[string]string{"permission": tc.permission, "role_name": tc.roleName})
				case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widget/issues/7/comments":
					commented = true
					json.NewEncoder(w).Encode(map[string]any{"id": 1})
				default:
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL.String())
				}
			})
			defer api.Close()
			client := hgithub.NewClient("token", "acme", []string{"widget"}, nil, api.URL)
			client.SetAppBotLogin(testHiveAppBotLogin)
			requirePerm := tc.requirePermission
			engine := New(client, Options{
				TrustedAuthorPolicy: func() TrustedAuthorPolicy {
					return TrustedAuthorPolicy{
						Enabled:                 true,
						RequireRole:             "merger",
						RequireGitHubPermission: requirePerm,
						ExcludeLabels:           map[string]bool{"hold": true, "do-not-merge": true, "needs-human": true},
					}
				},
				TrustedAuthorizer: func(login, requireRole string) TrustedAuthorDecision {
					if !tc.roleAllowed {
						return TrustedAuthorDecision{}
					}
					return TrustedAuthorDecision{Allowed: true, Role: "merger"}
				},
			})
			result, err := engine.SweepTrustedAuthorAutoMerges(context.Background(), AutoMergeSweepOptions{})
			if err != nil {
				t.Fatalf("SweepTrustedAuthorAutoMerges returned error: %v", err)
			}
			if gotMerged := len(merged) == 1; gotMerged != tc.wantMerged {
				t.Fatalf("merged=%v result=%+v calls=%v, want merged=%v", gotMerged, result, merged, tc.wantMerged)
			}
			if result.Skipped != tc.wantSkipped {
				t.Fatalf("skipped=%d, want %d (result=%+v)", result.Skipped, tc.wantSkipped, result)
			}
			if commented != tc.wantMerged {
				t.Fatalf("commented=%v, want %v", commented, tc.wantMerged)
			}
		})
	}
}

func TestTrustedAuthorPolicyHelpers(t *testing.T) {
	policy := TrustedAuthorPolicy{
		Enabled:       true,
		Repos:         map[string]bool{"widget": true},
		ExcludeLabels: map[string]bool{"needs-human": true},
	}
	if !policy.repoAllowed("widget") || policy.repoAllowed("other") {
		t.Fatalf("repoAllowed did not honor allow-list")
	}
	if got := policy.excludedLabel([]string{"bug", "Needs-Human"}); got != "needs-human" {
		t.Fatalf("excludedLabel = %q, want needs-human", got)
	}
	client := hgithub.NewClient("token", "acme", []string{"widget"}, nil, "")
	engine := New(client, Options{
		TrustedAuthorPolicy: func() TrustedAuthorPolicy { return TrustedAuthorPolicy{Enabled: true} },
		TrustedAuthorizer: func(login, requireRole string) TrustedAuthorDecision {
			return TrustedAuthorDecision{Allowed: strings.EqualFold(login, "alice"), Role: requireRole}
		},
	})
	defaults := engine.currentTrustedAuthorPolicy()
	if !defaults.Enabled || defaults.RequireRole != "merger" || !defaults.ExcludeLabels["hold"] {
		t.Fatalf("currentTrustedAuthorPolicy defaults = %+v", defaults)
	}
	if decision := engine.trustedAuthorDecision("alice", "owner"); !decision.Allowed || decision.Role != "owner" {
		t.Fatalf("trustedAuthorDecision = %+v, want allowed owner", decision)
	}
	if decision := engine.trustedAuthorDecision("", "owner"); decision.Allowed {
		t.Fatalf("empty trusted author should fail closed: %+v", decision)
	}
}

func TestPrefilterTrustedAuthorPR(t *testing.T) {
	client := hgithub.NewClient("token", "acme", []string{"widget"}, nil, "")
	engine := New(client, Options{
		TrustedAuthorizer: func(login, requireRole string) TrustedAuthorDecision {
			if login == "alice" {
				return TrustedAuthorDecision{Allowed: true, Role: "merger"}
			}
			return TrustedAuthorDecision{}
		},
	})
	policy := TrustedAuthorPolicy{RequireRole: "merger", ExcludeLabels: map[string]bool{"needs-human": true}}
	pr := func(mutators ...func(*gh.PullRequest)) *gh.PullRequest {
		out := &gh.PullRequest{
			State:  gh.Ptr("open"),
			User:   &gh.User{Login: gh.Ptr("alice")},
			Head:   &gh.PullRequestBranch{SHA: gh.Ptr("sha")},
			Labels: []*gh.Label{},
		}
		for _, mutate := range mutators {
			mutate(out)
		}
		return out
	}
	for _, tc := range []struct {
		name string
		pr   *gh.PullRequest
		want string
	}{
		{name: "nil", want: "missing-head-sha"},
		{name: "closed", pr: pr(func(p *gh.PullRequest) { p.State = gh.Ptr("closed") }), want: "closed"},
		{name: "draft", pr: pr(func(p *gh.PullRequest) { p.Draft = gh.Ptr(true) }), want: "draft"},
		{name: "excluded", pr: pr(func(p *gh.PullRequest) { p.Labels = []*gh.Label{{Name: gh.Ptr("needs-human")}} }), want: "label:needs-human"},
		{name: "missing head", pr: pr(func(p *gh.PullRequest) { p.Head = nil }), want: "missing-head-sha"},
		{name: "role", pr: pr(func(p *gh.PullRequest) { p.User = &gh.User{Login: gh.Ptr("bob")} }), want: "untrusted-author-role"},
		{name: "ok", pr: pr(), want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := engine.prefilterTrustedAuthorPR("acme", "widget", tc.pr, policy); got != tc.want {
				t.Fatalf("prefilterTrustedAuthorPR = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTrustedAuthorGitHubSignals(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if servePRCommitsSigned(w, r) {
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/collaborators/alice/permission":
			json.NewEncoder(w).Encode(map[string]string{"permission": "write", "role_name": "maintain"})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/collaborators/bob/permission":
			json.NewEncoder(w).Encode(map[string]string{"permission": "read", "role_name": "read"})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/7/reviews":
			json.NewEncoder(w).Encode([]map[string]any{
				{"state": "CHANGES_REQUESTED", "user": map[string]string{"login": "reviewer"}},
				{"state": "APPROVED", "user": map[string]string{"login": "reviewer"}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/8/reviews":
			json.NewEncoder(w).Encode([]map[string]any{
				{"state": "CHANGES_REQUESTED", "user": map[string]string{"login": "reviewer"}},
			})
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.String())
		}
	}))
	defer api.Close()
	client := hgithub.NewClient("token", "acme", []string{"widget"}, nil, api.URL)
	engine := New(client, Options{})
	permission, err := engine.authorRepoPermission(context.Background(), "acme", "widget", "alice")
	if err != nil || !permission.Allowed || permission.Level != "maintain" {
		t.Fatalf("alice permission = %+v err=%v, want allowed maintain", permission, err)
	}
	permission, err = engine.authorRepoPermission(context.Background(), "acme", "widget", "bob")
	if err != nil || permission.Allowed {
		t.Fatalf("bob permission = %+v err=%v, want denied", permission, err)
	}
	if standing, err := engine.hasOutstandingChangesRequested(context.Background(), "acme", "widget", 7, "sha7"); err != nil || standing.reason("changes-requested") != "" {
		t.Fatalf("PR 7 standing=%+v err=%v, want cleared by later approval", standing, err)
	}
	if standing, err := engine.hasOutstandingChangesRequested(context.Background(), "acme", "widget", 8, "sha7"); err != nil || standing.reason("changes-requested") != "changes-requested" {
		t.Fatalf("PR 8 standing=%+v err=%v, want outstanding changes requested", standing, err)
	}
	if !engine.isForkPR(&gh.PullRequest{
		Head: &gh.PullRequestBranch{Repo: &gh.Repository{FullName: gh.Ptr("alice/widget")}},
		Base: &gh.PullRequestBranch{Repo: &gh.Repository{FullName: gh.Ptr("acme/widget")}},
	}) {
		t.Fatal("isForkPR should detect cross-repo head")
	}
}

func TestSweepQueuedAutoMergesRoutesMergeThroughMutationBoundary(t *testing.T) {
	var merged []int
	api := newAutoMergeSweepAPI(t, hgithub.AutoMergeQueuedLabel, []sweepPR{{
		number:          7,
		author:          "alice",
		queuedBy:        "bob",
		label:           true,
		mergeableState:  "clean",
		statusState:     "success",
		checkStatus:     "completed",
		checkConclusion: "success",
	}}, &merged)
	defer api.Close()

	client := hgithub.NewClient("token", "acme", []string{"widget"}, nil, api.URL)
	client.SetAppBotLogin(testHiveAppBotLogin)
	rec := &recordingBoundary{}
	engine := New(client, Options{
		MergerAuthorizer: func(login string) bool { return login == "bob" },
		MutationBoundary: rec,
	})
	if _, err := engine.SweepQueuedAutoMerges(context.Background(), AutoMergeSweepOptions{}); err != nil {
		t.Fatalf("SweepQueuedAutoMerges returned error: %v", err)
	}
	if len(rec.claims) != 1 || rec.claims[0].Kind != effects.KindPullRequestMerge || rec.claims[0].Repo != "acme/widget" || rec.claims[0].Target != "7" {
		t.Fatalf("mutation claims = %#v, want merge claim for acme/widget#7", rec.claims)
	}
}

type recordingBoundary struct {
	claims []effects.Claim
}

func (b *recordingBoundary) Execute(ctx context.Context, claim effects.Claim, effect func(context.Context) (effects.Result, error)) (effects.Result, error) {
	b.claims = append(b.claims, claim)
	return effect(ctx)
}

func TestExecuteMergeEffectReconcilesUnknownOpenPRBeforeRetry(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if servePRCommitsSigned(w, r) {
			return
		}
		if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widget/pulls/7" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.String())
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number":           7,
			"merged":           false,
			"merge_commit_sha": "ignored-for-open-pr",
		})
	}))
	defer api.Close()

	boundary := &reconcilingBoundary{needsReconciliationOnce: true}
	client := hgithub.NewClient("token", "acme", []string{"widget"}, nil, api.URL)
	engine := New(client, Options{MutationBoundary: boundary})
	claim := effects.Claim{
		Repo:   "acme/widget",
		Kind:   effects.KindPullRequestMerge,
		Target: "7",
		Actor:  "automerge",
		Inputs: map[string]string{"method": "squash", "expect_sha": "head", "lane": "self-authored"},
	}
	out, err := engine.executeMergeEffect(context.Background(), claim, "acme", "widget", 7, "", func(context.Context) (effects.Result, error) {
		return effects.Result{Provenance: "merge-sha"}, nil
	})
	if err != nil {
		t.Fatalf("executeMergeEffect returned error: %v", err)
	}
	if out.Provenance != "merge-sha" {
		t.Fatalf("provenance = %q, want merge-sha", out.Provenance)
	}
	if boundary.executes != 2 {
		t.Fatalf("execute count = %d, want retry after reconciliation", boundary.executes)
	}
	if len(boundary.reconciled) != 1 || boundary.reconciled[0].Applied || boundary.reconciled[0].Provenance != "" {
		t.Fatalf("reconciled states = %#v, want one NotApplied state", boundary.reconciled)
	}
}

func TestReconcileOpenPRMergeEffectMarksNotApplied(t *testing.T) {
	boundary := &reconcilingBoundary{}
	engine := New(nil, Options{MutationBoundary: boundary})
	claim := effects.Claim{
		Repo:   "acme/widget",
		Kind:   effects.KindPullRequestMerge,
		Target: "7",
		Actor:  "automerge",
		Inputs: map[string]string{"method": "squash", "expect_sha": "head", "lane": "trusted-author"},
	}
	engine.reconcileOpenPRMergeEffect(context.Background(), claim, "acme", "widget", 7)
	if len(boundary.reconciled) != 1 || boundary.reconciled[0].Applied || boundary.reconciled[0].Provenance != "" {
		t.Fatalf("reconciled states = %#v, want one NotApplied state", boundary.reconciled)
	}
}

type reconcilingBoundary struct {
	needsReconciliationOnce bool
	executes                int
	reconciled              []effects.ExternalState
}

func (b *reconcilingBoundary) Execute(ctx context.Context, claim effects.Claim, effect func(context.Context) (effects.Result, error)) (effects.Result, error) {
	b.executes++
	if b.needsReconciliationOnce {
		b.needsReconciliationOnce = false
		return effects.Result{}, effects.ErrNeedsReconciliation
	}
	return effect(ctx)
}

func (b *reconcilingBoundary) Reconcile(ctx context.Context, claim effects.Claim, state effects.ExternalState) error {
	b.reconciled = append(b.reconciled, state)
	return nil
}

func TestSweepQueuedAutoMergesIgnoresForgedNonAppQueueApproval(t *testing.T) {
	var merged []int
	api := newAutoMergeSweepAPI(t, hgithub.AutoMergeQueuedLabel, []sweepPR{{
		number:          7,
		author:          "alice",
		queuedBy:        "bob",
		reviewAuthor:    "mallory",
		label:           true,
		mergeableState:  "clean",
		statusState:     "success",
		checkStatus:     "completed",
		checkConclusion: "success",
	}}, &merged)
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	result, err := c.SweepQueuedAutoMerges(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("SweepQueuedAutoMerges returned error: %v", err)
	}
	if len(result.Merged) != 0 || len(merged) != 0 || result.Skipped != 1 {
		t.Fatalf("result=%+v merge calls=%v, want non-App review ignored and PR skipped", result, merged)
	}
}

func TestSweepQueuedAutoMergesReportsMissingAppBotLoginOnce(t *testing.T) {
	var logs bytes.Buffer
	var merged []int
	api := newAutoMergeSweepAPI(t, hgithub.AutoMergeQueuedLabel, []sweepPR{
		{number: 7, author: "alice", queuedBy: "bob", label: true, mergeableState: "clean"},
		{number: 8, author: "carol", queuedBy: "dave", label: true, mergeableState: "clean"},
	}, &merged)
	defer api.Close()

	client := hgithub.NewClient("token", "acme", []string{"widget"}, slog.New(slog.NewTextHandler(&logs, nil)), api.URL)
	c := New(client, Options{Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	result, err := c.SweepQueuedAutoMerges(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("SweepQueuedAutoMerges returned error: %v", err)
	}
	if len(result.Merged) != 0 || len(merged) != 0 || result.Skipped != 2 {
		t.Fatalf("result=%+v merge calls=%v, want both PRs skipped without merging", result, merged)
	}
	logText := logs.String()
	if count := strings.Count(logText, autoMergeWarnNoAppBotLogin); count != 1 {
		t.Fatalf("missing app bot login warnings = %d in %q, want exactly one", count, logText)
	}
	if !strings.Contains(logText, autoMergeReasonNoAppBotLogin) || !strings.Contains(logText, "App-authorship cannot be verified") {
		t.Fatalf("missing app bot login log = %q, want reason and cause", logText)
	}
}

func TestSweepQueuedAutoMergesDequeuesWhenApprovalHeadChanged(t *testing.T) {
	reviewHead := "oldsha"
	var merged []int
	var removedLabel, commented bool
	api := newAutoMergeSweepAPI(t, hgithub.AutoMergeQueuedLabel, []sweepPR{{
		number:          7,
		author:          "alice",
		queuedBy:        "bob",
		headSHA:         "newsha",
		reviewCommitID:  &reviewHead,
		label:           true,
		mergeableState:  "clean",
		statusState:     "success",
		checkStatus:     "completed",
		checkConclusion: "success",
	}}, &merged, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodDelete && r.URL.Path == "/repos/acme/widget/issues/7/labels/"+hgithub.AutoMergeQueuedLabel:
			removedLabel = true
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widget/issues/7/comments":
			commented = true
			json.NewEncoder(w).Encode(map[string]any{"id": 1})
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.String())
		}
	})
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	result, err := c.SweepQueuedAutoMerges(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("SweepQueuedAutoMerges returned error: %v", err)
	}
	if len(result.Merged) != 0 || len(merged) != 0 {
		t.Fatalf("merged result=%v merge calls=%v, want stale approval skipped", result.Merged, merged)
	}
	if !removedLabel || !commented {
		t.Fatalf("removedLabel=%v commented=%v, want queue invalidated with comment", removedLabel, commented)
	}
}

func TestSweepQueuedAutoMergesDequeuesWhenApprovalHeadMissing(t *testing.T) {
	missingHead := ""
	var merged []int
	var removedLabel, commented bool
	api := newAutoMergeSweepAPI(t, hgithub.AutoMergeQueuedLabel, []sweepPR{{
		number:          7,
		author:          "alice",
		queuedBy:        "bob",
		reviewCommitID:  &missingHead,
		label:           true,
		mergeableState:  "clean",
		statusState:     "success",
		checkStatus:     "completed",
		checkConclusion: "success",
	}}, &merged, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodDelete && r.URL.Path == "/repos/acme/widget/issues/7/labels/"+hgithub.AutoMergeQueuedLabel:
			removedLabel = true
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widget/issues/7/comments":
			commented = true
			json.NewEncoder(w).Encode(map[string]any{"id": 1})
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.String())
		}
	})
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	result, err := c.SweepQueuedAutoMerges(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("SweepQueuedAutoMerges returned error: %v", err)
	}
	if len(result.Merged) != 0 || len(merged) != 0 {
		t.Fatalf("merged result=%v merge calls=%v, want missing approval head skipped", result.Merged, merged)
	}
	if !removedLabel || !commented {
		t.Fatalf("removedLabel=%v commented=%v, want queue invalidated with comment", removedLabel, commented)
	}
}

func TestSweepQueuedAutoMergesDefersRedUnknownChecksToMergeEndpoint(t *testing.T) {
	var merged []int
	api := newAutoMergeSweepAPI(t, hgithub.AutoMergeQueuedLabel, []sweepPR{
		{number: 7, author: "alice", queuedBy: "bob", label: true, mergeableState: "clean", statusState: "failure", checkStatus: "completed", checkConclusion: "success", protectionUnknown: true},
		{number: 8, author: "carol", queuedBy: "dave", label: false, mergeableState: "clean", statusState: "success", checkStatus: "completed", checkConclusion: "success"},
		{number: 9, author: "erin", queuedBy: "frank", label: true, draft: true, mergeableState: "clean", statusState: "success", checkStatus: "completed", checkConclusion: "success"},
	}, &merged)
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	if _, known, _, _, source := hgithub.RequiredStatusCheckContextsDetailedWithSource(context.Background(), c.gh, "acme", "widget", "main", nil, false); known || source != "none" {
		t.Fatalf("required checks known=%v source=%q, want unreadable protected-branch metadata", known, source)
	}
	result, err := c.SweepQueuedAutoMerges(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("SweepQueuedAutoMerges returned error: %v", err)
	}
	if len(result.Merged) != 1 || len(merged) != 1 || merged[0] != 7 {
		t.Fatalf("merged result=%v merge calls=%v, want only red unknown-check PR 7 merged", result.Merged, merged)
	}
	if result.Seen != 2 {
		t.Fatalf("seen=%d, want only the two labelled PRs", result.Seen)
	}
}

func TestSweepQueuedAutoMergesRespectsCap(t *testing.T) {
	var merged []int
	api := newAutoMergeSweepAPI(t, hgithub.AutoMergeQueuedLabel, []sweepPR{
		{number: 7, author: "alice", queuedBy: "bob", label: true, mergeableState: "clean", statusState: "success", checkStatus: "completed", checkConclusion: "success"},
		{number: 8, author: "carol", queuedBy: "dave", label: true, mergeableState: "clean", statusState: "success", checkStatus: "completed", checkConclusion: "success"},
	}, &merged)
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	result, err := c.SweepQueuedAutoMerges(context.Background(), AutoMergeSweepOptions{MaxMerges: 1})
	if err != nil {
		t.Fatalf("SweepQueuedAutoMerges returned error: %v", err)
	}
	if len(result.Merged) != 1 || len(merged) != 1 || merged[0] != 7 {
		t.Fatalf("merged result=%v merge calls=%v, want only first PR merged", result.Merged, merged)
	}
}

func TestSweepQueuedAutoMergesHonorsConfiguredLabel(t *testing.T) {
	const label = "ship-it"
	var merged []int
	api := newAutoMergeSweepAPI(t, label, []sweepPR{{
		number: 7, author: "alice", queuedBy: "bob", label: true, mergeableState: "clean",
		statusState: "success", checkStatus: "completed", checkConclusion: "success",
	}}, &merged)
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	c.SetAutoMergeLabel(label)
	if _, err := c.SweepQueuedAutoMerges(context.Background(), AutoMergeSweepOptions{}); err != nil {
		t.Fatalf("SweepQueuedAutoMerges returned error: %v", err)
	}
	if len(merged) != 1 || merged[0] != 7 {
		t.Fatalf("merge calls=%v, want custom-labelled PR merged", merged)
	}
}

func TestSweepQueuedAutoMergesRechecksSelfMergeBan(t *testing.T) {
	var merged []int
	api := newAutoMergeSweepAPI(t, hgithub.AutoMergeQueuedLabel, []sweepPR{{
		number: 7, author: "alice", queuedBy: "ALICE", label: true, mergeableState: "clean",
		statusState: "success", checkStatus: "completed", checkConclusion: "success",
	}}, &merged)
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	result, err := c.SweepQueuedAutoMerges(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("SweepQueuedAutoMerges returned error: %v", err)
	}
	if len(result.Merged) != 0 || len(merged) != 0 {
		t.Fatalf("merged result=%v merge calls=%v, want self-queued PR skipped", result.Merged, merged)
	}
}

func TestSweepQueuedAutoMergesSkipsHeldIssueWithoutPRFetch(t *testing.T) {
	var pullsGet int
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if servePRCommitsSigned(w, r) {
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/issues":
			json.NewEncoder(w).Encode([]map[string]any{{
				"number":       7,
				"pull_request": map[string]any{"url": "https://api.example/pr/7"},
				"labels":       issueLabels(hgithub.AutoMergeQueuedLabel, []string{"hold"}),
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/7":
			pullsGet++
			t.Fatalf("unexpected PR fetch for held queued issue")
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.String())
		}
	}))
	defer api.Close()

	var logs bytes.Buffer
	client := hgithub.NewClient("token", "acme", []string{"widget"}, slog.New(slog.NewTextHandler(&logs, nil)), api.URL)
	client.SetAppBotLogin(testHiveAppBotLogin)
	c := New(client, Options{
		Logger:           slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		MergerAuthorizer: func(login string) bool { return true },
	})
	result, err := c.SweepQueuedAutoMerges(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("SweepQueuedAutoMerges returned error: %v", err)
	}
	if pullsGet != 0 || result.Seen != 1 || result.Skipped != 1 || len(result.Merged) != 0 {
		t.Fatalf("pullsGet=%d result=%+v, want held queued issue skipped before PR fetch", pullsGet, result)
	}
	if !strings.Contains(logs.String(), "reason=label:hold") {
		t.Fatalf("logs = %q, want debug held skip", logs.String())
	}
}

func TestSweepQueuedAutoMergesSkipsHivePauseHeldIssueWithoutPRFetch(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if servePRCommitsSigned(w, r) {
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/issues":
			json.NewEncoder(w).Encode([]map[string]any{{
				"number":       7,
				"pull_request": map[string]any{"url": "https://api.example/pr/7"},
				"labels":       issueLabels(hgithub.AutoMergeQueuedLabel, []string{"hive-pause/h1"}),
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/7":
			t.Fatalf("unexpected PR fetch for hive-pause held queued issue")
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.String())
		}
	}))
	defer api.Close()

	client := hgithub.NewClient("token", "acme", []string{"widget"}, nil, api.URL)
	client.SetAppBotLogin(testHiveAppBotLogin)
	client.SetHoldLabels([]string{hgithub.CanonicalHiveHoldLabel("h1")})
	c := New(client, Options{MergerAuthorizer: func(login string) bool { return true }})
	result, err := c.SweepQueuedAutoMerges(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("SweepQueuedAutoMerges returned error: %v", err)
	}
	if result.Seen != 1 || result.Skipped != 1 || len(result.Merged) != 0 {
		t.Fatalf("result=%+v, want hive-pause held queued PR skipped without fetch", result)
	}
}

func TestAutoMergeSweepHelpersAndNilClient(t *testing.T) {
	var nilClient *Engine
	if _, err := nilClient.SweepQueuedAutoMerges(context.Background(), AutoMergeSweepOptions{}); err != hgithub.ErrNoGitHubClient {
		t.Fatalf("nil sweep error = %v, want hgithub.ErrNoGitHubClient", err)
	}
	if got := parseHiveQueueReview("Approved by @Alice-1 for Hive auto-merge on green CI."); got != "Alice-1" {
		t.Fatalf("parseHiveQueueReview = %q, want Alice-1", got)
	}
	if got := parseHiveQueueReview("Approved for Hive auto-merge on green CI."); got != "" {
		t.Fatalf("legacy body parsed as %q, want empty", got)
	}
	if !hasLabel([]string{"LGTM"}, "lgtm") || hasLabel([]string{"hold"}, "lgtm") {
		t.Fatal("hasLabel case-insensitive matching failed")
	}
	if !isGitHubStatus(&gh.ErrorResponse{Response: &http.Response{StatusCode: http.StatusNotFound}}, http.StatusNotFound) {
		t.Fatal("isGitHubStatus did not match GitHub status")
	}
	if isGitHubStatus(context.Canceled, http.StatusNotFound) {
		t.Fatal("isGitHubStatus matched a non-GitHub error")
	}
	c := &Engine{}
	c.warn("ignored")
	c.info("ignored")
	c.logger = slog.Default()
	c.warn("covered")
	c.info("covered")
}

func TestCommitGreenStatusAndCheckBranches(t *testing.T) {
	type status struct{ context, state string }
	type check struct{ name, status, conclusion string }
	tests := []struct {
		name       string
		statuses   []status
		checks     []check
		wantGreen  bool
		wantReason string
	}{
		{name: "failure status without real check-run success is unverified", statuses: []status{{"ci/build", "failure"}}, wantReason: "ci-unverified"},
		{name: "error status without real check-run success is unverified", statuses: []status{{"ci/build", "error"}}, wantReason: "ci-unverified"},
		{name: "pending status blocks until CI completes", statuses: []status{{"ci/build", "pending"}}, wantReason: "status-pending"},
		{name: "in-progress check blocks until CI completes", statuses: []status{{"ci/build", "success"}}, checks: []check{{"build", "in_progress", ""}}, wantReason: "check-pending"},
		{name: "queued check blocks until CI completes", checks: []check{{"build", "queued", ""}}, wantReason: "check-pending"},
		{name: "check failure without a separate real check-run success is unverified", statuses: []status{{"ci/build", "success"}}, checks: []check{{"build", "completed", "failure"}}, wantReason: "ci-unverified"},
		{name: "pending meta status is ignored with real CI evidence", statuses: []status{{"tide", "pending"}, {"ci/build", "success"}}, checks: []check{{"tide", "in_progress", ""}, {"build", "completed", "success"}}, wantGreen: true},
		{name: "no statuses or checks is not enough evidence", wantReason: "ci-unverified"},
		{name: "cancelled Playwright check with green build-gate is green", checks: []check{{"build-gate", "completed", "success"}, {"Playwright", "completed", "cancelled"}}, wantGreen: true},
		{name: "cancelled Mobile Browser Tests check with green build-gate is green", checks: []check{{"build-gate", "completed", "success"}, {"Mobile Browser Tests", "completed", "cancelled"}}, wantGreen: true},
		{name: "cancelled chromium shard check with green build-gate is green", checks: []check{{"build-gate", "completed", "success"}, {"Test (chromium, shard 3)", "completed", "cancelled"}}, wantGreen: true},
		{name: "in-progress chromium shard is ignored with green build-gate", checks: []check{{"build-gate", "completed", "success"}, {"Test (chromium, shard 1)", "in_progress", ""}}, wantGreen: true},
		{name: "cancelled build-gate without real check-run success is unverified", checks: []check{{"build-gate", "completed", "cancelled"}}, wantReason: "ci-unverified"},
		{name: "failing build-gate plus cancelled Playwright without real check-run success is unverified", checks: []check{{"build-gate", "completed", "failure"}, {"Playwright", "completed", "cancelled"}}, wantReason: "ci-unverified"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if servePRCommitsSigned(w, r) {
					return
				}
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha/status":
					statuses := []map[string]string{}
					combined := "success"
					for _, s := range tt.statuses {
						statuses = append(statuses, map[string]string{"context": s.context, "state": s.state})
						if s.state != "success" {
							combined = s.state
						}
					}
					json.NewEncoder(w).Encode(map[string]any{"state": combined, "total_count": len(statuses), "statuses": statuses})
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha/check-runs":
					runs := []map[string]string{}
					for _, c := range tt.checks {
						runs = append(runs, map[string]string{"name": c.name, "status": c.status, "conclusion": c.conclusion})
					}
					json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "check_runs": runs})
				default:
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
			}))
			defer api.Close()
			c := newAutoMergeSweepClient(api.URL)
			// branch="" means the required-checks set is deliberately
			// unresolvable here, exercising the server-side-enforcement
			// fallback path — see TestCommitGreenRequiredChecksOnly for the
			// required-set-known path.
			green, reason, err := c.commitGreen(context.Background(), "acme", "widget", "", "sha")
			if err != nil {
				t.Fatalf("commitGreen returned error: %v", err)
			}
			if green != tt.wantGreen || reason != tt.wantReason {
				t.Fatalf("commitGreen = (%v,%q), want (%v,%q)", green, reason, tt.wantGreen, tt.wantReason)
			}
		})
	}
}

// TestCommitGreenKnownEmptyRequiredChecksBlocksCompletedFailures covers a
// branch whose payload reports required_status_checks.contexts: [] — nothing is
// enforced server-side, so a completed failure must block locally (#11477).
func TestCommitGreenKnownEmptyRequiredChecksBlocksCompletedFailures(t *testing.T) {
	type status struct{ context, state string }
	type check struct{ name, status, conclusion string }
	tests := []struct {
		name       string
		statuses   []status
		checks     []check
		wantGreen  bool
		wantReason string
	}{
		{name: "completed failure next to a green sibling still blocks", checks: []check{{"links", "completed", "success"}, {"test", "completed", "failure"}}, wantReason: "check-failure"},
		{name: "failure status next to a green check-run still blocks", statuses: []status{{"ci/build", "failure"}}, checks: []check{{"links", "completed", "success"}}, wantReason: "status-failure"},
		{name: "pending check still blocks", checks: []check{{"links", "completed", "success"}, {"test", "in_progress", ""}}, wantReason: "check-pending"},
		{name: "pending meta context is ignored with real CI evidence", statuses: []status{{"tide", "pending"}}, checks: []check{{"links", "completed", "success"}}, wantGreen: true},
		{name: "failed DCO check-run is ignored once a sibling DCO context succeeded", checks: []check{{"DCO", "completed", "action_required"}, {"dco", "completed", "success"}, {"links", "completed", "success"}}, wantGreen: true},
		{name: "all green", checks: []check{{"links", "completed", "success"}, {"test", "completed", "success"}}, wantGreen: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if servePRCommitsSigned(w, r) {
					return
				}
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/branches/main/protection/required_status_checks":
					json.NewEncoder(w).Encode(map[string]any{"strict": true, "contexts": []string{}})
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha/status":
					statuses := []map[string]string{}
					combined := "success"
					for _, s := range tt.statuses {
						statuses = append(statuses, map[string]string{"context": s.context, "state": s.state})
						if s.state != "success" {
							combined = s.state
						}
					}
					json.NewEncoder(w).Encode(map[string]any{"state": combined, "total_count": len(statuses), "statuses": statuses})
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha/check-runs":
					runs := []map[string]string{}
					for _, c := range tt.checks {
						runs = append(runs, map[string]string{"name": c.name, "status": c.status, "conclusion": c.conclusion})
					}
					json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "check_runs": runs})
				case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/rules/branches/"):
					json.NewEncoder(w).Encode([]any{}) // no rulesets
				default:
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
			}))
			defer api.Close()
			c := newAutoMergeSweepClient(api.URL)
			green, reason, err := c.commitGreen(context.Background(), "acme", "widget", "main", "sha")
			if err != nil {
				t.Fatalf("commitGreen returned error: %v", err)
			}
			if green != tt.wantGreen || reason != tt.wantReason {
				t.Fatalf("commitGreen = (%v,%q), want (%v,%q)", green, reason, tt.wantGreen, tt.wantReason)
			}
		})
	}
}

func TestTrySweepQueuedPRSkipBranches(t *testing.T) {
	tests := []struct {
		name     string
		pr       sweepPR
		state    string
		labels   []map[string]string
		noReview bool
		want     string
	}{
		{name: "closed", pr: sweepPR{number: 7, author: "alice", queuedBy: "bob", label: true}, state: "closed", want: "closed"},
		{name: "label removed", pr: sweepPR{number: 7, author: "alice", queuedBy: "bob", label: true}, state: "open", labels: nil, want: "label-removed"},
		{name: "missing queue approval", pr: sweepPR{number: 7, author: "alice", queuedBy: "bob", label: true, mergeableState: "clean"}, state: "open", labels: []map[string]string{{"name": hgithub.AutoMergeQueuedLabel}}, noReview: true, want: "no-hive-queue-approval"},
		{name: "untrusted queue approval", pr: sweepPR{number: 7, author: "alice", queuedBy: "bob", reviewAuthor: "mallory", label: true, mergeableState: "clean"}, state: "open", labels: []map[string]string{{"name": hgithub.AutoMergeQueuedLabel}}, want: autoMergeReasonUntrustedQueueApproval},
		{name: "not mergeable", pr: sweepPR{number: 7, author: "alice", queuedBy: "bob", label: true, mergeableState: "dirty"}, state: "open", labels: []map[string]string{{"name": hgithub.AutoMergeQueuedLabel}}, want: "not-mergeable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if servePRCommitsSigned(w, r) {
					return
				}
				if serveUnprotectedSweepBase(w, r) {
					return
				}
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/7":
					json.NewEncoder(w).Encode(map[string]any{
						"number":          7,
						"state":           tt.state,
						"mergeable_state": tt.pr.mergeableState,
						"mergeable":       tt.pr.mergeableState == "clean",
						"user":            map[string]string{"login": tt.pr.author},
						"head":            map[string]string{"sha": "sha7"},
						"base":            map[string]string{"ref": "main", "sha": "base1"},
						"labels":          tt.labels,
					})
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/7/reviews":
					if tt.noReview {
						json.NewEncoder(w).Encode([]map[string]any{})
					} else {
						reviewAuthor := tt.pr.reviewAuthor
						if reviewAuthor == "" {
							reviewAuthor = testHiveAppBotLogin
						}
						json.NewEncoder(w).Encode([]map[string]any{{"state": "APPROVED", "body": "Approved by @" + tt.pr.queuedBy + " for Hive auto-merge on green CI.", "commit_id": "sha7", "user": map[string]string{"login": reviewAuthor}}})
					}
				default:
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
			}))
			defer api.Close()
			c := newAutoMergeSweepClient(api.URL)
			_, reason, err := c.trySweepQueuedPR(context.Background(), "widget", "acme", "widget", 7, hgithub.AutoMergeQueuedLabel)
			if err != nil {
				t.Fatalf("trySweepQueuedPR returned error: %v", err)
			}
			if reason != tt.want {
				t.Fatalf("reason = %q, want %q", reason, tt.want)
			}
		})
	}
}

func TestTrySweepQueuedPRMissingHeadAndMergeNotApplied(t *testing.T) {
	tests := []struct {
		name        string
		head        map[string]string
		mergeResult map[string]any
		want        string
	}{
		{name: "missing head", head: nil, want: "missing-head-sha"},
		{name: "merge not applied", head: map[string]string{"sha": "sha7"}, mergeResult: map[string]any{"merged": false}, want: "merge-not-applied"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if servePRCommitsSigned(w, r) {
					return
				}
				if serveUnprotectedSweepBase(w, r) {
					return
				}
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/7":
					json.NewEncoder(w).Encode(map[string]any{
						"number":          7,
						"state":           "open",
						"mergeable_state": "clean",
						"mergeable":       true,
						"user":            map[string]string{"login": "alice"},
						"head":            tt.head,
						"base":            map[string]string{"ref": "main", "sha": "base1"},
						"labels":          []map[string]string{{"name": hgithub.AutoMergeQueuedLabel}},
					})
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/7/reviews":
					json.NewEncoder(w).Encode([]map[string]any{{"state": "COMMENTED", "body": "noise"}, {"state": "APPROVED", "body": "Approved by @bob for Hive auto-merge on green CI.", "commit_id": "sha7", "user": map[string]string{"login": testHiveAppBotLogin}}})
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/7/files":
					json.NewEncoder(w).Encode([]map[string]string{{"filename": "pkg/a.go"}})
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha7/status":
					json.NewEncoder(w).Encode(map[string]any{"state": "success", "total_count": 1, "statuses": []map[string]string{{"context": "ci/build", "state": "success"}}})
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha7/check-runs":
					json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "check_runs": []map[string]string{{"name": "build", "status": "completed", "conclusion": "success"}}})
				case r.Method == http.MethodPut && r.URL.Path == "/repos/acme/widget/pulls/7/merge":
					json.NewEncoder(w).Encode(tt.mergeResult)
				default:
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
			}))
			defer api.Close()
			c := newAutoMergeSweepClient(api.URL)
			_, reason, err := c.trySweepQueuedPR(context.Background(), "widget", "acme", "widget", 7, hgithub.AutoMergeQueuedLabel)
			if err != nil {
				t.Fatalf("trySweepQueuedPR returned error: %v", err)
			}
			if reason != tt.want {
				t.Fatalf("reason = %q, want %q", reason, tt.want)
			}
		})
	}
}

func TestTrySweepQueuedPRMergeError(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if servePRCommitsSigned(w, r) {
			return
		}
		if serveUnprotectedSweepBase(w, r) {
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/7":
			json.NewEncoder(w).Encode(map[string]any{
				"number": 7, "state": "open", "mergeable_state": "clean", "mergeable": true,
				"user":   map[string]string{"login": "alice"},
				"head":   map[string]string{"sha": "sha7"},
				"base":   map[string]string{"ref": "main", "sha": "base1"},
				"labels": []map[string]string{{"name": hgithub.AutoMergeQueuedLabel}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/7/reviews":
			json.NewEncoder(w).Encode([]map[string]any{{"state": "APPROVED", "body": "Approved by @bob for Hive auto-merge on green CI.", "commit_id": "sha7", "user": map[string]string{"login": testHiveAppBotLogin}}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/7/files":
			json.NewEncoder(w).Encode([]map[string]string{{"filename": "pkg/a.go"}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha7/status":
			json.NewEncoder(w).Encode(map[string]any{"state": "success", "total_count": 1, "statuses": []map[string]string{{"context": "ci/build", "state": "success"}}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha7/check-runs":
			json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "check_runs": []map[string]string{{"name": "build", "status": "completed", "conclusion": "success"}}})
		case r.Method == http.MethodPut && r.URL.Path == "/repos/acme/widget/pulls/7/merge":
			http.Error(w, "conflict", http.StatusConflict)
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer api.Close()
	c := newAutoMergeSweepClient(api.URL)
	_, reason, err := c.trySweepQueuedPR(context.Background(), "widget", "acme", "widget", 7, hgithub.AutoMergeQueuedLabel)
	if err == nil || reason != "merge-failed" {
		t.Fatalf("trySweepQueuedPR reason=%q err=%v, want merge-failed error", reason, err)
	}
}

func TestTrySweepQueuedPRRequiredChecksExpectedIsRemembered(t *testing.T) {
	var merges int
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if servePRCommitsSigned(w, r) {
			return
		}
		if serveUnprotectedSweepBase(w, r) {
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/7":
			json.NewEncoder(w).Encode(map[string]any{
				"number": 7, "state": "open", "mergeable_state": "clean", "mergeable": true,
				"user":   map[string]string{"login": "alice"},
				"head":   map[string]string{"sha": "sha7"},
				"base":   map[string]string{"ref": "main", "sha": "base1"},
				"labels": []map[string]string{{"name": hgithub.AutoMergeQueuedLabel}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/7/reviews":
			json.NewEncoder(w).Encode([]map[string]any{{"state": "APPROVED", "body": "Approved by @bob for Hive auto-merge on green CI.", "commit_id": "sha7", "user": map[string]string{"login": testHiveAppBotLogin}}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/7/files":
			json.NewEncoder(w).Encode([]map[string]string{{"filename": "pkg/a.go"}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha7/status":
			json.NewEncoder(w).Encode(map[string]any{"state": "success", "total_count": 1, "statuses": []map[string]string{{"context": "ci/build", "state": "success"}}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha7/check-runs":
			json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "check_runs": []map[string]string{{"name": "build", "status": "completed", "conclusion": "success"}}})
		case r.Method == http.MethodPut && r.URL.Path == "/repos/acme/widget/pulls/7/merge":
			merges++
			w.WriteHeader(http.StatusMethodNotAllowed)
			json.NewEncoder(w).Encode(map[string]string{"message": "4 of 4 required status checks are expected."})
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer api.Close()
	c := newAutoMergeSweepClient(api.URL)
	// Two passes against the same head: the first is refused and remembered,
	// the second must skip the merge call on the memory alone.
	for pass := 1; pass <= 2; pass++ {
		_, reason, err := c.trySweepQueuedPR(context.Background(), "widget", "acme", "widget", 7, hgithub.AutoMergeQueuedLabel)
		if err != nil || reason != autoMergeReasonChecksExpected {
			t.Fatalf("pass %d: trySweepQueuedPR reason=%q err=%v, want %q without error", pass, reason, err, autoMergeReasonChecksExpected)
		}
	}
	if merges != 1 {
		t.Fatalf("merges = %d, want 1 (the remembered refusal must not be re-PUT)", merges)
	}
	attempt := mergeAttempt{owner: "acme", repo: "widget", base: "main", number: 7, head: "sha7", state: "clean"}
	if got := c.knownMergeRefusal(attempt); got != autoMergeReasonChecksExpected {
		t.Fatalf("knownMergeRefusal = %q, want %q for the queued head", got, autoMergeReasonChecksExpected)
	}
	// A check reporting moves mergeable_state, which re-arms the merge call.
	attempt.state = "unstable"
	if got := c.knownMergeRefusal(attempt); got != "" {
		t.Fatalf("knownMergeRefusal = %q after mergeable_state changed, want re-armed", got)
	}
}

func TestLatestHiveQueueApprovalDoesNotTrustBodyWhenReviewerIsNotApp(t *testing.T) {
	var logs bytes.Buffer
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if servePRCommitsSigned(w, r) {
			return
		}
		if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widget/pulls/7/reviews" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		json.NewEncoder(w).Encode([]map[string]any{{
			"state":     "APPROVED",
			"body":      "Approved by @alice for Hive auto-merge on green CI.",
			"commit_id": "sha7",
			"user":      map[string]string{"login": "mallory"},
		}})
	}))
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	c.logger = slog.New(slog.NewTextHandler(&logs, nil))
	approval, ok, reason, err := c.latestHiveQueueApproval(context.Background(), "acme", "widget", 7)
	if err != nil {
		t.Fatalf("latestHiveQueueApproval returned error: %v", err)
	}
	if ok || approval.QueuedBy != "" || reason != autoMergeReasonUntrustedQueueApproval {
		t.Fatalf("approval=(%+v,%v,%q), want forged body ignored with untrusted reason", approval, ok, reason)
	}
	logText := logs.String()
	if !strings.Contains(logText, autoMergeWarnUntrustedQueueApproval) || !strings.Contains(logText, "mallory") || !strings.Contains(logText, "alice") {
		t.Fatalf("untrusted approval log = %q, want warning with review author and claimed user", logText)
	}
}

func TestLatestHiveQueueApprovalKeepsLatestCommitID(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if servePRCommitsSigned(w, r) {
			return
		}
		if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widget/pulls/7/reviews" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		json.NewEncoder(w).Encode([]map[string]any{
			{"state": "APPROVED", "body": "Approved by @old for Hive auto-merge on green CI.", "commit_id": "oldsha", "user": map[string]string{"login": testHiveAppBotLogin}},
			{"state": "COMMENTED", "body": "Approved by @ignored for Hive auto-merge on green CI.", "commit_id": "ignored", "user": map[string]string{"login": testHiveAppBotLogin}},
			{"state": "APPROVED", "body": "Approved by @new for Hive auto-merge on green CI.", "commit_id": "newsha", "user": map[string]string{"login": testHiveAppBotLogin}},
		})
	}))
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	approval, ok, reason, err := c.latestHiveQueueApproval(context.Background(), "acme", "widget", 7)
	if err != nil {
		t.Fatalf("latestHiveQueueApproval returned error: %v", err)
	}
	if !ok || reason != "" || approval.QueuedBy != "new" || approval.HeadSHA != "newsha" {
		t.Fatalf("approval=(%+v,%v,%q), want new/newsha", approval, ok, reason)
	}
}

func TestInvalidateQueuedAutoMergeIgnoresMissingLabelAndComments(t *testing.T) {
	var commented bool
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if servePRCommitsSigned(w, r) {
			return
		}
		switch {
		case r.Method == http.MethodDelete && r.URL.Path == "/repos/acme/widget/issues/7/labels/"+hgithub.AutoMergeQueuedLabel:
			http.NotFound(w, r)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widget/issues/7/comments":
			commented = true
			json.NewEncoder(w).Encode(map[string]any{"id": 1})
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	if err := c.invalidateQueuedAutoMerge(context.Background(), "acme", "widget", 7, hgithub.AutoMergeQueuedLabel, "re-queue required"); err != nil {
		t.Fatalf("invalidateQueuedAutoMerge returned error: %v", err)
	}
	if !commented {
		t.Fatal("expected stale queue invalidation comment")
	}
}

func TestInvalidateQueuedAutoMergeReportsAPIErrors(t *testing.T) {
	tests := []struct {
		name       string
		deleteCode int
		commentOK  bool
	}{
		{name: "remove label error", deleteCode: http.StatusInternalServerError, commentOK: true},
		{name: "comment error", deleteCode: http.StatusOK, commentOK: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if servePRCommitsSigned(w, r) {
					return
				}
				switch {
				case r.Method == http.MethodDelete && r.URL.Path == "/repos/acme/widget/issues/7/labels/"+hgithub.AutoMergeQueuedLabel:
					w.WriteHeader(tt.deleteCode)
				case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widget/issues/7/comments":
					if tt.commentOK {
						json.NewEncoder(w).Encode(map[string]any{"id": 1})
						return
					}
					http.Error(w, "boom", http.StatusInternalServerError)
				default:
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
			}))
			defer api.Close()

			c := newAutoMergeSweepClient(api.URL)
			if err := c.invalidateQueuedAutoMerge(context.Background(), "acme", "widget", 7, hgithub.AutoMergeQueuedLabel, "re-queue required"); err == nil {
				t.Fatal("invalidateQueuedAutoMerge returned nil error")
			}
		})
	}
}

func TestCommitGreenAPIErrors(t *testing.T) {
	tests := []struct {
		name       string
		statusCode int
		wantReason string
	}{
		{name: "status error", statusCode: http.StatusInternalServerError, wantReason: "status-check"},
		{name: "check error", statusCode: http.StatusOK, wantReason: "check-runs"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if servePRCommitsSigned(w, r) {
					return
				}
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha/status":
					if tt.statusCode != http.StatusOK {
						http.Error(w, "boom", tt.statusCode)
						return
					}
					json.NewEncoder(w).Encode(map[string]any{"state": "success", "total_count": 1})
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha/check-runs":
					http.Error(w, "boom", http.StatusInternalServerError)
				default:
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
			}))
			defer api.Close()
			c := newAutoMergeSweepClient(api.URL)
			_, reason, err := c.commitGreen(context.Background(), "acme", "widget", "", "sha")
			if err == nil || reason != tt.wantReason {
				t.Fatalf("commitGreen reason=%q err=%v, want %q error", reason, err, tt.wantReason)
			}
		})
	}
}

// TestCommitGreenRequiredChecksOnly locks in the required-checks-ONLY gate:
// commitGreen must consult the branch's actual required status checks
// (Repositories.GetRequiredStatusChecks) and ignore any check/status whose
// context is not in that set, no matter its state — this replaces the old
// hardcoded isMetaCheck/isIgnorableCICheck allowlist that repeatedly missed
// non-required check names (#22471 "Detect untested files", #22450
// "Analyze (python)"/CodeQL).
func TestCommitGreenRequiredChecksOnly(t *testing.T) {
	tests := []struct {
		name             string
		requiredContexts []string
		statuses         []struct{ context, state string }
		checks           []struct{ name, status, conclusion string }
		wantGreen        bool
		wantReason       string
	}{
		{
			name:             "non-required cancelled check-run never blocks",
			requiredContexts: []string{"build-gate"},
			checks: []struct{ name, status, conclusion string }{
				{"build-gate", "completed", "success"},
				{"Detect untested files", "completed", "cancelled"},
			},
			wantGreen: true,
		},
		{
			name:             "non-required failing check-run (CodeQL) never blocks",
			requiredContexts: []string{"build-gate"},
			checks: []struct{ name, status, conclusion string }{
				{"build-gate", "completed", "success"},
				{"Analyze (python)", "completed", "failure"},
			},
			wantGreen: true,
		},
		{
			name:             "non-required pending check-run never blocks",
			requiredContexts: []string{"build-gate"},
			checks: []struct{ name, status, conclusion string }{
				{"build-gate", "completed", "success"},
				{"Analyze (python)", "in_progress", ""},
			},
			wantGreen: true,
		},
		{
			name:             "required check pending blocks",
			requiredContexts: []string{"build-gate"},
			checks: []struct{ name, status, conclusion string }{
				{"build-gate", "in_progress", ""},
			},
			wantReason: "required-check-pending:build-gate",
		},
		{
			name:             "required check failure blocks",
			requiredContexts: []string{"build-gate"},
			checks: []struct{ name, status, conclusion string }{
				{"build-gate", "completed", "failure"},
			},
			wantReason: "required-check-failing:build-gate",
		},
		{
			name:             "required DCO check failure still blocks",
			requiredContexts: []string{"DCO"},
			checks: []struct{ name, status, conclusion string }{
				{"DCO", "completed", "action_required"},
				{"dco", "completed", "success"},
			},
			wantReason: "required-check-failing:DCO",
		},
		{
			name:             "non-required failing status context never blocks",
			requiredContexts: []string{"build-gate"},
			statuses: []struct{ context, state string }{
				{"ci/legacy-lint", "failure"},
			},
			checks: []struct{ name, status, conclusion string }{
				{"build-gate", "completed", "success"},
			},
			wantGreen: true,
		},
		{
			name:             "required status context failure blocks",
			requiredContexts: []string{"ci/build"},
			statuses: []struct{ context, state string }{
				{"ci/build", "failure"},
			},
			wantReason: "required-check-failing:ci/build",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if servePRCommitsSigned(w, r) {
					return
				}
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/branches/main/protection/required_status_checks":
					json.NewEncoder(w).Encode(map[string]any{
						"strict":   true,
						"contexts": tt.requiredContexts,
					})
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha/status":
					statuses := []map[string]string{}
					combined := "success"
					for _, s := range tt.statuses {
						statuses = append(statuses, map[string]string{"context": s.context, "state": s.state})
						if s.state != "success" {
							combined = s.state
						}
					}
					json.NewEncoder(w).Encode(map[string]any{"state": combined, "total_count": len(statuses), "statuses": statuses})
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha/check-runs":
					runs := []map[string]string{}
					for _, c := range tt.checks {
						runs = append(runs, map[string]string{"name": c.name, "status": c.status, "conclusion": c.conclusion})
					}
					json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "check_runs": runs})
				default:
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
			}))
			defer api.Close()
			c := newAutoMergeSweepClient(api.URL)
			green, reason, err := c.commitGreen(context.Background(), "acme", "widget", "main", "sha")
			if err != nil {
				t.Fatalf("commitGreen returned error: %v", err)
			}
			if green != tt.wantGreen || reason != tt.wantReason {
				t.Fatalf("commitGreen = (%v,%q), want (%v,%q)", green, reason, tt.wantGreen, tt.wantReason)
			}
		})
	}
}

// TestCommitGreenRequiredChecksUnavailableFallsBack locks in the unknown-source
// fallback: when the required-checks set cannot be determined, commitGreen
// waits for in-flight checks but does not treat completed failures as required.
// The merge endpoint enforces the real required set server-side.
func TestCommitGreenRequiredChecksUnavailableFallsBack(t *testing.T) {
	tests := []struct {
		name           string
		protectionCode int // HTTP status GetRequiredStatusChecks returns; 0 = branch-not-protected message
		checks         []struct{ name, status, conclusion string }
		wantGreen      bool
		wantReason     string
	}{
		{
			name:           "branch protection API error ignores completed failing check",
			protectionCode: http.StatusInternalServerError,
			checks: []struct{ name, status, conclusion string }{
				{"build-gate", "completed", "success"},
				{"some-custom-check", "completed", "failure"},
			},
			wantGreen: true,
		},
		{
			name:           "branch protection API error allows ignored checks to pass",
			protectionCode: http.StatusInternalServerError,
			checks: []struct{ name, status, conclusion string }{
				{"build-gate", "completed", "success"},
				{"Playwright", "completed", "cancelled"},
			},
			wantGreen: true,
		},
		{
			name:           "branch protection API error still waits for pending checks",
			protectionCode: http.StatusInternalServerError,
			checks: []struct{ name, status, conclusion string }{
				{"build-gate", "completed", "success"},
				{"some-custom-check", "in_progress", ""},
			},
			wantReason: "check-pending",
		},
		{
			name:           "unprotected branch with no real successful CI is unverified",
			protectionCode: 0,
			checks: []struct{ name, status, conclusion string }{
				{"anything", "completed", "neutral"},
			},
			wantReason: "ci-unverified",
		},
		{
			name:           "unprotected branch blocks completed failing check",
			protectionCode: 0,
			checks: []struct{ name, status, conclusion string }{
				{"build-gate", "completed", "success"},
				{"some-custom-check", "completed", "failure"},
			},
			wantReason: "check-failure",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if servePRCommitsSigned(w, r) {
					return
				}
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/branches/main/protection/required_status_checks":
					if tt.protectionCode == 0 {
						w.WriteHeader(http.StatusNotFound)
						json.NewEncoder(w).Encode(map[string]any{"message": "Branch not protected"})
						return
					}
					http.Error(w, "boom", tt.protectionCode)
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/branches/main":
					http.Error(w, "boom", http.StatusInternalServerError)
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/rules/branches/main":
					json.NewEncoder(w).Encode([]any{})
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha/status":
					json.NewEncoder(w).Encode(map[string]any{"state": "success", "total_count": 0})
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha/check-runs":
					runs := []map[string]string{}
					for _, c := range tt.checks {
						runs = append(runs, map[string]string{"name": c.name, "status": c.status, "conclusion": c.conclusion})
					}
					json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "check_runs": runs})
				default:
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
			}))
			defer api.Close()
			c := newAutoMergeSweepClient(api.URL)
			green, reason, err := c.commitGreen(context.Background(), "acme", "widget", "main", "sha")
			if err != nil {
				t.Fatalf("commitGreen returned error: %v", err)
			}
			if green != tt.wantGreen || reason != tt.wantReason {
				t.Fatalf("commitGreen = (%v,%q), want (%v,%q)", green, reason, tt.wantGreen, tt.wantReason)
			}
		})
	}
}

func TestCommitGreenUnprotectedBaseIgnoresMetaWithEvidence(t *testing.T) {
	tests := []struct {
		name       string
		checks     []struct{ name, status, conclusion string }
		wantGreen  bool
		wantReason string
	}{
		{
			name: "tide and DCO do not block real green CI",
			checks: []struct{ name, status, conclusion string }{
				{"tide", "in_progress", ""},
				{"DCO", "completed", "action_required"},
				{"dco", "completed", "success"},
				{"build", "completed", "success"},
			},
			wantGreen: true,
		},
		{
			name: "metadata alone is zero CI evidence",
			checks: []struct{ name, status, conclusion string }{
				{"tide", "in_progress", ""},
				{"DCO", "completed", "action_required"},
				{"dco", "completed", "success"},
			},
			wantReason: "ci-unverified",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if servePRCommitsSigned(w, r) {
					return
				}
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/branches/main/protection/required_status_checks":
					w.WriteHeader(http.StatusNotFound)
					json.NewEncoder(w).Encode(map[string]any{"message": "Branch not protected"})
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha/status":
					json.NewEncoder(w).Encode(map[string]any{"state": "pending", "total_count": 1, "statuses": []map[string]string{{"context": "tide", "state": "pending"}}})
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha/check-runs":
					runs := []map[string]string{}
					for _, c := range tt.checks {
						runs = append(runs, map[string]string{"name": c.name, "status": c.status, "conclusion": c.conclusion})
					}
					json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "check_runs": runs})
				case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/rules/branches/"):
					json.NewEncoder(w).Encode([]any{}) // no rulesets
				default:
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
			}))
			defer api.Close()
			c := newAutoMergeSweepClient(api.URL)
			green, reason, err := c.commitGreen(context.Background(), "acme", "widget", "main", "sha")
			if err != nil {
				t.Fatalf("commitGreen returned error: %v", err)
			}
			if green != tt.wantGreen || reason != tt.wantReason {
				t.Fatalf("commitGreen = (%v,%q), want (%v,%q)", green, reason, tt.wantGreen, tt.wantReason)
			}
		})
	}
}

// TestCommitGreenConfigRequiredChecksFallback locks in that branch protection
// is authoritative and config-declared required checks are only the fallback
// when protection cannot be read.
func TestCommitGreenConfigRequiredChecksFallback(t *testing.T) {
	tests := []struct {
		name           string
		requiredChecks map[string]bool
		checks         []struct{ name, status, conclusion string }
		wantGreen      bool
		wantReason     string
	}{
		{
			name:           "build-gate success + non-required cancelled check is green",
			requiredChecks: map[string]bool{"build-gate": true},
			checks: []struct{ name, status, conclusion string }{
				{"build-gate", "completed", "success"},
				{"Detect untested files", "completed", "cancelled"},
			},
			wantGreen: true,
		},
		{
			name:           "build-gate failure blocks even though it's the only required check",
			requiredChecks: map[string]bool{"build-gate": true},
			checks: []struct{ name, status, conclusion string }{
				{"build-gate", "completed", "failure"},
			},
			wantReason: "required-check-failing:build-gate",
		},
		{
			name:           "non-required CodeQL failure never blocks",
			requiredChecks: map[string]bool{"build-gate": true},
			checks: []struct{ name, status, conclusion string }{
				{"build-gate", "completed", "success"},
				{"Analyze (python)", "completed", "failure"},
			},
			wantGreen: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if servePRCommitsSigned(w, r) {
					return
				}
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/branches/main/protection/required_status_checks":
					http.Error(w, "forbidden", http.StatusForbidden)
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/branches/main":
					http.Error(w, "forbidden", http.StatusForbidden)
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/rules/branches/main":
					json.NewEncoder(w).Encode([]any{})
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha/status":
					json.NewEncoder(w).Encode(map[string]any{"state": "success", "total_count": 0})
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha/check-runs":
					runs := []map[string]string{}
					for _, c := range tt.checks {
						runs = append(runs, map[string]string{"name": c.name, "status": c.status, "conclusion": c.conclusion})
					}
					json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "check_runs": runs})
				default:
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
			}))
			defer api.Close()
			c := newAutoMergeSweepClient(api.URL)
			c.SetRequiredChecks(tt.requiredChecks)
			green, reason, err := c.commitGreen(context.Background(), "acme", "widget", "main", "sha")
			if err != nil {
				t.Fatalf("commitGreen returned error: %v", err)
			}
			if green != tt.wantGreen || reason != tt.wantReason {
				t.Fatalf("commitGreen = (%v,%q), want (%v,%q)", green, reason, tt.wantGreen, tt.wantReason)
			}
		})
	}
}

// TestCommitGreenNoConfigRequiredChecksFallsBackToServerEnforcement confirms
// the full precedence chain when no config set is installed
// (SetRequiredChecks never called / installed with an empty map): commitGreen
// falls through to the branch-protection API exactly as before #this-change,
// and if every required-check source is unavailable, to server-side merge
// enforcement.
func TestCommitGreenNoConfigRequiredChecksFallsBackToServerEnforcement(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if servePRCommitsSigned(w, r) {
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/branches/main/protection/required_status_checks":
			w.WriteHeader(http.StatusInternalServerError)
			http.Error(w, "boom", http.StatusInternalServerError)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/branches/main":
			http.Error(w, "boom", http.StatusInternalServerError)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/rules/branches/main":
			json.NewEncoder(w).Encode([]any{})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha/status":
			json.NewEncoder(w).Encode(map[string]any{"state": "success", "total_count": 0})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha/check-runs":
			json.NewEncoder(w).Encode(map[string]any{"total_count": 2, "check_runs": []map[string]string{
				{"name": "build-gate", "status": "completed", "conclusion": "success"},
				{"name": "Playwright", "status": "completed", "conclusion": "cancelled"},
			}})
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer api.Close()
	c := newAutoMergeSweepClient(api.URL)
	// Deliberately do NOT call SetRequiredChecks: config did not declare a
	// list, so this must fall through to every API source (which errors or
	// returns no rules here) and then to server-side enforcement.
	green, reason, err := c.commitGreen(context.Background(), "acme", "widget", "main", "sha")
	if err != nil {
		t.Fatalf("commitGreen returned error: %v", err)
	}
	if !green || reason != "" {
		t.Fatalf("commitGreen = (%v,%q), want (true,\"\")", green, reason)
	}
}

func TestCommitGreenUnknownRequiredChecksSkipsExpectedReferenceChecks(t *testing.T) {
	var referenceFetches int
	var mergedPRFetches int
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if servePRCommitsSigned(w, r) {
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/branches/main/protection/required_status_checks":
			http.Error(w, "forbidden", http.StatusForbidden)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/branches/main":
			http.Error(w, "forbidden", http.StatusForbidden)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/rules/branches/main":
			json.NewEncoder(w).Encode([]any{})
		case r.Method == http.MethodGet && (r.URL.Path == "/repos/acme/widget/commits/sha-one/status" || r.URL.Path == "/repos/acme/widget/commits/sha-two/status"):
			json.NewEncoder(w).Encode(map[string]any{"state": "success", "total_count": 0})
		case r.Method == http.MethodGet && (r.URL.Path == "/repos/acme/widget/commits/sha-one/check-runs" || r.URL.Path == "/repos/acme/widget/commits/sha-two/check-runs"):
			json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "check_runs": []map[string]string{
				{"name": "build", "status": "completed", "conclusion": "success"},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls":
			mergedPRFetches++
			t.Fatalf("merged PR fallback should not run when unknown required checks defer to server-side enforcement")
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/actions/runs":
			// Post-merge-only workflow filter probe; no runs means no filtering.
			json.NewEncoder(w).Encode(map[string]any{"total_count": 0, "workflow_runs": []map[string]any{}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/merged-head/check-runs":
			referenceFetches++
			json.NewEncoder(w).Encode(map[string]any{"total_count": 3, "check_runs": []map[string]any{
				{"name": "build", "status": "completed", "conclusion": "success", "pull_requests": []map[string]any{{"number": 2}}},
				{"name": "test (rest 1/4)", "status": "completed", "conclusion": "success", "pull_requests": []map[string]any{{"number": 2}}},
				{"name": "push-only", "status": "completed", "conclusion": "success", "pull_requests": []map[string]any{}},
			}})
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	cache := newExpectedCheckCache()
	for _, sha := range []string{"sha-one", "sha-two"} {
		green, reason, err := c.commitGreenForPR(context.Background(), "acme", "widget", "main", sha, 7, time.Time{}, cache)
		if err != nil {
			t.Fatalf("commitGreenForPR(%s) returned error: %v", sha, err)
		}
		if !green || reason != "" {
			t.Fatalf("commitGreenForPR(%s) = (%v,%q), want green with server-side enforcement", sha, green, reason)
		}
	}
	if referenceFetches != 0 {
		t.Fatalf("reference check-runs fetched %d times, want 0", referenceFetches)
	}
	if mergedPRFetches != 0 {
		t.Fatalf("merged PR list fetched %d times, want 0", mergedPRFetches)
	}
}

// TestCommitGreenKnownEmptyRequiredChecksBlocksFailedCheck locks in #11489:
// an unprotected base reports a known-empty required set, so GitHub's merge
// endpoint enforces nothing and a completed CI failure must block locally.
func TestCommitGreenKnownEmptyRequiredChecksBlocksFailedCheck(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/branches/main/protection/required_status_checks":
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]any{"message": "Branch not protected"})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha/status":
			json.NewEncoder(w).Encode(map[string]any{"state": "success", "total_count": 0})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha/check-runs":
			json.NewEncoder(w).Encode(map[string]any{"total_count": 2, "check_runs": []map[string]string{
				{"name": "build", "status": "completed", "conclusion": "failure"},
				{"name": "lint", "status": "completed", "conclusion": "success"},
			}})
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/rules/branches/"):
			json.NewEncoder(w).Encode([]any{}) // no rulesets
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	green, reason, err := c.commitGreenForPR(context.Background(), "acme", "widget", "main", "sha", 7, time.Time{}, newExpectedCheckCache())
	if err != nil {
		t.Fatalf("commitGreenForPR returned error: %v", err)
	}
	if green || reason != "check-failure" {
		t.Fatalf("commitGreenForPR = (%v,%q), want (false,\"check-failure\")", green, reason)
	}
}

func TestCommitGreenUnknownRequiredChecksSkipsPreviousEvaluatedHead(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if servePRCommitsSigned(w, r) {
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/branches/main/protection/required_status_checks":
			http.Error(w, "forbidden", http.StatusForbidden)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/branches/main":
			http.Error(w, "forbidden", http.StatusForbidden)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/rules/branches/main":
			json.NewEncoder(w).Encode([]any{})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls":
			t.Fatalf("expected-check fallback should not run when unknown required checks defer to server-side enforcement")
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/new-head/status":
			json.NewEncoder(w).Encode(map[string]any{"state": "success", "total_count": 0})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/new-head/check-runs":
			json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "check_runs": []map[string]string{
				{"name": "build", "status": "completed", "conclusion": "success"},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/actions/runs":
			t.Fatalf("expected-check fallback should not inspect workflow runs")
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/old-head/check-runs":
			t.Fatalf("previous evaluated head should not be inspected when unknown required checks defer to server-side enforcement")
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	c.rememberEvaluatedHead("acme", "widget", 7, "old-head")
	green, reason, err := c.commitGreenForPR(context.Background(), "acme", "widget", "main", "new-head", 7, time.Time{}, newExpectedCheckCache())
	if err != nil {
		t.Fatalf("commitGreenForPR returned error: %v", err)
	}
	if !green || reason != "" {
		t.Fatalf("commitGreenForPR = (%v,%q), want green with server-side enforcement", green, reason)
	}
}

func TestSetRequiredChecksEmptyMapIsNotDeclared(t *testing.T) {
	c := newAutoMergeSweepClient("http://unused.invalid")
	c.SetRequiredChecks(map[string]bool{})
	if set, ok := c.configRequiredChecks(); ok || set != nil {
		t.Fatalf("configRequiredChecks() after SetRequiredChecks(empty) = (%v,%v), want (nil,false)", set, ok)
	}
	c.SetRequiredChecks(map[string]bool{"build-gate": true})
	if set, ok := c.configRequiredChecks(); !ok || !set["build-gate"] {
		t.Fatalf("configRequiredChecks() after SetRequiredChecks(build-gate) = (%v,%v), want ({build-gate:true},true)", set, ok)
	}
	c.SetRequiredChecks(nil)
	if set, ok := c.configRequiredChecks(); ok || set != nil {
		t.Fatalf("configRequiredChecks() after SetRequiredChecks(nil) = (%v,%v), want (nil,false)", set, ok)
	}
}

func TestListQueuedPullRequestIssuesPaginates(t *testing.T) {
	var base string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if servePRCommitsSigned(w, r) {
			return
		}
		switch r.URL.Query().Get("page") {
		case "":
			w.Header().Set("Link", `<`+base+`/repos/acme/widget/issues?page=2>; rel="next"`)
			json.NewEncoder(w).Encode([]map[string]any{{"number": 1}})
		case "2":
			json.NewEncoder(w).Encode([]map[string]any{{"number": 2}})
		default:
			t.Fatalf("unexpected page: %s", r.URL.RawQuery)
		}
	}))
	defer api.Close()
	base = api.URL

	c := newAutoMergeSweepClient(api.URL)
	issues, err := c.listQueuedPullRequestIssues(context.Background(), "acme", "widget", hgithub.AutoMergeQueuedLabel)
	if err != nil {
		t.Fatalf("listQueuedPullRequestIssues returned error: %v", err)
	}
	if len(issues) != 2 || issues[0].GetNumber() != 1 || issues[1].GetNumber() != 2 {
		t.Fatalf("issues = %#v, want pages 1 and 2", issues)
	}
}

// selfAuthoredPR describes one PR in the fake API used by the
// SweepSelfAuthoredAutoMerges tests below.
type selfAuthoredPR struct {
	number          int
	author          string
	extraLabels     []string
	draft           bool
	mergeableState  string
	statusState     string
	checkStatus     string
	checkConclusion string
	omitStatus      bool
	extraStatuses   []map[string]string
	extraChecks     []map[string]string
	updateCount     *int
	updateStatus    int
	mergeStatus     int
	mergeMessage    string
	// mergeAttempts, when set, counts PUT /pulls/{n}/merge calls, failed ones included.
	mergeAttempts *int
	// headSHAOverride, when set, is returned by the SECOND PR fetch (the
	// merge-time re-check) instead of the first-fetch head SHA — simulates a
	// push landing between evaluation and merge.
	headSHAOverride string
	// recheckMergeableState, when set, is the mergeable_state the SECOND
	// and later PR fetches return (the merge-time re-check): GitHub found
	// a conflict after the first read.
	recheckMergeableState string
	// reviews, when set, are returned by GET /pulls/{n}/reviews.
	reviews []map[string]any
	// updatedAt, when set, is the PR's updated_at (the sweep's head-age clock).
	updatedAt string
	// workflowRuns are returned by GET /actions/runs?head_sha=<head>.
	workflowRuns []map[string]any
	// workflowRunJobs is the job count GET /actions/runs/{id}/jobs reports
	// per run id (absent = zero jobs).
	workflowRunJobs map[int]int
	// headCommitAuthor is the login GET /commits/{head} reports as author;
	// commentBodies collects POST /issues/{n}/comments bodies.
	headCommitAuthor string
	commentBodies    *[]string
	// existingComments, when set, are returned by GET /issues/{n}/comments
	// (a pointer so a test can grow the thread between ticks).
	existingComments *[]map[string]any
	// okToTestWorkflowStatus is the status GET /contents/.github/workflows/hive-ok-to-test.yml
	// answers with (0 = 404).
	okToTestWorkflowStatus int
	// body, when set, is the PR description (an adoption copy's Supersedes
	// line, for the sentinel-label trust rule).
	body string
}

func newSelfAuthoredAutoMergeAPI(t *testing.T, prs []selfAuthoredPR, merged *[]int, getCounts ...*map[int]int) *httptest.Server {
	t.Helper()
	byNumber := make(map[int]*selfAuthoredPR, len(prs))
	fetchCount := make(map[int]int)
	if len(getCounts) > 0 && getCounts[0] != nil {
		*getCounts[0] = fetchCount
	}
	for i := range prs {
		byNumber[prs[i].number] = &prs[i]
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if servePRCommitsSigned(w, r) {
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls":
			var out []map[string]any
			for _, pr := range prs {
				out = append(out, map[string]any{
					"number": pr.number,
					"state":  "open",
					"draft":  pr.draft,
					"user":   map[string]string{"login": pr.author},
					"head":   map[string]string{"sha": "sha" + strconv.Itoa(pr.number)},
					"base":   map[string]string{"ref": "main"},
					"labels": issueLabels("", pr.extraLabels),
				})
			}
			json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/widget/pulls/") && strings.HasSuffix(r.URL.Path, "/reviews"):
			// The self lane reads reviews on every pass for a trusted
			// human's changes_requested (hivecommons/hive#13041).
			number := pathNumber(t, r.URL.Path, "/repos/acme/widget/pulls/", "/reviews")
			reviews := []map[string]any{}
			if pr := byNumber[number]; pr != nil && pr.reviews != nil {
				reviews = pr.reviews
			}
			json.NewEncoder(w).Encode(reviews)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/widget/pulls/") && strings.HasSuffix(r.URL.Path, "/files"):
			// Distinct files keep the PRs out of the same merge train.
			number := pathNumber(t, r.URL.Path, "/repos/acme/widget/pulls/", "/files")
			json.NewEncoder(w).Encode([]map[string]string{{"filename": "pkg/" + strconv.Itoa(number) + ".go"}})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/widget/pulls/"):
			number := pathNumber(t, r.URL.Path, "/repos/acme/widget/pulls/", "")
			pr := byNumber[number]
			fetchCount[number]++
			headSHA := "sha" + strconv.Itoa(pr.number)
			if fetchCount[number] > 2 && pr.headSHAOverride != "" {
				headSHA = pr.headSHAOverride
			}
			state := pr.mergeableState
			if fetchCount[number] > 1 && pr.recheckMergeableState != "" {
				state = pr.recheckMergeableState
			}
			body := map[string]any{
				"number":          pr.number,
				"state":           "open",
				"draft":           pr.draft,
				"mergeable_state": state,
				"mergeable":       state == "clean",
				"user":            map[string]string{"login": pr.author},
				"head":            map[string]string{"sha": headSHA},
				"base":            map[string]string{"ref": "main"},
				"labels":          issueLabels("", pr.extraLabels),
			}
			if pr.body != "" {
				body["body"] = pr.body
			}
			if pr.updatedAt != "" {
				body["updated_at"] = pr.updatedAt
			}
			json.NewEncoder(w).Encode(body)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/actions/runs":
			number := shaNumber(t, "/repos/acme/widget/commits/"+r.URL.Query().Get("head_sha")+"/status")
			pr := byNumber[number]
			runs := pr.workflowRuns
			if runs == nil {
				runs = []map[string]any{}
			}
			json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "workflow_runs": runs})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/widget/actions/runs/") && strings.HasSuffix(r.URL.Path, "/jobs"):
			id := pathNumber(t, r.URL.Path, "/repos/acme/widget/actions/runs/", "/jobs")
			count := 0
			for _, pr := range prs {
				count += pr.workflowRunJobs[id]
			}
			jobs := []map[string]any{}
			for i := 0; i < count; i++ {
				jobs = append(jobs, map[string]any{"id": i + 1, "run_id": id, "status": "queued"})
			}
			json.NewEncoder(w).Encode(map[string]any{"total_count": count, "jobs": jobs})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/branches/main":
			json.NewEncoder(w).Encode(map[string]any{"commit": map[string]string{"sha": "basesha"}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/rules/branches/main":
			json.NewEncoder(w).Encode([]any{})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/branches/main/protection/required_status_checks":
			json.NewEncoder(w).Encode(map[string]any{
				"strict":   true,
				"contexts": []string{"ci/build"},
			})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/widget/issues/") && strings.HasSuffix(r.URL.Path, "/comments"):
			number := pathNumber(t, r.URL.Path, "/repos/acme/widget/issues/", "/comments")
			out := []map[string]any{}
			if pr := byNumber[number]; pr != nil && pr.existingComments != nil {
				out = *pr.existingComments
			}
			json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/contents/.github/workflows/hive-ok-to-test.yml":
			status := http.StatusNotFound
			for _, pr := range prs {
				if pr.okToTestWorkflowStatus != 0 {
					status = pr.okToTestWorkflowStatus
				}
			}
			w.WriteHeader(status)
			if status == http.StatusOK {
				json.NewEncoder(w).Encode(map[string]any{"type": "file", "path": ".github/workflows/hive-ok-to-test.yml", "content": "", "encoding": "base64"})
			} else {
				json.NewEncoder(w).Encode(map[string]string{"message": "Not Found"})
			}
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/basesha/status":
			json.NewEncoder(w).Encode(map[string]any{"state": "success", "total_count": 0, "statuses": []map[string]string{}})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/widget/commits/") && strings.HasSuffix(r.URL.Path, "/status"):
			number := shaNumber(t, r.URL.Path)
			pr := byNumber[number]
			statuses := append([]map[string]string{}, pr.extraStatuses...)
			if !pr.omitStatus {
				statuses = append(statuses, map[string]string{"context": "ci/build", "state": pr.statusState})
			}
			json.NewEncoder(w).Encode(map[string]any{
				"state":       pr.statusState,
				"total_count": len(statuses),
				"statuses":    statuses,
			})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/widget/commits/") && strings.HasSuffix(r.URL.Path, "/check-runs"):
			number := shaNumber(t, r.URL.Path)
			pr := byNumber[number]
			runs := []map[string]string{{
				"name":       "build",
				"status":     pr.checkStatus,
				"conclusion": pr.checkConclusion,
			}}
			runs = append(runs, pr.extraChecks...)
			json.NewEncoder(w).Encode(map[string]any{
				"total_count": len(runs),
				"check_runs":  runs,
			})
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/repos/acme/widget/pulls/") && strings.HasSuffix(r.URL.Path, "/merge"):
			number := pathNumber(t, r.URL.Path, "/repos/acme/widget/pulls/", "/merge")
			if pr := byNumber[number]; pr != nil && pr.mergeAttempts != nil {
				(*pr.mergeAttempts)++
			}
			if pr := byNumber[number]; pr != nil && pr.mergeStatus != 0 {
				w.WriteHeader(pr.mergeStatus)
				msg := pr.mergeMessage
				if msg == "" {
					msg = "merge error"
				}
				json.NewEncoder(w).Encode(map[string]string{"message": msg})
				return
			}
			*merged = append(*merged, number)
			json.NewEncoder(w).Encode(map[string]any{"merged": true, "sha": "merge" + strconv.Itoa(number)})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/widget/commits/sha") && !strings.Contains(strings.TrimPrefix(r.URL.Path, "/repos/acme/widget/commits/"), "/"):
			pr := byNumber[shaNumber(t, r.URL.Path)]
			json.NewEncoder(w).Encode(map[string]any{
				"sha":    "sha" + strconv.Itoa(pr.number),
				"author": map[string]string{"login": pr.headCommitAuthor},
				"commit": map[string]any{"author": map[string]string{"name": pr.headCommitAuthor}},
			})
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/repos/acme/widget/issues/") && strings.HasSuffix(r.URL.Path, "/comments"):
			number := pathNumber(t, r.URL.Path, "/repos/acme/widget/issues/", "/comments")
			var in struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			if pr := byNumber[number]; pr != nil && pr.commentBodies != nil {
				*pr.commentBodies = append(*pr.commentBodies, in.Body)
			}
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]any{"id": 1, "body": in.Body})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/widget/issues/") && strings.HasSuffix(r.URL.Path, "/timeline"):
			// The superseded rule looks for a merged PR declaring
			// `Supersedes #N`; none of these fixtures has one.
			json.NewEncoder(w).Encode([]map[string]any{})
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/repos/acme/widget/pulls/") && strings.HasSuffix(r.URL.Path, "/update-branch"):
			number := pathNumber(t, r.URL.Path, "/repos/acme/widget/pulls/", "/update-branch")
			if pr := byNumber[number]; pr != nil && pr.updateCount != nil {
				(*pr.updateCount)++
			}
			if pr := byNumber[number]; pr != nil && pr.updateStatus != 0 {
				w.WriteHeader(pr.updateStatus)
			}
			json.NewEncoder(w).Encode(map[string]any{"message": "Updating pull request branch."})
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.String())
		}

	}))
}

func TestSweepSelfAuthoredAutoMergesMergesGreenAppPRWithoutHumanReview(t *testing.T) {
	var merged []int
	api := newSelfAuthoredAutoMergeAPI(t, []selfAuthoredPR{{
		number: 11, author: testHiveAppBotLogin, mergeableState: "clean",
		statusState: "success", checkStatus: "completed", checkConclusion: "success",
	}}, &merged)
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	var audits []AutoMergeSweepEvent
	result, err := c.SweepSelfAuthoredAutoMerges(context.Background(), AutoMergeSweepOptions{
		Audit: func(event AutoMergeSweepEvent) { audits = append(audits, event) },
	})
	if err != nil {
		t.Fatalf("SweepSelfAuthoredAutoMerges returned error: %v", err)
	}

	if len(result.Merged) != 1 || len(merged) != 1 || merged[0] != 11 {
		t.Fatalf("merged result=%v merge calls=%v, want PR 11 merged without any human review", result.Merged, merged)
	}
	if len(audits) != 1 || audits[0].Number != 11 || audits[0].Author != testHiveAppBotLogin || audits[0].QueuedBy != "" {
		t.Fatalf("audit events = %#v, want App-authored PR 11 with no queuer", audits)
	}
}

func TestSweepSelfAuthoredAutoMergesInaccessibleRepo(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		wantErr bool
	}{
		{name: "not found", status: http.StatusNotFound},
		{name: "server error", status: http.StatusInternalServerError, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var apiURL string
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/acme/missing/pulls":
					if r.URL.Query().Get("page") == "" {
						w.Header().Set("Link", `<`+apiURL+`/repos/acme/missing/pulls?page=2>; rel="next"`)
						_, _ = w.Write([]byte(`[{"number":42,"state":"open","user":{"login":"kubestellar-hive[bot]"}}]`))
						return
					}
					http.Error(w, "repository unavailable", tc.status)
				case "/repos/acme/widget/pulls":
					_, _ = w.Write([]byte(`[{"number":7,"state":"open","user":{"login":"kubestellar-hive[bot]"},"labels":[{"name":"hold"}]}]`))
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
					http.Error(w, "unexpected request", http.StatusInternalServerError)
				}
			}))
			defer api.Close()
			apiURL = api.URL
			var logs bytes.Buffer
			client := hgithub.NewClient("token", "acme", []string{"missing", "widget"}, nil, api.URL)
			client.SetAppBotLogin(testHiveAppBotLogin)
			c := New(client, Options{Logger: slog.New(slog.NewTextHandler(&logs, nil))})
			result, err := c.SweepSelfAuthoredAutoMerges(context.Background(), AutoMergeSweepOptions{})
			if (err != nil) != tc.wantErr {
				t.Fatalf("sweep error = %v, want error %v", err, tc.wantErr)
			}
			if tc.wantErr {
				if result.Seen != 0 {
					t.Fatalf("seen = %d, want no PRs processed after server error", result.Seen)
				}
				return
			}
			if result.Seen != 1 || result.Skipped != 1 || len(result.Merged) != 0 {
				t.Fatalf("result = %+v, want only the held PR in the accessible repo processed", result)
			}
			if !strings.Contains(logs.String(), "missing") || !strings.Contains(logs.String(), "repo-not-found") {
				t.Fatalf("skipped missing repository must be logged: %s", logs.String())
			}
		})
	}
}

func TestTrySweepSelfAuthoredPRRequiredChecksDecision(t *testing.T) {
	tests := []struct {
		name       string
		pr         selfAuthoredPR
		wantReason string
		wantMerge  bool
	}{
		{
			name: "required green with tide pending is eligible",
			pr: selfAuthoredPR{
				number: 21, author: testHiveAppBotLogin, mergeableState: "blocked",
				statusState: "success", checkStatus: "completed", checkConclusion: "success",
				extraStatuses: []map[string]string{{"context": "tide", "state": "pending"}},
			},
			wantMerge: true,
		},
		{
			name: "required green with optional cancelled run is eligible",
			pr: selfAuthoredPR{
				number: 22, author: testHiveAppBotLogin, mergeableState: "unstable",
				statusState: "success", checkStatus: "completed", checkConclusion: "success",
				extraChecks: []map[string]string{{"name": "old shard", "status": "completed", "conclusion": "cancelled"}},
			},
			wantMerge: true,
		},
		{
			name: "required check missing blocks with named reason",
			pr: selfAuthoredPR{
				number: 23, author: testHiveAppBotLogin, mergeableState: "blocked",
				omitStatus: true, statusState: "success", checkStatus: "completed", checkConclusion: "success",
			},
			wantReason: "required-check-missing:ci/build",
		},
		{
			name: "conflicting blocks before CI",
			pr: selfAuthoredPR{
				number: 24, author: testHiveAppBotLogin, mergeableState: "dirty",
				statusState: "success", checkStatus: "completed", checkConclusion: "success",
			},
			wantReason: "conflicting",
		},
		{
			name: "hold label blocks",
			pr: selfAuthoredPR{
				number: 25, author: testHiveAppBotLogin, mergeableState: "clean", extraLabels: []string{"hold"},
				statusState: "success", checkStatus: "completed", checkConclusion: "success",
			},
			wantReason: "label:hold",
		},
		{
			name: "needs-human label blocks",
			pr: selfAuthoredPR{
				number: 28, author: testHiveAppBotLogin, mergeableState: "clean", extraLabels: []string{"Needs-Human"},
				statusState: "success", checkStatus: "completed", checkConclusion: "success",
			},
			wantReason: "label:needs-human",
		},
		{
			name: "sentinel label on trusted self-authored PR is eligible",
			pr: selfAuthoredPR{
				number: 26, author: testHiveAppBotLogin, mergeableState: "clean", extraLabels: []string{"sentinel-alert"},
				statusState: "success", checkStatus: "completed", checkConclusion: "success",
			},
			wantMerge: true,
		},
		{
			// The App's superseding copy of an untrusted author's PR carries
			// that author's commits, and Sentinel judges it by the adopted
			// author (sentinelCodeAuthor): the label the sweep put on the
			// copy blocks this lane the same as it blocks the contributor's
			// own PR (GHSA-7gvm-xhjj-pr49).
			name: "sentinel label on the App's adopted copy of an untrusted author's PR blocks the lane",
			pr: selfAuthoredPR{
				number: 29, author: testHiveAppBotLogin, mergeableState: "clean", extraLabels: []string{"sentinel-alert"},
				body:        "Supersedes #12 (adopted; original commits by @mallory preserved).",
				statusState: "success", checkStatus: "completed", checkConclusion: "success",
			},
			wantReason: "sentinel",
		},
		{
			name: "the App's adopted copy with no sentinel label merges",
			pr: selfAuthoredPR{
				number: 33, author: testHiveAppBotLogin, mergeableState: "clean",
				body:        "Supersedes #12 (adopted; original commits by @mallory preserved).",
				statusState: "success", checkStatus: "completed", checkConclusion: "success",
			},
			wantMerge: true,
		},
		{
			name: "sentinel label on the App's copy of the App's own PR stays eligible",
			pr: selfAuthoredPR{
				number: 34, author: testHiveAppBotLogin, mergeableState: "clean", extraLabels: []string{"sentinel-alert"},
				body:        "Supersedes #12 (dco-rehome; original commits by @" + testHiveAppBotLogin + " preserved).",
				statusState: "success", checkStatus: "completed", checkConclusion: "success",
			},
			wantMerge: true,
		},
		{
			name: "sentinel label on untrusted author is blocked by trust predicate first",
			pr: selfAuthoredPR{
				number: 27, author: "mallory", mergeableState: "clean", extraLabels: []string{"sentinel-alert"},
				statusState: "success", checkStatus: "completed", checkConclusion: "success",
			},
			wantReason: "not-app-authored",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var merged []int
			api := newSelfAuthoredAutoMergeAPI(t, []selfAuthoredPR{tt.pr}, &merged)
			defer api.Close()
			c := newAutoMergeSweepClient(api.URL)
			if tt.wantReason == "not-app-authored" {
				pr := &gh.PullRequest{
					State:  gh.Ptr("open"),
					User:   &gh.User{Login: gh.Ptr(tt.pr.author)},
					Labels: []*gh.Label{{Name: gh.Ptr("sentinel-alert")}},
					Head:   &gh.PullRequestBranch{SHA: gh.Ptr("sha")},
				}
				if got := c.prefilterSelfAuthoredPR(pr); got != tt.wantReason {
					t.Fatalf("prefilterSelfAuthoredPR = %q, want %q", got, tt.wantReason)
				}
				return
			}
			_, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "widget", "acme", "widget", tt.pr.number, true)
			if err != nil {
				t.Fatalf("trySweepSelfAuthoredPR returned error: %v", err)
			}
			if reason != tt.wantReason {
				t.Fatalf("reason = %q, want %q", reason, tt.wantReason)
			}
			if gotMerge := len(merged) == 1; gotMerge != tt.wantMerge {
				t.Fatalf("merged=%v, wantMerge=%v", merged, tt.wantMerge)
			}
		})
	}
}

func TestSweepSelfAuthoredAutoMergesSkipsRepoWhenAutoMergeDisabled(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if servePRCommitsSigned(w, r) {
			return
		}
		t.Fatalf("disabled auto-merge repo should be skipped before API calls; got %s %s", r.Method, r.URL.Path)
	}))
	defer api.Close()

	client := hgithub.NewClient("token", "acme", []string{"widget"}, nil, api.URL)
	client.SetAppBotLogin(testHiveAppBotLogin)
	c := New(client, Options{RepoAutoMergeEnabled: func(repo string) bool {
		return !strings.EqualFold(repo, "widget") && !strings.EqualFold(repo, "acme/widget")
	}})
	result, err := c.SweepSelfAuthoredAutoMerges(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("SweepSelfAuthoredAutoMerges returned error: %v", err)
	}
	if result.Seen != 0 || result.Candidates != 0 || len(result.Merged) != 0 {
		t.Fatalf("result = %+v, want disabled repo skipped before PR enumeration", result)
	}
}

func TestSweepSelfAuthoredAutoMergesSkipsHeldListedPRWithoutFetch(t *testing.T) {
	var merged []int
	var getCounts map[int]int
	api := newSelfAuthoredAutoMergeAPI(t, []selfAuthoredPR{{
		number: 11, author: testHiveAppBotLogin, extraLabels: []string{"hold"},
		mergeableState: "clean", statusState: "success", checkStatus: "completed", checkConclusion: "success",
	}}, &merged, &getCounts)
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	result, err := c.SweepSelfAuthoredAutoMerges(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("SweepSelfAuthoredAutoMerges returned error: %v", err)
	}
	if result.Seen != 1 || result.Skipped != 1 || result.Candidates != 0 || len(result.Merged) != 0 || len(merged) != 0 {
		t.Fatalf("result=%+v merge calls=%v, want held PR skipped before candidate fetch", result, merged)
	}
	if got := getCounts[11]; got != 0 {
		t.Fatalf("/pulls/11 GET count = %d, want 0 for held PR from list response", got)
	}
}

// A dashboard ⏸ Hold writes the exact, hive-scoped `hive-pause/<hive-id>`
// label, which the generic hold substrings cannot see. Enumeration already
// honours it through Client.SetHoldLabels; the sweep must gate on the same
// configured set or a paused PR is fetched and merged (#8927).
func TestSweepSelfAuthoredAutoMergesSkipsHivePauseHeldPRWithoutFetch(t *testing.T) {
	var merged []int
	var getCounts map[int]int
	api := newSelfAuthoredAutoMergeAPI(t, []selfAuthoredPR{{
		number: 11, author: testHiveAppBotLogin, extraLabels: []string{"hive-pause/h1"},
		mergeableState: "clean", statusState: "success", checkStatus: "completed", checkConclusion: "success",
	}}, &merged, &getCounts)
	defer api.Close()

	client := hgithub.NewClient("token", "acme", []string{"widget"}, nil, api.URL)
	client.SetAppBotLogin(testHiveAppBotLogin)
	client.SetHoldLabels([]string{hgithub.CanonicalHiveHoldLabel("h1")})
	c := New(client, Options{})
	result, err := c.SweepSelfAuthoredAutoMerges(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("SweepSelfAuthoredAutoMerges returned error: %v", err)
	}
	if result.Seen != 1 || result.Skipped != 1 || result.Candidates != 0 || len(result.Merged) != 0 || len(merged) != 0 {
		t.Fatalf("result=%+v merge calls=%v, want hive-pause held PR skipped before candidate fetch", result, merged)
	}
	if got := getCounts[11]; got != 0 {
		t.Fatalf("/pulls/11 GET count = %d, want 0 for hive-pause held PR from list response", got)
	}
}

func TestSweepSelfAuthoredAutoMergesAggregatesHeldSkips(t *testing.T) {
	var logs bytes.Buffer
	var merged []int
	var getCounts map[int]int
	api := newSelfAuthoredAutoMergeAPI(t, []selfAuthoredPR{{
		number: 11, author: testHiveAppBotLogin, extraLabels: []string{"hold"},
		mergeableState: "clean", statusState: "success", checkStatus: "completed", checkConclusion: "success",
	}}, &merged, &getCounts)
	defer api.Close()

	client := hgithub.NewClient("token", "acme", []string{"widget"}, slog.New(slog.NewTextHandler(&logs, nil)), api.URL)
	client.SetAppBotLogin(testHiveAppBotLogin)
	c := New(client, Options{Logger: slog.New(slog.NewTextHandler(&logs, nil))})

	result, err := c.SweepSelfAuthoredAutoMerges(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("SweepSelfAuthoredAutoMerges returned error: %v", err)
	}
	if result.Seen != 1 || result.Skipped != 1 || result.Candidates != 0 || getCounts[11] != 0 {
		t.Fatalf("result=%+v getCounts=%v, want one held skip without candidate fetch", result, getCounts)
	}
	gotLogs := logs.String()
	if !strings.Contains(gotLogs, "self-authored automerge sweep tick") || !strings.Contains(gotLogs, "held=1") {
		t.Fatalf("logs = %q, want aggregate tick log with held count", gotLogs)
	}
	if strings.Contains(gotLogs, "self-authored automerge sweep skipped PR") {
		t.Fatalf("logs = %q, want no per-PR info skip log", gotLogs)
	}
}

func TestSweepSelfAuthoredAutoMergesFetchesUnheldCandidate(t *testing.T) {
	var merged []int
	var getCounts map[int]int
	api := newSelfAuthoredAutoMergeAPI(t, []selfAuthoredPR{{
		number: 11, author: testHiveAppBotLogin, mergeableState: "dirty",
		statusState: "success", checkStatus: "completed", checkConclusion: "success",
	}}, &merged, &getCounts)
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	result, err := c.SweepSelfAuthoredAutoMerges(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("SweepSelfAuthoredAutoMerges returned error: %v", err)
	}
	if result.Seen != 1 || result.Skipped != 1 || result.Candidates != 1 || len(result.Merged) != 0 || len(merged) != 0 {
		t.Fatalf("result=%+v merge calls=%v, want unheld PR fetched as one candidate then skipped", result, merged)
	}
	if got := getCounts[11]; got != 2 {
		t.Fatalf("/pulls/11 GET count = %d, want destination lookup and guarded fetch for unheld candidate", got)
	}
}

func TestSweepSelfAuthoredAutoMergesIgnoresNonAppAuthoredPR(t *testing.T) {
	var merged []int
	api := newSelfAuthoredAutoMergeAPI(t, []selfAuthoredPR{{
		number: 11, author: "alice", mergeableState: "clean",
		statusState: "success", checkStatus: "completed", checkConclusion: "success",
	}}, &merged)
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	result, err := c.SweepSelfAuthoredAutoMerges(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("SweepSelfAuthoredAutoMerges returned error: %v", err)
	}
	if len(result.Merged) != 0 || len(merged) != 0 || result.Seen != 1 || result.Skipped != 1 || result.Candidates != 0 {
		t.Fatalf("result=%+v merge calls=%v, want non-App-authored PR skipped from list response", result, merged)
	}
}

func TestSweepSelfAuthoredAutoMergesSkipsHeadChangedSinceEval(t *testing.T) {
	var merged []int
	api := newSelfAuthoredAutoMergeAPI(t, []selfAuthoredPR{{
		number: 11, author: testHiveAppBotLogin, mergeableState: "clean",
		statusState: "success", checkStatus: "completed", checkConclusion: "success",
		headSHAOverride: "newsha11",
	}}, &merged)
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	result, err := c.SweepSelfAuthoredAutoMerges(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("SweepSelfAuthoredAutoMerges returned error: %v", err)
	}
	if len(result.Merged) != 0 || len(merged) != 0 {
		t.Fatalf("merged result=%v merge calls=%v, want a head move between eval and merge to block the merge", result.Merged, merged)
	}
}

func TestSweepSelfAuthoredAutoMergesSkipsWhenChecksNotGreen(t *testing.T) {
	var merged []int
	api := newSelfAuthoredAutoMergeAPI(t, []selfAuthoredPR{{
		number: 11, author: testHiveAppBotLogin, mergeableState: "clean",
		statusState: "pending", checkStatus: "completed", checkConclusion: "success",
	}}, &merged)
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	result, err := c.SweepSelfAuthoredAutoMerges(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("SweepSelfAuthoredAutoMerges returned error: %v", err)
	}
	if len(result.Merged) != 0 || len(merged) != 0 {
		t.Fatalf("merged result=%v merge calls=%v, want pending CI to block the merge", result.Merged, merged)
	}
}

func TestSweepSelfAuthoredAutoMergesSkipsDraftAndNotMergeable(t *testing.T) {
	var merged []int
	api := newSelfAuthoredAutoMergeAPI(t, []selfAuthoredPR{
		{number: 11, author: testHiveAppBotLogin, draft: true, mergeableState: "clean", statusState: "success", checkStatus: "completed", checkConclusion: "success"},
		{number: 12, author: testHiveAppBotLogin, mergeableState: "dirty", statusState: "success", checkStatus: "completed", checkConclusion: "success"},
	}, &merged)
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	result, err := c.SweepSelfAuthoredAutoMerges(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("SweepSelfAuthoredAutoMerges returned error: %v", err)
	}
	if len(result.Merged) != 0 || len(merged) != 0 {
		t.Fatalf("merged result=%v merge calls=%v, want draft and dirty PRs skipped", result.Merged, merged)
	}
}

func TestSweepSelfAuthoredAutoMergesUpdatesBehindAppPR(t *testing.T) {
	var merged []int
	var updates int
	api := newSelfAuthoredAutoMergeAPI(t, []selfAuthoredPR{{
		number:         13,
		author:         testHiveAppBotLogin,
		mergeableState: "behind",
		updateCount:    &updates,
	}}, &merged)
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	result, err := c.SweepSelfAuthoredAutoMerges(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("SweepSelfAuthoredAutoMerges returned error: %v", err)
	}
	if updates != 1 {
		t.Fatalf("UpdateBranch calls = %d, want 1", updates)
	}
	if result.UpdatedBranches != 1 {
		t.Fatalf("UpdatedBranches = %d, want 1", result.UpdatedBranches)
	}
	if len(merged) != 0 || len(result.Merged) != 0 {
		t.Fatalf("behind PR should only be updated, merged result=%v calls=%v", result.Merged, merged)
	}
}

func TestSweepSelfAuthoredAutoMergesUpdatesWhenRequiredChecksExpected(t *testing.T) {
	var merged []int
	var updates int
	api := newSelfAuthoredAutoMergeAPI(t, []selfAuthoredPR{{
		number:          15,
		author:          testHiveAppBotLogin,
		mergeableState:  "clean",
		statusState:     "success",
		checkStatus:     "completed",
		checkConclusion: "success",
		mergeStatus:     http.StatusMethodNotAllowed,
		mergeMessage:    `Required status check "changelog-fragment-guard" is expected.`,
		updateCount:     &updates,
	}}, &merged)
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	result, err := c.SweepSelfAuthoredAutoMerges(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("SweepSelfAuthoredAutoMerges returned error: %v", err)
	}
	if updates != 1 {
		t.Fatalf("UpdateBranch calls = %d, want 1", updates)
	}
	if result.UpdatedBranches != 1 {
		t.Fatalf("UpdatedBranches = %d, want 1", result.UpdatedBranches)
	}
	if len(merged) != 0 || len(result.Merged) != 0 || result.Skipped != 1 {
		t.Fatalf("required-checks-expected PR should update and skip, merged=%v calls=%v skipped=%d", result.Merged, merged, result.Skipped)
	}
}

func TestSweepSelfAuthoredAutoMergesUpdateBranch422Conflicting(t *testing.T) {
	var merged []int
	var updates int
	api := newSelfAuthoredAutoMergeAPI(t, []selfAuthoredPR{{
		number:         16,
		author:         testHiveAppBotLogin,
		mergeableState: "behind",
		updateCount:    &updates,
		updateStatus:   http.StatusUnprocessableEntity,
	}}, &merged)
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	event, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "widget", "acme", "widget", 16, true)
	if err != nil {
		t.Fatalf("trySweepSelfAuthoredPR returned error: %v", err)
	}
	if reason != "conflicting" || event.BranchUpdated {
		t.Fatalf("trySweepSelfAuthoredPR reason=%q event=%+v, want conflicting without BranchUpdated", reason, event)
	}
	if updates != 1 {
		t.Fatalf("UpdateBranch calls = %d, want 1", updates)
	}
}

func TestSweepSelfAuthoredAutoMergesDoesNotUpdateDirtyAppPR(t *testing.T) {
	var merged []int
	var updates int
	api := newSelfAuthoredAutoMergeAPI(t, []selfAuthoredPR{{
		number:         14,
		author:         testHiveAppBotLogin,
		mergeableState: "dirty",
		updateCount:    &updates,
	}}, &merged)
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	result, err := c.SweepSelfAuthoredAutoMerges(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("SweepSelfAuthoredAutoMerges returned error: %v", err)
	}
	if updates != 0 {
		t.Fatalf("UpdateBranch calls = %d, want 0", updates)
	}
	if result.UpdatedBranches != 0 {
		t.Fatalf("UpdatedBranches = %d, want 0", result.UpdatedBranches)
	}
}

func TestSweepSelfAuthoredAutoMergesCapsBehindUpdatesPerTick(t *testing.T) {
	var merged []int
	updateCounts := make([]int, DefaultBranchUpdatesMaxPerRepoPerSweep+2)
	prs := make([]selfAuthoredPR, 0, len(updateCounts))
	for i := range updateCounts {
		prs = append(prs, selfAuthoredPR{
			number:         20 + i,
			author:         testHiveAppBotLogin,
			mergeableState: "behind",
			updateCount:    &updateCounts[i],
		})
	}
	api := newSelfAuthoredAutoMergeAPI(t, prs, &merged)
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	result, err := c.SweepSelfAuthoredAutoMerges(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("SweepSelfAuthoredAutoMerges returned error: %v", err)
	}
	if result.UpdatedBranches != DefaultBranchUpdatesMaxPerRepoPerSweep {
		t.Fatalf("UpdatedBranches = %d, want %d", result.UpdatedBranches, DefaultBranchUpdatesMaxPerRepoPerSweep)
	}
	for i, got := range updateCounts {
		want := 1
		if i >= DefaultBranchUpdatesMaxPerRepoPerSweep {
			want = 0
		}
		if got != want {
			t.Fatalf("UpdateBranch calls for PR %d = %d, want %d", 20+i, got, want)
		}
	}
}

func TestSweepSelfAuthoredAutoMergesCapsFailedBehindUpdateAttempts(t *testing.T) {
	var merged []int
	updateCounts := make([]int, DefaultBranchUpdatesMaxPerRepoPerSweep+2)
	prs := make([]selfAuthoredPR, 0, len(updateCounts))
	for i := range updateCounts {
		prs = append(prs, selfAuthoredPR{
			number:         40 + i,
			author:         testHiveAppBotLogin,
			mergeableState: "behind",
			updateCount:    &updateCounts[i],
			updateStatus:   http.StatusConflict,
		})
	}
	api := newSelfAuthoredAutoMergeAPI(t, prs, &merged)
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	result, err := c.SweepSelfAuthoredAutoMerges(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("SweepSelfAuthoredAutoMerges returned error: %v", err)
	}
	if result.UpdatedBranches != 0 {
		t.Fatalf("UpdatedBranches = %d, want 0 successful updates", result.UpdatedBranches)
	}
	for i, got := range updateCounts {
		want := 1
		if i >= DefaultBranchUpdatesMaxPerRepoPerSweep {
			want = 0
		}
		if got != want {
			t.Fatalf("UpdateBranch attempts for PR %d = %d, want %d", 40+i, got, want)
		}
	}
}

func TestSweepSelfAuthoredAutoMergesReportsNoAppBotLogin(t *testing.T) {
	var logs bytes.Buffer
	var merged []int
	api := newSelfAuthoredAutoMergeAPI(t, []selfAuthoredPR{{
		number: 11, author: "alice", mergeableState: "clean",
	}}, &merged)
	defer api.Close()

	client := hgithub.NewClient("token", "acme", []string{"widget"}, slog.New(slog.NewTextHandler(&logs, nil)), api.URL)
	c := New(client, Options{Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	result, err := c.SweepSelfAuthoredAutoMerges(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("SweepSelfAuthoredAutoMerges returned error: %v", err)
	}

	if len(result.Merged) != 0 || len(merged) != 0 {
		t.Fatalf("result=%+v merge calls=%v, want sweep to no-op without an App bot login", result, merged)
	}
	if !strings.Contains(logs.String(), autoMergeWarnNoAppBotLogin) {
		t.Fatalf("logs = %q, want no-app-bot-login warning", logs.String())
	}
}

func TestSweepSelfAuthoredAutoMergesReleasesSelfAuthorizationHoldWhenDisabled(t *testing.T) {
	var merged []int
	var removed []int
	var comments []string
	api := newSelfAuthoredAutoMergeAPI(t, []selfAuthoredPR{{
		number: 11, author: testHiveAppBotLogin, extraLabels: []string{hgithub.DefaultDecisionNeededLabel},
		mergeableState: "clean", statusState: "success", checkStatus: "completed", checkConclusion: "success",
	}}, &merged)
	defer api.Close()
	base := api.Config.Handler
	api.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/issues/11/comments":
			json.NewEncoder(w).Encode([]map[string]any{{
				"body":       hgithub.SelfAuthorizationNoticeMarker + "\nheld",
				"user":       map[string]string{"login": testHiveAppBotLogin},
				"created_at": "2026-09-11T12:00:00Z",
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/issues/11/events":
			json.NewEncoder(w).Encode([]map[string]any{{
				"event":      "labeled",
				"label":      map[string]string{"name": hgithub.DefaultDecisionNeededLabel},
				"actor":      map[string]string{"login": testHiveAppBotLogin},
				"created_at": "2026-09-11T11:59:59Z",
			}})
		case r.Method == http.MethodDelete && r.URL.Path == "/repos/acme/widget/issues/11/labels/"+hgithub.DefaultDecisionNeededLabel:
			removed = append(removed, 11)
			w.WriteHeader(http.StatusOK)
			json.NewEncoder(w).Encode([]map[string]any{})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widget/issues/11/comments":
			var payload map[string]string
			_ = json.NewDecoder(r.Body).Decode(&payload)
			comments = append(comments, payload["body"])
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]any{"id": 1})
		default:
			base.ServeHTTP(w, r)
		}
	})

	c := newAutoMergeSweepClient(api.URL)
	disabled := false
	c.selfAuthorizationHoldEnabled = func(string) bool { return disabled }
	result, err := c.SweepSelfAuthoredAutoMerges(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("SweepSelfAuthoredAutoMerges returned error: %v", err)
	}
	if len(removed) != 1 || len(comments) != 1 || !strings.Contains(comments[0], "disabled by config") {
		t.Fatalf("removed=%v comments=%v, want one #5117 hold release", removed, comments)
	}
	if len(result.Merged) != 0 || len(merged) != 0 || result.Skipped != 1 {
		t.Fatalf("result=%+v merged=%v, want release only and no same-tick merge", result, merged)
	}
}

func TestSweepSelfAuthoredAutoMergesDoesNotReleaseHumanHoldWhenDisabled(t *testing.T) {
	var merged []int
	var removed []int
	api := newSelfAuthoredAutoMergeAPI(t, []selfAuthoredPR{{
		number: 11, author: testHiveAppBotLogin, extraLabels: []string{"hold"},
		mergeableState: "clean", statusState: "success", checkStatus: "completed", checkConclusion: "success",
	}}, &merged)
	defer api.Close()
	base := api.Config.Handler
	api.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/issues/11/comments":
			json.NewEncoder(w).Encode([]map[string]any{{
				"body": "please keep this on hold until I review it",
				"user": map[string]string{"login": "clubanderson"},
			}})
		case r.Method == http.MethodDelete && r.URL.Path == "/repos/acme/widget/issues/11/labels/hold":
			removed = append(removed, 11)
			w.WriteHeader(http.StatusOK)
		default:
			base.ServeHTTP(w, r)
		}
	})

	c := newAutoMergeSweepClient(api.URL)
	disabled := false
	c.selfAuthorizationHoldEnabled = func(string) bool { return disabled }
	result, err := c.SweepSelfAuthoredAutoMerges(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("SweepSelfAuthoredAutoMerges returned error: %v", err)
	}
	if len(removed) != 0 {
		t.Fatalf("removed=%v, want human hold untouched", removed)
	}
	if len(result.Merged) != 0 || len(merged) != 0 || result.Skipped != 1 {
		t.Fatalf("result=%+v merged=%v, want held PR skipped", result, merged)
	}
}

func TestSweepSelfAuthoredAutoMergesDoesNotReleaseLaterHumanHoldWhenDisabled(t *testing.T) {
	var merged []int
	var removed []int
	api := newSelfAuthoredAutoMergeAPI(t, []selfAuthoredPR{{
		number: 11, author: testHiveAppBotLogin, extraLabels: []string{"hold"},
		mergeableState: "clean", statusState: "success", checkStatus: "completed", checkConclusion: "success",
	}}, &merged)
	defer api.Close()
	base := api.Config.Handler
	api.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/issues/11/comments":
			json.NewEncoder(w).Encode([]map[string]any{{
				"body":       hgithub.SelfAuthorizationNoticeMarker + "\nheld",
				"user":       map[string]string{"login": testHiveAppBotLogin},
				"created_at": "2026-09-11T12:00:00Z",
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/issues/11/events":
			json.NewEncoder(w).Encode([]map[string]any{{
				"event":      "labeled",
				"label":      map[string]string{"name": "hold"},
				"actor":      map[string]string{"login": testHiveAppBotLogin},
				"created_at": "2026-09-11T11:59:59Z",
			}, {
				"event":      "unlabeled",
				"label":      map[string]string{"name": "hold"},
				"actor":      map[string]string{"login": testHiveAppBotLogin},
				"created_at": "2026-09-11T12:05:00Z",
			}, {
				"event":      "labeled",
				"label":      map[string]string{"name": "hold"},
				"actor":      map[string]string{"login": "clubanderson"},
				"created_at": "2026-09-11T12:10:00Z",
			}})
		case r.Method == http.MethodDelete && r.URL.Path == "/repos/acme/widget/issues/11/labels/hold":
			removed = append(removed, 11)
			w.WriteHeader(http.StatusOK)
		default:
			base.ServeHTTP(w, r)
		}
	})

	c := newAutoMergeSweepClient(api.URL)
	disabled := false
	c.selfAuthorizationHoldEnabled = func(string) bool { return disabled }
	result, err := c.SweepSelfAuthoredAutoMerges(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("SweepSelfAuthoredAutoMerges returned error: %v", err)
	}
	if len(removed) != 0 {
		t.Fatalf("removed=%v, want later human hold untouched", removed)
	}
	if len(result.Merged) != 0 || len(merged) != 0 || result.Skipped != 1 {
		t.Fatalf("result=%+v merged=%v, want held PR skipped", result, merged)
	}
}

func TestSweepSelfAuthoredAutoMergesNilClient(t *testing.T) {
	var nilClient *Engine
	if _, err := nilClient.SweepSelfAuthoredAutoMerges(context.Background(), AutoMergeSweepOptions{}); err != hgithub.ErrNoGitHubClient {
		t.Fatalf("nil sweep error = %v, want hgithub.ErrNoGitHubClient", err)
	}
}

// TestStartSelfAuthoredAutoMergeSweepDisabledBelowMinACMMLevel reproduces the
// ks/hive bug: an ACMM L4 hive (acmm_level: 4) must never start the
// self-authored auto-merge loop, even though the auto_merge.self_authored
// config flag defaults to ON. l4.md is explicit: "DO NOT merge pull requests
// — L4 is not an auto-merge level." The starter must no-op (no goroutine, no
// HTTP calls) and log once explaining why.
func TestStartSelfAuthoredAutoMergeSweepDisabledBelowMinACMMLevel(t *testing.T) {
	var logs bytes.Buffer
	var merged []int
	api := newSelfAuthoredAutoMergeAPI(t, []selfAuthoredPR{{
		number: 1, author: testHiveAppBotLogin, mergeableState: "clean",
		statusState: "success", checkStatus: "completed", checkConclusion: "success",
	}}, &merged)
	defer api.Close()

	client := hgithub.NewClient("token", "acme", []string{"widget"}, slog.New(slog.NewTextHandler(&logs, nil)), api.URL)
	client.SetAppBotLogin(testHiveAppBotLogin)
	c := New(client, Options{Logger: slog.New(slog.NewTextHandler(&logs, nil))})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	l4 := 4
	done := c.StartSelfAuthoredAutoMergeSweep(ctx, 0, false, &l4)
	select {
	case <-done:
	default:
		t.Fatal("disabled sweep returned an open done channel; a restarting caller would wait forever")
	}

	if !strings.Contains(logs.String(), "self-authored auto-merge sweep disabled") {
		t.Fatalf("logs = %q, want disabled-sweep INFO log", logs.String())
	}
	if len(merged) != 0 {
		t.Fatalf("merged = %v, want no merges at ACMM L4 (below config.SelfMergeMinACMMLevel)", merged)
	}
}

// TestStartSelfAuthoredAutoMergeSweepEnabledAtMinACMMLevel is the positive
// case: at config.SelfMergeMinACMMLevel (L6, matching console) the loop
// starts and logs its normal startup message, not the disabled message.
func TestStartSelfAuthoredAutoMergeSweepEnabledAtMinACMMLevel(t *testing.T) {
	var logs bytes.Buffer
	client := hgithub.NewClient("token", "acme", []string{"widget"}, slog.New(slog.NewTextHandler(&logs, nil)), "http://127.0.0.1:0")
	client.SetAppBotLogin(testHiveAppBotLogin)
	c := New(client, Options{Logger: slog.New(slog.NewTextHandler(&logs, nil))})

	ctx, cancel := context.WithCancel(context.Background())
	l6 := config.SelfMergeMinACMMLevel
	done := c.StartSelfAuthoredAutoMergeSweep(ctx, 0, true, &l6)
	select {
	case <-done:
		t.Fatal("done closed while the sweep is still running")
	default:
	}
	cancel()
	// #9621: done closes only once the loop has exited, which is what lets a
	// caller restart the sweep on a rebuilt client without two sweeps
	// overlapping.
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("done did not close after ctx was cancelled")
	}

	if strings.Contains(logs.String(), "self-authored auto-merge sweep disabled") {
		t.Fatalf("logs = %q, want no disabled-sweep log at min ACMM level", logs.String())
	}
	if !strings.Contains(logs.String(), "self-authored automerge sweep started") {
		t.Fatalf("logs = %q, want normal startup log at min ACMM level", logs.String())
	}
}

// TestStartSelfAuthoredAutoMergeSweepNilClient guards the nil-client no-op
// path still holds with the new acmmAllowed/acmmLevel parameters.
func TestStartSelfAuthoredAutoMergeSweepNilClient(t *testing.T) {
	var nilClient *Engine
	l6 := config.SelfMergeMinACMMLevel
	if done := nilClient.StartSelfAuthoredAutoMergeSweep(context.Background(), 0, true, &l6); done == nil {
		t.Fatal("nil engine returned a nil done channel")
	} else {
		<-done
	}
}

func TestAutoMergeSweepPackageWrappersHandleNilTransport(t *testing.T) {
	if _, err := SweepQueuedAutoMerges(context.Background(), nil, Options{}, AutoMergeSweepOptions{}); err != hgithub.ErrNoGitHubClient {
		t.Fatalf("SweepQueuedAutoMerges wrapper error = %v, want hgithub.ErrNoGitHubClient", err)
	}
	<-StartSelfAuthoredAutoMergeSweep(context.Background(), nil, 0, true, nil, Options{})
}

func TestAutoMergeSweepSettersAndApprovalDeskBranches(t *testing.T) {
	var nilClient *Engine
	nilClient.SetMergerAuthorizer(func(string) bool { return true })
	nilClient.SetAttributionHooks(hgithub.AttributionHooks{})
	nilClient.SetRequiredChecks(map[string]bool{"build": true})
	nilClient.SetAutoMergeLabel("ship-it")

	client := hgithub.NewClient("token", "acme", []string{"widget"}, nil, "http://127.0.0.1:0")
	c := New(client, Options{})
	c.SetMergerAuthorizer(func(login string) bool { return login == "bob" })
	if ok, configured := c.isTrustedMerger("bob"); !ok || !configured {
		t.Fatalf("isTrustedMerger after SetMergerAuthorizer = (%v, %v), want trusted and configured", ok, configured)
	}
	c.SetRequiredChecks(map[string]bool{"build": true})
	if checks, ok := c.configRequiredChecks(); !ok || !checks["build"] {
		t.Fatalf("configRequiredChecks = (%v, %v), want configured build check", checks, ok)
	}
	c.SetAutoMergeLabel("ship-it")
	if got := client.AutoMergeLabel(); got != "ship-it" {
		t.Fatalf("AutoMergeLabel = %q, want ship-it", got)
	}
	if allowed, reason := c.consultApprovalDesk(context.Background(), hgithub.ApprovalDeskRequest{}); !allowed || reason != "" {
		t.Fatalf("nil approval desk = (%v, %q), want allowed with empty reason", allowed, reason)
	}

	desk := func(context.Context, hgithub.ApprovalDeskRequest) (bool, string) {
		return false, ""
	}
	c = New(client, Options{ApprovalDesk: desk})
	if allowed, reason := c.consultApprovalDesk(context.Background(), hgithub.ApprovalDeskRequest{}); allowed || reason != "approval-desk-withheld" {
		t.Fatalf("withholding approval desk = (%v, %q), want default withheld reason", allowed, reason)
	}

	desk = func(context.Context, hgithub.ApprovalDeskRequest) (bool, string) {
		return false, "policy-paused"
	}
	c = New(client, Options{ApprovalDesk: desk})
	if allowed, reason := c.consultApprovalDesk(context.Background(), hgithub.ApprovalDeskRequest{}); allowed || reason != "policy-paused" {
		t.Fatalf("withholding approval desk = (%v, %q), want explicit reason", allowed, reason)
	}
}

func TestAutoMergeSweepPrefilterHelpers(t *testing.T) {
	client := hgithub.NewClient("token", "acme", []string{"widget"}, nil, "http://127.0.0.1:0")
	client.SetAppBotLogin(testHiveAppBotLogin)
	client.SetExemptLabels([]string{"skip-merge"})
	c := New(client, Options{})

	appPR := func(labels ...string) *gh.PullRequest {
		prLabels := make([]*gh.Label, 0, len(labels))
		for _, label := range labels {
			prLabels = append(prLabels, &gh.Label{Name: gh.Ptr(label)})
		}
		return &gh.PullRequest{
			Number: gh.Ptr(7),
			State:  gh.Ptr("open"),
			User:   &gh.User{Login: gh.Ptr(testHiveAppBotLogin)},
			Head:   &gh.PullRequestBranch{SHA: gh.Ptr("sha7")},
			Labels: prLabels,
		}
	}

	selfCases := []struct {
		name string
		pr   *gh.PullRequest
		want string
	}{
		{name: "nil", want: "missing-head-sha"},
		{name: "closed", pr: &gh.PullRequest{State: gh.Ptr("closed")}, want: "closed"},
		{name: "draft", pr: &gh.PullRequest{State: gh.Ptr("open"), Draft: gh.Ptr(true)}, want: "draft"},
		{name: "other-author", pr: &gh.PullRequest{State: gh.Ptr("open"), User: &gh.User{Login: gh.Ptr("alice")}}, want: "not-app-authored"},
		{name: "held", pr: appPR("hold/review"), want: "label:hold"},
		{name: "needs-human", pr: appPR("needs-human"), want: "label:needs-human"},
		{name: "needs-human case-insensitive", pr: appPR("Needs-Human"), want: "label:needs-human"},
		{name: "exempt", pr: appPR("skip-merge"), want: "exempt-label"},
		{name: "missing-head", pr: &gh.PullRequest{State: gh.Ptr("open"), User: &gh.User{Login: gh.Ptr(testHiveAppBotLogin)}}, want: "missing-head-sha"},
		{name: "candidate", pr: appPR("ready"), want: ""},
	}
	for _, tc := range selfCases {
		t.Run("self/"+tc.name, func(t *testing.T) {
			if got := c.prefilterSelfAuthoredPR(tc.pr); got != tc.want {
				t.Fatalf("prefilterSelfAuthoredPR = %q, want %q", got, tc.want)
			}
		})
	}

	queuedIssue := func(labels ...string) *gh.Issue {
		issueLabels := make([]*gh.Label, 0, len(labels))
		for _, label := range labels {
			issueLabels = append(issueLabels, &gh.Label{Name: gh.Ptr(label)})
		}
		return &gh.Issue{Number: gh.Ptr(7), PullRequestLinks: &gh.PullRequestLinks{}, Labels: issueLabels}
	}
	queuedCases := []struct {
		name  string
		issue *gh.Issue
		want  string
	}{
		{name: "nil", want: "not-pull-request"},
		{name: "plain-issue", issue: &gh.Issue{Number: gh.Ptr(7)}, want: "not-pull-request"},
		{name: "label-removed", issue: queuedIssue("other"), want: "label-removed"},
		{name: "held", issue: queuedIssue(hgithub.AutoMergeQueuedLabel, "hold"), want: "label:hold"},
		{name: "needs-human", issue: queuedIssue(hgithub.AutoMergeQueuedLabel, "needs-human"), want: "label:needs-human"},
		{name: "needs-human case-insensitive", issue: queuedIssue(hgithub.AutoMergeQueuedLabel, "Needs-Human"), want: "label:needs-human"},
		{name: "exempt", issue: queuedIssue(hgithub.AutoMergeQueuedLabel, "skip-merge"), want: "exempt-label"},
		{name: "candidate", issue: queuedIssue(hgithub.AutoMergeQueuedLabel), want: ""},
	}
	for _, tc := range queuedCases {
		t.Run("queued/"+tc.name, func(t *testing.T) {
			if got := c.prefilterQueuedIssue(tc.issue, hgithub.AutoMergeQueuedLabel); got != tc.want {
				t.Fatalf("prefilterQueuedIssue = %q, want %q", got, tc.want)
			}
		})
	}
}

// testTrustedMergers are the logins the sweep fixtures treat as holding the
// merger tier. "bob" is the queuer in every fixture that is EXPECTED to merge,
// so granting it here preserves each existing test's original intent (a
// legitimate queued merge lands) now that the sweep enforces the trusted-merger
// gate (audit F3). Anyone NOT listed is untrusted and must not merge.
var testTrustedMergers = map[string]bool{"bob": true, "carol": true}

func serveUnprotectedSweepBase(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	switch r.URL.Path {
	case "/repos/acme/widget/branches/main":
		json.NewEncoder(w).Encode(map[string]any{"name": "main", "protected": false, "commit": map[string]string{"sha": "base1"}})
	case "/repos/acme/widget/commits/base1/status":
		json.NewEncoder(w).Encode(map[string]any{"state": "success", "total_count": 0, "statuses": []any{}})
	case "/repos/acme/widget/branches/main/protection/required_status_checks":
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(map[string]string{"message": "Branch not protected"})
	case "/repos/acme/widget/rules/branches/main":
		json.NewEncoder(w).Encode([]any{})
	default:
		return false
	}
	return true
}

func newAutoMergeSweepClient(apiURL string) *Engine {
	// #21152: the REST 404 negative cache is process-wide and keyed by
	// host:port. httptest hands out ephemeral ports that the kernel reuses for
	// a later test, so a 404 cached against a previous test's server would be
	// replayed against this one and fail a request the mock answers 200 to.
	// Clear it as this test's server starts.
	hgithub.ResetREST404NegativeCacheForTest()
	// The "Branch not protected" cache is process-wide too, keyed by client
	// address and host:port. Both can be reused, which replays an earlier
	// test's unprotected base against this server.
	hgithub.ForgetClassicNotProtectedForTest()
	client := hgithub.NewClient("token", "acme", []string{"widget"}, nil, apiURL)
	client.SetAppBotLogin(testHiveAppBotLogin)
	// Audit F3: the sweep fails CLOSED without an authorizer, so every test
	// exercising the merge path must install one. Tests that assert the
	// fail-closed behaviour itself build their client without this helper.
	return New(client, Options{BasePreparation: NewBasePreparationStore(""), HeadFirstSeen: NewHeadFirstSeenTracker(), SentinelLabel: func() string { return defaultSentinelLabel }, MergerAuthorizer: func(login string) bool {
		return testTrustedMergers[strings.ToLower(strings.TrimSpace(login))]
	}})
}

func newAutoMergeSweepAPI(t *testing.T, expectedLabel string, prs []sweepPR, merged *[]int, extras ...func(http.ResponseWriter, *http.Request)) *httptest.Server {
	t.Helper()
	byNumber := make(map[int]sweepPR, len(prs))
	comments := make(map[int][]map[string]any)
	protectionUnknown := false
	for i, pr := range prs {
		protectionUnknown = protectionUnknown || pr.protectionUnknown
		if pr.baseRef == "" {
			pr.baseRef = "main"
		}
		if pr.baseSHA == "" {
			pr.baseSHA = "base1"
		}
		prs[i] = pr
		byNumber[pr.number] = pr
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/widget/pulls/") && strings.HasSuffix(r.URL.Path, "/commits") {
			number := pathNumber(t, r.URL.Path, "/repos/acme/widget/pulls/", "/commits")
			servePRCommitsSigned(w, r, byNumber[number].headSHA)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/issues":
			if got := r.URL.Query().Get("labels"); got != expectedLabel {
				t.Fatalf("issues labels query = %q, want %q", got, expectedLabel)
			}
			var issues []map[string]any
			for _, pr := range prs {
				if !pr.label {
					continue
				}
				issues = append(issues, map[string]any{
					"number":       pr.number,
					"pull_request": map[string]any{"url": "https://api.example/pr/" + strconv.Itoa(pr.number)},
					"labels":       issueLabels(expectedLabel, pr.extraLabels),
				})
			}
			json.NewEncoder(w).Encode(issues)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls":
			var pulls []map[string]any
			for _, pr := range prs {
				headSHA := "sha" + strconv.Itoa(pr.number)
				if pr.headSHA != "" {
					headSHA = pr.headSHA
				}
				headRepo := pr.headRepo
				if headRepo == "" {
					headRepo = "acme/widget"
				}
				pulls = append(pulls, map[string]any{
					"node_id": pr.nodeID,
					"number":  pr.number,
					"state":   "open",
					"draft":   pr.draft,
					"user":    map[string]string{"login": pr.author},
					"head": map[string]any{
						"sha":  headSHA,
						"repo": map[string]string{"full_name": headRepo},
					},
					"base": map[string]any{
						"ref":  pr.baseRef,
						"sha":  pr.baseSHA,
						"repo": map[string]string{"full_name": "acme/widget"},
					},
					"labels": issueLabels(expectedLabel, pr.extraLabels),
				})
			}
			json.NewEncoder(w).Encode(pulls)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/widget/pulls/") && strings.HasSuffix(r.URL.Path, "/reviews"):
			number := pathNumber(t, r.URL.Path, "/repos/acme/widget/pulls/", "/reviews")
			pr := byNumber[number]
			body := "Approved by @" + pr.queuedBy + " for Hive auto-merge on green CI."
			headSHA := "sha" + strconv.Itoa(pr.number)
			if pr.headSHA != "" {
				headSHA = pr.headSHA
			}
			reviewCommitID := headSHA
			if pr.reviewCommitID != nil {
				reviewCommitID = *pr.reviewCommitID
			}
			reviewAuthor := pr.reviewAuthor
			if reviewAuthor == "" {
				reviewAuthor = testHiveAppBotLogin
			}
			reviewState := pr.reviewState
			if reviewState == "" {
				reviewState = "APPROVED"
			}
			json.NewEncoder(w).Encode([]map[string]any{{
				"state":     reviewState,
				"body":      body,
				"commit_id": reviewCommitID,
				"user":      map[string]string{"login": reviewAuthor},
			}})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/widget/pulls/") && strings.HasSuffix(r.URL.Path, "/files"):
			number := pathNumber(t, r.URL.Path, "/repos/acme/widget/pulls/", "/files")
			json.NewEncoder(w).Encode([]map[string]string{{"filename": "pkg/" + strconv.Itoa(number) + ".go"}})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/widget/pulls/"):
			number := pathNumber(t, r.URL.Path, "/repos/acme/widget/pulls/", "")
			pr := byNumber[number]
			headSHA := "sha" + strconv.Itoa(pr.number)
			if pr.headSHA != "" {
				headSHA = pr.headSHA
			}
			prLabels := []map[string]string{{"name": expectedLabel}}
			for _, extra := range pr.extraLabels {
				prLabels = append(prLabels, map[string]string{"name": extra})
			}
			headRepo := pr.headRepo
			if headRepo == "" {
				headRepo = "acme/widget"
			}
			json.NewEncoder(w).Encode(map[string]any{
				"node_id":         pr.nodeID,
				"number":          pr.number,
				"state":           "open",
				"draft":           pr.draft,
				"mergeable_state": pr.mergeableState,
				"mergeable":       pr.mergeableState == "clean",
				"user":            map[string]string{"login": pr.author},
				"head":            map[string]any{"sha": headSHA, "repo": map[string]string{"full_name": headRepo}},
				"base":            map[string]any{"ref": pr.baseRef, "sha": pr.baseSHA, "repo": map[string]string{"full_name": "acme/widget"}},
				"labels":          prLabels,
			})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/widget/commits/") && strings.HasSuffix(r.URL.Path, "/status") && hasShaNumber(r.URL.Path):
			number := shaNumber(t, r.URL.Path)
			pr := byNumber[number]
			json.NewEncoder(w).Encode(map[string]any{
				"state":       pr.statusState,
				"total_count": 1,
				"statuses":    []map[string]string{{"context": "ci/build", "state": pr.statusState}},
			})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/widget/commits/") && strings.HasSuffix(r.URL.Path, "/check-runs") && hasShaNumber(r.URL.Path):
			number := shaNumber(t, r.URL.Path)
			pr := byNumber[number]
			json.NewEncoder(w).Encode(map[string]any{
				"total_count": 1,
				"check_runs": []map[string]string{{
					"name":       "build",
					"status":     pr.checkStatus,
					"conclusion": pr.checkConclusion,
				}},
			})
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/repos/acme/widget/pulls/") && strings.HasSuffix(r.URL.Path, "/merge"):
			number := pathNumber(t, r.URL.Path, "/repos/acme/widget/pulls/", "/merge")
			*merged = append(*merged, number)
			json.NewEncoder(w).Encode(map[string]any{"merged": true, "sha": "merge" + strconv.Itoa(number)})
		default:
			if protectionUnknown && r.Method == http.MethodGet {
				switch r.URL.Path {
				case "/repos/acme/widget/branches/main":
					json.NewEncoder(w).Encode(map[string]any{"name": "main", "protected": true, "commit": map[string]string{"sha": "base1"}})
					return
				case "/repos/acme/widget/branches/main/protection/required_status_checks":
					http.Error(w, "protection metadata unavailable", http.StatusForbidden)
					return
				}
			}
			if serveUnprotectedSweepBase(w, r) {
				return
			}
			for _, extra := range extras {
				extra(w, r)
				return
			}
			if strings.HasPrefix(r.URL.Path, "/repos/acme/widget/issues/") && strings.HasSuffix(r.URL.Path, "/comments") {
				number := pathNumber(t, r.URL.Path, "/repos/acme/widget/issues/", "/comments")
				switch r.Method {
				case http.MethodGet:
					json.NewEncoder(w).Encode(comments[number])
					return
				case http.MethodPost:
					var payload map[string]any
					if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
						t.Errorf("decode comment: %v", err)
					}
					payload["user"] = map[string]string{"login": testHiveAppBotLogin}
					comments[number] = append(comments[number], payload)
					w.WriteHeader(http.StatusCreated)
					json.NewEncoder(w).Encode(payload)
					return
				}
			}
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.String())
		}
	}))
}

func pathNumber(t *testing.T, path, prefix, suffix string) int {
	t.Helper()
	raw := strings.TrimPrefix(path, prefix)
	if suffix != "" {
		raw = strings.TrimSuffix(raw, suffix)
	}
	number, err := strconv.Atoi(raw)
	if err != nil {
		t.Fatalf("parse number from %q: %v", path, err)
	}
	return number
}

// hasShaNumber reports whether the path carries a synthetic "sha<N>" commit
// produced by the sweep fixtures; other SHAs fall through to per-test handlers.
func hasShaNumber(path string) bool {
	for _, part := range strings.Split(path, "/") {
		if strings.HasPrefix(part, "sha") {
			_, err := strconv.Atoi(strings.TrimPrefix(part, "sha"))
			return err == nil
		}
	}
	return false
}

func shaNumber(t *testing.T, path string) int {
	t.Helper()
	parts := strings.Split(path, "/")
	for _, part := range parts {
		if strings.HasPrefix(part, "sha") {
			number, err := strconv.Atoi(strings.TrimPrefix(part, "sha"))
			if err != nil {
				t.Fatalf("parse sha number from %q: %v", path, err)
			}
			return number
		}
	}
	t.Fatalf("sha number not found in %q", path)
	return 0
}

// A sweep merge must land on the attribution audit trail as pr_merged — the
// activity collector counts that trail and the /fleet L6 health verdict is
// judged on merges. The sweep paths skipping this audit made merging hives
// read as "no merge in Nd" red (kubestellar/console, 2026-08-26).
func TestSweepQueuedAutoMergesRecordsPRMergedAuditTrail(t *testing.T) {
	var merged []int
	api := newAutoMergeSweepAPI(t, hgithub.AutoMergeQueuedLabel, []sweepPR{{
		number:          7,
		author:          "alice",
		queuedBy:        "bob",
		label:           true,
		mergeableState:  "clean",
		statusState:     "success",
		checkStatus:     "completed",
		checkConclusion: "success",
	}}, &merged)
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	type auditRec struct{ action, detail, agent string }
	var trail []auditRec
	c.SetAttributionHooks(hgithub.AttributionHooks{
		Audit: func(action, detail, agent string) {
			trail = append(trail, auditRec{action, detail, agent})
		},
	})

	if _, err := c.SweepQueuedAutoMerges(context.Background(), AutoMergeSweepOptions{}); err != nil {
		t.Fatalf("SweepQueuedAutoMerges returned error: %v", err)
	}
	if len(merged) != 1 {
		t.Fatalf("expected one merge, got %v", merged)
	}
	var got *auditRec
	for i := range trail {
		if trail[i].action == hgithub.AuditActionPRMerged {
			got = &trail[i]
		}
	}
	if got == nil {
		t.Fatalf("no %s entry on the attribution trail; trail=%#v", hgithub.AuditActionPRMerged, trail)
	}
	if got.agent != hgithub.AttributionAgentGovernor {
		t.Errorf("pr_merged agent = %q, want %q", got.agent, hgithub.AttributionAgentGovernor)
	}
	for _, want := range []string{"number=7", "method=squash", "path=" + hgithub.PRAuditPathQueue} {
		if !strings.Contains(got.detail, want) {
			t.Errorf("pr_merged detail missing %q: %q", want, got.detail)
		}
	}
}

// The self-authored sweep path has the same audit obligation as the queued
// one: without a pr_merged trail entry its merges are invisible to the
// activity collector and the merge-judged /fleet verdict.
func TestSweepSelfAuthoredAutoMergesRecordsPRMergedAuditTrail(t *testing.T) {
	var merged []int
	api := newSelfAuthoredAutoMergeAPI(t, []selfAuthoredPR{{
		number: 11, author: testHiveAppBotLogin, mergeableState: "clean",
		statusState: "success", checkStatus: "completed", checkConclusion: "success",
	}}, &merged)
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	type auditRec struct{ action, detail, agent string }
	var trail []auditRec
	c.SetAttributionHooks(hgithub.AttributionHooks{
		Audit: func(action, detail, agent string) {
			trail = append(trail, auditRec{action, detail, agent})
		},
	})

	if _, err := c.SweepSelfAuthoredAutoMerges(context.Background(), AutoMergeSweepOptions{}); err != nil {
		t.Fatalf("SweepSelfAuthoredAutoMerges returned error: %v", err)
	}
	if len(merged) != 1 {
		t.Fatalf("expected one merge, got %v", merged)
	}
	var got *auditRec
	for i := range trail {
		if trail[i].action == hgithub.AuditActionPRMerged {
			got = &trail[i]
		}
	}
	if got == nil {
		t.Fatalf("no %s entry on the attribution trail; trail=%#v", hgithub.AuditActionPRMerged, trail)
	}
	if got.agent != hgithub.AttributionAgentGovernor {
		t.Errorf("pr_merged agent = %q, want %q", got.agent, hgithub.AttributionAgentGovernor)
	}
	for _, want := range []string{"number=11", "method=squash", "path=" + hgithub.PRAuditPathSweep} {
		if !strings.Contains(got.detail, want) {
			t.Errorf("pr_merged detail missing %q: %q", want, got.detail)
		}
	}
}

func TestCommitGreenKnownEmptyRequiredChecksRequiresEvidence(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if servePRCommitsSigned(w, r) {
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/branches/main/protection/required_status_checks":
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]any{"message": "Branch not protected"})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha/status":
			json.NewEncoder(w).Encode(map[string]any{"state": "success", "total_count": 0})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha/check-runs":
			json.NewEncoder(w).Encode(map[string]any{"total_count": 0, "check_runs": []map[string]any{}})
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/rules/branches/"):
			json.NewEncoder(w).Encode([]any{}) // no rulesets
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	green, reason, err := c.commitGreen(context.Background(), "acme", "widget", "main", "sha")
	if err != nil {
		t.Fatalf("commitGreen returned error: %v", err)
	}
	if green || reason != "ci-unverified" {
		t.Fatalf("commitGreen = (%v,%q), want (false, ci-unverified)", green, reason)
	}
}

func TestRequiredChecksForRepoResolver(t *testing.T) {
	engine := New(nil, Options{
		RequiredChecks: map[string]bool{"global": true},
		RequiredChecksForRepo: func(repo string) (map[string]bool, bool) {
			if repo == "acme/widget" {
				return map[string]bool{"repo-gate": true}, true
			}
			return nil, false
		},
	})
	if got, ok := engine.configRequiredChecksForRepo("acme/widget"); !ok || !got["repo-gate"] {
		t.Fatalf("configRequiredChecksForRepo(repo) = (%v,%v), want repo override", got, ok)
	}
	if got, ok := engine.configRequiredChecksForRepo("acme/other"); ok || got != nil {
		t.Fatalf("configRequiredChecksForRepo(other) = (%v,%v), want resolver miss", got, ok)
	}
	engine.SetRequiredChecks(map[string]bool{"global": true})
	if got, ok := engine.configRequiredChecksForRepo("acme/widget"); !ok || !got["global"] || got["repo-gate"] {
		t.Fatalf("after SetRequiredChecks resolver should clear, got (%v,%v)", got, ok)
	}
	engine.SetRequiredChecksForRepo(func(string) (map[string]bool, bool) { return map[string]bool{}, true })
	if got, ok := engine.configRequiredChecksForRepo("acme/widget"); !ok || len(got) != 0 {
		t.Fatalf("empty per-repo override = (%v,%v), want known empty", got, ok)
	}
}

func TestWarnRequiredChecksMismatchOnce(t *testing.T) {
	var logs bytes.Buffer
	engine := New(nil, Options{Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	declared := map[string]bool{"build-gate": true, "observed-legacy": true, "validate": true}
	actual := map[string]bool{"validate": true}
	observed := map[string]bool{"observed-legacy": true}

	missing := mismatchedDeclaredChecks(declared, actual, observed)
	if len(missing) != 1 || missing[0] != "build-gate" {
		t.Fatalf("mismatchedDeclaredChecks = %v, want [build-gate]", missing)
	}
	engine.warnRequiredChecksMismatch("acme", "widget", declared, actual, observed)
	engine.warnRequiredChecksMismatch("acme", "widget", declared, actual, observed)
	out := logs.String()
	if strings.Count(out, "automerge required_checks override does not match repo protection") != 1 {
		t.Fatalf("warn log count mismatch: %s", out)
	}
	if !strings.Contains(out, "using=actual") || !strings.Contains(out, "build-gate") {
		t.Fatalf("warn log missing fields: %s", out)
	}
}

// supersededCloserSpy wraps the sweep's transport with the optional
// CloseSupersededHivePRIfEligible hook (hivecommons/hive#14965): the
// self-authored lane asks it on a conflicting PR before any verdict or
// gate is read.
type supersededCloserSpy struct {
	Transport
	calls  []int
	result hgithub.HiveSupersededClose
}

func (s *supersededCloserSpy) CloseSupersededHivePRIfEligible(_ context.Context, _ string, pr *gh.PullRequest) (hgithub.HiveSupersededClose, error) {
	s.calls = append(s.calls, pr.GetNumber())
	return s.result, nil
}

func TestSweepSelfAuthoredConflictingPRClosedAsSuperseded(t *testing.T) {
	var merged []int
	var updates int
	api := newSelfAuthoredAutoMergeAPI(t, []selfAuthoredPR{{
		number:         14965,
		author:         testHiveAppBotLogin,
		mergeableState: "dirty",
		updateCount:    &updates,
	}}, &merged)
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	spy := &supersededCloserSpy{Transport: c.transport, result: hgithub.HiveSupersededClose{Closed: true, Superseded: true, CloserPR: 14957, Issue: 14952}}
	c.transport = spy
	event, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "widget", "acme", "widget", 14965, true)
	if err != nil {
		t.Fatalf("trySweepSelfAuthoredPR: %v", err)
	}
	if reason != autoMergeReasonClosedSuperseded || event.BranchUpdated {
		t.Fatalf("reason=%q event=%+v, want %q", reason, event, autoMergeReasonClosedSuperseded)
	}
	if len(spy.calls) != 1 || spy.calls[0] != 14965 {
		t.Fatalf("closer calls = %v, want [14965]", spy.calls)
	}
	if updates != 0 || len(merged) != 0 {
		t.Fatalf("closed PR must not be updated or merged: updates=%d merged=%v", updates, merged)
	}
}

func TestSweepSelfAuthoredConflictingPRKeptWhenNotSuperseded(t *testing.T) {
	var merged []int
	var updates int
	api := newSelfAuthoredAutoMergeAPI(t, []selfAuthoredPR{{
		number:         15,
		author:         testHiveAppBotLogin,
		mergeableState: "dirty",
		updateCount:    &updates,
	}}, &merged)
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	spy := &supersededCloserSpy{Transport: c.transport, result: hgithub.HiveSupersededClose{Verdict: "keep", Reason: "not-superseded"}}
	c.transport = spy
	_, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "widget", "acme", "widget", 15, true)
	if err != nil {
		t.Fatalf("trySweepSelfAuthoredPR: %v", err)
	}
	if reason == autoMergeReasonClosedSuperseded {
		t.Fatalf("a conflicting PR the rule keeps must fall through to the lane's own reason, got %q", reason)
	}
	if len(spy.calls) != 1 {
		t.Fatalf("closer calls = %v, want one", spy.calls)
	}
}

func TestSweepSelfAuthoredCleanPRDoesNotAskSupersededCloser(t *testing.T) {
	var merged []int
	var updates int
	api := newSelfAuthoredAutoMergeAPI(t, []selfAuthoredPR{{
		number:         16,
		author:         testHiveAppBotLogin,
		mergeableState: "behind",
		updateCount:    &updates,
	}}, &merged)
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	spy := &supersededCloserSpy{Transport: c.transport, result: hgithub.HiveSupersededClose{Closed: true}}
	c.transport = spy
	if _, _, err := c.trySweepSelfAuthoredPR(context.Background(), "widget", "acme", "widget", 16, true); err != nil {
		t.Fatalf("trySweepSelfAuthoredPR: %v", err)
	}
	if len(spy.calls) != 0 {
		t.Fatalf("closer must only be asked on a conflicting head, calls=%v", spy.calls)
	}
}

// TestSweepSelfAuthoredNeedsRebaseLabelAsksSupersededCloser: a lane
// already put needs-rebase on the hive's PR, so later sweeps returned
// `label:needs-rebase` before the superseded question was asked and
// #15208 kept wearing it after #15206 merged (hivecommons/hive#15208).
func TestSweepSelfAuthoredNeedsRebaseLabelAsksSupersededCloser(t *testing.T) {
	var merged []int
	var updates int
	api := newSelfAuthoredAutoMergeAPI(t, []selfAuthoredPR{{
		number:      15208,
		author:      testHiveAppBotLogin,
		extraLabels: []string{"needs-rebase"},
		// dirty, not behind: a needs-rebase label on a merely-behind head is
		// stale and the lane updates the branch instead (hivecommons/hive#15103).
		mergeableState: "dirty",
		updateCount:    &updates,
	}}, &merged)
	defer api.Close()

	c := newAutoMergeSweepClient(api.URL)
	spy := &supersededCloserSpy{Transport: c.transport, result: hgithub.HiveSupersededClose{Closed: true, Superseded: true, CloserPR: 15206, Issue: 15188}}
	c.transport = spy
	_, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "widget", "acme", "widget", 15208, true)
	if err != nil {
		t.Fatalf("trySweepSelfAuthoredPR: %v", err)
	}
	if reason != autoMergeReasonClosedSuperseded || len(spy.calls) != 1 || updates != 0 || len(merged) != 0 {
		t.Fatalf("reason=%q calls=%v updates=%d merged=%v, want closed-superseded", reason, spy.calls, updates, merged)
	}

	// Kept: the label block still answers.
	spy.result = hgithub.HiveSupersededClose{Verdict: "keep", Reason: "not-superseded"}
	_, reason, err = c.trySweepSelfAuthoredPR(context.Background(), "widget", "acme", "widget", 15208, true)
	if err != nil || reason != autoMergeReasonLabelNeedsRebase {
		t.Fatalf("reason=%q err=%v, want %s", reason, err, autoMergeReasonLabelNeedsRebase)
	}
}

// servePRCommitsSigned answers GET /repos/{o}/{r}/pulls/{n}/commits with one
// signed-off branch commit, so a fixture's squash merge keeps a
// Signed-off-by instead of being refused as unsigned (hivecommons/hive#18203).
// It reports whether it served the request.
func servePRCommitsSigned(w http.ResponseWriter, r *http.Request, heads ...string) bool {
	if r.Method != http.MethodGet || !strings.Contains(r.URL.Path, "/pulls/") || !strings.HasSuffix(r.URL.Path, "/commits") {
		return false
	}
	head := ""
	if len(heads) > 0 {
		head = heads[0]
	}
	if head == "" {
		_, number, _ := strings.Cut(strings.TrimSuffix(r.URL.Path, "/commits"), "/pulls/")
		head = "sha" + number
	}
	json.NewEncoder(w).Encode([]map[string]any{{
		"sha": head,
		"commit": map[string]any{
			"message": "Fix\n\nSigned-off-by: hive[bot] <hive@example.com>",
			"author":  map[string]string{"email": "hive@example.com"},
		},
		"parents": []map[string]any{{"sha": "p"}},
	}})
	return true
}
