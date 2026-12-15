package dashboard

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// contribute_agy_auth_test.go pins hivecommons/hive#23818.
//
// Container mode gives agy a fresh, ephemeral home. The contributor's real agy
// home is never read or written (H6 / CWE-668), so without persistence every
// bounded container run needed a new interactive Google OAuth login. The fix
// is an opt-in, container-only store: a credential minted INSIDE a container is
// saved by bin/agy-backend.js and staged back on the next launch.
//
// These tests have two halves. The source tests prove the agy case never
// references the host agy home and that the launcher stages and syncs through
// the helper at the right points. The behavioural tests execute the helper
// against dummy credentials and prove the sync-back allowlist, symlink
// rejection, size bound, atomic 0600 install, host-recorded install stamp and
// secret-free output.

const (
	agyAuthRelPath   = "antigravity-cli/antigravity-oauth-token"
	agyAuthCanary    = "ya29.DUMMY-AGY-TOKEN-DO-NOT-LOG-23818"
	agyAuthCanaryTwo = "ya29.DUMMY-AGY-TOKEN-TWO-DO-NOT-LOG-23818"
	// Mirrors AGY_AUTH_STAMP_FILE in bin/agy-backend.js.
	agyAuthStampFile = ".agy-auth-installed.json"
)

// contributeHiveAgyStagingBlock returns the agy branch of contribute-hive's
// CLI-staging case statement. The 8-space indent distinguishes it from the
// 6-space `agy)` branch in contribute-setup's preflight.
func contributeHiveAgyStagingBlock(t *testing.T) string {
	t.Helper()
	src := justfileSource(t)
	const anchor = "\n        agy)\n"
	start := strings.Index(src, anchor)
	if start < 0 {
		t.Fatal("the agy CLI-staging case was not found in the Justfile")
	}
	rest := src[start+len(anchor):]
	end := strings.Index(rest, "\n        opencode)\n")
	if end < 0 {
		t.Fatal("the end of the agy staging case (the opencode case) was not found in the Justfile")
	}
	return rest[:end]
}

