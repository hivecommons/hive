package main

import (
	"context"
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
	mc := meetllm.Config{Timeout: hiveNewsModelTimeout, MaxInFlight: 1}
	model, ok := meetingsAPIModel(cfg.ResolveMeetingsLLM(context.Background()), mc)
	if !ok {
		return nil
	}
	return model
}
