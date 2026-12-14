package main

import (
	"log/slog"

	"github.com/hivecommons/hive/pkg/governor"
	"github.com/hivecommons/hive/pkg/kickoutcome"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// filterKickNoProgress enforces the governor's no-progress park
// (hivecommons/hive#22337) at the last moment before dispatch: a message whose
// prompt hash and head SHA are identical to the key that escalated is dropped
// instead of typed into the pane again. The governor keeps the agent due, so a
// message whose prompt or head HAS changed passes through and resumes the lane.
//
// The prompt hash strips the scheduler's random canary preamble, so two
// otherwise-identical kicks compare equal.
func filterKickNoProgress(gov *governor.Governor, messages []scheduler.KickMessage, logger *slog.Logger) []scheduler.KickMessage {
	if gov == nil || len(messages) == 0 {
		return messages
	}
	kept := make([]scheduler.KickMessage, 0, len(messages))
	for _, msg := range messages {
		key := kickoutcome.Key{PromptHash: kickoutcome.PromptHash(msg.Message), HeadSHA: msg.HeadSHA}
		if reason, suppressed := gov.KickNoProgressSuppressed(msg.Agent, key); suppressed {
			if logger != nil {
				// Debug, not Info: an interval-cadence lane stays due until
				// the key changes, so this repeats every eval while the item
				// is parked. The escalation itself was logged once, at WARN.
				logger.Debug("kick withheld by no-progress ledger", "agent", msg.Agent, "repo", msg.Repo, "reason", reason)
			}
			continue
		}
		kept = append(kept, msg)
	}
	return kept
}