// executableLines drops comment-only lines, so a test can assert what the
// recipe DOES without objecting to a comment that names the forbidden path to
// explain why it is forbidden.
func executableLines(block string) string {
	var b strings.Builder
	for _, line := range strings.Split(block, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String()
}

// TestAgyStagingNeverReadsTheHostAgyHome is the core requirement. The old
// recipe copied the host's whole agy home into the staging directory; that
// exposed the contributor's own Google sign-in and made the host and container
// two holders of one single-use grant. No executable line of the agy case may
// name ${HOME}/.gemini or ${HOME}/.antigravitycli.
func TestAgyStagingNeverReadsTheHostAgyHome(t *testing.T) {
	block := contributeHiveAgyStagingBlock(t)
	code := executableLines(block)

	for _, forbidden := range []string{`${HOME}/.gemini`, `${HOME}/.antigravitycli`, `~/.gemini`, `~/.antigravitycli`} {
		if strings.Contains(code, forbidden) {
			t.Errorf("the agy staging case reads the host agy home (%s); #23818 requires a container-only credential store", forbidden)
		}
	}
	if strings.Contains(block, "stage_copy") {
		t.Error("the agy case must not stage_copy any host directory; the store is the only source")
	}

	// The same invariant over the whole file: no other case may start copying
	// the host agy home in either.
	src := justfileSource(t)
	for _, forbidden := range []string{
		`stage_copy "${HOME}/.gemini"`,
		`stage_copy "${HOME}/.antigravitycli"`,
		`-v ${HOME}/.gemini:`,
		`-v ${HOME}/.antigravitycli:`,
	} {
		if strings.Contains(src, forbidden) {
			t.Errorf("the Justfile still stages the host agy home (%s)", forbidden)
		}
	}
}

// TestAgyStagingMountsOnlyTheEphemeralHome proves the container still gets the
// throwaway copy, not the host directory, and that the copy exists (and is
// private) even when persistence is off, so an interactive login can still be
// completed inside the container.
func TestAgyStagingMountsOnlyTheEphemeralHome(t *testing.T) {
	block := contributeHiveAgyStagingBlock(t)

	if !strings.Contains(block, `mkdir -p "${CLI_STAGE}/.gemini"`) {
		t.Error("the agy case must create the ephemeral staging home")
	}
	if !strings.Contains(block, `chmod 700 "${CLI_STAGE}/.gemini"`) {
		t.Error("the ephemeral agy home must be private (0700)")
	}
	if !strings.Contains(block, `CLI_MOUNTS="-v ${CLI_STAGE}/.gemini:/home/dev/.gemini${VOLSUF}"`) {
		t.Error("the ephemeral agy home must be what is mounted at /home/dev/.gemini")
	}
}

// TestAgyPersistenceIsOptInAndUsesTheContainerOnlyStore pins the opt-in, the
// store location, the helper invocation and the instance-name validation.
func TestAgyPersistenceIsOptInAndUsesTheContainerOnlyStore(t *testing.T) {
	block := contributeHiveAgyStagingBlock(t)

	if !strings.Contains(block, "HIVE_AGY_PERSIST_AUTH") {
		t.Error("agy persistence must be opt-in through HIVE_AGY_PERSIST_AUTH (#23818)")
	}
	if !strings.Contains(block, `AGY_AUTH_STORE="${XDG_DATA_HOME:-${HOME}/.local/share}/hive"`) {
		t.Error("the container-only store must live in the hive XDG data directory, not under the host agy home")
	}
	if !strings.Contains(block, `AGY_AUTH_STORE="${AGY_AUTH_STORE}/agy-auth"`) {
		t.Error("the container-only store directory must end in /agy-auth")
	}
	if !strings.Contains(block, `HIVE_CONTRIBUTOR_INSTANCE`) {
		t.Error("each named contributor instance needs its own store, or concurrent instances race one refresh token")
	}
	// The instance name is interpolated into a path. Refuse a value that could
	// carry "../" out of instances/, or the store location stops being ours.
	if !strings.Contains(block, `"${HIVE_CONTRIBUTOR_INSTANCE}" =~ ^[A-Za-z0-9._-]{1,64}$`) {
		t.Error("HIVE_CONTRIBUTOR_INSTANCE must be validated before it is used as a path component")
	}
	// "." and ".." match the character class but are path specials: ".." would
	// put the store back at the shared default and two containers would race
	// one single-use refresh token.
	if !strings.Contains(block, `"${HIVE_CONTRIBUTOR_INSTANCE}" != "."`) {
		t.Error("HIVE_CONTRIBUTOR_INSTANCE must refuse '.', which matches the character class but is a path special")
	}
	if !strings.Contains(block, `"${HIVE_CONTRIBUTOR_INSTANCE}" != ".."`) {
		t.Error("HIVE_CONTRIBUTOR_INSTANCE must refuse '..', or the store falls back to the shared default")
	}
	if !strings.Contains(block, `AGY_PERSIST=""`) {
		t.Error("an invalid instance name must disable the whole run's persistence, not just staging")
	}
	// {{config_dir}} is bind-mounted read-write into the container, so a
	// credential store there would be container-writable and the allowlisted
	// sync-back would mean nothing.
	if strings.Contains(block, "{{config_dir}}/agy-auth") {
		t.Error("the agy store must not live under {{config_dir}}: that directory is mounted read-write into the container")
	}
	if !strings.Contains(block, `node bin/agy-backend.js --stage "${AGY_AUTH_STORE}" "${CLI_STAGE}/.gemini"`) {
		t.Error("the agy case must stage the container-only store through bin/agy-backend.js --stage")
	}
}

// TestAgyPersistenceNoOpWhenUnset is the default-behaviour guard: with the
// opt-in unset, neither the stage nor the exit save may run.
func TestAgyPersistenceNoOpWhenUnset(t *testing.T) {
	block := contributeHiveAgyStagingBlock(t)
	// Both the stage call and everything that leads to it are behind
	// AGY_PERSIST, which is empty unless HIVE_AGY_PERSIST_AUTH is a truthy
	// spelling (1|true|yes|on, matching the other hive on/off switches).
	if !strings.Contains(block, `case "$(printf '%s' "${HIVE_AGY_PERSIST_AUTH:-}" | LC_ALL=C tr 'A-Z' 'a-z')" in`) {
		t.Error("the agy case must read HIVE_AGY_PERSIST_AUTH as an opt-in flag")
	}
	if !strings.Contains(block, "1|true|yes|on) AGY_PERSIST=1 ;;") {
		t.Error("HIVE_AGY_PERSIST_AUTH must accept 1|true|yes|on, not only the literal 1")
	}
	if !strings.Contains(block, `AGY_PERSIST=""`) {
		t.Error("AGY_PERSIST must default to empty so an unset opt-in stages nothing")
	}
	if !strings.Contains(block, `if [[ "${AGY_PERSIST}" == "1" ]]; then`) {
		t.Error("staging must be gated on AGY_PERSIST == 1, so an unset opt-in stages nothing")
	}

	cleanup := cleanupContainerBlock(t)
	if !strings.Contains(cleanup, `[ "${AGY_PERSIST:-}" = "1" ]`) {
		t.Error("the exit save must be gated on the same validated AGY_PERSIST, so an unset opt-in saves nothing")
	}
}

// cleanupContainerBlock returns the body of cleanup_container.
func cleanupContainerBlock(t *testing.T) string {
	t.Helper()
	src := justfileSource(t)
	start := strings.Index(src, "cleanup_container() {")
	if start < 0 {
		t.Fatal("cleanup_container was not found in the Justfile")
	}
	end := strings.Index(src[start:], "\n      }")
	if end < 0 {
		t.Fatal("the end of cleanup_container was not found")
	}
	return src[start : start+end]
}

// TestAgyCleanupSavesTheCredentialBeforeDiscardingTheCopy proves the exit sync
// happens only in cleanup, and before the only copy of the credential is
// deleted.
func TestAgyCleanupSavesTheCredentialBeforeDiscardingTheCopy(t *testing.T) {
	cleanup := cleanupContainerBlock(t)

	sync := strings.Index(cleanup, `node bin/agy-backend.js --sync-back "${AGY_AUTH_STORE}" "${CLI_STAGE}/.gemini"`)
	if sync < 0 {
		t.Fatal("cleanup_container does not save the container's agy sign-in (#23818)")
	}
	if !strings.Contains(cleanup, `[ "${BACKEND}" = "agy" ]`) || !strings.Contains(cleanup, `[ "${AGY_PERSIST:-}" = "1" ]`) {
		t.Error("the exit sync must run only for an opted-in agy run")
	}
	if !strings.Contains(cleanup, `[ "${FINAL_EXIT:-}" = "0" ]`) {
		t.Error("the exit sync must run only after a clean container exit (exit code 0)")
	}
	if !strings.Contains(cleanup, `command -v node`) {
		t.Error("the exit sync must skip cleanly when node is unavailable")
	}
	// Rootless Docker leaves the file owned by an unmapped sub-uid. The chown
	// back to the host user must happen before the read.
	chown := strings.Index(cleanup, `rootless_stage_owner 0:0 "${CLI_STAGE}/.gemini"`)
	if chown < 0 {
		t.Fatal("cleanup_container must hand the staged agy home back before reading it on rootless Docker")
	}
	if chown > sync {
		t.Error("the rootless chown-back must run before the agy sync-back, or the host cannot read the credential")
	}
	remove := strings.Index(cleanup, `rm -rf "${CLI_STAGE}"`)
	if remove < 0 {
		t.Fatal("cleanup_container no longer removes the CLI staging directory")
	}
	if sync > remove {
		t.Error("the agy sync-back must run before the staging copy is deleted, or the credential is lost")
	}
}

// TestAgyCleanupRecoversExitCodeAfterInterrupt proves a Ctrl-C still saves the
// sign-in: the signal handler stops the container, and cleanup_container reads
// the container's own exit code when the recipe never reached FINAL_EXIT.
func TestAgyCleanupRecoversExitCodeAfterInterrupt(t *testing.T) {
	src := justfileSource(t)
	if !strings.Contains(src, "trap stop_container_on_signal INT TERM") {
		t.Error("the launcher must trap INT/TERM, or Ctrl-C skips the agy save")
	}
	handler := strings.Index(src, "stop_container_on_signal() {")
	if handler < 0 {
		t.Fatal("stop_container_on_signal is not defined")
	}
	body := src[handler:]
	if end := strings.Index(body, "\n      }"); end > 0 {
		body = body[:end]
	}
	if !strings.Contains(body, `"$RUNTIME" stop "${CONTAINER_NAME}"`) {
		t.Error("the signal handler must stop the container cleanly, so its entrypoint cleanup exits 0")
	}
	cleanup := cleanupContainerBlock(t)
	recover := strings.Index(cleanup, `if [ -z "${FINAL_EXIT:-}" ] && [ -n "${CONTAINER_NAME:-}" ]; then`)
	if recover < 0 {
		t.Fatal("cleanup_container must read the container's ExitCode when FINAL_EXIT is unset")
	}
	read := strings.Index(cleanup, `.State.ExitCode`)
	if read < recover {
		t.Error("the recovered exit code must come from the container's State.ExitCode")
	}
	gate := strings.Index(cleanup, `[ "${FINAL_EXIT:-}" = "0" ]`)
	if gate < recover {
		t.Error("the exit-code recovery must run before the clean-exit gate")
	}
}

// TestAgySyncBackIsExitOnly pins the task constraint: no live timer pass. The
// container-writable staging directory should not be read repeatedly while a
// compromised container can still rewrite it.
func TestAgySyncBackIsExitOnly(t *testing.T) {
	src := justfileSource(t)

	if strings.Contains(src, "HIVE_AGY_CREDENTIAL_SYNC_SECONDS") {
		t.Error("the agy sync-back must not have a live cadence variable; it runs once, at exit (#23818)")
	}
	if strings.Contains(src, "AGY_SYNC_PID") {
		t.Error("the agy sync-back must not run in a background timer")
	}
	if strings.Contains(src, "agy-backend.js --sync-back") && strings.Contains(src, "AGY_SYNC_SECONDS") {
		t.Error("an agy sync-back timer would repeatedly read a container-writable directory")
	}
	count := strings.Count(src, `node bin/agy-backend.js --sync-back`)
	if count != 1 {
		t.Errorf("agy-backend.js --sync-back should appear exactly once (in cleanup_container), found %d", count)
	}
}

// requireNode skips loudly when node is unavailable: a silently skipped
// behavioural test is the "fails green" shape the repo avoids elsewhere.
func requireNode(t *testing.T) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH - the agy credential-store behaviour was NOT executed by this run")
	}
	return node
}

