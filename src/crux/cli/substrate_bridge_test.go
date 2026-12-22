package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/sandbox/substratebridge"
)

func runSubstrateBridge(ctx context.Context, args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	e := &Env{Stdout: &stdout, Stderr: &stderr}
	code := e.Run(ctx, append([]string{SubstrateBridgeCommand}, args...))
	return code, stdout.String(), stderr.String()
}

// TestSubstrateBridgeIsARoutedSubcommand: the default Substrate
// bridge_command names `crux substrate-bridge`, so the verb must reach the
// bridge (a listen error), not fall through to "unknown command" — and it
// must route before the work dir is resolved, like job-bridge.
func TestSubstrateBridgeIsARoutedSubcommand(t *testing.T) {
	t.Setenv(envWorkDir, "")
	t.Setenv("HOME", t.TempDir())
	code, stdout, stderr := runSubstrateBridge(context.Background(), "-listen", "127.0.0.1:-1")
	if code != ExitError {
		t.Fatalf("exit = %d, want %d (stderr %q)", code, ExitError, stderr)
	}
	if !strings.HasPrefix(stderr, "crux: substrate-bridge: ") {
		t.Fatalf("stderr = %q, want the listen error prefixed with crux: substrate-bridge:", stderr)
	}
	if stdout != "" {
		t.Fatalf("stdout = %q, want none before the listener is up", stdout)
	}
}

// TestSubstrateBridgeRefusesBadPortEnv: the actor template exports the
// configured bridge port as HIVE_SUBSTRATE_BRIDGE_PORT; a value that is not
// a port is a usage error naming the variable, not a listen failure on a
// silently different default.
func TestSubstrateBridgeRefusesBadPortEnv(t *testing.T) {
	t.Setenv(substrateBridgePortEnv, "not-a-port")
	code, _, stderr := runSubstrateBridge(context.Background())
	if code != ExitUsage {
		t.Fatalf("exit = %d, want %d (stderr %q)", code, ExitUsage, stderr)
	}
	if !strings.Contains(stderr, "$"+substrateBridgePortEnv+" \"not-a-port\" is not a port") {
		t.Fatalf("stderr = %q, want the bad-port refusal naming $%s", stderr, substrateBridgePortEnv)
	}
}

// freeLoopbackPort reserves a loopback port and gives it back. Another
// process could grab it in the window before the bridge listens; that race
// is accepted the way cmd/apiproxy's tests accept it.
func freeLoopbackPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserving port: %v", err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return port
}

// waitForBridge polls the bridge's health endpoint until it answers.
func waitForBridge(t *testing.T, base string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(base + substratebridge.PathHealth)
		if err == nil {
			resp.Body.Close()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("bridge at %s never answered /healthz", base)
}

// TestSubstrateBridgeServesAKick: with the port arriving through
// HIVE_SUBSTRATE_BRIDGE_PORT (as the actor template sets it) the subcommand
// serves the full kick protocol — workspace in, run, workspace back — and
// exits 0 when the context ends, the way a suspended or deleted actor stops
// its entrypoint.
func TestSubstrateBridgeServesAKick(t *testing.T) {
	port := freeLoopbackPort(t)
	t.Setenv(substrateBridgePortEnv, strconv.Itoa(port))
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "note.txt"), []byte("pushed"), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() {
		code, _, _ := runSubstrateBridge(ctx, "-workspace", workspace)
		done <- code
	}()

	base := "http://127.0.0.1:" + strconv.Itoa(port)
	waitForBridge(t, base)

	// The kick command runs in the workspace the bridge serves; /bin/sh is
	// the actor image's, here the test host's.
	body, err := json.Marshal(substratebridge.RunRequest{Command: []string{"/bin/sh", "-c", "echo ran; cat note.txt"}})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(base+substratebridge.PathRun, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST /run: %v", err)
	}
	var run substratebridge.RunResponse
	if err := json.NewDecoder(resp.Body).Decode(&run); err != nil {
		t.Fatalf("decoding run response: %v", err)
	}
	resp.Body.Close()
	if run.ExitCode != 0 || !strings.Contains(run.Stdout, "ran\npushed") {
		t.Fatalf("run = %+v, want exit 0 and the pushed file's contents on stdout", run)
	}

	// The workspace the bridge packs back is the one it served.
	get, err := http.Get(base + substratebridge.PathWorkspace)
	if err != nil {
		t.Fatalf("GET /workspace: %v", err)
	}
	pulled := t.TempDir()
	if err := substratebridge.Unpack(get.Body, pulled); err != nil {
		t.Fatalf("unpacking pulled workspace: %v", err)
	}
	get.Body.Close()
	if got, _ := os.ReadFile(filepath.Join(pulled, "note.txt")); string(got) != "pushed" {
		t.Fatalf("pulled note.txt = %q, want the pushed contents", got)
	}

	cancel()
	select {
	case code := <-done:
		if code != ExitOK {
			t.Fatalf("exit = %d, want %d after the context ended", code, ExitOK)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("substrate-bridge did not stop when the context ended")
	}
}
