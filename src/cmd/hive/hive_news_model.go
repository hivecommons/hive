package main

import (
	"context"
	"net/http"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/hivenews"
	"github.com/hivecommons/hive/pkg/meetings/meetllm"
)

// hiveNewsModelTimeout bounds one Hive News model call.
const hiveNewsModelTimeout = 45 * time.Second

// hiveNewsModel is the dashboard's Hive News model resolver
// (hivecommons/hive#28898): the hive's meetings model (meetings.llm),
// resolved at each edition so a changed model applies without a restart.
// With none, or an agent backend, which is not an in-process route, it
// returns nil and the plain stories stand. It lives here, not in
// pkg/dashboard, so the dashboard does not depend on pkg/meetings.
var hiveNewsModel dashboard.HiveNewsModel = func(cfg *config.Config) hivenews.Completer {
	if cfg == nil {
		return nil
	}
	llm := cfg.ResolveMeetingsLLM(context.Background())
	mc := meetllm.Config{Timeout: hiveNewsModelTimeout, MaxInFlight: 1}
	switch llm.Backend {
	case config.MeetingsLLMModeOpenAI:
		client, err := meetllm.HTTPClient(llm.CABundle)
		if err != nil {
			return nil
		}
		mc.Endpoint, mc.Model, mc.APIKey = llm.Endpoint, llm.Model, llm.APIKey
		return hiveNewsCompleter{cfg: mc, client: client}
	case config.MeetingsLLMModeAnthropic:
		mc.Provider, mc.Model, mc.APIKey = meetllm.ProviderAnthropic, llm.Model, llm.AnthropicKey
		return hiveNewsCompleter{cfg: mc, client: &http.Client{}}
	}
	return nil
}

// hiveNewsCompleter is one model call through meetllm.Complete.
type hiveNewsCompleter struct {
	cfg    meetllm.Config
	client *http.Client
}

func (m hiveNewsCompleter) Complete(ctx context.Context, system, prompt string) (string, error) {
	c := m.cfg
	c.System = system
	return meetllm.Complete(ctx, c, m.client, prompt)
}
