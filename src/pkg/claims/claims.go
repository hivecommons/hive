// Package claims is the hub's ledger of WHO is working an issue before any
// pull request exists (hivecommons/hive#8380).
//
// The duplicate-PR claim ledger in pkg/github suppresses an issue once an open
// or recently-merged PR references it. That protects the end of the pipeline.
// The window this package covers is the one in front of it: a human, one of the
// hive's own agents, a relay contributor, or an outside bot has STARTED on an
// issue and nothing marks it yet, so a second worker sees it as free.
//
// A claim is (issue, holder, kind, expiry). Kinds are ranked so that a person
// or the hive's own agent can take an item over from a relay contributor or an
// external bot without waiting for its lease to lapse — and the transfer is
// reported back to the hub so the displaced worker is yanked onto other work
// rather than left finishing something nobody will merge.
//
// The ledger is pure state plus persistence. Side effects (GitHub comments and
// labels, yanking a relay) are the hub's, delivered through Hooks so this
// package stays testable without a network.
package claims

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Kind is who holds a claim. Rank order (highest first): KindHuman,
// KindAgent, KindContributor, KindExternal. A higher-ranked claimant takes an
// issue over from a lower-ranked holder immediately; same-rank contention
// warns unless forced; a lower-ranked claimant is refused.
type Kind string

const (
	// KindHuman is a person acting directly: dashboard, hivectl, an `/claim`
	// comment, or their own IDE/CLI session running under their login.
	KindHuman Kind = "human"
	// KindAgent is one of this hive's own agents, claimed by the hub on the
	// agent's first start signal on an issue a kick listed to it (#10527).
	KindAgent Kind = "agent"
	// KindContributor is a relay contributor ("clanker") the hub dispatched
	// the issue to over the contribute WebSocket.
	KindContributor Kind = "contributor"
	// KindExternal is any other bot working the tracker on its own.
	KindExternal Kind = "external"
)

// rank returns a comparable precedence; higher wins. Unknown kinds rank
// lowest so a malformed record can never displace a real claimant.
func (k Kind) rank() int {
	switch k {
	case KindHuman:
		return 4
	case KindAgent:
		return 3
	case KindContributor:
		return 2
	case KindExternal:
		return 1
	}
	return 0
}

// Valid reports whether k is one of the four defined kinds.
func (k Kind) Valid() bool { return k.rank() > 0 }

// Outranks reports whether k takes precedence over other.
func (k Kind) Outranks(other Kind) bool { return k.rank() > other.rank() }

// ParseKind accepts the wire spelling of a Kind.
func ParseKind(s string) (Kind, bool) {
	k := Kind(strings.ToLower(strings.TrimSpace(s)))
	return k, k.Valid()
}

// Claim is one live hold on an issue.
type Claim struct {
	// Repo is the issue's repository as "owner/repo".
	Repo string `json:"repo"`
	// Issue is the issue number.
	Issue int `json:"issue"`
	// Holder is the display identity — a GitHub login for humans and
	// external bots, the agent name for hive agents, the contributor's login
	// for relay contributors.
	Holder string `json:"holder"`
	// HolderID is the identity the hub needs to act on the holder: the
	// contribute-hub identity (contributor id plus session) for relay
	// contributors so a preempted one can be yanked, the agent name for hive
	// agents. Empty for humans and external bots.
	HolderID string `json:"holder_id,omitempty"`
	// Kind ranks the holder; see Kind.
	Kind Kind `json:"kind"`
	// Session distinguishes two sessions acting as one login (an operator
	// running two Claude Code / Copilot CLI sessions). Optional.
	Session string `json:"session,omitempty"`
	// Hive names the hive that recorded the claim, for the marker comment.
	Hive string `json:"hive,omitempty"`
	// Tier is a relay contributor's trust tier when the claim was taken; it
	// is stamped as tier= in a contributor marker. Empty for other kinds.
	Tier string `json:"tier,omitempty"`
	// Verified records that the contributor had proven ownership of the
	// GitHub login (reissue-token flow) when the claim was taken; stamped as
	// verified= in a contributor marker.
	Verified bool `json:"verified,omitempty"`
	// PRStarted records PR evidence behind an agent claim: the agent's
	// `hive-open-pr --issues` request named the issue, or its start marker
	// named a branch / pull request. It is what derives
	// stage/030-pr-in-progress; a claim without it derives
	// stage/020-claimed whatever its Kind (hivecommons/hive#13069). Once set
	// it stays for the claim's life — a renewal never clears it.
	PRStarted bool `json:"pr_started,omitempty"`
	// PRRepo / PRNumber name the open pull request a claim is held for once
	// its holder's lease ended with that PR covering the issue
	// (hivecommons/hive#17300, HoldForPR). Zero for every other claim.
	PRRepo   string `json:"pr_repo,omitempty"`
	PRNumber int    `json:"pr_number,omitempty"`
	// ClaimedAt is when the current holder took the claim.
	ClaimedAt time.Time `json:"claimed_at"`
	// RenewedAt is when that holder last renewed it; zero before the first
	// renewal.
	RenewedAt time.Time `json:"renewed_at,omitzero"`
	// ExpiresAt is when the claim lapses unless renewed.
	ExpiresAt time.Time `json:"expires_at"`
	// Forced records that the current holder took a same-rank claim with
	// --force.
	Forced bool `json:"forced,omitempty"`
	// TakenFrom is the holder this claim displaced, if any.
	TakenFrom string `json:"taken_from,omitempty"`
	// TakenFromKind is the kind of the displaced holder.
	TakenFromKind Kind `json:"taken_from_kind,omitempty"`
}

// Key is the canonical "owner/repo#N" work-item key shared with the lease and
// PR-claim ledgers.
func (c Claim) Key() string { return Key(c.Repo, c.Issue) }

// Expired reports whether the claim has lapsed at now.
func (c Claim) Expired(now time.Time) bool { return !now.Before(c.ExpiresAt) }

// Key builds the canonical work-item key.
func Key(repo string, issue int) string { return repo + "#" + fmt.Sprint(issue) }

// Attempt is one agent claim on an issue, remembered after the claim itself
// ends so the escalation gate (#10527) can tell an agent re-claiming an issue
// it already held, with nothing moving in between, from a healthy long fix.
type Attempt struct {
	// Holder is the agent that claimed.
	Holder string `json:"holder"`
	// ClaimedAt is when the claim was taken.
	ClaimedAt time.Time `json:"claimed_at"`
	// EndedAt is when the claim ended; zero while it is live.
	EndedAt time.Time `json:"ended_at,omitempty"`
	// Ended is how it ended: "expired", a release reason, or "taken over by
	// <holder>".
	Ended string `json:"ended,omitempty"`
	// BlockedByPR is the open pull request that made the hive refuse this
	// claim's own pull request, because both edit the same files. The claim's
	// work was finished, so Stall does not count it. Zero for other claims.
	BlockedByPR int `json:"blocked_by_pr,omitempty"`
	// DraftPushed reports that the holder pushed to the draft pull request
	// covering the issue while it held the claim. The claim moved the work,
	// so Stall starts the lane's run over after it.
	DraftPushed bool `json:"draft_pushed,omitempty"`
}

// AttemptRetention is how long an agent's claim attempts are remembered. A
// run of claims spread over more than this is not treated as one stall.
const AttemptRetention = 7 * 24 * time.Hour

// Stall is the most recent run of claims one agent made on an issue that is
// free again — the shape the escalation gate (#10527) checks for progress.
type Stall struct {
	Repo   string
	Issue  int
	Holder string
	// Attempts are the holder's trailing claims on the issue, oldest first.
	Attempts []Attempt
}

// Key is the canonical "owner/repo#N" key of the stalled issue.
func (s Stall) Key() string { return Key(s.Repo, s.Issue) }

// Since is when the run began. Progress on the issue after it breaks the run.
func (s Stall) Since() time.Time {
	if len(s.Attempts) == 0 {
		return time.Time{}
	}
	return s.Attempts[0].ClaimedAt
}

