package github

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/claims"
)

// claimedByHumanLabel is the label the hive itself writes for a person's (or
// contributor's) ledger claim (claims.ClaimedByLabel). A bot applying it is
// the ledger speaking; a person applying it by hand is a claim.
const claimedByHumanLabel = "hive/claimed-by-human"

// humanClaimCacheTTL bounds how long one issue's human-claim verdict is
// reused. The contributor claim's renewal and the release tick both ask, so
// the cache keeps a live lease from costing a timeline read per progress
// report.
const humanClaimCacheTTL = time.Minute

// maintainerPermissionTTL bounds how long a login's repository permission
// is reused.
const maintainerPermissionTTL = 10 * time.Minute

// humanSelfAssignmentTTL bounds how long a login's SELF-assignment holds the
// issue against a relay working under that same login
// (hivecommons/hive#26367): the owner's sessions and the owner's relays share
// one login, so the login alone cannot tell the owner's claim from the
// relay's work. A self-assignment is the person claiming, and it binds every
// other worker — but only for a bounded time, because an assignment is
// standing state the owner may never clear, unlike a ledger claim that lapses
// on its own. It matches the ledger's maximum (claims.DefaultMaxTTL): no
// claim holds an issue longer unrenewed.
const humanSelfAssignmentTTL = 24 * time.Hour

// Via phrases of claims.HumanClaimReason. An assignment renders through
// claims.HumanClaimAssignedReason so the reason names the assignee too.
const (
	humanClaimViaComment = "/claim comment"
	humanClaimViaLabel   = claimedByHumanLabel + " label"
	humanClaimViaLedger  = "claimed in the ledger"
)

var (
	// humanClaimCommentRe is a person's claim comment: the `/claim` command,
	// or the plain "Claimed; fix in progress." an owner's dispatcher posts
	// beside `gh issue edit --add-assignee`.
	humanClaimCommentRe = regexp.MustCompile(`(?i)^\s*(?:/claim\b|claimed\b)`)
	// humanUnclaimCommentRe withdraws a person's earlier claim comment.
	humanUnclaimCommentRe = regexp.MustCompile(`(?i)^\s*/unclaim\b`)
)

type humanClaimCacheEntry struct {
	claim   HumanClaim
	expires time.Time
}

// HumanClaim is a claim a person holds on an issue as the claim gate reads
// it (IssueHumanClaim).
type HumanClaim struct {
	// Reason is the claims.HumanClaimReason the gate refuses with, or a
	// claims.ReasonHiveClaim reason for one of the hive's own agents; ""
	// when nobody holds the issue. claims.ParseHumanClaimReason returns
	// the person holding it: the assignee, the commenter, the labeler.
	Reason string
	// At is when the person made the claim on the forge: the assignment,
	// the label, or the first standing `/claim` comment. Zero for a claim
	// read from the ledger, or when the forge did not date the event.
	At time.Time
	// Forge reports that the claim was read from a forge signal (an
	// assignment, a `/claim` comment, a hand-applied label) rather than from
	// a ledger entry: the one the claim gate records in the ledger.
	Forge bool
	// Label reports that the forge signal is `hive/claimed-by-human` applied
	// by hand: the explicit marker that holds every agent lane, the labeler's
	// own sessions included, for one human claim TTL from At
	// (hivecommons/hive#25982).
	Label bool
}

type maintainerCacheEntry struct {
	ok      bool
	expires time.Time
}

// humanClaimState holds the client's human-claim caches.
type humanClaimState struct {
	mu         sync.Mutex
	verdicts   map[string]humanClaimCacheEntry
	maintainer map[string]maintainerCacheEntry
	// ownerUnclaims caches IssueOwnerUnclaimedSince per issue and claim
	// start, so a contributor's renewals and the release tick do not each
	// read the issue's comments.
	ownerUnclaims map[string]ownerUnclaimCacheEntry
	// withdrawn is SetHumanClaimWithdrawn's hook: a forge signal the hive
	// already released.
	withdrawn func(repo string, number int, login string, at time.Time) bool
}

