package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/github"
)

// The agent status relay (hivecommons/hive#20372).
//
// The ADVISORY supervisor has to report which agents are unhealthy, but it
// has no dashboard token and the policy keeps it off the `hive` binary and
// tmux. Its only source used to be /data/hive-state.json, which is restart
// backup state, not an interface, and costs tens of thousands of tokens to
// read. `hive-status` asks the hive instead, through the same drop-box
// pattern as the other agent relays:
//
//   - hive-status drops {agent} in the status-requests queue, as the agent's
//     own UID.
//   - The request file's owner UID must be the per-agent UID of the agent the
//     request names, and that agent must have the supervisor role. Without
//     per-agent UIDs the relay refuses (fail closed), as the clone relay does.
//   - The answer is built from the runtime's live statuses (the same
//     snapshot persistState writes the state file from) and written next to
//     the request as <name>.result.json. hive-status prints it. It cannot
//     remove it: the queue is sticky and the result is the hive's file, so
//     the relay itself sweeps settled files once they are older than
//     agentStatusResultTTL (see sweepAgentStatusResults).
//
// The JSON is versioned by agentStatusSchemaVersion and documented in
// src/docs/hive-status.md. Bump the version on any change a reader could
// notice other than a new field.

const (
	// agentStatusRequestDir is the status-request queue. hive-status writes it.
	agentStatusRequestDir = "/var/run/hive-metrics/status-requests"
	// agentStatusSchemaVersion is the version of agentStatusResponse.
	agentStatusSchemaVersion = 1
)

// agentStatusPollInterval is short because hive-status waits on the result.
var agentStatusPollInterval = 2 * time.Second

// agentStatusResultTTL is how long the relay keeps a settled file (the
// .result.json answer and a .denied/.bad/.rejected request) before sweeping
// it. hive-status reads its result within a poll second of it appearing, so
// this only has to outlast that; it also bounds how long an answer that
// arrived after hive-status gave up sits in the shared queue.
var agentStatusResultTTL = 5 * time.Minute

// agentStatusSettledSuffixes are the files the relay leaves behind and sweeps.
var agentStatusSettledSuffixes = []string{".result.json", ".json.denied", ".json.bad", ".json.rejected"}

// agentStatusConditionTypes are the watchdog conditions every agent entry
// carries, in this order.
var agentStatusConditionTypes = []crux.ConditionType{crux.ConditionReady, crux.ConditionAuthenticated, crux.ConditionProducing}

// agentStatusRequest is what hive-status writes.
type agentStatusRequest struct {
	Agent string `json:"agent"`
}

// agentStatusCondition is one watchdog condition of one agent.
type agentStatusCondition struct {
	Type    string     `json:"type"`
	Status  string     `json:"status"`
	Reason  string     `json:"reason,omitempty"`
	Message string     `json:"message,omitempty"`
	Since   *time.Time `json:"since,omitempty"`
}

// agentStatusEntry is one agent in the answer.
type agentStatusEntry struct {
	Name                  string                 `json:"name"`
	Enabled               bool                   `json:"enabled"`
	Paused                bool                   `json:"paused"`
	PausedReason          string                 `json:"paused_reason,omitempty"`
	Conditions            []agentStatusCondition `json:"conditions"`
	LastKick              *time.Time             `json:"last_kick,omitempty"`
	LastKickOutcome       string                 `json:"last_kick_outcome,omitempty"`
	LastKickOutcomeReason string                 `json:"last_kick_outcome_reason,omitempty"`
	RestartCount          int                    `json:"restart_count"`
}

// agentStatusFault is one failed condition of an enabled, unpaused agent.
type agentStatusFault struct {
	Agent     string `json:"agent"`
	Condition string `json:"condition"`
	Reason    string `json:"reason,omitempty"`
	Message   string `json:"message,omitempty"`
}

// agentStatusResponse is written next to the request as .result.json.
type agentStatusResponse struct {
	OK            bool               `json:"ok"`
	SchemaVersion int                `json:"schema_version"`
	Agents        []agentStatusEntry `json:"agents"`
	Faults        []agentStatusFault `json:"faults"`
	Error         string             `json:"error,omitempty"`
	At            string             `json:"at"`
}

// startAgentStatusRequests serves hive-status for the life of the boot.
func (b *boot) startAgentStatusRequests() {
	if b.ctx == nil || b.agentMgr == nil {
		return
	}
	mgr := b.agentMgr
	startAgentStatusRelay(b.ctx, b.logger, agentStatusRequestDir, mgr.AllStatuses)
}

// startAgentStatusRelay polls dir until ctx is done. The returned channel
// closes once the loop has exited.
func startAgentStatusRelay(ctx context.Context, logger *slog.Logger, dir string, statuses func() map[string]*crux.Process) <-chan struct{} {
	done := make(chan struct{})
	if statuses == nil || !github.EnsureRequestDir(logger, "status", dir) {
		close(done)
		return done
	}
	go func() {
		defer close(done)
		t := time.NewTicker(agentStatusPollInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				processAgentStatusRequestsOnce(logger, dir, statuses, time.Now)
			}
		}
	}()
	if logger != nil {
		logger.Info("agent status relay started", "dir", dir)
	}
	return done
}

// processAgentStatusRequestsOnce answers every pending request in dir once.
func processAgentStatusRequestsOnce(logger *slog.Logger, dir string, statuses func() map[string]*crux.Process, now func() time.Time) {
	for _, path := range pendingRequestFiles(dir) {
		handleAgentStatusRequest(logger, path, statuses, now)
	}
	sweepAgentStatusResults(logger, dir, now())
}

// sweepAgentStatusResults removes settled files older than
// agentStatusResultTTL. The queue is 0775|setgid|sticky, so only a file's
// owner or the directory's owner may unlink it: hive-status, running as the
// agent, cannot delete the hive's result, and nothing else would.
func sweepAgentStatusResults(logger *slog.Logger, dir string, now time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		settled := false
		for _, suf := range agentStatusSettledSuffixes {
			if strings.HasSuffix(name, suf) {
				settled = true
				break
			}
		}
		if !settled || e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil || now.Sub(info.ModTime()) < agentStatusResultTTL {
			continue
		}
		path := filepath.Join(dir, name)
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) && logger != nil {
			logger.Warn("agent status relay: cannot sweep settled file", "path", path, "error", err.Error())
		}
	}
}

func handleAgentStatusRequest(logger *slog.Logger, path string, statuses func() map[string]*crux.Process, now func() time.Time) {
	stamp := now().UTC().Format(time.RFC3339)
	data, fileUID, err := github.ReadRequestFileOwner(path)
	if err != nil {
		if github.IsRequestFileRejected(err) {
			_ = os.Rename(path, path+".rejected")
			if logger != nil {
				logger.Warn("agent status relay: REJECTED (unsafe file)", "path", path, "reason", err.Error())
			}
		}
		return
	}
	var req agentStatusRequest
	if err := json.Unmarshal(data, &req); err != nil {
		if github.RequestFileTorn(path, now()) {
			return
		}
		writeRelayResult(path, agentStatusResponse{SchemaVersion: agentStatusSchemaVersion, Error: "invalid JSON: " + err.Error(), At: stamp})
		_ = os.Rename(path, path+".bad")
		return
	}
	procs := statuses()
	if err := authorizeAgentStatus(req.Agent, fileUID, procs); err != nil {
		writeRelayResult(path, agentStatusResponse{SchemaVersion: agentStatusSchemaVersion, Error: "authorization denied: " + err.Error(), At: stamp})
		_ = os.Rename(path, path+".denied")
		if logger != nil {
			logger.Warn("agent status relay: DENIED", "agent", req.Agent, "uid", fileUID, "reason", err.Error())
		}
		return
	}
	resp := buildAgentStatus(procs)
	resp.At = stamp
	writeRelayResult(path, resp)
	_ = os.Remove(path)
}

