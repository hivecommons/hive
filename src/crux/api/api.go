// Package api is the wire contract of `crux serve` (Crux Stage 3,
// hivecommons/hive#13536; src/docs/design/crux.md "Stage 3"): the request
// and response types, the routes, the event vocabulary and the address forms
// a client and server agree on. It imports only the standard library, so a
// harness that drives the runtime over the API depends on this package and
// nothing of the runtime itself.
//
// The API is HTTP+JSON under /v1. The server listens on a unix socket by
// default and optionally on TCP; TCP always requires a bearer token
// (Authorization: Bearer <token>), the socket requires one only when the
// server was given one. Streams (log follow, runtime events) are
// text/event-stream, one JSON object per `data:` line, `event:` naming the
// type.
//
// The CLI-shaped endpoints mirror one `crux` CLI verb each and the
// crux.Runtime methods that verb maps onto:
//
//	GET  /v1/health                        server is up; agent count
//	GET  /v1/agents                        ps        Observer.AllStatuses
//	POST /v1/agents                        run       Definitions.AddAgent + Lifecycle.Start
//	GET  /v1/agents/{name}                 get       Observer.GetStatus
//	GET  /v1/agents/{name}/logs            logs      Observer.GetOutput / GetBufferOutput / CaptureFullLog
//	GET  /v1/agents/{name}/logs?follow=1   logs -f   Observer.GetBufferOutput, streamed as SSE
//	POST /v1/agents/{name}/kick            kick      Kicker.SendKick
//	POST /v1/agents/{name}/stop            stop      Lifecycle.Stop
//	GET  /v1/events                        —         runtime events as SSE
//
// {name} is a name or ID; the server resolves it with Observer.ResolveAgent.
//
// The rest of crux.Runtime (hivecommons/hive#14138, stage 3) is in
// runtime.go: one route per family or read, and RuntimeRoutes, the table that
// maps every Runtime method to its route.
package api

import (
	"encoding/json"
	"time"
)

// Version is the API version every route is prefixed with.
const Version = "v1"

// Routes. Agent routes take the agent's name or ID in place of {name}; use
// AgentPath and friends to build them.
const (
	PathHealth = "/" + Version + "/health"
	PathAgents = "/" + Version + "/agents"
	PathEvents = "/" + Version + "/events"
)

// AgentPath is the route of one agent.
func AgentPath(name string) string { return PathAgents + "/" + name }

// LogsPath is the route of one agent's logs.
func LogsPath(name string) string { return AgentPath(name) + "/logs" }

// KickPath is the route that kicks one agent.
func KickPath(name string) string { return AgentPath(name) + "/kick" }

// StopPath is the route that stops one agent.
func StopPath(name string) string { return AgentPath(name) + "/stop" }

// Log sources, the `source` query parameter of the logs route. They are the
// three readers `crux logs` has: the live pane (default), the ring buffer
// (--buffer) and the whole scrollback (--full).
const (
	LogSourcePane   = "pane"
	LogSourceBuffer = "buffer"
	LogSourceFull   = "full"
)

// Query parameters of the logs route.
const (
	QuerySource = "source"
	QueryLines  = "n"
	QueryFollow = "follow"
)

// DefaultLogLines is how many lines the logs route returns when `n` is
// absent; it matches `crux logs`.
const DefaultLogLines = 100

// Media types.
const (
	ContentTypeJSON  = "application/json"
	ContentTypeEvent = "text/event-stream"
)

