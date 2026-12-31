package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/escalate"
	"github.com/hivecommons/hive/pkg/governor"
	"github.com/hivecommons/hive/pkg/hooks"
	"github.com/hivecommons/hive/pkg/hub"
	"github.com/hivecommons/hive/pkg/notify"
	"github.com/hivecommons/hive/pkg/prnotice"
	"github.com/hivecommons/hive/pkg/timeline"
)

// Sentinel errors for an adapter whose backing object was never installed.
// They surface in the audit log as a hook failure rather than a silent no-op:
// an action that quietly does nothing is the failure mode this whole feature
// is meant to avoid.
var (
	errNoAgentManager = errors.New("hooks: agent manager not wired; pause unavailable")
	errNoTimeline     = errors.New("hooks: timeline store not wired; annotate unavailable")
)

// hookDispatcherCache memoizes the compiled hook registry so it is rebuilt only
// when the operator's `hooks:` list actually changes, not on every config
// reload tick. Compilation is fail-closed: a malformed hook list leaves the
// PREVIOUS registry in place, so a bad edit never disarms working hooks and
// never crashes the process.
type hookDispatcherCache struct {
	mu         sync.Mutex
	sig        string
	dispatcher *hooks.Dispatcher
	built      bool
}

// globalHookDispatcher is the process-wide hook dispatcher. Emitting sites
// reach it through hookDispatcher(); a nil return means no hooks are
// configured and firing is a no-op.
var globalHookDispatcher hookDispatcherCache

// hookDispatcher returns the process-wide dispatcher, or nil when no hooks are
// configured. Nil-safe at the call site: hooks.Dispatcher.Fire tolerates a nil
// receiver, so emitters need no guard.
func hookDispatcher() *hooks.Dispatcher {
	globalHookDispatcher.mu.Lock()
	defer globalHookDispatcher.mu.Unlock()
	return globalHookDispatcher.dispatcher
}

// prNoticeStorePath is where the operator-notice store lives. It is a variable
// so tests can point it at a temporary directory; production keeps the spec's
// /data path.
var prNoticeStorePath = prnotice.DefaultPath

// prNoticeCache holds the one engine the process uses. It is rebuilt only when
// the owner's pr_events settings change, so pending items, the ledger and the
// burst windows survive a config reload (they live in the durable store, not
// in the engine).
var prNoticeCache struct {
	mu     sync.Mutex
	engine *prnotice.Engine
	sig    string
}

// prNoticeEngine returns the process-wide notice engine, or nil when it has
// not been built. The sweep flusher and the notify action both reach it
// through here.
func prNoticeEngine() *prnotice.Engine {
	prNoticeCache.mu.Lock()
	defer prNoticeCache.mu.Unlock()
	return prNoticeCache.engine
}

// prNoticeStoreHandle returns the durable store the process-wide notice
// engine owns, so the dashboard's preference and follow routes write the same
// instance the delivery engine reads (#25216). Nil until the engine is built.
func prNoticeStoreHandle() *prnotice.Store {
	if e := prNoticeEngine(); e != nil {
		return e.Store()
	}
	return nil
}

// ensurePRNoticeEngine builds the notice engine for the current pr_events
// settings, reusing the existing one when nothing relevant changed.
func ensurePRNoticeEngine(cfg *config.Config, sinks hookSinks, logger *slog.Logger) *prnotice.Engine {
	if cfg == nil {
		return nil
	}
	pe := cfg.Notifications.PREvents
	sig := fmt.Sprintf("enabled=%t;settle=%s;burst=%d/%s;channels=%s",
		pe.Enabled, pe.EffectiveSettleWindow(), pe.EffectiveBurstThreshold(),
		pe.EffectiveBurstPeriod(), strings.Join(pe.AllowedChannels, ","))

	prNoticeCache.mu.Lock()
	defer prNoticeCache.mu.Unlock()
	if prNoticeCache.engine != nil && prNoticeCache.sig == sig {
		return prNoticeCache.engine
	}
	engine, err := prnotice.New(prnotice.Options{
		Path:    prNoticeStorePath,
		Sender:  prNoticeSender{notifier: sinks.Notifier},
		Audit:   prNoticeAudit(sinks.Audit),
		Logger:  logger,
		Enabled: func() bool { return pe.Enabled },
		// The engine's own defaults are applied when a knob is zero; the
		// config accessors already resolve them, so pass the resolved values.
		SettleWindow:   pe.EffectiveSettleWindow(),
		BurstThreshold: pe.EffectiveBurstThreshold(),
		BurstPeriod:    pe.EffectiveBurstPeriod(),
		ChannelEnabled: prNoticeChannelEnabled(pe.AllowedChannels),
	})
	if err != nil {
		// Fail closed: no engine means a route: operators hook reports a
		// wiring failure per firing instead of silently dropping notices.
		logger.Error("hooks: cannot build the PR notice engine", "error", err)
		prNoticeCache.engine, prNoticeCache.sig = nil, sig
		return nil
	}
	prNoticeCache.engine, prNoticeCache.sig = engine, sig
	return engine
}

