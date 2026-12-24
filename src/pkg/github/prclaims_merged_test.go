package github

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// mergedClaimServer stands up a fake GitHub API for one repo that serves
// different PR lists for the open scan (state=open) and the merged settle
// scan (state=closed), so tests can exercise both halves of FetchClaims
// (kubestellar/hive#6867).
func mergedClaimServer(t *testing.T, open, closed []map[string]any) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("state") == "closed" {
			_ = json.NewEncoder(w).Encode(closed)
			return
		}
		_ = json.NewEncoder(w).Encode(open)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// mergedPR builds a closed PR fixture. A zero mergedAt yields a
// closed-without-merge PR.
func mergedPR(number int, author, title, body string, mergedAt, updatedAt time.Time) map[string]any {
	m := map[string]any{
		"number":     number,
		"title":      title,
		"body":       body,
		"state":      "closed",
		"head":       map[string]any{"ref": fmt.Sprintf("merged-pr%dhead", number), "sha": fmt.Sprintf("merged-head-%d", number)},
		"user":       map[string]any{"login": author},
		"html_url":   fmt.Sprintf("https://github.com/torch-spyre/spyre-inference/pull/%d", number),
		"updated_at": updatedAt.Format(time.RFC3339),
	}
	if !mergedAt.IsZero() {
		m["merged_at"] = mergedAt.Format(time.RFC3339)
		m["merged_by"] = map[string]any{"login": author}
	}
	return m
}

// TestFetchClaimsMergedPRs pins the merged-PR settle scan (#6867): a PR that
// merged within mergedClaimScanWindow still claims its issue — marked MergedPR
// and anchored at the merge — while a closed-without-merge PR and a PR merged
// before the window claim nothing.
func TestFetchClaimsMergedPRs(t *testing.T) {
	now := time.Now()
	recent := now.Add(-2 * time.Hour)
	ancient := now.Add(-mergedClaimScanWindow - 24*time.Hour)

	tests := []struct {
		name          string
		closed        []map[string]any
		wantIssues    []int
		wantReference []bool
	}{
		{
			name: "merged PR with closing keyword claims its issue",
			closed: []map[string]any{
				mergedPR(500, "kubestellar-hive[bot]", "fix it", "Fixes #300", recent, recent),
			},
			wantIssues:    []int{300},
			wantReference: []bool{false},
		},
		{
			name: "merged PR with non-closing Refs claims weakly",
			closed: []map[string]any{
				mergedPR(501, "kubestellar-hive[bot]", "part one", "Refs #301", recent, recent),
			},
			wantIssues:    []int{301},
			wantReference: []bool{true},
		},
		{
			name: "closed-without-merge PR claims nothing",
			closed: []map[string]any{
				mergedPR(502, "kubestellar-hive[bot]", "abandoned", "Fixes #302", time.Time{}, recent),
			},
			wantIssues: nil,
		},
		{
			name: "PR merged before the window claims nothing even when updated recently",
			closed: []map[string]any{
				mergedPR(503, "kubestellar-hive[bot]", "old fix", "Fixes #303", ancient, recent),
			},
			wantIssues: nil,
		},
		{
			name: "scan stops at the first PR updated before the window",
			closed: []map[string]any{
				mergedPR(504, "kubestellar-hive[bot]", "stale", "Fixes #304", ancient, ancient),
				// Sorted by updated desc, everything after the cutoff PR is
				// older still — this entry must never be reached.
				mergedPR(505, "kubestellar-hive[bot]", "unreachable", "Fixes #305", recent, ancient),
			},
			wantIssues: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := mergedClaimServer(t, nil, tt.closed)
			c := NewClientForTest(srv.URL, "torch-spyre", []string{"spyre-inference"}, testLogger())

			claims, err := c.FetchClaims(context.Background(), HiveIdentity{AppLogin: "kubestellar-hive[bot]"})
			if err != nil {
				t.Fatalf("FetchClaims: %v", err)
			}
			if len(claims) != len(tt.wantIssues) {
				t.Fatalf("got %+v, want issues %v", claims, tt.wantIssues)
			}
			for i, want := range tt.wantIssues {
				if claims[i].Issue != want {
					t.Errorf("claim[%d].Issue = %d, want %d", i, claims[i].Issue, want)
				}
				if !claims[i].MergedPR {
					t.Errorf("claim[%d].MergedPR = false, want true", i)
				}
				if claims[i].MergedAt.IsZero() {
					t.Errorf("claim[%d].MergedAt is zero", i)
				}
				if claims[i].PRState != PRStateMerged || claims[i].PRHead == "" {
					t.Errorf("claim[%d] missing merged PR state/head: %+v", i, claims[i])
				}
				if !claims[i].FirstObservedAt.Equal(claims[i].MergedAt) {
					t.Errorf("claim[%d].FirstObservedAt = %v, want the merge time %v — the weak deferral window must anchor at the merge",
						i, claims[i].FirstObservedAt, claims[i].MergedAt)
				}
				if i < len(tt.wantReference) && claims[i].Reference != tt.wantReference[i] {
					t.Errorf("claim[%d].Reference = %v, want %v", i, claims[i].Reference, tt.wantReference[i])
				}
			}
		})
	}
}

