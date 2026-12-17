package fleetreport

import "github.com/hivecommons/hive/internal/testutil"

// hivecommons/hive#24860: this package's tests run scripts or tmux, which can
// kill the session of the agent pane running them.
func init() { testutil.GuardAgentPane() }
