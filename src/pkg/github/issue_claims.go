package github

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux/agentmode"
	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/issueclaim"
)

// Issue claims at enumeration time (hivecommons/hive#8380).
//
// The claim's source of truth is the issue on GitHub — a `hive:claim` marker
// comment, or an assignee — so this is where the hive reads it: once per
// enumeration, for the actionable issues only, decorating each Issue with the
// live claim (if any). Every downstream listing (contribute queue, kick
// prompts, runs API) then reads the SAME fields rather than each fetching
// comments on its own.
//
// Cost: one ListComments call per actionable issue on first sight, then none
// until the issue's updated_at moves — a new comment, assignee change or any
// other activity bumps that timestamp, so a cache keyed on it is exact. With
// claims off (the default) nothing here runs.

// issueClaimCacheMax bounds the updated_at-keyed cache. Past it the cache is
// dropped wholesale rather than evicted piecemeal: the next enumeration
// refills it for the live actionable set, which is the only set it serves.
const issueClaimCacheMax = 4096

type issueClaimCacheEntry struct {
	updatedAt time.Time
	claim     issueclaim.Claim
	found     bool
}

// SetIssueClaims installs the live claims setting: whether claims are
// recognised and the TTL an assignee-inferred claim runs for. Nil disables.
func (c *Client) SetIssueClaims(fn func() (enabled bool, ttl time.Duration)) {
	if c == nil {
		return
	}
	c.issueClaims = fn
}

func (c *Client) issueClaimsSetting() (bool, time.Duration) {
	if c == nil || c.issueClaims == nil {
		return false, 0
	}
	enabled, ttl := c.issueClaims()
	if ttl <= 0 {
		ttl = issueclaim.DefaultTTL
	}
	return enabled, ttl
}

// SetIssueClaimLedger installs the hub's own claim ledger as the fallback
// claim source. The ledger is authoritative for the hub's decisions (the
// scheduler already withholds a ledger-claimed issue from kicks); the forge
// marker it mirrors is a budgeted comment that can be suppressed, so without
// this fallback the in-progress sweep and the stage engine read "no claim",
// strip stage/020-claimed and flip the issue back to 010-actionable while
// the ledger still holds it. fn returns the live claim only. Nil disables.
func (c *Client) SetIssueClaimLedger(fn func(repo string, number int) (issueclaim.Claim, bool)) {
	if c == nil {
		return
	}
	c.issueClaimLedger = fn
}

// SetIssueClaimLedgerReady installs the probe that says whether the hub's
// ledger actually exists behind the SetIssueClaimLedger lookup. The lookup is
// wired for every client and returns "no claim" while the ledger is absent
// (governor.claims off, or not built yet at boot), which is indistinguishable
// from a ledger that holds nothing. HasLiveIssueClaim reports installed=false
// until the probe says true, so a hive that cannot tell never reads silence as
// "no claim". Nil means the lookup is always backed.
func (c *Client) SetIssueClaimLedgerReady(fn func() bool) {
	if c == nil {
		return
	}
	c.issueClaimLedgerReady = fn
}

// IssueClaimCommit is the atomic guard a `claim` request runs before it writes
// anything to the forge. The hub installs one backed by its issue-claim
// ledger (claims.Ledger.ClaimOnStart). It returns won=false with the current
// holder when another worker — typically a sibling replica of the same
// autoscaling lane — already holds the issue; the request must then back off
// without writing a label, a stage, or a start marker. An admission refusal
// without a holder is returned as an IssueClaimRefusalError with its Reason.
// A guard that admits the claim without recording it anywhere (the claims
// ledger is disabled)
// returns won=true with holder IssueClaimUnrecorded, so the relay knows no
// ledger hook will finish the claim and does that itself.
type IssueClaimCommit func(ctx context.Context, repo string, number int, agent string) (won bool, holder string, err error)

// IssueClaimRefusalError is a terminal refusal from the atomic claim gate.
// Holder names a competing claimant, while Reason explains an admission
// refusal. Neither is set when the gate could not establish a claim or name
// a holder.
type IssueClaimRefusalError struct {
	Holder string
	Reason string
}

