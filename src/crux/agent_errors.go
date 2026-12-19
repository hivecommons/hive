package crux

import "errors"

// ErrAgentNotFound is what a runtime lookup means by "this agent is not
// defined": the name is unknown to the runtime, so there is no process to ask
// about and none is coming. A caller must not confuse it with a lookup that
// could not answer (a busy manager lock, an unreachable runtime) — that one
// says nothing about the agent, and reading it as "gone" would act on a live
// agent (the claim liveness reaper, hivecommons/hive#25097).
var ErrAgentNotFound = errors.New("agent not found")

// AgentNotFoundError is the not-found shape the runtime returns: it formats as
// the same "agent <name> not found" sentence callers have always seen and
// matches ErrAgentNotFound under errors.Is.
type AgentNotFoundError struct {
	Name string
}

func (e AgentNotFoundError) Error() string { return "agent " + e.Name + " not found" }

// Is reports the sentinel identity without depending on the message text.
func (e AgentNotFoundError) Is(target error) bool { return target == ErrAgentNotFound }