// SetHumanClaimWithdrawn installs the claim ledger's memory of the person's
// claims the hive ended: by hand from the dashboard, or by the no-evidence
// rule (governor.claims.no_evidence_release_s). withdrawn reports whether
// login's claim on repo#number was ended after the forge signal made at at.
// Such a signal is no claim any more for any reader of IssueHumanClaim,
// exactly as the person's own `/unclaim` withdraws their `/claim`: the
// comment, the assignment or the label is usually still on the issue, and
// reading it again would claim the issue back on the next pass. A newer
// signal (another `/claim`, a new assignment, the label applied again) is a
// new claim. nil removes the hook.
func (c *Client) SetHumanClaimWithdrawn(withdrawn func(repo string, number int, login string, at time.Time) bool) {
	if c == nil {
		return
	}
	c.humanClaims.mu.Lock()
	c.humanClaims.withdrawn = withdrawn
	c.humanClaims.mu.Unlock()
}

// humanClaimWithdrawn is the installed hook for one issue; it never returns
// nil.
func (c *Client) humanClaimWithdrawn(repo string, number int) func(login string, at time.Time) bool {
	c.humanClaims.mu.Lock()
	withdrawn := c.humanClaims.withdrawn
	c.humanClaims.mu.Unlock()
	if withdrawn == nil {
		return func(string, time.Time) bool { return false }
	}
	return func(login string, at time.Time) bool { return withdrawn(repo, number, strings.TrimSpace(login), at) }
}

// ForgetHumanClaim drops the issue's cached human-claim verdicts, under every
// spelling of the repository, so a claim the hive just ended is not answered
// from the cache for another humanClaimCacheTTL.
func (c *Client) ForgetHumanClaim(repo string, number int) {
	if c == nil {
		return
	}
	owner, name := c.splitRepo(repo)
	suffix := "#" + fmt.Sprint(number) + "|"
	prefixes := []string{strings.ToLower(repo) + suffix, strings.ToLower(owner+"/"+name) + suffix, strings.ToLower(name) + suffix}
	c.humanClaims.mu.Lock()
	defer c.humanClaims.mu.Unlock()
	for key := range c.humanClaims.verdicts {
		for _, prefix := range prefixes {
			if strings.HasPrefix(key, prefix) {
				delete(c.humanClaims.verdicts, key)
				break
			}
		}
	}
}

type ownerUnclaimCacheEntry struct {
	login   string
	expires time.Time
}

// IssueHumanClaimReason reports a claim an owner or maintainer holds on the
// issue OUTSIDE the ledger, as a claims.HumanClaimReason, or "" when there is
// none (hivecommons/hive#18899). The ledger already ranks a person over a
// contributor, but a claim that never went through it (the operator's
// dispatcher runs `gh issue edit --add-assignee` plus a plain "Claimed; fix in
// progress." comment) never displaced a live contributor lease: #18866's
// contributor opened #18870 eleven minutes after the owner claimed it.
//
// Three signals count, each only from a person with write access to the
// repository, never from a bot or the hive's own App:
//   - an assignee the person assigned (the assigner is a maintainer; an
//     assignee who is the contributor holder is the maintainer handing the
//     issue to that contributor, not a claim against them — unless the
//     assignee assigned themself, which is that person claiming: the owner's
//     sessions and the owner's relays share one login, so a self-assignment
//     binds a relay under that login too, for humanSelfAssignmentTTL
//     (hivecommons/hive#26367). An author assigning themself while filing
//     the issue is not a claim at all);
//   - a `/claim` (or plain "Claimed...") comment from an OWNER, MEMBER or
//     COLLABORATOR, not later withdrawn by `/unclaim`;
//   - `hive/claimed-by-human` applied by hand rather than by the hive.
//
// holder is the contributor login whose claim is being checked ("" for a
// fresh claim by anyone): that login's own assignment or comment never
// counts against it, except the self-assignment above. An open issue only;
// a closed issue holds nothing. A lookup error is returned so the caller
// keeps the claim it has.
func (c *Client) IssueHumanClaimReason(ctx context.Context, repo string, number int, holder string) (string, error) {
	hc, err := c.IssueHumanClaim(ctx, repo, number, holder)
	return hc.Reason, err
}

