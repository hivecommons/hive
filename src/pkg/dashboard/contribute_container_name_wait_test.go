package dashboard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// containerNameWaitBlock returns contribute-hive's wait for a named relay's
// previous container (#28179), with its limit cut to two seconds.
func containerNameWaitBlock(t *testing.T) string {
	t.Helper()
	src := justfileSource(t)
	start := strings.Index(src, "# #28179: a relay's previous container")
	if start < 0 {
		t.Fatal("contribute-hive does not wait for the previous container's name")
	}
	end := strings.Index(src[start:], `RUNTIME_FLAGS=""`)
	if end < 0 {
		t.Fatal("end of the container name wait not found in the Justfile")
	}
	// Its EXIT trap force-removes the name, so the wait must come first.
	if trap := strings.Index(src, "trap cleanup_container EXIT"); trap < start {
		t.Fatal("the container name wait must run before the cleanup trap is installed")
	}
	block := src[start : start+end]
	for old, repl := range map[string]string{
		`{{ "{{" }}`: "{{", `{{ "}}" }}`: "}}",
		"NAME_WAIT_SECONDS=30": "NAME_WAIT_SECONDS=2",
	} {
		block = strings.ReplaceAll(block, old, repl)
	}
	return block
}

func TestContributeHiveWaitsForThePreviousContainersName(t *testing.T) {
	// The fake runtime reports STATUS until GONE_AFTER inspects have been
	// made (0 = never) or the container is removed.
	const fake = `#!/usr/bin/env bash
dir="$(dirname "$0")"
if [ "$1" = container ]; then
  echo x >> "$dir/inspects"
  [ -e "$dir/removed" ] && exit 1
  [ "$GONE_AFTER" -gt 0 ] && [ "$(wc -l < "$dir/inspects")" -ge "$GONE_AFTER" ] && exit 1
  echo "$STATUS"
elif [ "$1" = rm ]; then
  echo "$*" >> "$dir/removed"
fi
`
	for _, tt := range []struct {
		name, status, goneAfter, keep string
		wantErr                       bool
		wantRemove                    string
	}{
		{name: "free", goneAfter: "1"},
		{name: "removal in progress", status: "removing", goneAfter: "3"},
		{name: "stopped leftover", status: "exited", goneAfter: "0", wantRemove: "rm hive-contributor-acme"},
		{name: "kept container", status: "exited", goneAfter: "0", keep: "true", wantErr: true},
		{name: "still running", status: "running", goneAfter: "0", wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			docker := filepath.Join(dir, "docker")
			if err := os.WriteFile(docker, []byte(fake), 0o755); err != nil {
				t.Fatal(err)
			}
			script := "set -euo pipefail\nRUNTIME='" + docker + "'\nHIVE_CONTRIBUTOR_INSTANCE=acme\n" +
				containerNameWaitBlock(t) + "echo reached-the-end\n"
			cmd := exec.Command("bash", "-c", script)
			cmd.Env = append(os.Environ(), "STATUS="+tt.status, "GONE_AFTER="+tt.goneAfter, "HIVE_KEEP_CONTAINER="+tt.keep)
			out, err := cmd.CombinedOutput()

			removed, _ := os.ReadFile(filepath.Join(dir, "removed"))
			if got := strings.TrimSpace(string(removed)); got != tt.wantRemove {
				t.Errorf("removed = %q, want %q", got, tt.wantRemove)
			}
			if tt.wantErr {
				if err == nil || !strings.Contains(string(out), "hive-contributor-acme is still taken") {
					t.Errorf("err = %v, output = %q, want the taken name explained", err, out)
				}
				return
			}
			if err != nil || !strings.Contains(string(out), "reached-the-end") {
				t.Errorf("err = %v, output = %q, want the launch to carry on", err, out)
			}
		})
	}
}
