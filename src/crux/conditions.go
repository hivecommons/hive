package crux

import "errors"

// ErrRuntimeUnavailable marks a Runtime call that could not reach the
// runtime at all (a sidecar whose `crux serve` is gone), as opposed to one
// the runtime answered with an error. The in-process runtime never returns
// it. A kick that fails with it was REFUSED, not queued: the host's governor
// re-evaluates on its next tick and the kick is re-derived from current
// state rather than replayed stale (hivecommons/hive#14138 stage 4).
var ErrRuntimeUnavailable = errors.New("crux runtime unavailable")

// ErrGitHubAppNotInstalled means a token mint was asked for while the GitHub
// App has no installation ID (installation_id 0). It is a static operator
// configuration condition, not a transient failure; pkg/github aliases it as
// ErrAppNotInstalled and the runtime classifies it separately.
var ErrGitHubAppNotInstalled = errors.New("github app has no installation for this hive's org")

// ErrAgentIdentityUnprovisioned marks a Start refused because the agent's OS
// identity (hive-<name> user, private group, readable token cache) is missing
// and could not be provisioned at runtime. Only a container restart, which
// reruns the entrypoint's provisioning, fixes it. Callers that cannot use
// errors.Is (a sidecar runtime returns the text only) match on its message.
var ErrAgentIdentityUnprovisioned = errors.New("agent OS identity unprovisioned")

// ConditionReporter receives the runtime's self-reported error conditions:
// a (class, key) pair observed with a message and a scrubbed diagnostics
// excerpt, and cleared when the condition recovers. The runtime opts an
// error site in by naming one of the Class* constants below; what counts as
// reportable (streaks, windows, persistence) and where a report goes is the
// host's business. Hive wires pkg/fleetreport's runtime tracker through
// Manager.SetConditionReporter; a nil reporter drops observations.
type ConditionReporter interface {
	Observe(class, key, message, diagnostics string)
	Clear(class, key string)
}

// Runtime error classes the agent runtime and its watchdog emit. Each is an
// explicit allow-list entry on the host side (pkg/fleetreport.Classes); the
// values are the wire names and must not change.
const (
	ClassRestartStorm             = "restart_storm"
	ClassKickFailedRepeatedly     = "kick_failed_repeatedly"
	ClassDataDiskPressure         = "data_disk_pressure"
	ClassGitHubAppTokenMintFailed = "github_app_token_mint_failed"
	ClassGitHubAppNotInstalled    = "github_app_not_installed"
	// ClassForgeUnreachable: a per-agent token mint failed at the transport
	// layer (dial timeout, connection refused, context deadline) — the GitHub
	// host cannot be reached from the pod. Also reported when a sandbox
	// kick's clone-token mint hits its own short deadline during workspace
	// prep, before any Job exists (hivecommons/hive#26710): that deadline is
	// the host not answering, not a Job terminated at its deadline. The App
	// key and installation are not implicated, so this is kept apart from
	// ClassGitHubAppTokenMintFailed, which would otherwise send the operator
	// off to re-check App permissions during a network outage.
	ClassForgeUnreachable = "forge_unreachable"
	ClassAgentStall       = "agent_stall"
	ClassAgentCrashLoop   = "agent_crash_loop"
	ClassCIPollNudge      = "ci_poll_nudge"
	// A configured Claude caveman plugin references a missing hook script.
	ClassCavemanPluginMissing = "caveman_plugin_missing"
	// ClassSandboxJobNeverStarted: a Job-runtime kick's pod was placed on a
	// node but its sandbox or containers never started within the start grace
	// (a hung container-runtime sandbox or volume mount, hivecommons/hive#22253).
	// It is keyed per (agent, node, pod-start detail) so a bad node or storage
	// backend is reported rather than showing up as an ordinary kick timeout.
	ClassSandboxJobNeverStarted = "sandbox_job_never_started"
	// ClassSandboxJobStartStalled: a Job-runtime kick's pod was placed and kept
	// pulling its images past the extended start grace (hivecommons/hive#22507):
	// a cold node pulling large images or a registry auth/back-off cycle, not a
	// silent node. Keyed like ClassSandboxJobNeverStarted.
	ClassSandboxJobStartStalled = "sandbox_job_start_stalled"
	// ClassSandboxJobDeadlineExceeded: a sandbox Job (a kick or its publish
	// verify Job) ran into its deadline and was terminated. Keyed per
	// (repo, phase) with no agent or pod name, so every agent and every hive
	// that hits the same wall files under one fingerprint.
	ClassSandboxJobDeadlineExceeded = "sandbox_job_deadline_exceeded"
	// ClassSandboxVerifyFailed: the publish.verify commands failed in the
	// sandbox on repeated kicks, so no PR is published. Usually an environment
	// fault (relay, proxy, dependency install), not the agent's change.
	ClassSandboxVerifyFailed = "sandbox_verify_failed"
	// ClassRuntimeUnavailable is raised by the HOST, not the runtime: a
	// sidecar host whose runtime API stopped answering (hivecommons/hive#14138
	// stage 4). The runtime cannot report its own absence.
	ClassRuntimeUnavailable = "crux_runtime_unavailable"
)
