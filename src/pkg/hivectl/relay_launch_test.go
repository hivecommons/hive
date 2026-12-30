package hivectl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/hivecommons/hive/internal/testutil"
)

// relay_launch_test.go pins the checkout-free launch body of `relay start`
// (#24866): the staging decisions, the container and helper argv, and the
// cleanup contract (H6: whatever the container wrote dies with it). Every
// runtime invocation goes through a fake, so no test needs docker, podman or
// a network.

// ── pure helpers ───────────────────────────────────────────────────────────

func TestRelayEnvFileLine(t *testing.T) {
	for _, tt := range []struct {
		line  string
		key   string
		value string
		ok    bool
	}{
		{line: "AGENT_BACKEND=codex", key: "AGENT_BACKEND", value: "codex", ok: true},
		{line: "export AGENT_MODEL=claude-opus-4-6", key: "AGENT_MODEL", value: "claude-opus-4-6", ok: true},
		{line: "HIVE_HUB=\"wss://hive.example/contribute\"", key: "HIVE_HUB", value: "wss://hive.example/contribute", ok: true},
		{line: "TOKEN='single'", key: "TOKEN", value: "single", ok: true},
		{line: "# a comment", ok: false},
		{line: "", ok: false},
		{line: "not-an-assignment", ok: false},
		{line: "=novalue", ok: false},
	} {
		key, value, ok := relayEnvFileLine(tt.line)
		if ok != tt.ok || key != tt.key || value != tt.value {
			t.Errorf("relayEnvFileLine(%q) = %q, %q, %v; want %q, %q, %v", tt.line, key, value, ok, tt.key, tt.value, tt.ok)
		}
	}
}

