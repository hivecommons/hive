package quorumproc

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

// Running the Quorum child as its own user (#27635, problem 1 of #27251).
// Quorum parses untrusted input — Opus and DAVE frames from Discord, Discord
// gateway events — so on a hive with per-agent UID isolation the child runs
// as the entrypoint-provisioned hive-hive-quorum user instead of the hive
// uid: a defect in that path then reaches neither hive's files under /data
// nor the credentials hive holds. Everything in this file is that mode; the
// Options.ExecUser doc in quorumproc.go says when it is active.

// secretFileModeShared is the secret file mode when the child runs as its
// own user: group-readable by that user's private group alone (the runtime
// directory carries the same group), never by the shared group every agent
// uid holds.
const secretFileModeShared = 0o640

// quorumRunAs wraps argv to run as the su-exec user:group spec with the given
// HOME (su-exec resets HOME from passwd) and a private umask: everything the
// child writes is its own, and no other uid — hive's included — needs it.
func quorumRunAs(argv []string, spec, home string) []string {
	wrapped := []string{"su-exec", spec, "env", "HOME=" + home, "sh", "-c", `umask 077 && exec "$@"`, "sh"}
	return append(wrapped, argv...)
}

// signalChild delivers sig to the child. A child running as its own user is
// not the hive uid's to signal, so the signal is delegated through su-exec
// as the child's own user (#27635) — the same way the Spektacular hub
// executor stops a stage CLI it cannot signal directly.
func (s *Supervisor) signalChild(cmd *exec.Cmd, sig syscall.Signal) {
	if s.opts.ExecUser == "" {
		if sig == syscall.SIGKILL {
			_ = cmd.Process.Kill()
			return
		}
		_ = cmd.Process.Signal(sig)
		return
	}
	name := "TERM"
	if sig == syscall.SIGKILL {
		name = "KILL"
	}
	if err := exec.Command("su-exec", s.opts.ExecUser, "sh", "-c", `kill -s "$1" -- "$2"`, "sh", name, strconv.Itoa(cmd.Process.Pid)).Run(); err != nil {
		s.logger.Warn("[meetings] delegating a signal to the quorum child failed", "signal", name, "error", err)
	}
}

// ensureExecRuntimeFiles is ensureRuntimeFiles' exec-user path: the runtime
// directory must still be the one the entrypoint provisioned (see
// checkExecRuntimeDir) before the secrets are rewritten into it.
func (s *Supervisor) ensureExecRuntimeFiles() error {
	if err := s.checkExecRuntimeDir(); err != nil {
		return err
	}
	return s.writeRuntimeFiles()
}

// checkExecRuntimeDir verifies the entrypoint-provisioned runtime directory
// before the secret files are (re)written into it: a directory, group r-x at
// least, closed to the world, and carrying the setgid bit — that bit is what
// makes files hive writes land in the Quorum user's private group, so a
// directory without it would silently widen every secret to the shared group
// all agent uids hold. hive cannot repair any of this itself (it cannot chown
// or chgrp to a group it is not in), so every failure says to restart hive,
// which re-runs the entrypoint's provisioning.
func (s *Supervisor) checkExecRuntimeDir() error {
	fi, err := os.Lstat(s.dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("quorumproc: runtime dir %s is missing; restart hive so the entrypoint re-provisions the Quorum user's directory", s.dir)
	case err != nil:
		return fmt.Errorf("quorumproc: checking runtime dir: %w", err)
	case !fi.IsDir():
		return fmt.Errorf("quorumproc: runtime path %s is not a directory", s.dir)
	case fi.Mode()&os.ModeSetgid == 0:
		return fmt.Errorf("quorumproc: runtime dir %s lost its setgid bit, so files written into it would not carry the Quorum user's group; restart hive so the entrypoint re-provisions it", s.dir)
	case fi.Mode().Perm()&0o007 != 0:
		return fmt.Errorf("quorumproc: runtime dir %s is world-accessible; restart hive so the entrypoint re-provisions it", s.dir)
	case fi.Mode().Perm()&0o050 != 0o050:
		return fmt.Errorf("quorumproc: runtime dir %s is not group-readable and -searchable by the Quorum user; restart hive so the entrypoint re-provisions it", s.dir)
	}
	return nil
}
