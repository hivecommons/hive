package agent

// opencode's launch command builder. v6 keeps the omp, codex, claude and agy
// builders in manager_launch.go and backend_launch_cmd.go.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/hivecommons/hive/crux/config"
)

const ompDefaultApprovalMode = "yolo"

// piKiroExtensionDir is where src/Dockerfile Layer 8.5 installs the
// pi-kiro-api provider package (npm install -g). pi only auto-discovers
// packages under the per-agent ~/.pi/agent directory, so the image-level copy
// is loaded with an explicit -e flag instead of being seeded into each home.
// A var so tests can point it at a temporary directory.
var piKiroExtensionDir = "/usr/local/lib/node_modules/pi-kiro-api"

// piLaunchCmd starts pi with the configured model and, when the image ships
// the pi-kiro-api provider, loads it so kiro-api-key/* models resolve without
// a manual `pi install`. The flag is added only when the package is present,
// so a failed image install degrades to plain pi (Kiro models stay
// unavailable) instead of pi failing on a missing -e path. Nothing under the
// agent's ~/.pi is read or written.
func piLaunchCmd(binary, model string) string {
	cmd := binary + config.ModelFlag(model)
	if _, err := os.Stat(filepath.Join(piKiroExtensionDir, "package.json")); err == nil {
		cmd += " -e " + piKiroExtensionDir
	}
	return cmd
}

// opencodeLaunchCmd starts opencode's TUI for a hive agent. --standalone gives
// each agent its own private server instead of sharing one background service
// across agent UIDs; --auto approves permissions that are not explicitly
// denied, because nobody is attached to an unattended pane to answer a prompt
// (the pod and its egress proxy are the boundary, as for claude and codex). The
// TUI has no --model flag: the model rides in OPENCODE_CONFIG_CONTENT, set by
// agentEnvPairs.
func opencodeLaunchCmd(binary string) string {
	return binary + " --standalone --auto"
}
