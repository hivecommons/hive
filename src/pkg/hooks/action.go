package hooks

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/prnotice"
)

// Action names the vetted operation a hook performs. The set is CLOSED and
// small by design (RFC #4001 security position): an operator can observe and
// notify freely, but every mutating action goes through an existing audited
// API, and there is deliberately no exec/script action in this slice.
//
// Adding an action is a security review, not a config change: it means adding
// a constant here, a vetted implementation, and a validation rule. An unknown
// action in config is rejected at load time.
type Action string

const (
	// ActionNotify sends a notification through the existing ntfy/Slack/Discord
	// fanout (pkg/notify). Pure observation — zero mutation risk. This is the
	// action the first shipped hook uses.
	ActionNotify Action = "notify"

	// ActionPause pauses an agent THROUGH THE AUDITED PAUSE API — the same
	// entry point the dashboard's pause button calls. It never writes the
	// paused flag directly.
	ActionPause Action = "pause"

	// ActionAnnotate records a timeline entry (pkg/timeline), building on the
	// existing event spine rather than a parallel bus.
	ActionAnnotate Action = "annotate"

	// ActionEnqueueApproval places an approval request into the #4000
	// tool-approval queue. It CONSUMES that queue's API (see ApprovalQueue);
	// this package does not implement an approvals store of its own.
	ActionEnqueueApproval Action = "enqueue-approval"

	// ActionKick wakes an existing configured agent through the same kick API
	// used by the dashboard and governor. It does not grant authority; the
	// agent's mode ladder and proxy gates still decide what writes are allowed.
	ActionKick Action = "kick"
)

// vettedActions is the closed action set, used for validation and error text.
var vettedActions = map[Action]string{
	ActionNotify:          "Send a notification via the configured ntfy/Slack/Discord fanout.",
	ActionPause:           "Pause an agent through the audited pause API.",
	ActionAnnotate:        "Record an entry on the lifecycle timeline.",
	ActionEnqueueApproval: "Enqueue an approval request into the tool-approval queue.",
	ActionKick:            "Kick an existing configured agent through the audited agent manager.",
}

// KnownActions returns the vetted action names in sorted order.
func KnownActions() []Action {
	out := make([]Action, 0, len(vettedActions))
	for a := range vettedActions {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// IsVettedAction reports whether a is in the closed action set.
func IsVettedAction(a Action) bool {
	_, ok := vettedActions[a]
	return ok
}

// actionList renders the vetted set for an operator-facing error message.
func actionList() string {
	acts := KnownActions()
	parts := make([]string, 0, len(acts))
	for _, a := range acts {
		parts = append(parts, string(a))
	}
	return strings.Join(parts, ", ")
}

// ---------------------------------------------------------------------------
// Sinks: the narrow interfaces through which actions reach the rest of hive.
//
// Every one of these is an INTERFACE rather than a concrete dependency for two
// reasons. First, import hygiene: pkg/dashboard already imports the agent and
// config packages, so a direct import here would cycle — the same reason
// agent.AuditSink exists, and this package follows that established pattern.
// Second, and more importantly, it makes the mutation surface of the whole
// hooks feature auditable at a glance: these four interfaces are the COMPLETE
// list of things a hook can do to the system.
//
// The wiring layer (cmd/hive) owns the concrete objects and injects them.
// Every sink is optional: a nil sink makes its action a no-op that reports a
// clear error, never a panic and never a silent success.
// ---------------------------------------------------------------------------

// Notifier is the notification fanout a notify action uses. Satisfied by
// *notify.Notifier.
type Notifier interface {
	Send(title, message string, priority string)
}

// Pauser is the AUDITED pause API — the same one the dashboard's pause button
// calls. It takes a Causation so the agent_paused transition the pause itself
// emits is correctly marked hook-caused and cannot cascade (depth-1 guard).
//
// It deliberately does NOT expose an "unpause" or a raw state write: a hook may
// stop work, but resuming it is a human decision.
type Pauser interface {
	PauseAgent(ctx context.Context, agent, reason string, cause Causation) error
}

// Annotator is the lifecycle timeline's write side. Satisfied by an adapter
// over *timeline.Store (see the wiring layer) — hooks build on the existing
// event spine rather than introducing a second one.
type Annotator interface {
	Annotate(ctx context.Context, agent, issueRef, note string, attrs map[string]string) error
}

// ApprovalQueue is the #4000 tool-approval queue's enqueue side.
//
// WIRING POINT (#4000): this interface is deliberately narrow so it can be
// satisfied by that RFC's queue without this package depending on its internal
// shape. Until it lands the sink is nil and an enqueue-approval hook reports
// an unwired-sink error per firing (visible in the audit log) rather than
// silently doing nothing.
//
// As of #4057 the target is toolapprove.Inbox, whose enqueue side is
// `Enqueue(req Request, v Verdict) (string, error)`. Wiring it is an adapter
// in cmd/hive/hookwire.go — mapping ApprovalRequest onto their Request plus a
// pending Verdict — passed to the dispatcher via WithApprovalQueue. Nothing in
// this package changes; that indirection is the whole point of the interface,
// and it is why this slice could ship before theirs merged.
type ApprovalQueue interface {
	EnqueueApproval(ctx context.Context, req ApprovalRequest) error
}

// Kicker is the existing agent wake-up path. Implementations should route to
// the same manager method used by dashboard/governor kicks; this interface only
// narrows the surface exposed to hooks.
type Kicker interface {
	Kick(agent, reason string) error
}

// contextKicker is Kicker's optional context-aware half (#28931): an
// implementation that can carry the dispatch context through to the runtime
// keeps the kick's delivery span on the caller's trace. The dispatcher uses
// it when the Kicker provides it and falls back to Kick otherwise, so
// existing implementations (and test fakes) are unchanged.
type contextKicker interface {
	KickWithContext(ctx context.Context, agent, reason string) error
}

// NotifyRouteOperators is the notify action's params.route value that hands a
// PR transition to the operator-notice engine (hivecommons/hive#25215)
// instead of the fan-out notifier. Without the parameter the notify action
// keeps its original behaviour exactly.
const NotifyRouteOperators = "operators"

// Notify param keys for the operator route.
const (
	NotifyParamRoute    = "route"
	NotifyParamChannels = "channels"
)

// PRNotifier is the operator-notice route a `route: operators` notify hook
// hands its transition to. *prnotice.Engine satisfies it. The interface is
// kept here rather than importing the engine's concrete type into the
// dispatcher's sink list, matching the other action sinks.
type PRNotifier interface {
	// Handle parks or delivers one observed PR transition.
	Handle(transition prnotice.Transition, attrs prnotice.Attrs) (int, error)
	// AuditRateLimited records that the hook layer's own rate limit held the
	// transition back, so the notice audit explains a missing notice as well
	// as the hook_rate_limited row does.
	AuditRateLimited(transition prnotice.Transition, attrs prnotice.Attrs, detail string)
}

// ApprovalRequest is what an enqueue-approval hook places on the queue. Fields
// are the intersection of what a hook can know from a transition payload and
// what an approval decision needs; #4000's queue is free to carry more.
type ApprovalRequest struct {
	// Kind categorizes the approval, taken from the hook's `params.kind` or
	// defaulted to the transition name.
	Kind string `json:"kind"`
	// Agent and Repo scope the request.
	Agent string `json:"agent,omitempty"`
	Repo  string `json:"repo,omitempty"`
	// Summary is the human-readable ask shown in the approvals UI.
	Summary string `json:"summary"`
	// Transition and HookName record what produced the request, so an approver
	// can see which config rule asked and why.
	Transition Transition `json:"transition"`
	HookName   string     `json:"hookName"`
	// Cause carries the depth-1 causation so any transition the approval's
	// resolution produces stays correctly marked.
	Cause Causation `json:"cause"`
}

// ---------------------------------------------------------------------------
// Action execution
// ---------------------------------------------------------------------------

// notifyPriority maps a hook's optional params.priority onto the notifier's
// vocabulary, defaulting to "default" for anything unrecognized. Validation
// (see registry.go) rejects an unknown priority at load time, so this is a
// second, defensive layer rather than the primary check.
func notifyPriority(p string) string {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "high":
		return "high"
	case "low":
		return "low"
	default:
		return "default"
	}
}

// execute runs one hook's action against a payload. It returns an error rather
// than logging-and-swallowing so the dispatcher can record the outcome in the
// audit trail; the dispatcher is what isolates a failure so it cannot affect
// the transition or another hook.
func (d *Dispatcher) execute(ctx context.Context, h Hook, p Payload) error {
	switch h.Action {
	case ActionNotify:
		// route: operators diverts a PR transition to the operator-notice
		// engine (#25215), which applies the settle window, per-operator
		// audience, dedupe and coalescing. Every other notify hook keeps the
		// fan-out path below untouched.
		if notifyRoute(h) == NotifyRouteOperators {
			engine := d.prNotifierSink()
			if engine == nil {
				return fmt.Errorf("notify: no operator notice engine wired")
			}
			attrs := prNoticeAttrs(p)
			// params.channels scopes delivery: the engine suppresses, and
			// audits, every operator channel outside the list.
			attrs.Channels = notifyChannelList(h)
			_, err := engine.Handle(prnotice.Transition(p.Transition), attrs)
			return err
		}
		if d.notifier == nil {
			return fmt.Errorf("notify: no notifier wired")
		}
		title, message := renderNotification(h, p)
		// Send takes no context (the interface stays narrow so pkg/hooks need
		// not import pkg/notify), so the action timeout has to be enforced
		// around it rather than inside it. Without this the budget would be
		// decorative for the one action shipped end-to-end: a hung notifier
		// would pin its goroutine forever and Wait() would never return.
		return runBounded(ctx, "notify", func() {
			d.notifier.Send(title, message, notifyPriority(h.Params["priority"]))
		})

	case ActionPause:
		if d.pauser == nil {
			return fmt.Errorf("pause: no pause API wired")
		}
		agent := firstNonEmpty(h.Params["agent"], p.Agent)
		if agent == "" {
			return fmt.Errorf("pause: no agent in params or transition payload")
		}
		reason := firstNonEmpty(h.Params["reason"],
			fmt.Sprintf("hook %q on %s", h.Name, p.Transition))
		// Child() marks the agent_paused transition this pause emits as
		// hook-caused at depth 1, so it cannot fire further hooks.
		return d.pauser.PauseAgent(ctx, agent, reason, p.Causation.Child(h.Name, p.Transition))

	case ActionAnnotate:
		if d.annotator == nil {
			return fmt.Errorf("annotate: no timeline wired")
		}
		note := firstNonEmpty(h.Params["note"],
			fmt.Sprintf("%s (hook %s)", p.Transition, h.Name))
		return d.annotator.Annotate(ctx, p.Agent, firstNonEmpty(h.Params["issue_ref"], p.attr("issue_ref")),
			note, annotationAttrs(h, p))

	case ActionEnqueueApproval:
		if d.approvals == nil {
			// #4000 has not landed / is not wired. Report it: an approval that
			// silently never queues is worse than a loud failure.
			return fmt.Errorf("enqueue-approval: no approval queue wired (#4000)")
		}
		return d.approvals.EnqueueApproval(ctx, ApprovalRequest{
			Kind:  firstNonEmpty(h.Params["kind"], string(p.Transition)),
			Agent: firstNonEmpty(h.Params["agent"], p.Agent),
			Repo:  firstNonEmpty(h.Params["repo"], p.Repo),
			Summary: firstNonEmpty(h.Params["summary"],
				fmt.Sprintf("%s requires approval (hook %s)", p.Transition, h.Name)),
			Transition: p.Transition,
			HookName:   h.Name,
			Cause:      p.Causation.Child(h.Name, p.Transition),
		})

	case ActionKick:
		if d.kicker == nil {
			return fmt.Errorf("kick: no kicker wired")
		}
		agent := strings.TrimSpace(h.Params["agent"])
		if agent == "" {
			return fmt.Errorf("kick: params.agent is required")
		}
		reason := firstNonEmpty(h.Params["reason"],
			fmt.Sprintf("hook %q on %s", h.Name, p.Transition))
		if ck, ok := d.kicker.(contextKicker); ok {
			return ck.KickWithContext(ctx, agent, reason)
		}
		return d.kicker.Kick(agent, reason)
	}

	// Unreachable for a registry-validated hook: an unknown action is rejected
	// at load time. Kept as a fail-closed backstop for a Hook constructed in
	// code that bypassed validation.
	return fmt.Errorf("unknown action %q", h.Action)
}

// annotationAttrs builds the timeline attrs for an annotate action: the hook's
// provenance plus the model metadata when the transition carries it, so a
// timeline reader sees the same context the notification would have shown.
func annotationAttrs(h Hook, p Payload) map[string]string {
	attrs := map[string]string{
		"hook":       h.Name,
		"transition": string(p.Transition),
	}
	if p.Model != "" {
		attrs["model"] = p.Model
	}
	if p.Backend != "" {
		attrs["backend"] = p.Backend
	}
	if p.Pin != "" {
		attrs["pin"] = p.Pin
	}
	return attrs
}

// runBounded runs a context-less sink call under the action's deadline,
// returning as soon as ctx expires even if the call itself is still stuck.
//
// The abandoned goroutine is NOT leaked in the usual sense: it finishes
// whenever the sink finally returns and then exits. What this buys is that a
// wedged sink cannot pin the dispatch goroutine or block Wait() forever, so a
// single hung notifier degrades to one timed-out hook rather than a dispatcher
// that never settles. The channel is buffered so that send never blocks even
// after the receiver has walked away.
func runBounded(ctx context.Context, action string, call func()) error {
	// Buffered so the detached goroutine can always report and exit, even
	// after a timeout has left no receiver.
	done := make(chan error, 1)
	go func() {
		defer func() {
			// A panicking sink must not crash the process from this detached
			// goroutine, where runOne's recover cannot reach it. Report it as
			// an error so it is still audited as a hook FAILURE rather than
			// being swallowed into a false success.
			if r := recover(); r != nil {
				done <- fmt.Errorf("%s: panic: %v", action, r)
			}
		}()
		call()
		done <- nil
	}()

	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return fmt.Errorf("%s: timed out after %s", action, hookActionTimeout)
	}
}

// notifyRoute returns the hook's trimmed params.route, "" when unset.
func notifyRoute(h Hook) string {
	return strings.ToLower(strings.TrimSpace(h.Params[NotifyParamRoute]))
}

// notifyChannelList parses the notify hook's params.channels into channel
// names. The config format is a comma-separated string ("ntfy,slack").
// HookRule.Params is map[string]string, so a YAML sequence under params
// does not load; the docs show the string form only.
func notifyChannelList(h Hook) []string {
	raw := h.Params[NotifyParamChannels]
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n'
	})
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.ToLower(strings.TrimSpace(p)); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// knownNotifyChannels lists the delivery channels a route: operators hook may
// name, in the engine's vocabulary. It is a function so validation error text
// and the check cannot drift.
func knownNotifyChannels() []string {
	return []string{
		prnotice.ChannelNtfy,
		prnotice.ChannelSlack,
		prnotice.ChannelDiscord,
		prnotice.ChannelPush,
		prnotice.ChannelEmailDigest,
	}
}

// isNotifyChannel reports whether ch is a known delivery channel.
func isNotifyChannel(ch string) bool {
	for _, known := range knownNotifyChannels() {
		if strings.EqualFold(ch, known) {
			return true
		}
	}
	return false
}

// prNoticeAttrs maps a hook Payload onto the notice engine's Attrs. The keys
// are the ones the PR transition emitters populate (#25210); a missing or
// malformed value is left zero rather than failing the firing, because the
// engine treats an unparseable identity as "no notice" and the hook audit
// still records the firing.
func prNoticeAttrs(p Payload) prnotice.Attrs {
	a := prnotice.Attrs{
		Repo:       p.Repo,
		Title:      p.attr("title"),
		URL:        p.attr("url"),
		Author:     p.attr("author"),
		AuthorKind: p.attr("author_kind"),
		FromStage:  p.attr("from_stage"),
		ToStage:    p.attr("to_stage"),
		MergedBy:   p.attr("merged_by"),
		MergePath:  p.attr("merge_path"),
		ClosedBy:   p.attr("closed_by"),
	}
	if n, err := strconv.Atoi(strings.TrimSpace(p.attr("number"))); err == nil && n > 0 {
		a.Number = n
	}
	if t, err := time.Parse(time.RFC3339, strings.TrimSpace(p.attr("entered_at"))); err == nil {
		a.EnteredAt = t
	}
	if t, err := time.Parse(time.RFC3339, strings.TrimSpace(p.attr("observed_at"))); err == nil {
		a.ObservedAt = t
	}
	if a.ObservedAt.IsZero() && p.At != 0 {
		a.ObservedAt = time.UnixMilli(p.At)
	}
	a.Stalled = strings.EqualFold(strings.TrimSpace(a.ToStage), prnotice.StalledStage)
	return a
}

// firstNonEmpty returns the first argument that is not empty after trimming.
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