func agyBackendScript() string {
	return filepath.Join("..", "..", "..", "bin", "agy-backend.js")
}

func runAgyBackend(t *testing.T, home string, args ...string) (string, int) {
	t.Helper()
	node := requireNode(t)
	cmd := exec.Command(node, append([]string{agyBackendScript()}, args...)...)
	if home != "" {
		env := make([]string, 0, len(os.Environ())+1)
		for _, kv := range os.Environ() {
			if strings.HasPrefix(kv, "HOME=") {
				continue
			}
			env = append(env, kv)
		}
		cmd.Env = append(env, "HOME="+home)
	}
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	if err == nil {
		return buf.String(), 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return buf.String(), exitErr.ExitCode()
	}
	t.Fatalf("run agy-backend.js %v: %v", args, err)
	return "", -1
}

func mustMkdir(t *testing.T, dir string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(dir, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, mode); err != nil {
		t.Fatal(err)
	}
}

func mustWrite(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

func tokenPath(root string) string {
	return filepath.Join(root, filepath.FromSlash(agyAuthRelPath))
}

// TestAgyAuthStoreRoundTrip proves the happy path: a stored credential is
// staged at 0600, and a newer container credential is saved atomically at
// 0600. No output carries the token.
func TestAgyAuthStoreRoundTrip(t *testing.T) {
	root := t.TempDir()
	store := filepath.Join(root, "store")
	stage := filepath.Join(root, "stage", ".gemini")
	mustMkdir(t, filepath.Dir(tokenPath(store)), 0o700)
	mustMkdir(t, stage, 0o700)
	mustWrite(t, tokenPath(store), agyAuthCanary, 0o600)

	out, code := runAgyBackend(t, "", "--stage", store, stage)
	if code != 0 {
		t.Fatalf("--stage exited %d:\n%s", code, out)
	}
	if strings.Contains(out, agyAuthCanary) {
		t.Error("--stage printed token material")
	}
	if got := mustRead(t, tokenPath(stage)); got != agyAuthCanary {
		t.Errorf("staged credential = %q, want the stored one", got)
	}
	st, err := os.Stat(tokenPath(stage))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("staged credential mode = %o, want 600", st.Mode().Perm())
	}

	// An untouched copy is not newer, so nothing is written.
	out, code = runAgyBackend(t, "", "--sync-back", store, stage)
	if code != 0 {
		t.Fatalf("--sync-back (unchanged) exited %d:\n%s", code, out)
	}
	if strings.Contains(out, agyAuthCanary) {
		t.Error("--sync-back printed token material")
	}

	// A refreshed token, newer than the stored copy, is saved.
	mustWrite(t, tokenPath(stage), agyAuthCanaryTwo, 0o600)
	future := time.Now().Add(time.Minute)
	if err := os.Chtimes(tokenPath(stage), future, future); err != nil {
		t.Fatal(err)
	}
	out, code = runAgyBackend(t, "", "--sync-back", store, stage)
	if code != 0 {
		t.Fatalf("--sync-back (newer) exited %d:\n%s", code, out)
	}
	if strings.Contains(out, agyAuthCanaryTwo) || strings.Contains(out, agyAuthCanary) {
		t.Error("--sync-back printed token material")
	}
	if got := mustRead(t, tokenPath(store)); got != agyAuthCanaryTwo {
		t.Errorf("stored credential = %q, want the refreshed one", got)
	}
	st, err = os.Stat(tokenPath(store))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("stored credential mode = %o, want 600", st.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(store, agyAuthStampFile)); err != nil {
		t.Errorf("the store did not record a host install time: %v", err)
	}
	if matches, _ := filepath.Glob(filepath.Join(store, "*.tmp")); len(matches) != 0 {
		t.Errorf("the atomic write left temporary files behind: %v", matches)
	}
}

