package hivectl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// The checkout-free launch body of `relay start` (#24866).
//
// `hivectl relay launch <name>` (hidden; `relay supervise` runs it when no
// hive checkout's Justfile resolves) is the Go twin of the container branch of
// the Justfile's contribute-hive recipe: it projects the instance, stages the
// backend's CLI config into ephemeral directories (the H6 / CWE-668 boundary),
// runs the contributor container, waits for it and cleans up after it. A
// machine needs only hivectl and a container runtime — no checkout, no just,
// no node.
//
// The omp, agy and pi staging helpers are deliberately NOT reimplemented
// here: they run from the contributor image itself, as one-shot
// `"$RUNTIME" run --rm <image> <helper>` invocations against the host
// directories (the design decided on #24535), so there is exactly one
// implementation of each store's staging rule; the image ships them
// (omp-backend.js, agy-backend.js, pi-backend.js), and checkImageHelpers
// says so plainly when it does not. The Claude login is the exception, on
// purpose: its host file carries the refresh token that #22403 keeps away
// from container code, and the image tag is a moving one, so the
// refresh-less copy and the re-stage (bin/claude-login-restage.sh's rules)
// are done in Go, on the host, and no image ever has that file in reach.
//
// What this launcher does NOT do, on purpose: krun preflights and native
// (local) mode still need a hive checkout's Justfile launcher, and this says
// so instead of approximating them.

const (
	// ContributorImageEnv names the contributor image the launcher runs; the
	// Justfile's {{hive_image}} resolves the same variable.
	ContributorImageEnv = "HIVE_CONTRIBUTOR_IMAGE"
	// defaultContributorImage is the v6 channel (see the Justfile's
	// hive_image note: :candidate is what this branch publishes).
	defaultContributorImage = "ghcr.io/hivecommons/hive-contributor:candidate"
	// defaultRelayHiveHub mirrors the Justfile's hive_hub default.
	defaultRelayHiveHub = "wss://hive.hivecommons.dev/contribute"
	// retiredRelayHiveHost is the pre-2026-09-04 hosted-hive apex; a
	// contributor.env naming it is relocated in memory (the certificate no
	// longer covers it).
	retiredRelayHiveHost = "hive.kubestellar.io"
	// relayContributorMemoryDefault and relayContributorCPUsDefault mirror
	// the Justfile's shared contributor workload ceiling.
	relayContributorMemoryDefault = "4g"
	relayContributorCPUsDefault   = "2"
	// relayStageRootName is the staging root under
	// ${XDG_CACHE_HOME:-$HOME/.cache}/hive: unlike /tmp, a path under the
	// home directory is shared with Docker Desktop's, podman machine's and
	// Lima's VM on macOS, so the bind mounts exist for the runtime (#24846
	// H27's constraint), while staying outside the config directory the
	// container mounts read-write (H6).
	relayStageRootName = "relay-stage"
)

// relayStartupGrace is how long the container entrypoint gets before its
// liveness is checked (the Justfile's STARTUP_GRACE_SECONDS). A var so tests
// can shorten it.
var relayStartupGrace = 3 * time.Second

// relayContainerNameWait bounds how long a launch waits for this relay's
// previous container to give up its name (the Justfile's NAME_WAIT_SECONDS).
// Vars so tests can shorten them.
var (
	relayContainerNameWait = 30 * time.Second
	relayContainerNamePoll = time.Second
)

// relayLocalOnlyBackends run only in local mode: the contributor image does
// not install them, so a container launch would fail later with "CLI not
// found". Same list the Justfile refuses.
var relayLocalOnlyBackends = map[string]bool{
	"qwen": true, "crush": true, "droid": true, "codewhale": true,
	"kiro": true, "grok": true, "hermes": true, "openclaw": true,
}

// relayContainerBackends is the Justfile's accepted backend list minus the
// local-only entries above.
var relayContainerBackends = map[string]bool{
	"claude": true, "copilot": true, "gemini": true, "bob": true,
	"goose": true, "codex": true, "pi": true, "litellm": true,
	"agy": true, "opencode": true, "kilo": true, "openhands": true,
	"muse": true, "omp": true, "cline": true,
}

// relayProviderEnvNames is the fixed list of provider credential variables
// the container receives, by name only (docker and podman resolve a name-only
// --env from the client's environment, so a secret value never appears in the
// runtime command's argv). Pi gets its own, narrower list from
// pi-backend.js --env-names instead.
var relayProviderEnvNames = []string{
	"ANTHROPIC_API_KEY", "OPENROUTER_API_KEY", "OPENAI_API_KEY", "OPENAI_HOST",
	"OPENAI_BASE_PATH", "GOOGLE_API_KEY", "GEMINI_API_KEY", "OLLAMA_API_KEY",
	"DATABRICKS_TOKEN", "OMNIGENT_API_KEY", "GOOSE_API_KEY", "GOOSE_PROVIDER",
	"GOOSE_MODEL", "KIRO_API_KEY", "BOB_API_KEY", "BOBSHELL_API_KEY",
	"HIVE_LITELLM_ENDPOINT", "HIVE_LITELLM_API_KEY", "KILO_AUTH_CONTENT",
	"KILO_CONFIG_CONTENT", "KILO_API_KEY", "KILO_ORG_ID", "META_API_KEY",
	"LLM_API_KEY", "LLM_BASE_URL", "LLM_MODEL",
}

// relayQuotaEnvNames are the quota reserve variables forwarded with their
// (non-secret, percentage) values, like the Justfile does.
var relayQuotaEnvNames = []string{
	"HIVE_CONTRIBUTOR_QUOTA_MIN_REMAINING_PCT",
	"HIVE_CONTRIBUTOR_QUOTA_SHORT_MIN_REMAINING_PCT",
	"HIVE_CONTRIBUTOR_QUOTA_WEEKLY_MIN_REMAINING_PCT",
	"HIVE_CONTRIBUTOR_QUOTA_SIMPLE_MIN_REMAINING_PCT",
	"HIVE_CONTRIBUTOR_QUOTA_MEDIUM_MIN_REMAINING_PCT",
	"HIVE_CONTRIBUTOR_QUOTA_COMPLEX_MIN_REMAINING_PCT",
	"HIVE_CONTRIBUTOR_QUOTA_UNKNOWN_MIN_REMAINING_PCT",
}

// relayLaunchEnvNames are forwarded with their values when set (launch-time
// options the relay reads from its environment, not from contributor.env).
var relayLaunchEnvNames = []string{
	"HIVE_AGENT_ROLE", "HIVE_CONTRIBUTOR_QUOTA_GUARD", "CONTRIBUTOR_MODE",
	"HIVE_CODEX_AUTO_USE_BANKED_RESET", "HIVE_MAX_NEW_TASKS", "HIVE_FIX_ONLY", "HIVE_AGENT_STRIP_AI_COAUTHORS",
	"HIVE_BATCH_IDLE_TIMEOUT", "HIVE_BATCH_POLL_INTERVAL",
	"HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED", "HIVE_CONTRIBUTOR_COPILOT_MONTHLY_ALLOWANCE",
	envBudgetKind, envBudgetMonthlyCap,
}

// RelayLaunchConfig names the relay LaunchRelayContainer runs.
type RelayLaunchConfig struct {
	// Name is the saved hive profile or relay, as `relay start` resolved it.
	Name string
	// Root is the contributor's config store (~/.config/hive).
	Root *ProfileStore
	// Instance is the relay's instance directory.
	Instance *ProfileStore
	// Stdout and Stderr receive the launch's output; the relay's container
	// logs stream to Stdout for the whole run. Nil discards output.
	Stdout, Stderr io.Writer
}

// ErrRelayLaunchSignalled means the launch stopped its container on
// SIGTERM/SIGINT and cleaned up after itself, like the Justfile's
// stop_container_on_signal: it is a stop, not a failure.
var ErrRelayLaunchSignalled = errors.New("relay launch stopped by signal")

// relayRuntimeRunCommand runs one container-runtime invocation (argv[0] is
// docker or podman). Tests replace it.
var relayRuntimeRunCommand = func(ctx context.Context, env []string, stdout, stderr io.Writer, argv ...string) error {
	if len(argv) == 0 {
		return errors.New("empty runtime command")
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) // #nosec G204 -- argv is built in this file from a saved, validated relay name
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = stdout, stderr
	return cmd.Run()
}

func relayRuntimeOutput(ctx context.Context, env []string, argv ...string) (string, error) {
	var buf bytes.Buffer
	err := relayRuntimeRunCommand(ctx, env, &buf, &buf, argv...)
	return buf.String(), err
}

// relayLaunchHome resolves ~ for staging and host config paths.
func relayLaunchHome() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("locate home directory for the relay launch: %w", err)
	}
	return home, nil
}

// RelayStageRootDir is where the launch's ephemeral staging dirs live:
// ${XDG_CACHE_HOME:-$HOME/.cache}/hive/relay-stage. See relayStageRootName
// for why it is under the home directory and not /tmp.
func RelayStageRootDir() (string, error) {
	if cache := os.Getenv("XDG_CACHE_HOME"); cache != "" {
		return filepath.Join(cache, "hive", relayStageRootName), nil
	}
	home, err := relayLaunchHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".cache", "hive", relayStageRootName), nil
}

// relayLaunchEnv is the sourced environment the launch resolves every
// variable from: the process environment overridden by the instance's
// gh-auth.env and contributor.env (in that order, so contributor.env wins),
// the way the Justfile's `set -a; source` leaves the shell. The instance's
// model and effort selection therefore win over whatever the caller's shell
// exported — a relay's own model must not be replaced by the launching
// shell's exports — while variables only the shell sets (CONTRIBUTOR_MODE,
// an operator's HIVE_CONTAINER_MEMORY, ...) still reach the launch.
type relayLaunchEnv struct {
	values    map[string]string
	order     []string
	unsetKeys map[string]bool
}

// relayEnvFileValue parses one KEY=VALUE line the way a shell `source` of
// hive's generated env files behaves: an optional `export ` prefix, a single
// assignment, and single- or double-quoted values.
func relayEnvFileLine(line string) (string, string, bool) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return "", "", false
	}
	line = strings.TrimPrefix(line, "export ")
	eq := strings.Index(line, "=")
	if eq <= 0 {
		return "", "", false
	}
	key, value := line[:eq], line[eq+1:]
	if len(value) >= 2 && (value[0] == '"' && value[len(value)-1] == '"' || value[0] == '\'' && value[len(value)-1] == '\'') {
		value = value[1 : len(value)-1]
	}
	return key, value, true
}

// readRelayEnvFile adds path's assignments over the current values.
func (e *relayLaunchEnv) readRelayEnvFile(path string) error {
	data, err := os.ReadFile(path) // #nosec G304 -- the instance's own env files
	if err != nil {
		return err
	}
	for _, line := range strings.Split(string(data), "\n") {
		key, value, ok := relayEnvFileLine(line)
		if !ok {
			continue
		}
		e.set(key, value)
	}
	return nil
}

func (e *relayLaunchEnv) set(key, value string) {
	if _, seen := e.values[key]; !seen {
		e.order = append(e.order, key)
	}
	e.values[key] = value
	delete(e.unsetKeys, key)
}

// value resolves key the way the sourced shell would: the file's assignment
// over the process environment.
func (e *relayLaunchEnv) value(key string) string {
	if v, ok := e.values[key]; ok {
		return v
	}
	if e.unsetKeys[key] {
		return ""
	}
	return os.Getenv(key)
}

// has reports presence, not value: HIVE_SESSION travels even when empty (it
// is the relay's opt-out of session labeling).
func (e *relayLaunchEnv) has(key string) bool {
	if _, ok := e.values[key]; ok {
		return true
	}
	if e.unsetKeys[key] {
		return false
	}
	_, ok := os.LookupEnv(key)
	return ok
}

// unset drops key from the sourced values AND from the process environment's
// contribution, so a narrowed provider's credential never reaches the
// container (pi's unselected-env pass).
func (e *relayLaunchEnv) unset(key string) {
	if _, seen := e.values[key]; seen {
		delete(e.values, key)
		for i, k := range e.order {
			if k == key {
				e.order = append(e.order[:i], e.order[i+1:]...)
				break
			}
		}
	}
	e.unsetKeys[key] = true
}

// environ renders the launch environment in KEY=VALUE form: the process
// environment, minus everything the files replaced or pi's pass dropped, with
// the sourced values over it.
func (e *relayLaunchEnv) environ() []string {
	out := make([]string, 0, len(e.order)+32)
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		if e.unsetKeys[key] {
			continue
		}
		if _, overridden := e.values[key]; overridden {
			continue
		}
		out = append(out, kv)
	}
	for _, key := range e.order {
		out = append(out, key+"="+e.values[key])
	}
	return out
}

// newRelayLaunchEnv sources the instance's gh-auth.env and contributor.env
// over the process environment, then pins the instance's model and effort
// selection (contribute-hive-instance exports AGENT_MODEL and
// AGENT_REASONING_EFFORT from the projected env before launching, so the
// file wins over the shell; an absent selection keeps the shell's value,
// except the model of a backend that picks its own: the relay would report the
// shell's to the hub as that backend's).
func newRelayLaunchEnv(instance *ProfileStore) (*relayLaunchEnv, error) {
	e := &relayLaunchEnv{values: map[string]string{}, unsetKeys: map[string]bool{}}
	for _, name := range []string{"gh-auth.env", "contributor.env"} {
		if err := e.readRelayEnvFile(filepath.Join(instance.dir, name)); err != nil {
			return nil, fmt.Errorf("read the relay's %s: %w", name, err)
		}
	}
	if _, saved := e.values["AGENT_MODEL"]; !saved && BackendPicksModel(e.values["AGENT_BACKEND"]) {
		e.unset("AGENT_MODEL")
	}
	return e, nil
}

// relayRelocateHub moves a contributor.env hub off the retired
// *.hive.kubestellar.io apex, whose certificate no longer covers it, to the
// live *.hive.hivecommons.dev host (label intact). The Justfile does the same
// in memory at launch.
func relayRelocateHub(hub string) string {
	if !strings.Contains(hub, retiredRelayHiveHost) {
		return hub
	}
	moved := strings.ReplaceAll(hub, "."+retiredRelayHiveHost, ".hive.hivecommons.dev")
	moved = strings.ReplaceAll(moved, "//"+retiredRelayHiveHost+"/", "//hive.hivecommons.dev/")
	return moved
}

