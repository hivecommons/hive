package config

import "testing"

func TestReviewModelsDefaultsAndValidation(t *testing.T) {
	if !((ReviewModelsConfig{}).ExcludeAuthorModelEnabled()) {
		t.Fatal("exclude_author_model must default on")
	}
	if got := (ReviewModelsConfig{}).EffectiveFallback(); got != ReviewModelsFallbackPinned {
		t.Fatalf("fallback = %q, want pinned", got)
	}
	cfg := &Config{
		Project: ProjectConfig{Org: "o"},
		GitHub:  GitHubConfig{Token: "x"},
		AgentRuntimeConfig: AgentRuntimeConfig{
			Agents: map[string]AgentConfig{"reviewer": {Backend: "copilot", ReviewModels: ReviewModelsConfig{Pool: []ReviewModelPoolEntry{{Backend: "definitely-not-real", Model: "m"}}}}},
		},
	}
	if err := cfg.Validate(); err == nil {
		t.Fatal("Validate accepted an unknown review_models backend")
	}
	cfg.Agents["reviewer"] = AgentConfig{Backend: "copilot", ReviewModels: ReviewModelsConfig{Fallback: "bogus"}}
	if err := cfg.Validate(); err == nil {
		t.Fatal("Validate accepted an invalid review_models fallback")
	}
	cfg.Agents["reviewer"] = AgentConfig{Backend: "copilot", ReviewModels: ReviewModelsConfig{Pool: []ReviewModelPoolEntry{{Backend: "copilot", Model: "m", Effort: "hgih"}}}}
	if err := cfg.Validate(); err == nil {
		t.Fatal("Validate accepted an invalid review_models.pool effort")
	}
}