// TestAgyAuthStoreRejectsSymlinks proves a compromised container cannot make
// the host copy an arbitrary host file into the store. The symlink target's
// contents must reach neither the store nor the output.
func TestAgyAuthStoreRejectsSymlinks(t *testing.T) {
	root := t.TempDir()
	store := filepath.Join(root, "store")
	stage := filepath.Join(root, "stage", ".gemini")
	hostHome := filepath.Join(root, "home")
	mustMkdir(t, filepath.Dir(tokenPath(store)), 0o700)
	mustMkdir(t, filepath.Dir(tokenPath(stage)), 0o700)
	mustMkdir(t, filepath.Join(hostHome, ".gemini"), 0o700)
	mustWrite(t, tokenPath(store), agyAuthCanary, 0o600)

	hostSecret := filepath.Join(root, "host-secret")
	hostSecretBody := "HOST-ONLY-SECRET-NOT-FOR-CONTAINERS"
	mustWrite(t, hostSecret, hostSecretBody, 0o600)
	if err := os.Symlink(hostSecret, tokenPath(stage)); err != nil {
		t.Fatal(err)
	}

	out, code := runAgyBackend(t, hostHome, "--sync-back", store, stage)
	if code == 0 {
		t.Fatalf("--sync-back accepted a symlinked credential:\n%s", out)
	}
	if strings.Contains(out, hostSecretBody) {
		t.Error("--sync-back printed the symlink target's contents")
	}
	if got := mustRead(t, tokenPath(store)); got != agyAuthCanary {
		t.Errorf("the store was overwritten through a symlink: %q", got)
	}
	if got := mustRead(t, hostSecret); got != hostSecretBody {
		t.Errorf("the symlink target was modified: %q", got)
	}
	if !strings.Contains(out, "symbolic link") {
		t.Errorf("the rejection does not say why:\n%s", out)
	}
}

