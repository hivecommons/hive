package hivectl

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func relayTZArg(t *testing.T) (string, bool) {
	t.Helper()
	p, _ := newRelayTestPlan(t, "copilot")
	args, err := p.containerEnvArgs(context.Background(), &relayBackendStage{}, &relayLaunchStaging{})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range args {
		if v, ok := strings.CutPrefix(a, "-e=TZ="); ok {
			return v, true
		}
	}
	return "", false
}

func TestContainerEnvArgsPassHostTimeZone(t *testing.T) {
	dir := t.TempDir()
	zone := filepath.Join(dir, "usr", "share", "zoneinfo", "America", "New_York")
	if err := os.MkdirAll(filepath.Dir(zone), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(zone, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "localtime")
	if err := os.Symlink(zone, link); err != nil {
		t.Fatal(err)
	}
	old := relayLocaltimePath
	t.Cleanup(func() { relayLocaltimePath = old })

	relayLocaltimePath = link
	t.Setenv("TZ", "")
	if got, ok := relayTZArg(t); !ok || got != "America/New_York" {
		t.Errorf("TZ from /etc/localtime = %q, %v; want America/New_York", got, ok)
	}

	t.Setenv("TZ", ":Europe/Paris")
	if got, _ := relayTZArg(t); got != "Europe/Paris" {
		t.Errorf("a TZ the person set must win, got %q", got)
	}

	for _, bad := range []string{"/etc/passwd", "../x", "a b", "UTC;rm"} {
		t.Setenv("TZ", bad)
		if got, ok := relayTZArg(t); ok {
			t.Errorf("unusable TZ %q must not be passed, got %q", bad, got)
		}
	}

	t.Setenv("TZ", "")
	relayLocaltimePath = filepath.Join(dir, "missing")
	if got, ok := relayTZArg(t); ok {
		t.Errorf("an unfindable zone must pass no TZ, got %q", got)
	}

	// A link whose zone file is missing still names its zone, as the
	// Justfile's readlink -f does.
	dangling := filepath.Join(dir, "dangling")
	if err := os.Symlink(filepath.Join(dir, "usr", "share", "zoneinfo", "Mars", "Olympus"), dangling); err != nil {
		t.Fatal(err)
	}
	relayLocaltimePath = dangling
	if got, ok := relayTZArg(t); !ok || got != "Mars/Olympus" {
		t.Errorf("TZ from a dangling /etc/localtime = %q, %v; want Mars/Olympus", got, ok)
	}
}
