package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOwnerActionKeygenAndSignVerify(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("owner-action must not contact the server: %s %s", r.Method, r.URL.Path)
	}))
	defer server.Close()
	keyFile := filepath.Join(t.TempDir(), "owner.key")

	out, _, err := execute(t, server, "", "owner-action", "keygen", "--key-file", keyFile)
	if err != nil {
		t.Fatalf("keygen: %v", err)
	}
	if info, err := os.Stat(keyFile); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("key file mode = %v, %v; want 0600", info, err)
	}
	_, pubLine, ok := strings.Cut(out, `owner_action_public_key: "`)
	if !ok {
		t.Fatalf("keygen output lacks the public key:\n%s", out)
	}
	pub, _, _ := strings.Cut(pubLine, `"`)
	if _, _, err := execute(t, server, "", "owner-action", "keygen", "--key-file", keyFile); err == nil {
		t.Fatal("keygen overwrote an existing key")
	}

	out, _, err = execute(t, server, "", "owner-action", "sign", "--key-file", keyFile,
		"--hive", "byo-alice--demo", "--owner", "alice", "--kind", "upgrade", "--arg", "channel=stable")
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	var req ownerActionRequest
	if err := json.Unmarshal([]byte(out), &req); err != nil {
		t.Fatalf("sign output %q: %v", out, err)
	}
	if !strings.HasPrefix(req.ID, "oa-") || req.Kind != "upgrade" || req.Args["channel"] != "stable" || req.Approval == nil {
		t.Fatalf("request = %+v", req)
	}
	now := time.Now()
	if !req.Approval.Verify(pub, "byo-alice--demo", req.ID, "upgrade", req.Args, "alice", now) {
		t.Fatal("hive would reject the signed approval")
	}
	for name, ok := range map[string]bool{
		"other hive":  req.Approval.Verify(pub, "byo-alice--other", req.ID, "upgrade", req.Args, "alice", now),
		"other args":  req.Approval.Verify(pub, "byo-alice--demo", req.ID, "upgrade", map[string]string{"channel": "edge"}, "alice", now),
		"other owner": req.Approval.Verify(pub, "byo-alice--demo", req.ID, "upgrade", req.Args, "mallory", now),
	} {
		if ok {
			t.Errorf("approval verified for %s", name)
		}
	}
}

func TestOwnerActionSignRejectsBadInput(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "owner.key")
	if err := os.WriteFile(keyFile, []byte(strings.Repeat("ab", 32)), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for name, tc := range map[string]struct {
		hive, kind string
		args       []string
		ttl        time.Duration
	}{
		"hosted hive":  {"hive-1", "restart", nil, time.Minute},
		"unknown kind": {"byo-a--b", "shell", nil, time.Minute},
		"long ttl":     {"byo-a--b", "restart", nil, 16 * time.Minute},
		"bad arg":      {"byo-a--b", "breaker", []string{"engage"}, time.Minute},
	} {
		if _, err := signOwnerAction(keyFile, tc.hive, "alice", tc.kind, "", tc.args, tc.ttl, now); err == nil {
			t.Errorf("%s: signed", name)
		}
	}
	req, err := signOwnerAction(keyFile, "byo-a--b", "alice", "restart", "fixed", nil, time.Minute, now)
	if err != nil || req.ID != "fixed" || req.Args != nil || !req.Approval.ValidAt(now) {
		t.Fatalf("restart = %+v, %v", req, err)
	}
}
