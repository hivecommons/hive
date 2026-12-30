package config

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
)

var (
	// secretFileReaderMu guards secretFileReader, which is installed once at
	// process start and read on every key resolution.
	secretFileReaderMu sync.RWMutex
	// secretFileReader reads a key file for this package. It is nil until the
	// host installs the keystore reader through SetSecretFileReader; nil is
	// the fail-closed default, so a process that never wired the reader can
	// never read a key file raw.
	secretFileReader func(ctx context.Context, path string) ([]byte, error)
)

// SetSecretFileReader installs the function every secret-file read in this
// package goes through, returning a function that restores the previous
// reader. Production installs keystore.ReadFile at process start — from
// crux/agent's wiring init (agent/secret_file_reader.go), the same place the
// other cross-package hooks are plugged in. This package cannot install it
// itself: config is the stdlib-only leaf (docs/MODULE.md, enforced by
// import_gate_test.go), so it must not import crux/keystore (crux#550).
// Passing nil uninstalls it.
func SetSecretFileReader(fn func(ctx context.Context, path string) ([]byte, error)) func() {
	secretFileReaderMu.Lock()
	prev := secretFileReader
	secretFileReader = fn
	secretFileReaderMu.Unlock()
	return func() { SetSecretFileReader(prev) }
}

// readSecretFile reads a key file through the installed reader (hive#18214):
// a file sealed at rest is opened, a legacy plaintext file is passed through,
// and a plaintext file under the writable secrets dir is re-sealed on read
// once a provider is active. Every ResolveAPIKey in this package reads
// through it so no key file is ever read raw. With no reader installed — a
// process that linked config without the agent wiring — it refuses rather
// than fall back to a raw read, and says so once per process.
func readSecretFile(path string) ([]byte, error) {
	secretFileReaderMu.RLock()
	fn := secretFileReader
	secretFileReaderMu.RUnlock()
	if fn == nil {
		warnNoSecretFileReaderOnce(path)
		return nil, fmt.Errorf("secret file %s: no secret-file reader is installed; the process must wire crux/keystore's reader through config.SetSecretFileReader (config is the stdlib-only leaf and cannot import it) rather than read the key file raw", path)
	}
	return fn(context.Background(), path)
}

// warnNoSecretFileReaderOnce surfaces the unwired reader once per process:
// the resolution paths treat a failed read as "no key configured", which
// would otherwise hide the missing wiring behind every gateway quietly going
// keyless. Never logs key material (none was read).
func warnNoSecretFileReaderOnce(path string) {
	if _, loaded := noReaderWarned.LoadOrStore(path, struct{}{}); loaded {
		return
	}
	slog.Warn("secret-file read refused: no secret-file reader is installed; key resolution sees no key",
		"path", path,
		"remedy", "the process must install crux/keystore's reader through config.SetSecretFileReader (crux/agent's wiring init does this for every crux binary)")
}

var noReaderWarned sync.Map

// ResolveAPIKey returns this gateway's key value, preferring the env var when
// set and falling back to the file. Returns "" when neither yields a value
// (a keyless endpoint). Mirrors LiteLLMConfig key resolution.
// secretFileRoots are the ONLY directories an api_key_file may live under.
//
//   - /secrets      — the read-only Kubernetes Secret projection
//   - /data/secrets — the PVC-backed dir the dashboard writes UI-entered keys to
//
// Anything else is refused. See SecretFilePathAllowed.
//
// A package var, not a const slice, so tests can point it at a t.TempDir()
// (production never reassigns it). Use SetSecretFileRootsForTest.
var secretFileRoots = []string{"/secrets", WritableSecretsDir}

// SecretFileRoots returns the directories hive reads secret files from, so a
// reader can redact their contents (the admin log read, #11942).
func SecretFileRoots() []string {
	return append([]string(nil), secretFileRoots...)
}

// SetSecretFileRootsForTest overrides the allowed secret-file roots and returns
// a function restoring the previous value. Intended for tests, which must write
// key files into a t.TempDir() rather than the real /secrets.
//
// This is not a security hole: it is compiled into the binary but never called
// outside tests, and anyone able to call it already has in-process code
// execution — at which point they can read the files directly.
func SetSecretFileRootsForTest(roots ...string) func() {
	prev := secretFileRoots
	secretFileRoots = roots
	return func() { secretFileRoots = prev }
}

// AllowSecretFileRoot registers an ADDITIONAL directory whose files may be read
// as a secret, returning a function that removes it again.
//
// This exists so a component that WRITES key files keeps its write location and
// this package's READ gate in lockstep. pkg/dashboard writes per-gateway keys to
// its own gatewaySecretsDir — a package var tests repoint at a temp dir — and
// without this the two seams disagree: the dashboard writes a key it can then
// never read back. Callers register the same directory they write to, so the
// gate stays a real confinement rather than something each test disables.
func AllowSecretFileRoot(dir string) func() {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return func() {}
	}
	prev := secretFileRoots
	secretFileRoots = append(append([]string(nil), secretFileRoots...), dir)
	return func() { secretFileRoots = prev }
}

// SecretFilePathAllowed reports whether p is a path hive may read a secret from.
//
// SECURITY (audit N8, CWE-200/918): api_key_file is attacker-controllable — the
// gateway upsert stores whatever absolute path it is given, and the save-time
// probe then reads that file and ships its contents to the gateway endpoint as
// an `Authorization: Bearer` header. Without confinement that is an arbitrary
// file read wired directly to an arbitrary outbound request: /data/secrets/*.pem
// (the GitHub App key), /proc/self/environ, token caches.
//
// The check is a prefix test against secretFileRoots, applied AFTER resolving
// symlinks, so a symlink inside an allowed directory cannot point out of it. A
// path that does not exist yet is still validated lexically — the dashboard
// legitimately writes a key file before anything reads it.
func SecretFilePathAllowed(p string) bool {
	p = strings.TrimSpace(p)
	if p == "" || !filepath.IsAbs(p) {
		return false
	}
	clean := filepath.Clean(p)
	// Resolve symlinks when the path (or its parent) exists, so a link planted
	// inside an allowed root cannot escape it. EvalSymlinks fails on a
	// not-yet-created file, in which case the lexical check below still applies.
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		clean = resolved
	} else if resolvedDir, err := filepath.EvalSymlinks(filepath.Dir(clean)); err == nil {
		clean = filepath.Join(resolvedDir, filepath.Base(clean))
	}
	for _, root := range secretFileRoots {
		rootClean := filepath.Clean(root)
		// Resolve the ROOT too. On macOS /var is a symlink to /private/var, so a
		// resolved path under a temp dir would never prefix-match an unresolved
		// root — the comparison has to be symlink-resolved on both sides or it
		// is inconsistent.
		if resolvedRoot, err := filepath.EvalSymlinks(rootClean); err == nil {
			rootClean = resolvedRoot
		}
		if clean == rootClean {
			continue // the directory itself is not a key file
		}
		// The separator suffix keeps "/data/secrets-evil" from matching the
		// "/data/secrets" root.
		if strings.HasPrefix(clean, rootClean+string(filepath.Separator)) {
			return true
		}
	}
	return false
}
