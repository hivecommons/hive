package commands

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/hivectl"
)

// relayLogsDocker stands in for docker: every container except the one named
// *.3 runs, and a log is one line on each output stream. $RELAY_LOGS_CALLS
// receives the logs calls.
const relayLogsDocker = `#!/bin/sh
for last; do :; done
case "$1" in
  inspect) case "$last" in *.3) echo false ;; *) echo true ;; esac ;;
  logs)
    echo "$*" >>"$RELAY_LOGS_CALLS"
    echo "out of $last"
    printf "err of $last" >&2 ;;
esac
`

// relayLogsHarness has the saved relay acme-opus, and an instance directory
// with a relay PID record for each given name.
func relayLogsHarness(t *testing.T, records map[string]string) (h *hivesHarness, calls string) {
	t.Helper()
	h = newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(relayLogsDocker), 0o755); err != nil {
		t.Fatal(err)
	}
	calls = filepath.Join(bin, "calls")
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	t.Setenv("RELAY_LOGS_CALLS", calls)
	for name, record := range records {
		path := hivectl.NewProfileStore(h.dir).InstanceStore(name).RelayPIDPath()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(record), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return h, calls
}

func relayLogsRecord(name string) string {
	return `{"pid":1,"container_runtime":"docker","container_name":"hive-contributor-` + name + `"}`
}

func TestRelayLogsMergesEveryRunningCopy(t *testing.T) {
	h, calls := relayLogsHarness(t, map[string]string{
		"acme-opus":   relayLogsRecord("acme-opus"),
		"acme-opus.2": relayLogsRecord("acme-opus.2"),
		"acme-opus.3": relayLogsRecord("acme-opus.3"), // not running
	})
	if err := h.run(t, "", "relay", "logs", "acme-opus", "--tail", "5"); err != nil {
		t.Fatalf("relay logs acme-opus: %v", err)
	}
	for _, want := range []string{
		"[acme-opus] out of hive-contributor-acme-opus\n",
		"[acme-opus] err of hive-contributor-acme-opus\n",
		"[acme-opus.2] out of hive-contributor-acme-opus.2\n",
		"[acme-opus.2] err of hive-contributor-acme-opus.2\n",
	} {
		if !strings.Contains(h.out.String(), want) {
			t.Fatalf("relay logs printed %q, want it to contain %q", h.out.String(), want)
		}
	}
	if strings.Contains(h.out.String(), "acme-opus.3") {
		t.Fatalf("relay logs printed %q, want nothing from the stopped copy", h.out.String())
	}
	got, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "logs --tail 5 -f hive-contributor-acme-opus.2\n") {
		t.Fatalf("docker calls = %q, want the log followed from its last 5 lines", got)
	}
}

func TestRelayLogsOfOneCopy(t *testing.T) {
	h, calls := relayLogsHarness(t, map[string]string{
		"acme-opus":   relayLogsRecord("acme-opus"),
		"acme-opus.2": relayLogsRecord("acme-opus.2"),
	})
	if err := h.run(t, "", "relay", "logs", "acme-opus.2", "--follow=false"); err != nil {
		t.Fatalf("relay logs acme-opus.2: %v", err)
	}
	got, err := os.ReadFile(calls)
	if err != nil {
		t.Fatalf("relay logs acme-opus.2 read no log: %v", err)
	}
	if string(got) != "logs --tail 20 hive-contributor-acme-opus.2\n" {
		t.Fatalf("docker calls = %q, want one call for copy 2 that does not follow", got)
	}
}

func TestRelayLogsRefusesWhatHasNoContainerLog(t *testing.T) {
	for _, tc := range []struct{ name, record, want string }{
		{"stopped", "", "is not running"},
		{"native", `{"pid":` + relayLogsOwnPID() + `,"log_file":"/tmp/relay.log"}`, "/tmp/relay.log"},
		{"krun", `{"pid":1,"mode":"krun","container_runtime":"docker","container_name":"hive-contributor-acme-opus"}`, "docker attach hive-contributor-acme-opus"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			records := map[string]string{}
			if tc.record != "" {
				records["acme-opus"] = tc.record
			}
			h, _ := relayLogsHarness(t, records)
			err := h.run(t, "", "relay", "logs", "acme-opus")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("relay logs of a %s relay: err = %v, want it to contain %q", tc.name, err, tc.want)
			}
		})
	}
}

func relayLogsOwnPID() string { return strconv.Itoa(os.Getpid()) }