// applyRelayQuotaReserve rewrites the projected contributor.env so this run
// carries reserve as its HIVE_CONTRIBUTOR_QUOTA_MIN_REMAINING_PCT, leaving the
// relay's saved reserve alone (the projection is rewritten on every launch, so
// the override lasts for this run only). Port of the Justfile block (#24539).
func applyRelayQuotaReserve(envPath, reserve string) error {
	if err := (QuotaReserve{MinRemainingPct: reserve}).Validate(); err != nil {
		return err
	}
	data, err := os.ReadFile(envPath) // #nosec G304 -- the instance's own projection
	if err != nil {
		return fmt.Errorf("read %s to apply the quota reserve: %w", envPath, err)
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "HIVE_CONTRIBUTOR_QUOTA_MIN_REMAINING_PCT=") {
			continue
		}
		out = append(out, line)
	}
	value, _ := strconv.Atoi(reserve)
	out = append(out, fmt.Sprintf("HIVE_CONTRIBUTOR_QUOTA_MIN_REMAINING_PCT=%d", value))
	return os.WriteFile(envPath, []byte(strings.Join(out, "\n")+"\n"), 0o600) // #nosec G703 -- rewrites the instance's own projected contributor.env (operator config), never request input
}

// claudeCredentialFile is the shape of ~/.claude/.credentials.json this
// launcher reads for the #5088 gate.
type claudeCredentialFile struct {
	ClaudeAiOauth *struct {
		AccessToken  string `json:"accessToken"`
		RefreshToken string `json:"refreshToken"`
		ExpiresAt    int64  `json:"expiresAt"`
	} `json:"claudeAiOauth"`
}

// claudeStagedCredentialUsable mirrors the Justfile's gate (and pkg/claude's
// ReadAccessToken rule): a claudeAiOauth block with a non-empty accessToken,
// not past its expiresAt (milliseconds). An expired access token is NOT
// usable in the container even when the host could refresh it: the staged
// copy carries no refresh token (#22403).
func claudeStagedCredentialUsable(path string, now time.Time) bool {
	creds, ok := readClaudeCredentialFile(path)
	if !ok {
		return false
	}
	o := creds.ClaudeAiOauth
	if o == nil || o.AccessToken == "" {
		return false
	}
	if o.ExpiresAt == 0 {
		return true
	}
	return o.ExpiresAt >= now.UnixMilli()
}

// claudeHostLoginRefreshable: the host holds a login Claude Code on the host
// can refresh by itself (it carries a refresh token). Only decides which
// remedy the #5088 gate names.
func claudeHostLoginRefreshable(path string) bool {
	creds, ok := readClaudeCredentialFile(path)
	return ok && creds.ClaudeAiOauth != nil && creds.ClaudeAiOauth.RefreshToken != ""
}

func readClaudeCredentialFile(path string) (claudeCredentialFile, bool) {
	var creds claudeCredentialFile
	data, err := os.ReadFile(path) // #nosec G304 -- the staged/host Claude login
	if err != nil {
		return creds, false
	}
	if err := json.Unmarshal(data, &creds); err != nil {
		return creds, false
	}
	return creds, true
}

// errClaudeLoginNotUsable: the host file is not a login with an access token.
var errClaudeLoginNotUsable = errors.New("not a Claude login with an access token")

// claudeRefreshlessLoginBytes is the Go twin of claude_refreshless_login's
// jq transform (bin/claude-login-restage.sh): the claudeAiOauth block of a
// host ~/.claude/.credentials.json WITHOUT refreshToken and
// refreshTokenExpiresAt, and nothing else from the file (#22403). Every other
// key of the block is carried through verbatim.
func claudeRefreshlessLoginBytes(data []byte) ([]byte, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		return nil, errClaudeLoginNotUsable
	}
	var oauth map[string]json.RawMessage
	if err := json.Unmarshal(top["claudeAiOauth"], &oauth); err != nil || oauth == nil {
		return nil, errClaudeLoginNotUsable
	}
	var access string
	if err := json.Unmarshal(oauth["accessToken"], &access); err != nil || access == "" {
		return nil, errClaudeLoginNotUsable
	}
	delete(oauth, "refreshToken")
	delete(oauth, "refreshTokenExpiresAt")
	return json.Marshal(map[string]map[string]json.RawMessage{"claudeAiOauth": oauth})
}

// claudeRefreshlessLogin writes the container's copy of the host's Claude
// login (claudeRefreshlessLoginBytes) at dst, in Go, on the host: the host
// file, and the refresh token it holds, are never mounted into any image
// (#22403). The write is atomic: a temporary file, mode 0600, renamed over
// the target, so the running container (dst's directory is its bind-mount
// source) never reads a half-written file. The temporary file is made one
// level up, in the stage root, which is 0700 and never mounted, so the
// container has no path to swap it for a symlink (#22436). Fails closed, the
// target left as it was: dst must not be a symlink or a directory (the
// container can plant either at that path, #22412; rename(2) replaces a
// symlink itself, never what it points at, and refuses a directory), and the
// stage root must exist, be owned by the current user and be neither group-
// nor world-writable.
func claudeRefreshlessLogin(src, dst string) error {
	data, err := os.ReadFile(src) // #nosec G304 -- the host's own Claude login
	if err != nil {
		return err
	}
	staged, err := claudeRefreshlessLoginBytes(data)
	if err != nil {
		return err
	}
	if info, err := os.Lstat(dst); err == nil && (info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
		return errors.New("the staged credential path is a symlink or a directory")
	}
	scratch, err := claudeRestageScratchDir(dst)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(scratch, ".claude-restage.*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	fail := func(err error) error {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		return fail(err)
	}
	if _, err := tmp.Write(staged); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, dst); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

// claudeRestageScratchDir is the directory that holds the temporary file:
// the physical parent of the staged directory (the launcher's stage root).
func claudeRestageScratchDir(dst string) (string, error) {
	stagedDir, err := filepath.EvalSymlinks(filepath.Dir(dst))
	if err != nil {
		return "", err
	}
	root := filepath.Dir(stagedDir)
	if root == stagedDir {
		return "", errors.New("the staged directory has no parent to hold the temporary file")
	}
	info, err := os.Stat(root)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode().Perm()&0o022 != 0 || !relayOwnedByCurrentUser(info) {
		return "", fmt.Errorf("%s is not a private directory owned by this user", root)
	}
	return root, nil
}

// Claude re-stage states (claude_restage_state in bin/claude-login-restage.sh).
const (
	claudeRestageNewer       = "newer"        // the host holds a newer, unexpired access token: re-stage it
	claudeRestageCurrent     = "current"      // the staged copy already holds the host's access token
	claudeRestageHostExpired = "host-expired" // the host's access token has expired or the host holds no login
	claudeRestageKept        = "kept"         // the staged copy holds a different token that expires no earlier (a /login inside the container)
)

// claudeRestageExpiry: expiresAt in ms; 0 means no recorded expiry, -1 no
// usable access token.
func claudeRestageExpiry(path string) (token string, expiresAt int64) {
	creds, ok := readClaudeCredentialFile(path)
	if !ok || creds.ClaudeAiOauth == nil || creds.ClaudeAiOauth.AccessToken == "" {
		return "", -1
	}
	return creds.ClaudeAiOauth.AccessToken, creds.ClaudeAiOauth.ExpiresAt
}

// claudeRestageState decides one re-stage pass (#22412) and never returns
// token material: the state, the host's expiry and the staged copy's.
func claudeRestageState(host, staged string, now time.Time) (state string, hostExp, stagedExp int64) {
	nowMS := now.UnixMilli()
	live := func(exp int64) bool { return exp == 0 || exp >= nowMS }
	hostTok, hostExp := claudeRestageExpiry(host)
	stagedTok, stagedExp := claudeRestageExpiry(staged)
	switch {
	case hostTok == "" || !live(hostExp):
		return claudeRestageHostExpired, hostExp, stagedExp
	case stagedTok == hostTok:
		return claudeRestageCurrent, hostExp, stagedExp
	case stagedTok == "" || !live(stagedExp) || stagedExp == 0 || hostExp == 0 || hostExp > stagedExp:
		return claudeRestageNewer, hostExp, stagedExp
	default:
		return claudeRestageKept, hostExp, stagedExp
	}
}

func claudeRestageMSUTC(ms int64) string {
	switch ms {
	case -1:
		return "unknown"
	case 0:
		return "no recorded expiry"
	}
	return time.UnixMilli(ms).UTC().Format("2006-01-02 15:04 UTC")
}

// claudeRestager is the launcher's re-stage watcher (claude_restage_once):
// one pass re-stages a newer host access token into the running container
// and prints one audit line for it; when the staged token is within warn of
// its expiry (or past it) and the host has nothing newer, it warns once per
// staged expiry, naming the fix. The launcher never refreshes the host's
// login itself. Nothing it prints is token material.
type claudeRestager struct {
	host, staged string
	warn         time.Duration
	out          io.Writer
	warnedFor    int64
}

func (r *claudeRestager) once(now time.Time) {
	stamp := now.UTC().Format("15:04:05")
	state, hostExp, stagedExp := claudeRestageState(r.host, r.staged, now)
	switch state {
	case claudeRestageNewer:
		if err := claudeRefreshlessLogin(r.host, r.staged); err != nil {
			fmt.Fprintf(r.out, "[%s] ⚠  could not re-stage the host's Claude login into the container; the staged access token is kept (#22412)\n", stamp)
			return
		}
		r.warnedFor = 0
		fmt.Fprintf(r.out, "[%s] Re-staged the host's Claude login into the container: access token only, valid until %s (was %s; #22412)\n", stamp, claudeRestageMSUTC(hostExp), claudeRestageMSUTC(stagedExp))
		return
	case claudeRestageKept:
		return
	}
	if stagedExp <= 0 || stagedExp > now.Add(r.warn).UnixMilli() || r.warnedFor == stagedExp {
		return
	}
	r.warnedFor = stagedExp
	when := "expires at " + claudeRestageMSUTC(stagedExp)
	if stagedExp < now.UnixMilli() {
		when = "expired at " + claudeRestageMSUTC(stagedExp)
	}
	switch {
	case state == claudeRestageHostExpired && claudeHostLoginRefreshable(r.host):
		fmt.Fprintf(r.out, "[%s] ⚠  The container's Claude access token %s, and the host's own access token has expired too. Start claude on this host once (it refreshes the login by itself, no /login needed); the new token is re-staged into the running container automatically (#22412).\n", stamp, when)
	case state == claudeRestageHostExpired:
		fmt.Fprintf(r.out, "[%s] ⚠  The container's Claude access token %s, and the host's Claude login has expired with no refresh token. Run claude on this host and /login; the new token is re-staged into the running container automatically (#22412).\n", stamp, when)
	default:
		fmt.Fprintf(r.out, "[%s] ⚠  The container's Claude access token %s, and the host has not refreshed its login yet. Using claude on this host refreshes it; the new token is re-staged into the running container automatically (#22412).\n", stamp, when)
	}
}

// relayStageCopy copies src into the staging tree at dst when it exists,
// preserving modes (cp -a semantics for the files and directories hive stages:
// regular files, directories and symlinks; sockets and devices are skipped).
// Failures are non-fatal, like the Justfile's `|| true` stage_copy: a missing
// or unreadable source yields a fresh config.
//
// The top-level source is resolved through any symlink first: a contributor
// whose ~/.codex is a symlink into a dotfiles checkout must get a COPY of
// that tree, not a staged symlink the runtime would resolve on the host and
// bind-mount read-write (the H6 copy boundary). Symlinks INSIDE the tree are
// preserved as cp -a does; inside the container they resolve against the
// staged copy, never the host.
func relayStageCopy(src, dst string) error {
	if resolved, err := filepath.EvalSymlinks(src); err == nil {
		src = resolved
	}
	return relayStageCopyTree(src, dst)
}

func relayStageCopyTree(src, dst string) error {
	info, err := os.Lstat(src) // #nosec G703 -- src is the contributor's own CLI config dir (or an entry inside it), never remote input
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return nil //nolint:nilerr // unreadable source: stage a fresh config, as the Justfile does
	}
	switch {
	case info.IsDir():
		if err := os.MkdirAll(dst, info.Mode().Perm()); err != nil { // #nosec G703 -- dst is inside the launch's own staging root
			return err
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return nil //nolint:nilerr // best-effort copy, as the Justfile's
		}
		for _, entry := range entries {
			if err := relayStageCopyTree(filepath.Join(src, entry.Name()), filepath.Join(dst, entry.Name())); err != nil {
				return err
			}
		}
		return nil
	case info.Mode()&os.ModeSymlink != 0:
		target, err := os.Readlink(src)
		if err != nil {
			return nil //nolint:nilerr // best-effort copy
		}
		_ = os.Remove(dst) // #nosec G703 -- removes the staged copy inside the launch's own staging root
		return os.Symlink(target, dst)
	case info.Mode().IsRegular():
		data, err := os.ReadFile(src) // #nosec G304,G703 -- staging the host's own CLI config
		if err != nil {
			return nil //nolint:nilerr // best-effort copy
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil { // #nosec G703 -- dst is inside the launch's own staging root
			return err
		}
		return os.WriteFile(dst, data, info.Mode().Perm()) // #nosec G703 -- writes the staged copy inside the launch's own staging root
	default:
		return nil // sockets, devices, fifos: nothing to stage
	}
}

// relayStageCopyFile copies one regular file preserving its mode (cp -p).
func relayStageCopyFile(src, dst string) bool {
	info, err := os.Stat(src)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	data, err := os.ReadFile(src) // #nosec G304 -- an allowlisted host config file
	if err != nil {
		return false
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return false
	}
	return os.WriteFile(dst, data, info.Mode().Perm()) == nil // #nosec G703 -- writes the staged copy inside the launch's own staging root
}

// relayLaunchPlan is one resolved, validated launch: everything the staging
// and container steps need, computed before any ephemeral directory exists.
type relayLaunchPlan struct {
	cfg      RelayLaunchConfig
	env      *relayLaunchEnv
	home     string
	image    string
	runtime  string
	rootless bool // docker running rootless
	// runtimeExplicit: HIVE_CONTAINER_RUNTIME was set in the launching
	// shell, so the docker->podman startup fallback must not override it.
	runtimeExplicit bool
	backend         string
	model           string
	hub             string
	stdout          io.Writer
	stderr          io.Writer
	// imageUpdateRestart is set by the auto-update watcher (#28142) once it
	// has stopped the container to move the relay to a newer contributor
	// image; the launch loop reads it when the container has exited and
	// starts again, which pulls and runs the new image.
	imageUpdateRestart atomic.Bool
}

// LaunchRelayContainer projects, stages and runs the relay's contributor
// container without a hive checkout, and returns when the container has exited
// and everything it staged is cleaned up. It is the launcher `relay supervise`
// runs when no Justfile resolves (#24866); its output is the launch log.
func LaunchRelayContainer(ctx context.Context, cfg RelayLaunchConfig) error {
	plan, err := prepareRelayLaunch(ctx, cfg)
	if err != nil {
		return err
	}
	return plan.launch(ctx)
}