func TestRelayRelocateHub(t *testing.T) {
	for _, tt := range []struct{ in, want string }{
		{"wss://acme.hive.kubestellar.io/contribute", "wss://acme.hive.hivecommons.dev/contribute"},
		{"wss://hive.kubestellar.io/contribute", "wss://hive.hivecommons.dev/contribute"},
		{"wss://hive.hivecommons.dev/contribute", "wss://hive.hivecommons.dev/contribute"},
		{"wss://unrelated.example/contribute", "wss://unrelated.example/contribute"},
	} {
		if got := relayRelocateHub(tt.in); got != tt.want {
			t.Errorf("relayRelocateHub(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestApplyRelayQuotaReserve(t *testing.T) {
	path := filepath.Join(t.TempDir(), "contributor.env")
	if err := os.WriteFile(path, []byte("AGENT_BACKEND=codex\nHIVE_CONTRIBUTOR_QUOTA_MIN_REMAINING_PCT=5\nAGENT_MODEL=gpt\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := applyRelayQuotaReserve(path, "25"); err != nil {
		t.Fatalf("apply: %v", err)
	}
	data, _ := os.ReadFile(path)
	text := string(data)
	if strings.Count(text, "HIVE_CONTRIBUTOR_QUOTA_MIN_REMAINING_PCT=") != 1 || !strings.Contains(text, "HIVE_CONTRIBUTOR_QUOTA_MIN_REMAINING_PCT=25\n") {
		t.Fatalf("reserve not replaced exactly once:\n%s", text)
	}
	if !strings.Contains(text, "AGENT_MODEL=gpt") || !strings.Contains(text, "AGENT_BACKEND=codex") {
		t.Fatalf("other lines lost:\n%s", text)
	}
	if err := applyRelayQuotaReserve(path, "101"); err == nil {
		t.Fatal("an out-of-range reserve must be refused")
	}
	if err := applyRelayQuotaReserve(path, "abc"); err == nil {
		t.Fatal("a non-numeric reserve must be refused")
	}
}

func TestClaudeStagedCredentialUsable(t *testing.T) {
	now := time.UnixMilli(2_000_000_000_000)
	write := func(body string) string {
		path := filepath.Join(t.TempDir(), ".credentials.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	unexpired := fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"t","expiresAt":%d}}`, now.UnixMilli()+1000)
	expired := fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"t","expiresAt":%d}}`, now.UnixMilli()-1000)
	noExpiry := `{"claudeAiOauth":{"accessToken":"t"}}`
	if !claudeStagedCredentialUsable(write(unexpired), now) {
		t.Error("an unexpired access token is usable")
	}
	if !claudeStagedCredentialUsable(write(noExpiry), now) {
		t.Error("a token with no recorded expiry is usable")
	}
	if claudeStagedCredentialUsable(write(expired), now) {
		t.Error("an expired access token is not usable in the container (#22403): the staged copy has no refresh token")
	}
	if claudeStagedCredentialUsable(write(`{}`), now) {
		t.Error("a file without a login is not usable")
	}
	if claudeStagedCredentialUsable(filepath.Join(t.TempDir(), "missing"), now) {
		t.Error("a missing file is not usable")
	}
	refreshable := write(`{"claudeAiOauth":{"accessToken":"t","refreshToken":"r"}}`)
	if !claudeHostLoginRefreshable(refreshable) {
		t.Error("a login carrying a refresh token is host-refreshable")
	}
	if claudeHostLoginRefreshable(write(unexpired)) {
		t.Error("a login without a refresh token is not host-refreshable")
	}
}

func TestRelayTruthyAndInstanceName(t *testing.T) {
	for _, v := range []string{"1", "true", "TRUE", "yes", "on"} {
		if !relayTruthy(v) {
			t.Errorf("relayTruthy(%q) = false", v)
		}
	}
	for _, v := range []string{"", "0", "false", "off", "maybe"} {
		if relayTruthy(v) {
			t.Errorf("relayTruthy(%q) = true", v)
		}
	}
	for _, name := range []string{"acme", "Acme-2", "a.b_c-d", strings.Repeat("x", 64)} {
		if !relayValidInstanceName(name) {
			t.Errorf("relayValidInstanceName(%q) = false", name)
		}
	}
	for _, name := range []string{"", ".", "..", strings.Repeat("x", 65), "has space", "has/slash"} {
		if relayValidInstanceName(name) {
			t.Errorf("relayValidInstanceName(%q) = true", name)
		}
	}
}

// ── argv builders ──────────────────────────────────────────────────────────

func TestRelayHelperArgv(t *testing.T) {
	spec := relayHelperSpec{
		runtime: "podman", image: "img:tag", uid: 501, gid: 20,
		entrypoint: "node",
		mounts: []relayHelperMount{
			{host: "/host/omp", container: "/host-omp", readonly: true},
			{host: "/cache/stage", container: "/stage"},
		},
		envArgs: []string{"HIVE_HUB=wss://hub"},
		args:    []string{"/usr/local/bin/omp-backend.js", "--stage"},
	}
	want := []string{
		"podman", "run", "--rm", "--network=none", "--security-opt=no-new-privileges", "--cap-drop=ALL",
		"--userns=keep-id:uid=1000,gid=1000",
		"-v=/host/omp:/host-omp:ro,Z", "-v=/cache/stage:/stage:Z",
		"-e=HIVE_HUB=wss://hub", "--entrypoint", "node", "img:tag",
		"/usr/local/bin/omp-backend.js", "--stage",
	}
	if got := relayHelperArgv(spec); !equalStrings(got, want) {
		t.Fatalf("podman helper argv = %v\nwant %v", got, want)
	}

	spec.runtime, spec.rootless = "docker", false
	want = []string{
		"docker", "run", "--rm", "--network=none", "--security-opt=no-new-privileges", "--cap-drop=ALL",
		"--user", "501:20",
		"-v=/host/omp:/host-omp:ro", "-v=/cache/stage:/stage",
		"-e=HIVE_HUB=wss://hub", "--entrypoint", "node", "img:tag",
		"/usr/local/bin/omp-backend.js", "--stage",
	}
	if got := relayHelperArgv(spec); !equalStrings(got, want) {
		t.Fatalf("rootful docker helper argv = %v\nwant %v", got, want)
	}

	spec.rootless = true
	want = []string{
		"docker", "run", "--rm", "--network=none", "--security-opt=no-new-privileges", "--cap-drop=ALL",
		"--user", "0:0",
		"-v=/host/omp:/host-omp:ro", "-v=/cache/stage:/stage",
		"-e=HIVE_HUB=wss://hub", "--entrypoint", "node", "img:tag",
		"/usr/local/bin/omp-backend.js", "--stage",
	}
	if got := relayHelperArgv(spec); !equalStrings(got, want) {
		t.Fatalf("rootless docker helper argv = %v\nwant %v", got, want)
	}

	// The chown helper is the only one that keeps capabilities, and only
	// the three chown -R needs; the rest of the hardening stays.
	spec.capAdd = relayHelperCapsChown
	got := relayHelperArgv(spec)
	for _, want := range []string{"--cap-drop=ALL", "--cap-add=CHOWN", "--cap-add=DAC_OVERRIDE", "--cap-add=DAC_READ_SEARCH", "--network=none", "--security-opt=no-new-privileges"} {
		if !contains(got, want) {
			t.Errorf("chown helper argv lacks %q: %v", want, got)
		}
	}
	if contains(got, "--cap-add=SYS_ADMIN") {
		t.Errorf("chown helper argv grants more than chown needs: %v", got)
	}

	// The admission preflight and the local-model resolver need the
	// network (hub fetch, DNS lookup); everything else stays hardened.
	spec.capAdd = nil
	spec.network = true
	got = relayHelperArgv(spec)
	if contains(got, "--network=none") {
		t.Errorf("network helper argv still has --network=none: %v", got)
	}
	for _, want := range []string{"--cap-drop=ALL", "--security-opt=no-new-privileges"} {
		if !contains(got, want) {
			t.Errorf("network helper argv lacks %q: %v", want, got)
		}
	}

	// A helper that touches a tree the RUNNING container has mounted (the
	// omp sync-back timer) must not relabel it under SELinux: no :Z on any
	// mount, label separation disabled instead, the rest unchanged.
	spec.network = false
	spec.liveTree = true
	spec.runtime, spec.rootless = "podman", false
	got = relayHelperArgv(spec)
	want = []string{
		"podman", "run", "--rm", "--network=none", "--security-opt=no-new-privileges", "--cap-drop=ALL",
		"--security-opt=label=disable",
		"--userns=keep-id:uid=1000,gid=1000",
		"-v=/host/omp:/host-omp:ro", "-v=/cache/stage:/stage",
		"-e=HIVE_HUB=wss://hub", "--entrypoint", "node", "img:tag",
		"/usr/local/bin/omp-backend.js", "--stage",
	}
	if !equalStrings(got, want) {
		t.Fatalf("live-tree podman helper argv = %v\nwant %v", got, want)
	}
	spec.runtime = "docker"
	for _, arg := range relayHelperArgv(spec) {
		if strings.Contains(arg, "label=disable") {
			t.Errorf("docker has no SELinux labels to disable: %v", arg)
		}
	}
}

func TestClaudeRefreshlessLogin(t *testing.T) {
	root := t.TempDir() // the stage root: 0700, never mounted
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	stagedDir := filepath.Join(root, ".claude")
	if err := os.MkdirAll(stagedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	host := filepath.Join(t.TempDir(), ".credentials.json")
	hostJSON := `{"claudeAiOauth":{"accessToken":"tok","refreshToken":"secret","refreshTokenExpiresAt":5,"expiresAt":9999999999999,"scopes":["a"],"subscriptionType":"max"},"other":{"k":"v"}}`
	if err := os.WriteFile(host, []byte(hostJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(stagedDir, ".credentials.json")
	if err := claudeRefreshlessLogin(host, dst); err != nil {
		t.Fatalf("refreshless login: %v", err)
	}
	info, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("staged mode = %o, want 0600", info.Mode().Perm())
	}
	data, _ := os.ReadFile(dst)
	var got map[string]map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("staged copy is not JSON: %v\n%s", err, data)
	}
	if len(got) != 1 || got["claudeAiOauth"] == nil {
		t.Errorf("staged copy carries more than the claudeAiOauth block: %s", data)
	}
	oauth := got["claudeAiOauth"]
	for _, dropped := range []string{"refreshToken", "refreshTokenExpiresAt"} {
		if _, ok := oauth[dropped]; ok {
			t.Errorf("staged copy still carries %s: %s", dropped, data)
		}
	}
	for _, kept := range []string{"accessToken", "expiresAt", "scopes", "subscriptionType"} {
		if _, ok := oauth[kept]; !ok {
			t.Errorf("staged copy lost %s: %s", kept, data)
		}
	}
	if strings.Contains(string(data), "secret") {
		t.Errorf("the refresh token reached the staged copy: %s", data)
	}
	// No temporary file is left in the stage root.
	entries, _ := os.ReadDir(root)
	if len(entries) != 1 {
		t.Errorf("stage root entries = %v, want only .claude", entries)
	}

	// Fails closed, the target left as it was: the container can plant a
	// symlink or a directory at the staged path (#22412).
	if err := os.Remove(dst); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(victim, []byte("host file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, dst); err != nil {
		t.Fatal(err)
	}
	if err := claudeRefreshlessLogin(host, dst); err == nil {
		t.Error("a symlink at the staged path was written through")
	}
	if data, _ := os.ReadFile(victim); string(data) != "host file" {
		t.Errorf("the symlink's target was rewritten: %s", data)
	}
	_ = os.Remove(dst)
	if err := os.Mkdir(dst, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := claudeRefreshlessLogin(host, dst); err == nil {
		t.Error("a directory at the staged path was accepted")
	}
	_ = os.Remove(dst)

	// Not a login with an access token: nothing is written.
	for _, bad := range []string{`{}`, `{"claudeAiOauth":{"refreshToken":"only"}}`, `{"claudeAiOauth":{"accessToken":""}}`, `not json`} {
		if err := os.WriteFile(host, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := claudeRefreshlessLogin(host, dst); !errors.Is(err, errClaudeLoginNotUsable) {
			t.Errorf("host %s: err = %v, want errClaudeLoginNotUsable", bad, err)
		}
		if relayFileExists(dst) {
			t.Errorf("host %s: a staged copy was written", bad)
		}
	}

	// A group- or world-writable stage root cannot hold the temporary file.
	if err := os.WriteFile(host, []byte(hostJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o770); err != nil {
		t.Fatal(err)
	}
	if err := claudeRefreshlessLogin(host, dst); err == nil {
		t.Error("a group-writable stage root was used for the temporary file")
	}
}

func TestClaudeRestager(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	ms := func(d time.Duration) int64 { return now.Add(d).UnixMilli() }
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	stagedDir := filepath.Join(root, ".claude")
	if err := os.MkdirAll(stagedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(stagedDir, ".credentials.json")
	host := filepath.Join(t.TempDir(), ".credentials.json")
	write := func(path, token string, exp int64, refresh bool) {
		t.Helper()
		body := fmt.Sprintf(`{"claudeAiOauth":{"accessToken":%q,"expiresAt":%d`, token, exp)
		if refresh {
			body += `,"refreshToken":"secret"`
		}
		if err := os.WriteFile(path, []byte(body+"}}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// The state machine, as claude_restage_state decides it.
	write(host, "h1", ms(2*time.Hour), true)
	if state, _, _ := claudeRestageState(host, staged, now); state != claudeRestageNewer {
		t.Errorf("no staged copy: state = %s, want newer", state)
	}
	write(staged, "h1", ms(2*time.Hour), false)
	if state, _, _ := claudeRestageState(host, staged, now); state != claudeRestageCurrent {
		t.Errorf("same token: state = %s, want current", state)
	}
	write(staged, "inside", ms(3*time.Hour), false) // a /login done inside the container
	if state, _, _ := claudeRestageState(host, staged, now); state != claudeRestageKept {
		t.Errorf("newer token inside: state = %s, want kept", state)
	}
	write(staged, "old", ms(-time.Minute), false)
	if state, _, _ := claudeRestageState(host, staged, now); state != claudeRestageNewer {
		t.Errorf("expired staged token: state = %s, want newer", state)
	}
	write(host, "h0", ms(-time.Minute), true)
	if state, _, _ := claudeRestageState(host, staged, now); state != claudeRestageHostExpired {
		t.Errorf("expired host token: state = %s, want host-expired", state)
	}

	// One pass re-stages a newer host token, in the refresh-less form.
	var out bytes.Buffer
	r := &claudeRestager{host: host, staged: staged, warn: 10 * time.Minute, out: &out}
	write(host, "h2", ms(2*time.Hour), true)
	r.once(now)
	data, _ := os.ReadFile(staged)
	if !strings.Contains(string(data), `"accessToken":"h2"`) || strings.Contains(string(data), "secret") {
		t.Errorf("staged after re-stage = %s", data)
	}
	if !strings.Contains(out.String(), "Re-staged the host's Claude login") || strings.Contains(out.String(), "h2") {
		t.Errorf("audit line = %q", out.String())
	}

	// Nothing newer and the staged token is about to expire: warn once per
	// staged expiry, naming the fix for a host login that can refresh itself.
	out.Reset()
	write(host, "h2", ms(5*time.Minute), true)
	write(staged, "h2", ms(5*time.Minute), false)
	r.once(now)
	r.once(now.Add(time.Minute))
	if n := strings.Count(out.String(), "⚠"); n != 1 {
		t.Errorf("warnings = %d, want exactly 1:\n%s", n, out.String())
	}
	if !strings.Contains(out.String(), "has not refreshed its login yet") {
		t.Errorf("warning = %q", out.String())
	}
	out.Reset()
	write(host, "h2", ms(-time.Minute), true)
	write(staged, "h2", ms(-time.Minute), false)
	r.once(now)
	if !strings.Contains(out.String(), "expired at") || !strings.Contains(out.String(), "no /login needed") {
		t.Errorf("host-expired, refreshable warning = %q", out.String())
	}
}

func TestLaunchRelayContainerOmpLiveSyncBackKeepsTheContainersLabels(t *testing.T) {
	h := newRelayLaunchHarness(t, "omp")
	omp := filepath.Join(h.home, ".omp", "agent")
	if err := os.MkdirAll(omp, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(omp, "agent.db"), []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}
	plan, err := prepareRelayLaunch(context.Background(), RelayLaunchConfig{
		Name: "acme-relay", Root: h.store, Instance: h.store.InstanceStore("acme-relay"),
		Stdout: io.Discard, Stderr: h.stderr,
	})
	if err != nil {
		t.Fatal(err)
	}
	st, err := plan.newStaging()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, dir := range st.dirs() {
			_ = os.RemoveAll(dir)
		}
	})

	// The timer pass runs while the container has cliStage/.omp mounted
	// with its own private label: it must not relabel that tree (#24866
	// review), so no :Z and label separation off.
	plan.ompSyncBack(context.Background(), st, true)
	live := h.fake.find("--sync-back")
	if len(live) != 1 {
		t.Fatalf("live sync-back calls = %v", live)
	}
	if !contains(live[0], "--security-opt=label=disable") || !contains(live[0], "--network=none") {
		t.Errorf("live sync-back argv = %v", live[0])
	}
	for _, arg := range live[0] {
		if strings.HasPrefix(arg, "-v=") && (strings.HasSuffix(arg, ":Z") || strings.HasSuffix(arg, ",Z")) {
			t.Errorf("live sync-back relabels a mount: %v", arg)
		}
	}
	// The pass at cleanup runs after the container is gone and keeps the
	// ordinary private labels.
	plan.ompSyncBack(context.Background(), st, false)
	final := h.fake.find("--sync-back")
	if len(final) != 2 {
		t.Fatalf("sync-back calls = %v", final)
	}
	if contains(final[1], "--security-opt=label=disable") || !contains(final[1], "-v="+st.cliStage+":/stage:Z") {
		t.Errorf("cleanup sync-back argv = %v", final[1])
	}
}

func TestLaunchRelayContainerRefusesAnImageWithoutTheHelper(t *testing.T) {
	h := newRelayLaunchHarness(t, "omp")
	omp := filepath.Join(h.home, ".omp", "agent")
	if err := os.MkdirAll(omp, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(omp, "agent.db"), []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.fake.missingHelper = "/usr/local/bin/omp-backend.js"

	err := h.launch(t)
	if err == nil || !strings.Contains(err.Error(), "does not ship omp-backend.js") || !strings.Contains(err.Error(), defaultContributorImage) {
		t.Fatalf("err = %v, want the stale-image refusal naming the image and the helper", err)
	}
	if h.fake.find("--stage") != nil || h.fake.find("-d") != nil {
		t.Error("nothing may be staged or started against an image without the helper")
	}
	if left := h.stageDirs(t); len(left) != 0 {
		t.Errorf("staging dirs left behind: %v", left)
	}
}

func TestRelayRunArgv(t *testing.T) {
	spec := relayRunSpec{
		runtime: "podman", image: "img:tag", name: "hive-contributor-acme",
		memory: "4g", cpus: "2", netHost: true, volSuf: ":Z", roSuf: ":ro,Z",
		configMountSrc: "/cfg/src", envStage: "/stage/env",
		cliMounts:      []string{"-v=/stage/.codex:/home/dev/.codex:Z"},
		ghMountSrc:     "/stage/gh",
		ghSigninMounts: []string{"-v=/stage/gh:/home/dev/.config/hive/gh:ro,Z"},
		envArgs:        []string{"-e=AGENT_BACKEND=codex", "-e=GH_TOKEN"},
	}
	want := []string{
		"podman", "run", "-d", "--name=hive-contributor-acme",
		"--userns=keep-id:uid=1000,gid=1000",
		"--memory=4g", "--memory-swap=4g", "--cpus=2", "--network", "host",
		"-v=/cfg/src:/home/dev/.config/hive:Z",
		"-v=/stage/env/contributor.env:/home/dev/.config/hive/contributor.env:Z",
		"-v=/stage/env/gh-auth.env:/home/dev/.config/hive/gh-auth.env:Z",
		"-v=/stage/.codex:/home/dev/.codex:Z",
		"-v=/stage/gh:/home/dev/.config/gh:ro,Z",
		"-v=/stage/gh:/home/dev/.config/hive/gh:ro,Z",
		"-e=AGENT_BACKEND=codex", "-e=GH_TOKEN", "img:tag",
	}
	if got := relayRunArgv(spec); !equalStrings(got, want) {
		t.Fatalf("run argv = %v\nwant %v", got, want)
	}

	// No limits, no host network, docker: the resource and network flags
	// drop out and no userns mapping is added.
	spec.runtime, spec.memory, spec.cpus, spec.netHost, spec.volSuf, spec.roSuf = "docker", "none", "0", false, "", ":ro"
	spec.cliMounts = []string{"-v=/stage/.codex:/home/dev/.codex"}
	spec.ghSigninMounts = []string{"-v=/stage/gh:/home/dev/.config/hive/gh:ro"}
	want = []string{
		"docker", "run", "-d", "--name=hive-contributor-acme",
		"-v=/cfg/src:/home/dev/.config/hive",
		"-v=/stage/env/contributor.env:/home/dev/.config/hive/contributor.env",
		"-v=/stage/env/gh-auth.env:/home/dev/.config/hive/gh-auth.env",
		"-v=/stage/.codex:/home/dev/.codex",
		"-v=/stage/gh:/home/dev/.config/gh:ro",
		"-v=/stage/gh:/home/dev/.config/hive/gh:ro",
		"-e=AGENT_BACKEND=codex", "-e=GH_TOKEN", "img:tag",
	}
	if got := relayRunArgv(spec); !equalStrings(got, want) {
		t.Fatalf("run argv = %v\nwant %v", got, want)
	}
}

func TestRelayImageLedger(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HIVE_CONTRIBUTOR_IMAGE_STATE", filepath.Join(dir, "ledger"))
	relayImageLedgerRecord("sha256:aaa")
	relayImageLedgerRecord("sha256:aaa") // duplicate of the last line is a no-op
	relayImageLedgerRecord("sha256:bbb")
	if got := relayImageLedgerIDs(); !equalStrings(got, []string{"sha256:bbb", "sha256:aaa"}) {
		t.Fatalf("ledger ids = %v", got)
	}
	relayImageLedgerForget("sha256:aaa")
	if got := relayImageLedgerIDs(); !equalStrings(got, []string{"sha256:bbb"}) {
		t.Fatalf("ledger ids after forget = %v", got)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// ── the launch, against a fake runtime ─────────────────────────────────────

// fakeRelayRuntime answers every runtime invocation the launch makes. Helper
// one-shots from the image succeed; the contributor `run -d` records what
// the staged ~/.claude held at that moment.
type fakeRelayRuntime struct {
	mu    sync.Mutex
	calls [][]string
	home  string
	// stagedClaude is the staged .credentials.json the contributor
	// container was started with (the staging tree is gone after cleanup).
	stagedClaude []byte
	// missingHelper fails the image helper probe (`test -f <path>`) for
	// that path, as an image that predates the helper would.
	missingHelper string
	// runningPerRuntime is what `inspect .State.Running` answers per runtime
	// binary, in order of the calls.
	runningPerRuntime map[string][]string
	runningSeen       map[string]int
	// logsBlock holds `logs -f` open until its context ends.
	logsBlock bool
	// startupLogs is what `logs <name>` returns while the container is dead.
	startupLogs string
	// helperErr fails one-shot helper runs when set.
	helperErr error
}

func newFakeRelayRuntime(home string) *fakeRelayRuntime {
	return &fakeRelayRuntime{
		home:              home,
		runningPerRuntime: map[string][]string{"podman": {"true"}, "docker": {"true"}},
		runningSeen:       map[string]int{},
	}
}

func (f *fakeRelayRuntime) record(argv []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, append([]string(nil), argv...))
}

func (f *fakeRelayRuntime) all() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]string(nil), f.calls...)
}

// find returns the calls that contain want as an argument.
func (f *fakeRelayRuntime) find(want string) [][]string {
	var out [][]string
	for _, call := range f.all() {
		for _, arg := range call {
			if arg == want {
				out = append(out, call)
				break
			}
		}
	}
	return out
}

func (f *fakeRelayRuntime) handle(ctx context.Context, argv []string) error {
	f.record(argv)
	runtimeBin, args := argv[0], argv[1:]
	is := func(words ...string) bool {
		if len(args) < len(words) {
			return false
		}
		for i, w := range words {
			if args[i] != w {
				return false
			}
		}
		return true
	}
	switch {
	case is("info"):
		return nil
	case is("image", "inspect"):
		return nil
	case is("pull"):
		return nil
	case is("ps", "--all"):
		return nil
	case is("rmi"):
		return nil
	case is("run"):
		return f.handleRun(ctx, runtimeBin, args)
	case is("inspect"):
		// inspect -f <format> <name>
		if len(args) >= 3 && args[0] == "-f" {
			switch args[1] {
			case "{{.State.Running}}":
				f.mu.Lock()
				seen := f.runningSeen[runtimeBin]
				answers := f.runningPerRuntime[runtimeBin]
				answer := "true"
				if seen < len(answers) {
					answer = answers[seen]
				}
				f.runningSeen[runtimeBin] = seen + 1
				f.mu.Unlock()
				// The answer is written to the command's stdout, which the
				// caller reads as combined output.
				_ = answer
				return nil
			case "{{.State.ExitCode}}":
				return nil
			}
		}
		return nil
	case is("logs", "-f"):
		if f.logsBlock {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	case is("logs"):
		f.mu.Lock()
		out := f.startupLogs
		f.mu.Unlock()
		_ = out
		return nil
	case is("stop"), is("rm"):
		return nil
	}
	return nil
}

// handleRun answers both the helper one-shots (run --rm) and the contributor
// container (run -d).
func (f *fakeRelayRuntime) handleRun(ctx context.Context, runtimeBin string, args []string) error {
	detached := false
	for _, a := range args {
		if a == "-d" {
			detached = true
		}
		if v, ok := strings.CutPrefix(a, "-v="); ok && strings.Contains(v, ":/home/dev/.claude") {
			host := strings.Split(v, ":")[0]
			f.mu.Lock()
			f.stagedClaude, _ = os.ReadFile(filepath.Join(host, ".credentials.json"))
			f.mu.Unlock()
		}
	}
	if detached {
		return nil
	}
	if f.missingHelper != "" && contains(args, "test") && contains(args, f.missingHelper) {
		return errors.New("exit status 1")
	}
	// A one-shot helper: mounts are -v=host:container[:opts].
	stageHost := ""
	for _, a := range args {
		if v, ok := strings.CutPrefix(a, "-v="); ok {
			parts := strings.Split(v, ":")
			if parts[len(parts)-2] == "/stage" || contains(parts, "/stage") {
				stageHost = parts[0]
			}
		}
	}
	joined := strings.Join(args, " ")
	if f.helperErr != nil {
		return f.helperErr
	}
	if strings.Contains(joined, "omp-backend.js --stage") && stageHost != "" {
		// The real helper writes the narrowed store into the staging tree;
		// the cleanup's sync-back and the timer both key on its presence.
		if err := os.MkdirAll(filepath.Join(stageHost, ".omp", "agent"), 0o700); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(stageHost, ".omp", "agent", "agent.db"), []byte("db"), 0o600)
	}
	return nil
}

func contains(parts []string, want string) bool {
	for _, p := range parts {
		if p == want {
			return true
		}
	}
	return false
}

// relayLaunchHarness wires a fake launch environment: a config store with one
// relay, a fake HOME, and a fake runtime on the exec seam.
type relayLaunchHarness struct {
	store  *ProfileStore
	home   string
	fake   *fakeRelayRuntime
	stderr *bytes.Buffer
}

func newRelayLaunchHarness(t *testing.T, backend string) *relayLaunchHarness {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	t.Setenv("HIVE_CONTAINER_RUNTIME", "podman")
	t.Setenv("HIVE_SKIP_PULL", "true")
	dir := filepath.Join(home, ".config", "hive")
	store := NewProfileStore(dir)
	if err := store.Save(&ProfileSet{
		Version: ProfilesVersion,
		Active:  "acme",
		Profiles: []Profile{{
			Name: "acme", Hub: "wss://acme.example/contribute",
			ContributorID: "c1", RegistrationToken: "tok-acme",
			Relays: []Relay{{Name: "acme-relay", Backend: backend, Model: "m-" + backend, Effort: "high"}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "gh-auth.env"), []byte("GH_TOKEN=gh-token\nHIVE_REGISTRATION_TOKEN=reg\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := &relayLaunchHarness{store: store, home: home, fake: newFakeRelayRuntime(home), stderr: &bytes.Buffer{}}
	prev := relayRuntimeRunCommand
	relayRuntimeRunCommand = func(ctx context.Context, env []string, stdout, stderr io.Writer, argv ...string) error {
		// Route the fake's answers through the writer the caller reads.
		if len(argv) > 1 && argv[1] == "inspect" && len(argv) > 4 && argv[3] == "{{.State.Running}}" {
			f := h.fake
			f.mu.Lock()
			seen := f.runningSeen[argv[0]]
			answers := f.runningPerRuntime[argv[0]]
			answer := "true"
			if seen < len(answers) {
				answer = answers[seen]
			}
			f.runningSeen[argv[0]] = seen + 1
			f.mu.Unlock()
			f.record(argv)
			_, _ = stdout.Write([]byte(answer))
			return nil
		}
		if len(argv) > 1 && argv[1] == "logs" && len(argv) > 2 && argv[2] != "-f" {
			h.fake.record(argv)
			_, _ = stdout.Write([]byte(h.fake.startupLogs))
			return nil
		}
		return h.fake.handle(ctx, argv)
	}
	t.Cleanup(func() { relayRuntimeRunCommand = prev })
	return h
}

func (h *relayLaunchHarness) launch(t *testing.T) error {
	t.Helper()
	return LaunchRelayContainer(context.Background(), RelayLaunchConfig{
		Name: "acme-relay", Root: h.store, Instance: h.store.InstanceStore("acme-relay"),
		Stdout: io.Discard, Stderr: h.stderr,
	})
}

func (h *relayLaunchHarness) stageDirs(t *testing.T) []string {
	t.Helper()
	matches, _ := filepath.Glob(filepath.Join(h.home, ".cache", "hive", relayStageRootName, "*"))
	return matches
}

func (h *relayLaunchHarness) containerRunCall(t *testing.T) []string {
	t.Helper()
	var last []string
	for _, call := range h.fake.all() {
		if len(call) > 2 && call[1] == "run" && call[2] == "-d" {
			last = call
		}
	}
	if last == nil {
		t.Fatal("no contributor container was run")
	}
	return last
}

// TestLaunchRelayContainerUsesTheSetLimits: HIVE_CONTAINER_MEMORY and
// HIVE_CONTAINER_CPUS replace the default limits of a relay's container.
func TestLaunchRelayContainerUsesTheSetLimits(t *testing.T) {
	h := newRelayLaunchHarness(t, "codex")
	t.Setenv("HIVE_CONTAINER_MEMORY", "6g")
	t.Setenv("HIVE_CONTAINER_CPUS", "3")

	if err := h.launch(t); err != nil {
		t.Fatalf("launch: %v\n%s", err, h.stderr.String())
	}
	var limits []string
	for _, arg := range h.containerRunCall(t) {
		if strings.HasPrefix(arg, "--memory=") || strings.HasPrefix(arg, "--cpus=") {
			limits = append(limits, arg)
		}
	}
	if got, want := strings.Join(limits, " "), "--memory=6g --cpus=3"; got != want {
		t.Errorf("container limits = %q, want %q", got, want)
	}
}

// A Bob relay saves no model, so the launch must not pick up the one this
// shell exports for another backend: the relay would report it as Bob's.
func TestLaunchRelayContainerBobIgnoresTheShellsModel(t *testing.T) {
	for _, tt := range []struct{ name, saved, want string }{
		{name: "no saved model", saved: "", want: ""},
		{name: "saved model", saved: "bob-saved", want: "-e=AGENT_MODEL=bob-saved"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newRelayLaunchHarness(t, "bob")
			set, err := h.store.Load()
			if err != nil {
				t.Fatal(err)
			}
			set.Profiles[0].Relays[0].Model = tt.saved
			if err := h.store.Save(set); err != nil {
				t.Fatal(err)
			}
			t.Setenv("BOB_API_KEY", "bob-key")
			t.Setenv("AGENT_MODEL", "shell-model")

			if err := h.launch(t); err != nil {
				t.Fatalf("launch: %v\n%s", err, h.stderr.String())
			}
			calls := append(h.fake.find("--check-admission"), h.containerRunCall(t))
			if len(calls) != 2 {
				t.Fatalf("admission and relay runs = %d, want 2", len(calls))
			}
			for _, call := range calls {
				got := ""
				for _, arg := range call {
					if strings.HasPrefix(arg, "-e=AGENT_MODEL") {
						got = arg
					}
				}
				if got != tt.want {
					t.Errorf("model argument = %q, want %q: %v", got, tt.want, call)
				}
			}
		})
	}
}

func TestLaunchRelayContainerRunsAndCleansUp(t *testing.T) {
	h := newRelayLaunchHarness(t, "codex")
	t.Setenv(RelayQuotaReserveEnv, "25")

	if err := h.launch(t); err != nil {
		t.Fatalf("launch: %v\n%s", err, h.stderr.String())
	}
	run := h.containerRunCall(t)
	for _, want := range []string{
		"--name=hive-contributor-acme-relay",
		"--userns=keep-id:uid=1000,gid=1000",
		"--memory=4g", "--memory-swap=4g", "--cpus=2",
		"-e=AGENT_BACKEND=codex",
		"-e=AGENT_MODEL=m-codex",
		"-e=AGENT_REASONING_EFFORT=high",
		"-e=HIVE_HUB=wss://acme.example/contribute",
		"-e=GH_TOKEN",
		"-e=HIVE_CONTAINER_RUNTIME=podman",
		"-e=HIVE_CONTRIBUTOR_QUOTA_MIN_REMAINING_PCT=25",
		"-e=HIVE_CONTRIBUTOR_CONFIG_DIR=/home/dev/.config/hive",
		"-e=HIVE_RELAY_STATUS_FILE=/home/dev/.config/hive/relay-status.json",
		"-e=HIVE_GH_TOKEN_CACHE=/home/dev/.config/hive/contributor-gh-token.cache",
		defaultContributorImage,
	} {
		if !contains(run, want) {
			t.Errorf("container argv lacks %q:\n%v", want, run)
		}
	}
	if run[len(run)-1] != defaultContributorImage {
		t.Errorf("argv does not end with the image: %v", run)
	}
	// The config mount is the projected instance dir; the env files are
	// staged copies mounted over their paths inside it.
	instanceDir := h.store.InstanceStore("acme-relay").dir
	if !contains(run, "-v="+instanceDir+":/home/dev/.config/hive:Z") {
		t.Errorf("config mount missing: %v", run)
	}
	envStage := ""
	for _, a := range run {
		if v, ok := strings.CutPrefix(a, "-v="); ok && strings.HasSuffix(v, ":/home/dev/.config/hive/contributor.env:Z") {
			envStage = strings.TrimSuffix(strings.TrimSuffix(v, ":/home/dev/.config/hive/contributor.env:Z"), "/contributor.env")
		}
	}
	if envStage == "" || !strings.Contains(envStage, "hive-env-stage.") {
		t.Errorf("contributor.env is not a staged copy: %v", run)
	}
	// The admission check ran from the image with the selection in its
	// environment and no host file mounted: it has the network, so it gets
	// the registration token it presents to the hub and nothing else of
	// the instance (no gh credential, no provider key).
	admission := h.fake.find("--check-admission")
	if len(admission) != 1 {
		t.Fatalf("admission check calls = %d, want 1", len(admission))
	}
	for _, want := range []string{"-e=HIVE_HUB=wss://acme.example/contribute", "-e=AGENT_BACKEND=codex", "-e=AGENT_MODEL=m-codex", "--entrypoint"} {
		if !contains(admission[0], want) {
			t.Errorf("admission check argv lacks %q: %v", want, admission[0])
		}
	}
	// The token travels by name only: its value comes from the runtime's
	// environment, never the command line (the host's process list).
	if !contains(admission[0], "-e=HIVE_REGISTRATION_TOKEN") {
		t.Errorf("the admission check has no registration token to present: %v", admission[0])
	}
	for _, arg := range admission[0] {
		if strings.HasPrefix(arg, "-e=HIVE_REGISTRATION_TOKEN=") || strings.HasSuffix(arg, "=reg") {
			t.Errorf("the registration token's value is on the runtime's command line: %v", admission[0])
		}
	}
	if contains(admission[0], "--network=none") {
		t.Errorf("the admission check needs the network: %v", admission[0])
	}
	for _, arg := range admission[0] {
		if strings.HasPrefix(arg, "-v=") || strings.Contains(arg, "GH_TOKEN") {
			t.Errorf("the admission check mounts a host file or carries a gh credential: %v", admission[0])
		}
	}
	// The image was probed for nothing: codex needs no staging helper.
	if probes := h.fake.find("test"); len(probes) != 0 {
		t.Errorf("helper probes for codex = %v, want none", probes)
	}
	// The relay's log was followed and the container removed.
	if len(h.fake.find("logs")) == 0 && len(h.fake.find("-f")) == 0 {
		t.Error("the container logs were never followed")
	}
	if rm := h.fake.find("rm"); len(rm) == 0 {
		t.Error("the container was never removed")
	}
	// H6: no staging dir survives the launch.
	if left := h.stageDirs(t); len(left) != 0 {
		t.Errorf("staging dirs left behind: %v", left)
	}
	// The reserve landed in the projected contributor.env for this run.
	data, err := os.ReadFile(filepath.Join(instanceDir, "contributor.env"))
	if err != nil || !strings.Contains(string(data), "HIVE_CONTRIBUTOR_QUOTA_MIN_REMAINING_PCT=25") {
		t.Errorf("this run's reserve was not projected: %v %s", err, data)
	}
}

func TestLaunchRelayContainerClaudeStagesTheLogin(t *testing.T) {
	h := newRelayLaunchHarness(t, "claude")
	claude := filepath.Join(h.home, ".claude")
	if err := os.MkdirAll(claude, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claude, ".credentials.json"),
		[]byte(`{"claudeAiOauth":{"accessToken":"host-token","refreshToken":"secret","expiresAt":9999999999999}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := h.launch(t); err != nil {
		t.Fatalf("launch: %v\n%s", err, h.stderr.String())
	}
	run := h.containerRunCall(t)
	if !contains(run, "-e=HIVE_CLAUDE_LOGIN_STAGING=access-only") {
		t.Errorf("the relay is not told its login is access-only: %v", run)
	}
	mounted := false
	for _, a := range run {
		if strings.HasSuffix(a, ":/home/dev/.claude:Z") && strings.Contains(a, "hive-cli-stage.") {
			mounted = true
		}
	}
	if !mounted {
		t.Errorf("the staged ~/.claude is not what is mounted: %v", run)
	}
	// The login is staged by the launcher itself: no image helper ever has
	// the host file, or its refresh token, in reach.
	for _, call := range h.fake.all() {
		for _, arg := range call {
			if strings.Contains(arg, claude) && call[1] == "run" && !contains(call, "-d") {
				t.Errorf("a helper was given the host ~/.claude: %v", call)
			}
		}
	}
	if h.fake.find("claude-login-restage.sh") != nil {
		t.Errorf("the Claude staging ran from the image: %v", h.fake.find("claude-login-restage.sh"))
	}
	staged := string(h.fake.stagedClaude)
	if !strings.Contains(staged, `"accessToken":"host-token"`) || strings.Contains(staged, "secret") || strings.Contains(staged, "refreshToken") {
		t.Errorf("staged credential = %s, want the access token without the refresh token", staged)
	}
	if left := h.stageDirs(t); len(left) != 0 {
		t.Errorf("staging dirs left behind: %v", left)
	}
}

func TestLaunchRelayContainerClaudeHeadlessFailsWithoutACredential(t *testing.T) {
	h := newRelayLaunchHarness(t, "claude")
	t.Setenv("CONTRIBUTOR_MODE", "headless")

	err := h.launch(t)
	if err == nil || !strings.Contains(err.Error(), "no usable Claude credential") {
		t.Fatalf("err = %v, want the #5088 headless refusal", err)
	}
	if left := h.stageDirs(t); len(left) != 0 {
		t.Errorf("the credential staging copy was left behind: %v", left)
	}
	if h.fake.find("-d") != nil {
		t.Error("no container may start without a usable credential")
	}
}

func TestLaunchRelayContainerOmpStagesAndSyncsBack(t *testing.T) {
	h := newRelayLaunchHarness(t, "omp")
	omp := filepath.Join(h.home, ".omp", "agent")
	if err := os.MkdirAll(omp, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(omp, "agent.db"), []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := h.launch(t); err != nil {
		t.Fatalf("launch: %v\n%s", err, h.stderr.String())
	}
	stage := h.fake.find("--stage")
	if len(stage) != 1 || !contains(stage[0], "/usr/local/bin/omp-backend.js") {
		t.Fatalf("omp --stage helper calls = %v", stage)
	}
	if !contains(stage[0], "-v="+filepath.Join(h.home, ".omp")+":/host-omp:ro,Z") {
		t.Errorf("the host ~/.omp is not staged from a read-only mount: %v", stage[0])
	}
	sync := h.fake.find("--sync-back")
	if len(sync) != 1 || !contains(sync[0], "/usr/local/bin/omp-backend.js") {
		t.Fatalf("omp --sync-back calls = %v, want one at cleanup (#7922)", sync)
	}
	run := h.containerRunCall(t)
	mounted := false
	for _, a := range run {
		if strings.HasSuffix(a, ":/home/dev/.omp:Z") {
			mounted = true
		}
	}
	if !mounted {
		t.Errorf("the staged ~/.omp is not mounted: %v", run)
	}
}

func TestLaunchRelayContainerStartupDeathCleansUp(t *testing.T) {
	h := newRelayLaunchHarness(t, "codex")
	h.fake.runningPerRuntime["podman"] = []string{"false"}
	h.fake.startupLogs = "ERROR: something Permission denied happened"

	err := h.launch(t)
	if err == nil || !strings.Contains(err.Error(), "exited during startup") {
		t.Fatalf("err = %v, want the startup-death report", err)
	}
	if !strings.Contains(h.stderr.String(), "── Container logs ──") {
		t.Errorf("the captured logs were not reported:\n%s", h.stderr.String())
	}
	if rm := h.fake.find("rm"); len(rm) == 0 {
		t.Error("the dead container was never removed")
	}
	if left := h.stageDirs(t); len(left) != 0 {
		t.Errorf("staging dirs left behind: %v", left)
	}
}

func TestLaunchRelayContainerNameConflictLeavesExistingContainer(t *testing.T) {
	h := newRelayLaunchHarness(t, "codex")
	run := relayRuntimeRunCommand
	conflict := errors.New("container name already in use")
	relayRuntimeRunCommand = func(ctx context.Context, env []string, stdout, stderr io.Writer, argv ...string) error {
		if len(argv) > 2 && argv[1] == "run" && argv[2] == "-d" {
			h.fake.record(argv)
			return conflict
		}
		return run(ctx, env, stdout, stderr, argv...)
	}
	if err := h.launch(t); !errors.Is(err, conflict) {
		t.Fatalf("launch error = %v, want the name conflict", err)
	}
	if calls := h.fake.find("rm"); len(calls) != 0 {
		t.Fatalf("failed start attempted container removal: %v", calls)
	}
	if left := h.stageDirs(t); len(left) != 0 {
		t.Errorf("failed start leaked staging dirs: %v", left)
	}
}

// #28179: a start right after a stop finds the previous container still being
// removed, and the runtime refuses `run` under a name that is still taken.
func TestLaunchRelayContainerWaitsForThePreviousContainersName(t *testing.T) {
	const name = "hive-contributor-acme-relay"
	for _, tt := range []struct {
		name       string
		status     string
		goneAfter  int // inspects until the runtime removes it; 0 = never
		wait       time.Duration
		wantErr    bool
		wantRemove bool
	}{
		{name: "removal in progress", status: "removing", goneAfter: 3, wait: 10 * time.Second},
		{name: "stopped leftover", status: "exited", wait: 20 * time.Millisecond, wantRemove: true},
		{name: "still running", status: "running", wait: 20 * time.Millisecond, wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newRelayLaunchHarness(t, "codex")
			prevWait, prevPoll, prevRun := relayContainerNameWait, relayContainerNamePoll, relayRuntimeRunCommand
			relayContainerNameWait, relayContainerNamePoll = tt.wait, time.Millisecond
			t.Cleanup(func() {
				relayContainerNameWait, relayContainerNamePoll, relayRuntimeRunCommand = prevWait, prevPoll, prevRun
			})
			taken, inspects := true, 0
			var plainRemoves []string
			relayRuntimeRunCommand = func(ctx context.Context, env []string, stdout, stderr io.Writer, argv ...string) error {
				switch {
				case len(argv) > 2 && argv[1] == "container" && argv[2] == "inspect":
					inspects++
					if inspects == tt.goneAfter {
						taken = false
					}
					if !taken {
						return errors.New("no such container")
					}
					_, _ = io.WriteString(stdout, tt.status+"\n")
					return nil
				case len(argv) == 3 && argv[1] == "rm":
					plainRemoves = append(plainRemoves, argv[2])
					taken = false
					return nil
				case len(argv) > 2 && argv[1] == "run" && argv[2] == "-d" && taken:
					return errors.New("container name already in use")
				}
				return prevRun(ctx, env, stdout, stderr, argv...)
			}

			err := h.launch(t)
			if tt.wantErr {
				if err == nil || !strings.Contains(err.Error(), name+" is still taken") {
					t.Fatalf("launch error = %v, want the taken name explained", err)
				}
				if calls := h.fake.find("rm"); len(calls) != 0 || len(plainRemoves) != 0 {
					t.Fatalf("a running container was removed: %v %v", calls, plainRemoves)
				}
				if left := h.stageDirs(t); len(left) != 0 {
					t.Errorf("failed start leaked staging dirs: %v", left)
				}
				return
			}
			if err != nil {
				t.Fatalf("launch error = %v", err)
			}
			want := ""
			if tt.wantRemove {
				want = name
			}
			if got := strings.Join(plainRemoves, " "); got != want {
				t.Errorf("removed %q before starting, want %q", got, want)
			}
		})
	}
}

func TestLaunchRelayContainerKeepsTheContainerWhenAsked(t *testing.T) {
	h := newRelayLaunchHarness(t, "codex")
	h.fake.runningPerRuntime["podman"] = []string{"false"}
	t.Setenv("HIVE_KEEP_CONTAINER", "true")

	if err := h.launch(t); err == nil {
		t.Fatal("a dead container is still a failed start")
	}
	if rm := h.fake.find("rm"); len(rm) != 0 {
		t.Error("HIVE_KEEP_CONTAINER must keep the container for inspection")
	}
	if left := h.stageDirs(t); len(left) == 0 {
		t.Error("HIVE_KEEP_CONTAINER keeps the staging tree (the container's mounts point into it)")
	}
}

func TestLaunchRelayContainerDockerFallsBackToPodman(t *testing.T) {
	h := newRelayLaunchHarness(t, "codex")
	// Auto-detected docker (no HIVE_CONTAINER_RUNTIME), which dies on a
	// permission error; podman then runs the container.
	t.Setenv("HIVE_CONTAINER_RUNTIME", "")
	bin := t.TempDir()
	for _, name := range []string{"docker", "podman"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	h.fake.runningPerRuntime["docker"] = []string{"false"}
	h.fake.runningPerRuntime["podman"] = []string{"true"}
	h.fake.startupLogs = "docker: Permission denied while mounting"

	if err := h.launch(t); err != nil {
		t.Fatalf("launch: %v\n%s", err, h.stderr.String())
	}
	run := h.containerRunCall(t)
	if run[0] != "podman" {
		t.Fatalf("the retry did not run podman: %v", run)
	}
	if !strings.Contains(h.stderr.String(), "retrying with podman") {
		t.Errorf("the fallback was not reported:\n%s", h.stderr.String())
	}
	if strings.Contains(h.stderr.String(), "Auto-update: restarting") {
		t.Errorf("the fallback was reported as an auto-update restart:\n%s", h.stderr.String())
	}
}

func TestLaunchRelayContainerStopsOnSignal(t *testing.T) {
	h := newRelayLaunchHarness(t, "codex")
	h.fake.logsBlock = true

	done := make(chan error, 1)
	go func() { done <- h.launch(t) }()
	// Wait for the container to run, then stop the launch the way `relay
	// stop` does: SIGTERM to the launcher.
	testutil.Eventually(t, 5*time.Second, func() bool {
		return h.fake.find("-d") != nil
	}, "the container never started")
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, ErrRelayLaunchSignalled) {
			t.Fatalf("err = %v, want ErrRelayLaunchSignalled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the launch did not return after the signal")
	}
	if stop := h.fake.find("stop"); len(stop) == 0 {
		t.Error("the container was not stopped cleanly before the cleanup")
	}
	if rm := h.fake.find("rm"); len(rm) == 0 {
		t.Error("the container was never removed")
	}
	if left := h.stageDirs(t); len(left) != 0 {
		t.Errorf("staging dirs left behind: %v", left)
	}
}

func TestPrepareRelayLaunchValidation(t *testing.T) {
	for _, tt := range []struct {
		backend string
		env     map[string]string
		want    string
	}{
		{backend: "qwen", want: "runs only in local mode"},
		{backend: "crush", want: "runs only in local mode"},
		{backend: "unknown-cli", want: "unknown backend"},
		{backend: "bob", want: "BOB_API_KEY"},
		{backend: "codex", env: map[string]string{"HIVE_CONTAINER_OCI_RUNTIME": "krun"}, want: "krun mode"},
	} {
		t.Run(tt.backend, func(t *testing.T) {
			h := newRelayLaunchHarness(t, tt.backend)
			for k, v := range tt.env {
				t.Setenv(k, v)
			}
			err := LaunchRelayContainer(context.Background(), RelayLaunchConfig{
				Name: "acme-relay", Root: h.store, Instance: h.store.InstanceStore("acme-relay"),
				Stdout: io.Discard, Stderr: io.Discard,
			})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to name %q", err, tt.want)
			}
			if h.fake.find("-d") != nil {
				t.Error("no container may start")
			}
		})
	}
}
