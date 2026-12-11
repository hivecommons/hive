package dashboard

import (
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// CI PRESSURE RELAY ADMISSION (hivecommons/hive#22936, part of #22638).
//
// New implementation work handed to a contributor relay opens a new PR, and
// so a new CI run, on the runners the hive shares. When
// the CI pressure mode is enforce and a repository's published level is
// busy or worse (under scope org every repository carries the org level),
// the relay stops admitting NEW issue tasks there. What still goes out:
//
//   - fix-pr tasks for the contributor's existing PRs (selectFixTask runs
//     before the issue scan; at saturated the fix queue already admits them
//     by closeness to merge, #22651);
//   - review dispatch and eval tasks, which open no PR;
//   - a manual standby dispatch, which is an operator's explicit action.
//
// Standby AUTO dispatch is new implementation work too and pauses with the
// relay. observe logs what enforce would pause and changes nothing; off
// changes nothing.

// filterCIPressure counts, in task_unavailable.filtered, the issues left out
// because their repository's CI queue is busy or worse.
const filterCIPressure = "ci_pressure"

// ciPressureRelayIdleMessage is the task_unavailable message of a relay
// whose only admissible work was paused by CI pressure.
const ciPressureRelayIdleMessage = "CI pressure: the CI queue is busy, so new issue tasks are paused until it drains. Fix tasks for your open PRs still go out."

// ciPressureRelayLog remembers the last state logged per repository, so the
// pause is logged once per change instead of on every ready.
var ciPressureRelayLog sync.Map // lower(repo) -> state string

// ciPressureMode is the configured CI pressure mode (GovernorConfig.CIPressure),
// off when the hub has no config.
func (h *ContributeWSHub) ciPressureMode() string {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return config.CIPressureModeOff
	}
	return h.server.deps.Config.Governor.CIPressure().Mode
}

// ciPressureRelayPaused reports whether new implementation tasks in repo are
// paused this selection: enforce mode and a busy-or-worse published level.
// It logs the pause (or, in observe, what enforce would pause) once per
// change of state for the repository.
func (h *ContributeWSHub) ciPressureRelayPaused(repo string) bool {
	mode := h.ciPressureMode()
	if mode == config.CIPressureModeOff {
		return false
	}
	st, busy := ghpkg.CIPressureBusyOrWorseStatus(repo)
	state := ""
	if busy {
		state = mode + ":" + st.Level
	}
	key := strings.ToLower(strings.TrimSpace(repo))
	prev, _ := ciPressureRelayLog.Load(key)
	if prevState, _ := prev.(string); prevState != state {
		ciPressureRelayLog.Store(key, state)
		h.logCIPressureRelay(repo, mode, busy, prev != nil, st)
	}
	return busy && mode == config.CIPressureModeEnforce
}

func (h *ContributeWSHub) logCIPressureRelay(repo, mode string, busy, wasLogged bool, st ghpkg.CIPressureStatus) {
	if h == nil || h.logger == nil {
		return
	}
	attrs := []any{"repo", repo, "mode", mode, "level", st.Level,
		"queued", st.Queued, "in_progress", st.InProgress,
		"oldest_queued", (time.Duration(st.OldestQueuedAgeS) * time.Second).String(),
		"queued_jobs", st.QueuedJobs, "running_jobs", st.RunningJobs,
		"paused", "new issue tasks, standby auto dispatch",
		"continues", "fix-pr tasks, reviews, eval tasks"}
	switch {
	case busy && mode == config.CIPressureModeEnforce:
		h.logger.Info("ci pressure: relay admission paused", attrs...)
	case busy:
		h.logger.Info("ci pressure: relay admission would pause in enforce mode", attrs...)
	case wasLogged:
		h.logger.Info("ci pressure: relay admission resumed", "repo", repo, "mode", mode)
	}
}

// ciPressureStandbyAutoPaused reports whether lane's next standby auto
// dispatch would hand out an item in a repository paused by CI pressure.
// Only the automatic path asks; a manual dispatch is the operator's call.
func (h *ContributeWSHub) ciPressureStandbyAutoPaused(lane string) bool {
	if h.ciPressureMode() == config.CIPressureModeOff {
		return false
	}
	item, err := h.standbyDispatchItem(lane, "")
	return err == nil && h.ciPressureRelayPaused(item.Repo)
}