// prepareRelayLaunch does everything up to staging: the instance projection
// (contribute-hive-instance's body), the environment sourcing and the
// validation the Justfile performs before the banner.
func prepareRelayLaunch(ctx context.Context, cfg RelayLaunchConfig) (*relayLaunchPlan, error) {
	plan := &relayLaunchPlan{
		cfg:    cfg,
		stdout: io.Discard,
		stderr: io.Discard,
	}
	if cfg.Stdout != nil {
		plan.stdout = cfg.Stdout
	}
	if cfg.Stderr != nil {
		plan.stderr = cfg.Stderr
	}
	home, err := relayLaunchHome()
	if err != nil {
		return nil, err
	}
	plan.home = home
	if cfg.Root == nil || cfg.Instance == nil || cfg.Name == "" {
		return nil, fmt.Errorf("relay launch: no saved hive or relay named %q", cfg.Name)
	}
	// The instance projection: gh-auth.env and the gh sign-in follow the
	// relay into its private config dir, and this run's quota reserve is
	// written into the projected contributor.env (port of
	// contribute-hive-instance).
	if _, err := os.Stat(filepath.Join(cfg.Root.dir, "gh-auth.env")); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("not set up yet: no gh-auth.env in " + cfg.Root.dir + " — run 'hivectl hives add <name> --hub <url>' and register, or 'just contribute-setup <backend>' from a hive checkout")
		}
		return nil, fmt.Errorf("read gh-auth.env: %w", err)
	}
	dir, err := cfg.Root.ProjectProfile(cfg.Name)
	if err != nil {
		return nil, fmt.Errorf("project the relay's instance directory: %w", err)
	}
	if filepath.Base(dir) != filepath.Base(cfg.Instance.dir) {
		return nil, fmt.Errorf("projected instance directory %s, not %s; update hivectl", dir, cfg.Instance.dir)
	}
	// The env-stage mount needs a real file to mount (a missing bind source
	// would become a root-owned directory inside the container), and the
	// launch reads it right below.
	if _, err := os.Stat(filepath.Join(dir, "contributor.env")); err != nil {
		return nil, fmt.Errorf("not set up yet: no contributor.env in %s — run 'hivectl hives add <name> --hub <url>' and register, or 'just contribute-setup <backend>' from a hive checkout", dir)
	}
	if err := copyRelayLaunchFile(filepath.Join(cfg.Root.dir, "gh-auth.env"), filepath.Join(dir, "gh-auth.env"), 0o600); err != nil {
		return nil, err
	}
	// #24539: a GitHub sign-in stored by `hivectl contribute github-sign-in`
	// follows gh-auth.env into the instance; after a sign-out the instance
	// copy goes too.
	hosts := filepath.Join(cfg.Root.dir, "gh", "hosts.yml")
	instanceHosts := filepath.Join(dir, "gh", "hosts.yml")
	if _, err := os.Stat(hosts); err == nil {
		if err := os.MkdirAll(filepath.Join(dir, "gh"), 0o700); err != nil {
			return nil, err
		}
		if err := copyRelayLaunchFile(hosts, instanceHosts, 0o600); err != nil {
			return nil, err
		}
	} else {
		_ = os.Remove(instanceHosts)
	}
	if reserve := os.Getenv(RelayQuotaReserveEnv); reserve != "" {
		if err := applyRelayQuotaReserve(filepath.Join(dir, "contributor.env"), reserve); err != nil {
			return nil, fmt.Errorf("apply this run's quota reserve: %w", err)
		}
	}
	env, err := newRelayLaunchEnv(cfg.Instance)
	if err != nil {
		return nil, err
	}
	plan.env = env
	plan.backend = env.value("AGENT_BACKEND")
	if plan.backend == "" {
		plan.backend = "claude"
	}
	plan.model = env.value("AGENT_MODEL")
	plan.hub = relayRelocateHub(env.value("HIVE_HUB"))
	if plan.hub == "" {
		plan.hub = defaultRelayHiveHub
	}
	// Backend and mode validation, before anything starts.
	if relayLocalOnlyBackends[plan.backend] {
		return nil, fmt.Errorf("%s runs only in local mode (it is not in the contributor image); launch it from a hive checkout: just contribute-hive %s local", plan.backend, plan.backend)
	}
	if !relayContainerBackends[plan.backend] {
		return nil, fmt.Errorf("unknown backend %q; supported: %s", plan.backend, strings.Join(sortedRelayBackends(), ", "))
	}
	if v := env.value("HIVE_CONTAINER_OCI_RUNTIME"); v != "" {
		return nil, errors.New("krun mode (HIVE_CONTAINER_OCI_RUNTIME=krun) needs a hive checkout's launcher for its microVM preflights; start it with just contribute-hive <backend> krun from a checkout, or unset HIVE_CONTAINER_OCI_RUNTIME for a plain container")
	}
	if plan.backend == "bob" && env.value("BOB_API_KEY") == "" && env.value("BOBSHELL_API_KEY") == "" {
		return nil, errors.New("BOB_API_KEY (or legacy BOBSHELL_API_KEY) not set — Bob cannot authenticate")
	}
	if plan.backend == "litellm" && env.value("HIVE_LITELLM_ENDPOINT") == "" {
		return nil, errors.New("HIVE_LITELLM_ENDPOINT not set; run 'just contribute-setup litellm' from a hive checkout or set it in contributor.env")
	}
	if notice := cfg.Instance.LiteLLMEndpointNotice(); notice != "" {
		fmt.Fprintln(plan.stderr, notice)
	}
	// opencode and openhands run headless only: the relay has no pane classifier for them.
	if (plan.backend == "opencode" || plan.backend == "openhands") && env.value("CONTRIBUTOR_MODE") == "" {
		env.set("CONTRIBUTOR_MODE", "headless")
	}
	// Runtime resolution: HIVE_CONTAINER_RUNTIME from the launching shell
	// wins, else docker, else podman (the Justfile's detect order, see the
	// posture note there; #2535).
	plan.runtime = os.Getenv("HIVE_CONTAINER_RUNTIME")
	plan.runtimeExplicit = plan.runtime != ""
	if plan.runtime == "" {
		if _, err := exec.LookPath("docker"); err == nil {
			plan.runtime = "docker"
		} else if _, err := exec.LookPath("podman"); err == nil {
			plan.runtime = "podman"
		} else {
			return nil, errors.New("no container runtime found; install docker or podman, or set HIVE_CONTAINER_RUNTIME")
		}
	}
	if plan.runtime != "docker" && plan.runtime != "podman" {
		return nil, fmt.Errorf("HIVE_CONTAINER_RUNTIME=%s is not supported; use docker or podman", plan.runtime)
	}
	plan.image = os.Getenv(ContributorImageEnv)
	if plan.image == "" {
		plan.image = defaultContributorImage
	}
	if plan.runtime == "docker" {
		// Rootless Docker (#19076): the daemon runs in a user namespace
		// where the host user is container root and the image's dev user
		// is an unmapped sub-uid, so host-owned 0600 config is unreadable
		// inside. Docker has no keep-id; the bind sources are staged and
		// chowned through the userns instead of widening any file mode.
		out, err := relayRuntimeOutput(ctx, env.environ(), plan.runtime, "info", "--format", "{{.SecurityOptions}}")
		plan.rootless = err == nil && strings.Contains(out, "name=rootless")
	}
	return plan, nil
}

func sortedRelayBackends() []string {
	backends := make([]string, 0, len(relayContainerBackends))
	for b := range relayContainerBackends {
		backends = append(backends, b)
	}
	sort.Strings(backends)
	return backends
}

func copyRelayLaunchFile(src, dst string, mode os.FileMode) error {
	data, err := os.ReadFile(src) // #nosec G304 -- the contributor's own config
	if err != nil {
		return fmt.Errorf("read %s: %w", src, err)
	}
	if err := os.WriteFile(dst, data, mode); err != nil { // #nosec G703 -- dst is inside the launch's own staging root; copies the contributor's own config
		return fmt.Errorf("write %s: %w", dst, err)
	}
	return os.Chmod(dst, mode)
}

// ──────────────────────────────────────────────────────────────────────────
// One-shot helpers from the contributor image (#24866's design: the staging
// rules are not ported to Go; the image runs them against the host dirs).

// relayHelperMount is one host directory a one-shot helper container gets.
type relayHelperMount struct {
	host      string
	container string
	readonly  bool
}

// relayHelperSpec is everything relayHelperArgv needs; a pure builder so
// tests can pin the UID/label matrix that decides whether a helper can read
// the host's 0600 config and write the staging tree.
type relayHelperSpec struct {
	runtime    string
	rootless   bool
	image      string
	uid, gid   int
	entrypoint string
	envArgs    []string // explicit NAME=VALUE (non-secret) args, or a bare NAME the runtime reads from the launcher env (a secret)
	mounts     []relayHelperMount
	// capAdd lists the capabilities a helper keeps after --cap-drop=ALL;
	// only the rootless-Docker helpers that cross the staged tree's uid
	// boundary need any (chownStages, the staged budget refresh's read and
	// write helpers).
	capAdd []string
	// network keeps the helper on the default network; only the hub
	// admission preflight and the local-model hostname resolution need it.
	network bool
	// hostNetwork runs the helper on the HOST's network stack instead: only
	// the #25178 gateway forwarder, which must bind the container bridge's
	// gateway address and reach the host's loopback — the network position
	// the Justfile's host-run forwarder has. Incompatible with network (the
	// default bridge), and never used for the relay container itself.
	hostNetwork bool
	// detached runs the helper with -d and the given --name instead of --rm:
	// only the #25178 gateway forwarder, a long-lived helper whose lifetime
	// the launch owns (cleanup removes it by name; a launcher killed without
	// cleanup is swept by the next launch of the instance).
	detached bool
	name     string
	// liveTree: the helper touches a staging tree the RUNNING contributor
	// container has mounted (the omp sync-back timer). Under podman with
	// SELinux a :Z mount would relabel that tree with the helper's own MCS
	// category and lock the container out of its own config, so such a
	// helper runs with label separation disabled and unlabelled mounts.
	liveTree bool
	args     []string
}

// relayHelperCapsChown is what `chown -R` from container root needs across a
// staging tree whose files already belong to another uid: CHOWN to change
// the owner, DAC_OVERRIDE and DAC_READ_SEARCH to descend into 0700 dirs it
// no longer owns. The staged budget refresh (relay_budget_stage.go) needs the
// same powers to read and rewrite files in that tree.
var relayHelperCapsChown = []string{"CHOWN", "DAC_OVERRIDE", "DAC_READ_SEARCH"}

// relayHelperArgv builds the one-shot helper invocation. Identity, per
// runtime, is the host user:
//   - podman: --userns=keep-id:uid=1000,gid=1000, so the image's dev user
//     (uid 1000) IS the host user — it reads host-owned 0600 config and
//     writes host-owned staging dirs, exactly as the contributor container
//     itself does.
//   - rootless docker: --user 0:0, because container root maps to the host
//     user through the daemon's user namespace (what rootless_stage_owner
//     has always relied on).
//   - rootful docker: --user <host-uid>:<host-gid>, so files the helper
//     writes into the staging tree land host-owned and the contributor
//     container can use them whatever the host's uid is.
//
// Most helpers are file-to-file transforms over bind mounts that may carry
// a host credential (the omp auth table), so they run with no network, no
// new privileges and every capability dropped (spec.capAdd re-adds the few
// the chown helper needs). The two helpers that must reach out (the hub
// admission preflight fetches the hub's model rules; the local-model helper
// resolves the server's hostname) set spec.network and mount no host file.
//
// Mount labels follow the Justfile's convention: podman gets the private
// label (:Z, :ro,Z), docker none; a spec.liveTree helper gets no label at
// all and runs with label separation disabled instead.
func relayHelperArgv(spec relayHelperSpec) []string {
	argv := []string{spec.runtime, "run"}
	if spec.detached {
		argv = append(argv, "-d", "--name="+spec.name)
	} else {
		argv = append(argv, "--rm")
	}
	switch {
	case spec.hostNetwork:
		argv = append(argv, "--network", "host")
	case !spec.network:
		argv = append(argv, "--network=none")
	}
	argv = append(argv, "--security-opt=no-new-privileges", "--cap-drop=ALL")
	if spec.liveTree && spec.runtime == "podman" {
		argv = append(argv, "--security-opt=label=disable")
	}
	for _, c := range spec.capAdd {
		argv = append(argv, "--cap-add="+c)
	}
	switch {
	case spec.runtime == "podman":
		argv = append(argv, "--userns=keep-id:uid=1000,gid=1000")
	case spec.rootless:
		argv = append(argv, "--user", "0:0")
	default:
		argv = append(argv, "--user", strconv.Itoa(spec.uid)+":"+strconv.Itoa(spec.gid))
	}
	for _, m := range spec.mounts {
		arg := "-v=" + m.host + ":" + m.container
		if spec.runtime == "podman" && !spec.liveTree {
			if m.readonly {
				arg += ":ro,Z"
			} else {
				arg += ":Z"
			}
		} else if m.readonly {
			arg += ":ro"
		}
		argv = append(argv, arg)
	}
	for _, e := range spec.envArgs {
		argv = append(argv, "-e="+e)
	}
	argv = append(argv, "--entrypoint", spec.entrypoint, spec.image)
	return append(argv, spec.args...)
}

// runImageHelper runs one helper from the contributor image against host
// directories and returns its combined output.
func (p *relayLaunchPlan) runImageHelper(ctx context.Context, entrypoint string, envArgs []string, mounts []relayHelperMount, args ...string) (string, error) {
	return p.runImageHelperCaps(ctx, entrypoint, envArgs, mounts, nil, args...)
}

// runImageHelperNet is runImageHelper for the helpers that need the network
// (checkAdmission, the local-model endpoint resolution); they mount no host
// file.
func (p *relayLaunchPlan) runImageHelperNet(ctx context.Context, entrypoint string, envArgs []string, mounts []relayHelperMount, args ...string) (string, error) {
	argv := relayHelperArgv(relayHelperSpec{
		runtime: p.runtime, rootless: p.rootless, image: p.image,
		uid: os.Getuid(), gid: os.Getgid(),
		entrypoint: entrypoint, envArgs: envArgs, mounts: mounts, network: true, args: args,
	})
	return relayRuntimeOutput(ctx, p.env.environ(), argv...)
}

// runImageHelperCaps is runImageHelper for the helpers that keep
// capabilities (chownStages, and the staged budget refresh's read and write
// helpers, relay_budget_stage.go).
func (p *relayLaunchPlan) runImageHelperCaps(ctx context.Context, entrypoint string, envArgs []string, mounts []relayHelperMount, capAdd []string, args ...string) (string, error) {
	argv := relayHelperArgv(relayHelperSpec{
		runtime: p.runtime, rootless: p.rootless, image: p.image,
		uid: os.Getuid(), gid: os.Getgid(),
		entrypoint: entrypoint, envArgs: envArgs, mounts: mounts, capAdd: capAdd, args: args,
	})
	return relayRuntimeOutput(ctx, p.env.environ(), argv...)
}

