package agent

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/advisorhook"
	"github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/crux/gitidentity"
	"github.com/hivecommons/hive/crux/jev"
)

// buildCommit is the running binary's ldflags-stamped short commit, recorded
// once at boot by SetBuildCommit. Launched agents receive it as HIVE_SHA when
// the hive's own environment does not set one, so their identity footers
// carry the real build instead of "unknown" (#11220).
var buildCommit string

// SetBuildCommit records the running binary's short commit. Empty or
// "unknown" leaves agents without a defaulted HIVE_SHA.
func SetBuildCommit(short string) {
	short = strings.TrimSpace(short)
	if short == "unknown" {
		short = ""
	}
	buildCommit = short
}

// agentHiveSHA is the HIVE_SHA handed to agents: the operator's explicit
// value wins, otherwise the binary's own commit.
func agentHiveSHA() string {
	if sha := os.Getenv("HIVE_SHA"); sha != "" {
		return sha
	}
	return buildCommit
}

// agentNoProxy returns the NO_PROXY value handed to agents: loopback, the
// host of OMP_AUTH_BROKER_URL, and the host of each http(s) MCP connection the
// operator configured for the agent. Nothing else is added, so every other
// private address stays behind the proxy's destination guard. A host is
// appended only when it is an IP literal or a plain DNS hostname: wildcards,
// leading or trailing dots and any other odd characters are skipped, since
// NO_PROXY would read them as "bypass everything" or a domain-suffix match.
//
// An exempt MCP host keeps the port from its URI ("host:port", bracketed for
// IPv6). A bare host would exempt every port on that host, which on a cluster
// node can include the Kubernetes API server on 6443. The credential broker
// keeps its host-only exemption (#15432).
//
// Link-local and cloud metadata addresses are refused. That is the address
// class the proxy's plain-forward guard exists to protect, and the NO_PROXY
// exemption must not reopen it: the reporting hive ran on GKE, where the
// metadata server answers on 169.254.169.254.
var noProxyHostRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)*$`)

func agentNoProxy(conns []config.ConnectionConfig) string {
	hosts := strings.Split(loopbackNoProxy, ",")
	add := func(rawURL string, withPort bool) {
		host, port, ok := noProxyHost(rawURL)
		if !ok {
			return
		}
		entry := host
		if withPort && port != "" {
			entry = net.JoinHostPort(host, port)
		}
		if slices.Contains(hosts, entry) {
			return
		}
		// A bare host entry already exempts every port on that host, so a
		// host:port for the same host adds nothing.
		if withPort && port != "" && slices.Contains(hosts, host) {
			return
		}
		hosts = append(hosts, entry)
	}
	add(os.Getenv("OMP_AUTH_BROKER_URL"), false)
	// An MCP server the operator points an agent at sits on the cluster or
	// LAN far more often than not, and the plain-forward guard refuses those
	// addresses, so the CLI could never reach it through the proxy.
	for _, conn := range conns {
		uri := strings.TrimSpace(conn.URI)
		if conn.Type == "mcp" && (strings.HasPrefix(uri, "http://") || strings.HasPrefix(uri, "https://")) {
			add(uri, true)
		}
	}
	return strings.Join(hosts, ",")
}

// noProxyRefusedNets are the address classes the proxy's plain-forward guard
// exists to protect: link-local IPv4 (169.254.0.0/16) and IPv6 (fe80::/10),
// where cloud instance metadata lives, plus the Alibaba Cloud metadata
// endpoint outside those ranges.
var noProxyRefusedNets = []*net.IPNet{
	{IP: net.IPv4(169, 254, 0, 0), Mask: net.CIDRMask(16, 32)},
	{IP: net.ParseIP("fe80::"), Mask: net.CIDRMask(10, 128)},
	{IP: net.ParseIP("100.100.100.200"), Mask: net.CIDRMask(32, 32)},
}

// noProxyRefusedNames are well-formed hostnames that address a cloud metadata
// endpoint. They are refused before a DNS name reaches NO_PROXY, since the
// exemption must not reopen what the guard protects.
var noProxyRefusedNames = []string{
	"metadata",
	"metadata.google.internal",
	"metadata.goog",
	"instance-data",
	"instance-data.ec2.internal",
	"metadata.azure.internal",
}

func noProxyIPRefused(ip net.IP) bool {
	if ip == nil {
		return false
	}
	for _, n := range noProxyRefusedNets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

func noProxyNameRefused(host string) bool {
	host = strings.ToLower(host)
	for _, name := range noProxyRefusedNames {
		if host == name || strings.HasSuffix(host, "."+name) {
			return true
		}
	}
	return false
}

// noProxyHost returns the host and port of rawURL when they are safe to list
// in NO_PROXY. Unsafe names, refused address classes and a URI whose port is
// empty after the colon all report ok=false, so the caller adds nothing.
func noProxyHost(rawURL string) (host, port string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", "", false
	}
	if strings.HasSuffix(u.Host, ":") {
		return "", "", false
	}
	host = u.Hostname()
	if host == "" {
		return "", "", false
	}
	if ip := net.ParseIP(host); ip != nil {
		if noProxyIPRefused(ip) {
			return "", "", false
		}
	} else if !noProxyHostRe.MatchString(host) || noProxyNameRefused(host) {
		return "", "", false
	}
	return host, u.Port(), true
}

func (m *Manager) buildBootstrapPrompt(agent *AgentProcess) string {
	// No boot prompt — the governor's first eval cycle (10s after startup)
	// kicks all due agents via BuildKickMessages with fully substituted
	// templates. Sending a boot prompt here caused unsubstituted ${ISSUE_LIST}
	// and other vars to reach the agent. The policy-file path list this
	// function used to assemble was dead code once the boot prompt was
	// removed, so it is gone too.
	_ = agent // signature kept for the call site; the arg is no longer read
	return ""
}

// metricsCachePath is a var (not const) so tests can point it at a temp file
// to exercise readCoveragePreamble without a real /data volume. Production
// value is unchanged.
var metricsCachePath = "/data/metrics/agent-metrics-cache.json"

func (m *Manager) readCoveragePreamble() string {
	data, err := os.ReadFile(metricsCachePath)
	if err != nil {
		return ""
	}
	var metrics map[string]map[string]json.Number
	if err := json.Unmarshal(data, &metrics); err != nil {
		return ""
	}
	ci, ok := metrics["ci-maintainer"]
	if !ok {
		return ""
	}
	cov, err := ci["coverage"].Int64()
	if err != nil {
		return ""
	}
	target, err := ci["coverageTarget"].Int64()
	if err != nil {
		target = 91
	}
	return fmt.Sprintf("[COVERAGE] Current: %d%% | Target: %d%%.", cov, target)
}

// shellEnvVar formats KEY='value' with single-quoting so values containing
// spaces, parentheses, or other shell metacharacters are safe in inline env
// var assignments sent to tmux via send-keys.
func shellEnvVar(key, value string) string {
	quoted := strings.ReplaceAll(value, "'", "'\"'\"'")
	return fmt.Sprintf("%s='%s'", key, quoted)
}

// applySecretEnv pushes only the Secret pairs into the agent's tmux session via
// set-environment. Values are passed as exec args (never through a shell), so
// they are not word-split and never land in the pane or in bash history.
// Failures are ignored for the same reason ensureTmuxSession ignores them: a
// missing session is handled by the launch path, not here.
func (m *Manager) applySecretEnv(agent *AgentProcess) {
	if agent == nil || agent.tmuxSession == "" {
		return
	}
	for _, args := range m.secretEnvTmuxArgs(agent) {
		_ = m.tmuxCmd(agent, args...).Run()
	}
}

// secretEnvTmuxArgs returns the tmux set-environment commands applySecretEnv
// runs: one push per Secret pair, plus a removal of KIRO_API_KEY when the
// agent no longer receives it. Session env persists across relaunches, so a
// pi agent moved off a kiro-api-key/* model (ModelOverride, backend or config
// change) would otherwise keep the key pushed on an earlier launch. -r, not
// -u, for the reason linearRefreshTmuxArgs gives.
func (m *Manager) secretEnvTmuxArgs(agent *AgentProcess) [][]string {
	var out [][]string
	kiroPushed := false
	for _, p := range m.agentEnvPairs(agent) {
		if !p.Secret {
			continue
		}
		if p.Key == config.KiroAPIKeyEnvVar {
			kiroPushed = true
		}
		out = append(out, []string{"set-environment", "-t", agent.tmuxSession, p.Key, p.Value})
	}
	if !kiroPushed {
		out = append(out, []string{"set-environment", "-t", agent.tmuxSession, "-r", config.KiroAPIKeyEnvVar})
	}
	return out
}

func (m *Manager) buildEnvPrefix(agent *AgentProcess) string {
	pairs := m.agentEnvPairs(agent)
	var parts []string
	for _, p := range pairs {
		if p.Secret {
			continue
		}
		parts = append(parts, shellEnvVar(p.Key, p.Value))
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, " ") + " "
}

// embeddedTokenRe matches git remote URLs with embedded credentials:
// https://x-access-token:TOKEN@github.com/org/repo.git
var embeddedTokenRe = regexp.MustCompile(`^https://[^@]+@(github\.com/.+)$`)

// sanitizeGitRemotes strips embedded tokens from git remote URLs in all repos
// under the agent's work directory. Copilot CLI embeds the GitHub App token
// directly in the remote URL when it clones, bypassing both the credential
// helper (Layer 1) and env var filtering (Layer 2).
func (m *Manager) sanitizeGitRemotes(agent *AgentProcess) {
	if m.agentMode(agent).CanPush() {
		return
	}
	agentDir := m.workDir + "/" + agent.Name
	_ = filepath.WalkDir(agentDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.Name() != ".git" || !d.IsDir() {
			return nil
		}
		repoDir := filepath.Dir(path)
		out, err := exec.Command("git", "-C", repoDir, "remote", "get-url", "origin").Output()
		if err != nil {
			return filepath.SkipDir
		}
		url := strings.TrimSpace(string(out))
		if match := embeddedTokenRe.FindStringSubmatch(url); match != nil {
			clean := "https://" + match[1]
			_ = exec.Command("git", "-C", repoDir, "remote", "set-url", "origin", clean).Run()
			m.logger.Info("stripped embedded token from git remote",
				"agent", agent.Name, "repo", repoDir)
		}
		return filepath.SkipDir
	})
}

// agentEnvPair is an unquoted key-value environment variable.
type agentEnvPair struct {
	Key   string
	Value string
	// Secret vars are set via tmux set-environment only, never on the command line.
	Secret bool
}

// inferenceQuietCLIEnv is the set of Claude CLI switches exported to
// inference-routed sessions so the CLI stops emitting non-inference traffic
// (telemetry, error reporting, nonessential lookups) to its Anthropic host.
var inferenceQuietCLIEnv = []string{
	"DISABLE_TELEMETRY",
	"DISABLE_ERROR_REPORTING",
	"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC",
}

// claudeAutoModeServerEnv / claudeAutoModeServerOff tell Claude Code not to
// ask the inference host for auto-mode's server-side classifier review
// (https://code.claude.com/docs/en/auto-mode-classifier-billing).
//
// That review is an Anthropic-API feature: the CLI adds an `anthropic-beta`
// value and a `safeguards` request field and expects `safeguard_results` in
// the reply. Hive's inference translator on port 18444 rewrites every
// /v1/messages call into an OpenAI chat completion for a gateway that has no
// such field, so the verdict can never come back. When the CLI notices, it
// stops the session on an interactive notice — "this session isn't eligible
// because your requests go through 127.0.0.1:18444 … Enter to continue · Esc
// to cancel" — that no unattended pane can answer (#9945). With the variable
// set to 0 the CLI runs its own classifier requests through the translator
// like any other call and never shows the notice.
const (
	claudeAutoModeServerEnv = "CLAUDE_CODE_AUTO_MODE_SERVER"
	claudeAutoModeServerOff = "0"
)

// agentGitIdentity returns the lane-distinct commit identity. When this hive
// intentionally authors/pushes as its GitHub App, the email is the App bot's
// noreply address (keyed by the bot's GitHub user id) so GitHub links the
// commit to the App; otherwise it is "<agent>@<HIVE_GIT_BOT_EMAIL_DOMAIN>"
// (#9478). In both cases the name is still the lane, so `git commit -s`
// identifies which agent did the work.
func agentGitIdentity(agentName string, botUserID int64, appBotLogin string) (name, email string, ok bool) {
	if name, email, ok := gitidentity.AppLinkedAgentIdentity(agentName, botUserID, appBotLogin); ok {
		return name, email, true
	}
	return gitidentity.AgentIdentity(agentName)
}

// ProxyCACertPath is the egress proxy CA that agents trust through
// NODE_EXTRA_CA_CERTS and GIT_SSL_CAINFO.
const ProxyCACertPath = proxyCACertPath

const loopbackNoProxy = "127.0.0.1,localhost,::1"

// ProxyURL is the local egress proxy URL agents receive as HTTP(S)_PROXY. It
// carries no userinfo: the proxy names the caller from the socket UID.
func ProxyURL() string {
	return fmt.Sprintf("http://127.0.0.1:%d", proxyListenPort)
}

// bobSessionLabel is the bob reporting label (#11273): the per-agent
// bob.session_label (or legacy bob_display_name), falling back to
// governor.bob.session_prefix + agent name. It never alters the functional
// agent identity.
func bobSessionLabel(agent *AgentProcess, prefix string) string {
	if label := strings.TrimSpace(agent.Config.Bob.SessionLabel); label != "" {
		return label
	}
	if label := strings.TrimSpace(agent.Config.BobDisplayName); label != "" {
		return label
	}
	if prefix = strings.TrimSpace(prefix); prefix != "" {
		return prefix + agent.Name
	}
	return ""
}

// bobDisplayName preserves the legacy HIVE_BOB_DISPLAY_NAME value: configured
// label when present, otherwise the agent name.
func bobDisplayName(agent *AgentProcess, prefix string) string {
	if label := bobSessionLabel(agent, prefix); label != "" {
		return label
	}
	return agent.Name
}