func (e *IssueClaimRefusalError) Error() string {
	if e.Reason != "" {
		return e.Reason
	}
	if e.Holder == "" {
		return "issue claim could not be recorded"
	}
	return "issue is already claimed by " + e.Holder
}

// IssueClaimUnrecorded is the holder an IssueClaimCommit returns with
// won=true when no ledger recorded the claim (hivecommons/hive#23286).
const IssueClaimUnrecorded = "\x00unrecorded"

// SetIssueClaimCommit installs the ledger-backed atomic guard for `claim`
// requests. nil restores the legacy label-first behaviour.
func (c *Client) SetIssueClaimCommit(fn IssueClaimCommit) {
	if c == nil {
		return
	}
	c.issueClaimCommit = fn
}

// SetIssueClaimLane installs the lane resolver used to derive the
// `hive/claimed-by-<lane>` label and to recognise a sibling replica's label.
// The hub maps a materialized replica to its base agent (cfg.BaseAgentName),
// so scanner, scanner-2, scanner-3 … all share ONE claim label and a replica
// can see that its sibling already holds the issue. nil means identity.
func (c *Client) SetIssueClaimLane(fn func(agent string) string) {
	if c == nil {
		return
	}
	c.issueClaimLane = fn
}

// claimLabelHolder is the identity the claimed-by label names: the agent
// itself, or its lane base for a materialized replica.
func (c *Client) claimLabelHolder(holder string) string {
	if c == nil || c.issueClaimLane == nil {
		return holder
	}
	if lane := strings.TrimSpace(c.issueClaimLane(holder)); lane != "" {
		return lane
	}
	return holder
}

// claimLabel is claims.ClaimedByLabel with the lane rule applied to hive-agent
// claims: every replica of one lane writes and recognises the same label.
func (c *Client) claimLabel(holder string, kind claims.Kind) string {
	if kind == claims.KindAgent {
		holder = c.claimLabelHolder(holder)
	}
	return claims.ClaimedByLabel(claims.Claim{Holder: holder, Kind: kind})
}

// ClaimedByLabels lists the claimed-by labels a claim may be wearing, with a
// hive-agent replica normalised to its lane's shared label. Release paths use
// it so a replica's release removes the label the whole lane actually wears.
func (c *Client) ClaimedByLabels(claim claims.Claim) []string {
	return c.claimedByLabels(claim)
}

// claimedByLabels lists every label a claim may be wearing, lane-normalised.
func (c *Client) claimedByLabels(claim claims.Claim) []string {
	if claim.Kind != claims.KindAgent {
		return claims.ClaimedByLabels(claim)
	}
	if label := c.claimLabel(claim.Holder, claim.Kind); label != "" {
		return []string{label}
	}
	return nil
}

// isSameLaneAgentLabel reports whether label names a hive-agent claim in the
// same lane as holder (a sibling replica's label), so a fresh claim for holder
// can replace it. It never matches the human, backend or fallback labels.
func (c *Client) isSameLaneAgentLabel(label, holder string) bool {
	if !claims.IsClaimedByLabel(label) || claims.IsClaimedByHumanLabel(label) {
		return false
	}
	suffix := label[len(claims.ClaimedByPrefix):]
	if claims.IsBackendName(suffix) || strings.EqualFold(suffix, claims.ClaimedByFallback) {
		return false
	}
	return strings.EqualFold(c.claimLabel(suffix, claims.KindAgent), c.claimLabel(holder, claims.KindAgent))
}

// SetIssueClaimLedgerHive names the hive= this hub stamps on the markers it
// posts (claims.Ledger.SetHive). With it set, a forge marker that names THIS
// hive is believed only while the installed ledger still holds the claim:
// the ledger is authoritative for the hub's own claims, and its OnReleased
// hook posts the release marker — but that write is budgeted and can fail,
// and a disconnected relay's claim used to be released in the ledger and
// nowhere else, so the governor kept reading the 🔒 until= as live for the
// full lease while the hub's own ledger said the issue was free
// (hivecommons/hive#13579). Markers from other hives, humans, and legacy
// markers without hive= are untouched. fn is read per call and an empty
// result (nil fn, or no ledger yet) disables the guard.
func (c *Client) SetIssueClaimLedgerHive(fn func() string) {
	if c == nil {
		return
	}
	c.issueClaimLedgerHive = fn
}

// ownMarkerReleasedInLedger reports whether a live forge claim is one this
// hub's ledger wrote and has since released (SetIssueClaimLedgerHive).
func (c *Client) ownMarkerReleasedInLedger(claim issueclaim.Claim, owner, repo string, number int, now time.Time) bool {
	if c == nil || c.issueClaimLedger == nil || c.issueClaimLedgerHive == nil {
		return false
	}
	hive := c.issueClaimLedgerHive()
	if hive == "" || claim.Source != issueclaim.SourceMarker || claim.Hive != hive {
		return false
	}
	_, held := c.ledgerClaimFor(owner, repo, number, now)
	return !held
}

// ledgerClaimFor reads the ledger fallback for one issue; false when no
// ledger is installed or it holds no live claim at now.
func (c *Client) ledgerClaimFor(owner, repo string, number int, now time.Time) (issueclaim.Claim, bool) {
	if c == nil || c.issueClaimLedger == nil {
		return issueclaim.Claim{}, false
	}
	claim, ok := c.issueClaimLedger(owner+"/"+repo, number)
	if !ok || !claim.Live(now) {
		return issueclaim.Claim{}, false
	}
	if claim.Source == "" {
		claim.Source = issueclaim.SourceLease
	}
	return claim, true
}

// annotateIssueClaims sets ClaimedBy / ClaimExpiresAt / ClaimSource on every
// issue in the slice that carries a LIVE claim at now. A fetch failure for one
// issue leaves that issue unannotated (fail open: an unreadable claim must
// not withhold work) and is logged; the rest of the slice is still decorated.
func (c *Client) annotateIssueClaims(ctx context.Context, owner, repo string, issues []Issue, now time.Time) {
	enabled, ttl := c.issueClaimsSetting()
	if !enabled || len(issues) == 0 {
		return
	}
	for i := range issues {
		issue := &issues[i]
		claim, found, err := c.issueClaimFor(ctx, owner, repo, issue, ttl, now)
		if err != nil {
			if c.logger != nil {
				c.logger.Warn("issue claim: comment fetch failed; treating the issue as unclaimed",
					"repo", issue.Repo, "number", issue.Number, "error", err)
			}
			continue
		}
		if !found {
			continue
		}
		expires := claim.ExpiresAt
		issue.ClaimedBy = claim.Identity
		issue.ClaimExpiresAt = &expires
		if !claim.StartedAt.IsZero() {
			started := claim.StartedAt
			issue.ClaimStartedAt = &started
		}
		issue.ClaimSource = claim.Source
		issue.ClaimKind = claim.Kind
		issue.ClaimPRStarted = claim.PRStarted
		issue.ClaimHive = claim.Hive
	}
}

// issueClaimFor resolves the live claim for one issue, through the
// updated_at-keyed cache. The cache stores the claim as READ (found or not,
// regardless of liveness) and liveness is re-judged against now on every
// call, so an expiring claim releases the issue on the next enumeration
// without a fetch.
func (c *Client) issueClaimFor(ctx context.Context, owner, repo string, issue *Issue, ttl time.Duration, now time.Time) (issueclaim.Claim, bool, error) {
	claim, found, err := c.forgeClaimFor(ctx, owner, repo, issue, ttl, now)
	if err != nil {
		return claim, found, err
	}
	if found && c.orphanAssigneeClaim(owner+"/"+repo, issue.Number, claim, now) {
		found = false
	}
	if found && c.ownMarkerReleasedInLedger(claim, owner, repo, issue.Number, now) {
		if c.logger != nil {
			c.logger.Debug("issue claim: forge marker is this hive's and the ledger has released it; treating the issue as unclaimed",
				"repo", issue.Repo, "number", issue.Number, "claimed_by", claim.Identity, "until", claim.ExpiresAt)
		}
		found = false
	}
	if found {
		return claim, true, nil
	}
	// No live marker or assignee on the forge: the hub's ledger may still
	// hold the claim (its 🔒 comment is budgeted and can be suppressed).
	if claim, ok := c.ledgerClaimFor(owner, repo, issue.Number, now); ok {
		return claim, true, nil
	}
	return issueclaim.Claim{}, false, nil
}

// orphanAssigneeReportsMax bounds the once-per-issue report for
// reportOrphanAssignee. Past it the ledger is dropped wholesale, like the
// hive's other bounded caches: a re-report after the drop costs one log line.
const orphanAssigneeReportsMax = 4096

// orphanAssigneeReports is the once-per-issue report ledger for
// orphanAssigneeClaim, so an assignment with no ledger claim behind it logs
// once, not on every enumeration cycle.
var orphanAssigneeReports = struct {
	mu       sync.Mutex
	reported map[string]bool
}{}

// resetOrphanAssigneeReports clears the once-per-issue ledger; tests call it
// so each case starts from "never reported".
func resetOrphanAssigneeReports() {
	orphanAssigneeReports.mu.Lock()
	defer orphanAssigneeReports.mu.Unlock()
	orphanAssigneeReports.reported = nil
}

func reportOrphanAssignee(logger *slog.Logger, repo string, number int, assignee string) {
	key := strings.ToLower(strings.TrimSpace(repo)) + "#" + strconv.Itoa(number)
	orphanAssigneeReports.mu.Lock()
	if orphanAssigneeReports.reported == nil || len(orphanAssigneeReports.reported) >= orphanAssigneeReportsMax {
		orphanAssigneeReports.reported = map[string]bool{}
	}
	first := !orphanAssigneeReports.reported[key]
	orphanAssigneeReports.reported[key] = true
	orphanAssigneeReports.mu.Unlock()
	if !first || logger == nil {
		return
	}
	logger.Info("issue claim: assignee carries no live claim in the ledger; ignoring the assignment for selection",
		"repo", repo, "issue", number, "assignee", assignee)
}

// orphanAssigneeClaim reports whether claim is only an assignment the hub's
// live claim ledger does not back.
//
// The assignee inference (issueclaim.FromAssignees) reads a claim out of an
// issue's assignees for a TTL measured from updated_at — and updated_at moves
// whenever anyone, the hive included, touches the issue. So a hand assignment,
// or an assignment whose claim ended, reads as a LIVE claim for as long as the
// issue stays active, and every reader that trusts the forge withheld the item
// from the ready queue with no claim behind it (hivecommons/hive#24141,
// #24445, #25068).
//
// An assignment is a person's own workspace signal: the hive can neither renew
// nor end it, and clearing it would race the person who made it. So the
// orphan is IGNORED by selection rather than deleted, and the ledger — not the
// forge — decides whether the item is held. Without an installed ledger there
// is nothing to compare against, so the assignment still claims exactly as it
// did before. A marker claim is never orphaned this way: it is an explicit
// statement by a trusted writer.
func (c *Client) orphanAssigneeClaim(repo string, number int, claim issueclaim.Claim, now time.Time) bool {
	if c == nil || number <= 0 || claim.Source != issueclaim.SourceAssignee {
		return false
	}
	// Claims off at runtime: the ledger is frozen and an assignment is the only
	// claim signal, so it keeps claiming exactly as before.
	if enabled, _ := c.issueClaimsSetting(); !enabled {
		return false
	}
	live, installed := c.HasLiveIssueClaim(repo, number, now)
	if !installed || live {
		return false
	}
	reportOrphanAssignee(c.logger, repo, number, claim.Identity)
	return true
}

// forgeClaimFor is the forge half of issueClaimFor: the marker comment read
// through the updated_at-keyed cache, then the assignee inference.
func (c *Client) forgeClaimFor(ctx context.Context, owner, repo string, issue *Issue, ttl time.Duration, now time.Time) (issueclaim.Claim, bool, error) {
	key := issue.Repo + "#" + strconv.Itoa(issue.Number)

	c.issueClaimMu.Lock()
	entry, hit := c.issueClaimCache[key]
	c.issueClaimMu.Unlock()
	if hit && !issue.UpdatedAt.IsZero() && entry.updatedAt.Equal(issue.UpdatedAt) {
		return resolveCachedClaim(entry, issue, ttl, now)
	}

	comments, err := c.listIssueComments(ctx, owner, repo, issue.Number)
	if err != nil {
		return issueclaim.Claim{}, false, err
	}
	bodies := make([]string, 0, len(comments))
	for _, comment := range comments {
		if !c.isTrustedAppBotCommentAuthor(comment) {
			continue
		}
		bodies = append(bodies, comment.GetBody())
	}
	entry = issueClaimCacheEntry{updatedAt: issue.UpdatedAt}
	entry.claim, entry.found = issueclaim.Latest(bodies, ttl)

	c.issueClaimMu.Lock()
	if c.issueClaimCache == nil || len(c.issueClaimCache) >= issueClaimCacheMax {
		c.issueClaimCache = make(map[string]issueClaimCacheEntry)
	}
	c.issueClaimCache[key] = entry
	c.issueClaimMu.Unlock()

	return resolveCachedClaim(entry, issue, ttl, now)
}

// resolveCachedClaim applies issueclaim.Resolve's precedence to a cached
// marker read: a live marker claims; an expired marker releases; no marker
// falls back to the assignee inference.
func resolveCachedClaim(entry issueClaimCacheEntry, issue *Issue, ttl time.Duration, now time.Time) (issueclaim.Claim, bool, error) {
	if entry.found {
		entry.claim = issueclaim.ClampToTTL(entry.claim, ttl)
		if entry.claim.Live(now) {
			return entry.claim, true, nil
		}
		return issueclaim.Claim{}, false, nil
	}
	claim, ok := issueclaim.FromAssignees(issue.Assignees, issue.UpdatedAt, ttl)
	if ok && claim.Live(now) {
		return claim, true, nil
	}
	return issueclaim.Claim{}, false, nil
}

// HasLiveIssueClaim reports whether the hub's issue-claim ledger — the one
// GET /api/claims lists — holds a live claim on repo#number at now.
//
// installed is false when the client has no claim ledger, and the live result
// is then meaningless: a caller must not read it as "no claim" but as "this
// hive cannot tell". A hive with claims turned off runs exactly as it did
// before the ledger.
func (c *Client) HasLiveIssueClaim(repo string, number int, now time.Time) (live, installed bool) {
	if c == nil || c.issueClaimLedger == nil {
		return false, false
	}
	if c.issueClaimLedgerReady != nil && !c.issueClaimLedgerReady() {
		return false, false
	}
	if number <= 0 {
		return false, true
	}
	owner, name := c.splitRepo(repo)
	// The ledger is keyed by the spelling its writer used — the bare repo name
	// or the owner-qualified one — so try both, as ledgerClaim does.
	if _, held := c.ledgerClaimFor(owner, name, number, now); held {
		return true, true
	}
	if claim, ok := c.issueClaimLedger(name, number); ok && claim.Live(now) {
		return true, true
	}
	return false, true
}

// IssueClaimHeldForPR reports whether the only claim on repo#number is the one
// the hub keeps for pull request prRepo#prNumber itself: a relay finished the
// issue with that pull request, and its claim (with the hive/claimed-by-human
// label) stays until the pull request closes (claims.Ledger.HoldForPR).
//
// The merge gates use it to tell a pull request's own claim from someone
// else's, so every doubt is false: no ledger, claims off, no App identity, a
// claim that is not a relay's, one with no pull request or another one
// recorded, or a person's own claim on the issue (an assignment, a claim
// comment, a hand-applied label). The person's claim is read fresh, not from
// the verdict cache, and a failed read is returned as an error, on which the
// caller must not merge.
func (c *Client) IssueClaimHeldForPR(ctx context.Context, repo string, number int, prRepo string, prNumber int, now time.Time) (bool, error) {
	if c == nil || c.client == nil || c.issueClaimLedger == nil || number <= 0 || prNumber <= 0 || !c.labelsAsApp() {
		return false, nil
	}
	if c.issueClaimLedgerReady != nil && !c.issueClaimLedgerReady() {
		return false, nil
	}
	if enabled, _ := c.issueClaimsSetting(); !enabled {
		return false, nil
	}
	owner, name := c.splitRepo(repo)
	prOwner, prName := c.splitRepo(prRepo)
	holder := ""
	// Both ledger spellings, as in HasLiveIssueClaim: a second claim under
	// the other one is someone else's unless it names the same pull request.
	for _, key := range []string{owner + "/" + name, name} {
		claim, ok := c.issueClaimLedger(key, number)
		if !ok || !claim.Live(now) {
			continue
		}
		heldOwner, heldName := c.splitRepo(claim.PRRepo)
		if claim.Kind != string(claims.KindContributor) || claim.PRNumber != prNumber || heldName == "" ||
			!strings.EqualFold(heldOwner, prOwner) || !strings.EqualFold(heldName, prName) {
			return false, nil
		}
		holder = claim.Identity
	}
	if holder == "" {
		return false, nil
	}
	person, err := c.readHumanClaim(ctx, repo, number, holder, true)
	if err != nil {
		return false, err
	}
	return person.Reason == "", nil
}

// LiveClaim returns the claim carried on the issue if it is still live at
// now. It is the one reader every consumer of the ClaimedBy/ClaimExpiresAt
// pair should use, so "live" has a single definition.
func (i Issue) LiveClaim(now time.Time) (issueclaim.Claim, bool) {
	if i.ClaimedBy == "" || i.ClaimExpiresAt == nil {
		return issueclaim.Claim{}, false
	}
	claim := issueclaim.Claim{Identity: i.ClaimedBy, ExpiresAt: *i.ClaimExpiresAt, Source: i.ClaimSource}
	if !claim.Live(now) {
		return issueclaim.Claim{}, false
	}
	return claim, true
}

// FilterLiveIssueClaims removes from result every issue that carries a live
// issue claim at now, so the kick prompts (scanner included) treat a claimed
// issue as covered exactly as they treat one an open PR claims. It mutates
// result in place, mirroring FilterClaimedIssues, and returns the number of
// issues withheld. Issues carry claim fields only while claims are enabled,
// so with the feature off this is a pure no-op over an unchanged slice.
//
// This is the guard-less form: every live claim withholds. The governor
// uses ContributorClaimGuard.FilterLiveIssueClaims, which lets a flapping or
// starving contributor claim through (hivecommons/hive#13579).
func FilterLiveIssueClaims(result *ActionableResult, now time.Time, logger *slog.Logger) int {
	return (*ContributorClaimGuard)(nil).FilterLiveIssueClaims(result, now, logger)
}

// The dashboard-facing seam for issue claims (hivecommons/hive#8380).
//
// pkg/dashboard already imports this package for the Issue envelope that
// carries the claim fields, and its internal-import count is ratcheted
// (import_count_test.go). So the claim vocabulary it needs — the claim record,
// the comment body and the "may this tier comment?" predicate — is exposed
// from here rather than pulling pkg/issueclaim and pkg/agentmode into the
// dashboard. Both underlying packages are stdlib-only leaves, so importing
// them here adds no depth to the graph.

// IssueClaimMark is one recognised issue claim (issueclaim.Claim).
type IssueClaimMark = issueclaim.Claim

const (
	// IssueClaimDefaultTTL is the claim TTL when none is configured.
	IssueClaimDefaultTTL = issueclaim.DefaultTTL
	// IssueClaimSourceMarker / IssueClaimSourceAssignee / IssueClaimSourceLease
	// name where a claim was read from or recorded.
	IssueClaimSourceMarker   = issueclaim.SourceMarker
	IssueClaimSourceAssignee = issueclaim.SourceAssignee
	IssueClaimSourceLease    = issueclaim.SourceLease
)

// IssueClaimCommentBody renders the claim comment (marker plus human line).
func IssueClaimCommentBody(identity string, started, expires time.Time) string {
	return issueclaim.CommentBody(identity, started, expires)
}

// IssueClaimTierCanComment reports whether a scoped-token tier maps to an
// agent mode that may write issue comments, and names that mode for logs.
// An unknown tier fails closed (ADVISORY, cannot comment).
func IssueClaimTierCanComment(tier agentmode.TokenTier) (canComment bool, mode string) {
	m, _ := agentmode.ModeForTokenTier(tier)
	return m.CanComment(), m.String()
}
