package agent

import (
	"log/slog"
	"os"
	"path"
	"strings"
	"sync/atomic"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/crux/sandbox"
)

// SandboxGitHubReadRelay is the relay a sandbox Job sends its GitHub reads
// through (#18865); see crux.SandboxGitHubReadRelay.
type SandboxGitHubReadRelay = crux.SandboxGitHubReadRelay

// sandboxReadRelayState is the Manager's relay wiring; the zero value is off.
// The relay and its extra NO_PROXY hosts are stored as one value so a reader
// never sees one from a previous install paired with the other.
type sandboxReadRelayState struct {
	cur atomic.Pointer[sandboxReadRelayInstall]
	// inference is the sandbox inference listener (#19619), kept here so the
	// Manager struct carries one field for its Job-facing listeners.
	inference atomic.Pointer[sandboxInferenceRelayInstall]
}

type sandboxReadRelayInstall struct {
	relay   SandboxGitHubReadRelay
	noProxy []string
}

// SetSandboxGitHubReadRelay installs (or, with nil, removes) the relay that
// carries sandbox Job GitHub reads (#18865). noProxy adds hosts Jobs reach
// directly.
func (m *Manager) SetSandboxGitHubReadRelay(relay SandboxGitHubReadRelay, noProxy []string) {
	if relay == nil {
		m.sandboxReadRelay.cur.Store(nil)
		return
	}
	m.sandboxReadRelay.cur.Store(&sandboxReadRelayInstall{relay: relay, noProxy: append([]string(nil), noProxy...)})
}

const (
	// sandboxReadCARelPath is where the trust bundle is written in the kick's
	// workspace; the Job sees it under sandbox.DefaultWorkspaceMount.
	sandboxReadCARelPath  = ".hive/github-read-ca.pem"
	sandboxReadCAFileMode = 0o644
	sandboxReadCADirMode  = 0o755
	// sandboxReadBaseNoProxy keeps cluster-local traffic off the relay.
	sandboxReadBaseNoProxy = "localhost,127.0.0.1,::1,.svc,.cluster.local"

	sandboxGitHubReadPrompt = `[hive:sandbox-github-reads]
This Job is enrolled in Hive's GitHub read relay. Use any PR snapshot and checkout listed below first. For other GitHub reads, use REST GETs through the relay instead of the gh read commands in the task instructions. The relay uses the sandbox's HTTPS_PROXY and CA bundle and attaches read authentication when available. Do not log in to gh or supply an Authorization header.

Replace OWNER, REPO, NUMBER and the commit IDs with the assigned task's values:
  curl -fsS --proxy-cacert "$SSL_CERT_FILE" 'https://api.github.com/repos/OWNER/REPO/pulls/NUMBER'
  curl -fsS --proxy-cacert "$SSL_CERT_FILE" 'https://api.github.com/repos/OWNER/REPO/pulls/NUMBER/reviews?per_page=100'
  curl -fsS --proxy-cacert "$SSL_CERT_FILE" -H 'Accept: application/vnd.github.diff' 'https://api.github.com/repos/OWNER/REPO/compare/PREVIOUS...HEAD'

Use pulls/NUMBER/comments for inline review comments, issues/NUMBER/comments for PR conversation comments, and contents/PATH?ref=HEAD for source at a specific commit. Follow GitHub's Link header for further pages. Use local git for commits and files already in the checkout. Use the task's Hive relay for any authorized write.
---
`

	// sandboxGitHubUnauthPrompt tells a Job that is not enrolled in the relay
	// why gh and api.github.com reads fail, instead of leaving it to report
	// "gh is not authenticated" and stall on the anonymous 60/hr limit (#24623).
	sandboxGitHubUnauthPrompt = `[hive:sandbox-github-unauthenticated]
This Job has no GitHub credential and is not enrolled in Hive's GitHub read relay, so gh is expected to report that it is not authenticated and anonymous api.github.com reads share a 60 requests per hour limit. This is a sandbox limit, not a task failure: do not run gh auth login, and do not retry gh in a loop. Read code from the checkout, and read PR state from any PR snapshot listed below or from Hive's own tools. If the task cannot be done without a GitHub read, say which read is missing and ask the operator to enable agent_sandbox.job.github_read_proxy.
---
`
)

