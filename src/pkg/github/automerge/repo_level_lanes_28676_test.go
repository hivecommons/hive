package automerge

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	hgithub "github.com/hivecommons/hive/pkg/github"
)

// One ready pull request goes through each merge lane of an L6 hive. The lane
// merges it when the repository is at the hive's level, so the pull request is
// one it would take, and leaves it when the repository is held at a lower
// level (hivecommons/hive#28676). The switch is the config's own answer, not a
// stub, because the defect was in that answer.
func TestMergeLanesLeaveARepoHeldBelowL6Alone(t *testing.T) {
	readyPR := func() sweepPR {
		return sweepPR{number: 7, author: "alice", mergeableState: "clean", statusState: "success", checkStatus: "completed", checkConclusion: "success"}
	}
	opts := func(cfg *config.Config) Options {
		return Options{RepoAutoMergeEnabled: cfg.RepoAutoMergeEnabled, RepoAutoMergeSwitchedOff: cfg.RepoAutoMergeSwitchedOff}
	}
	// Each lane returns how many merge calls reached GitHub.
	lanes := map[string]func(t *testing.T, cfg *config.Config) int{
		"queued": func(t *testing.T, cfg *config.Config) int {
			var merged []int
			api := newAutoMergeSweepAPI(t, hgithub.AutoMergeQueuedLabel, []sweepPR{greenLanePR(7)}, &merged)
			defer api.Close()
			e := newLaneSweepEngine(api.URL, config.MergeStrategyDirect, nil, opts(cfg))
			if _, err := e.SweepQueuedAutoMerges(context.Background(), AutoMergeSweepOptions{}); err != nil {
				t.Fatal(err)
			}
			return len(merged)
		},
		"self-authored": func(t *testing.T, cfg *config.Config) int {
			var merged []int
			api := newSelfAuthoredAutoMergeAPI(t, []selfAuthoredPR{greenSelfPR(7)}, &merged)
			defer api.Close()
			e := newLaneSweepEngine(api.URL, config.MergeStrategyDirect, nil, opts(cfg))
			if _, err := e.SweepSelfAuthoredAutoMerges(context.Background(), AutoMergeSweepOptions{}); err != nil {
				t.Fatal(err)
			}
			return len(merged)
		},
		"trusted-author": func(t *testing.T, cfg *config.Config) int {
			var merged []int
			api := newAutoMergeSweepAPI(t, hgithub.AutoMergeQueuedLabel, []sweepPR{readyPR()}, &merged, func(w http.ResponseWriter, r *http.Request) {
				// The merge comment is the only other request this lane makes.
				if r.Method != http.MethodPost || r.URL.Path != "/repos/acme/widget/issues/7/comments" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"id": 1})
			})
			defer api.Close()
			o := opts(cfg)
			o.TrustedAuthorPolicy = func() TrustedAuthorPolicy { return TrustedAuthorPolicy{Enabled: true, RequireRole: "merger"} }
			o.TrustedAuthorizer = func(string, string) TrustedAuthorDecision {
				return TrustedAuthorDecision{Allowed: true, Role: "merger"}
			}
			e := newLaneSweepEngine(api.URL, config.MergeStrategyDirect, nil, o)
			if _, err := e.SweepTrustedAuthorAutoMerges(context.Background(), AutoMergeSweepOptions{}); err != nil {
				t.Fatal(err)
			}
			return len(merged)
		},
		"contributor": func(t *testing.T, cfg *config.Config) int {
			fx := validContributorFixture()
			api := newContributorLaneAPI(t, &fx)
			defer api.Close()
			clock := &contributorLaneClock{at: time.Date(2026, 10, 15, 13, 0, 0, 0, time.UTC)}
			o := opts(cfg)
			o.ContributorSoak = soakedTracker(clock)
			e := newContributorLaneEngine(api.URL, defaultContributorLanePolicy(), clock, o)
			if _, err := e.SweepContributorLaneAutoMerges(context.Background(), AutoMergeSweepOptions{}); err != nil {
				t.Fatal(err)
			}
			return fx.merges
		},
	}
	hiveLevel, l5, l4 := config.MaxACMMLevel, 5, 4
	for _, level := range []struct {
		name  string
		repo  *int
		wants int
	}{{"no override", nil, 1}, {"held at L5", &l5, 0}, {"held at L4", &l4, 0}} {
		for name, sweep := range lanes {
			t.Run(name+"/"+level.name, func(t *testing.T) {
				cfg := &config.Config{ACMMLevel: &hiveLevel}
				cfg.Project.Org = "acme"
				cfg.Project.Repos = []string{"widget"}
				if level.repo != nil {
					cfg.Project.RepoPolicies = []config.RepoPolicy{{Repo: "widget", ACMMLevel: level.repo}}
				}
				if got := sweep(t, cfg); got != level.wants {
					t.Fatalf("merges = %d, want %d", got, level.wants)
				}
			})
		}
	}
}