// IssueHumanClaim is IssueHumanClaimReason that also says whether the claim
// came from a forge signal and when the person made it, so the claim gate
// can register it in the ledger under the person's login, dated by the
// signal (hivecommons/hive#22182, hivecommons/hive#22377).
func (c *Client) IssueHumanClaim(ctx context.Context, repo string, number int, holder string) (HumanClaim, error) {
	return c.issueHumanClaim(ctx, repo, number, holder, false)
}

// humanClaimSessionKeySuffix keeps an agent session's verdict apart from the
// person's own in the verdict cache: the two differ for the same login.
const humanClaimSessionKeySuffix = "|session"

// IssueAgentSessionHumanClaim is IssueHumanClaim for a claim an AGENT SESSION
// makes under the login holder: a relay or farm worker
// (hivecommons/hive#25982). On a hive whose Clanker agents run under the
// owner's own login, "that login's own signal never counts against it" let a
// scanner take the issue the owner had just claimed by hand: the owner and the
// session are one login, so every signal the owner made was read as the
// session's own. A self-assignment holds the session for a bounded time
// (humanSelfAssignmentTTL, hivecommons/hive#26367) and a comment, which the
// forge cannot tell from the session's, does not. Two signals are explicit and
// are never the session's own, whoever's login it runs under:
//   - `hive/claimed-by-human` applied by hand by a person with write access
//     (a session's claim is labelled by the hive's App, never by hand);
//   - a person's claim in the ledger (the dashboard, `hivectl claim`, or a
//     forge signal the gate recorded): a session's own ledger claim is a
//     contributor or agent claim, never a human one.
func (c *Client) IssueAgentSessionHumanClaim(ctx context.Context, repo string, number int, holder string) (HumanClaim, error) {
	return c.issueHumanClaim(ctx, repo, number, holder, true)
}

func (c *Client) issueHumanClaim(ctx context.Context, repo string, number int, holder string, session bool) (HumanClaim, error) {
	if c == nil || c.client == nil {
		return HumanClaim{}, ErrNoGitHubClient
	}
	// Without an App identity the hive's own label write carries a person's
	// login, so the label cannot be told from the session's own.
	session = session && c.labelsAsApp()
	key := strings.ToLower(repo) + "#" + fmt.Sprint(number) + "|" + strings.ToLower(strings.TrimSpace(holder))
	if session {
		key += humanClaimSessionKeySuffix
	}
	now := time.Now()
	c.humanClaims.mu.Lock()
	if e, ok := c.humanClaims.verdicts[key]; ok && now.Before(e.expires) {
		c.humanClaims.mu.Unlock()
		return e.claim, nil
	}
	c.humanClaims.mu.Unlock()

	hc, err := c.readHumanClaim(ctx, repo, number, holder, session)
	if err != nil {
		return HumanClaim{}, err
	}
	c.humanClaims.mu.Lock()
	if c.humanClaims.verdicts == nil {
		c.humanClaims.verdicts = map[string]humanClaimCacheEntry{}
	}
	if len(c.humanClaims.verdicts) > humanClaimCacheMax {
		c.humanClaims.verdicts = map[string]humanClaimCacheEntry{}
	}
	c.humanClaims.verdicts[key] = humanClaimCacheEntry{claim: hc, expires: now.Add(humanClaimCacheTTL)}
	c.humanClaims.mu.Unlock()
	return hc, nil
}