// runImageHelperLiveTree is runImageHelper for a helper that touches a
// staging tree the running contributor container has mounted (the omp
// sync-back timer): it must not relabel that tree under SELinux.
func (p *relayLaunchPlan) runImageHelperLiveTree(ctx context.Context, entrypoint string, envArgs []string, mounts []relayHelperMount, args ...string) (string, error) {
	argv := relayHelperArgv(relayHelperSpec{
		runtime: p.runtime, rootless: p.rootless, image: p.image,
		uid: os.Getuid(), gid: os.Getgid(),
		entrypoint: entrypoint, envArgs: envArgs, mounts: mounts, liveTree: true, args: args,
	})
	return relayRuntimeOutput(ctx, p.env.environ(), argv...)
}

// helperMountsFor builds the mounts a helper needs for host paths that must
// exist (docker creates a missing bind source as a root-owned directory, so a
// nonexistent path is never mounted).
func helperMountsFor(paths ...relayHelperMount) []relayHelperMount {
	var mounts []relayHelperMount
	for _, m := range paths {
		if _, err := os.Stat(m.host); err == nil {
			mounts = append(mounts, m)
		}
	}
	return mounts
}

// relayLaunchStaging is one attempt's ephemeral staging tree.
type relayLaunchStaging struct {
	root             string
	cliStage         string
	envStage         string
	ghStage          string
	configStage      string
	containerStarted bool
	// forwarderContainer is the #25178 gateway forwarder this launch started,
	// named so cleanup can remove it with the relay's own container.
	forwarderContainer string
	// rootlessStages are the trees the rootless-Docker chown handed to uid
	// 1000; cleanup hands them back before removing them.
	rootlessStages []string
	// agyPersist and agyStore carry the agy opt-in store decision from
	// staging into cleanup (#23818).
	agyPersist bool
	agyStore   string
}

func (p *relayLaunchPlan) newStaging() (*relayLaunchStaging, error) {
	root, err := RelayStageRootDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, fmt.Errorf("create relay staging root %s: %w", root, err)
	}
	st := &relayLaunchStaging{root: root}
	if st.cliStage, err = os.MkdirTemp(root, "hive-cli-stage."); err != nil {
		return nil, fmt.Errorf("create CLI staging dir: %w", err)
	}
	if err := os.Chmod(st.cliStage, 0o700); err != nil {
		return nil, err
	}
	if st.envStage, err = os.MkdirTemp(root, "hive-env-stage."); err != nil {
		return nil, fmt.Errorf("create env staging dir: %w", err)
	}
	if err := os.Chmod(st.envStage, 0o700); err != nil {
		return nil, err
	}
	return st, nil
}

// dirs lists every staging directory, for the rootless chown-back and the
// cleanup, in the Justfile's removal order.
func (st *relayLaunchStaging) dirs() []string {
	var out []string
	for _, d := range []string{st.cliStage, st.envStage, st.configStage, st.ghStage} {
		if d != "" {
			out = append(out, d)
		}
	}
	return out
}

// relayBackendStage is what staging one backend produced.
type relayBackendStage struct {
	mounts        []string // complete -v arguments for the contributor container
	envArgs       []string // extra -e arguments (e.g. HIVE_CLAUDE_LOGIN_STAGING)
	netHost       bool     // --network host (pi always; omp only on the opt-in)
	ompSync       bool     // the omp credential sync-back runs while the container runs
	claudeRestage bool
	agyPersist    bool
	agyStore      string
}

// volSuf and roSuf are the volume-option suffixes per runtime: podman gets
// SELinux-friendly labels (,Z private for the staged copies, ,ro,Z for
// read-only host config), docker nothing.
func (p *relayLaunchPlan) volSuf() string {
	if p.runtime == "podman" {
		return ":Z"
	}
	return ""
}

func (p *relayLaunchPlan) roSuf() string {
	if p.runtime == "podman" {
		return ":ro,Z"
	}
	return ":ro"
}

// stageBackend stages the backend's CLI config into st, the H6/CWE-668
// boundary: the container gets a writable copy under cliStage, never the
// contributor's real host config. Per-backend rules that live in a helper
// (pi, omp, agy, the Claude login) run from the image.
func (p *relayLaunchPlan) stageBackend(ctx context.Context, st *relayLaunchStaging) (*relayBackendStage, error) {
	out := &relayBackendStage{}
	stage := func(src, name string) {
		_ = relayStageCopy(src, filepath.Join(st.cliStage, name))
	}
	mount := func(sub, target string) {
		out.mounts = append(out.mounts, "-v="+filepath.Join(st.cliStage, sub)+":"+target+p.volSuf())
	}
	switch p.backend {
	case "claude":
		return p.stageClaude(ctx, st)
	case "copilot":
		if dir := filepath.Join(p.home, ".copilot"); dirExists(dir) {
			stage(dir, ".copilot")
			// The MCP writer lock and its binding name the HOST directory
			// and lock inodes; copied into the container they never match,
			// so Copilot rejects the lock and MCP never starts (#21895).
			// Copilot recreates both on launch.
			_ = os.Remove(filepath.Join(st.cliStage, ".copilot", ".mcp-writer.binding"))
			_ = os.Remove(filepath.Join(st.cliStage, ".copilot", ".mcp-writer.lock"))
			mount(".copilot", "/home/dev/.copilot")
		}
	case "goose":
		// Always a writable goose config dir (the entrypoint may write
		// config.yaml on first run); seeded from the host copy if present.
		stage(filepath.Join(p.home, ".config", "goose"), "goose")
		if err := os.MkdirAll(filepath.Join(st.cliStage, "goose"), 0o700); err != nil {
			return nil, err
		}
		mount("goose", "/home/dev/.config/goose")
	case "codex":
		dir := os.Getenv("CODEX_HOME")
		if dir == "" {
			dir = filepath.Join(p.home, ".codex")
		}
		if dirExists(dir) {
			stage(dir, ".codex")
			mount(".codex", "/home/dev/.codex")
		}
	case "pi":
		return p.stagePi(ctx, st)
	case "omp":
		return p.stageOmp(ctx, st)
	case "cline":
		return p.stageCline(ctx, st)
	case "agy":
		return p.stageAgy(ctx, st)
	case "opencode":
		// opencode auth login writes a credential file (not an interactive
		// per-session OAuth flow like agy), so it can inherit a signed-in
		// session via a mount — stage it when present.
		if dir := filepath.Join(p.home, ".local", "share", "opencode"); dirExists(dir) {
			stage(dir, "opencode")
			mount("opencode", "/home/dev/.local/share/opencode")
		}
	case "openhands":
		dir := os.Getenv("OPENHANDS_PERSISTENCE_DIR")
		if dir == "" {
			dir = filepath.Join(p.home, ".openhands")
		}
		// Stage ONLY the saved setup, never the directory (#27282):
		// ~/.openhands also holds conversations/, a full JSON transcript
		// of every session the contributor has run on this machine (the
		// reader in crux/agent/repeat_failure_openhands.go parses it) —
		// the same transcript exposure #7836 closed for ~/.claude.
		if relayFileExists(filepath.Join(dir, "agent_settings.json")) {
			dst := filepath.Join(st.cliStage, ".openhands")
			if err := os.MkdirAll(dst, 0o700); err != nil {
				return nil, err
			}
			// A failed copy must not be silent (#27285 review): the launch
			// still mounts the (empty) staged directory, so say so rather
			// than let the contributor discover an unauthenticated run.
			if relayStageCopyFile(filepath.Join(dir, "agent_settings.json"), filepath.Join(dst, "agent_settings.json")) {
				fmt.Fprintf(p.stderr, "Staged:    agent_settings.json from %s (allowlist: agent_settings.json; conversations/ stays on the host)\n", dir)
			} else {
				fmt.Fprintf(p.stderr, "Staged:    nothing from %s (agent_settings.json could not be copied: the container starts without the saved setup)\n", dir)
			}
			mount(".openhands", "/home/dev/.openhands")
		}
	}
	return out, nil
}

func dirExists(path string) bool {
	info, err := os.Stat(path) // #nosec G703 -- callers pass the contributor's own config paths (HOME- or operator-env-derived), stat only
	return err == nil && info.IsDir()
}

func relayFileExists(path string) bool {
	info, err := os.Stat(path) // #nosec G703 -- callers pass the contributor's own config paths (HOME- or operator-env-derived), stat only
	return err == nil && !info.IsDir()
}

// stageClaude: an allowlist of ~/.claude, never the directory (#7836) — the
// directory holds every transcript, the prompt history and the private
// CLAUDE.md. The login is staged WITHOUT its refresh token (#22403), by the
// launcher itself, on the host: the host file is never mounted into an
// image, so no image (the contributor tag is a moving one) ever has the
// refresh token in reach.
func (p *relayLaunchPlan) stageClaude(_ context.Context, st *relayLaunchStaging) (*relayBackendStage, error) {
	out := &relayBackendStage{claudeRestage: true}
	src := filepath.Join(p.home, ".claude")
	dst := filepath.Join(st.cliStage, ".claude")
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return nil, err
	}
	var staged []string
	note := ""
	creds := filepath.Join(src, ".credentials.json")
	if relayFileExists(creds) {
		// claude_refreshless_login in Go: the claudeAiOauth block with the
		// access token only, atomically and 0600, never through a symlink at
		// the target (#22403/#22436).
		if err := claudeRefreshlessLogin(creds, filepath.Join(dst, ".credentials.json")); err == nil {
			staged = append(staged, ".credentials.json")
			note = " (access token only: the refresh token stays with the host login, #22403)"
		}
	}
	if relayStageCopyFile(filepath.Join(src, "settings.json"), filepath.Join(dst, "settings.json")) {
		staged = append(staged, "settings.json")
	}
	names := "nothing"
	if len(staged) > 0 {
		names = strings.Join(staged, " ")
	}
	fmt.Fprintf(p.stderr, "Staged:    %s from %s%s (allowlist: .credentials.json settings.json; transcripts, history and memory stay on the host)\n", names, src, note)
	relayStageCopy(filepath.Join(p.home, ".config", "claude-code"), filepath.Join(st.cliStage, "claude-code"))
	if err := os.MkdirAll(filepath.Join(st.cliStage, "claude-code"), 0o700); err != nil {
		return nil, err
	}
	out.mounts = []string{
		"-v=" + dst + ":/home/dev/.claude" + p.volSuf(),
		"-v=" + filepath.Join(st.cliStage, "claude-code") + ":/home/dev/.config/claude-code" + p.volSuf(),
	}
	// #22403: tells the relay its Claude login is a borrowed access token.
	out.envArgs = []string{"-e=HIVE_CLAUDE_LOGIN_STAGING=access-only"}
	// #5088: say so when the staged credential cannot authenticate. The
	// container gets a COPY in a staging dir the cleanup deletes; what that
	// also does, silently, is throw away a login performed inside the
	// container. Interactive: warn and name the fix (log in on the HOST,
	// where the credential persists). Headless: fail — there is no human to
	// answer a login prompt and the relay would sit at one forever.
	// ANTHROPIC_API_KEY is a complete alternative to the OAuth file, so a
	// contributor authenticating that way is never warned.
	if p.env.value("ANTHROPIC_API_KEY") == "" && !claudeStagedCredentialUsable(filepath.Join(dst, ".credentials.json"), time.Now()) {
		refreshable := claudeHostLoginRefreshable(creds)
		if p.env.value("CONTRIBUTOR_MODE") == "headless" {
			// Do not leave the credential copy sitting on disk: the cleanup
			// that would remove it is not registered yet.
			_ = os.RemoveAll(st.cliStage)
			msg := "no usable Claude credential to stage into the container"
			if refreshable {
				msg += ". The host's Claude access token has expired; the container is given the access token only, never the refresh token (#22403), so it cannot refresh it. Start claude on this host once (it refreshes the login by itself, no /login needed), quit it, then re-run"
			} else {
				msg += ". Run claude on this host and /login, quit once it reports you signed in, then re-run"
			}
			return nil, errors.New(msg)
		}
		fmt.Fprintf(p.stderr, "⚠  No usable Claude credential was staged into the container.\n")
		if refreshable {
			fmt.Fprintf(p.stderr, "    The host's Claude access token has expired. The container is given\n    the access token only, never the refresh token (#22403), so it cannot\n    refresh it. Start claude on this host once (it refreshes the login by\n    itself, no /login needed), then restart the relay.\n")
		}
		fmt.Fprintf(p.stderr, "    The CLI will come up at its login menu. A login completed inside the\n    container works for this run only: the container writes a throwaway\n    ~/.claude that is deleted when the launch exits (#5088).\n")
	}
	return out, nil
}

// stagePi: ~/.pi is copied and then narrowed to the selected provider by
// pi-backend.js --stage, from the image; pi alone always gets host
// networking, because the lemonade plugin discovers host-local models via a
// UDP beacon and HTTP fallbacks on localhost.
func (p *relayLaunchPlan) stagePi(ctx context.Context, st *relayLaunchStaging) (*relayBackendStage, error) {
	out := &relayBackendStage{netHost: true}
	if strings.HasPrefix(p.model, "mlx/") {
		if runtime.GOOS == "darwin" && p.runtime != "docker" {
			return nil, errors.New("MLX container mode on macOS requires Docker Desktop 4.34+ with host networking enabled; podman machine host networking reaches its Linux VM, not the Mac's loopback MLX server")
		}
	}
	piDir := filepath.Join(p.home, ".pi")
	if dirExists(piDir) {
		_ = relayStageCopy(piDir, filepath.Join(st.cliStage, ".pi"))
		mounts := helperMountsFor(relayHelperMount{host: st.cliStage, container: "/stage"})
		if _, err := p.runImageHelper(ctx, "node", nil, mounts, "/usr/local/bin/pi-backend.js", "--stage", p.model, "/stage/.pi"); err != nil {
			return nil, fmt.Errorf("narrow the staged ~/.pi to the selected provider: %w", err)
		}
		out.mounts = append(out.mounts, "-v="+filepath.Join(st.cliStage, ".pi")+":/home/dev/.pi"+p.volSuf())
	}
	// Readiness preflight (the same one `just contribute-hive pi` runs).
	if readiness, err := p.runImageHelper(ctx, "node", nil,
		helperMountsFor(relayHelperMount{host: piDir, container: "/host-pi", readonly: true}),
		"/usr/local/bin/pi-backend.js", p.model); err != nil {
		_, _ = fmt.Fprintln(p.stderr, readiness)
		return nil, fmt.Errorf("pi is not ready: %w\n  export AGENT_MODEL=provider/model", err)
	} else {
		fmt.Fprintf(p.stderr, "HIVE_BACKEND_READINESS=%s\n", strings.TrimSpace(readiness))
	}
	// The container receives ONLY the selected provider's official
	// credential variables (#5039): everything pi names as unselected is
	// dropped from the launch environment.
	if names, err := p.runImageHelper(ctx, "node", nil,
		helperMountsFor(relayHelperMount{host: piDir, container: "/host-pi", readonly: true}),
		"/usr/local/bin/pi-backend.js", "--unselected-env-names", p.model); err == nil {
		for _, name := range strings.Fields(names) {
			p.env.unset(name)
		}
	}
	return out, nil
}

