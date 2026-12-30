package agent

import "path/filepath"

// agentStateDir is the directory holding the per-agent runtime state files:
// .hive-mode-<name> / .hive-caps-<name> (the enforcement files gh-wrapper.sh
// and the proxy read) and .hive-bootstrap-<name>.txt (the goose bootstrap
// prompt, cat'ed by a launch command built from this same value, so writer and
// reader can never disagree).
//
// A var (not const) as a TEST SEAM, matching the
// ModeFileGlob/CapsFileGlob/SharedRepoParent convention: a test suite running
// on a host that also runs a live hive must never write the live enforcement
// files under /tmp — rewriting /tmp/.hive-mode-<agent> from a test would
// change a REAL agent's GitHub enforcement mode (#4737/#4738). TestMain points
// this at the per-run temp tree. Production value is unchanged.
var agentStateDir = "/tmp"

// ModeFilePath is the per-agent enforcement-mode file crux/proxy reads on the
// request path. Mirrored by bin/gh-wrapper.sh and bin/git-credential-hive.sh,
// which hardcode /tmp/.hive-mode-<agent> and carry a "mirrors" comment there.
func ModeFilePath(name string) string {
	return filepath.Join(agentStateDir, ".hive-mode-"+name)
}

// CapsFilePath is the per-agent capability file crux/proxy reads on the
// request path. Mirrors bin/gh-wrapper.sh's /tmp/.hive-caps-<agent> reads.
func CapsFilePath(name string) string {
	return filepath.Join(agentStateDir, ".hive-caps-"+name)
}
