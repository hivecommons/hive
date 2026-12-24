package dashboard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// hivecommons/hive#26604: a contributor container's login hold must end when a
// usable Claude login is on disk.
//
// Under access-only staging (#22403) the launcher re-stages the host's
// refreshed access token into the running container (#22412). The host's
// refresh revokes the token the container's CLI is using, so a CLI that was
// mid-turn prints "OAuth token revoked · Please run /login". The relay then
// held for an "expired login" until a person restarted it, although a valid
// token was on disk within a minute.
//
// The first two tests run the real bin/lib/staged-claude-login.js under node.
// The third reads bin/contributor-relay.js and checks that the login hold's
// timer uses it, that the hold survives the restart on a re-staged login (the
// staged file's usability check cannot see a revocation) and ends only once
// the relaunched CLI is confirmed signed in.

const stagedClaudeLoginLib = "../../../bin/lib/staged-claude-login.js"

// stagedClaudeLoginPrelude is shared by the node scripts below. argv[1] is the
// library's absolute path and argv[2] an empty scratch directory. put() writes
// a credentials file and sets its modification time, so two writes in one
// millisecond still differ.
const stagedClaudeLoginPrelude = `
const assert = require('node:assert/strict');
const fs = require('fs');
const path = require('path');
const lib = require(process.argv[1]);
const file = path.join(process.argv[2], '.credentials.json');
const NOW = 1800000000000;
function put(body, mtimeSeconds) {
  fs.writeFileSync(file, typeof body === 'string' ? body : JSON.stringify(body));
  fs.utimesSync(file, mtimeSeconds, mtimeSeconds);
}
`

const stagedClaudeLoginTriedOnceScript = `
put({ claudeAiOauth: { accessToken: 'first', expiresAt: NOW + 60000 } }, 1000);
const first = lib.stagedClaudeLoginVersion(file, NOW);
assert.equal(first, '1000000:' + (NOW + 60000), 'a usable login is named by its mtime and expiry');
assert.ok(!first.includes('first'), 'the version must not carry the token');
assert.equal(lib.restagedLoginToTry(file, NOW, ''), first, 'a usable login that was never tried is offered');
assert.equal(lib.restagedLoginToTry(file, NOW, first), '', 'the same login is not offered twice');

put({ claudeAiOauth: { accessToken: 'second', expiresAt: NOW + 120000 } }, 2000);
const second = lib.stagedClaudeLoginVersion(file, NOW);
assert.notEqual(second, first, 'a re-staged login is a new version');
assert.equal(lib.restagedLoginToTry(file, NOW, first), second, 'a re-staged login is offered after the first was tried');

put({ claudeAiOauth: { accessToken: 'third' } }, 3000);
assert.equal(lib.stagedClaudeLoginVersion(file, NOW), '3000000:0', 'no recorded expiry counts as usable');
`

const stagedClaudeLoginUnusableScript = `
assert.equal(lib.stagedClaudeLoginVersion(file, NOW), '', 'a missing file');
put('not json', 1000);
assert.equal(lib.stagedClaudeLoginVersion(file, NOW), '', 'a file that is not JSON');
put({}, 1000);
assert.equal(lib.stagedClaudeLoginVersion(file, NOW), '', 'no claudeAiOauth block');
put({ claudeAiOauth: { accessToken: '', expiresAt: NOW + 60000 } }, 1000);
assert.equal(lib.stagedClaudeLoginVersion(file, NOW), '', 'an empty access token');
put({ claudeAiOauth: { accessToken: 'old', expiresAt: NOW - 1 } }, 1000);
assert.equal(lib.stagedClaudeLoginVersion(file, NOW), '', 'an access token past its expiry');
assert.equal(lib.restagedLoginToTry(file, NOW, ''), '', 'an expired login is never offered');
`

func runStagedClaudeLoginScript(t *testing.T, script string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable: the staged login library was not executed")
	}
	lib, err := filepath.Abs(stagedClaudeLoginLib)
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, "-e", stagedClaudeLoginPrelude+script, lib, t.TempDir()).CombinedOutput()
	if err != nil {
		t.Fatalf("staged login check failed: %v\n%s", err, out)
	}
}

