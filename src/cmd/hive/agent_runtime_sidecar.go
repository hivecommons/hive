package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/agentmode"
	"github.com/hivecommons/hive/crux/api"
	"github.com/hivecommons/hive/crux/api/callback"
	"github.com/hivecommons/hive/crux/effects"
	"github.com/hivecommons/hive/crux/pushbroker"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/cruxhost"
	"github.com/hivecommons/hive/pkg/fleetreport"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/ioscan"
	"github.com/hivecommons/hive/pkg/tokens"
)

// eventObservable is the sidecar client's event subscription
// (crux/api/client.Runtime.SetEventObserver): every event on the runtime's
// /v1/events stream, including the crux.Host observer events the server
// relays (#14138 stage 3).
type eventObservable interface {
	SetEventObserver(fn func(api.Event))
}

// sidecarHost adapts the sidecar runtime client to hostedRuntime so the boot
// sequence is the same in both modes. The Host observers are real: they are
// fed from the event stream. The capability setters are no-ops because the
// runtime reaches those capabilities through the hive callback endpoint
// (cruxhost over callback.Listen, started by bootAgents). The policy setters
// the callback carries (#14138 stage 4) record their value here and the
// endpoint serves it as the GET /v1/policy snapshot the runtime polls; the
// inference routes, mutation boundary, mint issuer and Bob resolvers are
// stored and served by their own callback families. Only the span starter
// is in-process-only, logged once.
type sidecarHost struct {
	crux.Runtime
	logger *slog.Logger

	mu           sync.Mutex
	installed    bool
	kickOutcome  func(agentName string, outcome crux.KickOutcome)
	pause        func(crux.PauseTransitionEvent)
	relaunch     func(agentName string)
	persistPause func(name string, paused bool)
	prompt       func(agent, trigger, prompt string)
	sandboxAudit func(agent, action, detail string)
	audit        crux.AuditSink
	conditions   crux.ConditionReporter
	noted        map[string]bool

	// Policy setter values, served to the runtime by policy().
	buildInfo     func() (string, string)
	gatewayCheck  func(string) bool
	explainMode   func() string
	autoMerge     func(string) bool
	kickLogSource func() string
	sandboxConfig *config.AgentSandboxConfig
	deadOwner     *bool

	// Call-shaped setters, served to the runtime by the inference-route and
	// effect callback families (#14138 stage 4).
	setRoute   func(agentName, backend, model string)
	clearRoute func(agentName string)
	mutation   effects.Boundary
	// Credential writers served over the callback (#14138 stage 4): the
	// mint issuer behind POST /v1/tokens/mint and the Bob resolvers behind
	// GET /v1/bob/credential. App tokens need no field: the callback's
	// token family mints them from b.appAuth directly.
	mint         crux.AgentMintIssuer
	bobKey       func() string
	bobKeySource func() string
	// knowledge is the mid-task adviser chain boot installed
	// (hivecommons/hive#17157). It is held, not served: POST
	// /v1/knowledge/advise answers from it only while
	// knowledge.sidecar_advise is on, and the setter changes nothing else.
	knowledge crux.KnowledgeAdviser
}

var _ hostedRuntime = (*sidecarHost)(nil)

func newSidecarHost(rt crux.Runtime, logger *slog.Logger) *sidecarHost {
	if logger == nil {
		logger = slog.Default()
	}
	return &sidecarHost{Runtime: rt, logger: logger, noted: map[string]bool{}}
}

// setLogger replaces the construction-time logger with the boot's.
func (h *sidecarHost) setLogger(l *slog.Logger) {
	if l == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.logger = l
}