func (m *Manager) agentEnvPairs(agent *AgentProcess) []agentEnvPair {
	model := agent.Config.Model
	if agent.ModelOverride != "" {
		model = agent.ModelOverride
	}
	backend := agent.Config.Backend
	if agent.BackendOverride != "" {
		backend = agent.BackendOverride
	}
	displayName := agent.Config.DisplayName
	if displayName == "" {
		displayName = agent.Name
	}
	plainFooter := m.project.PlainTextAgentFooter != nil && m.project.PlainTextAgentFooter()
	vars := []agentEnvPair{
		{"HIVE_AGENT", agent.Name, false},
		{"HIVE_AGENT_DISPLAY_NAME", displayName, false},
		{"HIVE_BACKEND", backend, false},
		{"HIVE_MODEL", model, false},
		{"HIVE_PLAIN_TEXT_AGENT_FOOTER", strconv.FormatBool(plainFooter), false},
	}
	if backend == "opencode" && strings.TrimSpace(model) != "" {
		// The opencode TUI has no --model flag; inline config selects it.
		if cfg, err := json.Marshal(map[string]string{"model": strings.TrimSpace(model)}); err == nil {
			vars = append(vars, agentEnvPair{"OPENCODE_CONFIG_CONTENT", string(cfg), false})
		}
	}
	if backend == "cline" {
		source := os.Getenv("HIVE_CLINE_CONFIG_DIR")
		if source == "" {
			source = filepath.Join(sharedAgentHome, ".cline")
		}
		vars = append(vars, agentEnvPair{"HIVE_CLINE_CONFIG_DIR", source, false})
	}
	if hiveID := os.Getenv("HIVE_ID"); hiveID != "" {
		vars = append(vars, agentEnvPair{"HIVE_ID", hiveID, false})
	}
	vars = append(vars, agentEnvPair{"HIVE_ACMM_LEVEL", fmt.Sprintf("%d", m.project.ACMMLevel), false})

	mode := m.agentMode(agent)
	if agent.Config.Tools != nil {
		if effectiveMode := agent.Config.Tools.EffectiveMode(); effectiveMode != "" {
			vars = append(vars, agentEnvPair{"HIVE_AGENT_MODE", effectiveMode, false})
		} else {
			vars = append(vars, agentEnvPair{"HIVE_AGENT_MODE", mode.String(), false})
		}
	} else {
		vars = append(vars, agentEnvPair{"HIVE_AGENT_MODE", mode.String(), false})
	}
	modeFile := filepath.Join(agentStateDir, ".hive-mode-"+agent.Name)
	if err := writeAgentStateFile(modeFile, []byte(mode.String())); err != nil {
		m.logger.Warn("agentBootstrapEnv: mode file write failed", "file", modeFile, "error", err)
	}
	m.writeAgentCapsFile(agent.Name, m.agentCapabilities(agent))
	// Plain proxy URL without userinfo — Claude Code's native binary fails
	// to open a socket when the URL contains username:password@ (FailedToOpenSocket).
	// Agent identification uses UID-based /proc/net/tcp lookup instead of
	// Proxy-Authorization headers. GIT_TERMINAL_PROMPT=0 prevents git from
	// prompting for proxy credentials.
	proxyURL := ProxyURL()
	vars = append(vars, agentEnvPair{"HTTPS_PROXY", proxyURL, false})
	vars = append(vars, agentEnvPair{"HTTP_PROXY", proxyURL, false})
	// Loopback must never traverse the hive proxy for any backend: an agent
	// polling a local dev server would otherwise get proxy-side dial errors
	// (#14076), and a repo's own tests must see real connection errors
	// instead of the proxy's 502.
	// The credential broker (OMP_AUTH_BROKER_URL) usually sits on a private
	// address the proxy's plain-forward guard refuses, so its host bypasses
	// the proxy too (#15432), as do the hosts of the agent's MCP connections.
	noProxy := agentNoProxy(agent.Config.Connections)
	vars = append(vars, agentEnvPair{"NO_PROXY", noProxy, false})
	vars = append(vars, agentEnvPair{"no_proxy", noProxy, false})
	vars = append(vars, agentEnvPair{"HIVE_PROXY_AGENT", agent.Name, false})
	vars = append(vars, agentEnvPair{"GIT_TERMINAL_PROMPT", "0", false})
	vars = append(vars, agentEnvPair{"NODE_EXTRA_CA_CERTS", proxyCACertPath, false})
	if sha := agentHiveSHA(); sha != "" {
		vars = append(vars, agentEnvPair{"HIVE_SHA", sha, false})
	}
	if advisory := os.Getenv("HIVE_ADVISORY_ISSUE"); advisory != "" {
		vars = append(vars, agentEnvPair{"HIVE_ADVISORY_ISSUE", advisory, false})
	}
	// HIVE_REPO / HIVE_REPOS: the shipped policy templates instruct agents to
	// run `gh issue create --repo "$HIVE_REPO"`, but nothing ever exported it
	// to hosted agents (only the OSS scheduler set a hardcoded "<org>/hive").
	// Root-caused on a live hosted hive (2026-08-20): the sec-check agent saw
	// HIVE_REPO unset, fell back to the git remote of its own workdir, and
	// silently scanned only the primary repo — the other project repos were
	// never touched. Export the primary repo and the full project repo list so
	// templates and agents can target every configured repo.
	if m.project.Org != "" && len(m.project.Repos) != 0 {
		// Both variables are per-agent now (#6204). A repo-scoped agent must
		// not be handed a $HIVE_REPO it may not write to — every shipped
		// template example passes it straight to `gh ... --repo "$HIVE_REPO"` —
		// and $HIVE_REPOS is the list templates iterate as "everything in
		// scope". For an unscoped agent both resolve exactly as before.
		scoped := m.project.ReposFor(agent.Name)
		primary := m.project.PrimaryRepoFor(agent.Name)
		if primary == "" && len(scoped) > 0 {
			primary = scoped[0]
		}
		if primary != "" {
			vars = append(vars, agentEnvPair{"HIVE_REPO", config.QualifyRepo(m.project.Org, primary), false})
		}
		// HIVE_REPOS is the work scope templates iterate: the agent's own repos
		// (#6204) minus any the operator has paused (#6203). HIVE_REPO above is
		// identity, not scope, and keeps naming the agent's primary repo even
		// while it is paused — see ActiveReposFor.
		active := m.project.ActiveReposFor(agent.Name)
		full := make([]string, len(active))
		for i, r := range active {
			full[i] = config.QualifyRepo(m.project.Org, r)
		}
		vars = append(vars, agentEnvPair{"HIVE_REPOS", strings.Join(full, ","), false})
	}
	// GH_HOST: point the gh CLI at the configured forge host for GHE spokes.
	// See ProjectContext.GHHost. The gh wrapper pairs this with
	// GH_ENTERPRISE_TOKEN so the per-agent scoped token authenticates there.
	if m.project.GHHost != "" {
		vars = append(vars, agentEnvPair{"GH_HOST", m.project.GHHost, false})
	}
	// HIVE_NO_GITHUB_FORGE: every repo is on another forge, so this hive mints
	// no GitHub token. The gh wrapper and git credential helper read it to name
	// the forge tools instead of reporting a token-delivery fault (#20222). It
	// only selects the wording of a denial. See ProjectContext.NonGitHubForge.
	if m.project.NonGitHubForge != nil {
		if kind := m.project.NonGitHubForge(); kind != "" {
			vars = append(vars, agentEnvPair{"HIVE_NO_GITHUB_FORGE", kind, false})
		}
	}
	if m.routableBackend(backend) {
		vars = append(vars, agentEnvPair{"ANTHROPIC_API_KEY", "sk-hive-" + agent.Name, false})
		vars = append(vars, agentEnvPair{"ANTHROPIC_BASE_URL", inferenceTranslatorBaseURL, false})
		// Cap the CLI output-token budget at a value every commercial model
		// litellm may front will accept. A prior 128000 (chosen so verbose
		// OSS models would not truncate) exceeds Azure GPT-4o's 16384
		// completion-token cap, so every request 400s with
		// "max_tokens is too large: 128000. This model supports at most
		// 16384 completion tokens". See inferenceMaxOutputTokensDefault.
		// TODO: the gateway 400 body names the model's real cap ("supports
		// at most N completion tokens"); a future enhancement could parse it
		// to auto-adjust per-model instead of using a universal floor.
		vars = append(vars, agentEnvPair{"CLAUDE_CODE_MAX_OUTPUT_TOKENS", strconv.Itoa(inferenceMaxOutputTokensDefault), false})
		// The Claude CLI sends telemetry batches, error reports, and other
		// non-inference traffic to its configured Anthropic host. Routed at
		// an OpenAI-compatible gateway that traffic has nowhere useful to go
		// (the proxy now answers it locally rather than forwarding it — see
		// classifyInferencePath), so switch it off at the source. Only for
		// inference-routed sessions: subscription/Anthropic-direct sessions
		// keep Anthropic's own telemetry.
		for _, v := range inferenceQuietCLIEnv {
			vars = append(vars, agentEnvPair{v, "1", false})
		}
		vars = append(vars, agentEnvPair{claudeAutoModeServerEnv, claudeAutoModeServerOff, false})
	}
	for k, v := range m.claudeContextEnv(agent, backend, model) {
		vars = append(vars, agentEnvPair{k, v, false})
	}
	vars = append(vars, cliMemoryEnvPairs(agent, backend)...)
	if m.copilotAuthToken != "" {
		vars = append(vars, agentEnvPair{copilotTokenEnvVar, m.copilotAuthToken, true})
	}
	// Point the GitHub MCP server at the App installation token so PRs, issue
	// comments, and merges are authored by the App bot ("<slug>[bot]") — NOT by
	// the Copilot login user. COPILOT_GITHUB_TOKEN above stays as the Copilot
	// OAuth token because it authenticates the AI model (a separate concern from
	// GitHub write identity); leaving it untouched keeps the Copilot CLI login
	// working. The Copilot CLI reads GH_TOKEN / GITHUB_TOKEN for GitHub API auth
	// (per its README: GH_TOKEN or GITHUB_TOKEN, in that precedence), so setting
	// GITHUB_TOKEN here makes the built-in GitHub MCP server act as the App bot.
	//
	// Gated on the opt-in flag first (default OFF → no behavior change on any
	// hive that has not explicitly enabled App-bot authorship), then on CanPush():
	// advisory agents are deliberately kept GITHUB_TOKEN-less (see the -u
	// GITHUB_TOKEN strip after the env loop) so they cannot write; only push-
	// capable tiers — the ones that legitimately open/merge PRs — get the App
	// token. m.appAuth != nil means an App is configured. The value is the
	// per-agent tier-SCOPED App token, and refreshAgentTokens re-pushes it hourly
	// so it never goes stale.
	if m.project.AppAuthoredPRs && m.appAuth != nil && agent.UID > 0 && m.agentMode(agent).CanPush() {
		if data, err := os.ReadFile(crux.AgentTokenCachePath(crux.DefaultAgentTokenCacheDir, agent.Name)); err == nil {
			if tok := strings.TrimSpace(string(data)); tok != "" {
				vars = append(vars, agentEnvPair{"GITHUB_TOKEN", tok, true})
			}
		}
	}
	// Linear write credential for ISSUES_ONLY+ agents — see linearEnvPairs.
	// Nil for advisory agents and for hives with no Linear credential, so a
	// GitHub-only hive sees no change.
	vars = append(vars, m.linearEnvPairs(agent)...)
	// CLAUDE_CODE_OAUTH_TOKEN is a LAST RESORT, not the normal delivery path.
	//
	// Claude Code treats this variable as a static bearer token: when it is
	// set the CLI uses it verbatim, never opens ~/.claude/.credentials.json,
	// and therefore never refreshes. Measured in-container (2026-09-01): with
	// the variable set to a bad value and a perfectly good credentials file
	// beside it, the CLI answered "401 OAuth access token is invalid" — there
	// is no fallback to the file.
	//
	// m.claudeAuthToken is a snapshot of the SHORT-LIVED access token, taken
	// once at manager construction and refreshed only by ReloadClaudeToken()
	// after a dashboard login. Injecting it therefore pinned every claude
	// agent to the remaining life of whatever access token happened to be on
	// disk when the container started — Claude access tokens live 8h, so the
	// whole fleet 401'd within a day of every restart and the only recovery
	// hive offered was an operator re-login, once per agent. That is the daily
	// re-authentication treadmill of #5454.
	//
	// It is also unnecessary since per-agent homes (#4619): every agent's
	// ~/.claude is a symlink to the shared /data/home/.claude, so the CLI can
	// read the credential itself — and redeem its refresh grant on start,
	// which is the one thing the env var makes impossible.
	//
	// So inject ONLY when the agent has no credential file it can read. That
	// keeps the variable doing the job it was added for (#c5648bc9: deliver a
	// dashboard-obtained token to an agent that cannot see the file) and stops
	// it overriding a credential that can still refresh itself.
	//
	// An operator-supplied long-lived token (HIVE_CLAUDE_OAUTH_TOKEN, from
	// `claude setup-token`) is the exception: it lasts about a year and never
	// needs a refresh, so pinning it is the point. It is injected whether or
	// not a credentials file is reachable and wins over the dashboard
	// sign-in, which only ever updates claudeAuthToken.
	if m.claudeOperatorToken != "" && backend == "claude" {
		vars = append(vars, agentEnvPair{"CLAUDE_CODE_OAUTH_TOKEN", m.claudeOperatorToken, true})
	} else if m.claudeAuthToken != "" && backend == "claude" && !claudeCredentialReachable(agent, backend) {
		vars = append(vars, agentEnvPair{"CLAUDE_CODE_OAUTH_TOKEN", m.claudeAuthToken, true})
	}
	// bob reads its key from BOBSHELL_API_KEY in 1.x and BOB_API_KEY in 2.x.
	// Secret: true keeps the value off the shell command line (out of `ps`,
	// bash history, and pane scrollback); it reaches the CLI via tmux
	// set-environment only. Gated on the backend so no other CLI's environment
	// carries an IBM credential it has no use for.
	if backend == bobBackend {
		if key := m.bobAPIKey(); key != "" {
			vars = append(vars, agentEnvPair{config.BobAPIKeyEnvVar, key, true})
			vars = append(vars, agentEnvPair{config.BobV2APIKeyEnvVar, key, true})
		}
		// BOBSHELL_DEFAULT_AUTH_TYPE selects API-key auth for bobshell 1.x;
		// without it bob defaults to W3ID SSO and parks at the interactive key
		// prompt forever. bobshell 2.x no longer reads it, but keeping it is
		// harmless for lagging images. Deliberately NOT Secret: the value is
		// the literal non-credential string "api-key", and secret pairs only reach a
		// freshly-created pane shell via tmux set-environment, whereas
		// non-secret pairs are re-applied on EVERY launch through
		// buildEnvPrefix. That asymmetry is exactly what caused the sibling
		// bug fixed in #2228, so the auth type must ride the always-reapplied
		// path or a relaunch into an existing session loses it.
		vars = append(vars, agentEnvPair{config.BobAuthTypeEnvVar, config.BobAuthTypeAPIKey, false})
		label := bobSessionLabel(agent, m.project.BobSessionPrefix)
		if label != "" {
			vars = append(vars, agentEnvPair{"HIVE_BOB_SESSION_LABEL", label, false})
		}
		vars = append(vars, agentEnvPair{"HIVE_BOB_DISPLAY_NAME", bobDisplayName(agent, m.project.BobSessionPrefix), false})
	}
	// pi on a kiro-api-key/* model reads KIRO_API_KEY (hivecommons/hive#22037);
	// see kiroAPIKeyEnvPairs. No other backend or model receives it.
	vars = append(vars, kiroAPIKeyEnvPairs(agent, backend)...)
	// BD_DIR tells the `bd` CLI where to read/write beads. Without this,
	// bd falls back to cwd (/data/agents/<name>) instead of the configured
	// beads_dir (/data/beads/<name>), causing a path mismatch with the
	// dashboard and advisory digest.
	if agent.Config.BeadsDir != "" {
		vars = append(vars, agentEnvPair{"BD_DIR", agent.Config.BeadsDir, false})
	}
	if agent.Config.CavemanMode != "" {
		vars = append(vars, agentEnvPair{"HIVE_CAVEMAN_MODE", agent.Config.CavemanMode, false})
	}
	// Jev typed-decision tool (hivecommons/hive#8939): the skill and
	// `hive jev decide` branch on HIVE_JEV_MODE; the endpoint is the hive's
	// loopback decision server, never the provider. Exported only when on.
	if agent.Config.JevEnabled() {
		vars = append(vars, agentEnvPair{jev.ModeEnvVar, agent.Config.JevMode, false})
		vars = append(vars, agentEnvPair{jev.EndpointEnvVar, jev.DefaultEndpoint, false})
	}
	// Advisor lane (#9722): the turn-end hook (`hive advisor-hook`) reads the
	// hive's loopback advise endpoint from this variable. Exported only when
	// the advisor is on for the agent; it carries no credential — the hive
	// names the caller from the socket UID, exactly like the Jev endpoint.
	if m.advisorEnabledFor(agent.Name) {
		vars = append(vars, agentEnvPair{advisorhook.EndpointEnvVar, advisorhook.DefaultEndpoint, false})
	}
	// Repeat-failure check (#14550): BASH_ENV names the Hive-owned record
	// script and SHELL is forced to bash, only while the check is on and only
	// for backends that run commands in a fresh bash. See
	// repeat_failure_bash_env.go.
	vars = append(vars, m.repeatFailureEnvPairs(agent, backend)...)
	// Export the RESOLVED explain mode, not the raw config value, so an agent's
	// skills and helper scripts see the same answer the kick suffix acted on
	// (including inheritance from the hive-wide default and the off fallback for
	// an invalid value). Always exported, off included, so a script can branch on
	// it without having to re-derive the precedence rules itself.
	vars = append(vars, agentEnvPair{config.ExplainModeEnvVar, resolveExplainMode(agent.Config, m.explainModeDefault()), false})
	vars = append(vars, m.experimentEnvPairs(agent)...)
	// GIT_SSL_CAINFO only — NOT SSL_CERT_FILE (that breaks Copilot API TLS)
	vars = append(vars, agentEnvPair{"GIT_SSL_CAINFO", proxyCACertPath, false})
	if m.agentTokenCacheEnabled(agent) {
		vars = append(vars, agentEnvPair{"HIVE_AGENT_TOKEN_CACHE", crux.AgentTokenCachePath(crux.DefaultAgentTokenCacheDir, agent.Name), false})
	}
	if agent.UID > 0 {
		// Per-UID agents get a per-agent HOME (#4596) — AgentHome is the single
		// source of truth so the auth probe and this export can never diverge.
		vars = append(vars, agentEnvPair{"HOME", AgentHome(agent.Name, agent.UID, backend), false})

		// Per-agent XDG data/state roots (#6238), beneath the per-agent HOME.
		// Every backend CLI keeps its session transcripts, run locks and
		// caches under $XDG_DATA_HOME / $XDG_STATE_HOME; with the legacy
		// shared /data/home/.local those were one contended tree owned by
		// whichever agent wrote first. Exported explicitly (not left to the
		// spec default under $HOME) so the answer cannot depend on how each
		// CLI resolves XDG, and only when HOME itself is per-agent — the
		// HIVE_SHARED_AGENT_HOME=1 escape hatch keeps the legacy layout whole.
		// XDG_CONFIG_HOME is deliberately NOT set: ~/.config stays the shared
		// credential/config bridge (gh hosts.yml, goose config.yaml). See
		// setupAgentXDGDirs, which pre-creates these as the agent's own dirs.
		if xdgHome, ok := perAgentXDGHome(agent.Name, agent.UID, backend); ok {
			vars = append(vars, agentEnvPair{"XDG_DATA_HOME", agentXDGDataHome(xdgHome), false})
			vars = append(vars, agentEnvPair{"XDG_STATE_HOME", agentXDGStateHome(xdgHome), false})
		}

		// Under the per-agent-UID layout the global npm prefix is owned by the
		// image's build user, so the Claude Code CLI's self-updater fails on
		// every launch with "✘ Auto-update failed: no write permission to npm
		// prefix" — a red line in every agent pane for an update the agent must
		// not perform anyway (the CLI version is managed by the image, not by
		// an in-pod npm write). Disabling the updater removes the failure at its
		// source; a per-agent npm prefix would instead let an agent drift off
		// the pinned image version.
		vars = append(vars, agentEnvPair{"DISABLE_AUTOUPDATER", "1", false})

		// Pin the commit identity to the lane at launch (#9478). Per-agent
		// ~/.gitconfig is bridged to one shared file and every agent shares
		// one working tree per repo, so any `git config user.*` write by one
		// agent used to re-attribute every other lane's commits and DCO
		// sign-offs until the next write. GIT_AUTHOR_*/GIT_COMMITTER_* beat
		// every config layer (system, global and repo-local), and
		// `git commit -s` signs off with the committer identity, so author,
		// committer and Signed-off-by all name the lane that did the work.
		botUserID, appBotLogin := int64(0), ""
		if m.project.AppAuthoredPRs && m.project.AppBotUserID != nil && m.agentMode(agent).CanPush() {
			botUserID, appBotLogin = m.project.AppBotUserID(), m.project.AppBotLogin
		}
		if name, email, ok := agentGitIdentity(agent.Name, botUserID, appBotLogin); ok {
			vars = append(vars,
				agentEnvPair{"GIT_AUTHOR_NAME", name, false},
				agentEnvPair{"GIT_AUTHOR_EMAIL", email, false},
				agentEnvPair{"GIT_COMMITTER_NAME", name, false},
				agentEnvPair{"GIT_COMMITTER_EMAIL", email, false},
			)
		}
	}

	// Codex CLI 0.144.1's in-process app-server performs OWNER-gated operations
	// on files under CODEX_HOME (helper-binary "PATH alias" symlinks under
	// tmp/arg0, sqlite state). The shared /data/home/.codex is owned by dev
	// (the entrypoint chowns it group-writable + setgid), which claude/copilot
	// tolerate but Codex does not — every non-owner agent UID fails with
	// "failed to start embedded app server: Operation not permitted (os error 1)".
	// The manager launches the codex binary DIRECTLY (not via agent-launch.sh),
	// so CODEX_HOME must be set here. Give each agent its own dir; codex will
	// NOT create it (it errors "CODEX_HOME ... does not exist"), so it is
	// pre-created AS the agent below in setupCodexHome.
	if backend == codexBackend {
		vars = append(vars, agentEnvPair{"CODEX_HOME", codexHomePath(agent.Name), false})
	}

	// Advisor lane (#9724): Copilot CLI has no hooks launch flag, so hive points
	// COPILOT_HOME at the agent's own hive-provisioned .copilot directory, whose
	// hooks directory carries the advisor's hook file.
	if backend == config.AdvisorCopilotBackend && m.advisorHooksActive(agent, backend) {
		vars = append(vars, agentEnvPair{"COPILOT_HOME", advisorCopilotHome(agent), false})
	}

	for _, conn := range agent.Config.Connections {
		// An mcp connection's token reaches the CLI only as ${VAR} in its
		// --mcp-config header (connectionMCPFlags), so export it as a secret.
		if conn.Type == "mcp" {
			if conn.Auth != nil && conn.Auth.Type == "env" && conn.Auth.EnvVar != "" {
				if tokenVal := os.Getenv(conn.Auth.EnvVar); tokenVal != "" {
					vars = append(vars, agentEnvPair{conn.Auth.EnvVar, tokenVal, true})
				}
			}
			continue
		}
		if conn.Type != "api" {
			continue
		}
		envName := conn.EnvName
		if envName == "" {
			envName = "HIVE_CONN_" + strings.ToUpper(strings.ReplaceAll(conn.Name, "-", "_")) + "_URL"
		}
		vars = append(vars, agentEnvPair{envName, conn.URI, false})
		if conn.Auth != nil && conn.Auth.Type == "env" && conn.Auth.EnvVar != "" {
			if tokenVal := os.Getenv(conn.Auth.EnvVar); tokenVal != "" {
				vars = append(vars, agentEnvPair{conn.Auth.EnvVar, tokenVal, true})
			}
		}
	}

	return vars
}

// experimentEnvPairs exports the experimentation-engine settings to an agent
// carrying the experimenter role, and nothing to any other agent: the
// agent's own engine (config.NousEngineEnv, from its config) and the hive's
// resolved dispatcher and data root (ProjectContext.ExperimentEnv). Keys are
// sorted so the launch command is deterministic.
func (m *Manager) experimentEnvPairs(agent *AgentProcess) []agentEnvPair {
	if agent == nil || !agent.Config.IsExperimenter() {
		return nil
	}
	pairs := []agentEnvPair{{config.NousEngineEnv, agent.Config.ExperimentEngine(), false}}
	keys := make([]string, 0, len(m.project.ExperimentEnv))
	for k := range m.project.ExperimentEnv {
		if k == config.NousEngineEnv {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		pairs = append(pairs, agentEnvPair{k, m.project.ExperimentEnv[k], false})
	}
	return pairs
}