// TestAgyAuthStoreRejectsOversizeFiles bounds how much a container can make the
// host store.
func TestAgyAuthStoreRejectsOversizeFiles(t *testing.T) {
	root := t.TempDir()
	store := filepath.Join(root, "store")
	stage := filepath.Join(root, "stage", ".gemini")
	mustMkdir(t, filepath.Dir(tokenPath(stage)), 0o700)

	huge := strings.Repeat("x", 65*1024)
	mustWrite(t, tokenPath(stage), huge, 0o600)

	out, code := runAgyBackend(t, "", "--sync-back", store, stage)
	if code == 0 {
		t.Fatalf("--sync-back accepted an oversize credential:\n%s", out)
	}
	if _, err := os.Stat(tokenPath(store)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("an oversize credential was written to the store (stat err = %v)", err)
	}
	if !strings.Contains(out, "larger than") {
		t.Errorf("the rejection does not say why:\n%s", out)
	}
}

// TestAgyAuthStoreNeverRollsBackToAnOlderCredential is the concurrency guard: a
// second run that staged the same token and never refreshed it must not
// overwrite the newer credential the first run saved.
func TestAgyAuthStoreNeverRollsBackToAnOlderCredential(t *testing.T) {
	root := t.TempDir()
	store := filepath.Join(root, "store")
	stage := filepath.Join(root, "stage", ".gemini")
	mustMkdir(t, filepath.Dir(tokenPath(store)), 0o700)
	mustMkdir(t, filepath.Dir(tokenPath(stage)), 0o700)
	mustWrite(t, tokenPath(store), agyAuthCanaryTwo, 0o600) // newer
	mustWrite(t, tokenPath(stage), agyAuthCanary, 0o600)    // older, different
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(tokenPath(stage), old, old); err != nil {
		t.Fatal(err)
	}

	out, code := runAgyBackend(t, "", "--sync-back", store, stage)
	if code != 0 {
		t.Fatalf("--sync-back exited %d:\n%s", code, out)
	}
	if got := mustRead(t, tokenPath(store)); got != agyAuthCanaryTwo {
		t.Errorf("an older container credential rolled the store back to %q", got)
	}
	if strings.Contains(out, "saved") {
		t.Errorf("the output claims a save that did not happen:\n%s", out)
	}
}

