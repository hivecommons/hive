package contributorqueue

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/hivelitequeue"
)

// HiveLiteSpoke is the lease side of a repository a hive-lite spoke (reef,
// school) serves: the relay calls of hivelitequeue.Client for one
// contributor on one spoke. *hivelitequeue.Client satisfies it.
//
// On a spoke repository the stage labels alone cannot keep hive-lite's own
// workers off an item: they honour only hive-lite's lease, and taking
// `hive-lite/actionable` off instead makes hive-lite record the item as
// closed and restart it about ten minutes after the label returns
// (#25290). So a claim there takes the lease first and leaves the pool
// label alone; heartbeat, submit and release carry the lease along, and
// submit reports the PR so hive-lite adopts it into its review and merge
// lanes.
//
// The Service calls it while holding its lock, as it does its Store, so a
// slow relay delays the other tools; the client bounds each call.
type HiveLiteSpoke interface {
	Claim(ctx context.Context, want hivelitequeue.Ref) (*hivelitequeue.Lease, error)
	Heartbeat(ctx context.Context, lease *hivelitequeue.Lease, note string) error
	Submit(ctx context.Context, lease *hivelitequeue.Lease, prURL, summary string) error
	Release(ctx context.Context, lease *hivelitequeue.Lease, reason string, noWorkNeeded bool) error
	Fail(ctx context.Context, lease *hivelitequeue.Lease, kind, reason string) error
}

var _ HiveLiteSpoke = (*hivelitequeue.Client)(nil)

// HiveLiteResolver names the spoke that serves repo for agent. It returns
// (nil, nil) for a repository no hive-lite spoke serves, and an error when
// a spoke serves it but agent cannot take its lease (no registration token
// on that spoke): such a repository is refused, never worked through the
// stage labels alone, because hive-lite's workers would not see the claim.
type HiveLiteResolver func(agent Agent, repo string) (HiveLiteSpoke, error)

// ErrSpokeExcluded is an issue a hive-lite spoke would not lease, as
// hivelitequeue.Offerable reads it: not in hive-lite's pool, held, parked,
// or claimed by someone hive-lite honours.
type ErrSpokeExcluded struct {
	Ref    Ref
	Reason string
	Detail string
}

func (e *ErrSpokeExcluded) Error() string {
	msg := fmt.Sprintf("%s is not offered by its hive-lite spoke (%s", e.Ref, e.Reason)
	if e.Detail != "" {
		msg += ": " + e.Detail
	}
	return msg + ")"
}

// ErrLeaseElsewhere is a spoke claim this writer holds no lease for (it was
// made through another writer, or before a restart) while hive-lite will
// not lease the item again: the lease that backs the claim still stands
// with whichever writer took it. The claim is left as it is: not ended, and
// not renewed either. A spoke claim never outlives its lease (spokeTTL), so
// it runs out no later than that lease does. Retry through the writer that
// holds the lease, or claim the issue again once the claim has lapsed.
type ErrLeaseElsewhere struct {
	Ref   Ref
	Cause error
}

func (e *ErrLeaseElsewhere) Error() string {
	return fmt.Sprintf("%s: this writer holds no hive-lite lease for the claim and hive-lite will not lease it again (%v); the lease stands with the writer that took it", e.Ref, e.Cause)
}

func (e *ErrLeaseElsewhere) Unwrap() error { return e.Cause }

// spokeTTL caps the stage expiry of a spoke claim at the lease length. The
// lease is renewed (or taken) before every stage write, so while the stage
// claim is live the lease is too. hive-lite therefore never has an item back
// in its pool while stage/020-claimed still stands on it. Options.TTL may be
// longer than hivelitequeue.ClaimTTL; that longer TTL then applies only off
// a spoke.
func spokeTTL(ttl time.Duration) time.Duration {
	if ttl > hivelitequeue.ClaimTTL {
		return hivelitequeue.ClaimTTL
	}
	return ttl
}

// reportedPrefix opens the marker a spoke claim's ledger comment carries once
// the spoke has accepted its PR through task_complete:
// `<!-- contributor-hive-lite-reported: <pr-url> -->`. With it any writer,
// or this one after a restart, can finish a submit whose stage move failed
// without reporting the PR again. Like the claim marker it counts only in a
// comment by Options.LedgerAuthor. Agent text spliced into a ledger comment
// is neutralised, so the marker cannot be forged.
const reportedPrefix = "<!-- contributor-hive-lite-reported:"

// reportedMarker renders the marker for prURL, or "" for a URL that could
// not sit in an HTML comment unchanged.
func reportedMarker(prURL string) string {
	if prURL == "" || strings.ContainsAny(prURL, " \t\r\n") || strings.Contains(prURL, "--") || neutralise(prURL) != prURL {
		return ""
	}
	return reportedPrefix + " " + prURL + " -->"
}

// parseReported reads the reported PR URL from a ledger comment body.
func parseReported(body string) string {
	start := strings.Index(body, reportedPrefix)
	if start < 0 {
		return ""
	}
	rest := body[start+len(reportedPrefix):]
	end := strings.Index(rest, "-->")
	if end < 0 {
		return ""
	}
	return strings.TrimSpace(rest[:end])
}

// liveLedgerBody is a live ledger comment. Once the spoke has the claim's PR,
// the comment keeps the reported marker.
func liveLedgerBody(agent string, at, expiry time.Time, status ledgerStatus, note, reported string) string {
	body := ledgerBody(agent, at, expiry, status, note)
	if m := reportedMarker(reported); m != "" {
		body += "\n" + m
	}
	return body
}

