package commands

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/hivectl"
)

func TestVersionOffline(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HIVE_CONTRIBUTOR_CONFIG_DIR", dir)
	t.Setenv("HIVE_RELAY_STATUS_FILE", "")
	store := hivectl.NewProfileStore(dir)

	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pid := fmt.Sprintf(`"pid":%d,"started_at":"start","session":"current"`, os.Getpid())
	write(store.RelayPIDPath(), "{"+pid+"}")

	run := func(args ...string) (string, error) {
		t.Helper()
		var out bytes.Buffer
		command := NewRootCommand(strings.NewReader(""), &out, &out)
		command.SetArgs(append([]string{"--server", "://invalid"}, args...))
		err := command.Execute()
		return out.String(), err
	}
	for _, tc := range []struct {
		name, status, want string
	}{
		{name: "missing"},
		{name: "old relay", status: pid},
		{name: "live relay", status: pid + `,"contributor_protocol_version":"2.7"`, want: "2.7"},
		{name: "stale status", status: strings.Replace(pid, "current", "old", 1) + `,"contributor_protocol_version":"2.7"`},
		{name: "malformed protocol", status: pid + `,"contributor_protocol_version":"unknown"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.status != "" {
				write(store.RelayStatusPath(), `{`+tc.status+
					`,"adopted_scope_version":0,"adopted_at":"start","subscriptions":[],"current_task":null,"idle_reason":null}`)
			}
			out, err := run("version", "-o", "json")
			if err != nil {
				t.Fatal(err)
			}
			var got map[string]any
			if err := json.Unmarshal([]byte(out), &got); err != nil {
				t.Fatalf("invalid version JSON %q: %v", out, err)
			}
			if got["schema"] != "hive.version/v1" {
				t.Errorf("schema = %v", got["schema"])
			}
			if version, ok := got["hivectl_version"].(string); !ok || version == "" {
				t.Errorf("hivectl_version = %v", got["hivectl_version"])
			}
			want := any(nil)
			if tc.want != "" {
				want = tc.want
			}
			if version, ok := got["contributor_protocol_version"]; !ok || version != want {
				t.Errorf("contributor_protocol_version = %v (present = %t), want %v", version, ok, want)
			}
		})
	}

	out, err := run("version")
	if err != nil || !strings.Contains(out, "hivectl") || !strings.Contains(out, "contributor protocol: unknown") {
		t.Errorf("version text = %q, error = %v", out, err)
	}
	if _, err := run("version", "-o", "bad"); ExitCode(err) != ExitUsage {
		t.Errorf("invalid output returned %v, want usage error", err)
	}
}