// GetStatusFast answers over the wire and then translates the server's
// not-found into the runtime's own error, so a caller asking whether an
// agent exists (the claim liveness reaper's errors.Is(crux.ErrAgentNotFound))
// gets the same verdict in sidecar mode as in-process. The server 404s only
// a lookup the runtime positively answered "no such agent"; a busy manager
// or an unreachable server answers 503 and passes through untouched —
// unknown stays unknown, never "gone".
func (h *sidecarHost) GetStatusFast(name string) (*crux.Process, error) {
	p, err := h.Runtime.GetStatusFast(name)
	if err != nil && api.IsNotFound(err) {
		return nil, crux.AgentNotFoundError{Name: name}
	}
	return p, err
}

// SendKickWithContext looks through the interface embedding: the host holds
// the runtime as the crux.Runtime interface, so Go promotes only that
// interface's methods and the client's context-aware kick
// (crux.ContextKicker) is invisible to crux.SendKickWithContext's assertion —
// every hive kick call site (governor, mention, hooks, CI failure, release
// feed) would silently fall back to the context-less SendKickWithSource and
// the POST would carry no traceparent (#28931). The supervision probe looks
// through the same wrapper (agent_runtime_supervise.go); a wrapped runtime
// without the method keeps the context-less fallback.
func (h *sidecarHost) SendKickWithContext(ctx context.Context, name string, message string, source string) error {
	return crux.SendKickWithContext(ctx, h.Runtime, name, message, source)
}

// ---- observers: fed from the event stream ----

// install subscribes to the event stream once, on the first observer.
func (h *sidecarHost) install() {
	if h.installed {
		return
	}
	src, ok := h.Runtime.(eventObservable)
	if !ok {
		h.logger.Warn("sidecar runtime has no event stream; host observers will not fire", "runtime", typeName(h.Runtime))
		h.installed = true
		return
	}
	h.installed = true
	src.SetEventObserver(h.dispatch)
}

func (h *sidecarHost) dispatch(ev api.Event) {
	h.mu.Lock()
	kick, pause, relaunch, persist, prompt, sandbox, audit, conds := h.kickOutcome, h.pause, h.relaunch, h.persistPause, h.prompt, h.sandboxAudit, h.audit, h.conditions
	h.mu.Unlock()
	decode := func(v any) bool {
		if err := json.Unmarshal(ev.Data, v); err != nil {
			h.logger.Warn("sidecar runtime: undecodable host event", "type", ev.Type, "agent", ev.Agent, "error", err)
			return false
		}
		return true
	}
	switch ev.Type {
	case api.EventKickOutcome:
		var o api.KickOutcome
		if kick != nil && decode(&o) {
			kick(ev.Agent, crux.KickOutcome{Kind: o.Kind, Reason: o.Reason, At: o.At, KickAt: o.KickAt, Tail: o.Tail})
		}
	case api.EventPauseTransition:
		var p api.PauseTransition
		if pause != nil && decode(&p) {
			// The payload carries the agent; an older server names it only on
			// the event envelope.
			agent := p.Agent
			if agent == "" {
				agent = ev.Agent
			}
			pause(crux.PauseTransitionEvent{
				Agent: agent, Paused: p.Paused, Trigger: p.Trigger, Reason: p.Reason, By: p.By, At: p.At,
				Causation: crux.PauseCausation{Depth: p.Causation.Depth, HookName: p.Causation.HookName, OriginTransition: p.Causation.OriginTransition},
			})
		}
	case api.EventRelaunch:
		if relaunch != nil {
			relaunch(ev.Agent)
		}
	case api.EventPausePersist:
		var p api.PausePersist
		if persist != nil && decode(&p) {
			persist(ev.Agent, p.Paused)
		}
	case api.EventPrompt:
		var p api.Prompt
		if prompt != nil && decode(&p) {
			prompt(ev.Agent, p.Trigger, p.Prompt)
		}
	case api.EventSandboxAudit:
		var a api.SandboxAudit
		if sandbox != nil && decode(&a) {
			sandbox(ev.Agent, a.Action, a.Detail)
		}
	case api.EventAudit:
		var a api.Audit
		if audit != nil && decode(&a) {
			audit.Record(a.Actor, a.Action, ev.Agent, a.Fields)
		}
	case api.EventCondition:
		var c api.ConditionEvent
		if conds != nil && decode(&c) {
			if c.Action == api.ConditionClear {
				conds.Clear(c.Class, c.Key)
			} else {
				conds.Observe(c.Class, c.Key, c.Message, c.Diagnostics)
			}
		}
	}
}

func (h *sidecarHost) SetKickOutcomeObserver(fn func(agentName string, outcome crux.KickOutcome)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.kickOutcome = fn
	h.install()
}

func (h *sidecarHost) SetPauseTransitionObserver(fn func(crux.PauseTransitionEvent)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pause = fn
	h.install()
}

func (h *sidecarHost) SetRelaunchObserver(fn func(agentName string)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.relaunch = fn
	h.install()
}

func (h *sidecarHost) SetPersistPauseCallback(fn func(name string, paused bool)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.persistPause = fn
	h.install()
}

func (h *sidecarHost) SetRecordPromptCallback(fn func(agent, trigger, prompt string)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.prompt = fn
	h.install()
}

func (h *sidecarHost) SetSandboxAuditCallback(fn func(agent, action, detail string)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sandboxAudit = fn
	h.install()
}

func (h *sidecarHost) SetAuditSink(sink crux.AuditSink) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.audit = sink
	h.install()
}

func (h *sidecarHost) SetConditionReporter(r crux.ConditionReporter) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.conditions = r
	h.install()
}

// ---- capabilities: served to the runtime over the hive callback ----

// SetAppAuth needs no storage: the sidecar's App token writer mints over
// POST /v1/tokens, whose scoper is hive's AppAuth itself. The mint issuer
// and Bob resolvers are stored and served by the agent_mint and bob
// callback families.
func (h *sidecarHost) SetAppAuth(crux.AppTokenMinter) { h.callbackCarried("SetAppAuth") }
func (h *sidecarHost) SetAgentMint(issuer crux.AgentMintIssuer) {
	h.setPolicy("SetAgentMint", func() { h.mint = issuer })
}
func (h *sidecarHost) SetBobAPIKeyResolver(fn func() string) {
	h.setPolicy("SetBobAPIKeyResolver", func() { h.bobKey = fn })
}
func (h *sidecarHost) SetBobKeySourceResolver(fn func() string) {
	h.setPolicy("SetBobKeySourceResolver", func() { h.bobKeySource = fn })
}

// Enabled and MintAgentToken are cruxhost.AgentMintIssuer over the stored
// issuer: mint off (or never set, as in-process when the mint is not
// configured) is an empty token.
func (h *sidecarHost) Enabled() bool {
	h.mu.Lock()
	m := h.mint
	h.mu.Unlock()
	return m != nil && m.Enabled()
}

func (h *sidecarHost) MintAgentToken(agentName string, tier agentmode.TokenTier) (string, error) {
	h.mu.Lock()
	m := h.mint
	h.mu.Unlock()
	if m == nil || !m.Enabled() {
		return "", nil
	}
	return m.MintAgentToken(agentName, tier)
}

// bobCredential is cruxhost.BobResolver over the stored resolvers.
func (h *sidecarHost) bobCredential() (apiKey, source string) {
	h.mu.Lock()
	key, src := h.bobKey, h.bobKeySource
	h.mu.Unlock()
	if key != nil {
		apiKey = key()
	}
	if src != nil {
		source = src()
	}
	return apiKey, source
}
func (h *sidecarHost) SetLinearCredentialResolver(func() crux.LinearCredential) {
	h.callbackCarried("SetLinearCredentialResolver")
}
func (h *sidecarHost) SetSandboxPushMinter(pushbroker.TokenMinter) {
	h.callbackCarried("SetSandboxPushMinter")
}
func (h *sidecarHost) SetSandboxPRClient(crux.PRCreator) { h.callbackCarried("SetSandboxPRClient") }

// ---- policy: carried to the runtime as the callback's policy snapshot ----

func (h *sidecarHost) SetBuildInfo(fn func() (string, string)) {
	h.setPolicy("SetBuildInfo", func() { h.buildInfo = fn })
}
func (h *sidecarHost) SetGatewayBackendChecker(fn func(string) bool) {
	h.setPolicy("SetGatewayBackendChecker", func() { h.gatewayCheck = fn })
}
func (h *sidecarHost) SetExplainModeDefaultResolver(fn func() string) {
	h.setPolicy("SetExplainModeDefaultResolver", func() { h.explainMode = fn })
}
func (h *sidecarHost) SetAdvisorEnabledResolver(func(string) bool) {
	h.inProcessOnly("SetAdvisorEnabledResolver")
}
func (h *sidecarHost) SetAdvisorRolesResolver(func() map[string]config.ModelRole) {
	h.inProcessOnly("SetAdvisorRolesResolver")
}
func (h *sidecarHost) SetRepeatFailureEnabledResolver(func() bool) {
	h.inProcessOnly("SetRepeatFailureEnabledResolver")
}
func (h *sidecarHost) SetRepeatFailureConfigResolver(func() *config.RepeatFailureConfig) {
	h.inProcessOnly("SetRepeatFailureConfigResolver")
}
func (h *sidecarHost) SetInferenceEndpointChecker(func(string) error) {
	h.inProcessOnly("SetInferenceEndpointChecker")
}
func (h *sidecarHost) SetRepoAutoMergeEnabledResolver(fn func(string) bool) {
	h.setPolicy("SetRepoAutoMergeEnabledResolver", func() { h.autoMerge = fn })
}
func (h *sidecarHost) SetKickLogSourceResolver(fn func() string) {
	h.setPolicy("SetKickLogSourceResolver", func() { h.kickLogSource = fn })
}
func (h *sidecarHost) SetSandboxConfig(cfg config.AgentSandboxConfig) {
	h.setPolicy("SetSandboxConfig", func() { h.sandboxConfig = &cfg })
}
func (h *sidecarHost) SetDeadSessionRecoveryOwner(ownedElsewhere bool) {
	h.setPolicy("SetDeadSessionRecoveryOwner", func() { h.deadOwner = &ownedElsewhere })
}

// The inference routes configure hive's proxy: the sidecar manager pushes
// each agent's route over PUT/DELETE /v1/inference/routes/{agent} and the
// stored closures land it in the proxy. The mutation boundary is reached
// two-phase over POST /v1/effects; hive's journaling boundary runs here.
func (h *sidecarHost) SetInferenceCallbacks(setRoute func(agentName, backend, model string), clearRoute func(agentName string)) {
	h.setPolicy("SetInferenceCallbacks", func() { h.setRoute, h.clearRoute = setRoute, clearRoute })
}

func (h *sidecarHost) SetSandboxMutationBoundary(boundary effects.Boundary) {
	h.setPolicy("SetSandboxMutationBoundary", func() { h.mutation = boundary })
}

// SetSpanStarter is in-process-only: a span is a Go value wrapping a call
// in the same address space. The sidecar's manager starts its spans on the
// OpenTelemetry global tracer (a no-op without an exporter configured in
// the runtime's own process); trajectory events do not depend on it.
func (h *sidecarHost) SetSpanStarter(crux.SpanStarter) { h.inProcessOnly("SetSpanStarter") }

// SetKnowledgeAdviser holds the adviser chain for the hive callback's
// POST /v1/knowledge/advise (hivecommons/hive#17157). The adviser searches the
// knowledge store that lives in the hive process, so the sidecar runtime sends
// the scope across and gets advice lines back; it never holds the chain. The
// route is off unless knowledge.sidecar_advise is set (default false), so with
// the knob off this changes nothing and a sidecar runtime runs without the
// mid-task advisor exactly as before.
func (h *sidecarHost) SetKnowledgeAdviser(adviser crux.KnowledgeAdviser) {
	h.mu.Lock()
	h.knowledge = adviser
	h.mu.Unlock()
	h.callbackCarried("SetKnowledgeAdviser")
}

// knowledgeAdviser is the chain SetKnowledgeAdviser installed, nil before
// boot has.
func (h *sidecarHost) knowledgeAdviser() crux.KnowledgeAdviser {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.knowledge
}

// SetSandboxGitHubReadRelay is in-process-only (#18865): the relay holds the
// read credential and Enroll is a Go call into hive's proxy, so neither
// crosses into a sidecar runtime. A sidecar runtime's Job kicks run without
// the relay and read GitHub as they did before.
func (h *sidecarHost) SetSandboxGitHubReadRelay(crux.SandboxGitHubReadRelay, []string) {
	h.inProcessOnly("SetSandboxGitHubReadRelay")
}

// SetSandboxInferenceRelay is in-process-only (#19619) for the same reason:
// Enroll is a Go call into hive's proxy. A sidecar runtime's Job kicks reach
// inference as they did before the listener existed.
func (h *sidecarHost) SetSandboxInferenceRelay(crux.SandboxInferenceRelay) {
	h.inProcessOnly("SetSandboxInferenceRelay")
}

// SetInferenceRoute and ClearInferenceRoute are cruxhost.InferenceRouter:
// the callback's end of SetInferenceCallbacks. A route that arrives before
// boot has installed the closures is dropped and logged; the runtime's
// periodic resync pushes it again.
func (h *sidecarHost) SetInferenceRoute(agentName, backend, model string) {
	h.mu.Lock()
	fn := h.setRoute
	h.mu.Unlock()
	if fn == nil {
		h.logger.Warn("sidecar runtime: inference route arrived before the proxy callbacks were installed", "agent", agentName)
		return
	}
	fn(agentName, backend, model)
}

func (h *sidecarHost) ClearInferenceRoute(agentName string) {
	h.mu.Lock()
	fn := h.clearRoute
	h.mu.Unlock()
	if fn != nil {
		fn(agentName)
	}
}

// Execute is effects.Boundary: hive's journaling boundary once boot has
// set it, the nil boundary (the effect runs unjournaled, as in-process)
// before.
func (h *sidecarHost) Execute(ctx context.Context, claim effects.Claim, effect func(context.Context) (effects.Result, error)) (effects.Result, error) {
	h.mu.Lock()
	b := h.mutation
	h.mu.Unlock()
	return effects.Execute(ctx, b, claim, effect)
}

func (h *sidecarHost) setPolicy(setter string, store func()) {
	h.mu.Lock()
	store()
	h.mu.Unlock()
	h.callbackCarried(setter)
}

// policy is the GET /v1/policy snapshot: one field per policy setter boot
// has called, resolved now. gateways lists the configured gateway names;
// the stored checker decides which of them the runtime may route to.
func (h *sidecarHost) policy(gateways func() []string) callback.Policy {
	h.mu.Lock()
	build, gw, explain, kick, sandbox, owner := h.buildInfo, h.gatewayCheck, h.explainMode, h.kickLogSource, h.sandboxConfig, h.deadOwner
	h.mu.Unlock()
	var p callback.Policy
	if build != nil {
		v, c := build()
		p.Build = &callback.BuildInfo{Version: v, Commit: c}
	}
	if explain != nil {
		v := explain()
		p.ExplainModeDefault = &v
	}
	if kick != nil {
		v := kick()
		p.KickLogSource = &v
	}
	if gw != nil {
		names := []string{}
		if gateways != nil {
			for _, name := range gateways() {
				if gw(name) {
					names = append(names, name)
				}
			}
		}
		p.GatewayBackends = &names
	}
	if owner != nil {
		v := *owner
		p.DeadSessionRecoveryOwnedElsewhere = &v
	}
	if sandbox != nil {
		if b, err := json.Marshal(sandbox); err == nil {
			p.Sandbox = b
		}
	}
	return p
}

// repoAutoMergeEnabled answers the per-repo auto-merge call with the stored
// resolver, default-on (the manager's nil-resolver behaviour) until boot
// sets one.
func (h *sidecarHost) repoAutoMergeEnabled(repo string) bool {
	h.mu.Lock()
	fn := h.autoMerge
	h.mu.Unlock()
	if fn == nil {
		return true
	}
	return fn(repo)
}

func (h *sidecarHost) callbackCarried(setter string) {
	h.note(setter, "sidecar runtime: setter is served by the hive callback endpoint instead")
}

func (h *sidecarHost) inProcessOnly(setter string) {
	h.note(setter, "sidecar runtime: setter is in-process-only; the runtime uses its own in-process equivalent")
}

func (h *sidecarHost) note(setter, msg string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.noted[setter] {
		return
	}
	h.noted[setter] = true
	h.logger.Info(msg, "setter", setter)
}

func typeName(v any) string {
	if v == nil {
		return "<nil>"
	}
	return fmt.Sprintf("%T", v)
}

// ---- hive side of the callback: the capabilities hive serves the runtime ----

// hiveCallbackCapabilities is the cruxhost capability set hive serves a
// sidecar runtime: the same values the in-process wiring hands the manager
// directly. Values that are not yet constructed when bootAgents runs (the
// Linear resolver, from bootSupervision) are read lazily; nil ones report
// not_configured and the runtime treats them as the nil seam.
func (b *boot) hiveCallbackCapabilities() *cruxhost.Capabilities {
	deps := cruxhost.Deps{
		REST:       githubRESTAccounting{},
		Canary:     ioscan.DefaultCanaries,
		Text:       ioscan.ToolApproveScanner{},
		Conditions: fleetreport.DefaultReporter{},
		Linear: func() (string, string) {
			if b.linearCredentialResolver == nil {
				return "", ""
			}
			c := b.linearCredentialResolver()
			return c.AccessToken, c.APIKey
		},
	}
	if b.appAuth != nil {
		deps.Tokens = b.appAuth
	}
	// The usage ledger is built by bootProxy, after this; the capability is
	// served from the start and records into the ledger once it exists.
	deps.Usage = lateUsageSink{get: b.inferenceSinkRef, logger: b.logger, once: &sync.Once{}}
	deps.InferenceActivity = b.inferenceActivitySnapshot
	if b.ghClient != nil {
		deps.PullRequests = b.ghClient
		// Per-repo open-PRs mode (repo_open_prs.go). The callback names the
		// agent the create is for (hivecommons/hive#26375), so a
		// workflow_only repo consults the hand-off record for exactly that
		// agent — the sandbox-backstop rule, since this call sees no kick
		// text. An agentless create still cannot be vouched for and refuses,
		// as an off repo does.
		deps.RepoPRRefusal = func(repo, agent string) string {
			now := time.Now()
			state := func() handoffState {
				return handoffState{planned: workflowHandoffKicks.list(now)}
			}
			mode, reason := openPRsRefusal(b.cfg, state, agent, repo, nil, github.SandboxPRVia, now)
			if reason != "" {
				auditOpenPRsRefusal(agent, repo, string(mode), "sidecar", reason)
			}
			return reason
		}
	}
	if sh, ok := b.agentMgr.(*sidecarHost); ok {
		deps.Policy = func() callback.Policy { return sh.policy(b.gatewayNames) }
		deps.RepoAutoMerge = sh.repoAutoMergeEnabled
		deps.Inference = sh
		deps.Mutation = sh
		deps.Mint = sh
		deps.Bob = sh.bobCredential
		deps.Knowledge = newSidecarKnowledgeAdvise(func() *config.Config { return b.cfg }, sh.knowledgeAdviser, sh.GetStatusFast)
	}
	return cruxhost.New(deps)
}

