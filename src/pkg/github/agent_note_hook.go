package github

// AgentNoteFunc receives an agent comment the issue-request relay delivered
// on an issue or PR: the repo as the request named it, the item number, the
// agent and the body. The red-CI fix loop records it so it can stop
// re-dispatching a head the fixer said is blocked on a person's decision,
// and quote the fixer's note when it escalates (hivecommons/hive#22265).
type AgentNoteFunc func(repo string, number int, agent, body string)

// SetAgentNoteHook installs the relay's agent-note hook. Call it once at
// startup, before the issue-request watcher runs; nil removes it.
func (c *Client) SetAgentNoteHook(fn AgentNoteFunc) {
	if c == nil {
		return
	}
	c.agentNote = fn
}