func TestStagedClaudeLoginIsTriedOncePerVersion(t *testing.T) {
	runStagedClaudeLoginScript(t, stagedClaudeLoginTriedOnceScript)
}

func TestStagedClaudeLoginIgnoresAnUnusableFile(t *testing.T) {
	runStagedClaudeLoginScript(t, stagedClaudeLoginUnusableScript)
}

func TestRelayLoginHoldRelaunchesOnARestagedLogin(t *testing.T) {
	raw, err := os.ReadFile("../../../bin/contributor-relay.js")
	if err != nil {
		t.Fatalf("read bin/contributor-relay.js: %v", err)
	}
	src := string(raw)
	if !strings.Contains(src, "loginHoldTimer = setInterval(probeLoginHoldOrRestagedLogin, LOGIN_HOLD_PROBE_MS);") {
		t.Fatal("the login hold's timer must run probeLoginHoldOrRestagedLogin, so a re-staged login ends the hold")
	}
	if !strings.Contains(src, "\nfunction probeLoginHoldOrRestagedLogin() {\n  if (restagedLoginRelaunchInFlight && cliReady) {\n    releaseLoginHold(`the relaunched ${BACKEND} reached its prompt on the re-staged login`);\n    return true;\n  }\n  if (relaunchOnRestagedLogin()) return true;\n  return probeLoginHold();\n}\n") {
		t.Error("probeLoginHoldOrRestagedLogin must end the hold once the relaunched CLI is confirmed ready, then try relaunchOnRestagedLogin, then fall back to probeLoginHold")
	}
	start := strings.Index(src, "\nfunction relaunchOnRestagedLogin() {\n")
	if start < 0 {
		t.Fatal("bin/contributor-relay.js has no relaunchOnRestagedLogin function")
	}
	body := src[start:]
	end := strings.Index(body, "\n}\n")
	if end < 0 {
		t.Fatal("could not find the end of relaunchOnRestagedLogin")
	}
	body = body[:end]
	// These must appear in this order: only under access-only staging, only
	// for a login the library offers, stop the CLI, wipe the login wall from
	// the pane (the readiness check reads "Please run /login" anywhere on the
	// pane as a login prompt), then start the CLI again.
	last := -1
	for _, want := range []string{
		"stagedClaudeAccessTokenOnly()",
		"restagedLoginToTry(",
		"quitLiveCLI();",
		"clear-history",
		"relaunchCLI()",
	} {
		at := strings.Index(body, want)
		if at < 0 {
			t.Fatalf("relaunchOnRestagedLogin must contain %q", want)
		}
		if at < last {
			t.Errorf("relaunchOnRestagedLogin: %q is out of order", want)
		}
		last = at
	}
	// The staged file's usability check is expiry-only and cannot see a
	// revocation, so the restart must not release the hold by itself: the
	// relaunched CLI may draw the same login wall, and an early release
	// strands the relay with no hold, no timer and no status. The hold ends
	// only in probeLoginHoldOrRestagedLogin, once the readiness wait confirms
	// the relaunched CLI.
	for _, banned := range []string{
		"loginHoldReason = ''",
		"clearInterval(loginHoldTimer)",
	} {
		if strings.Contains(body, banned) {
			t.Errorf("relaunchOnRestagedLogin must not release the login hold itself (found %q); the hold ends only when the relaunched CLI is confirmed signed in", banned)
		}
	}
	for _, want := range []string{
		"restagedLoginRelaunchInFlight = true",
		"cliReady = false",
		"armCLIReadyWait()",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("relaunchOnRestagedLogin must contain %q", want)
		}
	}
	// A relaunch that is in flight ends with the hold it was racing, whichever
	// side won, so a later hold cannot inherit a stale verdict.
	if !strings.Contains(src, "  restagedLoginRelaunchInFlight = false;\n") {
		t.Error("releaseLoginHold must clear restagedLoginRelaunchInFlight")
	}
}