// Health is the body of GET /v1/health.
type Health struct {
	// Version is the API version the server speaks.
	Version string `json:"version"`
	// Agents is how many definitions the runtime holds.
	Agents int `json:"agents"`
	// Background lists the crux.Background loops the server runs in-process
	// (the Background method names); empty when it runs none.
	Background []string `json:"background,omitempty"`
	// HiveCallback is the hive callback endpoint's reachability when the
	// server was started with one (`crux serve --hive-callback`); absent
	// otherwise. The same state is the hive_callback_unavailable condition
	// on the event stream.
	HiveCallback *HiveCallback `json:"hive_callback,omitempty"`
	// Lanes is the durable lane broker's connection state when the server
	// serves lanes (`crux serve --lanes-config`); absent otherwise. A
	// disconnected broker degrades lane requests (they answer 503) but does
	// not fail health: the agent RPC surface keeps working, so the route
	// keeps its usual status (the Tmux field below still decides a 503) and
	// the field carries the degradation.
	Lanes *LanesHealth `json:"lanes,omitempty"`
	// StartedAt is when the server started and UptimeSeconds how long ago
	// that was at the time of the answer (#14138 stage 4): a supervisor
	// that restarted the server sees the uptime reset.
	StartedAt     time.Time `json:"started_at"`
	UptimeSeconds float64   `json:"uptime_seconds"`
	// Tmux is where tmux resolves on PATH, "" when it does not. Every agent
	// runs inside tmux, so the route answers 503 (with this body) when empty.
	Tmux string `json:"tmux"`
	// Error and Code are set only on a non-2xx answer and share their wire
	// keys with api.Error, so the 503 body also decodes as the Error that
	// Client surfaces in a *StatusError: a caller polling health (the
	// supervisor's WaitReady) sees "tmux not found on PATH", not a bare 503:
	// WaitReady returns that 503 at once instead of polling to its deadline.
	Error string `json:"error,omitempty"`
	Code  string `json:"code,omitempty"`
}

// HiveCallback is the wire form of the callback client's status.
type HiveCallback struct {
	Address   string `json:"address"`
	Reachable bool   `json:"reachable"`
	// LastError is the most recent failure, "" when reachable.
	LastError string `json:"last_error,omitempty"`
	// Since is when the current outage began; absent when reachable.
	Since *time.Time `json:"since,omitempty"`
	// FailedCalls counts calls that failed closed during the current outage.
	FailedCalls int `json:"failed_calls,omitempty"`
	// LastSuccess is when a call last reached hive; absent if never.
	LastSuccess *time.Time `json:"last_success,omitempty"`
}

// LanesHealth is the wire form of the lane broker's NATS connection state.
type LanesHealth struct {
	// State is the broker's NATS connection state, lowercase: connected,
	// reconnecting, disconnected, connecting, draining_subs, draining_pubs
	// or closed.
	State string `json:"state"`
	// Connected is true while the broker holds a live NATS connection.
	Connected bool `json:"connected"`
}

// Process is the wire projection of one agent: what `crux ps --json` prints,
// plus the fields a harness needs to decide what to do next (kick refusals,
// pause provenance, the busy condition). It is a subset of crux.Process by
// design: the full snapshot carries engine-internal state that is neither
// stable nor meaningful off-process.
type Process struct {
	Name    string `json:"name"`
	ID      string `json:"id"`
	State   string `json:"state"`
	Backend string `json:"backend"`
	Model   string `json:"model,omitempty"`
	PID     int    `json:"pid,omitempty"`

	Paused        bool   `json:"paused"`
	PausedReason  string `json:"paused_reason,omitempty"`
	PausedTrigger string `json:"paused_trigger,omitempty"`
	PausedBy      string `json:"paused_by,omitempty"`

	StartedAt    *time.Time `json:"started_at,omitempty"`
	LastKick     *time.Time `json:"last_kick,omitempty"`
	RestartCount int        `json:"restart_count"`

	LastRestartReason  string `json:"last_restart_reason,omitempty"`
	KickRefused        bool   `json:"kick_refused,omitempty"`
	KickRefusalReason  string `json:"kick_refusal_reason,omitempty"`
	KicksUndeliverable int    `json:"kicks_undeliverable,omitempty"`
	BusyCondition      string `json:"busy_condition,omitempty"`
	StartFailureClass  string `json:"start_failure_class,omitempty"`
	// KickOutcome is the kind of the agent's most recent kicked turn, as
	// reported by the kick-outcome classifier. It is empty when no kick has
	// been delivered, or when the recorded outcome belongs to an earlier
	// kick. Used by the dashboard agent card to show what the agent last did.
	KickOutcome string `json:"kickOutcome,omitempty"`
}

// ProcessList is the body of GET /v1/agents, sorted by name.
type ProcessList struct {
	Processes []Process `json:"processes"`
}

