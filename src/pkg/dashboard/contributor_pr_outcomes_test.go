package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// TestContributorPROutcomesOutsideQueueAndReverts is the regression test for
// hivecommons/hive#24054: a merged PR by a registered contributor with no
// claim and no run counts in that contributor's totals, carries setup
// "outside the queue", counts in its 14-day revert rate (eligible once 14 days
// old, reverted when a revert merged within 14 days), and counts in its
// outside-the-queue share.
func TestContributorPROutcomesOutsideQueueAndReverts(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	oldMerge := now.Add(-20 * 24 * time.Hour)
	youngMerge := now.Add(-3 * 24 * time.Hour)

	prs := []ghpkg.PullRequest{
		// Old outside-queue PR by repires, reverted 2 days after merge.
		{
			Repo:         "org/repo",
			Number:       101,
			Title:        "outside work reverted",
			Author:       "repires",
			OutsideQueue: true,
			State:        "closed",
			CreatedAt:    oldMerge.Add(-time.Hour),
			MergedAt:     oldMerge,
		},
		// Revert PR merged within 14 days (also outside queue, older than 14d).
		{
			Repo:         "org/repo",
			Number:       102,
			Title:        `Revert "outside work reverted"`,
			Author:       "repires",
			OutsideQueue: true,
			State:        "closed",
			Reverts:      "#101",
			CreatedAt:    oldMerge.Add(24 * time.Hour),
			MergedAt:     oldMerge.Add(48 * time.Hour),
		},
		// Young outside-queue PR (< 14 days old): counts in totals and
		// outside-queue share, stays out of the 14-day revert denominator.
		{
			Repo:         "org/repo",
			Number:       103,
			Title:        "recent outside work",
			Author:       "repires",
			OutsideQueue: true,
			State:        "closed",
			CreatedAt:    youngMerge.Add(-time.Hour),
			MergedAt:     youngMerge,
		},
		// Closed unmerged outside-queue PR by repires.
		{
			Repo:         "org/repo",
			Number:       104,
			Title:        "abandoned outside work",
			Author:       "repires",
			OutsideQueue: true,
			State:        "closed",
			CreatedAt:    youngMerge.Add(-2 * time.Hour),
			ClosedAt:     youngMerge,
		},
		// In-queue contributor PR by alice with a verified run.
		{
			Repo:           "org/repo",
			Number:         201,
			Title:          "queued work",
			Author:         "alice",
			HiveAttributed: true,
			HiveModel:      "claude-opus-5.5",
			HiveBackend:    "claude",
			State:          "closed",
			CreatedAt:      oldMerge.Add(-time.Hour),
			MergedAt:       oldMerge,
		},
		// Bot-authored hive PR: must not appear as a contributor row.
		{
			Repo:           "org/repo",
			Number:         301,
			Title:          "hive bot work",
			Author:         "hivecommons-hive[bot]",
			AuthorNonHuman: true,
			HiveAttributed: true,
			HiveModel:      "claude-opus-5.5",
			State:          "closed",
			CreatedAt:      oldMerge.Add(-time.Hour),
			MergedAt:       oldMerge,
		},
	}
	runs := []TaskRunRecord{
		{
			TS:         oldMerge.Add(-30 * time.Minute).Format(time.RFC3339),
			Username:   "alice",
			Backend:    "claude",
			Model:      "claude-opus-5.5",
			Outcome:    outcomeCompleted,
			PRVerified: true,
			PRURL:      "https://github.com/org/repo/pull/201",
		},
	}

	resp := aggregateContributorPROutcomes(prs, runs, "all", now)
	if resp.TotalPRs != 5 || resp.OutsideQueuePRs != 4 || !revertApprox(resp.OutsideQueueShare, 0.8) {
		t.Fatalf("totals = %d / %d / %v, want 5 / 4 / 0.8", resp.TotalPRs, resp.OutsideQueuePRs, resp.OutsideQueueShare)
	}
	if len(resp.Contributors) != 2 {
		t.Fatalf("contributors = %+v, want 2 rows (repires, alice)", resp.Contributors)
	}
	rep := resp.Contributors[0]
	if rep.Contributor != "repires" {
		t.Fatalf("top contributor = %q, want repires", rep.Contributor)
	}
	if rep.PRs != 4 || rep.Merged != 3 || rep.ClosedUnmerged != 1 || rep.Open != 0 {
		t.Fatalf("repires counts = %+v, want 4 PRs (3 merged, 1 closed_unmerged, 0 open)", rep)
	}
	if rep.OutsideQueuePRs != 4 || !revertApprox(rep.OutsideQueueShare, 1.0) {
		t.Fatalf("repires outside-queue = %d/%v, want 4/1.0", rep.OutsideQueuePRs, rep.OutsideQueueShare)
	}
	if !slices.Equal(rep.Setups, []string{contributorPRSetupOutsideQueue}) {
		t.Fatalf("repires setups = %v, want [%q]", rep.Setups, contributorPRSetupOutsideQueue)
	}
	if rep.RevertEligible14d != 2 || rep.Reverted14d != 1 || !revertApprox(rep.RevertRate14d, 0.5) {
		t.Fatalf("repires revert_14d = %d/%d (%v), want 1/2 (0.5)", rep.Reverted14d, rep.RevertEligible14d, rep.RevertRate14d)
	}

	alice := resp.Contributors[1]
	if alice.Contributor != "alice" || alice.PRs != 1 || alice.Merged != 1 || alice.OutsideQueuePRs != 0 || alice.OutsideQueueShare != 0 {
		t.Fatalf("alice row = %+v, want 1 in-queue merged PR", alice)
	}
	if alice.RevertEligible14d != 1 || alice.Reverted14d != 0 || alice.RevertRate14d != 0 {
		t.Fatalf("alice revert_14d = %d/%d (%v), want 0/1 (0)", alice.Reverted14d, alice.RevertEligible14d, alice.RevertRate14d)
	}

	// 7d window keeps only the 2 recent repires PRs; neither is 14 days old.
	w7 := aggregateContributorPROutcomes(prs, runs, "7d", now)
	if len(w7.Contributors) != 1 || w7.Contributors[0].Contributor != "repires" || w7.Contributors[0].PRs != 2 || w7.Contributors[0].RevertEligible14d != 0 {
		t.Fatalf("7d window = %+v, want repires with 2 PRs and 0 revert-eligible", w7.Contributors)
	}
}

func TestHandleContributeContributorOutcomesEndpoint(t *testing.T) {
	s := &Server{mux: http.NewServeMux()}
	s.mux.HandleFunc("GET /api/contribute/contributor-outcomes", s.handleContributeContributorOutcomes)

	req := httptest.NewRequest(http.MethodGet, "/api/contribute/contributor-outcomes?window=30d", nil)
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var got contributorPROutcomesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode response: %v body %s", err, rec.Body.String())
	}
	if got.Window != "30d" {
		t.Fatalf("window = %q, want 30d", got.Window)
	}
}

func TestContributorOutcomesCardOnOperationsPage(t *testing.T) {
	body := renderContributePage(t)
	for _, want := range []string{
		`id="contributor-outcomes-card"`,
		`Contributor PR outcomes`,
		`id="contributor-outcomes-rows"`,
		`/api/contribute/contributor-outcomes?window=`,
		`router alias (model not resolved)`,
		`Outside queue`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("Operations page missing %q", want)
		}
	}
	modelsIdx := strings.Index(body, `id="effective-models-card"`)
	outcomesIdx := strings.Index(body, `id="contributor-outcomes-card"`)
	if modelsIdx < 0 || outcomesIdx < modelsIdx {
		t.Error("the contributor outcomes card does not follow the effective-models card")
	}
}