// setInferenceSink publishes the proxy's usage ledger for the callback.
func (b *boot) setInferenceSink(s *tokens.InferenceSink) {
	b.inferenceSinkMu.Lock()
	defer b.inferenceSinkMu.Unlock()
	b.inferenceSink = s
}

// inferenceSinkRef is the ledger as a cruxhost.UsageSink, nil until bootProxy
// built it (a typed-nil pointer must not escape into the interface).
func (b *boot) inferenceSinkRef() cruxhost.UsageSink {
	b.inferenceSinkMu.Lock()
	defer b.inferenceSinkMu.Unlock()
	if b.inferenceSink == nil {
		return nil
	}
	return b.inferenceSink
}

// inferenceActivitySnapshot reads the proxy published after callback startup.
func (b *boot) inferenceActivitySnapshot() map[string]time.Time {
	b.inferenceSinkMu.Lock()
	read := b.inferenceActivity
	b.inferenceSinkMu.Unlock()
	if read == nil {
		return nil
	}
	return read()
}

// lateUsageSink is cruxhost.UsageSink over a ledger that may not exist yet:
// a record arriving before bootProxy is dropped and logged once. The sidecar
// runtime's agents cannot launch before boot completes, so in practice the
// window is empty; the guard is for the ordering, not a steady state.
type lateUsageSink struct {
	get    func() cruxhost.UsageSink
	logger *slog.Logger
	once   *sync.Once
}

func (l lateUsageSink) sink() cruxhost.UsageSink {
	s := l.get()
	if s == nil && l.once != nil {
		l.once.Do(func() {
			if l.logger != nil {
				l.logger.Warn("sidecar runtime: inference usage arrived before the proxy's usage ledger was built; record dropped")
			}
		})
	}
	return s
}

func (l lateUsageSink) Record(agent, model string, in, out int64) {
	if s := l.sink(); s != nil {
		s.Record(agent, model, in, out)
	}
}

func (l lateUsageSink) RecordCopilot(agent, model string, in, out int64) {
	if s := l.sink(); s != nil {
		s.RecordCopilot(agent, model, in, out)
	}
}

func (l lateUsageSink) RecordCopilotWithCache(agent, model string, in, out, cacheRead, cacheCreation int64) {
	if s := l.sink(); s != nil {
		s.RecordCopilotWithCache(agent, model, in, out, cacheRead, cacheCreation)
	}
}

// gatewayNames lists the configured model gateway names off the live config.
func (b *boot) gatewayNames() []string {
	if b.cfg == nil {
		return nil
	}
	var names []string
	for _, gw := range b.cfg.Governor.ResolvedGateways() {
		if gw.Name != "" {
			names = append(names, gw.Name)
		}
	}
	return names
}

// startHiveCallback serves caps on the callback socket ($CRUX_HIVE_SOCKET,
// default next to the runtime socket) and, when $CRUX_HIVE_LISTEN is set,
// on TCP with the $CRUX_HIVE_TOKEN bearer. The server runs until ctx ends.
func startHiveCallback(ctx context.Context, caps callback.Capabilities, logger *slog.Logger) error {
	token := os.Getenv(callback.TokenEnvVar)
	ls, err := callback.Listen(callback.ListenConfig{Socket: callback.DefaultSocket(), Listen: os.Getenv(callback.ListenEnvVar), Token: token})
	if err != nil {
		return err
	}
	logger.Info("hive callback endpoint serving", "addrs", ls.Addrs())
	go func() {
		srv := callback.NewServer(caps, token)
		// Without a Logger the server discards its records, including the
		// Warn on every refused request (hivecommons/hive#26097).
		srv.Logger = logger.With("component", "hive-callback")
		if err := srv.Serve(ctx, ls); err != nil {
			logger.Error("hive callback endpoint stopped", "error", err)
		}
	}()
	return nil
}