// TestAgyAuthStoreNeverReadsHostGemini is the behavioural half of the core
// requirement: with HOME pointed at a directory that holds a canary agy home,
// stage and sync-back neither touch it nor copy it into the store.
func TestAgyAuthStoreNeverReadsHostGemini(t *testing.T) {
	root := t.TempDir()
	hostHome := filepath.Join(root, "home")
	store := filepath.Join(root, "store")
	stage := filepath.Join(root, "stage", ".gemini")
	hostToken := filepath.Join(hostHome, ".gemini", filepath.FromSlash(agyAuthRelPath))
	mustMkdir(t, filepath.Dir(hostToken), 0o700)
	mustMkdir(t, stage, 0o700)
	mustWrite(t, hostToken, agyAuthCanary, 0o600)

	out, code := runAgyBackend(t, hostHome, "--stage", store, stage)
	if code != 0 {
		t.Fatalf("--stage exited %d:\n%s", code, out)
	}
	if strings.Contains(out, agyAuthCanary) {
		t.Error("--stage printed the host agy credential")
	}
	if _, err := os.Stat(tokenPath(stage)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("--stage copied the host agy credential into the container home (stat err = %v)", err)
	}

	out, code = runAgyBackend(t, hostHome, "--sync-back", store, stage)
	if code != 0 {
		t.Fatalf("--sync-back exited %d:\n%s", code, out)
	}
	if strings.Contains(out, agyAuthCanary) {
		t.Error("--sync-back printed the host agy credential")
	}
	if _, err := os.Stat(tokenPath(store)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("--sync-back saved the host agy credential to the store (stat err = %v)", err)
	}
	if got := mustRead(t, hostToken); got != agyAuthCanary {
		t.Errorf("the host agy credential was modified: %q", got)
	}
}