// spokeFor resolves the spoke serving repo for agent, or nil.
func (s *Service) spokeFor(agent Agent, repo string) (HiveLiteSpoke, error) {
	if s.opts.HiveLite == nil {
		return nil, nil
	}
	return s.opts.HiveLite(agent, repo)
}

// spokeIssue is the issue as hivelitequeue reads it: the body and comments are the
// bodies its claim markers live in.
func spokeIssue(is Issue) hivelitequeue.Issue {
	bodies := make([]string, 0, len(is.Comments)+1)
	bodies = append(bodies, is.Body)
	for _, c := range is.Comments {
		bodies = append(bodies, c.Body)
	}
	return hivelitequeue.Issue{Repo: is.Repo, Number: is.Number, Title: is.Title, URL: is.URL,
		Labels: is.Labels, Assignees: is.Assignees, Bodies: bodies, UpdatedAt: is.UpdatedAt}
}

// spokeOfferable returns why the spoke would not lease is, or nil.
func spokeOfferable(is Issue, now time.Time) error {
	q := hivelitequeue.Offerable([]hivelitequeue.Issue{spokeIssue(is)}, now)
	if len(q.Exclusions) > 0 {
		x := q.Exclusions[0]
		return &ErrSpokeExcluded{Ref: is.Ref, Reason: x.Reason, Detail: x.Detail}
	}
	return nil
}

// leaseGone reports whether err means the spoke no longer holds the lease.
func leaseGone(err error) bool {
	return errors.As(err, new(*hivelitequeue.ErrLeaseLost))
}

// spokeLease returns the lease backing c. When this writer holds no lease
// for the claim (it was made through another writer, or rebuilt after a
// restart), it asks the spoke for the item again. hive-lite leases the item
// only once the lease that backed the claim is gone, and then the claim
// carries on under the new lease. While that lease still stands, hive-lite
// offers something else or nothing, and the answer is *ErrLeaseElsewhere.
// The claim is not ended then, because its lease is live. Caller holds mu.
func (s *Service) spokeLease(ctx context.Context, spoke HiveLiteSpoke, c *Claim) (*hivelitequeue.Lease, error) {
	if c.lease != nil {
		return c.lease, nil
	}
	lease, err := spoke.Claim(ctx, hivelitequeue.Ref{Repo: c.Repo, Number: c.Number})
	if err != nil {
		if errors.As(err, new(*hivelitequeue.ErrNotOffered)) || errors.As(err, new(*hivelitequeue.ErrNoWork)) {
			return nil, &ErrLeaseElsewhere{Ref: c.Ref, Cause: err}
		}
		return nil, err
	}
	c.holdLease(spoke, lease)
	s.record(c.Agent, c.Ref, "hive-lite-lease-retaken", lease.TaskID)
	return lease, nil
}

// holdLease records lease, taken from spoke, as the one backing c.
func (c *Claim) holdLease(spoke HiveLiteSpoke, lease *hivelitequeue.Lease) {
	c.spoke, c.lease, c.Spoke, c.LeaseTaskID = spoke, lease, lease.Spoke, lease.TaskID
}

// dropLease gives back, as declined, the lease of a claim this writer ended
// without its holder: the reaper's paths (a lapsed claim, a claim that moved
// on elsewhere, a usage takeover). hive-lite then offers the item again at
// once. Otherwise a reopened item would be listed but refused to every
// claimant until the lease ran out. A takeover is declined rather than
// reported as task_failed, because task_failed may take the item out of
// hive-lite's pool, and the point of a takeover is that someone else can
// take the item now. A claim with no lease in this writer's memory has
// nothing to give back. Caller holds mu.
func (s *Service) dropLease(ctx context.Context, c *Claim, why string) {
	if c == nil || c.spoke == nil || c.lease == nil {
		return
	}
	spoke, lease := c.spoke, c.lease
	c.lease = nil
	s.releaseLease(ctx, spoke, lease, c.Agent, c.Ref, why)
}

// loseLease ends a spoke claim whose lease is gone: hive-lite has the item
// back in its pool and may hand it to one of its own workers, so the stage
// claim must not outlive the lease. The issue returns to
// stage/010-actionable. Caller holds mu.
func (s *Service) loseLease(ctx context.Context, agent Agent, ref Ref, cause error) error {
	s.record(agent.ID, ref, "hive-lite-lease-lost", cause.Error())
	endErr := s.end(ctx, agent, ref, StageActionable, statusReleased, "hive-lite lease lost: "+cause.Error(), nil, false)
	return errors.Join(cause, endErr)
}

// releaseLease gives a lease back as declined: after a release or a
// non-human block has moved the stage, or on the way out of a claim that did
// not land. The error is recorded, not returned: the stage side is already
// settled, and an unreleased lease lapses on its own after
// hivelitequeue.ClaimTTL. Caller holds mu.
func (s *Service) releaseLease(ctx context.Context, spoke HiveLiteSpoke, lease *hivelitequeue.Lease, agent string, ref Ref, why string) {
	if spoke == nil || lease == nil {
		return
	}
	if err := spoke.Release(ctx, lease, why, false); err != nil && !leaseGone(err) {
		s.record(agent, ref, "hive-lite-release-failed", err.Error())
	}
}
