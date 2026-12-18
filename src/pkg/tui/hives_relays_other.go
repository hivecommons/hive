//go:build !unix

package tui

import "os/exec"

// detachRelay has no session to create here; the launcher runs as a child.
func detachRelay(*exec.Cmd) {}