// TestAgyAuthStoreRejectsNonAllowlistedFiles proves the store gets only the
// allowlisted credential: settings, onboarding state, conversation history and
// even credential-shaped files at other paths are all ignored.
func TestAgyAuthStoreRejectsNonAllowlistedFiles(t *testing.T) {
	root := t.TempDir()
	store := filepath.Join(root, "store")
	stage := filepath.Join(root, "stage", ".gemini")
	mustMkdir(t, filepath.Dir(tokenPath(stage)), 0o700)
	mustWrite(t, tokenPath(stage), agyAuthCanary, 0o600)

	// Decoys the container also writes, plus the oauth_creds.json the original
	// request named but agy 1.5.x does not use for this sign-in.
	decoys := map[string]string{
		filepath.Join(stage, "antigravity-cli", "settings.json"):            "SETTINGS-DECOY",
		filepath.Join(stage, "antigravity-cli", "jetski_state.pbtxt"):       "STATE-DECOY",
		filepath.Join(stage, "antigravity-cli", "cache", "onboarding.json"): "ONBOARDING-DECOY",
		filepath.Join(stage, "antigravity-cli", "history.jsonl"):            "HISTORY-DECOY",
		filepath.Join(stage, "oauth_creds.json"):                            "OAUTH-CREDS-DECOY",
	}
	for p, body := range decoys {
		mustMkdir(t, filepath.Dir(p), 0o700)
		mustWrite(t, p, body, 0o600)
	}

	out, code := runAgyBackend(t, "", "--sync-back", store, stage)
	if code != 0 {
		t.Fatalf("--sync-back exited %d:\n%s", code, out)
	}
	if got := mustRead(t, tokenPath(store)); got != agyAuthCanary {
		t.Errorf("stored credential = %q, want the allowlisted one", got)
	}
	for p, body := range decoys {
		if strings.Contains(out, body) {
			t.Errorf("--sync-back printed decoy contents from %s", filepath.Base(p))
		}
		rel, err := filepath.Rel(stage, p)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(store, rel)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("--sync-back copied a non-allowlisted file into the store: %s", rel)
		}
	}
}

// TestAgyAuthStoreRejectsSymlinkedParentDir proves a container cannot redirect
// the host read by swapping the credential's parent directory for a symlink:
// O_NOFOLLOW alone would not catch it.
func TestAgyAuthStoreRejectsSymlinkedParentDir(t *testing.T) {
	root := t.TempDir()
	store := filepath.Join(root, "store")
	stage := filepath.Join(root, "stage", ".gemini")
	hostDir := filepath.Join(root, "host-dir")
	mustMkdir(t, stage, 0o700)
	mustMkdir(t, hostDir, 0o700)
	hostSecret := "HOST-DIR-SECRET-NOT-FOR-CONTAINERS"
	mustWrite(t, filepath.Join(hostDir, "antigravity-oauth-token"), hostSecret, 0o600)
	if err := os.Symlink(hostDir, filepath.Join(stage, "antigravity-cli")); err != nil {
		t.Fatal(err)
	}

	out, code := runAgyBackend(t, "", "--sync-back", store, stage)
	if code == 0 {
		t.Fatalf("--sync-back accepted a symlinked parent directory:\n%s", out)
	}
	if strings.Contains(out, hostSecret) {
		t.Error("--sync-back printed the symlink target's contents")
	}
	if _, err := os.Stat(tokenPath(store)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a credential was stored through a symlinked parent (stat err = %v)", err)
	}
}

