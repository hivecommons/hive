package dashboard

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A PR row carries its PR's role credits, in order, whether the PR is
// actionable, held or a sidelined draft; an unmarked PR carries none
// (hivecommons/hive#23707).
func TestStageTrackerPRCarriesCredits(t *testing.T) {
	want := []string{"spektacular", "decomposer:scanner", "consolidator:bundle"}
	const repo = "Danathar/sensi"
	status := &StatusPayload{Repos: []FrontendRepo{{
		Name: "sensi",
		Full: repo,
		OpenPrs: []any{
			FrontendPR{PullRequest: github.PullRequest{Repo: repo, Number: 201, Title: "Bundle", Author: "hive-app[bot]", Credits: want}},
			FrontendPR{PullRequest: github.PullRequest{Repo: repo, Number: 204, Title: "Plain", Author: "someone"}},
		},
		HeldPrs:          []any{FrontendPR{PullRequest: github.PullRequest{Repo: repo, Number: 202, Title: "Held", Author: "hive-app[bot]", Labels: []string{"hold"}, Credits: want}}},
		NonActionablePrs: []any{github.RepoWorkPR{Repo: repo, Number: 203, Title: "Draft", Author: "hive-app[bot]", Draft: true, Bucket: "draft", Credits: want}},
	}}}
	now := time.Date(2026, 12, 13, 11, 0, 0, 0, time.UTC)
	store := stagelabels.NewStore("", func() time.Time { return now })
	s := newTestServer()
	s.deps = &Dependencies{Config: scannerOnlyHiveConfig("")}
	s.stageStore = store
	resp := s.buildStageTracker(status, store, now)

	rows := map[int]StageTrackerItem{}
	for _, it := range resp.Items {
		if it.Kind == "pr" {
			rows[it.Number] = it
		}
	}
	for _, n := range []int{201, 202, 203} {
		it, ok := rows[n]
		if !ok {
			t.Fatalf("no PR row for #%d in %+v", n, resp.Items)
		}
		if !reflect.DeepEqual(it.Credits, want) {
			t.Errorf("PR #%d credits = %v, want %v", n, it.Credits, want)
		}
	}
	raw, _ := json.Marshal(rows[201])
	if !strings.Contains(string(raw), `"credits":["spektacular","decomposer:scanner","consolidator:bundle"]`) {
		t.Errorf("PR row payload lacks credits: %s", raw)
	}
	if it, ok := rows[204]; !ok || len(it.Credits) != 0 {
		t.Errorf("unmarked PR row = %+v (found %v), want no credits", it.Credits, ok)
	}
}
