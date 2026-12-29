package contributorqueue

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/contributortrust"
	"github.com/hivecommons/hive/pkg/contributorusage"
	"github.com/hivecommons/hive/pkg/hivelitequeue"
)

// Defaults for a Service whose Options leave them zero.
const (
	// DefaultTTL is how long a claim stands without a heartbeat.
	DefaultTTL = 30 * time.Minute
	// MaxTTL is the hard ceiling on a claim_task request; the service TTL
	// (Options.TTL) caps it too when lower, because that is how long every ledger
	// reader keeps a claim live.
	MaxTTL = 2 * time.Hour
)

// Structured reasons report_blocked accepts.
const (
	ReasonMissingInfo   = "missing-info"
	ReasonNeedsDecision = "needs-decision"
	ReasonInfra         = "infra"
	ReasonQuotaFrozen   = "quota-frozen"
	ReasonDuplicate     = "duplicate"
)

// Ref names one issue.
type Ref struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
}

// String renders the reference as owner/repo#N.
func (r Ref) String() string { return fmt.Sprintf("%s#%d", r.Repo, r.Number) }

// Comment is one issue comment the ledger may live in.
type Comment struct {
	ID   int64
	Body string
	// Author is the GitHub login that wrote the comment. A contributor
	// marker is honoured only in a comment by Options.LedgerAuthor.
	Author string
	// CreatedAt is when the comment was written; the marker's own record
	// bounds its expiry, so this is informational.
	CreatedAt time.Time
}

// Issue is what the service reads about one issue.
type Issue struct {
	Ref
	Title     string
	Body      string
	URL       string
	Labels    []string
	Assignees []string
	// Closed is set when the issue is no longer open; it may not be claimed.
	Closed bool
	// Comments are oldest first.
	Comments []Comment
	// CommentsOmitted is set by ListIssues when the issue has comments the
	// store did not read. The service reads them with Store.Issue when it
	// needs them. Store.Issue never sets it.
	CommentsOmitted bool
	UpdatedAt       time.Time
	// DueAt is the task's due date (its milestone's due_on on GitHub); zero
	// when it has none. The usage takeover rule reads it.
	DueAt time.Time
}

// PullRequest is what submit_work verifies about the PR it is handed.
type PullRequest struct {
	Repo   string
	Number int
	URL    string
	Title  string
	Body   string
	// State is GitHub's: "open", "closed".
	State  string
	Draft  bool
	Author string
}

// Store is the GitHub side of the service: reads and the label and comment
// writes a server-side GitHub App performs on the agent's behalf. The agent
// itself never needs repository write access. Every write must go through
// pkg/writeback's gate like the hive's own writers.
//
// PullRequest resolves a caller-supplied URL. Submit checks only that it is
// https; the implementation must accept URLs on the GitHub host it serves
// (github.com or its GHES host) and nothing else, so an agent cannot point
// the service at a server of its choosing, and must report the PR's
// repository as GitHub names it so Submit's repository check holds.
//
// AddIssueLabels with a stage label replaces the stage the issue carries when
// the store writes stages through stagelabels.Enforce, so the old stage may
// be gone before RemoveIssueLabel names it. Removing a label the issue does
// not carry succeeds.
type Store interface {
	ListIssues(ctx context.Context, repo, label string) ([]Issue, error)
	Issue(ctx context.Context, ref Ref) (Issue, error)
	AddIssueLabels(ctx context.Context, ref Ref, labels ...string) error
	RemoveIssueLabel(ctx context.Context, ref Ref, label string) error
	CreateComment(ctx context.Context, ref Ref, body string) (int64, error)
	UpdateComment(ctx context.Context, ref Ref, id int64, body string) error
	PullRequest(ctx context.Context, url string) (PullRequest, error)
}

// Agent is the caller's identity as the enrollment layer established it:
// `<sponsor>/<name>`, its trust tier, and the caps and repositories that
// tier grants. The effective cap is the tier's (contributortrust); a positive
// ClaimCap may lower it, never raise it.
//
// Tier, ClaimCap and Repos are privileges the package trusts as given: the
// caller must build an Agent server-side from the enrollment record, never
// decode one (or any of those fields) from a client request.
type Agent struct {
	ID       string   `json:"id"`
	Tier     string   `json:"tier,omitempty"`
	ClaimCap int      `json:"claim_cap,omitempty"`
	Repos    []string `json:"repos,omitempty"`
}

// Options tune a Service.
type Options struct {
	// TTL is the claim lifetime without a heartbeat; DefaultTTL when zero.
	// On a repository a hive-lite spoke serves it is capped at
	// hivelitequeue.ClaimTTL, the lease length (spokeTTL).
	TTL time.Duration
	// ClaimCap, when positive, lowers every tier's live-claim cap to at most
	// this many. The count is this process's memory, so the cap is per writer.
	ClaimCap int
	// AllowUnapproved lets list_tasks and claim_task take issues without
	// approved-direction. Off by default: repository policy decides.
	AllowUnapproved bool
	// LedgerAuthor is the GitHub login the relay posts contributor ledger
	// comments as (the hive's App bot). A contributor marker is honoured
	// only in a comment this author wrote: the marker is what holds an
	// issue and lets a claim move its stage labels, so a marker written by
	// any other account must not count. Empty trusts no contributor marker.
	LedgerAuthor string
	// Usage is the ledger report_usage records into and whoami, list_tasks
	// and the reaper read. Nil gets a fresh ledger on the service clock.
	Usage *contributorusage.Ledger
	// HiveLite names the hive-lite spoke serving a repository, when one
	// does. A claim there is a hive-lite lease as well as the stage labels
	// (see HiveLiteSpoke); nil means no repository is served by a spoke.
	HiveLite HiveLiteResolver
	// Now replaces time.Now in tests.
	Now func() time.Time
}

// Claim is one live or just-ended claim.
type Claim struct {
	Ref
	Agent     string    `json:"agent"`
	ClaimedAt time.Time `json:"claimed_at"`
	ExpiresAt time.Time `json:"expires_at"`
	// LedgerID is the issue comment carrying the claim marker.
	LedgerID int64 `json:"ledger_comment_id"`
	// Spoke is the hive-lite spoke whose lease backs the claim, and
	// LeaseTaskID that lease's task, on a repository a spoke serves.
	Spoke       string `json:"hive_lite_spoke,omitempty"`
	LeaseTaskID string `json:"hive_lite_task_id,omitempty"`
	// lease is the spoke lease itself, and spoke the spoke it came from. It
	// lives only in the memory of the writer that took it: a claim another
	// writer made, or one rebuilt after a restart, has none until
	// Service.spokeLease takes the item again.
	lease *hivelitequeue.Lease
	spoke HiveLiteSpoke
	// reported is the PR URL the spoke already accepted through
	// task_complete, so a submit retried after a failed stage move does not
	// report it again to the lease that report ended. The ledger comment
	// carries it too (reportedMarker), so another writer or a restart keeps it.
	reported string
	// restoreHiveLite records that the claim removed hive-lite/actionable,
	// so a release or reap puts it back.
	restoreHiveLite bool
}

// Task is one item list_tasks offers.
type Task struct {
	Ref
	Title  string   `json:"title"`
	URL    string   `json:"url"`
	Labels []string `json:"labels,omitempty"`
	// Acceptance is the issue's own done-when list: checkbox lines and the
	// lines under a "Done when" or "Acceptance" heading.
	Acceptance []string `json:"acceptance,omitempty"`
	// Files are the paths the body names in backticks.
	Files []string `json:"files,omitempty"`
	// TrustTierRequired is the lowest tier that may claim the item.
	TrustTierRequired string `json:"trust_tier_required"`
	// NoteRequired is set when the claim must carry a note saying why the
	// issue is ready to work.
	NoteRequired bool `json:"note_required,omitempty"`
	// Scope is the size/* label's value, or "unknown".
	Scope string `json:"scope"`
}

// Submission is what submit_work recorded.
type Submission struct {
	Ref
	Agent string `json:"agent"`
	PRURL string `json:"pr_url"`
	Stage string `json:"stage"`
	// HiveLiteSpoke is the spoke the PR was reported to for adoption, on a
	// repository a spoke serves.
	HiveLiteSpoke string `json:"hive_lite_spoke,omitempty"`
}

// Identity is whoami's answer.
type Identity struct {
	Agent
	EffectiveClaimCap int     `json:"effective_claim_cap"`
	TTL               string  `json:"claim_ttl"`
	Claims            []Claim `json:"claims"`
	// Usage is the agent's effective usage: state, resets_at and source.
	Usage contributorusage.Summary `json:"usage"`
}

// Event is one audit record: who did what to which issue, when.
type Event struct {
	At     time.Time `json:"at"`
	Agent  string    `json:"agent"`
	Ref    Ref       `json:"ref"`
	Action string    `json:"action"`
	Detail string    `json:"detail,omitempty"`
}

// Service is the contributor MCP's queue. One Service is one writer: its
// mutex makes a claim atomic against every other claim through it, and the
// re-read after the ledger write catches a claim another writer landed in
// the same window.
type Service struct {
	store Store
	opts  Options

	mu     sync.Mutex
	claims map[Ref]*Claim
	audit  []Event
}

// New returns a Service over store.
func New(store Store, opts Options) *Service {
	if opts.TTL <= 0 {
		opts.TTL = DefaultTTL
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Usage == nil {
		opts.Usage = contributorusage.NewLedgerAt(0, opts.Now)
	}
	return &Service{store: store, opts: opts, claims: map[Ref]*Claim{}}
}

// Events returns the audit log so far, oldest first.
func (s *Service) Events() []Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Event(nil), s.audit...)
}

func (s *Service) record(agent string, ref Ref, action, detail string) {
	s.audit = append(s.audit, Event{At: s.opts.Now().UTC(), Agent: agent, Ref: ref, Action: action, Detail: detail})
}

func (s *Service) capFor(a Agent) int {
	limit := tierOf(a.Tier).ClaimCap()
	for _, lower := range []int{a.ClaimCap, s.opts.ClaimCap} {
		if lower > 0 && lower < limit {
			limit = lower
		}
	}
	return limit
}

// liveCount counts the agent's live claims. Expired ones stay in memory
// until Reap writes them back.
func (s *Service) liveCount(agent string, now time.Time) int {
	n := 0
	for _, c := range s.claims {
		if c.Agent == agent && now.Before(c.ExpiresAt) {
			n++
		}
	}
	return n
}

// checkAgent refuses an identity outside the `<sponsor>/<name>` shape and
// a repository the enrollment does not list. An enrollment that lists no
// repositories grants none: a missing field never widens what an agent may
// claim.
func checkAgent(agent Agent, repo string) error {
	if !ValidAgentID(agent.ID) {
		return ErrBadAgentID
	}
	for _, r := range agent.Repos {
		if strings.EqualFold(strings.TrimSpace(r), repo) {
			return nil
		}
	}
	return &ErrRepoNotGranted{Agent: agent.ID, Repo: repo}
}

// Issue reads ref as the store has it, for a caller that must check its
// labels before asking for a write. Only a granted repository is read.
func (s *Service) Issue(ctx context.Context, agent Agent, ref Ref) (Issue, error) {
	if err := checkAgent(agent, ref.Repo); err != nil {
		return Issue{}, err
	}
	return s.store.Issue(ctx, ref)
}

// Claim takes ref for agent. It is an atomic compare-and-set against the
// issue as GitHub shows it: the claim lands only while the issue is still
// at stage/010-actionable with no live holder, or at stage/020-claimed
// under an external claim that expired while no writer was running (that
// claim is expired first). A retry by the same agent returns a copy of the
// existing claim without writing. ttl <= 0 takes the service TTL; larger
// than the service TTL (or MaxTTL) is clamped.
func (s *Service) Claim(ctx context.Context, agent Agent, ref Ref, ttl time.Duration) (*Claim, error) {
	return s.ClaimWithNote(ctx, agent, ref, ttl, "")
}

// ClaimWithNote is Claim with the agent's note, which the ledger comment
// carries. An issue nobody triaged needs one (*ErrNoteRequired).
func (s *Service) ClaimWithNote(ctx context.Context, agent Agent, ref Ref, ttl time.Duration, note string) (*Claim, error) {
	if err := checkAgent(agent, ref.Repo); err != nil {
		return nil, err
	}
	if ttl <= 0 {
		ttl = s.opts.TTL
	}
	// Every ledger reader bounds a marker to the record's start plus the
	// service TTL, so a longer claim would read as dead before the expiry
	// it was given: clamp the request to what the readers will honour.
	if ttl > s.opts.TTL {
		ttl = s.opts.TTL
	}
	if ttl > MaxTTL {
		ttl = MaxTTL
	}
	spoke, err := s.spokeFor(agent, ref.Repo)
	if err != nil {
		return nil, err
	}
	if spoke != nil {
		ttl = spokeTTL(ttl)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.opts.Now().UTC()

	is, err := s.store.Issue(ctx, ref)
	if err != nil {
		return nil, err
	}
	if who, ledgerID, ok := holder(is, s.opts.TTL, s.opts.LedgerAuthor, now); ok {
		if who != agent.ID || ledgerID == 0 {
			// Someone else, or a hive:claim marker that happens to spell
			// this agent's name: neither is this agent's ledger entry.
			return nil, &ErrClaimed{Ref: ref, Holder: who}
		}
		if c := s.claims[ref]; c != nil && c.Agent == agent.ID {
			cp := *c
			return &cp, nil
		}
		// A claim this writer does not remember (a restart) but the ledger
		// does: rebuild it from the marker so the retry is still idempotent.
		body := ledgerComment(is, ledgerID)
		_, expiry, _ := ParseMarker(body)
		c := &Claim{Ref: ref, Agent: agent.ID, ClaimedAt: now, ExpiresAt: expiry, LedgerID: ledgerID, reported: parseReported(body)}
		s.claims[ref] = c
		cp := *c
		return &cp, nil
	}
	if err := s.offerable(is, now); err != nil {
		return nil, err
	}
	if spoke != nil {
		if err := spokeOfferable(is, now); err != nil {
			return nil, err
		}
	}
	if need := describe(is).TrustTierRequired; !tierAllows(agent.Tier, need) {
		return nil, &ErrTier{Ref: ref, Agent: agent.ID, Have: agent.Tier, Required: need}
	}
	if contributortrust.ClaimNeedsNote(is.Labels) && strings.TrimSpace(note) == "" {
		return nil, &ErrNoteRequired{Ref: ref}
	}
	if n, limit := s.liveCount(agent.ID, now), s.capFor(agent); n >= limit {
		return nil, &ErrClaimCap{Agent: agent.ID, Cap: limit}
	}
	if stale, ok := staleClaim(is, s.opts.TTL, s.opts.LedgerAuthor, now); ok {
		// A departed writer's expired claim: return the issue to 010 on
		// labels and ledger first, so the claim below is the ordinary
		// 010→020 edge.
		if _, err := s.expire(ctx, is.Labels, stale, now, ""); err != nil {
			return nil, err
		}
		s.dropLease(ctx, s.claims[ref], "contributor claim lapsed")
		delete(s.claims, ref)
		is.Labels = labelsAfterExpiry(is.Labels)
	}
	remove, err := transition(ref, is.Labels, StageClaimed)
	if err != nil {
		return nil, err
	}

	// On a spoke the lease is what keeps hive-lite's workers off the item,
	// so it is taken before this claim writes anything (only the expiry of
	// a lapsed claim above may already have landed): a lease hive-lite
	// refuses (another item offered, nothing to lease) leaves the issue
	// without this claim, and a claim that fails below gives the lease back.
	var lease *hivelitequeue.Lease
	if spoke != nil {
		if lease, err = spoke.Claim(ctx, hivelitequeue.Ref{Repo: ref.Repo, Number: ref.Number}); err != nil {
			return nil, err
		}
		// Runs before the deferred unlock, so s.claims is still ours to read:
		// only the success path below records a claim holding this lease.
		defer func() {
			if c := s.claims[ref]; c == nil || c.lease != lease {
				s.releaseLease(ctx, spoke, lease, agent.ID, ref, "contributor claim did not land")
			}
		}()
	}

	// The ledger comment is the claim record, so it lands first: a failure
	// here has written nothing, and a failure after it withdraws the
	// comment and puts the labels back (rollbackClaim) rather than leave an
	// issue at stage/020 with no record any reader could expire.
	expiry := now.Add(ttl)
	id, err := s.store.CreateComment(ctx, ref, ledgerBody(agent.ID, now, expiry, statusClaimed, note))
	if err != nil {
		return nil, err
	}
	// Compare after set: a claim another writer landed between our read and
	// our comment is older than ours, so it wins and ours is withdrawn.
	again, err := s.store.Issue(ctx, ref)
	if err != nil {
		return nil, errors.Join(err, s.rollbackClaim(ctx, agent.ID, ref, id, now, "re-read failed", false, nil))
	}
	if who, _, ok := firstLiveMarker(again, s.opts.LedgerAuthor, now); ok && who != agent.ID {
		lost := &ErrClaimed{Ref: ref, Holder: who}
		if err := s.withdraw(ctx, agent.ID, ref, id, now, "lost the claim race to `"+who+"`"); err != nil {
			// Our marker is still live and newest: until it is withdrawn a
			// restarted writer would read us as the holder. Say so rather
			// than record the loss as if the withdrawal had landed.
			s.record(agent.ID, ref, "claim-lost-withdraw-failed", who)
			return nil, errors.Join(lost, err)
		}
		s.record(agent.ID, ref, "claim-lost", who)
		return nil, lost
	}

	// Off a spoke the claim takes the item out of hive-lite's pool by its
	// label. On a spoke the lease already does, and removing the label would
	// make hive-lite close the item and restart it only minutes after the
	// label returns, so the label stays.
	restore := spoke == nil && hasLabel(is.Labels, HiveLiteActionableLabel)
	if restore {
		remove = append(remove, HiveLiteActionableLabel)
	}
	// A failed write may have landed in part (the claimed-by label without
	// the stage, the old stage already replaced), so the rollback restores
	// every label the claim replaces; putting back one that never left is a
	// no-op.
	if err := s.store.AddIssueLabels(ctx, ref, StageClaimed, ClaimedByLabel); err != nil {
		return nil, errors.Join(err, s.rollbackClaim(ctx, agent.ID, ref, id, now, "label write failed", true, remove))
	}
	for _, l := range remove {
		if err := s.store.RemoveIssueLabel(ctx, ref, l); err != nil {
			return nil, errors.Join(err, s.rollbackClaim(ctx, agent.ID, ref, id, now, "label write failed", true, remove))
		}
	}
	c := &Claim{Ref: ref, Agent: agent.ID, ClaimedAt: now, ExpiresAt: expiry, LedgerID: id, restoreHiveLite: restore}
	if lease != nil {
		c.holdLease(spoke, lease)
	}
	s.claims[ref] = c
	s.record(agent.ID, ref, "claim", expiry.Format(time.RFC3339))
	cp := *c
	return &cp, nil
}

// withdraw rewrites a claim's ledger comment as withdrawn: not live, and
// carrying no hive:claim record, so it shadows nothing. Caller holds mu.
func (s *Service) withdraw(ctx context.Context, agent string, ref Ref, id int64, now time.Time, why string) error {
	if err := s.store.UpdateComment(ctx, ref, id, ledgerBody(agent, now, now, statusWithdrawn, why)); err != nil {
		return fmt.Errorf("withdrawing ledger comment %d: %w", id, err)
	}
	return nil
}

// rollbackClaim undoes a claim that failed after its ledger comment
// landed: the comment is withdrawn, the labels the claim replaces are put
// back, and the claim's own labels are taken off when added says they may
// have landed. Every step is attempted;
// their errors are joined. Should a label write fail here the issue may be
// left at stage/020 under the claimed-by label, but its newest claim
// record is then this withdrawn marker, which staleClaim recognises, so
// ListTasks offers it and ReapRepo reopens it. Caller holds mu.
func (s *Service) rollbackClaim(ctx context.Context, agent string, ref Ref, id int64, now time.Time, why string, added bool, removed []string) error {
	s.record(agent, ref, "claim-rolled-back", why)
	errs := []error{s.withdraw(ctx, agent, ref, id, now, "claim rolled back: "+why)}
	if len(removed) > 0 {
		errs = append(errs, s.store.AddIssueLabels(ctx, ref, removed...))
	}
	if added {
		for _, l := range []string{StageClaimed, ClaimedByLabel} {
			errs = append(errs, s.store.RemoveIssueLabel(ctx, ref, l))
		}
	}
	return errors.Join(errs...)
}

// labelsAfterExpiry is the label set expire leaves: every stage label and
// the external-claim label gone, stage/010-actionable present.
func labelsAfterExpiry(labels []string) []string {
	out := []string{StageActionable}
	for _, l := range labels {
		if !strings.HasPrefix(strings.ToLower(l), StagePrefix) && !strings.EqualFold(l, ClaimedByLabel) {
			out = append(out, l)
		}
	}
	return out
}

// firstLiveMarker returns the oldest live contributor-claim marker on the
// issue: in a race, the comment GitHub stored first is the claim that stands.
// Only the relay's own ledger comments count (as in holder), so a marker
// forged by another account cannot make a claim lose its race.
func firstLiveMarker(is Issue, ledgerAuthor string, now time.Time) (string, int64, bool) {
	for _, c := range is.Comments {
		if !trustedLedgerComment(c, ledgerAuthor) {
			continue
		}
		if agent, expiry, ok := ParseMarker(c.Body); ok && now.Before(expiry) {
			return agent, c.ID, true
		}
	}
	return "", 0, false
}

func ledgerComment(is Issue, id int64) string {
	for _, c := range is.Comments {
		if c.ID == id {
			return c.Body
		}
	}
	return ""
}

// live returns the agent's live claim on ref. The issue is always read:
// the ledger, not this writer's memory, decides who holds it, so a newer
// hive claim a person left on the issue ends the agent's hold here too. A
// claim this writer remembers keeps its hive-lite record; one it does not
// is rebuilt from the ledger. Caller holds mu.
func (s *Service) live(ctx context.Context, agent string, ref Ref, now time.Time) (*Claim, *Issue, error) {
	is, err := s.store.Issue(ctx, ref)
	if err != nil {
		return nil, nil, err
	}
	who, ledgerID, ok := holder(is, s.opts.TTL, s.opts.LedgerAuthor, now)
	if !ok || who != agent || ledgerID == 0 {
		return nil, nil, &ErrNoClaim{Ref: ref, Agent: agent}
	}
	body := ledgerComment(is, ledgerID)
	_, expiry, _ := ParseMarker(body)
	if c := s.claims[ref]; c != nil && c.Agent == agent && c.LedgerID == ledgerID {
		c.ExpiresAt = expiry
		if c.reported == "" {
			// Another writer may have reported the PR to the spoke.
			c.reported = parseReported(body)
		}
		return c, &is, nil
	}
	// A rebuilt claim does not know whether it took the issue out of
	// hive-lite's pool, so it never puts the pool label back. It holds no
	// spoke lease either (spokeLease takes the item again), but the ledger
	// says whether the spoke already has its PR.
	c := &Claim{Ref: ref, Agent: agent, ClaimedAt: now, ExpiresAt: expiry, LedgerID: ledgerID, reported: parseReported(body)}
	s.claims[ref] = c
	return c, &is, nil
}

// Heartbeat extends the agent's claim on ref by the service TTL and writes
// the new expiry into the ledger comment in place. No new comment is posted.
func (s *Service) Heartbeat(ctx context.Context, agent Agent, ref Ref, status, note string) (time.Time, error) {
	if !ValidAgentID(agent.ID) {
		return time.Time{}, ErrBadAgentID
	}
	spoke, err := s.spokeFor(agent, ref.Repo)
	if err != nil {
		return time.Time{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.opts.Now().UTC()
	c, _, err := s.live(ctx, agent.ID, ref, now)
	if err != nil {
		return time.Time{}, err
	}
	next := now.Add(s.opts.TTL)
	line := strings.TrimSpace(status)
	if note = strings.TrimSpace(note); note != "" {
		line = strings.TrimSpace(line + ": " + note)
	}
	if spoke != nil {
		// A spoke claim never outlives its lease (spokeTTL).
		next = now.Add(spokeTTL(s.opts.TTL))
	}
	if spoke != nil && c.reported == "" {
		// The lease is renewed first: a claim whose lease is gone ends
		// here, because hive-lite may already have handed the item to one
		// of its own workers. A writer holding no lease takes the item
		// again, or leaves the claim alone while the lease stands with the
		// writer that took it (ErrLeaseElsewhere). (A claim whose PR the
		// spoke already took has no lease left to renew; only its stage
		// move is pending.)
		lease, err := s.spokeLease(ctx, spoke, c)
		if err == nil {
			err = spoke.Heartbeat(ctx, lease, line)
		}
		if leaseGone(err) {
			return time.Time{}, s.loseLease(ctx, agent, ref, err)
		}
		if err != nil {
			return time.Time{}, err
		}
	}
	// The ledger is authoritative: the in-memory expiry moves only once
	// the write has landed.
	if err := s.store.UpdateComment(ctx, ref, c.LedgerID, liveLedgerBody(agent.ID, now, next, statusHeartbeat, line, c.reported)); err != nil {
		return time.Time{}, err
	}
	c.ExpiresAt = next
	s.record(agent.ID, ref, "heartbeat", line)
	return next, nil
}

// Release gives the claim back: the issue returns to stage/010-actionable
// and to hive-lite's pool when the claim took it out.
//
// On a spoke the lease is given back as declined once the stage move has
// landed, so hive-lite offers the item again without counting it against
// the contributor.
func (s *Service) Release(ctx context.Context, agent Agent, ref Ref, reason string) error {
	spoke, err := s.spokeFor(agent, ref.Repo)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	lease := s.heldLease(agent, ref)
	if err := s.end(ctx, agent, ref, StageActionable, statusReleased, reason, nil, true); err != nil {
		return err
	}
	s.releaseLease(ctx, spoke, lease, agent.ID, ref, reason)
	return nil
}

// heldLease is the spoke lease of agent's claim on ref in this writer's
// memory, or nil. It is read before end, which forgets the claim. Caller
// holds mu.
func (s *Service) heldLease(agent Agent, ref Ref) *hivelitequeue.Lease {
	if c := s.claims[ref]; c != nil && c.Agent == agent.ID {
		return c.lease
	}
	return nil
}

// ReportBlocked ends the claim with a structured reason. With needsHuman
// the issue parks at stage/045-needs-decision with needs-human; otherwise
// it returns to stage/010-actionable for the next agent.
func (s *Service) ReportBlocked(ctx context.Context, agent Agent, ref Ref, reason string, needsHuman bool, note string) error {
	switch reason {
	case ReasonMissingInfo, ReasonNeedsDecision, ReasonInfra, ReasonQuotaFrozen, ReasonDuplicate:
	default:
		return ErrBadReason
	}
	detail := reason
	if note = strings.TrimSpace(note); note != "" {
		detail += ": " + note
	}
	spoke, err := s.spokeFor(agent, ref.Repo)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	lease := s.heldLease(agent, ref)
	if needsHuman {
		// A contributor's worker that could not move the item has not asked
		// the owner a question: under the one rule (hivecommons/hive#27691)
		// this is the hand-off to the adjudicator and then the stuck state.
		// The label still keeps the item out of the pool.
		ctx = askpolicy.WithIntent(ctx, askpolicy.Intent{
			Producer: "contributor-report-blocked",
			Facts:    askpolicy.Facts{Kind: askpolicy.KindIssue, WorkerFailed: true},
			Tried:    askpolicy.StepsSpent(),
		})
		if err := s.end(ctx, agent, ref, StageNeedsDecision, statusBlocked, detail, []string{NeedsHumanLabel}, false); err != nil {
			return err
		}
		// A park for a person is task_failed on the spoke, with the same
		// structured reason; the needs-human label keeps it out of
		// hive-lite's pool while it waits. As with releaseLease, a relay
		// error is recorded, not returned: the park has landed, and the
		// needs-human label keeps the item out of hive-lite's offers even
		// once the unreported lease lapses.
		if spoke != nil && lease != nil {
			if err := spoke.Fail(ctx, lease, reason, detail); err != nil && !leaseGone(err) {
				s.record(agent.ID, ref, "hive-lite-fail-failed", err.Error())
			}
		}
		return nil
	}
	if err := s.end(ctx, agent, ref, StageActionable, statusBlocked, detail, nil, true); err != nil {
		return err
	}
	s.releaseLease(ctx, spoke, lease, agent.ID, ref, detail)
	return nil
}

var (
	// bareRefPattern is a bare `#N`, which can only mean the PR's own
	// repository.
	bareRefPattern = regexp.MustCompile(`(?:^|[^A-Za-z0-9/])#(\d+)\b`)
	// urlRefPattern is a full `<owner>/<repo>/issues/N` reference. The
	// owner/repo is checked against the claimed issue's repository: a link
	// to another repository's issue with the same number must not satisfy
	// the must-reference-the-issue rule.
	urlRefPattern = regexp.MustCompile(`([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/issues/(\d+)\b`)
)

// Submit links the PR to the claimed issue and hands it to Hive's review
// lanes: the issue moves to stage/040-covered-by-pr and the claim ends. The
// PR must be open, on the issue's repository and reference the issue in its
// title or body. No merge authority is implied.
func (s *Service) Submit(ctx context.Context, agent Agent, ref Ref, prURL, summary, tests string) (*Submission, error) {
	if !strings.HasPrefix(prURL, "https://") {
		return nil, &ErrPR{URL: prURL, Reason: "not an https pull request URL"}
	}
	pr, err := s.store.PullRequest(ctx, prURL)
	if err != nil {
		return nil, err
	}
	switch {
	case !strings.EqualFold(pr.State, "open"):
		return nil, &ErrPR{URL: prURL, Reason: "not open (" + pr.State + ")"}
	case pr.Draft:
		return nil, &ErrPR{URL: prURL, Reason: "still a draft"}
	case !strings.EqualFold(pr.Repo, ref.Repo):
		return nil, &ErrPR{URL: prURL, Reason: "on " + pr.Repo + ", not " + ref.Repo}
	case !referencesIssue(pr, ref.Number, ref.Repo):
		return nil, &ErrPR{URL: prURL, Reason: fmt.Sprintf("does not reference #%d in its title or body", ref.Number)}
	}
	// Everything the hive writes back — the ledger comment, the spoke report,
	// the submission — names the PR by the canonical URL GitHub served, never
	// by the agent's raw string: ParsePullRequestURL checks scheme, user, host
	// and path only, so a query or fragment in the raw URL could otherwise
	// carry an @mention into a comment posted by the hive's App.
	prURL = pr.URL
	var note strings.Builder
	fmt.Fprintf(&note, "🔗 Submitted %s", prURL)
	if summary = strings.TrimSpace(summary); summary != "" {
		note.WriteString("\n\n" + summary)
	}
	if tests = strings.TrimSpace(tests); tests != "" {
		note.WriteString("\n\nTests: " + tests)
	}
	spoke, err := s.spokeFor(agent, ref.Repo)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sub := &Submission{Ref: ref, Agent: agent.ID, PRURL: prURL, Stage: StageCoveredByPR}
	if spoke != nil {
		// hive-lite adopts only a PR reported to it, so the report comes
		// first and the stage move only once the spoke has it.
		spokeName, err := s.reportToSpoke(ctx, spoke, agent, ref, prURL, summary)
		if err != nil {
			return nil, err
		}
		sub.HiveLiteSpoke = spokeName
	}
	if err := s.end(ctx, agent, ref, StageCoveredByPR, statusSubmitted, note.String(), nil, false); err != nil {
		return nil, err
	}
	return sub, nil
}

// reportToSpoke reports prURL through the claim's lease (task_complete),
// which ends the lease and hands the PR to hive-lite's review and merge
// lanes. A lease already gone ends the claim (loseLease). A PR the spoke
// already accepted for this claim is not reported again, so a submit
// retried after a failed stage move can finish. Caller holds mu.
func (s *Service) reportToSpoke(ctx context.Context, spoke HiveLiteSpoke, agent Agent, ref Ref, prURL, summary string) (string, error) {
	c, _, err := s.live(ctx, agent.ID, ref, s.opts.Now().UTC())
	if err != nil {
		return "", err
	}
	switch {
	case c.reported == prURL:
		return c.Spoke, nil
	case c.reported != "":
		return "", &ErrPR{URL: prURL, Reason: "the hive-lite spoke already has " + c.reported + " for this claim"}
	}
	lease, err := s.spokeLease(ctx, spoke, c)
	if err == nil {
		err = spoke.Submit(ctx, lease, prURL, summary)
	}
	if leaseGone(err) {
		return "", s.loseLease(ctx, agent, ref, err)
	}
	if err != nil {
		return "", err
	}
	c.reported, c.lease = prURL, nil
	s.record(agent.ID, ref, "hive-lite-reported", prURL)
	// The report is kept in the ledger as well, so that a retry through
	// another writer, or after a restart, finishes the stage move instead of
	// asking a spoke that no longer leases the item. The stage move comes
	// next and rewrites this comment anyway, so a failure here is recorded,
	// not returned.
	now := s.opts.Now().UTC()
	if err := s.store.UpdateComment(ctx, ref, c.LedgerID, liveLedgerBody(agent.ID, now, c.ExpiresAt, statusHeartbeat, "PR reported to hive-lite", prURL)); err != nil {
		s.record(agent.ID, ref, "hive-lite-reported-ledger-failed", err.Error())
	}
	return c.Spoke, nil
}

func referencesIssue(pr PullRequest, number int, repo string) bool {
	want := fmt.Sprint(number)
	text := pr.Title + "\n" + pr.Body
	for _, m := range bareRefPattern.FindAllStringSubmatch(text, -1) {
		if m[1] == want {
			return true
		}
	}
	for _, m := range urlRefPattern.FindAllStringSubmatch(text, -1) {
		if m[2] == want && strings.EqualFold(m[1], repo) {
			return true
		}
	}
	return false
}

// end finishes the agent's claim on ref by moving the issue to stage `to`,
// dropping the external-claim label, optionally restoring hive-lite's pool
// label, and writing the outcome into the ledger comment. Caller holds mu.
func (s *Service) end(ctx context.Context, agent Agent, ref Ref, to string, status ledgerStatus, note string, extra []string, restore bool) error {
	if !ValidAgentID(agent.ID) {
		return ErrBadAgentID
	}
	now := s.opts.Now().UTC()
	c, is, err := s.live(ctx, agent.ID, ref, now)
	if err != nil {
		return err
	}
	if err := s.move(ctx, ref, is.Labels, to, extra, restore && c.restoreHiveLite); err != nil {
		return err
	}
	if err := s.store.UpdateComment(ctx, ref, c.LedgerID, ledgerBody(agent.ID, now, now, status, note)); err != nil {
		return err
	}
	delete(s.claims, ref)
	s.record(agent.ID, ref, string(status), note)
	return nil
}

// expire returns a claim's issue to stage/010-actionable and writes the
// expiry into its ledger comment, when that comment still exists. moved
// reports whether the labels changed: a label write error leaves the issue
// as it was, a ledger write error comes after the issue has been reopened.
// why says why the claim ended early (a usage takeover); empty means it
// lapsed without a heartbeat. Caller holds mu.
func (s *Service) expire(ctx context.Context, labels []string, c Claim, now time.Time, why string) (moved bool, err error) {
	if err := s.move(ctx, c.Ref, labels, StageActionable, nil, c.restoreHiveLite); err != nil {
		return false, err
	}
	s.record(c.Agent, c.Ref, string(statusExpired), why)
	if c.LedgerID == 0 {
		return true, nil
	}
	// The ended record is stamped at the lapsed claim's own expiry, never at
	// now: the reclaiming claim is written in the same second, and
	// issueclaim.Latest keeps the first claim on equal start times and the
	// expired comment is earlier in comment order. A tie would therefore
	// leave the hive reading the expired record as the holder.
	ended := c.ExpiresAt.UTC()
	if !ended.Before(now) {
		ended = now.Add(-time.Second)
	}
	note := "no heartbeat before " + c.ExpiresAt.Format(time.RFC3339)
	if why != "" {
		note = "takeover-eligible: " + why
	}
	return true, s.store.UpdateComment(ctx, c.Ref, c.LedgerID, ledgerBody(c.Agent, ended, ended, statusExpired, note))
}

// move applies one stage transition with its label writes. An issue already
// at `to` is not an illegal self-edge but a retry of a move whose label
// writes landed before a later step (the ledger write) failed: the label
// writes are re-applied idempotently so the caller can finish.
//
// An issue a person parked at stage/045 while it was claimed stays parked:
// the claim ends, but giving work back is not an answer to the park.
func (s *Service) move(ctx context.Context, ref Ref, labels []string, to string, extra []string, restoreHiveLite bool) error {
	if to == StageActionable && Stage(labels) == StageNeedsDecision {
		to, restoreHiveLite = StageNeedsDecision, false
	}
	var remove []string
	if strings.EqualFold(Stage(labels), to) {
		remove = stageLabelsExcept(labels, to)
	} else {
		var err error
		if remove, err = transition(ref, labels, to); err != nil {
			return err
		}
	}
	add := append([]string{to}, extra...)
	if restoreHiveLite && !hasLabel(labels, HiveLiteActionableLabel) {
		add = append(add, HiveLiteActionableLabel)
	}
	if err := s.store.AddIssueLabels(ctx, ref, add...); err != nil {
		return err
	}
	if hasLabel(labels, ClaimedByLabel) {
		remove = append(remove, ClaimedByLabel)
	}
	for _, l := range remove {
		if err := s.store.RemoveIssueLabel(ctx, ref, l); err != nil {
			return err
		}
	}
	return nil
}

// Reap returns every expired claim's issue to stage/010-actionable with a
// ledger note, and forgets claims whose issue has already moved on. A live
// claim whose holder's usage makes the task takeover-eligible
// (usageTakeover) is reopened too, before its TTL. It returns the issues it
// reopened; a write error on one issue does not stop the others.
func (s *Service) Reap(ctx context.Context) ([]Ref, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.opts.Now().UTC()
	var reaped []Ref
	var errs []error
	for ref, c := range s.claims {
		if now.Before(c.ExpiresAt) {
			// Only a frozen holder can lose a live claim, so the issue is
			// read only then.
			if s.opts.Usage.Status(c.Agent, now).State != contributorusage.StateFrozen {
				continue
			}
			is, err := s.store.Issue(ctx, ref)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			taken, why, ok := s.usageTakeover(is, now)
			if !ok || taken.Agent != c.Agent || taken.LedgerID != c.LedgerID {
				continue
			}
			taken.restoreHiveLite = c.restoreHiveLite
			moved, err := s.expire(ctx, is.Labels, taken, now, why)
			if err != nil {
				errs = append(errs, err)
			}
			if moved {
				// The frozen holder's lease would otherwise stand for up to
				// hivelitequeue.ClaimTTL, and no claimant could take the
				// item list_tasks now offers.
				s.dropLease(ctx, c, "takeover-eligible: "+why)
				delete(s.claims, ref)
				reaped = append(reaped, ref)
			}
			continue
		}
		is, err := s.store.Issue(ctx, ref)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if Stage(is.Labels) != StageClaimed {
			// Submitted or parked through another path; nothing to reopen.
			s.dropLease(ctx, c, "contributor claim ended elsewhere")
			delete(s.claims, ref)
			continue
		}
		if who, ledgerID, ok := holder(is, s.opts.TTL, s.opts.LedgerAuthor, now); ok {
			if who == c.Agent && ledgerID == c.LedgerID {
				// Our own marker is still live: another writer renewed it.
				// The ledger is authoritative, so follow it.
				_, c.ExpiresAt, _ = ParseMarker(ledgerComment(is, ledgerID))
				continue
			}
			// Someone re-claimed the lapsed issue (through another writer,
			// or a human /claim): it is theirs now, not ours to reopen.
			s.dropLease(ctx, c, "contributor claim lapsed")
			delete(s.claims, ref)
			continue
		}
		moved, err := s.expire(ctx, is.Labels, *c, now, "")
		if err != nil {
			errs = append(errs, err)
		}
		if !moved {
			continue
		}
		s.dropLease(ctx, c, "contributor claim lapsed")
		delete(s.claims, ref)
		reaped = append(reaped, ref)
	}
	sortRefs(reaped)
	return reaped, errors.Join(errs...)
}

// ReapRepo sweeps repo for issues a writer that no longer runs left at
// stage/020-claimed under an expired external claim (staleClaim) and
// returns each to stage/010-actionable with a ledger note. It is the
// restart-safe counterpart of Reap, which only knows this process's claims.
// It also reopens a live contributor claim whose holder's usage makes the
// task takeover-eligible (usageTakeover). A reopened issue does not get
// hive-lite/actionable back unless this writer made the claim: no record
// says whether the claim removed it.
func (s *Service) ReapRepo(ctx context.Context, repo string) ([]Ref, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.opts.Now().UTC()
	issues, err := s.store.ListIssues(ctx, repo, StageClaimed)
	if err != nil {
		return nil, err
	}
	var reaped []Ref
	var errs []error
	for _, is := range issues {
		if !hasLabel(is.Labels, ClaimedByLabel) {
			// Every contributor claim wears it; spare the comment read.
			continue
		}
		if is, err = s.withComments(ctx, is); err != nil {
			errs = append(errs, err)
			continue
		}
		why := ""
		stale, ok := staleClaim(is, s.opts.TTL, s.opts.LedgerAuthor, now)
		if !ok {
			if stale, why, ok = s.usageTakeover(is, now); !ok {
				continue
			}
		}
		// The claim as this writer remembers it, when it made it: what it
		// did to hive-lite's pool label, and the spoke lease it holds.
		mine := s.claims[is.Ref]
		if mine != nil && (mine.Agent != stale.Agent || mine.LedgerID != stale.LedgerID) {
			mine = nil
		}
		if mine != nil && why != "" {
			stale.restoreHiveLite = mine.restoreHiveLite
		}
		moved, err := s.expire(ctx, is.Labels, stale, now, why)
		if err != nil {
			errs = append(errs, err)
		}
		if !moved {
			continue
		}
		if why != "" {
			s.dropLease(ctx, mine, "takeover-eligible: "+why)
		} else {
			s.dropLease(ctx, mine, "contributor claim lapsed")
		}
		delete(s.claims, is.Ref)
		reaped = append(reaped, is.Ref)
	}
	sortRefs(reaped)
	return reaped, errors.Join(errs...)
}

func sortRefs(refs []Ref) {
	sort.Slice(refs, func(i, j int) bool {
		return refs[i].Repo < refs[j].Repo || refs[i].Repo == refs[j].Repo && refs[i].Number < refs[j].Number
	})
}

// WhoAmI reports the agent's identity, effective caps and live claims.
func (s *Service) WhoAmI(agent Agent) Identity {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.opts.Now().UTC()
	id := Identity{Agent: agent, EffectiveClaimCap: s.capFor(agent), TTL: s.opts.TTL.String(), Claims: []Claim{}}
	for _, c := range s.claims {
		if c.Agent == agent.ID && now.Before(c.ExpiresAt) {
			id.Claims = append(id.Claims, *c)
		}
	}
	sort.Slice(id.Claims, func(i, j int) bool { return id.Claims[i].Ref.String() < id.Claims[j].Ref.String() })
	id.Usage = s.opts.Usage.Status(agent.ID, now).Summary()
	return id
}