// stageOmp: omp keeps its state in ~/.omp/agent (config.yml and the SQLite
// agent.db whose auth_credentials table holds every provider's record);
// omp-backend.js --stage copies the allowlist into the staging dir narrowed
// to the selected provider (#7678), and --needs-host-network decides the
// H6 host-networking exception (#7922's opt-in).
func (p *relayLaunchPlan) stageOmp(ctx context.Context, st *relayLaunchStaging) (*relayBackendStage, error) {
	out := &relayBackendStage{ompSync: true}
	ompDir := filepath.Join(p.home, ".omp")
	if dirExists(filepath.Join(ompDir, "agent")) {
		mounts := helperMountsFor(
			relayHelperMount{host: ompDir, container: "/host-omp", readonly: true},
			relayHelperMount{host: st.cliStage, container: "/stage"},
		)
		if msg, err := p.runImageHelper(ctx, "node", nil, mounts,
			"/usr/local/bin/omp-backend.js", "--stage", "/host-omp", "/stage/.omp", p.model); err != nil {
			// Do not leave a copy of the credential store behind: the
			// cleanup that would remove it is not registered yet.
			_ = os.RemoveAll(st.cliStage)
			return nil, fmt.Errorf("could not stage %s for the container: %s: %w", ompDir, strings.TrimPrefix(strings.TrimSpace(msg), "ERROR: "), err)
		}
		out.mounts = append(out.mounts, "-v="+filepath.Join(st.cliStage, ".omp")+":/home/dev/.omp"+p.volSuf())
	} else {
		fmt.Fprintf(p.stderr, "⚠  %s does not exist, so no omp sign-in can be staged into the container.\n    omp will open its first-run setup wizard, and that sign-in is discarded\n    with the container. To sign in once and keep it, run omp on the host and\n    complete its setup, then restart the relay.\n", filepath.Join(ompDir, "agent"))
	}
	// Host networking, only when the operator opted in AND a model that does
	// omp's work is served on this host (omp-backend.js decides; a failed
	// query keeps bridge networking).
	if local, err := p.runImageHelper(ctx, "node", nil,
		helperMountsFor(relayHelperMount{host: ompDir, container: "/host-omp", readonly: true}),
		"/usr/local/bin/omp-backend.js", "--needs-host-network", "/host-omp", p.model); err == nil && strings.TrimSpace(local) != "" {
		local = strings.TrimSpace(local)
		switch {
		case runtime.GOOS == "darwin" && p.runtime == "podman":
			fmt.Fprintf(p.stderr, "omp: selected model %s, but podman machine's host network is its Linux VM, not this Mac, so the container keeps bridge networking and omp will fall back to another model (Docker Desktop 4.34+ with host networking enabled can reach it).\n", local)
		case p.env.value("HIVE_OMP_HOST_NETWORK") == "1":
			out.netHost = true
			fmt.Fprintf(p.stderr, "omp: selected model %s; HIVE_OMP_HOST_NETWORK=1, so the container uses host networking (as pi does) so it can reach it.\n", local)
		default:
			fmt.Fprintf(p.stderr, "omp: selected model %s, but the container stays on bridge networking, so omp cannot reach it and will fall back to another model.\n  To opt in, set HIVE_OMP_HOST_NETWORK=1 in contributor.env; what host networking exposes is listed in docs/backend-setup.md (the omp row).\n", local)
		}
	}
	return out, nil
}

// stageCline: `crux cline-turn --stage-config`, run from the image, copies
// only the selected provider's entry of Cline's providers.json into the
// staging dir (the Justfile runs the same command from the host's crux). The
// helper gets the settings directory alone, read-only: Cline's conversations
// and other state never enter a container. The staged copy is mounted
// read-only, because the worker keeps its own state per turn.
func (p *relayLaunchPlan) stageCline(ctx context.Context, st *relayLaunchStaging) (*relayBackendStage, error) {
	dir := p.env.value("HIVE_CLINE_CONFIG_DIR")
	if dir == "" {
		dir = filepath.Join(p.home, ".cline")
	}
	settings := filepath.Join(dir, "data", "settings")
	if !relayFileExists(filepath.Join(settings, "providers.json")) {
		return nil, fmt.Errorf("cline is not signed in: %s does not exist; run cline auth on this machine with an API-key provider, then start the relay again", filepath.Join(settings, "providers.json"))
	}
	mounts := helperMountsFor(
		relayHelperMount{host: settings, container: "/host-cline/data/settings", readonly: true},
		relayHelperMount{host: st.cliStage, container: "/stage"},
	)
	if out, err := p.runImageHelper(ctx, "crux", nil, mounts,
		"cline-turn", "--config", "/host-cline", "--model", p.model, "--stage-config", "/stage/.cline"); err != nil {
		return nil, fmt.Errorf("could not stage the cline sign-in for the container: %s: %w", strings.TrimSpace(out), err)
	}
	return &relayBackendStage{
		mounts: []string{"-v=" + filepath.Join(st.cliStage, ".cline") + ":/home/dev/.cline" + p.roSuf()},
	}, nil
}

// stageAgy: the container gets a fresh ephemeral .gemini; the host's real one
// is never read (#23818). An opted-in, container-only credential store
// (outside the config dir the container mounts read-write) carries a sign-in
// minted INSIDE a container across bounded runs.
func (p *relayLaunchPlan) stageAgy(ctx context.Context, st *relayLaunchStaging) (*relayBackendStage, error) {
	out := &relayBackendStage{}
	gemini := filepath.Join(st.cliStage, ".gemini")
	if err := os.MkdirAll(gemini, 0o700); err != nil {
		return nil, err
	}
	store := os.Getenv("XDG_DATA_HOME")
	if store == "" {
		store = filepath.Join(p.home, ".local", "share")
	}
	store = filepath.Join(store, "hive")
	// The instance name becomes a path component; the same shape
	// hive_instance_name enforces, so ".." cannot put the store back at the
	// shared default (two containers would race one single-use refresh
	// token).
	instance := InstanceName(p.cfg.Name)
	if relayTruthy(p.env.value("HIVE_AGY_PERSIST_AUTH")) && relayValidInstanceName(instance) {
		store = filepath.Join(store, "instances", instance)
		out.agyPersist = true
	} else if p.env.value("HIVE_AGY_PERSIST_AUTH") != "" {
		fmt.Fprintf(p.stderr, "⚠  HIVE_AGY_PERSIST_AUTH needs an instance name of 1-64 characters of letters, digits, '.', '_' or '-'; not persisting the agy sign-in this run (#23818).\n")
	}
	out.agyStore = filepath.Join(store, "agy-auth")
	if out.agyPersist {
		mounts := helperMountsFor(
			relayHelperMount{host: out.agyStore, container: "/store", readonly: true},
			relayHelperMount{host: st.cliStage, container: "/stage"},
		)
		if _, err := p.runImageHelper(ctx, "node", nil, mounts,
			"/usr/local/bin/agy-backend.js", "--stage", "/store", "/stage/.gemini"); err != nil {
			fmt.Fprintf(p.stderr, "⚠  could not stage the container-only agy credential store; agy starts signed out this run (#23818).\n")
			out.agyPersist = false
		}
	}
	out.mounts = append(out.mounts, "-v="+gemini+":/home/dev/.gemini"+p.volSuf())
	return out, nil
}

