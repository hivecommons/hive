package main

import (
	"log/slog"

	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// KICK FAILOVER (hivecommons/hive#29406). A kick the eval cycle could not
// deliver — its agent's provider quota is withheld, or the native delivery
// failed — can still be worked: route one dispatchable issue from the lane's
// queue to a standby clanker through the dashboard's existing standby path.
// Kept in its own file so main_eval_cycle.go stays under its size ratchet.

// routeKickFailover hands one kick's message to the standby dispatch path and
// logs the outcome. cause, when non-nil, names why the normal delivery path
// gave up (e.g. the native kick error); trigger names the eval-cycle site that
// routed it. Failures here are logged and swallowed: failover is best-effort,
// never a reason to fail the cycle.
func routeKickFailover(dashSrv *dashboard.Server, msg scheduler.KickMessage, trigger string, cause error, logger *slog.Logger) {
	assigned, err := dashboard.DispatchKickFailover(dashSrv, msg.Agent, msg.Message, msg.IssueRefs)
	attrs := []any{"agent", msg.Agent, "trigger", trigger, "issue_refs", len(msg.IssueRefs)}
	if cause != nil {
		attrs = append(attrs, "cause", cause.Error())
	}
	if err != nil {
		logger.Info("kick failover skipped", append(attrs, "reason", err.Error())...)
		return
	}
	logger.Info("kick failover dispatched",
		"agent", msg.Agent,
		"trigger", trigger,
		"role", assigned.Role,
		"task", assigned.TaskID,
		"repo", assigned.Repo,
		"number", assigned.Number)
}