// authorizeAgentStatus admits a request only from the per-agent UID of the
// agent it names, and only when that agent has the supervisor role. The UID
// must place exactly one agent; a shared UID cannot tell agents apart.
func authorizeAgentStatus(agent string, fileUID int, procs map[string]*crux.Process) error {
	name := strings.TrimSpace(agent)
	if name == "" {
		return fmt.Errorf("no agent named in the request")
	}
	if fileUID <= 0 {
		return fmt.Errorf("the status relay needs per-agent UIDs, and the request file's owner (uid %d) cannot be checked against one", fileUID)
	}
	var owners []string
	for n, p := range procs {
		if p != nil && p.UID > 0 && p.UID == fileUID {
			owners = append(owners, n)
		}
	}
	switch {
	case len(owners) == 0:
		return fmt.Errorf("request file owned by unknown uid %d (not a registered agent)", fileUID)
	case len(owners) > 1:
		sort.Strings(owners)
		return fmt.Errorf("uid %d is shared by agents %s; it cannot identify the caller", fileUID, strings.Join(owners, ", "))
	case owners[0] != name:
		return fmt.Errorf("request claims agent %q but file is owned by agent %q (uid %d)", name, owners[0], fileUID)
	}
	p := procs[name]
	if name != "supervisor" && p.Config.GetBeadRole() != "supervisor" {
		return fmt.Errorf("agent %q does not have the supervisor role; only the supervisor reads agent health", name)
	}
	return nil
}

// buildAgentStatus is the answer for every agent, sorted by name, and the
// faults among them. A fault is a condition with status False on an enabled,
// unpaused agent. Unknown is not a fault (the watchdog could not tell), and
// neither is anything else: restart counts and turn loss are cumulative
// history, not current health.
func buildAgentStatus(procs map[string]*crux.Process) agentStatusResponse {
	resp := agentStatusResponse{OK: true, SchemaVersion: agentStatusSchemaVersion, Agents: []agentStatusEntry{}, Faults: []agentStatusFault{}}
	names := make([]string, 0, len(procs))
	for n, p := range procs {
		if p != nil {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	for _, n := range names {
		p := procs[n]
		e := agentStatusEntry{
			Name:         n,
			Enabled:      p.Config.Enabled,
			Paused:       p.Paused,
			PausedReason: p.PausedReason,
			LastKick:     p.LastKick,
			RestartCount: p.RestartCount,
		}
		switch {
		case p.LastKick == nil:
		case p.KickOutcome.Settled(p.LastKick):
			e.LastKickOutcome, e.LastKickOutcomeReason = p.KickOutcome.Kind, p.KickOutcome.Reason
		default:
			// The current turn has not ended, so it has no outcome yet.
			e.LastKickOutcome = "pending"
		}
		for _, t := range agentStatusConditionTypes {
			c := agentStatusCondition{Type: string(t), Status: string(crux.ConditionUnknown), Reason: "NotObserved"}
			for _, wc := range p.WatchdogConditions {
				if wc.Type != t {
					continue
				}
				c = agentStatusCondition{Type: string(t), Status: string(wc.Status), Reason: wc.Reason, Message: wc.Message}
				if !wc.LastTransitionTime.IsZero() {
					since := wc.LastTransitionTime
					c.Since = &since
				}
				break
			}
			e.Conditions = append(e.Conditions, c)
			if e.Enabled && !e.Paused && c.Status == string(crux.ConditionFalse) {
				resp.Faults = append(resp.Faults, agentStatusFault{Agent: n, Condition: c.Type, Reason: c.Reason, Message: c.Message})
			}
		}
		resp.Agents = append(resp.Agents, e)
	}
	return resp
}