// relayTruthy matches the hive on/off switch spellings.
func relayTruthy(v string) bool {
	switch strings.ToLower(v) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func relayValidInstanceName(name string) bool {
	if len(name) < 1 || len(name) > 64 || name == "." || name == ".." {
		return false
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

// ──────────────────────────────────────────────────────────────────────────
// The launch itself.

// launch runs the whole launch: pull, admission check, then staging and the
// container (retried once on rootful docker's UID-mapping permission failure
// when podman is available), and returns when the container has exited and
// everything it staged is cleaned up.
func (p *relayLaunchPlan) launch(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// SIGTERM/SIGINT/SIGHUP stop the container first (its entrypoint cleanup
	// exits cleanly, so a sign-in minted inside survives the stop), then the
	// launch's own cleanup runs; the Justfile's stop_container_on_signal.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer signal.Stop(stop)
	signalled := make(chan struct{})
	go func() {
		select {
		case <-stop:
			// The close is the one-way flag the launch loop reads; a second
			// signal only re-cancels an already-cancelled context.
			close(signalled)
			cancel()
		case <-ctx.Done():
		}
	}()

	if err := p.pullImage(ctx); err != nil {
		return err
	}
	if err := p.checkImageHelpers(ctx); err != nil {
		return err
	}
	if err := p.checkAdmission(ctx); err != nil {
		return err
	}
	restarting := false
	for attempt := 0; ; attempt++ {
		if restarting {
			// Auto-update restart (#28142): the image watcher stopped the
			// container to move the relay to a newer image. Clean up has
			// run, as for any stop; pull the image and run the new one.
			// The admission check is skipped for that start, the way the
			// Justfile skips its version check, so an unattended restart is
			// never refused: this model ran on this hub a moment ago.
			fmt.Fprintln(p.stderr, "Auto-update: restarting this relay on the new contributor image (#28142).")
			if err := p.pullImage(ctx); err != nil {
				return err
			}
			if err := p.checkImageHelpers(ctx); err != nil {
				return err
			}
		}
		if attempt == 0 || restarting {
			fmt.Fprintf(p.stderr, "=== Hive Contributor Agent (ClankeR) ===\n")
			fmt.Fprintf(p.stderr, "Backend:  %s\n", p.backend)
			fmt.Fprintf(p.stderr, "Hub:      %s\n", p.hub)
			fmt.Fprintf(p.stderr, "\n")
		}
		err := p.attempt(ctx, signalled, restarting)
		restarting = false
		var fallback *relayLaunchFallback
		if errors.As(err, &fallback) && attempt == 0 {
			// Auto-detected docker failed on a mounted-config permission
			// error (UID mapping); retry once with podman, as the Justfile
			// re-execs itself with HIVE_CONTAINER_RUNTIME=podman.
			p.runtime = "podman"
			p.rootless = false
			fmt.Fprintln(p.stderr, "docker failed with a permission error on the mounted config (UID mapping); retrying with podman.")
			continue
		}
		select {
		case <-signalled:
			// The launcher was stopped by a signal and cleaned up after
			// itself; report the stop, not the container's exit.
			return ErrRelayLaunchSignalled
		default:
		}
		// A nil attempt with the watcher's restart flag set is the auto-update
		// restart: loop to pull and run the new image (#28142).
		if err == nil && p.imageUpdateRestart.Load() {
			p.imageUpdateRestart.Store(false)
			restarting = true
			continue
		}
		return err
	}
}

// relayLaunchFallback asks launch to retry with podman.
type relayLaunchFallback struct{}

func (e *relayLaunchFallback) Error() string {
	return "the contributor container exited during startup under docker (permission denied on the mounted config)"
}

// attempt stages, runs and waits for one contributor container. It returns
// nil when the container has run and exited (whatever its exit code was, like
// the Justfile), and an error when the launch failed before or during startup.
func (p *relayLaunchPlan) attempt(ctx context.Context, signalled <-chan struct{}, restarting bool) error {
	st, err := p.newStaging()
	if err != nil {
		return err
	}
	cleaned := false
	cleanup := func(finalExit string) {
		if cleaned {
			return
		}
		cleaned = true
		p.cleanup(st, finalExit)
	}
	stage, err := p.stageBackend(ctx, st)
	if err != nil {
		cleanup("")
		return err
	}
	st.agyPersist, st.agyStore = stage.agyPersist, stage.agyStore
	// SECURITY: contributor.env and gh-auth.env are the two files this
	// launcher reads on the host at every launch, so they are the two a
	// container must never write: they are replaced, inside the container,
	// with staged copies over the read-write config mount (see the Justfile's
	// H6 note; a read-only bind would not stop a hardlink write, a staging
	// copy leaves the real files no path and no inode in the container).
	if relayStageCopyFile(filepath.Join(p.cfg.Instance.dir, "contributor.env"), filepath.Join(st.envStage, "contributor.env")) {
		_ = os.Chmod(filepath.Join(st.envStage, "contributor.env"), 0o600)
	}
	if relayStageCopyFile(filepath.Join(p.cfg.Instance.dir, "gh-auth.env"), filepath.Join(st.envStage, "gh-auth.env")) {
		_ = os.Chmod(filepath.Join(st.envStage, "gh-auth.env"), 0o600)
	}
	// #24539: a GitHub sign-in stored by `hivectl contribute github-sign-in`
	// replaces the host's ~/.config/gh as the container's gh config, staged
	// and mounted read-only over the original's path inside the config mount.
	configMountSrc := p.cfg.Instance.dir
	ghMountSrc := filepath.Join(p.home, ".config", "gh")
	var ghSigninMounts []string
	if relayFileExists(filepath.Join(p.cfg.Root.dir, "gh", "hosts.yml")) {
		if st.ghStage, err = os.MkdirTemp(st.root, "hive-gh-stage."); err != nil {
			cleanup("")
			return err
		}
		if err := os.Chmod(st.ghStage, 0o700); err != nil {
			cleanup("")
			return err
		}
		if err := copyRelayLaunchFile(filepath.Join(p.cfg.Root.dir, "gh", "hosts.yml"), filepath.Join(st.ghStage, "hosts.yml"), 0o600); err != nil {
			cleanup("")
			return err
		}
		ghMountSrc = st.ghStage
		ghSigninMounts = []string{"-v=" + st.ghStage + ":/home/dev/.config/hive/gh" + p.roSuf()}
	}
	if p.rootless {
		// Rootless Docker: the config dir is staged and chowned to uid 1000
		// through the daemon's user namespace (container root == host user),
		// so modes stay exactly as copied (0600 stays 0600).
		//
		// #27199: the copy is the relay's only view of budget-state.json
		// (RefreshBudgetState writes the instance dir, not the copy), so it
		// must start from the current month's spend rather than whatever a
		// previous status run last recorded; the timer below keeps it fresh.
		if b := budgetFromEnv(p.env); b.MonthlyCapUSD > 0 {
			if _, err := p.cfg.Instance.RefreshBudgetState(b, time.Now()); err != nil {
				fmt.Fprintf(p.stderr, "⚠  could not refresh the budget spend state before staging: %v; the relay starts from the last recorded spend (#27199)\n", err)
			}
		}
		if st.configStage, err = os.MkdirTemp(st.root, "hive-config-stage."); err != nil {
			cleanup("")
			return err
		}
		if err := os.Chmod(st.configStage, 0o700); err != nil {
			cleanup("")
			return err
		}
		_ = relayStageCopy(p.cfg.Instance.dir, st.configStage)
		configMountSrc = st.configStage
		rootlessStages := []string{st.configStage, st.cliStage, st.envStage}
		if st.ghStage != "" {
			rootlessStages = append(rootlessStages, st.ghStage)
		} else if dirExists(filepath.Join(p.home, ".config", "gh")) {
			if st.ghStage, err = os.MkdirTemp(st.root, "hive-gh-stage."); err != nil {
				cleanup("")
				return err
			}
			_ = os.Chmod(st.ghStage, 0o700)
			_ = relayStageCopy(filepath.Join(p.home, ".config", "gh"), st.ghStage)
			ghMountSrc = st.ghStage
			rootlessStages = append(rootlessStages, st.ghStage)
		}
		fmt.Fprintln(p.stderr, "Rootless Docker detected: staging config for the container user (modes unchanged).")
		if err := p.chownStages(ctx, "1000:1000", rootlessStages); err != nil {
			cleanup("")
			return fmt.Errorf("could not prepare config for rootless Docker; use HIVE_CONTAINER_RUNTIME=podman: %w", err)
		}
		st.rootlessStages = rootlessStages
	}

	envArgs, err := p.containerEnvArgs(ctx, stage, st)
	if err != nil {
		cleanup("")
		return err
	}
	if restarting {
		envArgs = append(envArgs, "-e=HIVE_RELAY_IMAGE_UPDATE_RESTART=1")
	}
	containerName := "hive-contributor-" + InstanceName(p.cfg.Name)
	// #25178: with a local model server, docker on Linux needs the host alias
	// mapped to the host gateway (podman defines its own alias); the Justfile
	// adds the same mapping inside its model-server block.
	hostAlias := ""
	if p.env.value(envModelServerURL) != "" && p.runtime != "podman" {
		hostAlias = "host.docker.internal:host-gateway"
	}
	argv := relayRunArgv(relayRunSpec{
		runtime: p.runtime, image: p.image, name: containerName,
		memory: p.containerMemory(), cpus: p.containerCPUs(),
		netHost: stage.netHost, hostAlias: hostAlias,
		volSuf: p.volSuf(), roSuf: p.roSuf(),
		configMountSrc: configMountSrc, envStage: st.envStage,
		cliMounts: stage.mounts, cliEnvArgs: stage.envArgs,
		ghMountSrc: ghMountSrc, ghSigninMounts: ghSigninMounts,
		envArgs: envArgs,
	})
	if err := p.waitForContainerName(ctx, containerName); err != nil {
		cleanup("")
		return err
	}
	if _, err := relayRuntimeOutput(ctx, p.env.environ(), argv...); err != nil {
		cleanup("")
		return fmt.Errorf("start the contributor container: %w", err)
	}
	st.containerStarted = true
	fmt.Fprintf(p.stderr, "Container: %s\n", containerName)
	fmt.Fprintf(p.stderr, "Limits:    %s memory, %s CPUs\n", p.containerMemory(), p.containerCPUs())
	fmt.Fprintf(p.stderr, "Waiting for the relay's first status...\n")

	// The container may have died during the grace period (bad flag, OOM,
	// unreadable mount, failed entrypoint); surface the exit code and the
	// captured logs instead of an opaque runtime error.
	select {
	case <-ctx.Done():
		cleanup("")
		return ctx.Err()
	case <-signalled:
		// Stop the container cleanly even this early (its entrypoint
		// cleanup exits 0), the Justfile's stop_container_on_signal.
		p.stopContainer(containerName)
		cleanup("")
		return ErrRelayLaunchSignalled
	case <-time.After(relayStartupGrace):
	}
	state, err := relayRuntimeOutput(ctx, p.env.environ(), p.runtime, "inspect", "-f", "{{.State.Running}}", containerName)
	if err != nil || strings.TrimSpace(state) != "true" {
		exitCode, _ := relayRuntimeOutput(context.Background(), p.env.environ(), p.runtime, "inspect", "-f", "{{.State.ExitCode}}", containerName)
		logs, _ := relayRuntimeOutput(context.Background(), p.env.environ(), p.runtime, "logs", containerName)
		if p.runtime == "docker" && !p.runtimeExplicit && relayPodmanAvailable() && strings.Contains(logs, "Permission denied") {
			cleanup("")
			return &relayLaunchFallback{}
		}
		fmt.Fprintf(p.stderr, "\nERROR: the contributor container exited during startup.\n  Container: %s\n  Runtime:   %s\n  Exit code: %s\n", containerName, p.runtime, strings.TrimSpace(exitCode))
		p.reportTermination(ctx, containerName, strings.TrimSpace(exitCode))
		fmt.Fprintf(p.stderr, "\n── Container logs ──\n%s\n────────────────────\n", logs)
		fmt.Fprintf(p.stderr, "\nCommon causes:\n  * GH_TOKEN empty/expired — re-run the hub's registration\n  * config mounts unreadable (rootless docker/podman UID mapping)\n  * missing registration token\n\nRe-run with HIVE_KEEP_CONTAINER=true to keep the container for inspection.\n")
		if relayTruthy(os.Getenv("HIVE_KEEP_CONTAINER")) {
			// Keep the container AND its staging for inspection, as the
			// Justfile does (its traps are dropped, so cleanup never runs):
			// the container's bind mounts point into the staging tree, and
			// the credential copies stay with them.
			fmt.Fprintf(p.stderr, "Container kept: %s logs %s\n", p.runtime, containerName)
			return errors.New("the contributor container exited during startup")
		}
		cleanup("")
		return errors.New("the contributor container exited during startup (exit code " + strings.TrimSpace(exitCode) + ")")
	}

	// #7922: while the container runs, copy back an OAuth credential its omp
	// refreshed (single-use refresh tokens: the host's row is revoked the
	// moment the container refreshes it), on a timer, plus once more at exit.
	var timers []context.CancelFunc
	// #28142: with auto-update on, watch the contributor image and restart
	// the relay on a newer one once it holds nothing, as the Justfile's
	// contribute-hive recipe does through bin/relay-image-update.sh.
	if update := p.newRelayImageUpdater(containerName); update != nil {
		// Logged before the watcher starts: it writes to the same stderr.
		fmt.Fprintf(p.stderr, "Auto-update: %s is checked every %ds; on a newer image the relay finishes its task, then restarts on it (#26601)\n",
			p.image, relayAutoUpdateInterval(p.env.value(relayAutoUpdateIntervalEnv)))
		timers = append(timers, p.startRelayImageUpdateWatch(update))
	}
	if stage.ompSync && relayFileExists(filepath.Join(st.cliStage, ".omp", "agent", "agent.db")) {
		if seconds := relayPositiveEnvSeconds(p.env.value("HIVE_OMP_CREDENTIAL_SYNC_SECONDS"), 300); seconds > 0 {
			timers = append(timers, p.startOmpSyncTimer(st))
		}
	}
	// #22412: the container holds the host's Claude access token only, never
	// its refresh token; poll the host's login and re-stage a newer access
	// token into the running container.
	if stage.claudeRestage && relayFileExists(filepath.Join(st.cliStage, ".claude", ".credentials.json")) {
		if p.rootless {
			fmt.Fprintln(p.stderr, "Re-stage: off under rootless Docker; restart the relay to re-stage the host's Claude login (#22412)")
		} else if seconds := relayPositiveEnvSeconds(p.env.value("HIVE_CLAUDE_RESTAGE_SECONDS"), 60); seconds > 0 {
			warn := relayPositiveEnvSeconds(p.env.value("HIVE_CLAUDE_RESTAGE_WARN_SECONDS"), 600)
			timers = append(timers, p.startClaudeRestageTimer(st, time.Duration(seconds)*time.Second, time.Duration(warn)*time.Second))
			fmt.Fprintf(p.stderr, "Re-stage: the host's Claude login is checked every %ds and a newer access token is re-staged into the container (#22412)\n", seconds)
		} else {
			fmt.Fprintln(p.stderr, "Re-stage: off (HIVE_CLAUDE_RESTAGE_SECONDS); restart the relay to re-stage the host's Claude login")
		}
	}
	// #27199: under rootless Docker the relay reads the staged copy of the
	// config dir, and RefreshBudgetState (run from `hivectl relay status`)
	// writes the instance dir, so spend recorded after launch would never
	// reach the cap check. Refresh the staged copy on the launch's own timer;
	// every other runtime mounts the instance dir itself and reads the host's
	// refresh in place.
	if p.rootless {
		if budget := budgetFromEnv(p.env); budget.MonthlyCapUSD > 0 {
			if seconds := relayPositiveEnvSeconds(p.env.value(envBudgetRefreshSeconds), budgetRefreshDefault); seconds > 0 {
				timers = append(timers, p.startBudgetRefreshTimer(st, budget, time.Duration(seconds)*time.Second))
				fmt.Fprintf(p.stderr, "Budget: the staged spend state is refreshed every %ds, so the relay's cap check sees spend recorded after launch (#27199)\n", seconds)
			} else {
				// Not "=0": relayPositiveEnvSeconds is off for zero and for
				// an unparsable value alike, and the message must not claim
				// a zero the variable never held.
				fmt.Fprintln(p.stderr, "Budget: staged spend-state refresh off (HIVE_BUDGET_REFRESH_SECONDS); the cap check sees the spend recorded before launch")
			}
		}
	}
	defer func() {
		for _, cancel := range timers {
			cancel()
		}
	}()

	// `logs -f` returns when the container stops; the relay's own log lines
	// stream to the launch log, so a failed start has something to show.
	_ = relayRuntimeRunCommand(ctx, p.env.environ(), p.stdout, p.stderr, p.runtime, "logs", "-f", containerName)
	finalExit := ""
	select {
	case <-signalled:
		// Stop the container cleanly (its entrypoint cleanup exits 0, so a
		// sign-in minted inside is still saved); the cleanup below runs
		// after it.
		p.stopContainer(containerName)
	default:
	}
	if code, err := relayRuntimeOutput(context.Background(), p.env.environ(), p.runtime, "inspect", "-f", "{{.State.ExitCode}}", containerName); err == nil {
		finalExit = strings.TrimSpace(code)
	}
	// The auto-update watcher stopped the container on purpose (#28142); the
	// launch loop restarts it on the new image, so its exit code is not a
	// failure to report — the Justfile's marker branch behaves the same.
	if !p.imageUpdateRestart.Load() && finalExit != "" && finalExit != "0" && finalExit != "unknown" {
		fmt.Fprintf(p.stderr, "\nContainer %s exited with code %s.\n", containerName, finalExit)
		p.reportTermination(ctx, containerName, finalExit)
	}
	cleanup(finalExit)
	return nil
}

// containerStatus is the state of the container holding name, or "" when none
// does (or the runtime cannot say, which `run` then reports).
func (p *relayLaunchPlan) containerStatus(ctx context.Context, name string) string {
	out, err := relayRuntimeOutput(ctx, p.env.environ(), p.runtime, "container", "inspect", "-f", "{{.State.Status}}", name)
	if err != nil {
		return ""
	}
	switch status := strings.TrimSpace(out); status {
	case "created", "configured", "initialized", "running", "paused", "restarting", "stopping", "stopped", "exited", "removing", "dead":
		return status
	}
	return ""
}

// waitForContainerName waits for this relay's previous container to be gone,
// since its name is not free while the runtime is still removing it (#28179).
// One that is not running and outlived the wait was left behind (a killed
// launcher, a reboot): `rm` without -f clears it, and the runtime refuses that
// for a running container. Keep in step with the Justfile's
// wait_for_container_name.
func (p *relayLaunchPlan) waitForContainerName(ctx context.Context, name string) error {
	status := p.containerStatus(ctx, name)
	if status == "" {
		return nil
	}
	fmt.Fprintf(p.stderr, "Waiting up to %s for the previous container %s (%s) to be removed...\n", relayContainerNameWait, name, status)
	deadline := time.Now().Add(relayContainerNameWait)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(relayContainerNamePoll):
		}
		if status = p.containerStatus(ctx, name); status == "" {
			return nil
		}
	}
	switch status {
	case "created", "configured", "initialized", "stopped", "exited", "dead":
		if !relayTruthy(os.Getenv("HIVE_KEEP_CONTAINER")) {
			if _, err := relayRuntimeOutput(ctx, p.env.environ(), p.runtime, "rm", name); err == nil {
				fmt.Fprintf(p.stderr, "Removed the stopped container %s left by an earlier run.\n", name)
				return nil
			}
		}
	}
	return fmt.Errorf("the container name %s is still taken by a container in state %q after %s, so a new one cannot start; if it is this relay, stop it first, and if it is a leftover remove it with: %s rm %s", name, status, relayContainerNameWait, p.runtime, name)
}

// stopContainer stops the contributor container cleanly. A fresh context and
// a bound: the launch's own context is already cancelled when a signal stops
// it, and a container that will not stop is removed by the cleanup anyway.
func (p *relayLaunchPlan) stopContainer(containerName string) {
	stopCtx, stopCancel := context.WithTimeout(context.Background(), relayStopGrace)
	defer stopCancel()
	_, _ = relayRuntimeOutput(stopCtx, p.env.environ(), p.runtime, "stop", containerName)
}

// relayPositiveEnvSeconds parses an env switch in seconds; invalid or zero
// means off, and fallback is used when the variable is unset or unparsable.
func relayPositiveEnvSeconds(value string, fallback int) int {
	if value == "" {
		return fallback
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func relayPodmanAvailable() bool {
	_, err := exec.LookPath("podman")
	return err == nil
}

// reportTermination names the cause of a nonzero container exit: an
// in-container OOM kill, or (container mode) SIGKILL.
func (p *relayLaunchPlan) reportTermination(ctx context.Context, containerName, exitCode string) {
	oom, err := relayRuntimeOutput(context.Background(), p.env.environ(), p.runtime, "inspect", "-f", "{{.State.OOMKilled}}", containerName)
	if err != nil {
		return
	}
	switch {
	case strings.TrimSpace(oom) == "true":
		memory := p.containerMemory()
		if memory == "none" || memory == "0" {
			fmt.Fprintf(p.stderr, "  Cause:     the container was OOM-killed after exceeding available memory.\n  Memory:    unlimited by Hive (set HIVE_CONTAINER_MEMORY, for example 4g)\n")
		} else {
			fmt.Fprintf(p.stderr, "  Cause:     the container was OOM-killed after exceeding available memory.\n  Memory:    %s (raise with HIVE_CONTAINER_MEMORY, for example 6g)\n", memory)
		}
	case exitCode == "137":
		fmt.Fprintf(p.stderr, "  Cause:     SIGKILL (exit 137); the runtime did not mark an in-container OOM.\n             Check the host's OOM logs for system-wide memory pressure.\n")
	}
}

func (p *relayLaunchPlan) containerMemory() string {
	if v := p.env.value("HIVE_CONTAINER_MEMORY"); v != "" {
		return v
	}
	return relayContributorMemoryDefault
}

func (p *relayLaunchPlan) containerCPUs() string {
	if v := p.env.value("HIVE_CONTAINER_CPUS"); v != "" {
		return v
	}
	return relayContributorCPUsDefault
}

// startOmpSyncTimer syncs the container's refreshed omp credential back to
// the host every HIVE_OMP_CREDENTIAL_SYNC_SECONDS (default 300). Its context
// is cancelled before the staging dir goes; the final pass runs in cleanup.
func (p *relayLaunchPlan) startOmpSyncTimer(st *relayLaunchStaging) context.CancelFunc {
	seconds := relayPositiveEnvSeconds(p.env.value("HIVE_OMP_CREDENTIAL_SYNC_SECONDS"), 300)
	timerCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Duration(seconds) * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-timerCtx.Done():
				return
			case <-ticker.C:
				p.ompSyncBack(timerCtx, st, true)
			}
		}
	}()
	return relayStopTimer(cancel, done)
}