// Listing is a kick naming an issue to one of the hive's agents (#10527).
//
// A kick lists up to governor.kick_limits.max_issues issues, and the agent
// starts on at most a few of them, so a listing is not a claim: it posts no
// GitHub comment and is not an Attempt. It holds the issue back from other
// agents' kicks, not from workers, until the kick ends or DefaultListedTTL
// elapses. The agent's first start signal on the issue (a comment, a label
// or claim request, a pull-request request) can become a real claim within
// the agent claim TTL after the kick.
type Listing struct {
	Repo   string `json:"repo"`
	Issue  int    `json:"issue"`
	Holder string `json:"holder"`
	// ListedAt is when the kick was delivered.
	ListedAt time.Time `json:"listed_at"`
	// ExpiresAt is when other agents' kicks may name the issue again.
	ExpiresAt time.Time `json:"expires_at"`
}

// Key is the canonical "owner/repo#N" key of the listed issue.
func (li Listing) Key() string { return Key(li.Repo, li.Issue) }

// Expired reports whether the listing's hold has lapsed at now.
func (li Listing) Expired(now time.Time) bool { return !now.Before(li.ExpiresAt) }

// DefaultListedTTL caps the hold when no turn-end signal arrives.
const DefaultListedTTL = 30 * time.Minute

// Request is one attempt to claim an issue.
type Request struct {
	Repo     string
	Issue    int
	Holder   string
	HolderID string
	Kind     Kind
	Session  string
	// Tier and Verified describe a relay contributor holder; see Claim.
	Tier     string
	Verified bool
	// PRStarted is the PR evidence behind an agent start signal; see
	// Claim.PRStarted.
	PRStarted bool
	// Readmit marks a re-record of a claim whose holder was already admitted
	// and still holds a live lease on the item (the claim lapsed while the
	// forge was unreachable, hivecommons/hive#22701). The admission check
	// treats it as a renewal, not a fresh dispatch: the holder's own open PR
	// must not refuse it. Unlike PRStarted it records no PR evidence.
	Readmit bool
	// SkipAdmission records the claim without the admission check, which
	// reads the forge (hivecommons/hive#28202). It is for a Readmit whose
	// check could not reach the forge: the holder's live lease proves it was
	// admitted. Ranking is unchanged, so a claim of equal or higher rank
	// another holder has still stands, and the next renewal that reaches the
	// forge runs the full check.
	SkipAdmission bool
	// TTL overrides the ledger's default for the Kind. Zero means default;
	// values above MaxTTL are clamped.
	TTL time.Duration
	// Force transfers a same-rank claim instead of warning.
	Force bool
	// ClaimedAt backdates a new KindHuman claim to when the person made it
	// outside the ledger (the forge signal's time: a `/claim` comment, the
	// assignment, the hand-applied label; hivecommons/hive#22182,
	// hivecommons/hive#22377). Zero, a future time, or any other Kind means
	// now. The expiry still runs from now, so an old claim is not recorded
	// already lapsed.
	ClaimedAt time.Time
}

// Outcome is what a Request did.
type Outcome string

const (
	// OutcomeClaimed: the issue was free and is now held by the requester.
	OutcomeClaimed Outcome = "claimed"
	// OutcomeRenewed: the requester already held it; the expiry moved out.
	OutcomeRenewed Outcome = "renewed"
	// OutcomeTakenOver: a lower-ranked holder (or same rank, forced) was
	// displaced. Result.Previous names them; the hub must preempt them.
	OutcomeTakenOver Outcome = "taken_over"
	// OutcomeHeld: a same-rank holder has it and Force was false. Nothing
	// changed; the caller should warn.
	OutcomeHeld Outcome = "held"
	// OutcomeRefused: a higher-ranked holder has it. Nothing changed.
	OutcomeRefused Outcome = "refused"
)

// Changed reports whether the outcome altered the ledger.
func (o Outcome) Changed() bool {
	return o == OutcomeClaimed || o == OutcomeRenewed || o == OutcomeTakenOver
}

// Result reports the outcome and the claim state after it.
type Result struct {
	Outcome Outcome
	Claim   Claim
	// Previous is the displaced (taken_over) or blocking (held/refused)
	// holder's claim, when there was one.
	Previous *Claim
	// Reason explains an admission refusal, which has no blocking holder.
	Reason string
}

// Hooks are the hub-side side effects, all optional. They run after the
// ledger has been updated and persisted, outside its lock.
type Hooks struct {
	// OnClaimed fires for OutcomeClaimed and OutcomeRenewed.
	OnClaimed func(Claim, Outcome)
	// OnTakenOver fires for OutcomeTakenOver with the new claim and the one it
	// displaced. This is where the hub yanks a relay contributor or drops an
	// agent's item, and posts the takeover comment.
	OnTakenOver func(now, previous Claim)
	// OnReleased fires when a claim is released explicitly or by expiry.
	OnReleased func(Claim, string)
	// OnOwnerOverride fires after OnReleased when ForceReleaseClaim drops a
	// claim on a hive owner's behalf, with the owner as actor. The actor is
	// passed by the caller that verified it, never parsed out of the
	// free-text reason, so a release reason cannot attribute an override to
	// someone who did not make it (hivecommons/hive#24823).
	OnOwnerOverride func(c Claim, actor, reason string)
}

// Policy sets TTLs.
type Policy struct {
	// TTL is the default hold for each kind. Missing kinds fall back to
	// Default.
	TTL map[Kind]time.Duration
	// Default is the TTL used when TTL has no entry for a kind.
	Default time.Duration
	// MaxTTL clamps requested TTLs. Zero means no clamp.
	MaxTTL time.Duration
}

const (
	// DefaultHumanTTL is how long a person's claim lasts unrenewed.
	DefaultHumanTTL = 4 * time.Hour
	// DefaultAgentTTL bounds a hive agent's claim; a kick that never reports
	// back should not hold an issue for a day.
	DefaultAgentTTL = 2 * time.Hour
	// DefaultContributorTTL matches the relay task lease (wsTaskTimeout) so a
	// contributor's claim and lease expire together.
	DefaultContributorTTL = 15 * time.Minute
	// DefaultExternalTTL is the hold an outside bot gets.
	DefaultExternalTTL = 4 * time.Hour
	// DefaultMaxTTL clamps any requested TTL.
	DefaultMaxTTL = 24 * time.Hour
)

// DefaultPolicy is used when the operator configures nothing.
func DefaultPolicy() Policy {
	return Policy{
		TTL: map[Kind]time.Duration{
			KindHuman:       DefaultHumanTTL,
			KindAgent:       DefaultAgentTTL,
			KindContributor: DefaultContributorTTL,
			KindExternal:    DefaultExternalTTL,
		},
		Default: DefaultHumanTTL,
		MaxTTL:  DefaultMaxTTL,
	}
}

// PolicyWith returns DefaultPolicy overridden by any positive durations.
// Zero values keep the default, so operators only set what they change.
func PolicyWith(human, agent, contributor, max time.Duration) Policy {
	p := DefaultPolicy()
	if human > 0 {
		p.TTL[KindHuman] = human
		p.Default = human
	}
	if agent > 0 {
		p.TTL[KindAgent] = agent
	}
	if contributor > 0 {
		p.TTL[KindContributor] = contributor
	}
	if max > 0 {
		p.MaxTTL = max
	}
	return p
}

func (p Policy) ttlFor(k Kind, requested time.Duration) time.Duration {
	d := requested
	if d <= 0 {
		if v, ok := p.TTL[k]; ok && v > 0 {
			d = v
		} else if p.Default > 0 {
			d = p.Default
		} else {
			d = DefaultHumanTTL
		}
	}
	if p.MaxTTL > 0 && d > p.MaxTTL {
		d = p.MaxTTL
	}
	return d
}

// Ledger holds live claims, persists them, and applies precedence.
// It maintains at most one live claim per (repo, issue) pair: a Claim either
// renews an existing holder's TTL, displaces (takes over) a lower-ranked holder,
// is held by same-rank contention, or is refused by higher rank. Two live
// ledger claims never coexist on one issue. The hive/claimed-by-<who> label
// mirrors the single live claim but reconciles stale remnants and hand-applied
// labels: co-party claimed-by-* labels on the same issue therefore only arise
// from manual label application or persistent debris from a previous holder,
// not because the ledger models concurrent co-parties.
type Ledger struct {
	mu     sync.Mutex
	claims map[string]Claim
	// handedBack holds the last person's claim an owner ended by hand per issue
	// key (handed_back.go).
	handedBack map[string]HandedBack
	// personRuleSince is when the no-evidence rule first judged a person's
	// claim on this ledger (handed_back.go).
	personRuleSince time.Time
	// attempts holds every agent claim per issue key, oldest first, pruned
	// after AttemptRetention.
	attempts map[string][]Attempt
	// escalated maps an issue key to the Since of the last stall escalated
	// on it, so one run is escalated once however often it is observed.
	escalated map[string]time.Time
	// listed holds the kick listings (#10527) by issue key.
	listed map[string]Listing
	// endedKicks covers delivery notifications that arrive after the turn end.
	endedKicks map[string][]kickTurn
	// trail holds the actor trail per issue key (trail.go): the middle
	// pipeline stages the claim gate's record makes visible.
	trail       map[string][]TrailEntry
	path        string
	policy      Policy
	hooks       Hooks
	now         func() time.Time
	hive        string
	admit       func(Request) (string, error)
	commitCheck func(Claim) (string, error)
}

// ErrInvalid is returned for requests missing a repo, issue, holder or kind.
var ErrInvalid = errors.New("claims: invalid request")

// New creates a ledger persisted at path (empty disables persistence) and
// loads any existing file. A corrupt file returns an error; the ledger is
// still usable and the next save overwrites the file.
func New(path string, policy Policy, hooks Hooks) (*Ledger, error) {
	if policy.TTL == nil && policy.Default == 0 {
		policy = DefaultPolicy()
	}
	l := &Ledger{
		claims:     map[string]Claim{},
		attempts:   map[string][]Attempt{},
		escalated:  map[string]time.Time{},
		listed:     map[string]Listing{},
		endedKicks: map[string][]kickTurn{},
		trail:      map[string][]TrailEntry{},
		handedBack: map[string]HandedBack{},
		path:       path,
		policy:     policy,
		hooks:      hooks,
		// UTC, not the process's local clock: every instant the ledger
		// RECORDS (ClaimedAt, ExpiresAt, listing and trail times) is derived
		// from this clock and is serialized straight into /api/claims and the
		// persisted ledger. With time.Now the host's zone leaked into those
		// fields, so one record read `claimed_at: ...Z` next to
		// `expires_at: ...-05:00` and an operator (or any reader that drops
		// the offset) saw a live claim as expired HOURS early — the hive's own
		// hive read a PR-held claim as "expired three hours ago" at 13:10Z
		// when it was live until 15:08Z. Comparisons were always absolute, so
		// this changes presentation only, never liveness.
		now: func() time.Time { return time.Now().UTC() },
	}
	err := l.load()
	return l, err
}

// SetHive records the hive identity written into new claims.
func (l *Ledger) SetHive(name string) {
	l.mu.Lock()
	l.hive = name
	l.mu.Unlock()
}

// SetHooks replaces the side-effect hooks. The hub wires them after
// construction because the hooks close over the dashboard, which is built
// after the ledger.
func (l *Ledger) SetHooks(h Hooks) {
	l.mu.Lock()
	l.hooks = h
	l.mu.Unlock()
}

// SetPolicy replaces the TTL policy so a config change applies without a
// restart (hivecommons/hive#10981). Claims made or renewed afterwards use the
// new lifetimes; live claims keep the expiry they already have.
func (l *Ledger) SetPolicy(p Policy) {
	if l == nil {
		return
	}
	if p.TTL == nil && p.Default == 0 {
		p = DefaultPolicy()
	}
	l.mu.Lock()
	l.policy = p
	l.mu.Unlock()
}

// SetAdmissionCheck installs a non-human claim gate. An empty reason admits
// the request; an error leaves the ledger unchanged. The check runs outside
// the ledger lock so a forge lookup never blocks other ledger operations.
func (l *Ledger) SetAdmissionCheck(check func(Request) (string, error)) {
	l.mu.Lock()
	l.admit = check
	l.mu.Unlock()
}

// AdmissionCheckInstalled reports whether automated claims have an admission
// check. It is a snapshot; callers must not remove the check while dispatching.
func (l *Ledger) AdmissionCheckInstalled() bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.admit != nil
}

// SetCommitCheck installs a local-only, atomic admission reservation. It runs
// under the claim mutex for a new automated holder, after all remote admission
// reads. It must not call this ledger or perform remote I/O.
func (l *Ledger) SetCommitCheck(check func(Claim) (string, error)) {
	l.mu.Lock()
	l.commitCheck = check
	l.mu.Unlock()
}

// SetNow overrides the clock. Intended for tests.
func (l *Ledger) SetNow(fn func() time.Time) {
	l.mu.Lock()
	l.now = fn
	l.mu.Unlock()
}

// Claim applies a Request under the precedence rules. Hooks run after the
// state change is persisted.
func (l *Ledger) Claim(req Request) (Result, error) {
	return l.claim(req, false)
}

func (l *Ledger) claim(req Request, onStart bool) (Result, error) {
	req.Repo = strings.TrimSpace(req.Repo)
	req.Holder = strings.TrimSpace(req.Holder)
	if l == nil || req.Repo == "" || req.Issue <= 0 || req.Holder == "" || !req.Kind.Valid() {
		return Result{}, ErrInvalid
	}
	l.mu.Lock()
	check := l.admit
	l.mu.Unlock()
	if check != nil && req.Kind != KindHuman && !req.SkipAdmission {
		reason, err := check(req)
		if err != nil {
			return Result{}, err
		}
		if reason != "" {
			return Result{Outcome: OutcomeRefused, Reason: reason}, nil
		}
	}
	l.mu.Lock()
	now := l.now()
	key := Key(req.Repo, req.Issue)
	// Admission can take time. A listing may have ended and another worker
	// may have claimed the issue while the agent's start was being checked.
	if onStart && !l.canClaimOnStartLocked(key, req.Holder, now) {
		l.mu.Unlock()
		return Result{}, nil
	}
	expired := l.expireLocked(now)
	ttl := l.policy.ttlFor(req.Kind, req.TTL)
	claimedAt := now
	if req.Kind == KindHuman && !req.ClaimedAt.IsZero() && req.ClaimedAt.Before(now) {
		claimedAt = req.ClaimedAt
	}
	next := Claim{
		Repo: req.Repo, Issue: req.Issue,
		Holder: req.Holder, HolderID: req.HolderID, Kind: req.Kind,
		Session: req.Session, Hive: l.hive,
		Tier: req.Tier, Verified: req.Verified, PRStarted: req.PRStarted,
		ClaimedAt: claimedAt, ExpiresAt: now.Add(ttl),
	}
	prev, held := l.claims[key]
	newHolder := !held || (!sameHolder(prev, req) &&
		(req.Kind.Outranks(prev.Kind) || req.Kind.rank() == prev.Kind.rank() && req.Force))
	if newHolder && req.Kind != KindHuman && l.commitCheck != nil {
		reason, err := l.commitCheck(next)
		if err != nil || reason != "" {
			if len(expired) > 0 {
				if saveErr := l.saveLocked(); saveErr != nil && err == nil {
					err = saveErr
				}
			}
			hooks := l.hooks
			l.mu.Unlock()
			fireExpired(hooks, expired)
			return Result{Outcome: OutcomeRefused, Reason: reason}, err
		}
	}
	var res Result
	switch {
	case !held:
		l.claims[key] = next
		res = Result{Outcome: OutcomeClaimed, Claim: next}
		l.recordAttemptLocked(next)
		l.recordTrailLocked(key, TrailEntry{Stage: TrailStageClaimed, Role: TrailRoleClaim, Actor: next.Holder, At: claimedAt})
	case sameHolder(prev, req):
		prev.ExpiresAt, prev.RenewedAt = now.Add(ttl), now
		prev.PRStarted = prev.PRStarted || req.PRStarted
		l.claims[key] = prev
		res = Result{Outcome: OutcomeRenewed, Claim: prev}
	case req.Kind.Outranks(prev.Kind), req.Kind.rank() == prev.Kind.rank() && req.Force:
		next.Forced = req.Force && req.Kind.rank() == prev.Kind.rank()
		next.TakenFrom, next.TakenFromKind = prev.Holder, prev.Kind
		l.claims[key] = next
		p := prev
		res = Result{Outcome: OutcomeTakenOver, Claim: next, Previous: &p}
		l.endAttemptLocked(prev, "taken over by "+req.Holder, now)
		l.recordAttemptLocked(next)
		l.recordTrailLocked(key, TrailEntry{Stage: TrailStageClaimed, Role: TrailRoleClaim, Actor: next.Holder, At: claimedAt})
	case req.Kind.rank() == prev.Kind.rank():
		p := prev
		res = Result{Outcome: OutcomeHeld, Claim: prev, Previous: &p}
	default:
		p := prev
		res = Result{Outcome: OutcomeRefused, Claim: prev, Previous: &p}
	}
	if res.Outcome.Changed() {
		delete(l.listed, key)
	}
	var saveErr error
	if res.Outcome.Changed() || len(expired) > 0 {
		saveErr = l.saveLocked()
	}
	if res.Outcome.Changed() {
		expired = dropExpiredKey(expired, res.Claim.Key())
	}
	hooks := l.hooks
	l.mu.Unlock()

	fireExpired(hooks, expired)
	switch res.Outcome {
	case OutcomeClaimed, OutcomeRenewed:
		if hooks.OnClaimed != nil {
			hooks.OnClaimed(res.Claim, res.Outcome)
		}
	case OutcomeTakenOver:
		if hooks.OnTakenOver != nil {
			hooks.OnTakenOver(res.Claim, *res.Previous)
		}
	}
	return res, saveErr
}

