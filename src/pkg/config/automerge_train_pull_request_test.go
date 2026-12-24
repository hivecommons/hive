package config

import (
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestTrainPullRequestBaseSetPreservesBranchIdentity(t *testing.T) {
	if (TrainPullRequestAutoMergeConfig{}).BaseSet() != nil {
		t.Fatal("unset bases must serve every base of an allowed repository")
	}
	c := TrainPullRequestAutoMergeConfig{Bases: []string{" Acme/Widget#Release/V6 ", "malformed"}}
	bases := c.BaseSet()
	if !bases["acme/widget#Release/V6"] || bases["acme/widget#release/v6"] || len(bases) != 1 {
		t.Fatalf("base scopes: %+v", bases)
	}
	if (TrainPullRequestAutoMergeConfig{Bases: []string{"invalid"}}).BaseSet() == nil {
		t.Fatal("invalid explicit scope must not become an unrestricted policy")
	}
}

func TestTrainPullRequestAutoMergeConfigEffectiveValues(t *testing.T) {
	tests := []struct {
		name                         string
		cfg                          TrainPullRequestAutoMergeConfig
		wantBatch, wantBuilds        int
		wantProofTTL, wantCheckEvery time.Duration
	}{
		{"zero values take the defaults", TrainPullRequestAutoMergeConfig{}, DefaultTrainPullRequestBatchSize, DefaultTrainPullRequestMaxBuilds, DefaultTrainPullRequestProofTTL, DefaultTrainPullRequestCheckEvery},
		{"explicit values are kept", TrainPullRequestAutoMergeConfig{BatchSize: 3, MaxBuilds: 4, ProofTTL: 30 * time.Minute, CheckEvery: time.Minute}, 3, 4, 30 * time.Minute, time.Minute},
		{"negative values fall back", TrainPullRequestAutoMergeConfig{BatchSize: -1, MaxBuilds: -1, ProofTTL: -time.Second, CheckEvery: -time.Second}, DefaultTrainPullRequestBatchSize, DefaultTrainPullRequestMaxBuilds, DefaultTrainPullRequestProofTTL, DefaultTrainPullRequestCheckEvery},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cfg.EffectiveBatchSize(); got != tc.wantBatch {
				t.Fatalf("EffectiveBatchSize = %d, want %d", got, tc.wantBatch)
			}
			if got := tc.cfg.EffectiveMaxBuilds(); got != tc.wantBuilds {
				t.Fatalf("EffectiveMaxBuilds = %d, want %d", got, tc.wantBuilds)
			}
			if got := tc.cfg.EffectiveProofTTL(); got != tc.wantProofTTL {
				t.Fatalf("EffectiveProofTTL = %v, want %v", got, tc.wantProofTTL)
			}
			if got := tc.cfg.EffectiveCheckEvery(); got != tc.wantCheckEvery {
				t.Fatalf("EffectiveCheckEvery = %v, want %v", got, tc.wantCheckEvery)
			}
		})
	}
}

func TestTrainPullRequestAutoMergeConfigValidate(t *testing.T) {
	ok := TrainPullRequestAutoMergeConfig{BatchSize: 4, MaxBuilds: 5, ProofTTL: time.Hour, CheckEvery: time.Minute}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	for _, tc := range []struct {
		name string
		cfg  TrainPullRequestAutoMergeConfig
	}{
		{"batch of one", TrainPullRequestAutoMergeConfig{BatchSize: 1}},
		{"batch too large", TrainPullRequestAutoMergeConfig{BatchSize: MaxTrainPullRequestBatchSize + 1}},
		{"negative batch", TrainPullRequestAutoMergeConfig{BatchSize: -2}},
		{"negative builds", TrainPullRequestAutoMergeConfig{MaxBuilds: -1}},
		{"negative proof ttl", TrainPullRequestAutoMergeConfig{ProofTTL: -time.Second}},
		{"negative check every", TrainPullRequestAutoMergeConfig{CheckEvery: -time.Second}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.cfg.Validate(); err == nil {
				t.Fatalf("config %+v accepted", tc.cfg)
			}
		})
	}
}

func TestTrainPullRequestAutoMergeConfigParsesYAML(t *testing.T) {
	var cfg Config
	err := yaml.Unmarshal([]byte(`
auto_merge:
  train_pull_request:
    enabled: true
    repos: [acme/widget]
    bases: [acme/widget#main]
    batch_size: 3
    max_builds: 5
    proof_ttl: 45m
    check_every: 2m
`), &cfg)
	if err != nil {
		t.Fatal(err)
	}
	c := cfg.AutoMerge.TrainPullRequest
	if !c.Enabled {
		t.Fatal("enabled did not parse")
	}
	if !c.RepoSet()["acme/widget"] || c.RepoSet()["acme/other"] {
		t.Fatalf("repos: %+v", c.Repos)
	}
	if !c.BaseSet()["acme/widget#main"] {
		t.Fatalf("bases: %+v", c.Bases)
	}
	if c.EffectiveBatchSize() != 3 || c.EffectiveMaxBuilds() != 5 || c.EffectiveProofTTL() != 45*time.Minute || c.EffectiveCheckEvery() != 2*time.Minute {
		t.Fatalf("parsed %+v", c)
	}
}