// ompSyncBack is one omp credential sync-back pass (omp-backend.js
// --sync-back, from the image): the selected provider's row, only when
// strictly newer, written over the host's (#7922). The helper mounts the
// host's ~/.omp read-write: that is the one host store an image helper
// writes, and docs/contributor-relay.md states it. While the container is
// live the pass must not relabel the staging tree the container has mounted
// (runImageHelperLiveTree); the pass at cleanup runs after the container is
// gone and keeps the ordinary private labels.
func (p *relayLaunchPlan) ompSyncBack(ctx context.Context, st *relayLaunchStaging, live bool) {
	ompDir := filepath.Join(p.home, ".omp")
	mounts := helperMountsFor(
		relayHelperMount{host: ompDir, container: "/host-omp"},
		relayHelperMount{host: st.cliStage, container: "/stage"},
	)
	run := p.runImageHelper
	if live {
		run = p.runImageHelperLiveTree
	}
	if _, err := run(ctx, "node", nil, mounts,
		"/usr/local/bin/omp-backend.js", "--sync-back", "/host-omp", "/stage/.omp", p.model); err != nil && ctx.Err() == nil {
		fmt.Fprintf(p.stderr, "⚠  could not write the container's refreshed omp sign-in back to %s; if omp on the host now fails to refresh, run omp and /login again (#7922).\n", ompDir)
	}
}

// relayStopTimer cancels a staging timer and waits for its goroutine: a pass
// already in flight finishes before the caller removes the staging tree it
// reads.
func relayStopTimer(cancel context.CancelFunc, done <-chan struct{}) context.CancelFunc {
	return func() {
		cancel()
		<-done
	}
}

// startClaudeRestageTimer re-stages a newer host Claude access token into the
// running container (#22412), in Go on the host: no helper container, so
// the host's refresh token stays out of every image, and under podman with
// SELinux nothing relabels the staging tree away from the running container
// (a helper mounting it with :Z would). Its audit lines (never token
// material) go to the launch log.
func (p *relayLaunchPlan) startClaudeRestageTimer(st *relayLaunchStaging, interval, warn time.Duration) context.CancelFunc {
	timerCtx, cancel := context.WithCancel(context.Background())
	restager := &claudeRestager{
		host:   filepath.Join(p.home, ".claude", ".credentials.json"),
		staged: filepath.Join(st.cliStage, ".claude", ".credentials.json"),
		warn:   warn,
		out:    p.stderr,
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-timerCtx.Done():
				return
			case now := <-ticker.C:
				restager.once(now)
			}
		}
	}()
	return relayStopTimer(cancel, done)
}

// cleanup is the launch's EXIT trap (the Justfile's cleanup_container):
// remove the container, stop the watchers, run the credential sync-backs,
// hand the staged trees back to the host user under rootless Docker, and
// delete every staging dir (H6: whatever the container wrote dies with it).
func (p *relayLaunchPlan) cleanup(st *relayLaunchStaging, finalExit string) {
	bgCtx := context.Background()
	if st.containerStarted {
		_, _ = relayRuntimeOutput(bgCtx, p.env.environ(), p.runtime, "rm", "-f", "hive-contributor-"+InstanceName(p.cfg.Name))
	}
	// #25178: the gateway forwarder lives exactly as long as the relay's
	// container; stop it before the launch ends. (A launcher killed without
	// cleanup leaves it behind, and the next launch of this instance removes
	// it by name before starting its own.)
	if st.forwarderContainer != "" {
		_, _ = relayRuntimeOutput(bgCtx, p.env.environ(), p.runtime, "rm", "-f", st.forwarderContainer)
	}
	// #7922: write the container's newer omp credential row back before the
	// copy is destroyed — the host's row holds a revoked refresh token
	// otherwise. Narrow by construction (only the selected provider's
	// existing row, only when strictly newer; that is the helper's rule).
	if p.backend == "omp" && relayFileExists(filepath.Join(st.cliStage, ".omp", "agent", "agent.db")) {
		p.ompSyncBack(bgCtx, st, false)
	}
	// #23818: save the agy sign-in an interactive login minted in the
	// container before the throwaway copy is destroyed — only after a clean
	// exit, never on a timer while the container is live.
	if p.backend == "agy" && st.agyPersist && finalExit == "0" && dirExists(filepath.Join(st.cliStage, ".gemini")) {
		if p.rootless {
			// Rootless Docker leaves the container-written file owned by an
			// unmapped sub-uid the host user cannot read; hand the staged
			// tree back first (the later chown-back is then a no-op).
			_ = p.chownStages(bgCtx, "0:0", []string{filepath.Join(st.cliStage, ".gemini")})
		}
		mounts := helperMountsFor(
			relayHelperMount{host: st.agyStore, container: "/store"},
			relayHelperMount{host: st.cliStage, container: "/stage", readonly: true},
		)
		if _, err := p.runImageHelper(bgCtx, "node", nil, mounts,
			"/usr/local/bin/agy-backend.js", "--sync-back", "/store", "/stage/.gemini"); err != nil {
			fmt.Fprintf(p.stderr, "⚠  could not save the container's agy sign-in to %s; a later bounded run may need a new Google sign-in (#23818).\n", st.agyStore)
		}
	}
	// Rootless Docker: hand the staged trees back to the host user before
	// removing them, otherwise the sub-uid-owned files cannot be deleted.
	if p.rootless && len(st.rootlessStages) > 0 {
		_ = p.chownStages(bgCtx, "0:0", st.rootlessStages)
	}
	// #27199: the relay appends its activity rows to the staged copy (the
	// container's config dir), so hand them back before the stage goes —
	// otherwise the next launch's pre-staging RefreshBudgetState reads an
	// instance dir without them and a restarted relay can spend the cap
	// again.
	if st.configStage != "" {
		p.syncStagedActivityBack(st)
	}
	for _, dir := range st.dirs() {
		_ = os.RemoveAll(dir)
	}
}

// chownStages chowns bind-mount sources from inside the daemon's user
// namespace (container root == host user under rootless Docker), the same
// one-shot image run the Justfile's rootless_stage_owner makes: uid 1000 in
// the container owns them while modes stay exactly as copied; 0:0 maps
// ownership back to the host user.
func (p *relayLaunchPlan) chownStages(ctx context.Context, owner string, dirs []string) error {
	var mounts []relayHelperMount
	paths := make([]string, 0, len(dirs))
	for i, d := range dirs {
		mounts = append(mounts, relayHelperMount{host: d, container: "/stage/" + strconv.Itoa(i)})
		paths = append(paths, "/stage/"+strconv.Itoa(i))
	}
	args := append([]string{"-R", owner}, paths...)
	_, err := p.runImageHelperCaps(ctx, "chown", nil, mounts, relayHelperCapsChown, args...)
	return err
}

// relayLocaltimePath is the host's time zone link; tests replace it.
var relayLocaltimePath = "/etc/localtime"

// relayHostTimeZone resolves the zone name the container gets as TZ, as the
// Justfile's HOST_TZ does (#25504): a TZ the person set wins, else the zone
// /etc/localtime links to. A name that is not a plain zone name, or a host
// whose zone cannot be found, gives "" and the container keeps its default.
func relayHostTimeZone(set string) string {
	tz := set
	if tz == "" {
		// Like the Justfile's `-L` test plus `readlink -f`: follow the link
		// chain by hand so a link whose final component is missing still
		// yields its zone name.
		if fi, err := os.Lstat(relayLocaltimePath); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			target := relayLocaltimePath
			for i := 0; i < 40; i++ {
				next, err := os.Readlink(target)
				if err != nil {
					break
				}
				if !filepath.IsAbs(next) {
					next = filepath.Join(filepath.Dir(target), next)
				}
				target = next
			}
			if _, after, ok := strings.Cut(target, "/zoneinfo/"); ok {
				tz = after
			}
		}
	}
	tz = strings.TrimPrefix(tz, ":")
	if tz == "" || strings.HasPrefix(tz, "/") || strings.Contains(tz, "..") {
		return ""
	}
	for _, r := range tz {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_+/-", r)) {
			return ""
		}
	}
	return tz
}

// containerEnvArgs builds the -e arguments for the contributor container,
// mirroring the Justfile's list and order: hub and backend, the instance
// state args (the relay's status, PID record, audit and token cache live in
// the mounted config dir), the provider credentials by NAME only (values
// never appear in the runtime argv), this run's model and effort selection,
// the quota reserve, the local model server and the quota pool. st records
// the #25178 gateway forwarder this call may start, so the launch's cleanup
// removes it with the container.
func (p *relayLaunchPlan) containerEnvArgs(ctx context.Context, stage *relayBackendStage, st *relayLaunchStaging) ([]string, error) {
	env := p.env
	args := []string{
		"-e=HIVE_HUB=" + p.hub,
		"-e=AGENT_BACKEND=" + p.backend,
	}
	// GH_TOKEN always travels, empty when the environment has none (the
	// relay reports the missing GitHub login itself).
	if env.value("GH_TOKEN") != "" {
		args = append(args, "-e=GH_TOKEN")
	} else {
		args = append(args, "-e=GH_TOKEN=")
	}
	containerName := "hive-contributor-" + InstanceName(p.cfg.Name)
	args = append(args,
		"-e=HIVE_USE_CONTRIBUTOR_GH=true",
		"-e=HIVE_CONTAINER_NAME="+containerName,
		"-e=HIVE_CONTAINER_RUNTIME="+p.runtime,
		"-e=HIVE_CONTRIBUTOR_ENV=/home/dev/.config/hive/contributor.env",
		"-e=HIVE_CONTRIBUTOR_CONFIG_DIR=/home/dev/.config/hive",
		"-e=HIVE_RELAY_PID_FILE=/home/dev/.config/hive/contributor-relay.pid",
		"-e=HIVE_HUBS_SEEN_FILE=/home/dev/.config/hive/hubs-seen.json",
		"-e=HIVE_RELAY_STATUS_FILE=/home/dev/.config/hive/relay-status.json",
		"-e=HIVE_RELAY_ACTIVITY_FILE=/home/dev/.config/hive/relay-activity.jsonl",
		"-e=HIVE_RELAY_AUDIT_DIR=/home/dev/.config/hive/relay-audit",
		"-e=HIVE_MCP_CONFIG_FILE=/home/dev/.config/hive/mcp.json",
		"-e=HIVE_TASK_FILE=/home/dev/.config/hive/contributor-task.json",
		"-e=HIVE_GH_TOKEN_CACHE=/home/dev/.config/hive/contributor-gh-token.cache",
	)
	// Provider credentials, by name only: docker and podman resolve a
	// name-only --env from this process's environment, so the secret value
	// never appears in the runtime command's argv. Pi gets its own, narrower
	// list from pi-backend.js --env-names.
	var providerNames []string
	if p.backend == "pi" {
		if names, err := p.runImageHelper(ctx, "node", nil,
			helperMountsFor(relayHelperMount{host: filepath.Join(p.home, ".pi"), container: "/host-pi", readonly: true}),
			"/usr/local/bin/pi-backend.js", "--env-names", p.model); err == nil {
			providerNames = strings.Fields(names)
		}
	} else if p.backend != "cline" {
		providerNames = relayProviderEnvNames
		if p.backend == "litellm" {
			// For a server that takes a bearer token only (vLLM --api-key). Not
			// for claude: there it would replace the contributor's own sign-in.
			providerNames = append([]string{"ANTHROPIC_AUTH_TOKEN"}, relayProviderEnvNames...)
		}
		if p.backend == "copilot" {
			// The sign-in a review sandbox keeps (GH_TOKEN and GITHUB_TOKEN are
			// removed from it). Only the copilot backend gets it (#28687).
			providerNames = append([]string{"COPILOT_GITHUB_TOKEN"}, providerNames...)
		}
	}
	for _, name := range providerNames {
		if env.value(name) != "" {
			args = append(args, "-e="+name)
		}
	}
	if v := env.value("AGENT_MODEL"); v != "" {
		args = append(args, "-e=AGENT_MODEL="+v)
	}
	if v := env.value("AGENT_REASONING_EFFORT"); v != "" {
		args = append(args, "-e=AGENT_REASONING_EFFORT="+v)
	}
	if tz := relayHostTimeZone(env.value("TZ")); tz != "" {
		args = append(args, "-e=TZ="+tz)
	}
	for _, name := range relayLaunchEnvNames {
		if v := env.value(name); v != "" {
			args = append(args, "-e="+name+"="+v)
		}
	}
	for _, name := range relayQuotaEnvNames {
		if v := env.value(name); v != "" {
			args = append(args, "-e="+name+"="+v)
		}
	}
	// Local model server (#25051 H19): reach a model server on this machine
	// through the runtime's host alias, never host networking. The saved URL
	// is re-checked (a public host is refused) and a loopback host is
	// rewritten to the alias, by the same lib the Justfile runs.
	if url := env.value(envModelServerURL); url != "" {
		switch p.backend {
		case "claude", "codex", "opencode":
		default:
			return nil, fmt.Errorf("%s has no base-URL route for a local model server; use claude, codex or opencode, or remove it with: hivectl hives relay edit <name> --model-server \"\"", p.backend)
		}
		alias := "host.docker.internal"
		if p.runtime == "podman" {
			alias = "host.containers.internal"
		}
		// #25178: on a Linux host the alias lands on the container network's
		// gateway address, which a model server bound only to loopback does
		// not answer. The Justfile asks the forwarder helper --plan and runs
		// --serve on the host; this launcher makes the same decision in Go
		// (relayModelForwarderPlan) and runs --serve as a detached
		// --network host container from the image, stopped with the relay's
		// own by cleanup. Where the runtime translates the alias itself
		// (Docker Desktop, rootless runtimes, podman machine) or the server
		// already listens on the gateway, the plan says no and the alias
		// endpoint stands.
		//
		// The forwarder authenticates every connection with the relay's model
		// server key and the launch fails closed without one (#25634 review):
		// the gateway is reachable beyond this relay's container.
		helperArgs := []string{url, alias}
		modelKey := ""
		if keyEnv := env.value(envModelServerKey); keyEnv != "" {
			modelKey = env.value(keyEnv)
		}
		forwarder, err := p.startModelForwarder(ctx, url, modelKey, st)
		if err != nil {
			return nil, err
		}
		if forwarder != nil {
			helperArgs = append(helperArgs, strconv.Itoa(forwarder.port))
		}
		endpoint, err := p.runImageHelperNet(ctx, "node", nil, nil, append([]string{"/usr/local/bin/lib/local-model-endpoint.js"}, helperArgs...)...)
		if err != nil {
			return nil, fmt.Errorf("the relay's local model server URL %s is not usable: %s", url, strings.TrimSpace(endpoint))
		}
		args = append(args, "-e=HIVE_LOCAL_MODEL_ENDPOINT="+strings.TrimSpace(endpoint))
		if modelKey != "" {
			env.set("HIVE_LOCAL_MODEL_KEY", modelKey)
			args = append(args, "-e=HIVE_LOCAL_MODEL_KEY")
		}
		if forwarder != nil {
			fmt.Fprintf(p.stderr, "Local model server: %s (from the container, via the gateway forwarder %s:%d -> %s:%d)\n",
				strings.TrimSpace(endpoint), forwarder.bind, forwarder.port, forwarder.targetHost, forwarder.targetPort)
		} else {
			fmt.Fprintf(p.stderr, "Local model server: %s (from the container)\n", strings.TrimSpace(endpoint))
		}
	}
	// Quota-guard command path (#6953): the pool dir is mounted, and shared
	// (podman gets the shared z label, not the private Z, so a second
	// container's relabel cannot lock the first one out).
	if dir := env.value("HIVE_CONTRIBUTOR_QUOTA_POOL_DIR"); dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("create the quota pool directory: %w", err)
		}
		abs, err := filepath.Abs(dir)
		if err != nil {
			return nil, err
		}
		suffix := ""
		if p.runtime == "podman" {
			suffix = ":z"
		}
		args = append(args, "-v="+abs+":/home/dev/.hive-quota-pool"+suffix, "-e=HIVE_CONTRIBUTOR_QUOTA_POOL_DIR=/home/dev/.hive-quota-pool")
		if env.value("HIVE_CONTRIBUTOR_QUOTA_POOL_ACCOUNT") != "" {
			args = append(args, "-e=HIVE_CONTRIBUTOR_QUOTA_POOL_ACCOUNT")
		}
	}
	// HIVE_SESSION travels even when empty (it is the relay's opt-out of
	// session labeling), so presence, not value, decides.
	if env.has("HIVE_SESSION") {
		args = append(args, "-e=HIVE_SESSION="+env.value("HIVE_SESSION"))
	}
	return append(args, stage.envArgs...), nil
}

