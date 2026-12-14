package dashboard

import (
	"bytes"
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
// rejection, size bound, atomic 0600 install, strictly-newer rule and
// secret-free output.

const (
	agyAuthRelPath   = "antigravity-cli/antigravity-oauth-token"
	agyAuthCanary    = "ya29.DUMMY-AGY-TOKEN-DO-NOT-LOG-23818"
	agyAuthCanaryTwo = "ya29.DUMMY-AGY-TOKEN-TWO-DO-NOT-LOG-23818"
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
// store location and the helper invocation.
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
// happens, and happens before the only copy of the credential is deleted.
func TestAgyCleanupSavesTheCredentialBeforeDiscardingTheCopy(t *testing.T) {
	cleanup := cleanupContainerBlock(t)

	sync := strings.Index(cleanup, `node bin/agy-backend.js --sync-back "${AGY_AUTH_STORE}" "${CLI_STAGE}/.gemini"`)
	if sync < 0 {
		t.Fatal("cleanup_container does not save the container's agy sign-in (#23818)")
	}
	if !strings.Contains(cleanup, `[ "${BACKEND}" = "agy" ]`) || !strings.Contains(cleanup, `[ "${HIVE_AGY_PERSIST_AUTH:-}" = "1" ]`) {
		t.Error("the exit sync must run only for an opted-in agy run")
	}
	if !strings.Contains(cleanup, `if [ -n "${AGY_SYNC_PID}" ]`) {
		t.Error("cleanup_container must stop the timer pass before the final sync")
	}
	remove := strings.Index(cleanup, `rm -rf "${CLI_STAGE}"`)
	if remove < 0 {
		t.Fatal("cleanup_container no longer removes the CLI staging directory")
	}
	if sync > remove {
		t.Error("the agy sync-back must run before the staging copy is deleted, or the credential is lost")
	}
}

// TestAgyWhileRunningSyncIsBoundedAndOptIn proves the timer exists, honours the
// cadence variable, and stays off without the opt-in.
func TestAgyWhileRunningSyncIsBoundedAndOptIn(t *testing.T) {
	src := justfileSource(t)
	start := strings.Index(src, "HIVE_AGY_CREDENTIAL_SYNC_SECONDS")
	if start < 0 {
		t.Fatal("contribute-hive has no HIVE_AGY_CREDENTIAL_SYNC_SECONDS timer for saving an agy credential while the container runs (#23818)")
	}
	// Look around the declaration for the surrounding guard and helper call.
	lo := start - 1200
	if lo < 0 {
		lo = 0
	}
	hi := start + 1200
	if hi > len(src) {
		hi = len(src)
	}
	window := src[lo:hi]
	for _, want := range []string{
		`"${BACKEND}" == "agy"`,
		`"${HIVE_AGY_PERSIST_AUTH:-}" == "1"`,
		`AGY_SYNC_SECONDS="${HIVE_AGY_CREDENTIAL_SYNC_SECONDS:-300}"`,
		`node bin/agy-backend.js --sync-back "${AGY_AUTH_STORE}" "${CLI_STAGE}/.gemini"`,
	} {
		if !strings.Contains(window, want) {
			t.Errorf("the agy while-running sync block does not contain %q", want)
		}
	}
	if !strings.Contains(src, "AGY_SYNC_PID=$!") {
		t.Error("the agy sync timer's pid must be recorded so cleanup_container can stop it")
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