// IssueHumanUnclaimedSince reports whether login withdrew their claim with a
// `/unclaim` comment posted after since and not followed by a newer claim
// comment of their own. A person's claim the ledger holds (recorded from a
// `/claim` comment, the dashboard or hivectl) refuses every agent claim
// without reading the issue, so without this an owner's `/unclaim` would
// leave agents refused until the ledger entry's TTL ran out
// (hivecommons/hive#22182). The comments are read fresh, never from the
// verdict cache; on true the issue's cached verdicts are dropped so the
// withdrawn `/claim` is not recorded again from a stale verdict. A lookup
// error is returned so the caller keeps the person's claim.
func (c *Client) IssueHumanUnclaimedSince(ctx context.Context, repo string, number int, login string, since time.Time) (bool, error) {
	if c == nil || c.client == nil {
		return false, ErrNoGitHubClient
	}
	login = strings.TrimSpace(login)
	if login == "" {
		return false, nil
	}
	owner, name := c.splitRepo(repo)
	comments, err := c.listIssueCommentsSince(ctx, owner, name, number, since)
	if err != nil {
		return false, err
	}
	unclaimed := false
	for _, cm := range comments {
		if cm == nil || !strings.EqualFold(strings.TrimSpace(cm.GetUser().GetLogin()), login) || !cm.GetCreatedAt().Time.After(since) {
			continue
		}
		switch {
		case humanUnclaimCommentRe.MatchString(cm.GetBody()):
			unclaimed = true
		case humanClaimCommentRe.MatchString(cm.GetBody()):
			unclaimed = false
		}
	}
	if unclaimed {
		prefix := strings.ToLower(repo) + "#" + fmt.Sprint(number) + "|"
		c.humanClaims.mu.Lock()
		for key := range c.humanClaims.verdicts {
			if strings.HasPrefix(key, prefix) {
				delete(c.humanClaims.verdicts, key)
			}
		}
		c.humanClaims.mu.Unlock()
	}
	return unclaimed, nil
}

// IssueOwnerUnclaimedSince returns the login of a hive owner whose `/unclaim`
// comment, posted after since and not followed by a claim comment of their
// own, releases whoever holds the issue's claim (hivecommons/hive#24823).
// isOwner decides who is a hive owner; a bot or the hive's own App never is.
// A `/unclaim` from anyone else is ignored here: only the holder's own counts
// for their claim (IssueHumanUnclaimedSince). "" when no owner unclaimed it.
// Answers are cached for humanClaimCacheTTL per issue and since; a lookup
// error is returned so the caller keeps the claim.
func (c *Client) IssueOwnerUnclaimedSince(ctx context.Context, repo string, number int, since time.Time, isOwner func(login string) bool) (string, error) {
	if c == nil || c.client == nil {
		return "", ErrNoGitHubClient
	}
	if isOwner == nil {
		return "", nil
	}
	key := strings.ToLower(repo) + "#" + fmt.Sprint(number) + "|" + since.UTC().Format(time.RFC3339Nano)
	now := time.Now()
	c.humanClaims.mu.Lock()
	if e, ok := c.humanClaims.ownerUnclaims[key]; ok && now.Before(e.expires) {
		c.humanClaims.mu.Unlock()
		return e.login, nil
	}
	c.humanClaims.mu.Unlock()

	owner, name := c.splitRepo(repo)
	comments, err := c.listIssueCommentsSince(ctx, owner, name, number, since)
	if err != nil {
		return "", err
	}
	login := c.ownerUnclaimCommenter(comments, since, isOwner)

	c.humanClaims.mu.Lock()
	if c.humanClaims.ownerUnclaims == nil || len(c.humanClaims.ownerUnclaims) > humanClaimCacheMax {
		c.humanClaims.ownerUnclaims = map[string]ownerUnclaimCacheEntry{}
	}
	c.humanClaims.ownerUnclaims[key] = ownerUnclaimCacheEntry{login: login, expires: now.Add(humanClaimCacheTTL)}
	if login != "" {
		// The owner's /unclaim also withdraws a /claim verdict cached
		// for the issue, as the holder's own does.
		prefix := strings.ToLower(repo) + "#" + fmt.Sprint(number) + "|"
		for k := range c.humanClaims.verdicts {
			if strings.HasPrefix(k, prefix) {
				delete(c.humanClaims.verdicts, k)
			}
		}
	}
	c.humanClaims.mu.Unlock()
	return login, nil
}

// ownerUnclaimCommenter is the pure half of IssueOwnerUnclaimedSince: the
// first owner (in comment order) whose last claim command after since is
// `/unclaim`.
func (c *Client) ownerUnclaimCommenter(comments []*gh.IssueComment, since time.Time, isOwner func(string) bool) string {
	standing := map[string]bool{}
	var order []string
	for _, cm := range comments {
		if cm == nil || !cm.GetCreatedAt().Time.After(since) {
			continue
		}
		login := strings.TrimSpace(cm.GetUser().GetLogin())
		if login == "" || c.isBotLogin(login) || !isOwner(login) {
			continue
		}
		key := strings.ToLower(login)
		switch {
		case humanUnclaimCommentRe.MatchString(cm.GetBody()):
			if _, seen := standing[key]; !seen {
				order = append(order, login)
			}
			standing[key] = true
		case humanClaimCommentRe.MatchString(cm.GetBody()):
			if _, seen := standing[key]; !seen {
				order = append(order, login)
			}
			standing[key] = false
		}
	}
	for _, login := range order {
		if standing[strings.ToLower(login)] {
			return login
		}
	}
	return ""
}

// humanClaimCacheMax bounds the verdict cache.
const humanClaimCacheMax = 512

// readHumanClaim reads the claim for holder. session marks holder as an agent
// session's login (IssueAgentSessionHumanClaim): a person's ledger claim and a
// hand-applied `hive/claimed-by-human` then count even when the person is
// that same login.
func (c *Client) readHumanClaim(ctx context.Context, repo string, number int, holder string, session bool) (HumanClaim, error) {
	owner, name := c.splitRepo(repo)
	// A claim the ledger already holds by a person (dashboard, hivectl) or by
	// one of the hive's own agents counts for the readers that do not consult
	// the ledger themselves (adoption).
	if claim, ok := c.ledgerClaimFor(owner, name, number, time.Now()); ok {
		own := strings.EqualFold(claim.Identity, strings.TrimSpace(holder))
		switch strings.ToLower(claim.Kind) {
		case string(claims.KindHuman):
			if !own || session {
				return HumanClaim{Reason: claims.HumanClaimReason(humanClaimViaLedger, claim.Identity)}, nil
			}
		case string(claims.KindAgent):
			if !own {
				return HumanClaim{Reason: claims.ReasonHiveClaim + ": " + claim.Identity}, nil
			}
		}
	}
	issue, _, err := c.client.Issues.Get(ctx, owner, name, number)
	if err != nil {
		return HumanClaim{}, fmt.Errorf("checking issue for a human claim: %w", err)
	}
	if issue.IsPullRequest() || strings.EqualFold(issue.GetState(), "closed") {
		return HumanClaim{}, nil
	}
	holder = strings.TrimSpace(holder)
	// Issue order, so the same issue always names the same assignee. The
	// holder's own login stays in the list: a self-assignment by that login
	// is the person claiming, and it binds a relay working under the same
	// login (hivecommons/hive#26367) — the loop below decides which
	// assignments of it count.
	var assignees []string
	wanted := map[string]bool{}
	for _, login := range extractAssignees(issue.Assignees) {
		if login = strings.TrimSpace(login); login != "" && !c.isBotLogin(login) && !wanted[strings.ToLower(login)] {
			assignees = append(assignees, login)
			wanted[strings.ToLower(login)] = true
		}
	}
	hasLabel := graceHasLabel(extractLabels(issue.Labels), claimedByHumanLabel)

	actors, err := c.timelineClaimActors(ctx, owner, name, number, wanted, hasLabel)
	if err != nil {
		return HumanClaim{}, err
	}
	// A signal the hive already released is no claim (SetHumanClaimWithdrawn).
	withdrawn := c.humanClaimWithdrawn(owner+"/"+name, number)
	now := time.Now()
	for _, login := range assignees {
		ev := actors.assigned[strings.ToLower(login)]
		if ev.actor == "" || c.isBotLogin(ev.actor) || withdrawn(login, ev.at) {
			continue
		}
		if strings.EqualFold(login, holder) {
			// The holder's own login is the assignee. Assigned by someone
			// else, it is a maintainer handing the issue to this holder, not
			// a claim against them. Self-assigned, it is that person
			// claiming — and a relay under the same login is another worker,
			// so it holds (hivecommons/hive#26367), but only for a bounded
			// time: an assignment is standing state the owner may never
			// clear, unlike a ledger claim that lapses. An undated event
			// (an abbreviated timeline) counts, as undated assignments
			// always have.
			if !strings.EqualFold(ev.actor, login) {
				continue
			}
			if !ev.at.IsZero() && now.Sub(ev.at) > humanSelfAssignmentTTL {
				continue
			}
		} else if strings.EqualFold(ev.actor, holder) {
			continue
		}
		if assignedWhileFiling(issue, login, ev) {
			continue
		}
		ok, err := c.isMaintainerLogin(ctx, owner, name, ev.actor)
		if err != nil {
			return HumanClaim{}, err
		}
		if ok {
			return HumanClaim{Reason: claims.HumanClaimAssignedReason(login, ev.actor), At: ev.at, Forge: true}, nil
		}
	}
	// The hand-applied label is the explicit marker: for an agent session it
	// counts even when the labeler is the session's own login.
	if by := actors.labeled.actor; by != "" && (session || !strings.EqualFold(by, holder)) {
		hc, ok, err := c.handLabelClaim(ctx, owner, name, actors.labeled)
		if err != nil {
			return HumanClaim{}, err
		}
		if ok && !withdrawn(by, hc.At) {
			return hc, nil
		}
	}
	comments, err := c.listIssueComments(ctx, owner, name, number)
	if err != nil {
		return HumanClaim{}, err
	}
	if who, at := c.standingClaimCommenter(comments, holder, withdrawn); who != "" {
		return HumanClaim{Reason: claims.HumanClaimReason(humanClaimViaComment, who), At: at, Forge: true}, nil
	}
	return HumanClaim{}, nil
}

// filingAssignWindow is how soon after an issue is filed its author's
// self-assignment still counts as part of filing it.
const filingAssignWindow = time.Minute

// assignedWhileFiling reports whether the author assigned the issue to
// themself while filing it. Filing is not claiming (hivecommons/hive#26654),
// and the assignment stays on the issue, so it never counts later either.
func assignedWhileFiling(issue *gh.Issue, assignee string, ev claimEvent) bool {
	author := strings.TrimSpace(issue.GetUser().GetLogin())
	filed := issue.GetCreatedAt().Time
	return author != "" && !filed.IsZero() && !ev.at.IsZero() &&
		strings.EqualFold(assignee, author) && strings.EqualFold(ev.actor, author) &&
		ev.at.Sub(filed) <= filingAssignWindow
}

// labelsAsApp reports whether the hive writes its labels under an App
// identity of its own. Only then does a `hive/claimed-by-human` event by a
// person's login prove a person applied or removed it by hand: a hive that
// authenticates with a personal token labels its claims as that person.
func (c *Client) labelsAsApp() bool {
	return c != nil && strings.TrimSpace(c.appBotLogin) != ""
}

// handLabelClaim turns the event that last applied `hive/claimed-by-human`
// into a person's claim: only a person with write access counts, never a bot
// or the hive's own App (whose label is the ledger speaking, not a claim).
func (c *Client) handLabelClaim(ctx context.Context, owner, repo string, labeled claimEvent) (HumanClaim, bool, error) {
	by := labeled.actor
	if by == "" || c.isBotLogin(by) {
		return HumanClaim{}, false, nil
	}
	ok, err := c.isMaintainerLogin(ctx, owner, repo, by)
	if err != nil || !ok {
		return HumanClaim{}, false, err
	}
	return HumanClaim{Reason: claims.HumanClaimReason(humanClaimViaLabel, by), At: labeled.at, Forge: true, Label: true}, true, nil
}

// HandAppliedHumanClaimLabel reports the person's claim behind a
// `hive/claimed-by-human` the issue wears, when a person with write access
// applied it by hand. ok is false when the hive's App (or another bot)
// applied it last, and on a hive with no App identity (labelsAsApp), where
// the hive's own label cannot be told from a person's. The timeline is read
// fresh. A lookup error is returned so
// the caller keeps the label.
func (c *Client) HandAppliedHumanClaimLabel(ctx context.Context, repo string, number int) (HumanClaim, bool, error) {
	if c == nil || c.client == nil {
		return HumanClaim{}, false, ErrNoGitHubClient
	}
	if !c.labelsAsApp() {
		return HumanClaim{}, false, nil
	}
	owner, name := c.splitRepo(repo)
	actors, err := c.timelineClaimActors(ctx, owner, name, number, nil, true)
	if err != nil {
		return HumanClaim{}, false, err
	}
	return c.handLabelClaim(ctx, owner, name, actors.labeled)
}

// HumanClaimLabelRemovedBy reports the person who took `hive/claimed-by-human`
// off the issue by hand after since, and when: the label's last timeline
// event is an `unlabeled` by someone who is not a bot or the hive's App. ""
// when the label is on, was never applied, or the hive removed it (always ""
// on a hive with no App identity, labelsAsApp). A lookup
// error is returned so the caller keeps the claim.
func (c *Client) HumanClaimLabelRemovedBy(ctx context.Context, repo string, number int, since time.Time) (string, time.Time, error) {
	if c == nil || c.client == nil {
		return "", time.Time{}, ErrNoGitHubClient
	}
	if !c.labelsAsApp() {
		return "", time.Time{}, nil
	}
	owner, name := c.splitRepo(repo)
	actors, err := c.timelineClaimActors(ctx, owner, name, number, nil, true)
	if err != nil {
		return "", time.Time{}, err
	}
	by := actors.unlabeled
	if by.actor == "" || c.isBotLogin(by.actor) || !by.at.After(since) {
		return "", time.Time{}, nil
	}
	return by.actor, by.at, nil
}

// claimEvent is who made a timeline claim event and when.
type claimEvent struct {
	actor string
	at    time.Time
}

// claimActors is what timelineClaimActors read: per current assignee
// (lower-cased login) the event that last assigned them, and the event that
// last applied `hive/claimed-by-human` while that label is still on, or the
// event that last removed it while it is off.
type claimActors struct {
	assigned  map[string]claimEvent
	labeled   claimEvent
	unlabeled claimEvent
}

// timelineClaimActors reads the issue timeline once and returns, per current
// assignee (lower-cased login), who last assigned them and when, and who last
// applied `hive/claimed-by-human` and when, if that label is still on the
// issue. It reads nothing when there is no assignee and no such label.
func (c *Client) timelineClaimActors(ctx context.Context, owner, repo string, number int, assignees map[string]bool, hasLabel bool) (claimActors, error) {
	out := claimActors{assigned: map[string]claimEvent{}}
	if len(assignees) == 0 && !hasLabel {
		return out, nil
	}
	opts := &gh.ListOptions{PerPage: 100}
	for {
		events, resp, lerr := c.client.Issues.ListIssueTimeline(ctx, owner, repo, number, opts)
		if lerr != nil {
			return claimActors{}, fmt.Errorf("listing timeline for %s/%s#%d: %w", owner, repo, number, lerr)
		}
		for _, ev := range events {
			if ev == nil {
				continue
			}
			made := claimEvent{actor: strings.TrimSpace(ev.GetActor().GetLogin()), at: ev.GetCreatedAt().Time}
			switch strings.ToLower(ev.GetEvent()) {
			case "assigned":
				if login := strings.ToLower(strings.TrimSpace(ev.GetAssignee().GetLogin())); assignees[login] {
					out.assigned[login] = made
				}
			case "unassigned":
				delete(out.assigned, strings.ToLower(strings.TrimSpace(ev.GetAssignee().GetLogin())))
			case "labeled":
				if strings.EqualFold(ev.GetLabel().GetName(), claimedByHumanLabel) {
					out.labeled, out.unlabeled = made, claimEvent{}
				}
			case "unlabeled":
				if strings.EqualFold(ev.GetLabel().GetName(), claimedByHumanLabel) {
					out.labeled, out.unlabeled = claimEvent{}, made
				}
			}
		}
		if resp == nil || resp.NextPage == 0 {
			if !hasLabel {
				out.labeled = claimEvent{}
			}
			return out, nil
		}
		opts.Page = resp.NextPage
	}
}

// humanClaimCommenter returns the login of an OWNER/MEMBER/COLLABORATOR whose
// latest claim comment is standing (not followed by their own `/unclaim`),
// skipping bots and the contributor holder, and when that claim was made:
// the first claim comment since the person's last `/unclaim`. "" when there
// is none.
func (c *Client) humanClaimCommenter(comments []*gh.IssueComment, holder string) (string, time.Time) {
	return c.standingClaimCommenter(comments, holder, nil)
}

// standingClaimCommenter is humanClaimCommenter that also skips a claim
// comment the hive already released (withdrawn, SetHumanClaimWithdrawn; nil
// for none): the release withdraws every claim comment the person made before
// it, as their own `/unclaim` would, and a claim comment made after it claims
// again, dated by that comment.
func (c *Client) standingClaimCommenter(comments []*gh.IssueComment, holder string, withdrawn func(login string, at time.Time) bool) (string, time.Time) {
	standing := map[string]bool{}
	since := map[string]time.Time{}
	var order []string
	for _, cm := range comments {
		if cm == nil || !ownerGraceAssociations[strings.ToUpper(cm.GetAuthorAssociation())] {
			continue
		}
		login := strings.TrimSpace(cm.GetUser().GetLogin())
		if login == "" || strings.EqualFold(login, holder) || c.isBotLogin(login) {
			continue
		}
		key := strings.ToLower(login)
		switch {
		case humanUnclaimCommentRe.MatchString(cm.GetBody()):
			standing[key] = false
		case humanClaimCommentRe.MatchString(cm.GetBody()):
			if withdrawn != nil && withdrawn(login, cm.GetCreatedAt().Time) {
				continue
			}
			was, seen := standing[key]
			if !seen {
				order = append(order, login)
			}
			if !was {
				since[key] = cm.GetCreatedAt().Time
			}
			standing[key] = true
		}
	}
	for _, login := range order {
		if key := strings.ToLower(login); standing[key] {
			return login, since[key]
		}
	}
	return "", time.Time{}
}

// isBotLogin reports whether login is an App/bot account: the "[bot]" suffix
// GitHub puts on every App, or one of this hive's own configured logins.
func (c *Client) isBotLogin(login string) bool {
	login = strings.TrimSpace(login)
	return strings.HasSuffix(login, botLoginSuffix) || c.isHiveBotAccount(login)
}

// isMaintainerLogin reports whether login has write access (write, maintain
// or admin) to the repository. A lookup error is returned, never read as
// "not a maintainer": the caller keeps the claim it holds.
func (c *Client) isMaintainerLogin(ctx context.Context, owner, repo, login string) (bool, error) {
	key := strings.ToLower(owner + "/" + repo + "|" + login)
	now := time.Now()
	c.humanClaims.mu.Lock()
	if e, ok := c.humanClaims.maintainer[key]; ok && now.Before(e.expires) {
		c.humanClaims.mu.Unlock()
		return e.ok, nil
	}
	c.humanClaims.mu.Unlock()
	level, _, err := c.client.Repositories.GetPermissionLevel(ctx, owner, repo, login)
	if err != nil {
		return false, fmt.Errorf("permission lookup for %s on %s/%s: %w", login, owner, repo, err)
	}
	role := strings.ToLower(strings.TrimSpace(level.GetRoleName()))
	perm := strings.ToLower(strings.TrimSpace(level.GetPermission()))
	ok := unparkPermissionLevels[perm] || unparkPermissionLevels[role]
	c.humanClaims.mu.Lock()
	if c.humanClaims.maintainer == nil {
		c.humanClaims.maintainer = map[string]maintainerCacheEntry{}
	}
	c.humanClaims.maintainer[key] = maintainerCacheEntry{ok: ok, expires: now.Add(maintainerPermissionTTL)}
	c.humanClaims.mu.Unlock()
	return ok, nil
}