// TestFetchClaimsMergedAndOpenTogether pins that the two scans compose: the
// open scan's claims are unchanged by the merged scan running after it.
func TestFetchClaimsMergedAndOpenTogether(t *testing.T) {
	now := time.Now()
	srv := mergedClaimServer(t,
		[]map[string]any{pr(423, "kubestellar-hive[bot]", "wip", "Fixes #100")},
		[]map[string]any{mergedPR(500, "kubestellar-hive[bot]", "done", "Fixes #200", now.Add(-time.Hour), now.Add(-time.Hour))},
	)
	c := NewClientForTest(srv.URL, "torch-spyre", []string{"spyre-inference"}, testLogger())

	claims, err := c.FetchClaims(context.Background(), HiveIdentity{AppLogin: "kubestellar-hive[bot]"})
	if err != nil {
		t.Fatalf("FetchClaims: %v", err)
	}
	if len(claims) != 2 {
		t.Fatalf("got %d claims (%+v), want 2", len(claims), claims)
	}
	if claims[0].Issue != 100 || claims[0].MergedPR {
		t.Errorf("open claim = %+v, want issue 100 with MergedPR=false", claims[0])
	}
	if claims[1].Issue != 200 || !claims[1].MergedPR {
		t.Errorf("merged claim = %+v, want issue 200 with MergedPR=true", claims[1])
	}
}

// TestClaimRankOpenBeatsMergedWithinTier pins the #6867 precedence extension:
// within an evidential tier an open PR outranks a merged one (the live signal
// with a working red+stale valve wins), while across tiers evidence still wins
// — a merged closing keyword outranks an open non-closing reference.
func TestClaimRankOpenBeatsMergedWithinTier(t *testing.T) {
	openStrong := IssueClaim{}
	mergedStrong := IssueClaim{MergedPR: true}
	openWeakRef := IssueClaim{Reference: true}

	if claimRank(openStrong) <= claimRank(mergedStrong) {
		t.Errorf("open strong (%d) must outrank merged strong (%d)",
			claimRank(openStrong), claimRank(mergedStrong))
	}
	if claimRank(mergedStrong) <= claimRank(openWeakRef) {
		t.Errorf("merged strong (%d) must outrank open weak reference (%d) — a settled issue must not be re-offered because a follow-up references it",
			claimRank(mergedStrong), claimRank(openWeakRef))
	}
}

