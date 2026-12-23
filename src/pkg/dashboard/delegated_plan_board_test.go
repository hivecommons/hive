package dashboard

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// The "Let hive decide" preview answers while GitHub does not: a click on an
// item the board lists gets a plan built from the board, which says so.

const (
	// The review-verdicts file measured on a hosted hive on 2026-12-23 held
	// about 8,000 aggregates; its board had about 150 open pull requests.
	verdictLookupAggregates = 8000
	verdictLookupRows       = 150
	// verdictLookupBound is generous for a loaded CI runner under -race;
	// normalizing every aggregate on every lookup takes far longer.
	verdictLookupBound = 5 * time.Second
	planBoardIssue     = 1000
)

func planBoardHeaders(prefetch bool) map[string]string {
	h := map[string]string{"X-Hive-Role": "owner", ownerRoleVerifiedHeader: "true"}
	if prefetch {
		h[delegatedPlanPrefetchHeader] = "1"
	}
	return h
}

func decodeDelegatedPlan(t *testing.T, w *httptest.ResponseRecorder) delegatedDecisionPlan {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s, want a preview", w.Code, w.Body.String())
	}
	var plan delegatedDecisionPlan
	if err := json.Unmarshal(w.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	return plan
}

// rateLimitPlanServer replaces srv's GitHub client with one whose every
// request is refused for the primary limit until reset.
func rateLimitPlanServer(t *testing.T, srv *Server, reset time.Time) {
	t.Helper()
	github.ResetRateLimitPacingForTest()
	t.Cleanup(github.ResetRateLimitPacingForTest)
	t.Cleanup(github.ResetRateLimitBudgetForTest)
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-RateLimit-Limit", "60")
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"message":"API rate limit exceeded for installation ID 1."}`)
	}))
	t.Cleanup(ghSrv.Close)
	srv.deps.GHClient = github.NewClient("token", "testorg", []string{"testrepo"}, slog.Default(), ghSrv.URL)
	srv.deps.GHClient.SetAppBotLogin("hive[bot]")
	srv.deps.GHClient.SetPRDetailTTLFunc(func() time.Duration { return 0 })
}

func TestDelegatedPlanRateLimitedIsBuiltFromTheBoard(t *testing.T) {
	reset := time.Now().Add(21 * time.Minute).Truncate(time.Second)
	srv := newPlanLatencyServer(t, &planLatencyForge{})
	rateLimitPlanServer(t, srv, reset)

	for _, tc := range []struct {
		name   string
		number int
		body   string
		kind   string
		title  string
		unread string
	}{
		{"pull request", 8, planLatencyBody, "pr", "Fix the widget", delegatedUnreadReviews},
		{"issue", planBoardIssue, `{"type":"issue","reason":"needs-decision"}`, "issue", "an issue", delegatedUnreadComments},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := postDelegatedPlan(t, srv, tc.number, "", tc.body, planBoardHeaders(false))
			plan := decodeDelegatedPlan(t, w)
			if planTiming(t, w) != delegatedPlanCacheBoard || plan.Source != delegatedPlanSourceBoard {
				t.Fatalf("timing=%q source=%q, want the board", w.Header().Get("Server-Timing"), plan.Source)
			}
			if plan.Type != tc.kind || plan.Title != tc.title || plan.Would == "" || plan.Summary == "" || plan.Writes {
				t.Fatalf("plan = %+v", plan)
			}
			// It says why, until when, and what it did not read.
			for _, want := range []string{"rate limit", "resets at " + reset.UTC().Format("15:04Z"), "Not read: ", tc.unread} {
				if !strings.Contains(plan.Unchecked, want) {
					t.Errorf("Unchecked = %q, want it to contain %q", plan.Unchecked, want)
				}
			}
			for _, alt := range plan.Alternatives {
				if alt.Action == decisionActionMergeNow || alt.Action == decisionActionQueueMerge {
					t.Errorf("a plan not read live offers the merge %q", alt.Action)
				}
			}
			if plan.MergeableAsIs {
				t.Error("a plan not read live says the PR is mergeable as it is")
			}
		})
	}

	// A prefetch keeps the failure, so the click that follows asks again; so
	// does an item the board does not list. Both say when the limit lifts.
	for name, w := range map[string]*httptest.ResponseRecorder{
		"prefetch":         postDelegatedPlan(t, srv, 8, "", planLatencyBody, planBoardHeaders(true)),
		"not on the board": postDelegatedPlan(t, srv, 77, "", `{"type":"pr"}`, planBoardHeaders(false)),
	} {
		if w.Code != http.StatusTooManyRequests || !strings.Contains(w.Body.String(), "resets at ") {
			t.Errorf("%s: code=%d body=%s, want 429 with the reset time", name, w.Code, w.Body.String())
		}
	}
}

// A live read slower than the preview budget: the click gets the board's plan
// inside the budget, the read goes on, and the next click gets its answer.
func TestDelegatedPlanSlowReadIsAnsweredFromTheBoard(t *testing.T) {
	forge := &planLatencyForge{}
	srv := newPlanLatencyServer(t, forge)
	srv.deps.Config.Decisions.Delegate.PreviewBudget = "60ms"
	release := forge.gate("/pulls/8/reviews")
	t.Cleanup(release)

	w := postDelegatedPlan(t, srv, 8, "", planLatencyBody, planBoardHeaders(false))
	plan := decodeDelegatedPlan(t, w)
	if plan.Source != delegatedPlanSourceBoard || !strings.Contains(plan.Unchecked, "had not finished within 60ms") {
		t.Fatalf("source=%q unchecked=%q", plan.Source, plan.Unchecked)
	}
	release()
	waitPlanFlights(t, srv)
	w = postDelegatedPlan(t, srv, 8, "", planLatencyBody, planBoardHeaders(false))
	if live := decodeDelegatedPlan(t, w); live.Source != "" || planTiming(t, w) != delegatedPlanCacheHit {
		t.Fatalf("after the read finished: source=%q timing=%q, want the live plan", live.Source, w.Header().Get("Server-Timing"))
	}
}

func TestDelegatedPlanSlowHintNamesOnlyARealRateLimit(t *testing.T) {
	until := time.Date(2026, 12, 23, 13, 30, 5, 0, time.UTC)
	plain := delegatedPlanSlowHint(0, until)
	if strings.Contains(plain, "rate limit") || !strings.Contains(plain, "13:30:05Z") || !strings.Contains(plain, "Retry") {
		t.Fatalf("hint = %q", plain)
	}
	paced := delegatedPlanSlowHint(4200*time.Millisecond, until)
	if !strings.Contains(paced, "rate limit") || !strings.Contains(paced, "about 5s") || !strings.Contains(paced, "13:30:05Z") {
		t.Fatalf("hint = %q", paced)
	}
}

// The preview takes the published tracker rows; the decision (maxAge 0) and a
// preview with nothing recent published build their own.
func TestDelegatedTrackerItemsUsesPublishedRows(t *testing.T) {
	srv := newPlanLatencyServer(t, &planLatencyForge{})
	now := time.Now().UTC()
	published := []StageTrackerItem{{Repo: "testorg/testrepo", Kind: "pr", Number: 4242}}
	srv.stageTrackerCacheMu.Lock()
	srv.stageTrackerCache.items, srv.stageTrackerCache.generatedAt = published, now.Add(-time.Minute)
	srv.stageTrackerCacheMu.Unlock()

	if got := srv.delegatedTrackerItems(srv.status, now, delegatedPlanBoardTTL); len(got) != 1 || got[0].Number != 4242 {
		t.Fatalf("recent rows were not used: %d items", len(got))
	}
	for name, maxAge := range map[string]time.Duration{"the decision": 0, "rows too old": 30 * time.Second} {
		if got := srv.delegatedTrackerItems(srv.status, now, maxAge); len(got) < 2 || got[0].Number == 4242 {
			t.Errorf("%s: %d items, want a tracker built from the board", name, len(got))
		}
	}
}

// A lookup normalizes the asked PR's aggregates only. On the measured sizes,
// normalizing all of them for each row held every preview of a PR for about
// 30 seconds.
func TestStageTrackerVerdictLookupCostDoesNotGrowWithOtherPRs(t *testing.T) {
	prose := strings.Repeat("the change reads well and keeps the existing behaviour. ", 60)
	at := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	art := &review.Artifact{}
	for i := 0; i < verdictLookupAggregates; i++ {
		art.Items = append(art.Items, review.Aggregate{
			Repo: "o/r", Number: i + 1, HeadSHA: fmt.Sprintf("%040x", i+1), RecordedAt: at,
			Verdict: review.VerdictChangesRequested, FixCycle: true, Reasons: []string{prose},
		})
	}
	// A newer verdict on the same head wins, whatever its position.
	newer := art.Items[4]
	newer.RecordedAt, newer.Reasons = at.Add(time.Hour), []string{"newer"}
	art.Items = append(art.Items, newer)

	start := time.Now()
	lookup := stageTrackerDecisionVerdictLookup(art)
	for n := 1; n <= verdictLookupRows; n++ {
		if a, ok := lookup("O/R", n, fmt.Sprintf("%040x", n), false); !ok || a.Number != n {
			t.Fatalf("PR %d: found=%v number=%d", n, ok, a.Number)
		}
		if _, ok := lookup("other/repo", n, fmt.Sprintf("%040x", n), true); ok {
			t.Fatalf("PR %d matched another repository's verdict", n)
		}
	}
	if took := time.Since(start); took > verdictLookupBound {
		t.Fatalf("%d rows over %d aggregates took %v", verdictLookupRows, verdictLookupAggregates, took)
	}
	if a, _ := lookup("o/r", 5, fmt.Sprintf("%040x", 5), false); len(a.Reasons) != 1 || a.Reasons[0] != "newer" {
		t.Fatalf("PR 5 = %+v, want the newest aggregate", a.Reasons)
	}
}