// ExtendHeld extends the TTL of the live claim on key when holderID still
// holds it, without running the admission check (hivecommons/hive#22701). A
// lease renewal uses it when the admission check could not reach the forge:
// the holder already passed admission, so a rate limit or outage must not let
// its claim lapse while the work continues. The next renewal that reaches the
// forge runs the full check again, so a person's claim still preempts
// (hivecommons/hive#18899). Returns false when there is no live claim on key
// or another holder has it. Hooks do not fire: nothing about the claim
// changed but its expiry.
func (l *Ledger) ExtendHeld(key, holderID string) (Claim, bool) {
	if l == nil || key == "" || holderID == "" {
		return Claim{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	c, ok := l.claims[key]
	if !ok || c.Expired(now) || c.HolderID != holderID {
		return Claim{}, false
	}
	c.ExpiresAt = now.Add(l.policy.ttlFor(c.Kind, 0))
	l.claims[key] = c
	_ = l.saveLocked()
	return c, true
}

func sameHolder(c Claim, req Request) bool {
	if c.Kind != req.Kind || c.Holder != req.Holder {
		return false
	}
	if req.Session != "" || c.Session != "" {
		return c.Session == req.Session
	}
	return true
}

func dropExpiredKey(expired []Claim, key string) []Claim {
	if len(expired) == 0 || key == "" {
		return expired
	}
	out := expired[:0]
	for _, c := range expired {
		if c.Key() != key {
			out = append(out, c)
		}
	}
	return out
}

// Release drops the claim on an issue. by is the identity asking; a claim is
// released when by holds it or byKind outranks the holder (a human can
// release a contributor's claim). The reason is passed to OnReleased.
func (l *Ledger) Release(repo string, issue int, by string, byKind Kind, reason string) (Claim, bool, error) {
	if l == nil {
		return Claim{}, false, nil
	}
	l.mu.Lock()
	now := l.now()
	expired := l.expireLocked(now)
	key := Key(strings.TrimSpace(repo), issue)
	c, ok := l.claims[key]
	if !ok {
		if len(expired) > 0 {
			_ = l.saveLocked()
		}
		hooks := l.hooks
		l.mu.Unlock()
		fireExpired(hooks, expired)
		return Claim{}, false, nil
	}
	if !(c.Holder == by || (byKind.Valid() && byKind.Outranks(c.Kind))) {
		hooks := l.hooks
		l.mu.Unlock()
		fireExpired(hooks, expired)
		return c, false, fmt.Errorf("claims: %s is held by %s (%s)", key, c.Holder, c.Kind)
	}
	delete(l.claims, key)
	l.endAttemptLocked(c, reason, now)
	err := l.saveLocked()
	hooks := l.hooks
	l.mu.Unlock()
	fireExpired(hooks, expired)
	if hooks.OnReleased != nil {
		hooks.OnReleased(c, reason)
	}
	return c, true, err
}

// ForceRelease drops a claim regardless of who holds it — the operator
// override behind DELETE /api/claims with owner credentials.
func (l *Ledger) ForceRelease(repo string, issue int, reason string) (Claim, bool) {
	if l == nil {
		return Claim{}, false
	}
	l.mu.Lock()
	key := Key(strings.TrimSpace(repo), issue)
	c, ok := l.claims[key]
	if ok {
		delete(l.claims, key)
		l.endAttemptLocked(c, reason, l.now())
		_ = l.saveLocked()
	}
	hooks := l.hooks
	l.mu.Unlock()
	if ok && hooks.OnReleased != nil {
		hooks.OnReleased(c, reason)
	}
	return c, ok
}

// ForceReleaseClaim drops c only while it is still the claim the ledger
// holds for its issue, whoever holds it: an owner override decided against
// that exact claim (an owner's `/unclaim` comment read after it was taken,
// hivecommons/hive#24823) never releases a renewal's successor or a takeover
// that landed meanwhile. actor is the verified owner making the override; when
// non-empty, OnOwnerOverride fires with it after OnReleased. It reports
// whether c was released.
func (l *Ledger) ForceReleaseClaim(c Claim, actor, reason string) bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	current, ok := l.claims[c.Key()]
	if !ok || current != c {
		l.mu.Unlock()
		return false
	}
	delete(l.claims, c.Key())
	l.endAttemptLocked(c, reason, l.now())
	_ = l.saveLocked()
	hooks := l.hooks
	l.mu.Unlock()
	if hooks.OnReleased != nil {
		hooks.OnReleased(c, reason)
	}
	if actor = strings.TrimSpace(actor); actor != "" && hooks.OnOwnerOverride != nil {
		hooks.OnOwnerOverride(c, actor, reason)
	}
	return true
}

// ReleaseClaimRevision drops c only while the ledger still holds that exact
// revision of it (see ForceReleaseClaim): a renewal, a takeover or a PR hold
// that landed after the caller observed c leaves the successor in place. It is
// the release primitive for a decision made about an OBSERVED claim — the
// liveness reaper's grace window is the motivating case — where releasing
// whatever the key holds now would undo a claim re-asserted in the meantime.
func (l *Ledger) ReleaseClaimRevision(c Claim, reason string) bool {
	return l.ForceReleaseClaim(c, "", reason)
}

// ReleaseBlocked rechecks non-human claims against the admission gate. Failed
// lookups preserve claims. A concurrent renewal or takeover also preserves the
// new claim: only the exact snapshot checked outside the lock may be removed.
func (l *Ledger) ReleaseBlocked() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	check := l.admit
	l.mu.Unlock()
	if check == nil {
		return 0
	}
	n := 0
	for _, c := range l.List() {
		if c.Kind == KindHuman {
			continue
		}
		reason, err := check(Request{Repo: c.Repo, Issue: c.Issue, Holder: c.Holder, HolderID: c.HolderID, Kind: c.Kind})
		if err != nil || reason == "" {
			continue
		}
		l.mu.Lock()
		current, ok := l.claims[c.Key()]
		if !ok || current != c {
			l.mu.Unlock()
			continue
		}
		delete(l.claims, c.Key())
		_ = l.saveLocked()
		hooks := l.hooks
		l.mu.Unlock()
		n++
		if hooks.OnReleased != nil {
			hooks.OnReleased(c, reason)
		}
	}
	return n
}

