package openspec

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

const versionProbeTimeout = 5 * time.Second

// ProbeResult is what the engine's Probe reports for the dashboard status
// card.
type ProbeResult struct {
	Present bool
	Version string
	Binary  string
}

// Probe reports whether the configured OpenSpec binary is present and which
// version it prints. It uses the cwd-independent `--version` flag, which the
// pinned release answers with the bare version number ("2.3.0"); the
// `version` subcommand is richer but project-scoped in its install report.
func Probe(ctx context.Context, binary string) (ProbeResult, error) {
	binary = strings.TrimSpace(binary)
	if binary == "" {
		binary = "openspec"
	}
	result := ProbeResult{Binary: binary}
	probeCtx, cancel := context.WithTimeout(ctx, versionProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, binary, "--version")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return result, fmt.Errorf("openspec --version: %w (stderr: %s)", err, strings.TrimSpace(stderr.String()))
	}
	result.Present = true
	result.Version = strings.TrimSpace(stdout.String())
	return result, nil
}
