package main

import (
	"github.com/hivecommons/hive/pkg/askdiscord"
	"github.com/hivecommons/hive/pkg/config"
)

// startAskDiscord runs the Discord front-end for Ask (#22099). It follows
// ask.discord and Ask itself at runtime and connects to Discord only while
// both are on; answers go through the dashboard's own asker, so they share
// the panel's limits, breaker and hub relay. Settings reads b.cfg on every
// check, so a config reload (which swaps b.cfg) applies too.
func (b *boot) startAskDiscord() {
	if b.dashSrv == nil || b.ctx == nil {
		return
	}
	runner := askdiscord.NewRunner(askdiscord.RunnerOptions{
		Settings: func() config.AskDiscordSettings { return b.cfg.AskDiscordSettings() },
		Asker:    b.dashSrv.AskAsker,
		Logger:   b.logger,
	})
	go runner.Run(b.ctx)
}