// TestClaimRankMergedReferenceBelowEveryOpenClaim: a merged `Refs #N` never
// said the issue was done, and the contribute queue releases it (#7061), so it
// must not shadow an open PR of any grade. The case that mattered: a merged
// hive-authored `Refs #N` used to outrank a person's open `Refs #N` PR.
func TestClaimRankMergedReferenceBelowEveryOpenClaim(t *testing.T) {
	open := map[string]IssueClaim{
		"hive closing":     {},
		"person closing":   {ExternalAuthor: true},
		"hive reference":   {Reference: true},
		"person reference": {Reference: true, ExternalAuthor: true},
	}
	merged := map[string]IssueClaim{
		"hive reference":   {Reference: true, MergedPR: true},
		"person reference": {Reference: true, MergedPR: true, ExternalAuthor: true},
	}
	for on, o := range open {
		for mn, m := range merged {
			if claimRank(o) <= claimRank(m) {
				t.Errorf("open %s (%d) must outrank merged %s (%d)", on, claimRank(o), mn, claimRank(m))
			}
		}
	}
	if claimRank(merged["hive reference"]) <= claimRank(merged["person reference"]) {
		t.Errorf("merged hive reference (%d) must still outrank merged person reference (%d)",
			claimRank(merged["hive reference"]), claimRank(merged["person reference"]))
	}

	// Through the ledger, in both scan orders.
	hiveMerged := IssueClaim{Repo: "o/r", Issue: 7, PRNumber: 10, PRRepo: "o/r", Reference: true, MergedPR: true, ObservedAt: time.Now()}
	personOpen := IssueClaim{Repo: "o/r", Issue: 7, PRNumber: 11, PRRepo: "o/r", Reference: true, ExternalAuthor: true, ObservedAt: time.Now()}
	for _, live := range [][]IssueClaim{{hiveMerged, personOpen}, {personOpen, hiveMerged}} {
		l := NewClaimLedger(t.TempDir()+"/l.json", testLogger())
		l.Reconcile(live, true)
		got, ok := l.Lookup("o/r", 7)
		if !ok || got.PRNumber != 11 {
			t.Errorf("Lookup after %d,%d = %+v (ok=%v), want the open PR #11", live[0].PRNumber, live[1].PRNumber, got, ok)
		}
	}
}

