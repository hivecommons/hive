package prnotice

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// Engine (hivecommons/hive#25213).
//
// Handle takes one observed transition and either parks it (a stage or
// health event, waiting out the settle window) or delivers it at once
// (merge and close). Flush is the periodic sweep: it sends due pending
// items whose stage visit is still the same, retries definite failures,
// and sends burst summaries whose period has ended.
//
// Both entry points take the clock from Options.Clock and the transport
// from Options.Sender, so tests drive time and observe exactly what was
// sent. The engine never imports a GitHub client: the transitions arrive
// from the hook layer (#25210 busy wiring) and the stage visit arrives
// through Flush's lookup.

// Clock is the engine's only source of time.
type Clock interface{ Now() time.Time }

// ClockFunc adapts a function to Clock.
type ClockFunc func() time.Time

// Now implements Clock.
func (f ClockFunc) Now() time.Time { return f() }

// Sender is the transport for one channel. It must return nil only when
// the channel accepted the notice; ErrRateLimited when the channel's own
// limit held it back; ErrDeliveryUnknown when it cannot tell whether the
// message went out (a timeout); and any other error for a definite
// failure, which the engine retries.
type Sender interface {
	Send(ref ChannelRef, title, body string, prio int) error
}

// SenderFunc adapts a function to Sender.
type SenderFunc func(ref ChannelRef, title, body string, prio int) error

// Send implements Sender.
func (f SenderFunc) Send(ref ChannelRef, title, body string, prio int) error {
	return f(ref, title, body, prio)
}

var (
	// ErrRateLimited marks a notice a channel's rate limit held back. It
	// is audited as rate_limit and left retryable.
	ErrRateLimited = errors.New("prnotice: channel rate limited the notice")
	// ErrDeliveryUnknown marks a send whose outcome cannot be known. It
	// is audited as delivery_unknown and never resent.
	ErrDeliveryUnknown = errors.New("prnotice: delivery outcome unknown")
)

// DefaultSettleWindow is the spec's default: a stage must hold for five
// minutes before its notice goes out. The caller's config overrides it.
const DefaultSettleWindow = 5 * time.Minute

// Options configures an Engine.
type Options struct {
	// Path is the store file; empty keeps it in memory (tests). The hive
	// passes DefaultPath.
	Path string
	// Clock defaults to time.Now.
	Clock Clock
	// Sender is required.
	Sender Sender
	// Audit receives one row per send and per suppression; nil drops them.
	Audit AuditFunc
	// SettleWindow is how long a stage must hold. Zero uses
	// DefaultSettleWindow; a negative value disables the settle wait.
	SettleWindow time.Duration
	// BurstThreshold is how many notices a channel may receive
	// individually inside one burst period before the rest are
	// summarised. Zero or less disables coalescing.
	BurstThreshold int
	// BurstPeriod is the coalescing window; zero defaults to
	// DefaultBurstPeriod when the threshold is set.
	BurstPeriod time.Duration
	// Enabled reports whether the hive has PR notices switched on. Nil
	// means enabled; the caller passes the owner's setting.
	Enabled func() bool
	// ChannelEnabled reports whether the hive can deliver on a channel.
	// Nil means every channel a preference names is enabled.
	ChannelEnabled func(ChannelRef) bool
	// Logger defaults to slog.Default.
	Logger *slog.Logger
}

// DefaultBurstPeriod is the spec's default coalescing window.
const DefaultBurstPeriod = 2 * time.Minute

// Engine is the notice store, the rules and the transport.
type Engine struct {
	mu     sync.Mutex
	store  *Store
	opts   Options
	clock  Clock
	sender Sender

	startedAt time.Time
	// lastStagePass is the newest stage pass the hive reported. Flush
	// waits for one stricter than startedAt: after a restart a pending
	// item is never checked against a stage record the previous process
	// wrote.
	lastStagePass time.Time
}