// prNoticeChannelEnabled turns notifications.pr_events.allowed_channels into
// the engine's channel gate. Empty means every configured channel.
func prNoticeChannelEnabled(allowed []string) func(prnotice.ChannelRef) bool {
	if len(allowed) == 0 {
		return nil
	}
	set := make(map[string]bool, len(allowed))
	for _, ch := range allowed {
		set[strings.ToLower(strings.TrimSpace(ch))] = true
	}
	return func(ref prnotice.ChannelRef) bool {
		return set[strings.ToLower(strings.TrimSpace(ref.Kind))]
	}
}

// prNoticeAudit adapts the dashboard's audit sink to the engine's row func.
func prNoticeAudit(sink hooks.AuditSink) prnotice.AuditFunc {
	if sink == nil {
		return nil
	}
	return func(row prnotice.AuditRow) {
		sink.Record("system", row.Action, "", map[string]any{
			"reason":     string(row.Reason),
			"detail":     row.Detail,
			"user":       row.User,
			"channel":    row.Channel,
			"occurrence": row.Occurrence,
			"repo":       row.Repo,
			"number":     row.Number,
			"transition": row.Transition,
			"event":      row.Event,
		})
	}
}

// prNoticePushTimeout bounds an addressed escalation send. The engine's send
// path is synchronous, so a wedged push sink must not pin the notice lock; an
// unknown outcome is audited rather than resent.
const prNoticePushTimeout = 15 * time.Second

// prNoticeSender is the prnotice.Sender adapter. Chat channels go through the
// targeted notifier send (#25214); push goes through the escalation
// dispatcher's addressed send; the email digest is queued by the engine and
// never reaches the sender.
type prNoticeSender struct {
	notifier *notify.Notifier
}

// Send delivers one rendered notice to one channel.
func (s prNoticeSender) Send(ref prnotice.ChannelRef, title, body string, prio int) error {
	switch strings.ToLower(strings.TrimSpace(ref.Kind)) {
	case prnotice.ChannelNtfy, prnotice.ChannelSlack, prnotice.ChannelDiscord:
		if s.notifier == nil {
			return errors.New("prnotice: no notifier wired")
		}
		switch s.notifier.SendTo(ref.Kind, ref.Name, title, body, prNoticePriority(prio)) {
		case notify.OutcomeSent:
			return nil
		case notify.OutcomeRateLimited:
			return prnotice.ErrRateLimited
		default:
			return fmt.Errorf("prnotice: %s channel did not accept the notice", ref.Kind)
		}
	case prnotice.ChannelPush:
		return sendPRNoticePush(ref, title, body)
	case prnotice.ChannelEmailDigest:
		// sendDigest queues the item; the sender is not called for it.
		return nil
	default:
		return fmt.Errorf("prnotice: unknown channel %q", ref.Kind)
	}
}

