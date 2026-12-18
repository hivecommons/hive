package ioscan

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"time"
)

// CLIAuthState is what a classifier CLI's own sign-in check reported.
type CLIAuthState int

const (
	// CLIAuthUnknown: the backend has no sign-in check, or the check did
	// not run or answered something other than a clear yes or no. Callers
	// treat it as usable (today's behaviour).
	CLIAuthUnknown CLIAuthState = iota
	// CLIAuthSignedIn: the CLI reported that it is signed in.
	CLIAuthSignedIn
	// CLIAuthSignedOut: the CLI clearly reported that it is not signed in.
	CLIAuthSignedOut
)

// DefaultCLIAuthProbeTimeout bounds one sign-in check.
const DefaultCLIAuthProbeTimeout = 10 * time.Second

// cliAuthStatusSpec is a backend's own non-interactive, read-only sign-in
// check: the arguments that run it and how to read its stdout. It starts no
// model session and no tool.
type cliAuthStatusSpec struct {
	args  []string
	parse func(stdout string) CLIAuthState
}

// cliAuthStatus lists the backends whose CLI has a sign-in check. claude
// auth status prints {"loggedIn": true|false, ...} and exits nonzero when
// signed out. copilot and omp have no such command (omp signs in through
// the auth broker), so they keep the unprobed behaviour.
var cliAuthStatus = map[string]cliAuthStatusSpec{
	"claude": {args: []string{"auth", "status"}, parse: parseClaudeAuthStatus},
}

// parseClaudeAuthStatus reads the loggedIn field of claude auth status.
// Anything but one JSON object with a boolean loggedIn is unknown.
func parseClaudeAuthStatus(stdout string) CLIAuthState {
	obj, err := extractSingleJSONObject(stdout)
	if err != nil {
		return CLIAuthUnknown
	}
	var status struct {
		LoggedIn *bool `json:"loggedIn"`
	}
	if err := json.Unmarshal([]byte(obj), &status); err != nil || status.LoggedIn == nil {
		return CLIAuthUnknown
	}
	if *status.LoggedIn {
		return CLIAuthSignedIn
	}
	return CLIAuthSignedOut
}

// ProbeCLIAuth runs backend's own sign-in check the way the classifier runs
// the CLI (same binary, same scrubbed environment, an empty working
// directory, empty stdin), bounded by DefaultCLIAuthProbeTimeout, so it
// answers for the login the classifier would use on this host. Only the
// signed-in flag is read; the rest of the output is discarded. A backend
// with no check, a timeout, a missing binary or unreadable output is
// CLIAuthUnknown.
func ProbeCLIAuth(ctx context.Context, backend string) CLIAuthState {
	backend = strings.TrimSpace(backend)
	spec, ok := cliToollessArgs[backend]
	if !ok {
		return CLIAuthUnknown
	}
	return probeCLIAuth(ctx, backend, spec.binary, DefaultCLIAuthProbeTimeout)
}

func probeCLIAuth(ctx context.Context, backend, binary string, timeout time.Duration) CLIAuthState {
	check, ok := cliAuthStatus[backend]
	if !ok {
		return CLIAuthUnknown
	}
	dir, err := os.MkdirTemp("", "hive-ioscan-auth-")
	if err != nil {
		return CLIAuthUnknown
	}
	defer func() { _ = os.RemoveAll(dir) }()

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, binary, check.args...)
	cmd.Dir = dir
	cmd.Env = (&CLIChatClient{backend: backend}).env()
	cmd.Stdin = strings.NewReader("")
	stdout := &cappedBuffer{max: cliClassifierMaxOutput}
	cmd.Stdout = stdout
	cmd.Stderr = &cappedBuffer{max: cliClassifierMaxOutput}
	cmd.WaitDelay = cliClassifierWaitDelay
	// A signed-out CLI exits nonzero, so the exit status is not the answer:
	// only the parsed output is.
	_ = cmd.Run()
	if runCtx.Err() != nil {
		return CLIAuthUnknown
	}
	return check.parse(stdout.String())
}