// New opens the store and returns an engine. In-flight ledger rows from a
// previous process are promoted to delivery_unknown and audited here.
func New(opts Options) (*Engine, error) {
	if opts.Sender == nil {
		return nil, errors.New("prnotice: Options.Sender is required")
	}
	if opts.Clock == nil {
		opts.Clock = ClockFunc(time.Now)
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.SettleWindow == 0 {
		opts.SettleWindow = DefaultSettleWindow
	}
	if opts.BurstThreshold > 0 && opts.BurstPeriod <= 0 {
		opts.BurstPeriod = DefaultBurstPeriod
	}
	e := &Engine{
		store:     OpenStore(opts.Path, opts.Logger),
		opts:      opts,
		clock:     opts.Clock,
		sender:    opts.Sender,
		startedAt: opts.Clock.Now(),
	}
	for _, entry := range e.store.PromotedInFlight() {
		ref := ChannelRefFromKey(entry.Channel)
		row := AuditRow{
			Action:     ActionSuppressed,
			Reason:     ReasonDeliveryUnknown,
			Detail:     "a send was in flight when the hive stopped",
			Channel:    ref.Key(),
			Occurrence: entry.Occurrence,
			Repo:       entry.Repo,
			Number:     entry.Number,
			Transition: entry.Transition,
			Event:      entry.Event,
			At:         e.clock.Now(),
		}
		for _, u := range entry.Users {
			row.User = u
			e.auditRow(row)
		}
	}
	return e, nil
}

// Store exposes the durable store for the settings, follow and digest
// surfaces (#25214, #25216, #25217).
func (e *Engine) Store() *Store { return e.store }

// MarkStagePass records that a stage pass completed at at. Flush refuses
// to settle a pending item until a pass has run since the engine started.
func (e *Engine) MarkStagePass(at time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if at.After(e.lastStagePass) {
		e.lastStagePass = at
	}
}

func (e *Engine) log() *slog.Logger { return e.opts.Logger }

func (e *Engine) enabled() bool {
	return e.opts.Enabled == nil || e.opts.Enabled()
}

func (e *Engine) stagePassedSinceStart() bool {
	return !e.lastStagePass.IsZero() && e.lastStagePass.After(e.startedAt)
}

// Attrs carries one observed transition. The keys match the hook payload
// attributes (#25210), so the hook action can fill them directly.
type Attrs struct {
	Repo       string
	Number     int
	Title      string
	URL        string
	Author     string
	AuthorKind string
	FromStage  string
	ToStage    string
	EnteredAt  time.Time
	Stalled    bool
	MergedBy   string
	MergePath  string
	ClosedBy   string
	// ObservedAt is when the hive saw the transition; it is the fallback
	// entered_at for an emitter that does not carry one.
	ObservedAt time.Time
	// Channels, when set, restricts delivery to these channel kinds. A hook
	// with params.channels fills it; an operator whose preference names a
	// channel outside the list is suppressed on that channel. Empty means
	// every channel the operator's preference names.
	Channels []string
}

// Handle takes one transition. A stage or health event that someone with
// the event enabled could hear about is parked until its settle window
// closes; merge and close are resolved and delivered now. It returns the
// number of channel sends it made (always zero for a parked event).
func (e *Engine) Handle(transition Transition, attrs Attrs) (int, error) {
	if !e.enabled() {
		return 0, nil
	}
	n, entered, ok, err := buildNotice(transition, attrs, e.clock.Now())
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, nil
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	if _, parks := pendingIdentity(n); parks {
		e.store.Prune(e.clock.Now())
		// Nobody configured for this event means nothing to park. A
		// later opt-in must not replay history. The operators the
		// audience turned away are audited now, as deliverLocked does
		// for a merge or close: every suppression writes its row.
		if recipients, suppressed := Audience(e.store.Users(), n, e.opts.ChannelEnabled); len(recipients) == 0 {
			now := e.clock.Now()
			for _, s := range suppressed {
				e.auditSuppression(n.Occurrence, n.Event, n.Repo, n.Number, []string{s.User}, s.Channel, s.Reason, s.Detail, now)
			}
			return 0, nil
		}
		item := newPending(n, entered, e.opts.SettleWindow)
		if e.opts.SettleWindow <= 0 {
			item.DueAt = entered
		}
		if item.Kind == "" {
			item.Kind = PendingStage
		}
		if err := e.store.PutPending(item); err != nil {
			return 0, fmt.Errorf("prnotice: parking %s: %w", n.Occurrence, err)
		}
		return 0, nil
	}

	e.store.MarkTerminal(TerminalRecord{
		Repo: n.Repo, Number: n.Number, Transition: string(transition), At: e.clock.Now(),
	})
	return e.deliverLocked(n, e.clock.Now()), nil
}

// buildNotice validates attrs and builds the notice and its entered_at.
// ok is false for a transition no operator event covers.
func buildNotice(transition Transition, attrs Attrs, now time.Time) (Notice, time.Time, bool, error) {
	repo := strings.TrimSpace(attrs.Repo)
	if repo == "" || attrs.Number <= 0 {
		return Notice{}, time.Time{}, false, fmt.Errorf("prnotice: transition %s needs a repo and a PR number", transition)
	}
	event, ok := EventFor(transition, attrs.ToStage)
	if !ok {
		return Notice{}, time.Time{}, false, nil
	}
	entered := attrs.EnteredAt
	if entered.IsZero() {
		entered = attrs.ObservedAt
	}
	if entered.IsZero() {
		entered = now
	}
	entered = entered.UTC()
	n := Notice{
		Occurrence: Occurrence(string(transition), repo, attrs.Number, attrs.ToStage, entered),
		Event:      event,
		Repo:       repo,
		Number:     attrs.Number,
		Title:      strings.TrimSpace(attrs.Title),
		URL:        strings.TrimSpace(attrs.URL),
		Author:     strings.TrimSpace(attrs.Author),
		AuthorKind: strings.TrimSpace(attrs.AuthorKind),
		Transition: string(transition),
		FromStage:  strings.TrimSpace(attrs.FromStage),
		ToStage:    strings.TrimSpace(attrs.ToStage),
		EnteredAt:  entered,
		Stalled:    attrs.Stalled || event == EventStalled,
		MergedBy:   strings.TrimSpace(attrs.MergedBy),
		MergePath:  strings.TrimSpace(attrs.MergePath),
		ClosedBy:   strings.TrimSpace(attrs.ClosedBy),
		Channels:   normalizeChannelKinds(attrs.Channels),
	}
	return n, entered, true, nil
}

// StartedAt reports when the engine opened. The flusher uses it to decide
// whether a stage pass has run since the process started: a pending item is
// never settled against a record the previous process wrote.
func (e *Engine) StartedAt() time.Time { return e.startedAt }

// StagePassPending reports whether Flush is still waiting for a stage pass
// recorded since the engine started.
func (e *Engine) StagePassPending() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return !e.stagePassedSinceStart()
}