// sendPRNoticePush delivers one notice to an addressed escalation push sink.
func sendPRNoticePush(ref prnotice.ChannelRef, title, body string) error {
	d := currentEscalationDispatcher()
	if d == nil {
		return errors.New("prnotice: no escalation dispatcher for the push channel")
	}
	sink := strings.TrimSpace(ref.Name)
	if sink == "" {
		sink = escalate.SinkNtfy
	}
	done := make(chan escalate.Outcome, 1)
	d.DispatchTo(sink, escalate.Event{
		Severity: escalate.SeverityPage,
		Title:    title,
		Body:     body,
	}, func(o escalate.Outcome) { done <- o })
	select {
	case o := <-done:
		if o.Delivered {
			return nil
		}
		if errors.Is(o.Err, escalate.ErrQueueFull) {
			return prnotice.ErrRateLimited
		}
		return fmt.Errorf("prnotice: push delivery failed: %w", o.Err)
	case <-time.After(prNoticePushTimeout):
		return prnotice.ErrDeliveryUnknown
	}
}

// prNoticePriority maps the engine's numeric priority onto the notifier's
// vocabulary (2/3/4 matching low/default/high in pkg/prnotice/render.go).
func prNoticePriority(prio int) notify.Priority {
	switch {
	case prio >= prnotice.PriorityHigh:
		return notify.PriorityHigh
	case prio <= prnotice.PriorityLow:
		return notify.PriorityLow
	default:
		return notify.PriorityDefault
	}
}

// hookSinks bundles the concrete objects the hook actions act through. Every
// one is optional; a missing sink makes its action a reported failure rather
// than a silent no-op.
type hookSinks struct {
	Notifier  *notify.Notifier
	AgentMgr  crux.Runtime
	Timeline  *timeline.Store
	Audit     hooks.AuditSink
	Approvals hooks.ApprovalQueue // #4000; nil until that RFC lands
}

// buildHookDispatcher compiles the operator's `hooks:` list and installs the
// dispatcher, rebuilding only when the list changed.
//
// Call it at startup and after each config reload. On a compile error it logs
// and KEEPS the previous dispatcher, matching celEngineFor's fail-closed
// posture: an operator's typo must not silently disarm hooks that were working.
func buildHookDispatcher(cfg *config.Config, sinks hookSinks, logger *slog.Logger) {
	if cfg == nil {
		return
	}
	// Build (or reuse) the operator-notice engine before the early return
	// below: a reload that changes only notifications.pr_events does not
	// change the hook list, but the live dispatcher still needs the rebuilt
	// engine.
	prEngine := ensurePRNoticeEngine(cfg, sinks, logger)
	sig := hookDispatcherSignature(cfg)

	globalHookDispatcher.mu.Lock()
	defer globalHookDispatcher.mu.Unlock()

	if globalHookDispatcher.built && globalHookDispatcher.sig == sig {
		if globalHookDispatcher.dispatcher != nil {
			globalHookDispatcher.dispatcher.SetPRNotifier(prEngine)
		}
		return
	}
	globalHookDispatcher.sig = sig
	globalHookDispatcher.built = true

	if len(cfg.Hooks) == 0 {
		// Disarm by swapping in an EMPTY registry rather than dropping the
		// dispatcher. Nil'ing it here would discard the rate-limit windows
		// with it, so "remove all hooks, re-add them" — two ordinary config
		// edits — would rebuild a fresh limiter and clear the storm ceiling,
		// defeating the very bypass the in-place swap below exists to prevent.
		// An empty registry is already a total no-op (one map lookup per
		// transition), so keeping the dispatcher costs nothing.
		if globalHookDispatcher.dispatcher != nil {
			globalHookDispatcher.dispatcher.SetRegistry(nil)
			globalHookDispatcher.dispatcher.SetPRNotifier(prEngine)
		}
		return
	}

	reg, err := hooks.CompileFromConfig(cfg)
	if err != nil {
		// Fail closed, and loudly: the operator asked for behavior that hive
		// is refusing to arm, which they must be able to see.
		logger.Error("hooks: rejecting invalid hook config; keeping the previous hook set",
			"error", err)
		return
	}

	// Hot reload of an existing dispatcher swaps the registry in place, which
	// PRESERVES the rate-limit windows. Rebuilding the dispatcher instead
	// would reset them, letting a reload loop bypass the storm ceiling.
	if globalHookDispatcher.dispatcher != nil {
		globalHookDispatcher.dispatcher.SetRegistry(reg)
		globalHookDispatcher.dispatcher.SetPRNotifier(prEngine)
		logger.Info("hooks: reloaded hook set", "hooks", reg.Len())
		return
	}

	opts := []hooks.Option{}
	if sinks.Notifier != nil {
		opts = append(opts, hooks.WithNotifier(&notifierAdapter{n: sinks.Notifier}))
	}
	if sinks.AgentMgr != nil {
		opts = append(opts, hooks.WithPauser(&pauserAdapter{mgr: sinks.AgentMgr}))
		opts = append(opts, hooks.WithKicker(&kickerAdapter{mgr: sinks.AgentMgr}))
	}
	if sinks.Timeline != nil {
		opts = append(opts, hooks.WithAnnotator(&annotatorAdapter{store: sinks.Timeline}))
	}
	if sinks.Audit != nil {
		opts = append(opts, hooks.WithAuditSink(sinks.Audit))
	}
	if sinks.Approvals != nil {
		opts = append(opts, hooks.WithApprovalQueue(sinks.Approvals))
	}
	if prEngine != nil {
		opts = append(opts, hooks.WithPRNotifier(prEngine))
	}

	globalHookDispatcher.dispatcher = hooks.NewDispatcher(reg, logger, opts...)
	logger.Info("hooks: compiled hook set", "hooks", reg.Len())
}