// TestFilterClaimedIssuesMergedClaims pins the agent-side consumption of
// merged claims (#6867/#7061): a merged strong claim suppresses and never takes
// the red+stale release valve (the PR is merged — check state is meaningless),
// while a merged weak claim is released with merged-PR context instead of being
// parked on the 72h timer and later re-offered unchanged.
func TestFilterClaimedIssuesMergedClaims(t *testing.T) {
	mkResult := func() *ActionableResult {
		r := &ActionableResult{}
		r.Issues.Items = []Issue{{Repo: "spyre-inference", Number: 300, Title: "settled"}}
		r.Issues.Count = 1
		return r
	}
	alwaysRedStale := func(string, int) bool { return true }

	t.Run("merged strong claim stays actionable pending confirmation", func(t *testing.T) {
		ledger := NewClaimLedger("", testLogger())
		ledger.Reconcile([]IssueClaim{{
			Repo: "spyre-inference", Issue: 300, PRNumber: 500,
			MergedPR: true, MergedAt: time.Now().Add(-time.Hour),
			ObservedAt: time.Now(), FirstObservedAt: time.Now().Add(-time.Hour),
		}}, true)
		result := mkResult()
		if got := FilterClaimedIssues(result, ledger, alwaysRedStale, testLogger()); got != 0 {
			t.Fatalf("suppressed = %d, want 0", got)
		}
		if len(result.Issues.Items) != 1 || !issueHasLabel(result.Issues.Items[0].Labels, LikelyDoneLabel) {
			t.Errorf("issue not kept with likely-done label: %+v", result.Issues.Items)
		}
	})

	t.Run("merged reference-only claim releases immediately with context", func(t *testing.T) {
		mergedAt := time.Now().Add(-time.Hour)
		ledger := NewClaimLedger("", testLogger())
		ledger.Reconcile([]IssueClaim{{
			Repo: "spyre-inference", Issue: 300, PRNumber: 501, Reference: true,
			PRRepo: "spyre-inference", PRURL: "https://github.com/torch-spyre/spyre-inference/pull/501",
			MergedPR: true, MergedAt: mergedAt,
			ObservedAt: time.Now(), FirstObservedAt: mergedAt,
		}}, true)
		result := mkResult()
		if got := FilterClaimedIssues(result, ledger, alwaysRedStale, testLogger()); got != 0 {
			t.Fatalf("suppressed = %d, want 0 — a merged Refs claim must not stay on the weak timer", got)
		}
		if len(result.Issues.Items) != 1 {
			t.Fatalf("issue should be actionable with context, got %+v", result.Issues.Items)
		}
		ctx := result.Issues.Items[0].ClaimContext
		if ctx == nil {
			t.Fatal("merged weak claim was released without merged-PR context")
		}
		if ctx.PRNumber != 501 || ctx.PRRepo != "spyre-inference" || !ctx.Reference || !ctx.MergedPR {
			t.Fatalf("claim context = %+v, want merged reference PR #501", ctx)
		}
		if ctx.Decision != "merged_pr_needs_verification" {
			t.Fatalf("decision = %q, want merged_pr_needs_verification", ctx.Decision)
		}
	})

	t.Run("merged weak claim past the old window still carries context", func(t *testing.T) {
		mergedAt := time.Now().Add(-weakClaimDeferWindow - time.Hour)
		ledger := NewClaimLedger("", testLogger())
		ledger.Reconcile([]IssueClaim{{
			Repo: "spyre-inference", Issue: 300, PRNumber: 501, Reference: true,
			PRRepo: "spyre-inference", PRURL: "https://github.com/torch-spyre/spyre-inference/pull/501",
			MergedPR: true, MergedAt: mergedAt,
			ObservedAt: time.Now(), FirstObservedAt: mergedAt,
		}}, true)
		result := mkResult()
		if got := FilterClaimedIssues(result, ledger, nil, testLogger()); got != 0 {
			t.Fatalf("suppressed = %d, want 0 — a merged Refs must not re-enter unchanged past the old window", got)
		}
		if len(result.Issues.Items) != 1 || result.Issues.Items[0].ClaimContext == nil {
			t.Fatalf("issue should be actionable with merged context, got %+v", result.Issues.Items)
		}
	})

	t.Run("merged external-author claim releases with context", func(t *testing.T) {
		mergedAt := time.Now().Add(-time.Hour)
		ledger := NewClaimLedger("", testLogger())
		ledger.Reconcile([]IssueClaim{{
			Repo: "spyre-inference", Issue: 300, PRNumber: 777,
			PRRepo: "spyre-inference", PRAuthor: "outside-dev",
			ExternalAuthor: true, MergedPR: true, MergedAt: mergedAt,
			ObservedAt: time.Now(), FirstObservedAt: mergedAt,
		}}, true)
		result := mkResult()
		if got := FilterClaimedIssues(result, ledger, nil, testLogger()); got != 0 {
			t.Fatalf("suppressed = %d, want 0 for merged external weak claim", got)
		}
		ctx := result.Issues.Items[0].ClaimContext
		if ctx == nil || !ctx.ExternalAuthor || ctx.PRNumber != 777 {
			t.Fatalf("claim context = %+v, want external merged PR #777", ctx)
		}
	})

	t.Run("repeated evaluation is idempotent", func(t *testing.T) {
		mergedAt := time.Now().Add(-time.Hour)
		ledger := NewClaimLedger("", testLogger())
		ledger.Reconcile([]IssueClaim{{
			Repo: "spyre-inference", Issue: 300, PRNumber: 501, Reference: true,
			PRRepo: "spyre-inference", PRURL: "https://github.com/torch-spyre/spyre-inference/pull/501",
			MergedPR: true, MergedAt: mergedAt,
			ObservedAt: time.Now(), FirstObservedAt: mergedAt,
		}}, true)
		for i := 0; i < 2; i++ {
			result := mkResult()
			if got := FilterClaimedIssues(result, ledger, nil, testLogger()); got != 0 {
				t.Fatalf("pass %d suppressed = %d, want 0", i+1, got)
			}
			if len(result.Issues.Items) != 1 || result.Issues.Items[0].ClaimContext == nil {
				t.Fatalf("pass %d released without exactly one contextual issue: %+v", i+1, result.Issues.Items)
			}
		}
	})
}

func TestFilterClaimedIssuesMergedClaimsAreNeverSuppressedByLabels(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	mkResult := func(labels ...string) *ActionableResult {
		return &ActionableResult{Issues: IssueResult{
			Items: []Issue{{Repo: "spyre-inference", Number: 300, Title: "settled", Labels: labels}},
			Count: 1,
		}}
	}
	mkLedger := func() *ClaimLedger {
		ledger := NewClaimLedger(filepath.Join(t.TempDir(), "ledger.json"), testLogger())
		ledger.SetClock(func() time.Time { return now })
		ledger.Reconcile([]IssueClaim{{
			Repo: "spyre-inference", Issue: 300, PRNumber: 501,
			PRRepo: "spyre-inference", PRURL: "https://github.com/torch-spyre/spyre-inference/pull/501",
			PRAuthor: "clubanderson", PRState: PRStateMerged, PRHead: "head-a",
			Reference: true, MergedPR: true, MergedAt: now.Add(-time.Hour),
			ObservedAt: now, FirstObservedAt: now.Add(-time.Hour),
		}}, true)
		return ledger
	}

	// hive/likely-done and hive/covered-by-pr are written by SyncIssuePRClaimLabels,
	// not by an agent, so they must never count as a verification outcome: an
	// open issue behind a merged PR stays listed until an agent closes it or
	// labels it hive/verified-open.
	for _, labels := range [][]string{nil, {LikelyDoneLabel}, {CoveredByPRLabel}, {LikelyDoneLabel, CoveredByPRLabel}} {
		ledger := mkLedger()
		for kick := 0; kick < 3; kick++ {
			result := mkResult(labels...)
			if got := FilterClaimedIssues(result, ledger, nil, testLogger()); got != 0 {
				t.Fatalf("labels=%v kick %d: suppressed = %d, want 0", labels, kick, got)
			}
			if len(result.Issues.Items) != 1 || result.Issues.Items[0].ClaimContext == nil || !result.Issues.Items[0].ClaimContext.MergedPR {
				t.Fatalf("labels=%v kick %d: merged claim should stay listed with context: %+v", labels, kick, result.Issues.Items)
			}
		}
	}

	// hive/verified-open is the agent's outcome that work remains: the issue
	// stays actionable (the kick renders "implement the rest") and the automatic
	// likely-done label is dropped from the rendered labels.
	ledger := mkLedger()
	result := mkResult(VerifiedOpenLabel, LikelyDoneLabel)
	if got := FilterClaimedIssues(result, ledger, nil, testLogger()); got != 0 {
		t.Fatalf("verified-open suppressed = %d, want 0", got)
	}
	if len(result.Issues.Items) != 1 {
		t.Fatalf("verified-open issue must remain actionable, got %+v", result.Issues.Items)
	}
	got := result.Issues.Items[0]
	if !issueHasLabel(got.Labels, VerifiedOpenLabel) || issueHasLabel(got.Labels, LikelyDoneLabel) {
		t.Fatalf("verified-open issue labels = %v, want verified-open kept and likely-done removed", got.Labels)
	}
	if got.ClaimContext == nil || !got.ClaimContext.MergedPR {
		t.Fatalf("verified-open issue must keep merged claim context, got %+v", got.ClaimContext)
	}
}

func TestFilterClaimedIssuesParksUnansweredReleaseOwnerStep(t *testing.T) {
	stepBody := issueOwnerStepBody("Remaining step: cut the release.", true, testReleaseStep())
	accepted := func(decision string) map[string]any {
		return map[string]any{
			"body": unparkReplyMarkerPrefix + "7 -->\n" + renderUnparkAcceptedReply("owner", decision, []string{issueNeedsDecisionLabel}),
			"user": map[string]any{"login": "hive[bot]"},
		}
	}
	hiveStep := map[string]any{"body": stepBody, "user": map[string]any{"login": "hive[bot]"}}

	tests := []struct {
		name          string
		body          string
		comments      []map[string]any
		parkingLabels []string
		wantPark      bool
		wantNoFetch   bool
	}{
		{name: "unanswered body step", body: stepBody, parkingLabels: []string{issueNeedsDecisionLabel}, wantPark: true},
		{name: "unanswered comment step", body: "issue body", comments: []map[string]any{hiveStep}, parkingLabels: []string{issueNeedsDecisionLabel}, wantPark: true},
		{name: "removed parking label restores prior behavior", body: stepBody, wantNoFetch: true},
		{name: "untyped owner step keeps prior behavior", body: "issue body", comments: []map[string]any{{
			"body": ownerStepCommentBody("Owner changes settings.", true),
			"user": map[string]any{"login": "hive[bot]"},
		}}, parkingLabels: []string{issueNeedsDecisionLabel}},
		{name: "done answers step", body: "issue body", comments: []map[string]any{hiveStep, accepted(unparkDoneDecision)}, parkingLabels: []string{issueNeedsDecisionLabel}},
		{name: "decision answers step", body: "issue body", comments: []map[string]any{hiveStep, accepted("release a different tag")}, parkingLabels: []string{issueNeedsDecisionLabel}},
		{name: "approve answers step", body: "issue body", comments: []map[string]any{hiveStep, accepted("go with the recommendation")}, parkingLabels: []string{issueNeedsDecisionLabel}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var commentFetches atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/repos/o/r/issues/300/comments" {
					http.NotFound(w, r)
					return
				}
				commentFetches.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(tt.comments)
			}))
			t.Cleanup(srv.Close)
			client := NewClientForTest(srv.URL, "o", []string{"r"}, testLogger())
			client.SetAppBotLogin("hive[bot]")

			now := time.Now().UTC().Truncate(time.Second)
			ledger := NewClaimLedger(filepath.Join(t.TempDir(), "ledger.json"), testLogger())
			ledger.Reconcile([]IssueClaim{{
				Repo: "o/r", Issue: 300, PRNumber: 501, PRRepo: "o/r",
				Reference: true, MergedPR: true, MergedAt: now.Add(-time.Hour),
				ObservedAt: now, FirstObservedAt: now.Add(-time.Hour),
			}}, true)
			labels := append([]string{VerifiedOpenLabel}, tt.parkingLabels...)
			result := &ActionableResult{Issues: IssueResult{
				Items: []Issue{{Repo: "o/r", Number: 300, Author: "hive[bot]", Body: tt.body, Labels: labels}},
				Count: 1,
			}}

			pending := pendingReleaseOwnerSteps(context.Background(), client, result, ledger, testLogger())
			_, parked := pending[claimKey("o/r", 300)]
			if parked != tt.wantPark {
				t.Fatalf("pending release park = %v, want %v", parked, tt.wantPark)
			}
			if tt.wantNoFetch && commentFetches.Load() != 0 {
				t.Fatalf("unparked issue must not fetch comments: got %d fetches", commentFetches.Load())
			}
			suppressed := filterClaimedIssues(result, ledger, nil, pending, testLogger())
			if tt.wantPark {
				if suppressed != 1 || len(result.Issues.Items) != 0 {
					t.Fatalf("unanswered release step must stay out of lanes: suppressed=%d items=%+v", suppressed, result.Issues.Items)
				}
				return
			}
			if suppressed != 0 || len(result.Issues.Items) != 1 {
				t.Fatalf("answered or non-release step must restore prior behavior: suppressed=%d items=%+v", suppressed, result.Issues.Items)
			}
		})
	}
}

func TestFilterClaimedIssuesOpenExternalClaims(t *testing.T) {
	now := time.Now()
	mk := func() (*ActionableResult, *ClaimLedger) {
		result := &ActionableResult{Issues: IssueResult{
			Items: []Issue{{Repo: "spyre-inference", Number: 300, Title: "covered"}},
			Count: 1,
		}}
		ledger := NewClaimLedger(filepath.Join(t.TempDir(), "ledger.json"), testLogger())
		ledger.Reconcile([]IssueClaim{{
			Repo: "spyre-inference", Issue: 300, PRNumber: 777,
			PRRepo: "spyre-inference", PRURL: "https://github.com/torch-spyre/spyre-inference/pull/777",
			PRAuthor: "outside-dev", PRState: PRStateOpen, PRHead: "open-head",
			ExternalAuthor: true, ObservedAt: now, FirstObservedAt: now,
		}}, true)
		return result, ledger
	}

	t.Run("not red-stale suppresses", func(t *testing.T) {
		result, ledger := mk()
		if got := FilterClaimedIssues(result, ledger, nil, testLogger()); got != 1 {
			t.Fatalf("suppressed = %d, want 1", got)
		}
		if len(result.Issues.Items) != 0 {
			t.Fatalf("open external claim should be removed from kicks, got %+v", result.Issues.Items)
		}
	})

	t.Run("red-stale release valve keeps it actionable", func(t *testing.T) {
		result, ledger := mk()
		redStale := func(repo string, pr int) bool { return repo == "spyre-inference" && pr == 777 }
		if got := FilterClaimedIssues(result, ledger, redStale, testLogger()); got != 0 {
			t.Fatalf("suppressed = %d, want 0", got)
		}
		if len(result.Issues.Items) != 1 {
			t.Fatalf("red-stale external claim should remain actionable, got %+v", result.Issues.Items)
		}
	})
}

func TestFilterClaimedIssuesReferenceClaimStillHonorsRedStale(t *testing.T) {
	now := time.Now()
	ledger := NewClaimLedger(filepath.Join(t.TempDir(), "ledger.json"), testLogger())
	ledger.Reconcile([]IssueClaim{{
		Repo: "spyre-inference", Issue: 300, PRNumber: 778,
		PRRepo: "spyre-inference", PRURL: "https://github.com/torch-spyre/spyre-inference/pull/778",
		PRAuthor: "clubanderson", PRState: PRStateOpen, PRHead: "stale-head",
		Reference: true, ObservedAt: now, FirstObservedAt: now,
	}}, true)
	result := &ActionableResult{Issues: IssueResult{
		Items: []Issue{{Repo: "spyre-inference", Number: 300, Title: "covered"}},
		Count: 1,
	}}
	redStale := func(repo string, pr int) bool { return repo == "spyre-inference" && pr == 778 }
	if got := FilterClaimedIssues(result, ledger, redStale, testLogger()); got != 0 {
		t.Fatalf("suppressed = %d, want 0", got)
	}
	if len(result.Issues.Items) != 1 {
		t.Fatalf("red-stale reference claim should remain actionable, got %+v", result.Issues.Items)
	}
}

// TestClaimScanTimeoutLoggedOncePerRepo pins that a deadline/cancel on the
// open-PR (#20976) and merged-PR (#16244) claim scans is classified as
// transient (Info, not Warn) and logged once per scan and repo until that scan
// succeeds.
func TestClaimScanTimeoutLoggedOncePerRepo(t *testing.T) {
	srv := mergedClaimServer(t, nil, nil)
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	c := NewClientForTest(srv.URL, "torch-spyre", []string{"spyre-inference"}, logger)
	identity := HiveIdentity{AppLogin: "kubestellar-hive[bot]"}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for i := 0; i < 3; i++ {
		if _, err := c.FetchClaims(ctx, identity); err == nil {
			t.Fatal("FetchClaims: want error from cancelled context")
		}
	}
	out := buf.String()
	for _, scan := range []string{"pr-claim", "merged-pr-claim"} {
		if strings.Contains(out, "level=WARN msg=\""+scan+" scan failed") {
			t.Errorf("transient %s error logged as WARN:\n%s", scan, out)
		}
		if n := strings.Count(out, "msg=\""+scan+" scan timed out (transient)"); n != 1 {
			t.Errorf("transient %s message logged %d times, want 1:\n%s", scan, n, out)
		}
	}

	if _, err := c.FetchClaims(context.Background(), identity); err != nil {
		t.Fatalf("FetchClaims: %v", err)
	}
	buf.Reset()
	cancel2Ctx, cancel2 := context.WithCancel(context.Background())
	cancel2()
	_, _ = c.FetchClaims(cancel2Ctx, identity)
	for _, scan := range []string{"pr-claim", "merged-pr-claim"} {
		if !strings.Contains(buf.String(), "msg=\""+scan+" scan timed out (transient)") {
			t.Errorf("transient %s message not re-logged after a successful scan:\n%s", scan, buf.String())
		}
	}
}

