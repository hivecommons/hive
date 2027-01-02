// Command crux-tmux accepts tmux's command line and runs the sessions on
// libghostty-vt instead of tmux. The agent Manager runs it in place of tmux
// when CRUX_SESSION_BACKEND=libghostty. See docs/crux-tmux.md. Sessions need
// a build with -tags libghostty.
package main

import (
	"os"

	"github.com/hivecommons/hive/crux/agent/tmuxcompat"
)

func main() { os.Exit(tmuxcompat.Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }
