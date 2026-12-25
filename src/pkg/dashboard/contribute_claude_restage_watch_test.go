package dashboard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// hivecommons/hive#26598: the launcher's Claude re-stage watcher must stop
// when its launcher is gone.
//
// `just contribute-hive claude` starts claude_restage_watch
// (bin/claude-login-restage.sh) in the background and kills it in its EXIT
// trap. A launcher that dies without finishing that trap (SIGKILL, or a Ctrl-C
// that lands while the trap is running) left the watcher running for good: it
// went on copying each refreshed host access token into a staging directory no
// container mounts, and printed its audit line into the next relay's terminal.
//
// These tests run the real library under a stand-in launcher that starts the
// watcher exactly as the recipe does, then look at the watcher's process.

const claudeRestageLib = "../../../bin/claude-login-restage.sh"

// claudeRestageWatchLauncher stands in for the contribute-hive recipe: it
// sources the library, starts the watcher in the background with a 1 second
// interval, records the watcher's PID, and then waits the way the recipe
// waits on `logs -f`.
const claudeRestageWatchLauncher = `source "$1"
claude_restage_watch "$2" "$3" 1 &
echo $! > "$4"
while sleep 0.2; do :; done
`

// claudeRestageWatchDriver starts the launcher, optionally kills it with
// SIGKILL (so no trap runs), then polls the watcher for $5 passes of 0.2s. It
// prints "stopped" when the watcher exited by itself and "still-running" when
// it did not, and always removes what it started.
const claudeRestageWatchDriver = `
bash "$1" "$2" "$3/host.json" "$3/staged.json" "$3/watcher.pid" >/dev/null 2>&1 &
launcher=$!
for _ in $(seq 50); do [ -s "$3/watcher.pid" ] && break; sleep 0.1; done
watcher="$(cat "$3/watcher.pid" 2>/dev/null)"
if [ -z "$watcher" ]; then
  kill -KILL "$launcher" 2>/dev/null
  echo "no-watcher"
  exit 0
fi
if [ "$4" = "kill" ]; then
  kill -KILL "$launcher"
  wait "$launcher" 2>/dev/null
fi
state="still-running"
for _ in $(seq "$5"); do
  if ! kill -0 "$watcher" 2>/dev/null; then state="stopped"; break; fi
  sleep 0.2
done
kill -KILL "$launcher" 2>/dev/null
kill "$watcher" 2>/dev/null
echo "$state"
`

// runClaudeRestageWatch returns what the driver printed: "stopped",
// "still-running" or "no-watcher".
func runClaudeRestageWatch(t *testing.T, launcherFate, polls string) string {
	t.Helper()
	lib, err := filepath.Abs(claudeRestageLib)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	launcher := filepath.Join(dir, "launcher.sh")
	if err := os.WriteFile(launcher, []byte(claudeRestageWatchLauncher), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", claudeRestageWatchDriver, "driver", launcher, lib, dir, launcherFate, polls)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("run the re-stage watcher driver: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestClaudeRestageWatchStopsWhenLauncherIsKilled(t *testing.T) {
	got := runClaudeRestageWatch(t, "kill", "30")
	if got != "stopped" {
		t.Errorf("claude_restage_watch 6s after its launcher was killed: got %q, want %q", got, "stopped")
	}
}

func TestClaudeRestageWatchKeepsRunningWhileLauncherLives(t *testing.T) {
	got := runClaudeRestageWatch(t, "keep", "15")
	if got != "still-running" {
		t.Errorf("claude_restage_watch 3s into a live launcher: got %q, want %q", got, "still-running")
	}
}
