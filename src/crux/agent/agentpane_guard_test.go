package agent

import "github.com/hivecommons/hive/crux/internal/testutil"

// hivecommons/hive#24860: these tests drive real tmux, which can kill the
// session of the agent pane running them.
func init() { testutil.GuardAgentPane() }
