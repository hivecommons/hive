package main

import (
	"context"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// The Forge-neutrality ask of hivecommons/hive#28676: one lowered repository
// that is not on GitHub. This hive runs on Forgejo alone, so its repositories
// never reach the GitHub lanes; the Forgejo automerge sweep reads the same
// per-repo switch (cfg.RepoAutoMergeEnabled, wired in forgejoSweeperFor), and
// a repository held below L6 on an L6 hive must not merge by itself there
// either. One ready pull request goes through the sweep: it merges when the
// repository is at the hive's level and the sweep leaves the repository alone
// when it is held at a lower level. The switch is the config's own answer,
// not a stub, because the defect was in that answer.
func TestForgejoSweepLeavesARepoHeldBelowL6Alone(t *testing.T) {
	l5, l4 := 5, 4
	for _, level := range []struct {
		name string
		repo *int
		want bool
	}{{"no override", nil, true}, {"held at L5", &l5, false}, {"held at L4", &l4, false}} {
		t.Run(level.name, func(t *testing.T) {
			t.Setenv(testForgejoTokenEnv, "fj-secret")
			cfg := forgejoSweepTestConfig()
			if cfg.RepoOnGitHub("widgets") {
				t.Fatal("precondition: the swept repository must not be on GitHub")
			}
			if level.repo != nil {
				cfg.Project.RepoPolicies = append(cfg.Project.RepoPolicies,
					config.RepoPolicy{Repo: "widgets", ACMMLevel: level.repo})
			}
			api := &identityReleaseAPI{
				author:  "hive-bot",
				labeler: "maintainer",
				perms:   map[string]string{"maintainer": "admin"},
			}
			stubForgejoSweepAPI(t, api, nil)
			out := forgejoSweeperFor(cfg, forgejoSweepDeps{}).AutoMerge(context.Background())
			if level.want {
				if len(out) != 1 || !out[0].Merged || !api.merged {
					t.Fatalf("outcomes = %+v merged = %v, want the pull request merged", out, api.merged)
				}
				return
			}
			if len(out) != 0 || api.merged {
				t.Fatalf("outcomes = %+v merged = %v, want the repository left alone", out, api.merged)
			}
		})
	}
}