// ReleaseByHolderID drops every claim whose HolderID matches — used when a
// relay lease is revoked or expires so the claim goes with it. Returns the
// released claims. A non-empty onlyKey restricts the release to that one
// issue (the lease being revoked), leaving the holder's other claims alone.
func (l *Ledger) ReleaseByHolderID(holderID, reason string, onlyKey ...string) []Claim {
	if l == nil || holderID == "" {
		return nil
	}
	l.mu.Lock()
	now := l.now()
	var out []Claim
	for k, c := range l.claims {
		if c.HolderID != holderID {
			continue
		}
		if len(onlyKey) > 0 && onlyKey[0] != "" && onlyKey[0] != k {
			continue
		}
		out = append(out, c)
		delete(l.claims, k)
		l.endAttemptLocked(c, reason, now)
	}
	if len(out) > 0 {
		_ = l.saveLocked()
	}
	hooks := l.hooks
	l.mu.Unlock()
	for _, c := range out {
		if hooks.OnReleased != nil {
			hooks.OnReleased(c, reason)
		}
	}
	return out
}

// HoldForPR keeps holderID's live claim on key as a PR-held claim instead of
// letting it go with the lease that carried it (hivecommons/hive#17300): it
// records the covering pull request (PRStarted, PRRepo, PRNumber) and pushes
// the expiry out to the policy's longest hold, so every ledger reader keeps
// seeing the issue as taken by the same principal while the PR is open. The
// caller re-confirms the PR and calls it again to renew, or releases the
// claim once the PR merges or closes. OnClaimed fires only when the PR
// evidence changed, so a periodic renewal does not touch GitHub. Reports
// false when holderID holds no live claim on key.
func (l *Ledger) HoldForPR(holderID, key, prRepo string, prNumber int) (Claim, bool) {
	prRepo = strings.TrimSpace(prRepo)
	if l == nil || holderID == "" || key == "" || prNumber <= 0 {
		return Claim{}, false
	}
	l.mu.Lock()
	now := l.now()
	c, ok := l.claims[key]
	if !ok || c.Expired(now) || c.HolderID != holderID {
		l.mu.Unlock()
		return Claim{}, false
	}
	changed := !c.PRStarted || c.PRRepo != prRepo || c.PRNumber != prNumber
	c.PRStarted, c.PRRepo, c.PRNumber = true, prRepo, prNumber
	hold := l.policy.MaxTTL
	if hold <= 0 {
		hold = DefaultMaxTTL
	}
	c.ExpiresAt = now.Add(hold)
	l.claims[key] = c
	_ = l.saveLocked()
	hooks := l.hooks
	l.mu.Unlock()
	if changed && hooks.OnClaimed != nil {
		hooks.OnClaimed(c, OutcomeRenewed)
	}
	return c, true
}

// ReasonCoveringPRDone is the release reason for a PR-held claim (HoldForPR)
// whose covering pull request merged, closed, or stopped covering the issue.
const ReasonCoveringPRDone = "covering PR merged or closed"

// ReasonPRAdopted is the release reason for a PR-held contributor claim whose
// PR the hive adopted and closed in favour of its own copy
// (hivecommons/hive#24824): the work moved to a PR the holder does not hold.
const ReasonPRAdopted = "pr_adopted"

// ReasonHolderRelaunched is the release reason recorded when a hive agent's
// CLI was relaunched (hive boot, operator or self-heal restart): the context
// that held the claim is gone, so the issue goes back to the pool at once
// instead of sitting at stage/020-claimed until the agent TTL lapses.
const ReasonHolderRelaunched = "holding agent relaunched"

// ReasonHolderReleased is the release reason recorded when a hive agent gave
// its own claim back with `/unclaim` in a comment it relayed
// (hivecommons/hive#25645).
const ReasonHolderReleased = "released by the holding agent"

// ReasonExpired is the release reason the ledger records when a claim's TTL
// lapses without a renew. Hooks treat it as the one release that needs no
// forge release marker: the marker's until= already says the claim is over.
const ReasonExpired = "expired"

// ReasonLeaseExpired is the release reason a contributor lease's claim is
// dropped with when the lease itself aged out of its re-adoption window
// unresumed (hivecommons/hive#13579). Unlike ReasonExpired the claim's own
// until= may still be in the future, so the hooks post a release marker.
const ReasonLeaseExpired = "lease expired"

// ReasonHumanClaim is the release-reason prefix for a contributor claim that
// ended because an owner or maintainer claimed the issue outside the ledger:
// the human assignee, a `/claim` comment, or a hand-applied
// `hive/claimed-by-human` label (hivecommons/hive#18899). The full reason is
// HumanClaimReason: "human claim: assigned by andy".
const ReasonHumanClaim = "human claim"

// ReasonHiveClaim prefixes the reason for a live ledger claim by one of the
// hive's own agents: "hive claim: scanner". Adoption does not open a copy
// beside work the hive already holds (hivecommons/hive#18900). It is not a
// HumanClaimReason, so it never triggers the contributor yank.
const ReasonHiveClaim = "hive claim"

const humanClaimBy = " by "

// humanClaimAssignedTo is the via of an assignment an owner or maintainer
// made for someone else: "assigned to bob".
const humanClaimAssignedTo = "assigned to "

// HumanClaimReason renders the admission/release reason for a person's claim
// found on the forge: via says how ("assigned", "/claim comment",
// "hive/claimed-by-human label"), login who.
func HumanClaimReason(via, login string) string {
	return ReasonHumanClaim + ": " + strings.TrimSpace(via) + humanClaimBy + strings.TrimSpace(login)
}

// HumanClaimLabelRemovedReason renders the release reason for a person's claim
// that ended because its `hive/claimed-by-human` label was taken off by hand
// (hivecommons/hive#25982). It is not a HumanClaimReason: nobody claimed
// anything, so it must never trigger the contributor yank.
func HumanClaimLabelRemovedReason(by string) string {
	return ClaimedByHumanLabel + " label removed by " + strings.TrimSpace(by)
}

// HumanClaimAssignedReason renders the reason for an assignment claim: the
// assignee holds the issue, the assigner (an owner or maintainer) made the
// claim. A self-assignment reads "human claim: assigned by andy"; an
// assignment for someone else "human claim: assigned to bob by andy", so
// ParseHumanClaimReason still names the assignee (hivecommons/hive#22377).
func HumanClaimAssignedReason(assignee, assigner string) string {
	assignee, assigner = strings.TrimSpace(assignee), strings.TrimSpace(assigner)
	if assignee == "" || strings.EqualFold(assignee, assigner) {
		return HumanClaimReason("assigned", assigner)
	}
	return HumanClaimReason(humanClaimAssignedTo+assignee, assigner)
}

// ParseHumanClaimReason reports whether reason is a HumanClaimReason and
// returns the person holding the claim: the assignee of an assignment
// (HumanClaimAssignedReason), otherwise the login the reason names.
func ParseHumanClaimReason(reason string) (login string, ok bool) {
	rest, found := strings.CutPrefix(strings.TrimSpace(reason), ReasonHumanClaim+": ")
	if !found {
		return "", false
	}
	i := strings.LastIndex(rest, humanClaimBy)
	if i < 0 {
		return "", false
	}
	login = strings.TrimSpace(rest[i+len(humanClaimBy):])
	if assignee, to := strings.CutPrefix(rest[:i], humanClaimAssignedTo); to && strings.TrimSpace(assignee) != "" {
		login = strings.TrimSpace(assignee)
	}
	return login, login != ""
}

// ReleaseAgentClaims drops every live KindAgent claim held by agent and fires
// OnReleased for each. Unlike ReleaseByHolderID it never touches a human or
// contributor claim whose login happens to spell the agent's name.
func (l *Ledger) ReleaseAgentClaims(agent, reason string) []Claim {
	agent = strings.TrimSpace(agent)
	if l == nil || agent == "" {
		return nil
	}
	l.mu.Lock()
	now := l.now()
	var out []Claim
	for k, c := range l.claims {
		if c.Kind != KindAgent || c.Holder != agent {
			continue
		}
		out = append(out, c)
		delete(l.claims, k)
		l.endAttemptLocked(c, reason, now)
	}
	if len(out) > 0 {
		_ = l.saveLocked()
	}
	hooks := l.hooks
	l.mu.Unlock()
	for _, c := range out {
		if hooks.OnReleased != nil {
			hooks.OnReleased(c, reason)
		}
	}
	return out
}

// Lookup returns the live claim on an issue, if any.
func (l *Ledger) Lookup(repo string, issue int) (Claim, bool) {
	if l == nil {
		return Claim{}, false
	}
	return l.LookupKey(Key(strings.TrimSpace(repo), issue))
}

// LookupKey is Lookup by canonical "owner/repo#N" key.
func (l *Ledger) LookupKey(key string) (Claim, bool) {
	if l == nil {
		return Claim{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	c, ok := l.claims[key]
	if !ok || c.Expired(l.now()) {
		return Claim{}, false
	}
	return c, true
}

// Hold identifies a live claim.
type Hold struct {
	Kind   Kind
	Holder string
}

// LastRenewed is when c was taken or last renewed. A hive agent's claim is
// renewed only by a sign of work on the issue, so for one this is when that work
// was last seen.
func (c Claim) LastRenewed() time.Time {
	if c.RenewedAt.After(c.ClaimedAt) {
		return c.RenewedAt
	}
	return c.ClaimedAt
}

// Holds returns a snapshot of the claims that exclude other workers. An empty
// exceptHolderID excludes no holder. A non-empty one leaves that holder's own
// claims out of the snapshot. No production caller passes a non-empty one
// since an own claim came to hold like any other (hivecommons/hive#29114):
// before that, selection passed the asking identity so its own claims did
// not hold it off its own ask — the carve-out a lease had before
// hivecommons/hive#29086 made a live lease hold its item against the
// holder's next ask too. The holder is still handed its own claimed item
// back through the paths that never read this snapshot: rework of its own
// pull request, and contributor continuity (a claim behind an open PR is
// work the holder may be re-handed). A non-empty exceptHolderID remains for
// the tests.
//
// A kick listing is not a claim: the agent it names starts on few of the
// issues, and keeping the rest from every other worker left them idle for
// half an hour per kick (hivecommons/hive#26654). The agent's first start
// signal takes the claim that does hold.
func (l *Ledger) Holds(exceptHolderID string) map[string]Hold {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	out := make(map[string]Hold, len(l.claims))
	for k, c := range l.claims {
		if c.Expired(now) || (exceptHolderID != "" && c.HolderID == exceptHolderID) {
			continue
		}
		out[k] = Hold{Kind: c.Kind, Holder: c.Holder}
	}
	return out
}

// HeldKeys returns the keys of every live claim held by someone
// other than exceptHolderID (empty matches nothing).
func (l *Ledger) HeldKeys(exceptHolderID string) map[string]bool {
	holds := l.Holds(exceptHolderID)
	if holds == nil {
		return nil
	}
	keys := make(map[string]bool, len(holds))
	for key := range holds {
		keys[key] = true
	}
	return keys
}

// List returns every live claim, sorted by key.
func (l *Ledger) List() []Claim {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	out := make([]Claim, 0, len(l.claims))
	for _, c := range l.claims {
		if !c.Expired(now) {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key() < out[j].Key() })
	return out
}

// Expire drops lapsed claims and fires OnReleased for each. Returns how many
// were dropped. Callers run it on the same cadence as the PR-claim scan so no
// new poller is needed.
func (l *Ledger) Expire() int {
	return len(l.ExpireClaims())
}

// ExpireClaims is Expire returning the dropped claims, so the caller can
// name what lapsed (hivecommons/hive#22701).
func (l *Ledger) ExpireClaims() []Claim {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	dropped := l.expireLocked(l.now())
	if len(dropped) > 0 {
		_ = l.saveLocked()
	}
	hooks := l.hooks
	l.mu.Unlock()
	for _, c := range dropped {
		if hooks.OnReleased != nil {
			hooks.OnReleased(c, ReasonExpired)
		}
	}
	return dropped
}

// fireExpired reports lazily-expired claims through OnReleased so the label
// and comment mirror is cleaned up whichever path noticed the lapse.
func fireExpired(hooks Hooks, expired []Claim) {
	if hooks.OnReleased == nil {
		return
	}
	for _, c := range expired {
		hooks.OnReleased(c, ReasonExpired)
	}
}

func (l *Ledger) expireLocked(now time.Time) []Claim {
	var dropped []Claim
	for k, c := range l.claims {
		if c.Expired(now) {
			dropped = append(dropped, c)
			delete(l.claims, k)
			l.endAttemptLocked(c, ReasonExpired, c.ExpiresAt)
			if c.Kind == KindHuman {
				// The comment, assignment or label the claim was read from
				// is still on the issue. It was one claim, and that claim is
				// over: without this the next claim check read it again and
				// gave it another full TTL (hivecommons/hive#27998). A signal
				// made after the end is a new claim.
				l.handedBack[k] = HandedBack{Holder: c.Holder, At: c.ExpiresAt}
			}
		}
	}
	l.pruneLocked(now)
	return dropped
}

// ---- attempt history (#10527) ----

// recordAttemptLocked remembers a new agent claim. Only agent claims are
// counted: the gate exists to stop the hive's own agents spinning on an issue,
// and a person's claim is never second-guessed.
func (l *Ledger) recordAttemptLocked(c Claim) {
	if c.Kind != KindAgent {
		return
	}
	key := c.Key()
	l.attempts[key] = append(l.attempts[key], Attempt{Holder: c.Holder, ClaimedAt: c.ClaimedAt})
}

// endAttemptLocked records how an agent claim ended on its attempt entry.
func (l *Ledger) endAttemptLocked(c Claim, reason string, at time.Time) {
	if c.Kind != KindAgent {
		return
	}
	list := l.attempts[c.Key()]
	for i := len(list) - 1; i >= 0; i-- {
		if list[i].Holder == c.Holder && list[i].ClaimedAt.Equal(c.ClaimedAt) {
			if list[i].EndedAt.IsZero() {
				list[i].EndedAt, list[i].Ended = at, reason
			}
			return
		}
	}
}

// NotePRBlocked records on holder's live claim that the hive refused its pull
// request because open pull request blockingPR edits the same files. It
// reports whether a live claim by holder was found.
func (l *Ledger) NotePRBlocked(repo string, issue int, holder string, blockingPR int) bool {
	if l == nil || blockingPR <= 0 {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	list := l.attempts[Key(strings.TrimSpace(repo), issue)]
	for i := len(list) - 1; i >= 0; i-- {
		if list[i].Holder == holder && list[i].EndedAt.IsZero() {
			list[i].BlockedByPR = blockingPR
			_ = l.saveLocked()
			return true
		}
	}
	return false
}

// NoteDraftPush records on c's attempt that its agent pushed to the draft
// pull request covering the issue while it held the claim.
func (l *Ledger) NoteDraftPush(c Claim) {
	if l == nil || c.Kind != KindAgent {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	list := l.attempts[c.Key()]
	for i := len(list) - 1; i >= 0; i-- {
		if list[i].Holder == c.Holder && list[i].ClaimedAt.Equal(c.ClaimedAt) {
			list[i].DraftPushed = true
			_ = l.saveLocked()
			return
		}
	}
}

// LastPRBlocked is when the newest agent claim began whose pull request the
// hive refused because an open one edits the same files (NotePRBlocked). It is
// zero when the ledger has none.
func (l *Ledger) LastPRBlocked(repo string, issue int) time.Time {
	if l == nil {
		return time.Time{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	list := l.attempts[Key(strings.TrimSpace(repo), issue)]
	for i := len(list) - 1; i >= 0; i-- {
		if list[i].BlockedByPR > 0 {
			return list[i].ClaimedAt
		}
	}
	return time.Time{}
}

// pruneLocked forgets attempts and escalations older than AttemptRetention.
func (l *Ledger) pruneLocked(now time.Time) {
	cutoff := now.Add(-AttemptRetention)
	for k, list := range l.attempts {
		keep := list[:0]
		for _, a := range list {
			if a.ClaimedAt.After(cutoff) {
				keep = append(keep, a)
			}
		}
		if len(keep) == 0 {
			delete(l.attempts, k)
			continue
		}
		l.attempts[k] = keep
	}
	for k, since := range l.escalated {
		if !since.After(cutoff) {
			delete(l.escalated, k)
		}
	}
	window := l.listingWindow()
	for k, li := range l.listed {
		if li.Expired(now) && !now.Before(li.ListedAt.Add(window)) {
			delete(l.listed, k)
		}
	}
}

// ---- kick listings (#10527) ----

// listingWindow is how long after a kick the listed agent's first start
// signal still becomes a claim: the agent claim TTL, the hold a kick used to
// take on every issue it named.
func (l *Ledger) listingWindow() time.Duration {
	return l.policy.ttlFor(KindAgent, 0)
}

// MarkListed records that a delivered kick named the issue to the agent
// holder. It posts nothing and counts as no claim. An issue under a live claim
// or a live listing for another agent is left alone and reports false.
func (l *Ledger) MarkListed(repo string, issue int, holder string) (Listing, bool) {
	return l.MarkKickListed(repo, issue, holder, time.Time{})
}

// MarkKickListed uses the delivery time rather than the time dispatch applies
// its side effects. Zero uses the ledger clock for non-dispatch callers.
func (l *Ledger) MarkKickListed(repo string, issue int, holder string, deliveredAt time.Time) (Listing, bool) {
	repo, holder = strings.TrimSpace(repo), strings.TrimSpace(holder)
	if l == nil || repo == "" || issue <= 0 || holder == "" {
		return Listing{}, false
	}
	l.mu.Lock()
	now := l.now()
	expired := l.expireLocked(now)
	key := Key(repo, issue)
	_, held := l.claims[key]
	prev, listed := l.listed[key]
	var li Listing
	if deliveredAt.IsZero() {
		deliveredAt = now
	}
	ok := !held && (!listed || (!prev.ListedAt.After(deliveredAt) && (prev.Expired(now) || prev.Holder == holder)))
	if ok {
		li = Listing{Repo: repo, Issue: issue, Holder: holder, ListedAt: deliveredAt, ExpiresAt: deliveredAt.Add(DefaultListedTTL)}
		for _, turn := range l.endedKicks[holder] {
			if turn.contains(deliveredAt) && turn.endedAt.Before(li.ExpiresAt) {
				li.ExpiresAt = turn.endedAt
			}
		}
		l.listed[key] = li
	}
	if ok || len(expired) > 0 {
		_ = l.saveLocked()
	}
	hooks := l.hooks
	l.mu.Unlock()
	fireExpired(hooks, expired)
	return li, ok
}

// The dispatcher's delivery timestamp is taken just after the runtime's
// kick timestamp. Both describe the same turn when the delivery falls
// between the runtime's kick and end timestamps.
type kickTurn struct {
	kickAt, endedAt time.Time
}

func (turn kickTurn) contains(deliveredAt time.Time) bool {
	return !deliveredAt.Before(turn.kickAt) && !deliveredAt.After(turn.endedAt)
}

// EndKick releases the listing holds for this turn while keeping the delivery
// timestamps for late starts. Real claims are left in the ledger.
func (l *Ledger) EndKick(holder string, kickAt, endedAt time.Time) error {
	if l == nil || holder == "" || kickAt.IsZero() || endedAt.Before(kickAt) {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	turn := kickTurn{kickAt: kickAt, endedAt: endedAt}
	cutoff := l.now().Add(-DefaultListedTTL)
	recent := l.endedKicks[holder]
	keep := recent[:0]
	for _, previous := range recent {
		if previous != turn && previous.endedAt.After(cutoff) {
			keep = append(keep, previous)
		}
	}
	if endedAt.After(cutoff) {
		keep = append(keep, turn)
	}
	l.endedKicks[holder] = keep

	changed := false
	for key, li := range l.listed {
		if li.Holder == holder && turn.contains(li.ListedAt) && endedAt.Before(li.ExpiresAt) {
			li.ExpiresAt = endedAt
			l.listed[key] = li
			changed = true
		}
	}
	if changed {
		return l.saveLocked()
	}
	return nil
}

// Unlist drops a kick listing this holder owns, so an issue a claim attempt
// listed but could not claim (admission refused it) is not withheld from other
// workers until the listing TTL. It returns whether a listing was removed.
func (l *Ledger) Unlist(repo string, issue int, holder string) bool {
	if l == nil {
		return false
	}
	repo, holder = strings.TrimSpace(repo), strings.TrimSpace(holder)
	if repo == "" || issue <= 0 || holder == "" {
		return false
	}
	l.mu.Lock()
	key := Key(repo, issue)
	li, ok := l.listed[key]
	removed := ok && li.Holder == holder
	if removed {
		delete(l.listed, key)
		_ = l.saveLocked()
	}
	l.mu.Unlock()
	return removed
}

// Listed returns the live kick listing on an issue, if any.
func (l *Ledger) Listed(repo string, issue int) (Listing, bool) {
	if l == nil {
		return Listing{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	li, ok := l.listed[Key(strings.TrimSpace(repo), issue)]
	if !ok || li.Expired(l.now()) {
		return Listing{}, false
	}
	return li, true
}

// ClaimOnStart turns the agent's first start signal on an issue into a real
// agent claim — comment, label and Attempt included — when a kick listed the
// issue to that agent within the listing window, or renews the agent's own
// live claim. Any other start signal (a comment on an issue nobody kicked the
// agent with, a request about its own pull request) reports false and
// changes nothing.
//
// prStarted says the signal is PR evidence (a pull-request request naming
// the issue, or a start marker naming a branch / PR): the claim records it
// (Claim.PRStarted) so the stage engine derives stage/030-pr-in-progress;
// without it the claim derives stage/020-claimed (hivecommons/hive#13069).
func (l *Ledger) ClaimOnStart(repo string, issue int, agent string, prStarted bool) (Result, bool, error) {
	repo, agent = strings.TrimSpace(repo), strings.TrimSpace(agent)
	if l == nil || repo == "" || issue <= 0 || agent == "" {
		return Result{}, false, nil
	}
	l.mu.Lock()
	ok := l.canClaimOnStartLocked(Key(repo, issue), agent, l.now())
	l.mu.Unlock()
	if !ok {
		return Result{}, false, nil
	}
	res, err := l.claim(Request{Repo: repo, Issue: issue, Holder: agent, HolderID: agent, Kind: KindAgent, PRStarted: prStarted}, true)
	return res, res.Outcome != "" || err != nil, err
}

func (l *Ledger) canClaimOnStartLocked(key, agent string, now time.Time) bool {
	if c, held := l.claims[key]; held && !c.Expired(now) {
		return c.Kind == KindAgent && c.Holder == agent
	}
	li, listed := l.listed[key]
	return listed && li.Holder == agent && now.Before(li.ListedAt.Add(l.listingWindow()))
}

// ClaimOnStartOrList is ClaimOnStart for a producer whose claim request can
// arrive before the kick-delivery notification recorded the listing. When the
// issue is neither live-claimed nor listed, it lists the issue to agent and
// claims it; MarkListed is serialised by the ledger, so exactly one of several
// racing replicas becomes the lister/claimer and every other replica observes
// the winner's claim or listing and backs off (hivecommons/hive#21860).
//
// An attempt that listed the issue but was then refused by admission drops
// the listing it made, so the issue is not withheld for the listing TTL. A
// transient error leaves the listing in place for the caller's retry.
func (l *Ledger) ClaimOnStartOrList(repo string, issue int, agent string, prStarted bool) (Result, bool, error) {
	res, started, err := l.ClaimOnStart(repo, issue, agent, prStarted)
	if err != nil || started {
		return res, started, err
	}
	holderResult := func(holder string) (Result, bool, error) {
		c := Claim{Repo: strings.TrimSpace(repo), Issue: issue, Holder: holder, Kind: KindAgent}
		return Result{Outcome: OutcomeHeld, Claim: c, Previous: &c}, false, nil
	}
	if holder, ok := l.liveHolder(repo, issue); ok {
		return holderResult(holder)
	}
	if _, ok := l.MarkListed(repo, issue, agent); !ok {
		// The winner may already have claimed, which deletes its listing.
		if holder, ok := l.liveHolder(repo, issue); ok {
			return holderResult(holder)
		}
		return Result{}, false, nil
	}
	res, started, err = l.ClaimOnStart(repo, issue, agent, prStarted)
	if err != nil {
		return res, false, err
	}
	if !started || !res.Outcome.Changed() {
		l.Unlist(repo, issue, agent)
		return res, false, nil
	}
	return res, true, nil
}

// liveHolder names the holder of the live claim, or else the live listing, on
// an issue. Both are read under one lock: a claim replaces its listing
// atomically, so separate Lookup and Listed calls can miss both.
func (l *Ledger) liveHolder(repo string, issue int) (string, bool) {
	if l == nil {
		return "", false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	key := Key(strings.TrimSpace(repo), issue)
	if c, ok := l.claims[key]; ok && !c.Expired(now) {
		return c.Holder, true
	}
	if li, ok := l.listed[key]; ok && !li.Expired(now) {
		return li.Holder, true
	}
	return "", false
}

// LastAttempt returns the most recent agent claim recorded on the issue, by
// any agent, within AttemptRetention.
func (l *Ledger) LastAttempt(repo string, issue int) (Attempt, bool) {
	if l == nil {
		return Attempt{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	list := l.attempts[Key(strings.TrimSpace(repo), issue)]
	if len(list) == 0 {
		return Attempt{}, false
	}
	return list[len(list)-1], true
}

// Stall reports the most recent run of threshold claims one agent lane made on
// the issue, when it has no live claim. Replicas of a lane (scanner, scanner-2)
// count as one holder, named by ReplicaBase. Of several lanes with such a run
// it returns the one whose run began last: anything that moved since then moved
// during every other lane's run too. threshold <= 0, a live claim, or no lane
// with threshold claims reports false. Lapsed claims are expired first.
func (l *Ledger) Stall(repo string, issue, threshold int) (Stall, bool) {
	if l == nil || threshold <= 0 {
		return Stall{}, false
	}
	repo = strings.TrimSpace(repo)
	key := Key(repo, issue)
	l.mu.Lock()
	expired := l.expireLocked(l.now())
	if len(expired) > 0 {
		_ = l.saveLocked()
	}
	var best Stall
	if _, held := l.claims[key]; !held {
		best = l.stallLocked(repo, issue, threshold)
	}
	hooks := l.hooks
	l.mu.Unlock()
	fireExpired(hooks, expired)
	return best, best.Attempts != nil
}

func (l *Ledger) stallLocked(repo string, issue, threshold int) Stall {
	byHolder := map[string][]Attempt{}
	for _, a := range l.attempts[Key(repo, issue)] {
		if a.BlockedByPR > 0 {
			continue // finished work, waiting for another open pull request
		}
		if a.DraftPushed {
			delete(byHolder, ReplicaBase(a.Holder)) // the lane moved the work: its run starts over
			continue
		}
		byHolder[ReplicaBase(a.Holder)] = append(byHolder[ReplicaBase(a.Holder)], a)
	}
	var best Stall
	for holder, list := range byHolder {
		if len(list) < threshold {
			continue
		}
		run := append([]Attempt(nil), list[len(list)-threshold:]...)
		if best.Attempts == nil || run[0].ClaimedAt.After(best.Since()) ||
			(run[0].ClaimedAt.Equal(best.Since()) && holder < best.Holder) {
			best = Stall{Repo: repo, Issue: issue, Holder: holder, Attempts: run}
		}
	}
	return best
}

// MarkEscalated records that the stall s was escalated and reports whether
// this call was the first for that run, so the escalation fires once per run
// however many times the gate observes it. A later run on the same issue (it
// began after s) escalates again.
func (l *Ledger) MarkEscalated(s Stall) bool {
	if l == nil || len(s.Attempts) == 0 {
		return false
	}
	key := s.Key()
	since := s.Since()
	l.mu.Lock()
	defer l.mu.Unlock()
	if prev, ok := l.escalated[key]; ok && prev.Equal(since) {
		return false
	}
	l.escalated[key] = since
	_ = l.saveLocked()
	return true
}

// ---- persistence ----

type persisted struct {
	Version int     `json:"version"`
	Claims  []Claim `json:"claims"`
	// Attempts and Escalated carry the #10527 escalation history; both are
	// absent from files written before it, which load as no history.
	Attempts  map[string][]Attempt `json:"attempts,omitempty"`
	Escalated map[string]time.Time `json:"escalated,omitempty"`
	// Listed carries the kick listings (#10527).
	Listed []Listing `json:"listed,omitempty"`
	// Trail carries the per-issue actor trail (trail.go).
	Trail map[string][]TrailEntry `json:"trail,omitempty"`
	// HandedBack carries the person's claims an owner ended by hand.
	HandedBack map[string]HandedBack `json:"handed_back,omitempty"`
	// PersonRuleSince is when the no-evidence rule first judged a person's
	// claim (PersonRuleStart); absent while it never has, or is off.
	PersonRuleSince *time.Time `json:"person_rule_since,omitempty"`
}

const persistVersion = 1

func (l *Ledger) load() error {
	if l.path == "" {
		return nil
	}
	data, err := os.ReadFile(l.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var p persisted
	if err := json.Unmarshal(data, &p); err != nil {
		return fmt.Errorf("claims: parse %s: %w", l.path, err)
	}
	for _, c := range p.Claims {
		if c.Repo == "" || c.Issue <= 0 || !c.Kind.Valid() {
			continue
		}
		l.claims[c.Key()] = c
	}
	for k, list := range p.Attempts {
		for _, a := range list {
			if a.Holder != "" && !a.ClaimedAt.IsZero() {
				l.attempts[k] = append(l.attempts[k], a)
			}
		}
	}
	for k, since := range p.Escalated {
		l.escalated[k] = since
	}
	for _, li := range p.Listed {
		if li.Repo != "" && li.Issue > 0 && li.Holder != "" {
			l.listed[li.Key()] = li
		}
	}
	for k, list := range p.Trail {
		if k == "" {
			continue
		}
		for _, e := range list {
			if e.Stage != "" {
				l.trail[k] = append(l.trail[k], e)
			}
		}
	}
	for k, h := range p.HandedBack {
		l.handedBack[k] = h
	}
	if p.PersonRuleSince != nil {
		l.personRuleSince = *p.PersonRuleSince
	}
	return nil
}

// saveLocked writes atomically: temp file in the same directory, fsync,
// rename. A persist failure is returned but the in-memory state stands — a
// claim that did not reach disk is still a claim until the next save.
func (l *Ledger) saveLocked() error {
	if l.path == "" {
		return nil
	}
	p := persisted{Version: persistVersion, Claims: make([]Claim, 0, len(l.claims))}
	for _, c := range l.claims {
		p.Claims = append(p.Claims, c)
	}
	sort.Slice(p.Claims, func(i, j int) bool { return p.Claims[i].Key() < p.Claims[j].Key() })
	if len(l.attempts) > 0 {
		p.Attempts = l.attempts
	}
	if len(l.escalated) > 0 {
		p.Escalated = l.escalated
	}
	for _, li := range l.listed {
		p.Listed = append(p.Listed, li)
	}
	sort.Slice(p.Listed, func(i, j int) bool { return p.Listed[i].Key() < p.Listed[j].Key() })
	if len(l.trail) > 0 {
		p.Trail = l.trail
	}
	if len(l.handedBack) > 0 {
		p.HandedBack = l.handedBack
	}
	if !l.personRuleSince.IsZero() {
		since := l.personRuleSince
		p.PersonRuleSince = &since
	}
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(l.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".issue-claims-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, l.path)
}