// sandboxGitHubReadGuidance returns the prompt block for a kick's GitHub
// reads: the relay examples when enrolled, the explicit unauthenticated notice
// for other Job kicks, and nothing for runtimes that keep hive's own gh setup.
func sandboxGitHubReadGuidance(spec SandboxKickSpec, relayEnv map[string]string) string {
	switch {
	case len(relayEnv) > 0:
		return sandboxGitHubReadPrompt
	case spec.Runtime == config.SandboxRuntimeJob:
		return sandboxGitHubUnauthPrompt
	}
	return ""
}

// sandboxReadEnv is the environment that points a Job's HTTPS clients at the
// relay and at the CA bundle. It carries only the proxy URL (relay key) and a
// file path: no GitHub credential exists on this path, and
// TestSandboxReadEnvCarriesNoGitHubToken pins that.
func sandboxReadEnv(proxyURL, caPath string, extraNoProxy []string) map[string]string {
	noProxy := sandboxReadBaseNoProxy
	for _, h := range extraNoProxy {
		if h = strings.TrimSpace(h); h != "" {
			noProxy += "," + h
		}
	}
	return map[string]string{
		"HTTPS_PROXY":         proxyURL,
		"https_proxy":         proxyURL,
		"NO_PROXY":            noProxy,
		"no_proxy":            noProxy,
		"SSL_CERT_FILE":       caPath,
		"GIT_SSL_CAINFO":      caPath,
		"REQUESTS_CA_BUNDLE":  caPath,
		"CURL_CA_BUNDLE":      caPath,
		"NODE_EXTRA_CA_CERTS": caPath,
		// libcurl (so git) verifies an https PROXY against its own CA setting,
		// separate from the one for the origin server: GIT_SSL_CAINFO alone
		// does not cover it. Git reads this entry from the environment.
		"GIT_CONFIG_COUNT":   "1",
		"GIT_CONFIG_KEY_0":   "http.proxySSLCAInfo",
		"GIT_CONFIG_VALUE_0": caPath,
	}
}

// mergeSandboxEnv returns base overlaid with extra; neither input is mutated.
// GIT_CONFIG_* entries in extra are dropped when base already defines
// GIT_CONFIG_COUNT, so the relay never rewrites a git config the Job has set.
func mergeSandboxEnv(base, extra map[string]string) map[string]string {
	if len(extra) == 0 {
		return base
	}
	out := make(map[string]string, len(base)+len(extra))
	for k, v := range base {
		out[k] = v
	}
	_, baseGitConfig := base["GIT_CONFIG_COUNT"]
	for k, v := range extra {
		if baseGitConfig && strings.HasPrefix(k, "GIT_CONFIG_") {
			continue
		}
		out[k] = v
	}
	return out
}

// enrollGitHubReadRelay routes this kick's Job through the read relay. It is
// best effort by design: the relay only improves rate limits, so any failure
// is logged and the kick runs as it did before, never failing the work. The
// returned release must be called when the kick ends; it is never nil.
func (e *SandboxExecutor) enrollGitHubReadRelay(spec SandboxKickSpec, workspace string) (map[string]string, func()) {
	noop := func() {}
	if e.GitHubReadRelay == nil || spec.Runtime != config.SandboxRuntimeJob {
		return nil, noop
	}
	proxyURL, bundle, release, err := e.GitHubReadRelay.Enroll(spec.Agent)
	if err != nil {
		e.warnReadRelay(spec.Agent, "enroll", err)
		return nil, noop
	}
	if err := writeSandboxReadCA(workspace, bundle); err != nil {
		release()
		e.warnReadRelay(spec.Agent, "write CA bundle", err)
		return nil, noop
	}
	caJob := path.Join(sandbox.DefaultWorkspaceMount, sandboxReadCARelPath)
	return sandboxReadEnv(proxyURL, caJob, e.GitHubReadRelayNoProxy), release
}

func writeSandboxReadCA(workspace string, bundle []byte) error {
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.MkdirAll(path.Dir(sandboxReadCARelPath), sandboxReadCADirMode); err != nil {
		return err
	}
	return root.WriteFile(sandboxReadCARelPath, bundle, sandboxReadCAFileMode)
}

func (e *SandboxExecutor) warnReadRelay(agentName, step string, err error) {
	if e.Logger != nil {
		e.Logger.Warn("sandbox GitHub read relay unavailable; this kick's Job reads GitHub anonymously", slog.String("agent", agentName), slog.String("step", step), slog.String("error", err.Error()))
	}
}