// RunRequest is the body of POST /v1/agents. Name is required. Definition,
// when present, is an agent definition document in the runtime's own
// configuration shape (the JSON form of crux/config.AgentConfig, which is
// the per-agent overlay hive reads from agents_dir) and is registered with
// Definitions.AddAgent before Lifecycle.Start; Name must then match
// ^[a-z0-9][a-z0-9_-]*$ (at most 64 characters) and not already be defined
// on the server (409 CodeConflict otherwise: the runtime does not replace a
// definition). The server fills the defaults a start depends on (id and
// role from Name, replicas 1, enabled unless the document says otherwise);
// everything else is the caller's. Without a definition, Name (or an agent
// ID) must already be defined on the server. Parsing the portable
// AgentDefinition format is the caller's job, as it is the host's job for
// the CLI.
type RunRequest struct {
	Name       string          `json:"name"`
	Definition json.RawMessage `json:"definition,omitempty"`
}

// KickRequest is the body of POST /v1/agents/{name}/kick. Async selects
// Kicker.SendKickAsync; the response's Started then says whether delivery
// began, and GET /v1/agents/{name}/kick reports the dispatch.
type KickRequest struct {
	Message string `json:"message"`
	Async   bool   `json:"async,omitempty"`
	// Source records the kick's origin on its kick record
	// (Kicker.SendKickWithSource); empty means unattributed.
	Source string `json:"source,omitempty"`
	// KickID optionally carries the caller's kick id
	// (hivecommons/hive#28931) so a remote runtime stamps the same id on
	// its agent.send_kick span — and on the queued record, when the kick
	// lands in the sandbox queue — as the caller stamped on its agent.kick
	// span and audit records. Empty means the runtime mints its own. Read
	// only by runtimes implementing crux.ContextKicker, and never on the
	// async path.
	KickID string `json:"kick_id,omitempty"`
}

// AgentResponse is the body of a successful run, kick, stop or other
// per-agent action: the resolved agent name and its snapshot after the
// action. Started is set only for an async kick.
type AgentResponse struct {
	Agent   string   `json:"agent"`
	Process *Process `json:"process,omitempty"`
	Started *bool    `json:"started,omitempty"`
}

// Logs is the body of GET /v1/agents/{name}/logs without follow. Lines is
// set for the pane and buffer sources; Header and Content for full.
type Logs struct {
	Agent   string   `json:"agent"`
	Source  string   `json:"source"`
	Header  string   `json:"header,omitempty"`
	Lines   []string `json:"lines,omitempty"`
	Content string   `json:"content,omitempty"`
}

// LogChunk is one `data:` record of a followed log stream: the lines
// appended to the ring buffer since the previous chunk.
type LogChunk struct {
	Agent string   `json:"agent"`
	Lines []string `json:"lines"`
}

// Event is one `data:` record of GET /v1/events. Type is one of the Event*
// constants; Agent is empty for runtime-wide events. State carries the new
// state for EventState; Detail is free text for the kick relay. Data is the
// typed payload of the observer events in runtime.go (KickOutcome,
// PauseTransition, ...), absent for the lifecycle events.
type Event struct {
	Time   time.Time       `json:"time"`
	Type   string          `json:"type"`
	Agent  string          `json:"agent,omitempty"`
	State  string          `json:"state,omitempty"`
	Detail string          `json:"detail,omitempty"`
	Data   json.RawMessage `json:"data,omitempty"`
}

// Event types. The lifecycle ones are emitted by the server for actions it
// performed; EventState is emitted when the server observes an agent's state
// change for any reason (crash, restart, pause); EventKick relays the
// runtime's kick observer (Kicker.SetKickObserver) with the observer's event
// name in Detail.
const (
	EventStarted = "agent.started"
	EventStopped = "agent.stopped"
	EventKicked  = "agent.kicked"
	EventState   = "agent.state"
	EventKick    = "agent.kick"
	// EventLog is the type of every record on a followed log stream.
	EventLog = "agent.log"
)

// Error is the body of every non-2xx response.
type Error struct {
	// Error is the message.
	Error string `json:"error"`
	// Code is a stable machine-readable kind; see the Code* constants.
	Code string `json:"code,omitempty"`
}

// Error codes.
const (
	CodeUnauthorized = "unauthorized"
	CodeBadRequest   = "bad_request"
	CodeNotFound     = "not_found"
	// CodeConflict is a run with a definition for a name the server already
	// holds; the runtime does not replace definitions.
	CodeConflict = "conflict"
	CodeRuntime  = "runtime_error"
	// CodeUnavailable is a server that is up but cannot serve: GET /v1/health
	// answers 503 with it when tmux is missing from PATH.
	CodeUnavailable = "unavailable"
)
