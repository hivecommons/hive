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

func TestOwnerActionRejectsMissingAndInvalidKeys(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("owner-action must not contact the server: %s %s", r.Method, r.URL.Path)
	}))
	defer server.Close()
	dir := t.TempDir()
	if _, _, err := execute(t, server, "", "owner-action", "keygen"); err == nil {
		t.Error("keygen without --key-file succeeded")
	}
	if _, _, err := execute(t, server, "", "owner-action", "keygen", "--key-file", filepath.Join(dir, "missing", "owner.key")); err == nil {
		t.Error("keygen into a missing directory succeeded")
	}
	if _, _, err := execute(t, server, "", "owner-action", "sign", "--hive", "byo-a--b"); err == nil {
		t.Error("sign without required flags succeeded")
	}

	badKey := filepath.Join(dir, "bad.key")
	if err := os.WriteFile(badKey, []byte("not-hex\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	goodKey := filepath.Join(dir, "good.key")
	if err := os.WriteFile(goodKey, []byte(strings.Repeat("ab", 32)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for name, tc := range map[string]struct {
		key, owner, id string
		ttl            time.Duration
	}{
		"no owner":    {goodKey, "", "", time.Minute},
		"zero ttl":    {goodKey, "alice", "", 0},
		"long id":     {goodKey, "alice", strings.Repeat("x", 129), time.Minute},
		"missing key": {filepath.Join(dir, "absent.key"), "alice", "", time.Minute},
		"bad seed":    {badKey, "alice", "", time.Minute},
	} {
		if _, err := signOwnerAction(tc.key, "byo-a--b", tc.owner, "restart", tc.id, nil, tc.ttl, now); err == nil {
			t.Errorf("%s: signed", name)
		}
	}
}