func hookDispatcherSignature(cfg *config.Config) string {
	sig := hooks.SignatureFromConfig(cfg)
	if cfg == nil {
		return sig
	}
	needsAgents := false
	for _, h := range cfg.Hooks {
		if hooks.Action(h.Action) == hooks.ActionKick {
			needsAgents = true
			break
		}
	}
	if !needsAgents {
		return sig
	}
	agents := make([]string, 0, len(cfg.Agents))
	for name := range cfg.Agents {
		agents = append(agents, name)
	}
	sort.Strings(agents)
	return sig + "\x1d" + strings.Join(agents, "\x1e")
}

// installGovernorModeChangeEmitter wires the governor_mode_change transition to
// its hooks. The governor invokes the observer AFTER committing the change and
// AFTER releasing its mutex, which is what makes this a post-commit emission
// rather than an inline one.
//
// This is the template for cataloging the remaining implicit transitions: find
// the durable commit, emit after it, and let the dispatcher do the rest.
func installGovernorModeChangeEmitter(gov *governor.Governor) {
	if gov == nil {
		return
	}
	gov.SetModeChangeObserver(func(change governor.ModeChange) {
		// hookDispatcher() may be nil (no hooks configured); Fire is nil-safe.
		hookDispatcher().Fire(context.Background(), hooks.Payload{
			Transition: hooks.TransitionGovernorModeChange,
			From:       string(change.From),
			To:         string(change.To),
			Reason:     change.Reason,
			Actor:      "system",
			At:         change.Timestamp.UnixMilli(),
		})
	})
}

// installPRStageChangeEmitter wires the observed PR stage moves reported by
// the stage pass (pkg/github/automerge) and the dashboard's operator reroute
// to the configured hooks. Those sites report through hooks.EmitStageChange;
// this emitter reads hookDispatcher() on every firing, so a config reload
// that arms or disarms hooks is picked up without re-registering.
func installPRStageChangeEmitter() {
	hooks.SetStageChangeEmitter(func(change hooks.StageChange) {
		observedAt := change.ObservedAt
		if observedAt.IsZero() {
			observedAt = time.Now()
		}
		enteredAt := ""
		if !change.EnteredAt.IsZero() {
			enteredAt = change.EnteredAt.UTC().Format(time.RFC3339)
		}
		// hookDispatcher() may be nil (no hooks configured); Fire is nil-safe.
		hookDispatcher().Fire(context.Background(), hooks.Payload{
			Transition: hooks.TransitionPRStageChanged,
			Repo:       change.Repo,
			Attrs: map[string]string{
				"number":      strconv.Itoa(change.Number),
				"title":       change.Title,
				"url":         change.URL,
				"author":      change.Author,
				"author_kind": change.AuthorKind,
				"from_stage":  change.From,
				"to_stage":    change.To,
				"observed_at": observedAt.UTC().Format(time.RFC3339),
				"entered_at":  enteredAt,
			},
		})
	})
}

