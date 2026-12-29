package main

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/meetings/quorumproc"
)

func writeQuorumUIDMap(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func withQuorumUIDMapPaths(t *testing.T, paths []string) {
	t.Helper()
	prev := quorumUIDMapPaths
	quorumUIDMapPaths = paths
	t.Cleanup(func() { quorumUIDMapPaths = prev })
}

// withQuorumPasswd stages the passwd/group/su-exec lookups the resolver
// makes: a user with the given uid, its private group, and su-exec on PATH.
func withQuorumPasswd(t *testing.T, uid string, userErr, groupErr error) {
	t.Helper()
	prevUser, prevGroup, prevPath := quorumLookupUser, quorumLookupGroup, quorumLookPath
	quorumLookupUser = func(name string) (*user.User, error) {
		if userErr != nil {
			return nil, userErr
		}
		return &user.User{Username: name, Uid: uid}, nil
	}
	quorumLookupGroup = func(name string) (*user.Group, error) {
		if groupErr != nil {
			return nil, groupErr
		}
		return &user.Group{Name: name, Gid: "907"}, nil
	}
	quorumLookPath = func(string) (string, error) { return "/usr/local/bin/su-exec", nil }
	t.Cleanup(func() {
		quorumLookupUser, quorumLookupGroup, quorumLookPath = prevUser, prevGroup, prevPath
	})
}

func TestQuorumExecUserWithoutUIDMapRunsAsHive(t *testing.T) {
	withQuorumUIDMapPaths(t, []string{filepath.Join(t.TempDir(), "missing.json")})
	withQuorumPasswd(t, "2007", nil, nil)
	spec, err := quorumExecUser()
	if err != nil || spec != "" {
		t.Fatalf("got %q, %v; want no user switch without a UID map", spec, err)
	}
}

func TestQuorumExecUserFailsClosedWithoutIdentity(t *testing.T) {
	withQuorumUIDMapPaths(t, []string{writeQuorumUIDMap(t, t.TempDir(), "map.json", `{"agents":{"scanner":2001}}`)})
	withQuorumPasswd(t, "2007", nil, nil)
	spec, err := quorumExecUser()
	if err == nil || !strings.Contains(err.Error(), "restart hive") || spec != "" {
		t.Fatalf("got %q, %v; want a fail-closed error when the map lacks the Quorum identity", spec, err)
	}
}

func TestQuorumExecUserFailsClosedWithoutUser(t *testing.T) {
	withQuorumUIDMapPaths(t, []string{writeQuorumUIDMap(t, t.TempDir(), "map.json", `{"agents":{"hive-quorum":2007}}`)})
	withQuorumPasswd(t, "2007", os.ErrPermission, nil)
	if _, err := quorumExecUser(); err == nil || !strings.Contains(err.Error(), "passwd entry") {
		t.Fatalf("got %v; want a passwd error naming the fix", err)
	}
}

func TestQuorumExecUserFailsClosedOnUIDMismatch(t *testing.T) {
	withQuorumUIDMapPaths(t, []string{writeQuorumUIDMap(t, t.TempDir(), "map.json", `{"agents":{"hive-quorum":2007}}`)})
	withQuorumPasswd(t, "2099", nil, nil)
	if _, err := quorumExecUser(); err == nil || !strings.Contains(err.Error(), "uid 2099") {
		t.Fatalf("got %v; want a uid mismatch error", err)
	}
}

func TestQuorumExecUserFailsClosedWithoutGroup(t *testing.T) {
	withQuorumUIDMapPaths(t, []string{writeQuorumUIDMap(t, t.TempDir(), "map.json", `{"agents":{"hive-quorum":2007}}`)})
	withQuorumPasswd(t, "2007", nil, os.ErrNotExist)
	if _, err := quorumExecUser(); err == nil || !strings.Contains(err.Error(), "group entry") {
		t.Fatalf("got %v; want a group error naming the fix", err)
	}
}

func TestQuorumExecUserFailsClosedWithoutSuExec(t *testing.T) {
	withQuorumUIDMapPaths(t, []string{writeQuorumUIDMap(t, t.TempDir(), "map.json", `{"agents":{"hive-quorum":2007}}`)})
	withQuorumPasswd(t, "2007", nil, nil)
	prev := quorumLookPath
	quorumLookPath = func(string) (string, error) { return "", exec.ErrNotFound }
	t.Cleanup(func() { quorumLookPath = prev })
	if _, err := quorumExecUser(); err == nil || !strings.Contains(err.Error(), "su-exec") {
		t.Fatalf("got %v; want a su-exec error", err)
	}
}

func TestQuorumExecUserResolvesUserAndPrivateGroup(t *testing.T) {
	withQuorumUIDMapPaths(t, []string{writeQuorumUIDMap(t, t.TempDir(), "map.json", `{"agents":{"scanner":2001,"hive-quorum":2007}}`)})
	withQuorumPasswd(t, "2007", nil, nil)
	spec, err := quorumExecUser()
	if err != nil {
		t.Fatal(err)
	}
	// user:group with the private group, not the bare user (whose primary
	// group is the one every agent uid shares).
	if want := "hive-hive-quorum:hive-hive-quorum"; spec != want {
		t.Fatalf("spec = %q, want %q", spec, want)
	}
}

// TestQuorumMappedUIDFirstReadableMapWins pins the map choice: the durable
// /data copy is read first and an unparseable map falls through to the
// runtime copy, the way the agent manager picks one.
func TestQuorumMappedUIDFirstReadableMapWins(t *testing.T) {
	dir := t.TempDir()
	garbage := writeQuorumUIDMap(t, dir, "garbage.json", `not json`)
	runtime := writeQuorumUIDMap(t, dir, "runtime.json", `{"agents":{"hive-quorum":2007}}`)
	withQuorumUIDMapPaths(t, []string{garbage, runtime})
	uid, err := quorumMappedUID()
	if err != nil || uid != 2007 {
		t.Fatalf("quorumMappedUID() = %d, %v; want 2007, nil", uid, err)
	}
}

// TestWireMeetingsExecUser pins that wireMeetings hands the supervisor the
// entrypoint-provisioned exec user, home and runtime directory (#27635), and
// that a broken isolation leaves meetings unavailable rather than running
// Quorum as the hive uid.
func TestWireMeetingsExecUser(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "quorum.mjs")
	if err := os.WriteFile(bin, []byte("//"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Meetings: config.MeetingsConfig{
		Enabled: true,
		Quorum:  config.MeetingsQuorumConfig{Binary: bin},
	}}
	fake := &fakeQuorumSup{}
	var got quorumproc.Options
	withQuorumSupervisor(t, func(o quorumproc.Options) (quorumSupervisor, error) {
		got = o
		return fake, nil
	})
	prev := quorumExecUser
	t.Cleanup(func() { quorumExecUser = prev })

	prevDir, prevHome := quorumRuntimeDir, quorumHomeDir
	quorumRuntimeDir, quorumHomeDir = "/run/quorum", "/run/quorum-home"
	t.Cleanup(func() { quorumRuntimeDir, quorumHomeDir = prevDir, prevHome })

	quorumExecUser = func() (string, error) { return "hive-hive-quorum:hive-hive-quorum", nil }
	if sup := wireMeetings(context.Background(), cfg, slog.New(slog.DiscardHandler)); sup == nil || !fake.started {
		t.Fatal("want a started supervisor running as the Quorum user")
	}
	if got.ExecUser != "hive-hive-quorum:hive-hive-quorum" || got.ExecHome != "/run/quorum-home" || got.RuntimeDir != "/run/quorum" {
		t.Fatalf("options carry %+v; want the Quorum user, home and runtime dir", got)
	}
	if got.BeforeStart == nil {
		t.Fatal("the isolated child must wait for the egress proxy before it starts (#27834)")
	}

	// Without isolation the child is the hive uid, which the redirect exempts.
	quorumExecUser = func() (string, error) { return "", nil }
	if sup := wireMeetings(context.Background(), cfg, slog.New(slog.DiscardHandler)); sup == nil || got.BeforeStart != nil {
		t.Fatal("a child running as the hive uid must start without waiting for the proxy")
	}

	quorumExecUser = func() (string, error) { return "", os.ErrPermission }
	var logs bytes.Buffer
	if sup := wireMeetings(context.Background(), cfg, slog.New(slog.NewTextHandler(&logs, nil))); sup != nil {
		t.Fatal("a broken isolation must leave meetings unwired")
	}
	if !strings.Contains(logs.String(), "quorum cannot run under its own user") {
		t.Fatalf("logs %q", logs.String())
	}
}

// #27808: the entrypoint keeps the ttyd socket's directory 0700 for the hive
// uid, so nothing the Quorum user must reach may live inside it: Quorum could
// not read its token file and exited with status 1 on every start. The
// entrypoint must also provision exactly the paths hive uses.
func TestQuorumDirsAreOutsideTheTtydSocketDir(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "deploy", "entrypoint.sh"))
	if err != nil {
		t.Fatal(err)
	}
	script := string(raw)
	m := regexp.MustCompile(`_ttyd_sock_dir="\$\(dirname "\$\{HIVE_TTYD_SOCKET:-([^}]+)\}"\)"`).FindStringSubmatch(script)
	if m == nil {
		t.Fatal("the ttyd socket directory setup moved in entrypoint.sh; update this test")
	}
	if !strings.Contains(script, `chmod 700 "$_ttyd_sock_dir"`) {
		t.Fatal("entrypoint.sh no longer makes the ttyd socket directory 0700; update this test")
	}
	sockDir := filepath.Dir(m[1])
	for _, dir := range []string{quorumRuntimeDir, quorumHomeDir} {
		if strings.HasPrefix(dir+"/", sockDir+"/") {
			t.Errorf("%s is inside %s, which only the hive uid can traverse", dir, sockDir)
		}
	}
	if want := "mkdir -p " + quorumRuntimeDir + " " + quorumHomeDir + "\n"; !strings.Contains(script, want) {
		t.Errorf("entrypoint.sh does not provision the directories hive uses: want %q", want)
	}
}
