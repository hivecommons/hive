//go:build unix

package tui

import (
	"os/exec"
	"syscall"
)

// detachRelay puts a relay launcher in its own session, so it keeps running
// after the TUI exits and a Ctrl-C in the TUI's terminal never reaches it.
func detachRelay(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }
