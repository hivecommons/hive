package proxy

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/agent"
	"github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/crux/egressmark"
	"github.com/hivecommons/hive/crux/inferencehealth"
	"github.com/hivecommons/hive/crux/prosefilter"
	"github.com/hivecommons/hive/crux/upstreamproxy"
)

const (
	proxyListenPort        = 18443
	InferenceTranslatePort = 18444
	modeFilePrefix         = "/tmp/.hive-mode-"
	// capsFilePrefix holds the per-agent ORTHOGONAL capability set (#4492) — the
	// tokens agent.AgentCapabilities.String() writes. Deliberately a SECOND file
	// rather than a richer format in the mode file: bin/gh-wrapper.sh reads
	// /tmp/.hive-mode-<agent> under `set -e` and expects a bare mode string, so
	// changing that content would break every gh call on every hive.
	// A missing or empty file means no capabilities, which is the default.
	capsFilePrefix         = "/tmp/.hive-caps-"
	maxViolationLog        = 1000
	maxGitHubWriteBodyScan = 2 << 20

	// defaultProxyEgressMark and proxyEgressMarkEnv mirror crux/egressmark,
	// the shared home of the SO_MARK self-exemption (also used by the hive's
	// in-cluster Kubernetes API clients). entrypoint.sh remains the single
	// source of truth for the value.
	defaultProxyEgressMark = egressmark.DefaultMark
	proxyEgressMarkEnv     = egressmark.Env
)

// proxyEgressMark returns the fwmark to stamp on the proxy's upstream dials;
// see egressmark.Mark.
func proxyEgressMark() int {
	return egressmark.Mark()
}

// markDialer returns a *net.Dialer whose sockets carry the proxy egress fwmark
// so the forced-egress REDIRECT exempts them. The mark is best-effort: without
// CAP_NET_ADMIN the dial proceeds unmarked (owner-UID exemption on OKE); see
// egressmark.Dialer for the full rationale.
func markDialer(timeout time.Duration) *net.Dialer {
	return egressmark.Dialer(timeout)
}

// CACertPath and caKeyPath are the PVC locations of the persisted MITM CA.
// The certificate is intentionally in /data because agents need to trust it.
// The private key is kept in a dedicated owner-only directory: /data contains
// agent-readable state and must not be treated as a suitable secret directory.
// They are vars rather than consts solely so tests can redirect the CA
// read/write to a temporary directory; production never reassigns them.
var (
	CACertPath = "/data/proxy-ca.pem"
	caKeyPath  = "/data/.hive/proxy-ca-key.pem"
)

// GitHubProxy is an HTTP CONNECT proxy that performs MITM TLS
// inspection on GitHub API traffic and enforces ACMM mode rules.
type GitHubProxy struct {
	graphQLRepos graphQLRepoCache
	// localInferencePaths records CLI telemetry paths already logged once by
	// localInferenceResponse, so per-path DEBUG lines do not repeat.
	localInferencePaths sync.Map
	// timeoutWarnAt holds the last WARN time per throttle key: a fixed timeout
	// message, or connectDialTimeoutWarnKey for every CONNECT dial timeout.
	// Bursts emit one WARN per window (see allowTimeoutWarn); expired entries
	// are pruned on insert and the map is capped as a backstop.
	timeoutWarnMu sync.Mutex
	timeoutWarnAt map[string]time.Time
	listenAddr    string
	caCert        tls.Certificate
	caX509        *x509.Certificate
	logger        *slog.Logger
	// toolResultWorkspaceRoot is where per-agent workspaces live
	// (<root>/<agent>). The inference translator spills oversized tool
	// results into <workspace>/.hive/tool-results so the agent can read the
	// full output on demand (hivecommons/hive#22342). Empty disables the
	// spill and leaves truncation only. Installed once at boot with
	// SetToolResultWorkspaceRoot, so no lock is needed on the read path.
	toolResultWorkspaceRoot string
	// toolResultWarned records agents already warned about a missing
	// workspace (keyed by agent) or a failed spill (keyed by
	// toolResultSpillFailedKey+agent), so the truncate-only fallback logs one
	// line per agent and cause rather than one per request
	// (hivecommons/hive#22885).
	toolResultWarned sync.Map
	// proseFilterOff turns off the agent-write dash filter
	// (outbound_prose.go). Zero means on, so every proxy, test literals
	// included, filters unless the operator set HIVE_AGENT_PROSE_FILTER=false.
	proseFilterOff bool
	// aiAttributionFilterOff turns off removing AI tool attribution
	// (Co-authored-by: Claude and the like, "Generated with" footers) from
	// agent-written PR, issue and comment text (outbound_prose.go,
	// hivecommons/hive#20620). Zero means on; the operator switch is
	// HIVE_AGENT_AI_ATTRIBUTION_FILTER=false, which push_signoff.go reads
	// for pushed lane commits too.
	aiAttributionFilterOff bool
	// commentStamper appends the hive attribution trailer to agent-written
	// comments (outbound_trailer.go, hivecommons/hive#20980).
	commentStamper agentCommentStamperHolder
	// uidMap is read through loadedUIDMap and swapped only by refreshUIDMap
	// under uidMapMu (#18184): agents added at runtime land in uid-map.json
	// after construction. uidMapPath/uidMapInfo are what the refresh compares
	// against; an empty path (no map at boot, or a test literal) never reloads.
	uidMap         *agent.UIDMap
	uidMapMu       sync.RWMutex
	uidMapReloadMu sync.Mutex
	uidMapPath     string
	uidMapInfo     os.FileInfo
	allowedRepos   map[string]bool
	// Reference repos (#18015): study-only repositories outside allowedRepos,
	// read-only by default with a per-entry issues/prs opt-in. Reads to them
	// are forwarded without the hive's credential; writes are gated by
	// referenceRepoRefusal. referenceDefaults caches each repo's default
	// branch for the push guard; referenceLookup is the GET those checks use
	// (nil = defaultReferenceLookup; tests inject one).
	referenceMu       sync.RWMutex
	referenceRepos    map[string]ReferenceRepoPolicy
	referenceDefaults map[string]referenceDefaultBranch
	referenceLookup   referenceLookupFunc
	// graphQLLookup is the GraphQL POST the lane write guard uses to resolve
	// label, ref and repository node ids (nil = defaultGraphQLLookup; tests
	// inject one). See lane_write_guard.go (#19545).
	graphQLLookup graphQLLookupFunc
	// reviewGuard holds the ownership seams for review-thread replies and
	// own-comment deletes on the hive's own PRs (#19096, review_thread.go).
	reviewGuard reviewGuardState
	// reviewQuarantine holds the post-refusal PR write quarantine
	// (#27102, review_thread_quarantine.go): an agent whose review-thread
	// write was refused on a PR may not write to that PR again for a window
	// that outlasts the rest of the kick. Zero value is usable.
	reviewQuarantine reviewRefusalQuarantine

	// repoPaused reports whether a repo ("owner/repo", as ExtractRepo yields it)
	// is under an operator pause (#6203). Guarded because the dashboard can
	// pause a repo while request goroutines are reading it.
	//
	// Enforcement lives HERE rather than in an agent prompt on purpose: a
	// prompt-only pause has already been observed to fail when an agent's model
	// changes, and a run-state the operator relies on must not be advisory.
	pausedMu        sync.RWMutex
	repoPaused      func(repo string) bool
	autoMergeMu     sync.RWMutex
	repoAutoMergeOn func(repo string) bool
	// agentServesRepo reports whether an agent is scoped to a repo (#6204).
	// Guarded because the dashboard can re-scope an agent while request
	// goroutines are reading it.
	//
	// Enforcement lives HERE rather than in an agent prompt on purpose: an
	// out-of-scope agent must be REFUSED, not merely asked not to go. A
	// prompt-level scope has already been observed to fail when an agent's
	// model changes.
	scopeMu         sync.RWMutex
	agentServesRepo func(agent, repo string) bool

	// writeSurfaceEnforced reports whether an agent's lane is under
	// write_surface.enforce (#9772): its direct GitHub writes are refused so
	// the audited relays are its only write path. writeRefusedAudit records
	// each such refusal as agent_write_refused. Both are live and guarded
	// because config can change while request goroutines read them. Nil
	// enforced (the default) refuses nothing.
	writeSurfaceMu       sync.RWMutex
	writeSurfaceEnforced func(agent string) bool
	writeRefusedAudit    func(agent, kind, method, path, repo string)

	// issueListingBlocked reports whether an agent's lane is under
	// read_surface.block_issue_listing (#26696): its requests that enumerate
	// open issues are refused. Nil (the default) refuses nothing. See
	// issue_listing.go.
	issueListingMu      sync.RWMutex
	issueListingBlocked func(agent string) bool

	// prListingBlocked reports whether an agent's lane is under
	// read_surface.block_pr_listing (#27104): its requests that enumerate
	// open pull requests are refused, except the exact lookup
	// hive-baseline-check.sh makes. Nil (the default) refuses nothing. See
	// pr_listing.go.
	prListingMu      sync.RWMutex
	prListingBlocked func(agent string) bool

	// unlistedRepoBlocked reports whether an agent's lane is under
	// read_surface.block_unlisted_repos (#27484), and unlistedRepoListed
	// whether a repository is in project.repos or project.reference_repos:
	// a listed lane's reads of any other repository are refused. Nil
	// blocked (the default) refuses nothing. See unlisted_repo_reads.go.
	unlistedRepoMu      sync.RWMutex
	unlistedRepoBlocked func(agent string) bool
	unlistedRepoListed  func(repo string) bool

	// tunnelEgressAudit is the OBSERVATION-ONLY sink for uninspected egress
	// (hivecommons/hive#21080): one metadata row per tunnelled CONNECT and per
	// plain-HTTP forward. It is always on where a sink is installed; it never
	// refuses, delays or changes a connection, and a failing sink is logged
	// locally only. See tunnel_egress_audit.go.
	tunnelAuditMu     sync.RWMutex
	tunnelEgressAudit TunnelEgressAuditFunc

	// tunnelPolicy is the OPT-IN operator allow/deny policy for uninspected
	// egress (hivecommons/hive#21081). nil (the default, and what an unset
	// network.tunnel_egress block installs) leaves every egress path exactly
	// as it is without it. See tunnel_egress_policy.go.
	tunnelPolicy atomic.Pointer[tunnelEgressPolicy]

	// appBotIdentity returns the App bot's user id and login for the in-pod
	// push sign-off check (#19297): lanes on App-authored hives commit as the
	// bot's noreply address. Nil means lanes only commit as
	// <lane>@HIVE_GIT_BOT_EMAIL_DOMAIN.
	appBotIdentityMu sync.RWMutex
	appBotIdentity   pushAppBotIdentity

	// proxyAdvisoryOK mirrors entrypoint.sh's HIVE_PROXY_ADVISORY_OK — the SAME
	// explicit, operator-set escape hatch that already governs whether a failed
	// forced-egress iptables redirect is fatal. Read once at construction (it
	// is a boot-time deployment choice, not something that changes mid-process).
	// See identifyAgentFromReq/identifyAgentFromConn (N7, #3841): it gates
	// whether the proxy may EVER trust the self-asserted Proxy-Authorization
	// header as an agent's identity.
	proxyAdvisoryOK bool

	// allowPrivateForward snapshots HIVE_PROXY_ALLOW_PRIVATE_FORWARD at
	// construction (a boot-time deployment choice like proxyAdvisoryOK). The
	// zero value keeps the destination guard ON: non-routable destinations
	// (loopback, link-local/metadata, RFC 1918, CGNAT, multicast) are refused
	// on the plain-HTTP forward path and on uninspected CONNECT/transparent
	// tunnels. See plain_forward_guard.go.
	allowPrivateForward bool

	// injectGHAuth snapshots config.ProxyInjectGHAuth() at construction (#1861,
	// opt-in, default off — a boot-time deployment choice like proxyAdvisoryOK).
	// When true, the proxy is the ONLY holder of usable GitHub credentials on
	// the request path: every MITM'd request has any agent-supplied
	// Authorization header STRIPPED and the identified agent's hub-held scoped
	// token injected in its place (see rewriteGitHubAuth). Agents hold only an
	// inert placeholder, so a prompt-injected agent has nothing worth
	// exfiltrating.
	injectGHAuth bool

	// laneGitHubTunnel snapshots HIVE_PROXY_LANE_GITHUB_TUNNEL at
	// construction. Off (the default), github.com traffic from any caller but
	// the hive itself that would be tunneled goes through relayLanePushGuarded
	// so the person's-PR rule reads its pushes (#20637), and a tunneled
	// CONNECT to :443 has its ClientHello read first (#20837). On, both are
	// tunneled unread again; the proxy warns at boot.
	laneGitHubTunnel bool

	// agentTokenSource resolves an identified agent name to that agent's
	// hub-held tier-scoped token (github.AgentProxyToken, wired in main). It is
	// a func, not an import, to keep pkg/proxy decoupled from pkg/github's
	// minting machinery — the proxy consumes tokens the existing #3967 lane
	// already maintains; it never mints. May be nil (injection then never adds
	// a header, and stripped requests proceed unauthenticated — fail loud at
	// GitHub, never fall back to a shared token).
	agentTokenSource func(agentName string) (string, bool)

	mu         sync.RWMutex
	violations map[string]int // agent name -> blocked request count
	// blockedSeen holds the agent|method|path keys already logged at WARN so
	// a repeated refusal logs once and then at Debug. Bounded by maxViolationLog.
	blockedSeen map[string]struct{}

	writes writeCounters

	certMu    sync.RWMutex
	certCache map[string]cachedCert

	inference           *inferenceRouter
	inferenceActivityMu sync.RWMutex
	inferenceActivity   map[string]time.Time

	// entitlements caches the per-key entitled model set for LiteLLM
	// gateways (keyed by endpoint), learned from a key-info probe or a
	// "team not allowed" 403 body, so the dashboard can offer only usable
	// models.
	entitlements *entitlementStore

	// inferenceAuth tracks CONSECUTIVE inference-backend auth failures (a stale
	// gateway key returning 401 on every call) so the spoke can surface a hive
	// that is silently 401'ing as a health signal instead of merely looking
	// quiet. It latches only after inferenceAuthFailureThreshold failures and
	// clears on the next success (self-heal). Never nil after NewGitHubProxy.
	inferenceAuth *inferenceAuthState
	// inferenceLastErrors holds the most recent inference error text returned
	// to each agent so the dashboard can show it in full while Claude Code is
	// still retrying (#11761). Never nil after NewGitHubProxy.
	inferenceLastErrors *inferenceLastErrorState
	// inferenceBudget tracks PROVIDER spending-limit refusals (a LiteLLM key
	// past its daily dollar cap, a project out of quota). Distinct from
	// inferenceAuth (a rejected key) and from the hive's own token budget in
	// pkg/governor (denominated in tokens, blind to what the gateway charges).
	// See inference_budget.go (kubestellar/hive#4294).
	inferenceBudget *inferenceBudgetState
	// gatewayHealth tracks the current failing precondition per inference gateway.
	gatewayHealth *inferencehealth.Store

	// tokenSink records per-agent token usage for bare-mode inference
	// agents, whose usage the file-scanning token collector cannot see
	// otherwise. May be nil; the host installs it with SetTokenSink.
	tokenSink UsageSink

	// wireLedger receives one metadata-only usage row per inference request
	// (ADR-0027 P1, hive#21093). It is additive to tokenSink and changes no
	// total. May be nil (the default); the host installs it with
	// SetWireUsageLedger when the operator enables the knob.
	wireLedger WireUsageLedger

	// restAccounting receives one record per relayed GitHub REST response
	// and supplies the shared core-bucket snapshot; nil until the host
	// installs it with SetGitHubRESTAccounting.
	restAccounting GitHubRESTAccounting

	// responseBodyTaint observes the relayed body of an untrusted GitHub read
	// (issue, pull, comment) so the host can taint the consuming session
	// (#24004). nil until the host installs it with SetResponseBodyTaint; the
	// observation never changes, delays or blocks the response.
	responseBodyTaint ResponseBodyTaint

	githubBudget          *agentGitHubBudget
	githubBudgetCap       func(agentName string) int
	githubBudgetKey       func(agentName string) string
	githubReserveFloor    func() int
	githubReserveSnapshot func() (remaining int, reset time.Time, ok bool)
	githubBudgetNudge     func(agentName, message string)

	// copilotDial, when set, overrides how the Copilot-sniff MITM path dials the
	// upstream Copilot host (default: tls.Dial to host:443). It exists solely as
	// a test seam so the CONNECT handler can be driven against a local fake
	// upstream; production leaves it nil.
	copilotDial func(host string) (net.Conn, error)

	// tunnelDial, when set, overrides how a non-inspected transparent tunnel
	// dials its upstream (the raw TCP leg that carries the agent's ClientHello
	// verbatim). Tests substitute a pipe so the tunnel path is exercised
	// without network access.
	tunnelDial func(host string) (net.Conn, error)

	// connectTunnelDial and interceptDial, when set, override the raw leg of a
	// CONNECT tunnel (openTunnelUpstream) and the TLS leg of an intercepted
	// CONNECT (interceptConnect) or transparent MITM (handleTransparentTLS).
	// Test seams only; production leaves them nil.
	connectTunnelDial func(hostport string) (net.Conn, error)
	interceptDial     func(hostport, serverName string, timeout time.Duration) (net.Conn, error)

	// upstream, when set, names the hosts whose upstream leg is chained
	// through a corporate HTTP forward proxy (SetUpstreamProxy). nil keeps
	// every upstream dial direct.
	upstream *upstreamproxy.Selector

	// gheRoots contains only host-specific bundles that passed boot validation.
	gheMu    sync.RWMutex
	gheRoots map[string]*x509.CertPool
	// gheTrust tracks every registered GHE host that has a CA bundle; a host
	// not validated here is denied to guarded callers (gheRefusal).
	gheTrust map[string]*gheHostTrust
	gheWG    sync.WaitGroup
	// gheAfter is the retry timer; tests replace it. nil means time.After.
	gheAfter func(time.Duration) <-chan time.Time

	canariesEnabled  bool
	canaryFailClosed bool
	canaryRegistry   CanaryScanner
	canaryLeakFunc   func(crux.CanaryLeak)

	// linearCredential resolves the hive's CURRENT Linear write credential
	// for injection into agent requests to api.linear.app — see
	// injectLinearCredential. nil (the default) leaves agent requests
	// carrying whatever credential the agent supplied.
	linearCredential func() agent.LinearCredential

	// bodyStallTimeout, when > 0, overrides the package-level
	// responseBodyStallTimeout for this proxy instance. This test seam
	// allows tests to adjust the stall bound per-proxy without mutating shared state.
	bodyStallTimeout time.Duration
}