func installAgentPauseEmitter(mgr crux.Host) {
	if mgr == nil {
		return
	}
	mgr.SetPauseTransitionObserver(func(event crux.PauseTransitionEvent) {
		emitAgentPauseEscalation(event)
		transition := hooks.TransitionAgentResumed
		if event.Paused {
			transition = hooks.TransitionAgentPaused
		}
		hookDispatcher().Fire(context.Background(), hooks.Payload{
			Transition: transition,
			Agent:      event.Agent,
			Actor:      event.By,
			Trigger:    event.Trigger,
			Reason:     event.Reason,
			At:         event.At.UnixMilli(),
			Causation: hooks.Causation{
				Depth:            event.Causation.Depth,
				HookName:         event.Causation.HookName,
				OriginTransition: hooks.Transition(event.Causation.OriginTransition),
			},
		})
	})
}

// installPRTransitionEmitter wires the pr_merged and pr_closed transitions to
// the audit log's accepted terminal PR entries (#25212). The audit log drops
// duplicate terminal records before the observers run, so one deduped merge
// or close fires exactly one transition.
func installPRTransitionEmitter(srv *dashboard.Server) {
	if srv == nil {
		return
	}
	srv.AddPRTransitionHooks(
		func(e dashboard.AuditEntry) {
			emitPRTransition(srv, hooks.TransitionPRMerged, e)
		},
		func(e dashboard.AuditEntry) {
			emitPRTransition(srv, hooks.TransitionPRClosed, e)
		},
	)
}

// emitPRTransition translates one accepted terminal PR audit entry into the
// hook vocabulary. The dashboard owns the enrichment (repository
// qualification, tracker identity, merge path and operator); this only maps
// the facts onto a Payload and fires.
func emitPRTransition(srv *dashboard.Server, transition hooks.Transition, e dashboard.AuditEntry) {
	facts, ok := srv.PRTransitionAttributes(e)
	if !ok {
		return
	}
	payload := hooks.Payload{
		Transition: transition,
		Repo:       facts.Repo,
		Attrs:      facts.Attrs,
	}
	if at, err := time.Parse(time.RFC3339, e.Timestamp); err == nil {
		payload.At = at.UnixMilli()
	}
	hookDispatcher().Fire(context.Background(), payload)
}

func installUpgradePauseEmitter(hubSrv *hub.HubServer) {
	if hubSrv == nil {
		return
	}
	hubSrv.SetUpgradePauseObserver(emitUpgradePauseHook)
}

// emitUpgradePauseHook translates the hub-owned durable upgrade-pause event
// into the hook vocabulary. Keeping this as a named function makes the mapping
// directly testable without exposing a hub test API or bypassing the admin-only
// handler that produces UpgradePauseEvent in production.
func emitUpgradePauseHook(event hub.UpgradePauseEvent) {
	to := "off"
	if event.Paused {
		to = "on"
	}
	hookDispatcher().Fire(context.Background(), hooks.Payload{
		Transition: hooks.TransitionUpgradePause,
		To:         to,
		Actor:      event.By,
		Reason:     event.Target,
		Attrs:      map[string]string{"target": event.Target},
	})
}

// notifierAdapter bridges hooks.Notifier (which speaks plain strings, so
// pkg/hooks need not import pkg/notify) onto the real fanout.
type notifierAdapter struct{ n *notify.Notifier }

func (a *notifierAdapter) Send(title, message, priority string) {
	if a == nil || a.n == nil {
		return
	}
	a.n.Send(title, message, notify.Priority(priority))
}

// hookPauseTrigger is the PausedTrigger stamped when a hook pauses an agent.
// It makes "why is this agent paused?" answerable from the pause record alone,
// distinguishing a hook-driven pause from an operator's, the login-detector's,
// or the fleet-breaker's — the provenance discipline #4041/#4055 established.
const hookPauseTrigger = "hook"

// hookPauseTriggerFor derives the paused_trigger provenance value for a
// hook-driven pause, naming the responsible hook when one is known so the
// durable pause record answers "why is this agent paused?" on its own.
func hookPauseTriggerFor(cause hooks.Causation) string {
	if cause.HookName == "" {
		return hookPauseTrigger
	}
	return hookPauseTrigger + ":" + cause.HookName
}

// pauserAdapter routes the pause action through the AUDITED agent-manager
// pause — the same entry point the dashboard's pause button uses. It never
// writes the paused flag directly.
type pauserAdapter struct{ mgr crux.Runtime }

func (a *pauserAdapter) PauseAgent(ctx context.Context, agentName, reason string, cause hooks.Causation) error {
	if a == nil || a.mgr == nil {
		return errNoAgentManager
	}
	// The causation is folded into the trigger provenance so the durable pause
	// record names the responsible hook ("hook:<name>").
	//
	// LOOP-SAFETY REQUIREMENT: installAgentPauseEmitter must carry this
	// structured cause through on the payload it fires. With agent_paused wired,
	// the depth-1 guard is the ONLY thing stopping a pause→agent_paused→pause
	// cycle, and it works solely off Payload.Causation.
	//
	// Do NOT try to recover the depth by parsing the trigger string below.
	// It is human-readable provenance, not a machine-readable causation
	// chain; a pause routed through the manager loses the structured cause
	// unless the emitter is given it directly.
	//
	// PauseBy rather than Pause (#4055): a hook-driven pause must not appear
	// anonymous, because "paused, actor unknown" is exactly the state #4041
	// found indistinguishable from a malfunction days later. The acting
	// identity is the HOOK, not a person — PauseBy's contract is "never
	// fabricate" a human actor, so hookPauseActor is an explicitly
	// non-human identity that cannot be mistaken for a dashboard user.
	return a.mgr.PauseByCause(agentName, hookPauseTriggerFor(cause), reason, hookPauseActor(cause), crux.PauseCausation{
		Depth:            cause.Depth,
		HookName:         cause.HookName,
		OriginTransition: string(cause.OriginTransition),
	})
}

type kickerAdapter struct{ mgr crux.Runtime }

func (a *kickerAdapter) Kick(agentName, reason string) error {
	return a.KickWithContext(context.Background(), agentName, reason)
}

// KickWithContext is the context-aware half of the hooks engine's optional
// kick path (#28931): when the engine dispatches with a context, the kick's
// delivery span parents to that context's trace instead of rooting at
// Background. Kick stays for engines and tests that call the plain
// interface.
func (a *kickerAdapter) KickWithContext(ctx context.Context, agentName, reason string) error {
	if a == nil || a.mgr == nil {
		return errNoAgentManager
	}
	return crux.SendKickWithContext(ctx, a.mgr, agentName, reason, "")
}

// hookPauseActor is the PausedBy identity recorded for a hook-driven pause.
//
// It is deliberately NOT a username. PauseBy documents `by` as the acting user
// and warns against fabricating one, so this returns a clearly-machine
// identity ("hook:<name>") that a reader — or the fleet view — cannot confuse
// with a person, while still answering "what paused this agent?" without a
// join against the audit log.
func hookPauseActor(cause hooks.Causation) string {
	if cause.HookName == "" {
		return hookPauseTrigger
	}
	return hookPauseTrigger + ":" + cause.HookName
}

// annotatorAdapter records hook annotations on the EXISTING lifecycle timeline
// rather than a parallel event bus, per the RFC's "build on timeline.Store".
type annotatorAdapter struct{ store *timeline.Store }

func (a *annotatorAdapter) Annotate(ctx context.Context, agentName, issueRef, note string, attrs map[string]string) error {
	if a == nil || a.store == nil {
		return errNoTimeline
	}
	// Copy the attrs and carry the note as one, so the timeline entry is
	// self-describing without needing a new Event field.
	merged := make(map[string]string, len(attrs)+1)
	for k, v := range attrs {
		merged[k] = v
	}
	merged["note"] = note

	a.store.Record(timeline.Event{
		IssueRef: issueRef,
		// A hook annotation is a blocked/attention-worthy marker rather than a
		// lifecycle stage of its own; KindBlocked is the closest existing kind
		// and keeps the timeline's closed Kind set closed.
		Kind:  timeline.KindBlocked,
		Agent: agentName,
		Attrs: merged,
	})
	return nil
}