// relayRunSpec is everything relayRunArgv needs; a pure builder so tests can
// pin the contributor container's argv.
type relayRunSpec struct {
	runtime, image, name string
	memory, cpus         string
	netHost              bool
	// hostAlias, when set, adds a --add-host mapping for the local model
	// server's alias (#25178): docker on Linux has no host.docker.internal
	// of its own (Docker Desktop translates it), so it is mapped to the host
	// gateway the way the Justfile does. Empty for podman, which defines
	// host.containers.internal itself.
	hostAlias                string
	volSuf, roSuf            string
	configMountSrc, envStage string
	cliMounts, cliEnvArgs    []string
	ghMountSrc               string
	ghSigninMounts           []string
	envArgs                  []string
}

// relayRunArgv builds the contributor container invocation, mirroring the
// Justfile's flag order: runtime flags, resources, networking, the config and
// env mounts (the staged env files are mounted OVER their paths inside the
// read-write config mount, so the container has no path or inode to the real
// ones), the CLI mounts, the gh config, then the environment.
func relayRunArgv(spec relayRunSpec) []string {
	argv := []string{spec.runtime, "run", "-d", "--name=" + spec.name}
	if spec.runtime == "podman" {
		// keep-id pinned to the image's dev user (uid/gid 1000): bare
		// keep-id maps the host UID straight through, so any host UID other
		// than 1000 leaves the 0600 bind-mounted config unreadable (#6771).
		argv = append(argv, "--userns=keep-id:uid=1000,gid=1000")
	}
	if spec.memory != "none" && spec.memory != "0" {
		// --memory-swap equal to --memory: the combined RAM+swap ceiling,
		// so a contributor cannot spill another limit's worth into swap.
		argv = append(argv, "--memory="+spec.memory, "--memory-swap="+spec.memory)
	}
	if spec.cpus != "none" && spec.cpus != "0" {
		argv = append(argv, "--cpus="+spec.cpus)
	}
	if spec.netHost {
		argv = append(argv, "--network", "host")
	}
	if spec.hostAlias != "" {
		argv = append(argv, "--add-host="+spec.hostAlias)
	}
	argv = append(argv,
		"-v="+spec.configMountSrc+":/home/dev/.config/hive"+spec.volSuf,
		"-v="+filepath.Join(spec.envStage, "contributor.env")+":/home/dev/.config/hive/contributor.env"+spec.volSuf,
		"-v="+filepath.Join(spec.envStage, "gh-auth.env")+":/home/dev/.config/hive/gh-auth.env"+spec.volSuf,
	)
	argv = append(argv, spec.cliMounts...)
	argv = append(argv, spec.cliEnvArgs...)
	argv = append(argv, "-v="+spec.ghMountSrc+":/home/dev/.config/gh"+spec.roSuf)
	argv = append(argv, spec.ghSigninMounts...)
	return append(append(argv, spec.envArgs...), spec.image)
}

// ──────────────────────────────────────────────────────────────────────────
// Image pull, bookkeeping and the admission check.

// pullImage pulls the contributor image (unless HIVE_SKIP_PULL=true) and runs
// the bounded image bookkeeping (#21924): a pull that moves the tag leaves
// the superseded image untagged in the store — 5-7 GB per launch, which
// filled one host with ~200 GB of dangling images. The bookkeeping is
// best-effort by contract: it never blocks or fails a launch.
func (p *relayLaunchPlan) pullImage(ctx context.Context) error {
	oldID := p.imageID(ctx)
	if os.Getenv("HIVE_SKIP_PULL") != "true" {
		fmt.Fprintf(p.stderr, "Pulling %s (%s)...\n\n", p.image, p.runtime)
		pullEnded := p.reportImagePull(ctx)
		if _, err := relayRuntimeOutput(ctx, p.env.environ(), p.runtime, "pull", p.image); err != nil {
			fmt.Fprintln(p.stderr, "Pull failed — using local image")
		}
		pullEnded()
	}
	p.maintainImage(ctx, oldID)
	return nil
}

// imageID is the image the reference currently resolves to; empty when the
// runtime cannot report it.
func (p *relayLaunchPlan) imageID(ctx context.Context) string {
	out, err := relayRuntimeOutput(ctx, p.env.environ(), p.runtime, "image", "inspect", "--format", "{{.Id}}", p.image)
	if err != nil {
		return ""
	}
	id, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	if !relayValidImageID(id) {
		return ""
	}
	return id
}

func relayValidImageID(id string) bool {
	if id == "" {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == ':' || r == '-') {
			return false
		}
	}
	return true
}

// maintainImage is hive_contributor_image_maintain in Go: record the image in
// use in a per-user ownership ledger, remove the superseded ID after a pull
// that changed it, and sweep older ledger entries that are still dangling and
// unused. Only IDs the ledger observed as the contributor tag are ever
// selected; removal is a plain rmi (never -f), so a runtime refuses to remove
// an image a container still uses or another tag references. Nothing here
// takes --all, a wildcard or prune, and every failure leaves the store as it
// was.
func (p *relayLaunchPlan) maintainImage(ctx context.Context, oldID string) {
	newID := p.imageID(ctx)
	relayImageLedgerRecord(newID)
	if oldID != "" && newID != "" && oldID != newID {
		p.removeImage(ctx, oldID)
	}
	for _, id := range relayImageLedgerIDs() {
		if id == newID {
			continue
		}
		p.removeImage(ctx, id)
	}
}

// removeImage removes exactly one Hive-owned image ID when it is provably
// stale: not used by any container (running or stopped) and dangling (no
// repository tag). Unknown means leave it alone.
func (p *relayLaunchPlan) removeImage(ctx context.Context, id string) {
	if !relayValidImageID(id) {
		return
	}
	if out, err := relayRuntimeOutput(ctx, p.env.environ(), p.runtime, "ps", "--all", "--filter", "ancestor="+id, "--format", "{{.ID}}"); err != nil {
		return // could not tell: leave it alone
	} else if strings.TrimSpace(out) != "" {
		return // in use
	}
	tags, err := relayRuntimeOutput(ctx, p.env.environ(), p.runtime, "image", "inspect", "--format", "{{.RepoTags}}", id)
	if err != nil {
		return
	}
	switch strings.TrimSpace(tags) {
	case "", "[]", "[<none>:<none>]", "<none>", "<none>:<none>":
	default:
		return // still tagged
	}
	if _, err := relayRuntimeOutput(ctx, p.env.environ(), p.runtime, "rmi", id); err == nil {
		relayImageLedgerForget(id)
	}
}

// relayImageLedgerPath is the per-user ownership ledger the Justfile's
// hive-contributor-image.sh helper maintains (same file, same format: one
// image ID per line).
func relayImageLedgerPath() (string, bool) {
	if dir := os.Getenv("HIVE_CONTRIBUTOR_IMAGE_STATE"); dir != "" {
		return dir, true
	}
	if dir := os.Getenv("XDG_STATE_HOME"); dir != "" {
		return filepath.Join(dir, "hive", "contributor-images"), true
	}
	home, err := relayLaunchHome()
	if err != nil {
		return "", false
	}
	return filepath.Join(home, ".local", "state", "hive", "contributor-images"), true
}

// relayImageLedgerMax bounds the ledger: it is an ownership record, not an
// audit log.
const relayImageLedgerMax = 64

func relayImageLedgerRecord(id string) {
	if !relayValidImageID(id) {
		return
	}
	path, ok := relayImageLedgerPath()
	if !ok {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	data, _ := os.ReadFile(path) // #nosec G304 -- hive's own ledger
	if id == lastLine(string(data)) {
		return // avoid unbounded duplicates of one image
	}
	_ = os.WriteFile(path, append(data, []byte(id+"\n")...), 0o600) // #nosec G703 -- path is the operator-set state dir (HIVE_CONTRIBUTOR_IMAGE_STATE, XDG_STATE_HOME or HOME), hive's own ledger
}

func relayImageLedgerForget(id string) {
	path, ok := relayImageLedgerPath()
	if !ok {
		return
	}
	data, err := os.ReadFile(path) // #nosec G304 -- hive's own ledger
	if err != nil {
		return
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		if line != id {
			out = append(out, line)
		}
	}
	if len(out) > 0 {
		_ = os.WriteFile(path, []byte(strings.Join(out, "\n")+"\n"), 0o600) // #nosec G703 -- path is the operator-set state dir (HIVE_CONTRIBUTOR_IMAGE_STATE, XDG_STATE_HOME or HOME), hive's own ledger
	} else {
		_ = os.WriteFile(path, nil, 0o600)
	}
}

// relayImageLedgerIDs lists the unique ledger entries, newest first, bounded
// to relayImageLedgerMax.
func relayImageLedgerIDs() []string {
	path, ok := relayImageLedgerPath()
	if !ok {
		return nil
	}
	data, err := os.ReadFile(path) // #nosec G304 -- hive's own ledger
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		id := strings.TrimSpace(lines[i])
		if id == "" || seen[id] || !relayValidImageID(id) {
			continue
		}
		seen[id] = true
		out = append(out, id)
		if len(out) >= relayImageLedgerMax {
			break
		}
	}
	return out
}

func lastLine(s string) string {
	if s == "" {
		return ""
	}
	lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	return lines[len(lines)-1]
}

// relayAdmissionEnvNames is what --check-admission reads: the selection it
// asks the hub about and the registration token it presents to the hub (the
// one credential the preflight handles, and the hub is its addressee).
var relayAdmissionEnvNames = []string{"HIVE_REGISTRATION_TOKEN", "AGENT_BACKEND", "AGENT_MODEL", "AGENT_REASONING_EFFORT", "CONTRIBUTOR_ID"}

// checkAdmission runs the relay's own read-only admission preflight
// (bin/contributor-relay.js --check-admission) from the image: the hub's
// model rules are checked before the container starts, the way a
// checkout's node does it. The helper has the network, so it mounts no host
// file: the Justfile's node reads the selection from the sourced
// environment, and this passes the same variables (relayAdmissionEnvNames)
// and nothing else from the instance (no provider key, no gh credential).
// The registration token travels by name only (-e=NAME, the value read from
// the runtime's own environment, which relayRuntimeOutput sets from p.env),
// the way containerEnvArgs passes GH_TOKEN: a -e=NAME=value would put the
// token on the runtime's command line, readable in the host's process list.
func (p *relayLaunchPlan) checkAdmission(ctx context.Context) error {
	envArgs := []string{"HIVE_HUB=" + p.hub}
	for _, name := range relayAdmissionEnvNames {
		v := p.env.value(name)
		switch {
		case v == "":
		case name == "HIVE_REGISTRATION_TOKEN":
			envArgs = append(envArgs, name)
		default:
			envArgs = append(envArgs, name+"="+v)
		}
	}
	out, err := p.runImageHelperNet(ctx, "node", envArgs, nil, "/usr/local/bin/contributor-relay.js", "--check-admission")
	if err != nil {
		_, _ = fmt.Fprintln(p.stderr, out)
		return fmt.Errorf("the hub refused this contributor's model selection (admission check): %w", err)
	}
	if notes := strings.TrimSpace(out); notes != "" {
		_, _ = fmt.Fprintln(p.stderr, notes)
	}
	return nil
}

// relayImageHelpers names the staging helpers each backend runs from the
// image; the image ships them only since #24866.
var relayImageHelpers = map[string][]string{
	"omp":   {"/usr/local/bin/omp-backend.js"},
	"agy":   {"/usr/local/bin/agy-backend.js"},
	"pi":    {"/usr/local/bin/pi-backend.js"},
	"cline": {"/usr/local/bin/crux"},
}

// checkImageHelpers fails the launch, before anything is staged, when the
// pulled image predates the staging helper the selected backend needs. An
// older image would otherwise fail inside the helper, and the launcher
// would report that as a missing or unusable sign-in, sending the operator
// to fix a login when the cause is a stale image (#24866).
func (p *relayLaunchPlan) checkImageHelpers(ctx context.Context) error {
	for _, helper := range relayImageHelpers[p.backend] {
		if _, err := p.runImageHelper(ctx, "test", nil, nil, "-f", helper); err != nil {
			return fmt.Errorf("the contributor image %s does not ship %s, which this hivectl needs to stage the %s backend; the image predates hivectl's checkout-free launcher (#24866). Pull a newer image (unset HIVE_SKIP_PULL) or point %s at one that ships it", p.image, filepath.Base(helper), p.backend, ContributorImageEnv)
		}
	}
	return nil
}

// ContributorImageRef is the contributor image the built-in launcher runs:
// $HIVE_CONTRIBUTOR_IMAGE, else the v6 channel's :candidate tag (the same
// resolution the Justfile's {{hive_image}} performs).
func ContributorImageRef() string {
	if image := os.Getenv(ContributorImageEnv); image != "" {
		return image
	}
	return defaultContributorImage
}