// NewGitHubProxy creates a proxy with a self-signed CA for MITM.
// The org and repos parameters define which repositories are allowed for
// write operations. Repos should be bare names (e.g. "console"); the org
// is prepended to form "org/repo" keys.
func NewGitHubProxy(logger *slog.Logger, org string, repos []string) (*GitHubProxy, error) {
	caCert, caX509, err := loadOrGenerateCA(logger)
	if err != nil {
		return nil, fmt.Errorf("CA setup: %w", err)
	}
	return newGitHubProxyWithCA(caCert, caX509, logger, org, repos), nil
}

// NewGitHubProxyEphemeral is NewGitHubProxy with a freshly generated CA that
// is never written to disk. It exists so cmd/hive boot tests can construct a
// real proxy (routes, providers, sinks) on a host without /data; nothing in
// production calls it.
func NewGitHubProxyEphemeral(logger *slog.Logger, org string, repos []string) (*GitHubProxy, error) {
	caCert, caX509, err := generateCA()
	if err != nil {
		return nil, fmt.Errorf("CA setup: %w", err)
	}
	return newGitHubProxyWithCA(caCert, caX509, logger, org, repos), nil
}

func newGitHubProxyWithCA(caCert tls.Certificate, caX509 *x509.Certificate, logger *slog.Logger, org string, repos []string) *GitHubProxy {
	var uidMap *agent.UIDMap
	var uidMapPath string
	var uidMapInfo os.FileInfo
	// Stat before load: a write landing in between leaves an older stamp, so
	// the next lookup miss reloads rather than missing the change.
	statInfo, _ := os.Stat(agent.UIDMapPath)
	if loaded, loadErr := agent.LoadUIDMap(agent.UIDMapPath); loadErr == nil {
		uidMap = loaded
		uidMapPath, uidMapInfo = agent.UIDMapPath, statInfo
		logger.Info("proxy loaded UID map", "agents", len(uidMap.Agents), "iptables", uidMap.IptablesActive)
	}

	// N7 (#3841): the same explicit opt-in entrypoint.sh already requires for a
	// degraded forced-egress gate. See proxyAdvisoryOK's doc comment.
	advisoryOK := strings.TrimSpace(os.Getenv("HIVE_PROXY_ADVISORY_OK")) == "true"
	if uidMap == nil {
		if advisoryOK {
			logger.Warn("proxy: no UID map — agent identity falls back to the self-asserted Proxy-Authorization header (HIVE_PROXY_ADVISORY_OK=true)")
		} else {
			logger.Warn("proxy: no UID map — agents will be treated as unidentified (ADVISORY, writes blocked) rather than trusting a self-asserted identity; set HIVE_PROXY_ADVISORY_OK=true to accept the header instead (N7, #3841)")
		}
	}

	allowed := make(map[string]bool, len(repos))
	for _, repo := range repos {
		key := org + "/" + repo
		allowed[key] = true
	}

	// #1861: snapshot the injection flag once, mirroring advisoryOK above.
	injectGHAuth := config.ProxyInjectGHAuth()
	if injectGHAuth {
		logger.Info("proxy GitHub credential injection enabled — agent-supplied Authorization headers are stripped and hub-held scoped tokens injected per identified agent (#1861)",
			"env", config.ProxyInjectGHAuthEnv)
	}

	laneGitHubTunnel := laneGitHubTunnelEnabled()
	if laneGitHubTunnel {
		logger.Warn("proxy: github.com is TUNNELED for lanes and unidentified callers, and CONNECTs by IP literal or alias are tunneled without reading their ClientHello, so the person's-PR rule cannot see those pushes on pods without credential injection (#20637, #20837); unset the variable to restore the push guard",
			"env", laneGitHubTunnelEnv)
	}

	// Plain-HTTP forward guard: on by default, lifted only by an explicit
	// operator opt-in, and announced when lifted so the log says the proxy may
	// dial the private estate on an agent's behalf.
	allowPrivateForward := plainForwardAllowPrivate()
	if allowPrivateForward {
		logger.Warn("proxy: plain-HTTP forwards and uninspected tunnels to non-routable destinations are ALLOWED — agents can reach loopback, link-local (cloud metadata) and private-network services through this proxy",
			"env", plainForwardAllowPrivateEnv)
	}

	p := &GitHubProxy{
		listenAddr:             fmt.Sprintf("127.0.0.1:%d", proxyListenPort),
		caCert:                 caCert,
		caX509:                 caX509,
		logger:                 logger,
		uidMap:                 uidMap,
		uidMapPath:             uidMapPath,
		uidMapInfo:             uidMapInfo,
		proxyAdvisoryOK:        advisoryOK,
		allowPrivateForward:    allowPrivateForward,
		injectGHAuth:           injectGHAuth,
		laneGitHubTunnel:       laneGitHubTunnel,
		proseFilterOff:         !prosefilter.AgentWritesEnabled(),
		aiAttributionFilterOff: !prosefilter.AIAttributionEnabled(),
		allowedRepos:           allowed,
		violations:             make(map[string]int),
		certCache:              make(map[string]cachedCert),
		inference:              newInferenceRouter(),
		entitlements:           newEntitlementStore(),
		inferenceAuth:          &inferenceAuthState{},
		inferenceLastErrors:    newInferenceLastErrorState(),
		inferenceBudget:        &inferenceBudgetState{},
		gatewayHealth:          inferencehealth.NewStore(),
		githubBudget:           newAgentGitHubBudget(time.Now),
		githubBudgetCap:        func(string) int { return config.DefaultAgentsGitHubAPIHourlyCap },
		githubReserveFloor:     func() int { return config.DefaultGitHubAgentReserveFloor },
	}

	// Pre-warm cert cache for known GitHub hosts to avoid startup burst.
	githubHostsMu.RLock()
	for host := range githubHosts {
		if cert, err := p.forgeCert(host); err == nil {
			_ = cert
			logger.Info("pre-warmed cert cache", "host", host)
		}
	}
	githubHostsMu.RUnlock()

	return p
}

