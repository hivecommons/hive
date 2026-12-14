package speckit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

const versionProbeTimeout = 10 * time.Second

// ProbeResult is what the engine's Probe reports for the dashboard status
// card.
type ProbeResult struct {
	Present bool
	Version string
	Binary  string
}

// versionReport is the subset of the `specify version --json` output
// (github/spec-kit src/specify_cli/command_version.py) the probe reads: the
// CLI's own version under cli_version.
type versionReport struct {
	CLIVersion string `json:"cli_version"`
}

// Probe reports whether the configured specify binary is present and which
// version it reports. It uses the cwd-independent `specify version --json`:
// the pinned release answers with the full version envelope
// ({cli_version, runtime, system, features}) on stdout and exit 0.
func Probe(ctx context.Context, binary string) (ProbeResult, error) {
	binary = strings.TrimSpace(binary)
	if binary == "" {
		binary = "specify"
	}
	result := ProbeResult{Binary: binary}
	probeCtx, cancel := context.WithTimeout(ctx, versionProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, binary, "version", "--json")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return result, fmt.Errorf("specify version --json: %w (stderr: %s)", err, strings.TrimSpace(stderr.String()))
	}
	var report versionReport
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &report); err != nil {
		return result, fmt.Errorf("specify version --json: parsing cli_version: %w", err)
	}
	result.Present = true
	result.Version = strings.TrimSpace(report.CLIVersion)
	return result, nil
}
