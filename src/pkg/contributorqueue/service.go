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
)

// Defaults for a Service whose Options leave them zero.
const (
	// DefaultTTL is how long a claim stands without a heartbeat.
	DefaultTTL = 30 * time.Minute
	// DefaultClaimCap is how many live claims one agent may hold through
	// one writer. The count is this process's memory, so it is a
	// per-writer limit: the trust layer (#25287) owns the cross-writer cap.
	DefaultClaimCap = 3
	// MaxTTL caps what a claim_task call may ask for.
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
}

// Issue is what the service reads about one issue.
type Issue struct {
	Ref
	Title     string
	Body      string
	URL       string
	Labels    []string
	Assignees []string
	// Comments are oldest first.
	Comments  []Comment
	UpdatedAt time.Time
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
// tier grants. A zero ClaimCap takes the service default.
type Agent struct {
	ID       string   `json:"id"`
	Tier     string   `json:"tier,omitempty"`
	ClaimCap int      `json:"claim_cap,omitempty"`
	Repos    []string `json:"repos,omitempty"`
}

// Options tune a Service.
type Options struct {
	// TTL is the claim lifetime without a heartbeat; DefaultTTL when zero.
	TTL time.Duration
	// ClaimCap is the per-agent live-claim cap; DefaultClaimCap when zero.
	ClaimCap int
	// AllowUnapproved lets list_tasks and claim_task take issues without
	// approved-direction. Off by default: repository policy decides.
	AllowUnapproved bool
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
	// Scope is the size/* label's value, or "unknown".
	Scope string `json:"scope"`
}

// Submission is what submit_work recorded.
type Submission struct {
	Ref
	Agent string `json:"agent"`
	PRURL string `json:"pr_url"`
	Stage string `json:"stage"`
}

// Identity is whoami's answer.
type Identity struct {
	Agent
	EffectiveClaimCap int     `json:"effective_claim_cap"`
	TTL               string  `json:"claim_ttl"`
	Claims            []Claim `json:"claims"`
}

// Event is one audit record: who did what to which issue, when.
type Event struct {
	At     time.Time `json:"at"`
	Agent  string    `json:"agent"`
	Ref    Ref       `json:"ref"`
	Action string    `json:"action"`
	Detail string    `json:"detail,omitempty"`
}

// ErrClaimed is a claim on an issue someone else holds.
type ErrClaimed struct {
	Ref    Ref
	Holder string
}

func (e *ErrClaimed) Error() string {
	return fmt.Sprintf("%s is already claimed by %s", e.Ref, e.Holder)
}

// ErrNoClaim is a heartbeat, submit, release or blocked report for an issue
// the agent does not hold.
type ErrNoClaim struct {
	Ref   Ref
	Agent string
}

func (e *ErrNoClaim) Error() string {
	return fmt.Sprintf("%s holds no live claim on %s", e.Agent, e.Ref)
}

// ErrClaimCap is a claim past the agent's live-claim cap.
type ErrClaimCap struct {
	Agent string
	Cap   int
}

func (e *ErrClaimCap) Error() string {
	return fmt.Sprintf("%s already holds %d live claims; release or submit one first", e.Agent, e.Cap)
}

// ErrRepoNotGranted is a claim in a repository the agent's enrollment does
// not list.
type ErrRepoNotGranted struct {
	Agent string
	Repo  string
}

func (e *ErrRepoNotGranted) Error() string {
	return fmt.Sprintf("%s is not enrolled for %s", e.Agent, e.Repo)
}

// Trust tiers, lowest first: the ladder pkg/contributortrust (#25287)
// computes. An Agent whose Tier is empty or unknown is treated as a
// newcomer, so a missing enrollment field never widens what it may claim.
const (
	TierNewcomer            = "newcomer"
	TierContributor         = "contributor"
	TierMaintainerSponsored = "maintainer-sponsored"
)

var tierRank = map[string]int{TierNewcomer: 0, TierContributor: 1, TierMaintainerSponsored: 2}

// tierAllows reports whether an agent of tier have may take an item that
// requires tier need.
func tierAllows(have, need string) bool {
	return tierRank[strings.ToLower(strings.TrimSpace(have))] >= tierRank[need]
}

// ErrTier is a claim on an issue that needs a higher trust tier than the
// agent's enrollment grants.
type ErrTier struct {
	Ref      Ref
	Agent    string
	Have     string
	Required string
}

func (e *ErrTier) Error() string {
	have := e.Have
	if have == "" {
		have = TierNewcomer
	}
	return fmt.Sprintf("%s needs trust tier %s; %s is %s", e.Ref, e.Required, e.Agent, have)
}

// ErrHeld is a claim on an issue a hold or needs-human label parks.
type ErrHeld struct {
	Ref   Ref
	Label string
}

func (e *ErrHeld) Error() string { return fmt.Sprintf("%s is held by label %q", e.Ref, e.Label) }

// ErrNotApproved is a claim on an issue without approved-direction when the
// service requires it.
type ErrNotApproved struct{ Ref Ref }

func (e *ErrNotApproved) Error() string {
	return fmt.Sprintf("%s has no %s label; a maintainer adds it, the contributor MCP never does", e.Ref, ApprovedDirectionLabel)
}

// ErrPR is a PR submit_work refuses.
type ErrPR struct {
	URL    string
	Reason string
}

func (e *ErrPR) Error() string { return fmt.Sprintf("pull request %s: %s", e.URL, e.Reason) }

// ErrBadReason is a report_blocked reason outside the enum.
var ErrBadReason = errors.New("contributorqueue: reason must be one of missing-info, needs-decision, infra, quota-frozen, duplicate")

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
	if opts.ClaimCap <= 0 {
		opts.ClaimCap = DefaultClaimCap
	}
	if opts.Now == nil {
		opts.Now = time.Now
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
	if a.ClaimCap > 0 {
		return a.ClaimCap
	}
	return s.opts.ClaimCap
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

// ListTasks reads the issues at stage/010-actionable in repo, plus the ones
// at stage/020-claimed whose external claim has expired (staleClaim), and
// returns the ones agent may claim: in a repository its enrollment grants,
// approved (unless AllowUnapproved), not held, not parked for a person, not
// claimed by anyone, and within its trust tier. limit > 0 truncates.
func (s *Service) ListTasks(ctx context.Context, agent Agent, repo string, limit int) ([]Task, error) {
	if err := checkAgent(agent, repo); err != nil {
		return nil, err
	}
	issues, err := s.store.ListIssues(ctx, repo, StageActionable)
	if err != nil {
		return nil, err
	}
	claimed, err := s.store.ListIssues(ctx, repo, StageClaimed)
	if err != nil {
		return nil, err
	}
	issues = append(issues, claimed...)
	now := s.opts.Now()
	var tasks []Task
	seen := map[Ref]bool{}
	for _, is := range issues {
		if seen[is.Ref] || s.offerable(is, now) != nil {
			continue
		}
		seen[is.Ref] = true
		t := describe(is)
		if !tierAllows(agent.Tier, t.TrustTierRequired) {
			continue
		}
		tasks = append(tasks, t)
		if limit > 0 && len(tasks) == limit {
			break
		}
	}
	return tasks, nil
}

// offerable returns why the issue may not be claimed right now, or nil. An
// issue a departed writer left at stage/020-claimed with an expired
// external claim is offerable: Claim expires it on the way in.
func (s *Service) offerable(is Issue, now time.Time) error {
	if l := holdLabel(is.Labels); l != "" {
		return &ErrHeld{Ref: is.Ref, Label: l}
	}
	if hasLabel(is.Labels, NeedsHumanLabel) || Stage(is.Labels) == StageNeedsDecision {
		return &ErrHeld{Ref: is.Ref, Label: NeedsHumanLabel}
	}
	_, stale := staleClaim(is, s.opts.TTL, now)
	if Stage(is.Labels) != StageActionable && !stale {
		return &ErrIllegalTransition{Ref: is.Ref, Current: Stage(is.Labels), To: StageClaimed}
	}
	for _, l := range is.Labels {
		if strings.HasPrefix(strings.ToLower(l), ClaimedByPrefix) && !(stale && strings.EqualFold(l, ClaimedByLabel)) {
			return &ErrClaimed{Ref: is.Ref, Holder: l}
		}
	}
	if who, _, ok := holder(is, s.opts.TTL, now); ok {
		return &ErrClaimed{Ref: is.Ref, Holder: who}
	}
	if !s.opts.AllowUnapproved && !hasLabel(is.Labels, ApprovedDirectionLabel) {
		return &ErrNotApproved{Ref: is.Ref}
	}
	return nil
}

var (
	checkboxLine = regexp.MustCompile(`^\s*[-*]\s*\[[ xX]\]\s*(.+)$`)
	acceptanceHd = regexp.MustCompile(`(?i)^\s*(#+\s*)?(done when|acceptance( criteria)?)\b`)
	backtickPath = regexp.MustCompile("`([A-Za-z0-9_./-]+/[A-Za-z0-9_.-]+)`")
	sizeLabel    = regexp.MustCompile(`(?i)^size/(.+)$`)
)

// describe turns an offerable issue into the task list_tasks returns.
func describe(is Issue) Task {
	t := Task{Ref: is.Ref, Title: is.Title, URL: is.URL, Scope: "unknown", TrustTierRequired: "contributor"}
	t.Labels = append([]string(nil), is.Labels...)
	sort.Strings(t.Labels)
	for _, l := range is.Labels {
		if m := sizeLabel.FindStringSubmatch(l); m != nil {
			t.Scope = m[1]
		}
	}
	switch {
	case hasLabel(is.Labels, "security"):
		t.TrustTierRequired = "maintainer-sponsored"
	case hasLabel(is.Labels, ApprovedDirectionLabel):
		t.TrustTierRequired = "newcomer"
	}
	inSection := false
	for _, line := range strings.Split(is.Body, "\n") {
		if m := checkboxLine.FindStringSubmatch(line); m != nil {
			t.Acceptance = append(t.Acceptance, strings.TrimSpace(m[1]))
			continue
		}
		if acceptanceHd.MatchString(line) {
			inSection = true
			if _, rest, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(rest) != "" {
				t.Acceptance = append(t.Acceptance, strings.TrimSpace(rest))
			}
			continue
		}
		if inSection {
			if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
				inSection = false
				continue
			}
			t.Acceptance = append(t.Acceptance, strings.TrimSpace(strings.TrimLeft(line, " -*")))
		}
	}
	seen := map[string]bool{}
	for _, m := range backtickPath.FindAllStringSubmatch(is.Body, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			t.Files = append(t.Files, m[1])
		}
	}
	return t
}

// checkAgent refuses an identity outside the `<sponsor>/<name>` shape and,
// when the enrollment lists repositories, a repository outside them.
func checkAgent(agent Agent, repo string) error {
	if !ValidAgentID(agent.ID) {
		return ErrBadAgentID
	}
	if len(agent.Repos) == 0 {
		return nil
	}
	for _, r := range agent.Repos {
		if strings.EqualFold(strings.TrimSpace(r), repo) {
			return nil
		}
	}
	return &ErrRepoNotGranted{Agent: agent.ID, Repo: repo}
}

// Claim takes ref for agent. It is an atomic compare-and-set against the
// issue as GitHub shows it: the claim lands only while the issue is still
// at stage/010-actionable with no live holder, or at stage/020-claimed
// under an external claim that expired while no writer was running (that
// claim is expired first). A retry by the same agent returns a copy of the
// existing claim without writing. ttl <= 0 takes the service TTL; larger
// than MaxTTL is clamped.
func (s *Service) Claim(ctx context.Context, agent Agent, ref Ref, ttl time.Duration) (*Claim, error) {
	if err := checkAgent(agent, ref.Repo); err != nil {
		return nil, err
	}
	if ttl <= 0 {
		ttl = s.opts.TTL
	}
	if ttl > MaxTTL {
		ttl = MaxTTL
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.opts.Now().UTC()

	is, err := s.store.Issue(ctx, ref)
	if err != nil {
		return nil, err
	}
	if who, ledgerID, ok := holder(is, s.opts.TTL, now); ok {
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
		_, expiry, _ := ParseMarker(ledgerComment(is, ledgerID))
		c := &Claim{Ref: ref, Agent: agent.ID, ClaimedAt: now, ExpiresAt: expiry, LedgerID: ledgerID}
		s.claims[ref] = c
		cp := *c
		return &cp, nil
	}
	if err := s.offerable(is, now); err != nil {
		return nil, err
	}
	if need := describe(is).TrustTierRequired; !tierAllows(agent.Tier, need) {
		return nil, &ErrTier{Ref: ref, Agent: agent.ID, Have: agent.Tier, Required: need}
	}
	if n, limit := s.liveCount(agent.ID, now), s.capFor(agent); n >= limit {
		return nil, &ErrClaimCap{Agent: agent.ID, Cap: limit}
	}
	if stale, ok := staleClaim(is, s.opts.TTL, now); ok {
		// A departed writer's expired claim: return the issue to 010 on
		// labels and ledger first, so the claim below is the ordinary
		// 010→020 edge.
		if _, err := s.expire(ctx, is.Labels, stale, now); err != nil {
			return nil, err
		}
		delete(s.claims, ref)
		is.Labels = labelsAfterExpiry(is.Labels)
	}
	remove, err := transition(ref, is.Labels, StageClaimed)
	if err != nil {
		return nil, err
	}

	if err := s.store.AddIssueLabels(ctx, ref, StageClaimed, ClaimedByLabel); err != nil {
		return nil, err
	}
	restore := hasLabel(is.Labels, HiveLiteActionableLabel)
	if restore {
		remove = append(remove, HiveLiteActionableLabel)
	}
	for _, l := range remove {
		if err := s.store.RemoveIssueLabel(ctx, ref, l); err != nil {
			return nil, err
		}
	}
	expiry := now.Add(ttl)
	id, err := s.store.CreateComment(ctx, ref, ledgerBody(agent.ID, expiry, statusClaimed, ""))
	if err != nil {
		return nil, err
	}
	// Compare after set: a claim another writer landed between our read and
	// our comment is older than ours, so it wins and ours is withdrawn.
	again, err := s.store.Issue(ctx, ref)
	if err != nil {
		return nil, err
	}
	if who, _, ok := firstLiveMarker(again, now); ok && who != agent.ID {
		lost := &ErrClaimed{Ref: ref, Holder: who}
		if err := s.store.UpdateComment(ctx, ref, id, ledgerBody(agent.ID, now, statusReleased, "lost the claim race to `"+who+"`")); err != nil {
			// Our marker is still live and newest: until it is withdrawn a
			// restarted writer would read us as the holder. Say so rather
			// than record the loss as if the withdrawal had landed.
			s.record(agent.ID, ref, "claim-lost-withdraw-failed", who)
			return nil, errors.Join(lost, fmt.Errorf("withdrawing ledger comment %d: %w", id, err))
		}
		s.record(agent.ID, ref, "claim-lost", who)
		return nil, lost
	}
	c := &Claim{Ref: ref, Agent: agent.ID, ClaimedAt: now, ExpiresAt: expiry, LedgerID: id, restoreHiveLite: restore}
	s.claims[ref] = c
	s.record(agent.ID, ref, "claim", expiry.Format(time.RFC3339))
	cp := *c
	return &cp, nil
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
func firstLiveMarker(is Issue, now time.Time) (string, int64, bool) {
	for _, c := range is.Comments {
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

// live returns the agent's live claim on ref, rebuilding it from the issue
// ledger when this writer does not remember it.
func (s *Service) live(ctx context.Context, agent string, ref Ref, now time.Time) (*Claim, *Issue, error) {
	is, err := s.store.Issue(ctx, ref)
	if err != nil {
		return nil, nil, err
	}
	if c := s.claims[ref]; c != nil && c.Agent == agent && now.Before(c.ExpiresAt) {
		return c, &is, nil
	}
	if who, ledgerID, ok := holder(is, s.opts.TTL, now); ok && who == agent && ledgerID != 0 {
		// A rebuilt claim does not know whether it took the issue out of
		// hive-lite's pool, so it never puts the pool label back.
		_, expiry, _ := ParseMarker(ledgerComment(is, ledgerID))
		c := &Claim{Ref: ref, Agent: agent, ClaimedAt: now, ExpiresAt: expiry, LedgerID: ledgerID}
		s.claims[ref] = c
		return c, &is, nil
	}
	return nil, nil, &ErrNoClaim{Ref: ref, Agent: agent}
}

// Heartbeat extends the agent's claim on ref by the service TTL and writes
// the new expiry into the ledger comment in place. No new comment is posted.
func (s *Service) Heartbeat(ctx context.Context, agent Agent, ref Ref, status, note string) (time.Time, error) {
	if !ValidAgentID(agent.ID) {
		return time.Time{}, ErrBadAgentID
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
	// The ledger is authoritative: the in-memory expiry moves only once
	// the write has landed.
	if err := s.store.UpdateComment(ctx, ref, c.LedgerID, ledgerBody(agent.ID, next, statusHeartbeat, line)); err != nil {
		return time.Time{}, err
	}
	c.ExpiresAt = next
	s.record(agent.ID, ref, "heartbeat", line)
	return next, nil
}

// Release gives the claim back: the issue returns to stage/010-actionable
// and to hive-lite's pool when the claim took it out.
func (s *Service) Release(ctx context.Context, agent Agent, ref Ref, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.end(ctx, agent, ref, StageActionable, statusReleased, reason, nil, true)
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
	s.mu.Lock()
	defer s.mu.Unlock()
	if needsHuman {
		return s.end(ctx, agent, ref, StageNeedsDecision, statusBlocked, detail, []string{NeedsHumanLabel}, false)
	}
	return s.end(ctx, agent, ref, StageActionable, statusBlocked, detail, nil, true)
}

var issueRefPattern = regexp.MustCompile(`(?:^|[^A-Za-z0-9/])#(\d+)\b|/issues/(\d+)\b`)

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
	case !referencesIssue(pr, ref.Number):
		return nil, &ErrPR{URL: prURL, Reason: fmt.Sprintf("does not reference #%d in its title or body", ref.Number)}
	}
	var note strings.Builder
	fmt.Fprintf(&note, "🔗 Submitted %s", prURL)
	if summary = strings.TrimSpace(summary); summary != "" {
		note.WriteString("\n\n" + summary)
	}
	if tests = strings.TrimSpace(tests); tests != "" {
		note.WriteString("\n\nTests: " + tests)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.end(ctx, agent, ref, StageCoveredByPR, statusSubmitted, note.String(), nil, false); err != nil {
		return nil, err
	}
	return &Submission{Ref: ref, Agent: agent.ID, PRURL: prURL, Stage: StageCoveredByPR}, nil
}

func referencesIssue(pr PullRequest, number int) bool {
	want := fmt.Sprint(number)
	for _, m := range issueRefPattern.FindAllStringSubmatch(pr.Title+"\n"+pr.Body, -1) {
		if m[1] == want || m[2] == want {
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
	if err := s.store.UpdateComment(ctx, ref, c.LedgerID, ledgerBody(agent.ID, now, status, note)); err != nil {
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
// Caller holds mu.
func (s *Service) expire(ctx context.Context, labels []string, c Claim, now time.Time) (moved bool, err error) {
	if err := s.move(ctx, c.Ref, labels, StageActionable, nil, c.restoreHiveLite); err != nil {
		return false, err
	}
	s.record(c.Agent, c.Ref, string(statusExpired), "")
	if c.LedgerID == 0 {
		return true, nil
	}
	return true, s.store.UpdateComment(ctx, c.Ref, c.LedgerID, ledgerBody(c.Agent, now, statusExpired, "no heartbeat before "+c.ExpiresAt.Format(time.RFC3339)))
}

// move applies one stage transition with its label writes. An issue already
// at `to` is not an illegal self-edge but a retry of a move whose label
// writes landed before a later step (the ledger write) failed: the label
// writes are re-applied idempotently so the caller can finish.
func (s *Service) move(ctx context.Context, ref Ref, labels []string, to string, extra []string, restoreHiveLite bool) error {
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
// ledger note, and forgets claims whose issue has already moved on. It
// returns the issues it reopened; a write error on one issue does not stop
// the others.
func (s *Service) Reap(ctx context.Context) ([]Ref, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.opts.Now().UTC()
	var reaped []Ref
	var errs []error
	for ref, c := range s.claims {
		if now.Before(c.ExpiresAt) {
			continue
		}
		is, err := s.store.Issue(ctx, ref)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if Stage(is.Labels) != StageClaimed {
			// Submitted or parked through another path; nothing to reopen.
			delete(s.claims, ref)
			continue
		}
		if who, ledgerID, ok := holder(is, s.opts.TTL, now); ok {
			if who == c.Agent && ledgerID == c.LedgerID {
				// Our own marker is still live: another writer renewed it.
				// The ledger is authoritative, so follow it.
				_, c.ExpiresAt, _ = ParseMarker(ledgerComment(is, ledgerID))
				continue
			}
			// Someone re-claimed the lapsed issue (through another writer,
			// or a human /claim): it is theirs now, not ours to reopen.
			delete(s.claims, ref)
			continue
		}
		moved, err := s.expire(ctx, is.Labels, *c, now)
		if err != nil {
			errs = append(errs, err)
		}
		if !moved {
			continue
		}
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
// A reopened issue does not get hive-lite/actionable back: no record says
// whether the claim removed it.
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
		stale, ok := staleClaim(is, s.opts.TTL, now)
		if !ok {
			continue
		}
		moved, err := s.expire(ctx, is.Labels, stale, now)
		if err != nil {
			errs = append(errs, err)
		}
		if !moved {
			continue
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
	return id
}
