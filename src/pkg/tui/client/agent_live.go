package client

// AgentLive is one agent's live state from the `agents` array that
// GET /api/status and both /api/events event types carry. It mirrors the
// fields of dashboard.FrontendAgent (src/pkg/dashboard/server.go) that the
// web dashboard's agent card derives its state word from
// (static-src/js/agent-detail.js stateLabel, agent-cards.js); the wire object
// has some sixty more, which the decoder discards.
type AgentLive struct {
	Name string `json:"name"`

	// Enabled is the config flag, not a runtime state. The server sends it
	// without omitempty because false is the case that matters: it is the only
	// thing that tells "switched off" from "stopped because something broke".
	Enabled bool `json:"enabled"`

	// State is the process state: "running" or "stopped".
	State string `json:"state"`
	// Busy is "working" while a kicked turn is in progress, else "idle".
	Busy       string `json:"busy"`
	AwaitingCI bool   `json:"awaitingCI,omitempty"`
	Starting   bool   `json:"starting,omitempty"`
	OnDemand   bool   `json:"onDemand,omitempty"`

	Paused          bool   `json:"paused"`
	PausedReason    string `json:"pausedReason,omitempty"`
	OperatorStopped bool   `json:"operatorStopped,omitempty"`

	// OffByCadence and UnscheduledInMode both mean the governor will not kick
	// the agent in the current mode.
	OffByCadence      bool `json:"offByCadence"`
	UnscheduledInMode bool `json:"unscheduledInMode"`

	NeedsLogin             bool   `json:"needsLogin"`
	CredentialBridgeBroken bool   `json:"credentialBridgeBroken,omitempty"`
	AuthKnown              bool   `json:"authKnown"`
	AuthAvailable          bool   `json:"authAvailable"`
	QuotaExhausted         bool   `json:"quotaExhausted,omitempty"`
	BackendAuthStatus      string `json:"backendAuthStatus,omitempty"`

	// StructuredStatus is the agent's own report ("BLOCKED", "DONE", ...);
	// BlockedReason is why, when it is BLOCKED.
	StructuredStatus string `json:"structuredStatus,omitempty"`
	BlockedReason    string `json:"blockedReason,omitempty"`
	// Doing is the issue or pull request the agent is on, as "owner/repo#123".
	Doing     string `json:"doing"`
	LastError string `json:"lastError,omitempty"`

	// LastKickAt and NextKickAt are RFC 3339 UTC; empty when there is none.
	LastKickAt string `json:"lastKickAt,omitempty"`
	NextKickAt string `json:"nextKickAt,omitempty"`

	Sandboxed  bool             `json:"sandboxed,omitempty"`
	SandboxRun *AgentSandboxRun `json:"sandboxRun,omitempty"`
}

// AgentSandboxRun is the part of dashboard.FrontendSandboxRun that decides
// whether a sandboxed agent is down. A sandboxed agent has no session between
// kicks, so its health comes from its last run rather than from State.
type AgentSandboxRun struct {
	// Health is ok, failed, node_unhealthy, overdue, ...
	Health string `json:"health"`
	// FailReason is node_unhealthy, waiting_for_node or setup_failed when the
	// run failed for the infrastructure's reason rather than the agent's.
	FailReason string `json:"failReason,omitempty"`
	TimedOut   bool   `json:"timedOut,omitempty"`
}