// AuditRateLimited records that the hook layer's own rate limit held back a
// transition the operator route would otherwise have handled (#25215). It
// sends and parks nothing; it writes one notify_pr_suppressed row with
// reason rate_limit per operator and channel the notice would have reached,
// so the operator-facing audit explains the missing notice.
func (e *Engine) AuditRateLimited(transition Transition, attrs Attrs, detail string) {
	if !e.enabled() {
		return
	}
	n, _, ok, err := buildNotice(transition, attrs, e.clock.Now())
	if err != nil || !ok {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.clock.Now()
	recipients, suppressed := Audience(e.store.Users(), n, e.opts.ChannelEnabled)
	for _, s := range suppressed {
		e.auditSuppression(n.Occurrence, n.Event, n.Repo, n.Number, []string{s.User}, s.Channel, ReasonRateLimit, detail, now)
	}
	for _, r := range recipients {
		for _, ref := range r.Channels {
			e.auditSuppression(n.Occurrence, n.Event, n.Repo, n.Number, []string{r.User}, ref, ReasonRateLimit, detail, now)
		}
	}
}

// FlushResult reports what one Flush did.
type FlushResult struct {
	// Delivered is the number of channel sends (individual notices).
	Delivered int
	// Summaries is the number of burst summaries sent.
	Summaries int
	// Suppressed is the number of audits written for notices not sent.
	Suppressed int
	// Failed is the number of sends that failed and were left retryable.
	Failed int
	// Pending is the number of settle items still waiting.
	Pending int
	// Pruned is the number of aged rows dropped.
	Pruned int
}

// Flush settles and delivers what is due at now. lookup reports each PR's
// current stage visit; a pending item is delivered only if the visit is
// still the one it was parked for. Flush also retries definite failures
// and sends burst summaries whose period has ended.
func (e *Engine) Flush(now time.Time, lookup StageLookup) (FlushResult, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var res FlushResult
	now = now.UTC()

	if !e.enabled() {
		// PR notices were switched off while items were pending: they
		// must not arrive later, so drop them and say why.
		for _, p := range e.store.Pendings() {
			e.store.DeletePending(p.Occurrence)
			res.Suppressed += e.suppressPending(p, ReasonScope, "PR notices were switched off", now)
		}
		for _, w := range e.store.Bursts() {
			for _, it := range w.Items {
				e.auditSuppression(it.Occurrence, it.Event, it.Repo, it.Number, it.Users, ChannelRef{}, ReasonScope, "PR notices were switched off", now)
				res.Suppressed++
			}
			e.store.DeleteBurst(w.Channel)
		}
		return res, nil
	}

	res.Pruned = e.store.Prune(now)
	res.Summaries = e.flushDueSummaries(now)

	e.retryFailed(now, &res)

	pendings := e.store.Pendings()
	for _, p := range pendings {
		if now.Before(p.DueAt) {
			res.Pending++
			continue
		}
		if !e.stagePassedSinceStart() {
			// The pending item survived a restart (or no pass has run
			// yet): wait for a fresh stage read rather than trusting the
			// previous process's record.
			res.Pending++
			continue
		}
		visit, known := StageVisit{}, false
		if lookup != nil {
			visit, known = lookup(Key{Repo: p.Repo, Number: p.Number})
		}
		if !p.settledAt(visit, known) {
			e.store.DeletePending(p.Occurrence)
			detail := "the PR left the stage before the settle window closed"
			if p.Kind == PendingHealth {
				detail = "the PR is no longer stalled"
			}
			if !known {
				detail = "the PR's stage visit could not be confirmed"
			}
			res.Suppressed += e.suppressPending(p, ReasonSettle, detail, now)
			continue
		}
		e.store.DeletePending(p.Occurrence)
		res.Delivered += e.deliverLocked(noticeFromPending(p), now)
	}
	return res, nil
}

// deliverLocked resolves the audience and sends one notice per channel.
// Callers hold e.mu. It returns the number of channel sends.
func (e *Engine) deliverLocked(n Notice, now time.Time) int {
	recipients, suppressed := Audience(e.store.Users(), n, e.opts.ChannelEnabled)
	for _, s := range suppressed {
		ref := s.Channel
		e.auditSuppression(n.Occurrence, n.Event, n.Repo, n.Number, []string{s.User}, ref, s.Reason, s.Detail, now)
	}
	if len(recipients) == 0 {
		return 0
	}

	// One send per channel, naming every operator it is for.
	type group struct {
		ref   ChannelRef
		users []string
	}
	var order []string
	groups := map[string]*group{}
	for _, r := range recipients {
		for _, ref := range r.Channels {
			g, ok := groups[ref.Key()]
			if !ok {
				g = &group{ref: ref}
				groups[ref.Key()] = g
				order = append(order, ref.Key())
			}
			g.users = append(g.users, r.User)
		}
	}

	sends := 0
	for _, key := range order {
		g := groups[key]
		if e.deliverChannel(n, g.ref, g.users, now) {
			sends++
		}
	}
	return sends
}

// deliverChannel sends one occurrence on one channel, honouring the
// ledger and coalescing. It reports whether a send (individual or a fresh
// summary) happened.
func (e *Engine) deliverChannel(n Notice, ref ChannelRef, users []string, now time.Time) bool {
	key := LedgerKey(n.Occurrence, ref)
	cur, have := e.store.Ledger(key)
	if reason, blocked := ledgerBlocked(cur, have); blocked {
		e.auditSuppression(n.Occurrence, n.Event, n.Repo, n.Number, users, ref, reason, "occurrence already recorded for this channel", now)
		return false
	}
	title, body, prio := RenderTitle(n), RenderBody(n, users), PriorityFor(n)
	attempts := 0
	if have && cur.State == StateFailed && cur.Title != "" {
		// Retry exactly what was first attempted.
		title, body, prio = cur.Title, cur.Body, cur.Priority
		attempts = cur.Attempts
	}
	if ref.Kind == ChannelEmailDigest {
		e.sendDigest(n, ref, users, key, title, body, attempts, now)
		return true
	}
	if e.opts.BurstThreshold > 0 {
		return !e.coalesceOrSend(n, ref, users, key, title, body, prio, now)
	}
	e.sendRendered(n, ref, users, key, title, body, prio, attempts, now)
	return true
}

// sendRendered makes one channel send under the ledger's protection.
func (e *Engine) sendRendered(n Notice, ref ChannelRef, users []string, key, title, body string, prio, attempts int, now time.Time) {
	entry := LedgerEntry{
		State:      StateInFlight,
		Occurrence: n.Occurrence,
		Channel:    ref.Key(),
		Event:      n.Event,
		Repo:       n.Repo,
		Number:     n.Number,
		Transition: n.Transition,
		Users:      append([]string(nil), users...),
		Title:      title,
		Body:       body,
		Priority:   prio,
		Attempts:   attempts + 1,
		At:         now,
	}
	// Durable before the send: a crash from here on is delivery_unknown,
	// never a second attempt.
	if err := e.store.PutLedger(key, entry); err != nil {
		e.log().Error("pr notice ledger write failed; not sending", "channel", ref.Key(), "occurrence", n.Occurrence, "error", err)
		return
	}
	err := e.sender.Send(ref, title, body, prio)
	switch {
	case err == nil:
		entry.State = StateSent
		e.store.PutLedger(key, entry)
		e.auditSent(entry, ref, now)
	case errors.Is(err, ErrDeliveryUnknown):
		entry.State = StateUnknown
		entry.Detail = err.Error()
		e.store.PutLedger(key, entry)
		e.auditSuppression(n.Occurrence, n.Event, n.Repo, n.Number, users, ref, ReasonDeliveryUnknown, err.Error(), now)
	case errors.Is(err, ErrRateLimited):
		entry.State = StateFailed
		entry.Detail = err.Error()
		e.store.PutLedger(key, entry)
		e.auditSuppression(n.Occurrence, n.Event, n.Repo, n.Number, users, ref, ReasonRateLimit, err.Error(), now)
	default:
		entry.State = StateFailed
		entry.Detail = err.Error()
		e.store.PutLedger(key, entry)
		e.auditSuppression(n.Occurrence, n.Event, n.Repo, n.Number, users, ref, ReasonSendFailed, err.Error(), now)
	}
}

// sendDigest adds one item per operator to the email digest. The digest
// is the channel's delivery: #25214 reads the items back, sends them, and
// clears them only after the digest went out.
func (e *Engine) sendDigest(n Notice, ref ChannelRef, users []string, key, title, body string, attempts int, now time.Time) {
	entry := LedgerEntry{
		State:      StateInFlight,
		Occurrence: n.Occurrence,
		Channel:    ref.Key(),
		Event:      n.Event,
		Repo:       n.Repo,
		Number:     n.Number,
		Transition: n.Transition,
		Users:      append([]string(nil), users...),
		Title:      title,
		Body:       body,
		Priority:   PriorityFor(n),
		Attempts:   attempts + 1,
		At:         now,
	}
	if err := e.store.PutLedger(key, entry); err != nil {
		e.log().Error("pr notice digest ledger write failed; not queueing", "occurrence", n.Occurrence, "error", err)
		return
	}
	var firstErr error
	for _, u := range users {
		if err := e.store.AddDigest(u, DigestItem{
			Occurrence: n.Occurrence,
			Repo:       n.Repo,
			Number:     n.Number,
			Title:      title,
			Body:       body,
			At:         now,
		}); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if firstErr != nil {
		entry.State = StateFailed
		entry.Detail = firstErr.Error()
		e.store.PutLedger(key, entry)
		e.auditSuppression(n.Occurrence, n.Event, n.Repo, n.Number, users, ref, ReasonSendFailed, firstErr.Error(), now)
		return
	}
	entry.State = StateSent
	e.store.PutLedger(key, entry)
	e.auditSent(entry, ref, now)
}

// retryFailed re-sends the definite failures, then gives up on entries
// that have used their attempts.
func (e *Engine) retryFailed(now time.Time, res *FlushResult) {
	for _, entry := range e.store.LedgerEntries(StateFailed) {
		ref := ChannelRefFromKey(entry.Channel)
		if entry.Attempts >= maxSendAttempts {
			entry.State = StateUnknown
			entry.Detail = fmt.Sprintf("gave up after %d attempts", entry.Attempts)
			e.store.PutLedger(LedgerKey(entry.Occurrence, ref), entry)
			e.auditSuppression(entry.Occurrence, entry.Event, entry.Repo, entry.Number, entry.Users, ref, ReasonDeliveryUnknown, entry.Detail, now)
			res.Suppressed++
			continue
		}
		n := Notice{
			Occurrence: entry.Occurrence,
			Event:      entry.Event,
			Repo:       entry.Repo,
			Number:     entry.Number,
			Transition: entry.Transition,
		}
		key := LedgerKey(entry.Occurrence, ref)
		if ref.Kind == ChannelEmailDigest {
			e.sendDigest(n, ref, entry.Users, key, entry.Title, entry.Body, entry.Attempts, now)
			continue
		}
		e.sendRendered(n, ref, entry.Users, key, entry.Title, entry.Body, entry.Priority, entry.Attempts, now)
		after, _ := e.store.Ledger(key)
		switch after.State {
		case StateFailed:
			res.Failed++
		case StateSent:
			res.Delivered++
		}
	}
}

// suppressPending resolves who would have heard about p and audits the
// suppression for each of them. It returns the number of rows written.
func (e *Engine) suppressPending(p PendingItem, reason Reason, detail string, now time.Time) int {
	n := noticeFromPending(p)
	recipients, suppressed := Audience(e.store.Users(), n, e.opts.ChannelEnabled)
	rows := 0
	for _, s := range suppressed {
		e.auditSuppression(n.Occurrence, n.Event, n.Repo, n.Number, []string{s.User}, s.Channel, s.Reason, s.Detail, now)
		rows++
	}
	for _, r := range recipients {
		channels := r.Channels
		if len(channels) == 0 {
			channels = []ChannelRef{{}}
		}
		for _, ref := range channels {
			e.auditSuppression(n.Occurrence, n.Event, n.Repo, n.Number, []string{r.User}, ref, reason, detail, now)
			rows++
		}
	}
	return rows
}

func (e *Engine) auditSent(entry LedgerEntry, ref ChannelRef, now time.Time) {
	row := AuditRow{
		Action:     ActionSent,
		Channel:    ref.Key(),
		Occurrence: entry.Occurrence,
		Repo:       entry.Repo,
		Number:     entry.Number,
		Transition: entry.Transition,
		Event:      entry.Event,
		At:         now,
	}
	for _, u := range entry.Users {
		row.User = u
		e.auditRow(row)
	}
	if len(entry.Users) == 0 {
		e.auditRow(row)
	}
}

func (e *Engine) auditSuppression(occurrence, event, repo string, number int, users []string, ref ChannelRef, reason Reason, detail string, now time.Time) {
	row := AuditRow{
		Action:     ActionSuppressed,
		Reason:     reason,
		Detail:     detail,
		Channel:    ref.Key(),
		Occurrence: occurrence,
		Repo:       repo,
		Number:     number,
		Event:      event,
		At:         now,
	}
	for _, u := range users {
		row.User = u
		e.auditRow(row)
	}
	if len(users) == 0 {
		e.auditRow(row)
	}
}

// PriorityFor is the priority a notice's event carries.
func PriorityFor(n Notice) int {
	switch n.Event {
	case EventMerged, EventClosed:
		return PriorityHigh
	default:
		return PriorityDefault
	}
}