// TestClaimScanNetworkFailureLoggedOncePerRepo pins that a claim scan which
// cannot reach GitHub at all (here: connection refused, the same class as the
// DNS "no such host" failure in hivecommons/hive#22832) is transient: Info,
// not Warn, once per scan and repo, so it never crosses the self-report
// repeat threshold as unclassified_error_repeated.
func TestClaimScanNetworkFailureLoggedOncePerRepo(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close() // nothing listens there now: every request is refused

	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	c := NewClientForTest(url, "torch-spyre", []string{"spyre-inference"}, logger)
	identity := HiveIdentity{AppLogin: "kubestellar-hive[bot]"}

	for i := 0; i < 3; i++ {
		if _, err := c.FetchClaims(context.Background(), identity); err == nil {
			t.Fatal("FetchClaims: want error from unreachable server")
		}
	}
	out := buf.String()
	for _, scan := range []string{"pr-claim", "merged-pr-claim"} {
		if strings.Contains(out, "level=WARN msg=\""+scan+" scan failed") {
			t.Errorf("network-level %s failure logged as WARN:\n%s", scan, out)
		}
		if n := strings.Count(out, "msg=\""+scan+" scan could not reach GitHub (transient)"); n != 1 {
			t.Errorf("network-level %s message logged %d times, want 1:\n%s", scan, n, out)
		}
	}
}

// TestClaimScanNoRouteLoggedOncePerRepo pins hivecommons/hive#26568: a claim
// scan whose dial fails with "no route to host" is the same transient network
// condition, logged at Info once per scan and repo.
func TestClaimScanNoRouteLoggedOncePerRepo(t *testing.T) {
	var buf bytes.Buffer
	c := &Client{logger: slog.New(slog.NewTextHandler(&buf, nil))}
	err := fmt.Errorf("listing pulls: %w", reachDialErr(syscall.EHOSTUNREACH))
	scans := []string{"pr-claim", "merged-pr-claim"}
	for i := 0; i < 3; i++ {
		for _, scan := range scans {
			c.logClaimScanFailure(scan, "livewell", err)
		}
	}
	out := buf.String()
	if strings.Contains(out, "level=WARN") {
		t.Errorf("no-route claim scan failure logged as WARN:\n%s", out)
	}
	for _, scan := range scans {
		if n := strings.Count(out, "msg=\""+scan+" scan could not reach GitHub (transient)"); n != 1 {
			t.Errorf("no-route %s message logged %d times, want 1:\n%s", scan, n, out)
		}
	}
}

// TestClaimScanNonNetworkFailureStaysWarn pins that an API-level failure (a
// 422 from GitHub, not a network failure) is still a reportable Warn.
func TestClaimScanNonNetworkFailureStaysWarn(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"boom"}`, http.StatusUnprocessableEntity)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	c := NewClientForTest(srv.URL, "torch-spyre", []string{"spyre-inference"}, logger)
	if _, err := c.FetchClaims(context.Background(), HiveIdentity{AppLogin: "kubestellar-hive[bot]"}); err == nil {
		t.Fatal("FetchClaims: want error from failing server")
	}
	if !strings.Contains(buf.String(), "level=WARN msg=\"merged-pr-claim scan failed for repo\"") {
		t.Errorf("non-network merged-pr-claim failure not logged as WARN:\n%s", buf.String())
	}
}