// TestAgyAuthStoreUsesHostInstallStamp proves the rollback guard trusts the
// host-recorded install time, not the stored file's mtime. A stage copy whose
// container-set mtime is newer than the file but older than the host-recorded
// install is refused.
func TestAgyAuthStoreUsesHostInstallStamp(t *testing.T) {
	root := t.TempDir()
	store := filepath.Join(root, "store")
	stage := filepath.Join(root, "stage", ".gemini")
	mustMkdir(t, filepath.Dir(tokenPath(store)), 0o700)
	mustMkdir(t, filepath.Dir(tokenPath(stage)), 0o700)
	mustWrite(t, tokenPath(store), agyAuthCanaryTwo, 0o600)
	mustWrite(t, tokenPath(stage), agyAuthCanary, 0o600)

	// The store file looks old, but the host recorded a later install.
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(tokenPath(store), old, old); err != nil {
		t.Fatal(err)
	}
	stamp := time.Now().Add(30 * time.Minute)
	stampJSON, err := json.Marshal(map[string]int64{agyAuthRelPath: stamp.UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(store, agyAuthStampFile), string(stampJSON), 0o600)

	// The stage copy is newer than the file mtime but older than the stamp.
	between := time.Now().Add(10 * time.Minute)
	if err := os.Chtimes(tokenPath(stage), between, between); err != nil {
		t.Fatal(err)
	}
	out, code := runAgyBackend(t, "", "--sync-back", store, stage)
	if code != 0 {
		t.Fatalf("--sync-back exited %d:\n%s", code, out)
	}
	if got := mustRead(t, tokenPath(store)); got != agyAuthCanaryTwo {
		t.Errorf("a stage copy older than the host-recorded install replaced the store: %q", got)
	}
	if strings.Contains(out, "saved") {
		t.Errorf("the output claims a save gated by the stamp:\n%s", out)
	}

	// A copy newer than the host-recorded install is accepted and re-stamps.
	after := time.Now().Add(2 * time.Hour)
	if err := os.Chtimes(tokenPath(stage), after, after); err != nil {
		t.Fatal(err)
	}
	out, code = runAgyBackend(t, "", "--sync-back", store, stage)
	if code != 0 {
		t.Fatalf("--sync-back (newer than stamp) exited %d:\n%s", code, out)
	}
	if got := mustRead(t, tokenPath(store)); got != agyAuthCanary {
		t.Errorf("a copy newer than the host-recorded install was not saved: %q", got)
	}
	raw := mustRead(t, filepath.Join(store, agyAuthStampFile))
	var stamps map[string]int64
	if err := json.Unmarshal([]byte(raw), &stamps); err != nil {
		t.Fatalf("install stamp is not valid JSON: %v", err)
	}
	// The seed is now+30m, so `> stamp` could never catch a missing re-stamp.
	// Assert the value changed and sits close to the host clock instead.
	forNow := time.Now().UnixMilli()
	got := stamps[agyAuthRelPath]
	if got == stamp.UnixMilli() {
		t.Errorf("the install stamp was not refreshed: still the seeded %d", got)
	}
	const stampSlackMs = int64(time.Minute / time.Millisecond)
	if got < forNow-stampSlackMs || got > forNow+stampSlackMs {
		t.Errorf("the install stamp %d is not close to the host clock now (%d); it must be re-stamped from time.Now", got, forNow)
	}
}

// TestAgyAuthStoreReplacesAnUnreadableEntry proves a store entry that cannot
// be read no longer poisons every later run: an empty (or oversize, or
// EACCES) entry is treated as absent and replaced, while symlinks and
// non-regular shapes are still refused by the install path.
func TestAgyAuthStoreReplacesAnUnreadableEntry(t *testing.T) {
	root := t.TempDir()
	store := filepath.Join(root, "store")
	stage := filepath.Join(root, "stage", ".gemini")
	mustMkdir(t, filepath.Dir(tokenPath(store)), 0o700)
	mustMkdir(t, filepath.Dir(tokenPath(stage)), 0o700)
	// An empty store file is not a credential: readPrivateFile rejects it.
	mustWrite(t, tokenPath(store), "", 0o600)
	mustWrite(t, tokenPath(stage), agyAuthCanary, 0o600)
	newer := time.Now().Add(time.Minute)
	if err := os.Chtimes(tokenPath(stage), newer, newer); err != nil {
		t.Fatal(err)
	}

	out, code := runAgyBackend(t, "", "--sync-back", store, stage)
	if code != 0 {
		t.Fatalf("--sync-back over an unreadable entry exited %d:\n%s", code, out)
	}
	if got := mustRead(t, tokenPath(store)); got != agyAuthCanary {
		t.Errorf("an unreadable store entry was not replaced: %q", got)
	}
	if !strings.Contains(out, "replacing an unreadable store entry") {
		t.Errorf("the replacement of an unreadable entry must be reported, not silent:\n%s", out)
	}

	// A symlink at the target is still refused, not followed or replaced.
	if err := os.Remove(tokenPath(store)); err != nil {
		t.Fatal(err)
	}
	linkTarget := filepath.Join(root, "outside")
	mustWrite(t, linkTarget, agyAuthCanaryTwo, 0o600)
	if err := os.Symlink(linkTarget, tokenPath(store)); err != nil {
		t.Fatal(err)
	}
	out, code = runAgyBackend(t, "", "--sync-back", store, stage)
	if code == 0 {
		t.Fatalf("--sync-back did not refuse a symlinked store entry:\n%s", out)
	}
	if !strings.Contains(out, "not saved") || !strings.Contains(out, "refusing") {
		t.Errorf("a symlinked store entry must be reported as refused:\n%s", out)
	}
	if got := mustRead(t, linkTarget); got != agyAuthCanaryTwo {
		t.Errorf("the symlink target was modified: %q", got)
	}
}