// ListenAddr returns the proxy listen address.
func (p *GitHubProxy) ListenAddr() string { return p.listenAddr }

func newBufferedConn(c net.Conn) *bufio.Reader {
	return bufio.NewReader(c)
}

func newBufferedReader(c net.Conn) *bufio.Reader {
	return bufio.NewReader(c)
}

// inferenceErrorEnvelope is the Anthropic-style error document the proxy returns
// to a CLI. Its members are JSON strings, so the whole document is
// json.Marshal's output and nothing textual is ever spliced in by hand: a
// message that carries a quote, a backslash (`\|` in a grep pattern), a control
// byte, a lone trailing backslash or invalid UTF-8 cannot turn the body into an
// unparseable document. A hand-built `"message":"%s"` emitted exactly that and
// broke every strict parser, the dashboard's own JSON.parse included.
type inferenceErrorEnvelope struct {
	Type  string                     `json:"type"`
	Error inferenceErrorEnvelopeData `json:"error"`
}

type inferenceErrorEnvelopeData struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

// inferenceErrorJSON marshals one inference error envelope. It is the only
// builder for these bodies; callers pass text, never a pre-escaped fragment.
func inferenceErrorJSON(errorType, message string) []byte {
	if errorType == "" {
		errorType = "api_error"
	}
	body, err := json.Marshal(inferenceErrorEnvelope{
		Type:  "error",
		Error: inferenceErrorEnvelopeData{Type: errorType, Message: message},
	})
	if err != nil {
		// A struct of strings cannot fail to marshal; keep the fallback so a
		// future field type cannot turn this into a non-JSON body.
		return []byte(`{"type":"error","error":{"type":"api_error","message":"error encoding response"}}`)
	}
	return body
}

func (p *GitHubProxy) writeHTTPError(conn net.Conn, status int, msg string) {
	body := inferenceErrorJSON("api_error", msg)
	resp := &http.Response{
		StatusCode: status,
		ProtoMajor: 1,
		ProtoMinor: 1,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		// Set ContentLength explicitly: Response.Write only infers it for the
		// unwrapped reader types, and a NopCloser-wrapped reader would leave the
		// response length-framed only by EOF, which a CLI on a CONNECT tunnel
		// cannot see. Without it the body has no terminator short of close.
		ContentLength: int64(len(body)),
		Body:          io.NopCloser(bytes.NewReader(body)),
	}
	_ = resp.Write(conn)
}

func truncateBytes(b []byte, max int) string {
	if len(b) <= max {
		return string(b)
	}
	return string(b[:max]) + "..."
}

// jsonEscape escapes a string for safe interpolation into a JSON string
// literal (upstream error bodies can contain quotes/backslashes/newlines that
// would otherwise corrupt the hand-built error envelope).
func jsonEscape(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		return ""
	}
	// Marshal wraps the value in quotes; strip them since the caller supplies
	// its own surrounding quotes in the format string.
	return string(b[1 : len(b)-1])
}
