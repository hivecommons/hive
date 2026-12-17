package automerge

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

func TestApplyStageLabelsSkipsArchivedRepository(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		archived      bool
	}{
		{"archived", "Repository was archived so is read-only.", true},
		{"permission denied", "Resource not accessible by integration", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api, closeAPI := seededStageAPI(t)
			defer closeAPI()
			clock := &contributorLaneClock{at: time.Date(2026, 12, 16, 22, 20, 0, 0, time.UTC)}
			engine, _, _ := newStageEngine(t, apiURLOf(t, api), clock)
			const first = "/repos/acme/widget/issues/7/labels"
			const second = "/repos/acme/widget/issues/8/labels"
			deletes := map[string]int{}
			api.mu.Lock()
			api.extra = func(w http.ResponseWriter, r *http.Request) bool {
				if !strings.Contains(r.URL.Path, "/issues/") || !strings.Contains(r.URL.Path, "/labels") || r.Method == http.MethodGet {
					return false
				}
				if r.Method == http.MethodDelete {
					path, _, _ := strings.Cut(r.URL.Path, "/labels/")
					deletes[path+"/labels"]++
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]string{"message": tc.message})
				return true
			}
			api.mu.Unlock()
			sweep := func() (StageLabelResult, error) {
				for _, n := range []int{7, 8} {
					pr := trustedHuman071PR(n, "aaa", stagelabels.ReturnedToContributor.Label())
					engine.recordStage(stageLaneTrusted, "acme/widget", "acme", "widget", pr, "conflicting", false, nil)
					engine.noteStageRole("acme", "widget", n, stagelabels.RoleTrusted)
				}
				return engine.ApplyStageLabels(context.Background())
			}
			res, err := sweep()
			if !tc.archived {
				if err == nil || !strings.Contains(err.Error(), tc.message) || deletes[first] != 1 || deletes[second] != 1 {
					t.Fatalf("permission error must remain visible without skipping the repo: result=%+v err=%v deletes=%v", res, err, deletes)
				}
				return
			}
			if err != nil || res.Skipped != 2 || res.Writes != 0 || res.Comments != 0 || deletes[first] != 1 || deletes[second] != 0 {
				t.Fatalf("archive should skip the rest of the batch without follow-up writes: result=%+v err=%v deletes=%v", res, err, deletes)
			}
			res, err = sweep()
			if err != nil || res.Skipped != 2 || res.Writes != 0 || res.Comments != 0 || deletes[first] != 1 || deletes[second] != 0 {
				t.Fatalf("next sweep should skip the archived repository: result=%+v err=%v deletes=%v", res, err, deletes)
			}
		})
	}
}
