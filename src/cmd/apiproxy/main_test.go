package main

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestOpenEventLogIsOwnerOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	f, err := openEventLog(path)
	if err != nil {
		t.Fatalf("openEventLog: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close event log: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat event log: %v", err)
	}
	if got := info.Mode().Perm(); got&0o077 != 0 {
		t.Fatalf("event log permissions = %04o, group/world bits must be clear", got)
	}
	if got := info.Mode().Perm(); got&0o600 != 0o600 {
		t.Fatalf("event log permissions = %04o, want owner read/write", got)
	}
}

func TestOpenEventLogTightensExistingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(path, []byte("{}\n"), 0o644); err != nil {
		t.Fatalf("seed event log: %v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatalf("chmod seed: %v", err)
	}
	f, err := openEventLog(path)
	if err != nil {
		t.Fatalf("openEventLog: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close event log: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat event log: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("pre-existing event log permissions = %04o, want 0600", got)
	}
}

func TestOpenEventLogFailsWhenParentDirMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "events.jsonl")
	f, err := openEventLog(path)
	if err == nil {
		f.Close()
		t.Fatal("openEventLog succeeded, want error for missing parent directory")
	}
	if f != nil {
		t.Fatalf("file = %v, want nil on error", f)
	}
	if _, statErr := os.Stat(path); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("event log must not be created, stat err = %v", statErr)
	}
}

// /dev/null opens for append without error, but fchmod on a root-owned device
// node is refused for an unprivileged caller, which is the only portable way
// to make Chmod fail after OpenFile has already succeeded.
func TestOpenEventLogFailsWhenChmodDenied(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("/dev/null is not available on windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("root may chmod /dev/null; the Chmod error path is unreachable")
	}
	f, err := openEventLog(os.DevNull)
	if err == nil {
		f.Close()
		t.Fatal("openEventLog succeeded, want error when Chmod is denied")
	}
	if f != nil {
		t.Fatalf("file = %v, want nil on error", f)
	}
	if !errors.Is(err, os.ErrPermission) {
		t.Fatalf("err = %v, want a permission error from Chmod", err)
	}
}

func TestDefaultProxyHostIsLoopback(t *testing.T) {
	if defaultProxyHost != "127.0.0.1" {
		t.Fatalf("defaultProxyHost = %q, want loopback 127.0.0.1", defaultProxyHost)
	}
}

// The server must bound the pre-auth windows a remote caller controls: the
// header read completes before the client-auth gate in ServeHTTP runs, so
// without ReadHeaderTimeout a dribbled header holds its connection (and a
// file descriptor) indefinitely, and without IdleTimeout idle keep-alive
// connections accumulate the same way (#28507).
func TestNewHTTPServerBoundsPreAuthWindows(t *testing.T) {
	srv := newHTTPServer("127.0.0.1:9000", http.NotFoundHandler())
	if srv.ReadHeaderTimeout <= 0 {
		t.Fatalf("ReadHeaderTimeout = %v, want a bound on the pre-auth header read", srv.ReadHeaderTimeout)
	}
	if srv.IdleTimeout <= 0 {
		t.Fatalf("IdleTimeout = %v, want idle keep-alive connections reaped", srv.IdleTimeout)
	}
	// The SSE contract: neither whole-request timeout may be set, or a
	// long-lived stream is cut mid-body (same shape as the substrate broker).
	if srv.ReadTimeout != 0 {
		t.Fatalf("ReadTimeout = %v, must stay unset for SSE streams", srv.ReadTimeout)
	}
	if srv.WriteTimeout != 0 {
		t.Fatalf("WriteTimeout = %v, must stay unset for SSE streams", srv.WriteTimeout)
	}
}

func TestClientAuthTokenFromEnvFailsClosedWhenUnset(t *testing.T) {
	getenv := func(key string) string {
		switch key {
		case "ANTHROPIC_API_KEY":
			return "sk-ant"
		default:
			return ""
		}
	}
	token, err := clientAuthTokenFromEnv(getenv)
	if token != "" {
		t.Fatalf("token = %q, want empty when PROXY_AUTH_TOKEN is unset", token)
	}
	if !errors.Is(err, errMissingClientAuthToken) {
		t.Fatalf("err = %v, want errMissingClientAuthToken so the proxy refuses to start", err)
	}
	if !strings.Contains(err.Error(), "PROXY_AUTH_TOKEN") {
		t.Fatalf("error %q must name the required variable", err)
	}
}

func TestClientAuthTokenFromEnvUsesProxyAuthToken(t *testing.T) {
	getenv := func(key string) string {
		switch key {
		case "PROXY_AUTH_TOKEN":
			return "proxy-token"
		case "ANTHROPIC_API_KEY":
			return "sk-ant"
		default:
			return ""
		}
	}
	token, err := clientAuthTokenFromEnv(getenv)
	if err != nil {
		t.Fatalf("unexpected error when PROXY_AUTH_TOKEN is set: %v", err)
	}
	if token != "proxy-token" {
		t.Fatalf("token = %q, want PROXY_AUTH_TOKEN", token)
	}
}

// The upstream key is read from ANTHROPIC_API_KEY only; it must never double as
// the caller-facing gate token.
func TestUpstreamAPIKeyFromEnvIgnoresProxyAuthToken(t *testing.T) {
	getenv := func(key string) string {
		switch key {
		case "PROXY_AUTH_TOKEN":
			return "proxy-token"
		case "ANTHROPIC_API_KEY":
			return "sk-ant-upstream"
		default:
			return ""
		}
	}
	if got := upstreamAPIKeyFromEnv(getenv); got != "sk-ant-upstream" {
		t.Fatalf("upstream key = %q, want ANTHROPIC_API_KEY", got)
	}
}
