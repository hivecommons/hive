package main

import (
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/intakediscord"
	"github.com/hivecommons/hive/pkg/issueintake"
)

// startIssueIntake runs the Discord transport of the inbound issue intake
// (hivecommons/hive#25186). It follows intake.discord and the GitHub writer
// at runtime and connects to Discord only while both exist; filings go
// through the same CreateIssue path every hive filer uses, so they carry
// provenance, label ensure and exact-title dedupe. Settings reads b.cfg on
// every check, so a config reload (which swaps b.cfg) applies too.
func (b *boot) startIssueIntake() {
	if b.ctx == nil {
		return
	}
	runner := intakediscord.NewRunner(intakediscord.RunnerOptions{
		Settings: func() config.IntakeDiscordSettings { return b.cfg.IntakeDiscordSettings() },
		Filer: func() issueintake.Filer {
			if c := b.currentGitHubClient(); c != nil {
				return c
			}
			return nil
		},
		Logger: b.logger,
	})
	go runner.Run(b.ctx)
}