func TestReviewModelsSelect(t *testing.T) {
	pool := []ReviewModelPoolEntry{
		{Backend: "copilot", Model: "claude-fable-5.1"},
		{Backend: "copilot", Model: "claude-opus-4-6"},
		{Backend: "copilot", Model: " gpt-6-astra "},
	}
	t.Run("exclude author model only", func(t *testing.T) {
		got := SelectReviewModel(ReviewModelsConfig{Pool: pool}, "claude-fable-5.1", "copilot", "claude-fable-5.1")
		if got.Model != "claude-opus-4-6" || got.Fallback || got.Skip || got.RequiresHuman {
			t.Fatalf("selection = %+v", got)
		}
	})
	t.Run("exclude author family trims and picks cross family", func(t *testing.T) {
		got := SelectReviewModel(ReviewModelsConfig{Pool: pool, ExcludeAuthorFamily: true}, "Claude-Fable-5.1", "copilot", "claude-fable-5.1")
		if got.Backend != "copilot" || got.Model != "gpt-6-astra" || got.Fallback {
			t.Fatalf("selection = %+v", got)
		}
	})
	t.Run("exclude author model disabled allows same model", func(t *testing.T) {
		off := false
		got := SelectReviewModel(ReviewModelsConfig{Pool: pool, ExcludeAuthorModel: &off}, "claude-fable-5.1", "copilot", "x")
		if got.Model != "claude-fable-5.1" {
			t.Fatalf("selection = %+v", got)
		}
	})
	t.Run("pinned fallback", func(t *testing.T) {
		got := SelectReviewModel(ReviewModelsConfig{Pool: pool[:1]}, "claude-fable-5.1", "copilot", "claude-fable-5.1")
		if !got.Fallback || got.Skip || got.RequiresHuman || got.Model != "claude-fable-5.1" || got.Backend != "copilot" {
			t.Fatalf("selection = %+v", got)
		}
	})
	t.Run("skip fallback", func(t *testing.T) {
		got := SelectReviewModel(ReviewModelsConfig{Pool: pool[:1], Fallback: ReviewModelsFallbackSkip}, "claude-fable-5.1", "copilot", "pinned")
		if !got.Fallback || !got.Skip || got.Model != "" {
			t.Fatalf("selection = %+v", got)
		}
	})
	t.Run("requires_human fallback keeps pinned model", func(t *testing.T) {
		got := SelectReviewModel(ReviewModelsConfig{Pool: pool[:1], Fallback: ReviewModelsFallbackRequiresHuman}, "claude-fable-5.1", "copilot", "pinned")
		if !got.Fallback || !got.RequiresHuman || got.Skip || got.Model != "pinned" {
			t.Fatalf("selection = %+v", got)
		}
	})
	t.Run("exclude author family treats CLI aliases as their real family", func(t *testing.T) {
		mixed := []ReviewModelPoolEntry{
			{Backend: "gemini", Model: "gemini-2.5-flash"},
			{Backend: "claude", Model: "claude-opus-5-5"},
			{Backend: "codex", Model: "gpt-6.1-sol"},
		}
		cfg := ReviewModelsConfig{Pool: mixed, ExcludeAuthorFamily: true}
		if got := SelectReviewModel(cfg, "flash", "claude", "pinned"); got.Model != "claude-opus-5-5" || got.Fallback {
			t.Fatalf("flash author must skip the gemini reviewer: %+v", got)
		}
		if got := SelectReviewModel(cfg, "pro", "claude", "pinned"); got.Model != "claude-opus-5-5" || got.Fallback {
			t.Fatalf("pro author must skip the gemini reviewer: %+v", got)
		}
		claudeFirst := ReviewModelsConfig{Pool: []ReviewModelPoolEntry{mixed[1], mixed[2]}, ExcludeAuthorFamily: true}
		if got := SelectReviewModel(claudeFirst, "opus", "claude", "pinned"); got.Model != "gpt-6.1-sol" || got.Fallback {
			t.Fatalf("opus author must skip the claude reviewer: %+v", got)
		}
		// auto has an unknown family, so exclude_author_family fails closed to fallback.
		if got := SelectReviewModel(cfg, "auto", "claude", "pinned"); !got.Fallback || got.Model != "pinned" {
			t.Fatalf("auto author must fail closed to fallback under exclude_author_family: %+v", got)
		}
	})
	t.Run("exclude author family fails closed on unknown author or candidate family", func(t *testing.T) {
		mixed := []ReviewModelPoolEntry{
			{Backend: "gemini", Model: "gemini-2.5-flash"},
			{Backend: "claude", Model: "claude-opus-5-5"},
			{Backend: "codex", Model: "gpt-6.1-sol"},
		}
		for _, author := range []string{
			"gemini-pro-orchestrator",
			"gemini-pro-orchestrator-neon",
			"google/gemini-pro-orchestrator-neon",
			"auto",
			"unknown",
			"",
		} {
			skipCfg := ReviewModelsConfig{Pool: mixed, ExcludeAuthorFamily: true, Fallback: ReviewModelsFallbackSkip}
			if got := SelectReviewModel(skipCfg, author, "claude", "pinned"); !got.Fallback || !got.Skip || got.Model != "" {
				t.Fatalf("author %q with skip fallback selected pool entry instead of skipping: %+v", author, got)
			}
			humanCfg := ReviewModelsConfig{Pool: mixed, ExcludeAuthorFamily: true, Fallback: ReviewModelsFallbackRequiresHuman}
			if got := SelectReviewModel(humanCfg, author, "claude", "pinned"); !got.Fallback || !got.RequiresHuman || got.Model != "pinned" {
				t.Fatalf("author %q with requires_human fallback selected pool entry instead of holding: %+v", author, got)
			}
			pinnedCfg := ReviewModelsConfig{Pool: mixed, ExcludeAuthorFamily: true}
			if got := SelectReviewModel(pinnedCfg, author, "claude", "pinned"); !got.Fallback || got.Skip || got.RequiresHuman || got.Model != "pinned" {
				t.Fatalf("author %q with pinned fallback selected pool entry instead of pinned: %+v", author, got)
			}
		}

		// Unknown pool candidate family is also skipped when ExcludeAuthorFamily is on.
		unknownCandidatePool := []ReviewModelPoolEntry{
			{Backend: "agy", Model: "gemini-pro-orchestrator-neon"},
			{Backend: "gemini", Model: "auto"},
			{Backend: "codex", Model: "gpt-6.1-sol"},
		}
		cfg := ReviewModelsConfig{Pool: unknownCandidatePool, ExcludeAuthorFamily: true}
		if got := SelectReviewModel(cfg, "claude-opus-5-5", "claude", "pinned"); got.Fallback || got.Model != "gpt-6.1-sol" {
			t.Fatalf("unknown candidate family was not skipped: %+v", got)
		}

		// With ExcludeAuthorFamily disabled, unknown author family still picks from the pool.
		noFamilyCfg := ReviewModelsConfig{Pool: mixed, ExcludeAuthorFamily: false, Fallback: ReviewModelsFallbackSkip}
		if got := SelectReviewModel(noFamilyCfg, "gemini-pro-orchestrator-neon", "claude", "pinned"); got.Fallback || got.Skip || got.Model != "gemini-2.5-flash" {
			t.Fatalf("exclude_author_family=false should not fail closed on unknown family: %+v", got)
		}
	})
	t.Run("WithPool keeps exclusions and fallback", func(t *testing.T) {
		base := ReviewModelsConfig{Pool: pool, ExcludeAuthorFamily: true, Fallback: ReviewModelsFallbackSkip}
		got := SelectReviewModel(base.WithPool([]ReviewModelPoolEntry{{Backend: "copilot", Model: "claude-opus-4-6"}}), "claude-fable-5.1", "copilot", "pinned")
		if !got.Skip {
			t.Fatalf("override pool should still apply family exclusion + skip fallback: %+v", got)
		}
		if len(base.Pool) != 3 {
			t.Fatal("WithPool mutated the receiver")
		}
	})
}

func TestReviewPerspectiveModelsValidation(t *testing.T) {
	base := func(entries map[string]ReviewModelPoolEntry) *Config {
		return &Config{
			Project: ProjectConfig{Org: "o"},
			GitHub:  GitHubConfig{Token: "x"},
			AgentRuntimeConfig: AgentRuntimeConfig{
				Agents: map[string]AgentConfig{"reviewer": {Backend: "copilot"}},
			},
			Review: ReviewConfig{PerspectiveModels: entries},
		}
	}
	if err := base(map[string]ReviewModelPoolEntry{"security": {Backend: "copilot", Model: "gpt-6-astra"}}).Validate(); err != nil {
		t.Fatalf("valid perspective_models rejected: %v", err)
	}
	for name, entries := range map[string]map[string]ReviewModelPoolEntry{
		"unknown backend": {"security": {Backend: "definitely-not-real", Model: "m"}},
		"missing backend": {"security": {Model: "m"}},
		"missing model":   {"security": {Backend: "copilot"}},
		"blank name":      {" ": {Backend: "copilot", Model: "m"}},
	} {
		if err := base(entries).Validate(); err == nil {
			t.Fatalf("%s: Validate accepted invalid perspective_models", name)
		}
	}
}

func TestReviewFinalReviewValidation(t *testing.T) {
	base := func(f FinalReviewConfig) *Config {
		return &Config{
			Project: ProjectConfig{Org: "o"},
			GitHub:  GitHubConfig{Token: "x"},
			AgentRuntimeConfig: AgentRuntimeConfig{
				Agents: map[string]AgentConfig{"reviewer": {Backend: "copilot"}},
			},
			Review: ReviewConfig{FinalReview: f},
		}
	}
	for name, f := range map[string]FinalReviewConfig{
		"no pin":            {Enabled: true},
		"pin with effort":   {Enabled: true, Backend: "copilot", Model: "gpt-6.2-astra", Effort: "high"},
		"codex xhigh":       {Enabled: true, Backend: "codex", Model: "gpt-6.2-astra", Effort: "xhigh"},
		"off ignores rest!": {Backend: "definitely-not-real", Effort: "loud"},
	} {
		if err := base(f).Validate(); err != nil {
			t.Fatalf("%s: valid final_review rejected: %v", name, err)
		}
	}
	for name, f := range map[string]FinalReviewConfig{
		"effort without model":     {Enabled: true, Effort: "high"},
		"model without backend":    {Enabled: true, Model: "m"},
		"unknown backend":          {Enabled: true, Backend: "definitely-not-real", Model: "m"},
		"effort off the ladder":    {Enabled: true, Backend: "copilot", Model: "m", Effort: "loud"},
		"effort backend refuses":   {Enabled: true, Backend: "agy", Model: "m", Effort: "minimal"},
		"perspective cap set, too": {Enabled: true},
	} {
		cfg := base(f)
		if name == "perspective cap set, too" {
			cfg.Review.MaxPerspectivesPerPR = 2
			if err := cfg.FinalReviewEnableError(); err == nil {
				t.Fatalf("%s: FinalReviewEnableError allowed the toggle", name)
			}
		}
		if err := cfg.Validate(); err == nil {
			t.Fatalf("%s: Validate accepted invalid final_review", name)
		}
	}
}

func TestEffectivePerspectiveModelsAppliesFinalReviewPin(t *testing.T) {
	r := ReviewConfig{PerspectiveModels: map[string]ReviewModelPoolEntry{
		"security":             {Backend: "copilot", Model: "gpt-6-astra"},
		FinalReviewPerspective: {Backend: "copilot", Model: "cheap"},
	}}
	if got := r.EffectivePerspectiveModels()[FinalReviewPerspective]; got.Model != "cheap" {
		t.Fatalf("final_review off changed the pin: %+v", got)
	}
	r.FinalReview = FinalReviewConfig{Enabled: true, Backend: "copilot", Model: "gpt-6.2-astra", Effort: "high"}
	got := r.EffectivePerspectiveModels()
	if f := got[FinalReviewPerspective]; f.Model != "gpt-6.2-astra" || f.Effort != "high" || got["security"].Model != "gpt-6-astra" {
		t.Fatalf("effective models = %+v", got)
	}
	if r.PerspectiveModels[FinalReviewPerspective].Model != "cheap" {
		t.Fatal("EffectivePerspectiveModels modified the configured map")
	}
}

// TestSelectReviewModelForRunOrchestratorPair pins hivecommons/hive#23577
// step 4 for pool selection: an Orchestrator author whose recorded pair
// includes a Claude model excludes Claude candidates, a pair of two
// Gemini models excludes only Gemini candidates, and an unknown pair
// fails closed to the fallback.
func TestSelectReviewModelForRunOrchestratorPair(t *testing.T) {
	const orch = "gemini-pro-orchestrator-neon"
	pool := []ReviewModelPoolEntry{
		{Backend: "copilot", Model: "claude-opus-5-5"},
		{Backend: "agy", Model: "gemini-4-neon-high"},
		{Backend: "copilot", Model: "gpt-6.1-sol"},
	}
	cfg := ReviewModelsConfig{Pool: pool, ExcludeAuthorFamily: true, Fallback: ReviewModelsFallbackSkip}

	// Mixed Claude+Gemini pair: both the Claude and the Gemini
	// candidates are same-family, so only the GPT candidate is eligible.
	got := SelectReviewModelForRun(cfg, orch, "claude-opus-5-5", "gemini-4-hydrogen", "agy", orch)
	if got.Model != "gpt-6.1-sol" || got.Fallback {
		t.Fatalf("mixed pair: selection = %+v, want the GPT candidate", got)
	}
	// Both Gemini: only the Gemini candidate is excluded.
	got = SelectReviewModelForRun(cfg, orch, "gemini-4-neon", "gemini-4-hydrogen", "agy", orch)
	if got.Model != "claude-opus-5-5" || got.Fallback {
		t.Fatalf("both-Gemini pair: selection = %+v, want the Claude candidate", got)
	}
	// Unknown pair (recorded unknown, and unrecorded alike): fail closed.
	for _, pair := range [][2]string{{"unknown", "unknown"}, {"", ""}} {
		got = SelectReviewModelForRun(cfg, orch, pair[0], pair[1], "agy", orch)
		if !got.Fallback || !got.Skip || got.Model != "" {
			t.Fatalf("unknown pair %v: selection = %+v, want skip fallback", pair, got)
		}
	}
	// The plain SelectReviewModel entry point keeps the unknown-pair
	// behaviour for an Orchestrator author.
	got = SelectReviewModel(cfg, orch, "agy", orch)
	if !got.Fallback || !got.Skip {
		t.Fatalf("SelectReviewModel(orchestrator) = %+v, want skip fallback", got)
	}
}
