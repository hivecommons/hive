package dashboard

import (
	"context"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// What a claimed issue's holder has shown.
//
// "Claimed" with an avatar and an age says who took the issue and when, not
// whether anything came of it: a worker that ran its tests for an hour before
// its first push and one that never started read alike, both captioned "work
// is about to start". The no-evidence rule (claims_evidence.go) already knows
// the difference, and this file puts it on the row: the holder's newest
// comment, commit or pull request the hive has seen, when the holder's relay
// last reported, and when the hive takes the claim back without a sign of
// work. A person's claim carries the same structure, because the same rule
// bounds it (claims_person_quiet.go). Evidence for the board only; it grants
// and releases nothing.

// stageTrackerClaimedCaption is the caption of a claimed issue before the
// tracker knows what its holder has shown.
const stageTrackerClaimedCaption = "Claimed; work is about to start"

// stageTrackerClaimedActorWhy is the same sentence in the stage actor's words.
const stageTrackerClaimedActorWhy = "work is about to start"

// The states of StageTrackerClaimProgress.State.
const (
	// claimProgressStarting: inside the no-evidence window, nothing seen yet.
	claimProgressStarting = "starting"
	// claimProgressWorking: the holder commented, committed or opened a pull
	// request inside the window, or the holder's live session wrote output
	// inside it.
	claimProgressWorking = "working"
	// claimProgressQuiet: the window is over with nothing seen; the hive asks
	// the worker or takes the claim back on its next pass.
	claimProgressQuiet = "quiet"
	// claimProgressStalled: the holder's relay renewed the claim and then
	// lost its heartbeat — no live connection works the item any more. The
	// claim's own TTL and the liveness reaper release it; the row says so
	// instead of reading as a quiet worker, whose relay is still heartbeating.
	// Only a relay-backed claim reads this (claimProgressFacts.relay): an
	// agent's or an external claim is renewed by work signs, not by a
	// connection, and a paused or parked hold never does
	// (claimProgressFacts.parked) — its claim is renewed on purpose, so it
	// reads starting or quiet, as before the state existed
	// (hivecommons/hive#29473).
	claimProgressStalled = "stalled"
)

// What the holder's newest sign of work was (StageTrackerClaimProgress.LastSign).
const (
	claimSignComment     = "comment"
	claimSignCommit      = "commit"
	claimSignPullRequest = "pull_request"
	claimSignPush        = "push"
)

// claimSignKindOf names a timeline event that counted as a sign of work.
func claimSignKindOf(event string) string {
	switch event {
	case "commented":
		return claimSignComment
	case "cross-referenced":
		return claimSignPullRequest
	}
	return claimSignCommit
}

// claimWorkSeen is one remembered sign of work.
type claimWorkSeen struct {
	at   time.Time
	kind string
}

// StageTrackerClaimProgress is `work.claim` on a claimed issue.
type StageTrackerClaimProgress struct {
	// State is starting, working, quiet or stalled.
	State string `json:"state"`
	// Started is true once the holder has shown any work on the item: a
	// comment, a commit, a push or a pull request.
	Started bool `json:"started"`
	// LastSign is what LastSignAt was: comment, commit, pull_request or push.
	LastSign string `json:"last_sign,omitempty"`
	// LastSignAt is the holder's newest comment, commit or pull request the
	// hive has seen. The hive reads the issue for one when the window runs
	// out, so a sign newer than that read is not here yet.
	LastSignAt *time.Time `json:"last_sign_at,omitempty"`
	// LastReportAt is when the holder's relay last reported on the task. A
	// relay reports on a timer, so this says the session is connected and
	// holds the task, not that it produced anything.
	LastReportAt *time.Time `json:"last_report_at,omitempty"`
	// LastSessionActivityAt is when the holder's live session output last
	// changed, paired with a fresh relay progress report.
	LastSessionActivityAt *time.Time `json:"last_session_activity_at,omitempty"`
	// ReleaseAt is when the hive takes the claim back unless a newer sign of
	// work appears; absent when the rule is off or a pull request is recorded.
	ReleaseAt *time.Time `json:"release_at,omitempty"`
	// Text is the one line the caption and the hover carry.
	Text string `json:"text"`
	// reporting: the holder's relay reported on the task after it took this
	// claim. person: a person holds it (claimProgressFacts.person).
	reporting, person bool
	// silent: nothing was seen of the holder for claimProgressFacts.quietAfter.
	// hasPR: a branch or pull request is recorded, so no release is due.
	silent, hasPR bool
	// parked: the holder's connection holds the item paused in its task slot
	// or parked out of it (claimProgressFacts.parked). The relay is frozen, so
	// it reports nothing and heartbeats nowhere, yet a holder is there: the
	// pause sweep renews the claim on purpose.
	parked bool
}

// claimProgressFacts is what the hub knows about one contributor claim.
type claimProgressFacts struct {
	claimedAt, sign, report, sessionActivity, renewed time.Time
	// working: the holder's relay is connected with a fresh heartbeat and
	// holds the claim's item as its current task. The stalled state is its
	// negation (a claim that was renewed, so a relay was there, whose
	// connection is gone).
	working bool
	// parked: the holder's connection holds the item paused in its task slot
	// or parked out of it (connectionsWorkingClaimItem). Those holds run on
	// their own clocks — the pause sweep renews the claim while the relay is
	// frozen — so a fresh renewal with no working connection is a deliberate
	// hold, not a lost heartbeat, and the stalled state must not fire.
	parked bool
	// signKind is what sign was (claimSignComment and the like).
	signKind string
	// hasPR: a branch or pull request is recorded for the claim.
	hasPR bool
	// window is the no-evidence window, zero when the rule is off.
	window time.Duration
	// quietAfter is how long the claim may show nothing before the row says so.
	quietAfter time.Duration
	// person: a person holds the claim, not a session. Nobody is asked before
	// the release.
	person bool
	// relay: the holder is a relay contributor (claims.KindContributor), the
	// only kind whose claim a relay renews by its heartbeat and whose
	// connection can therefore be lost. An agent's or an external claim is
	// renewed by signs of work (Claim.LastRenewed), so for one a silent
	// stretch is quiet, never stalled.
	relay bool
}

// claimProgressOf words the facts. Pure.
func claimProgressOf(f claimProgressFacts, now time.Time) *StageTrackerClaimProgress {
	out := &StageTrackerClaimProgress{
		LastSignAt:            claimProgressTime(f.sign, now),
		LastReportAt:          claimProgressTime(f.report, now),
		LastSessionActivityAt: claimProgressTime(f.sessionActivity, now),
	}
	if out.LastSignAt != nil {
		out.LastSign = f.signKind
	}
	out.Started = f.hasPR || out.LastSignAt != nil || out.LastSessionActivityAt != nil
	out.reporting, out.person = out.LastReportAt != nil && f.report.After(f.claimedAt), f.person
	out.hasPR, out.parked = f.hasPR, f.parked
	ago := func(t time.Time) string { return stageTrackerShortDuration(now.Sub(t)) }
	reported := ""
	if out.LastReportAt != nil {
		reported = " Its relay last reported " + ago(f.report) + " ago."
	}
	if f.hasPR {
		out.State, out.Text = claimProgressWorking, "the holder has a branch or pull request under way."+reported
		return out
	}
	last := f.claimedAt
	if out.LastSignAt != nil && f.sign.After(last) {
		last = f.sign
	}
	if out.LastSessionActivityAt != nil && f.sessionActivity.After(last) {
		last = f.sessionActivity
	}
	out.silent = f.quietAfter > 0 && !last.IsZero() && now.Sub(last) >= f.quietAfter
	if f.window > 0 && !last.IsZero() {
		out.ReleaseAt = timePtr(last.Add(f.window))
	}
	limit := ""
	if f.window > 0 {
		limit = stageTrackerShortDuration(f.window)
	}
	switch {
	case out.LastSessionActivityAt != nil && (f.window <= 0 || now.Sub(f.sessionActivity) < f.window):
		out.State, out.Text = claimProgressWorking, "the holder's live session is actively working: its transcript last changed "+ago(f.sessionActivity)+" ago"
	case out.LastSignAt != nil && (f.window <= 0 || now.Sub(f.sign) < f.window):
		out.State, out.Text = claimProgressWorking, "the holder is working: its last comment or commit the hive saw was "+ago(f.sign)+" ago"
	case f.relay && !f.parked && f.renewed.After(f.claimedAt) && !f.working:
		out.State, out.Text = claimProgressStalled, "the holder's relay has not reported since "+ago(f.renewed)+"; the claim's own expiry takes it back"
	case f.claimedAt.IsZero() || f.window <= 0 || now.Sub(f.claimedAt) < f.window:
		out.State, out.Text = claimProgressStarting, "no comment, commit or pull request from the holder yet"
		if limit != "" {
			out.Text += "; the hive takes the claim back after " + limit + " without one"
		}
	case f.person:
		out.State, out.Text = claimProgressQuiet, "no comment, commit or pull request from the holder for "+ago(last)+"; the hive is taking the claim back"
	default:
		out.State, out.Text = claimProgressQuiet, "no comment, commit or pull request from the holder for "+ago(last)+"; the hive is asking the worker or taking the claim back"
	}
	out.Text += "." + reported
	return out
}

// claimProgressTime is t for the row: nil when unset or in the future.
func claimProgressTime(t, now time.Time) *time.Time {
	if t.IsZero() || t.After(now) {
		return nil
	}
	return &t
}

// rememberWorkSeen keeps the newest sign of work the forge showed for a claim.
func (h *ContributeWSHub) rememberWorkSeen(key string, at time.Time, kind string) {
	if at.IsZero() {
		return
	}
	h.workSignsMu.Lock()
	defer h.workSignsMu.Unlock()
	if h.workSeen == nil {
		h.workSeen = map[string]claimWorkSeen{}
	}
	if at.After(h.workSeen[key].at) {
		h.workSeen[key] = claimWorkSeen{at: at, kind: kind}
	}
}

// claimSignLookEvery is how often the hive reads a held issue for its
// holder's newest comment or commit while the holder's session is on it (for a
// person's claim: while the claim stands), so
// the row can say "working" before the no-evidence window asks. One timeline
// read per held issue per interval.
const claimSignLookEvery = 5 * time.Minute

// lookForWorkSign reads the issue for the holder's newest sign of work, at
// most once per claimSignLookEvery, and remembers it for the row. It decides
// nothing: the no-evidence rule makes its own read when its window runs out,
// and a failed read here leaves the row with what it had.
func (h *ContributeWSHub) lookForWorkSign(c claims.Claim, now time.Time) {
	read := h.itemActivity
	if read == nil {
		if h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
			return
		}
		read = h.server.deps.GHClient.IssueTimelineSince
	}
	key := workSignKey(c)
	h.workSignsMu.Lock()
	if looked, ok := h.workLooked[key]; ok && now.Sub(looked) < claimSignLookEvery {
		h.workSignsMu.Unlock()
		return
	}
	since := c.ClaimedAt
	if seen := h.workSeen[key].at; seen.After(since) {
		since = seen
	}
	h.workSignsMu.Unlock()
	// A session's claim is read only while the session is on the item. A
	// person has no session: their claim is read for as long as it stands.
	if c.Kind != claims.KindHuman {
		if targets, parked := h.connectionsWorkingClaimItem(c, now); parked || len(targets) == 0 {
			return
		}
	}
	h.workSignsMu.Lock()
	if h.workLooked == nil {
		h.workLooked = map[string]time.Time{}
	}
	h.workLooked[key] = now
	h.workSignsMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), claimEvidenceReadTimeout)
	defer cancel()
	events, err := read(ctx, c.Repo, c.Issue, since)
	if err != nil {
		h.logger.Debug("[claims] could not read the issue for the row's sign of work", "issue", c.Key(), "holder", c.Holder, "error", err)
		return
	}
	for _, e := range events {
		if h.workSignBy(c, e) {
			h.rememberWorkSeen(key, e.At, claimSignKindOf(e.Event))
		}
	}
}

// claimProgressFor gathers what the hub knows about a contributor's or a
// person's claim without a forge call.
func (h *ContributeWSHub) claimProgressFor(c claims.Claim, now time.Time) claimProgressFacts {
	// The item's own window, read off the assigned task's labels the same
	// way the release rule reads them (claims_evidence.go), so the caption
	// this builds and the release the hive makes cannot disagree. A paused or
	// parked hold (parked) is judged the same way the release rule judges it:
	// its own clock governs it, so the row words it as before, not as a relay
	// that vanished.
	targets, parked := h.connectionsWorkingClaimItem(c, now)
	window := h.claimNoEvidenceWindowFor(claimTaskLabels(targets))
	f := claimProgressFacts{claimedAt: c.ClaimedAt, renewed: c.LastRenewed(), working: len(targets) > 0, parked: parked, window: window, quietAfter: h.claimQuietAfterFor(window), hasPR: h.claimWorkEvidenceFor(c, targets), person: c.Kind == claims.KindHuman, relay: c.Kind == claims.KindContributor}
	if f.person {
		if !h.personClaimRuleApplies(c) {
			f.window = 0 // the rule leaves this claim alone, so no release time is promised
		}
		// The window counts from when the rule first applied, where the claim
		// is older, and an open pull request of the claimant's keeps the claim.
		if since := h.claimsLedger().PersonRuleStarted(); !since.IsZero() {
			f.claimedAt = personClaimClock(c, since)
		}
		f.hasPR = f.hasPR || h.personPRBehind(c, now)
	}
	h.workSignsMu.Lock()
	seen := h.workSeen[workSignKey(c)]
	f.sign, f.signKind = seen.at, seen.kind
	h.workSignsMu.Unlock()
	for _, tgt := range targets {
		tgt.conn.mu.Lock()
		if at := tgt.conn.lastLeaseRenew; at.After(f.report) {
			f.report = at
		}
		if at := tgt.conn.sessionActivityAt(tgt.task.TaskID, c.ClaimedAt, now); at.After(f.sessionActivity) {
			f.sessionActivity = at
		}
		tgt.conn.mu.Unlock()
	}
	return f
}

// stageTrackerApplyClaimProgress sets `work.claim` on an issue a contributor's
// session or a person holds with no pull request, and makes the caption and the
// stage actor say what the holder has shown instead of "work is about to start".
func (s *Server) stageTrackerApplyClaimProgress(it *StageTrackerItem, now time.Time) {
	if s == nil || s.contributeHub == nil || it == nil || it.Work == nil || it.Kind != "issue" || it.Stage != stagelabels.Claimed.Number() {
		return
	}
	c := s.stageTrackerLedgerClaim(it.Repo, it.Number)
	if c == nil || !(c.Kind == claims.KindContributor && c.HolderID != "" || c.Kind == claims.KindHuman && c.Holder != "") {
		return
	}
	stageTrackerSetClaimProgress(it, claimProgressOf(s.contributeHub.claimProgressFor(*c, now), now))
}

// stageTrackerSetClaimProgress puts p on the row.
func stageTrackerSetClaimProgress(it *StageTrackerItem, p *StageTrackerClaimProgress) {
	it.Work.Claim = p
	it.Caption = strings.Replace(it.Caption, stageTrackerClaimedCaption, "Claimed; "+strings.TrimSuffix(p.Text, "."), 1)
	if a := it.StageActor; a != nil && strings.Contains(a.Why, stageTrackerClaimedActorWhy) {
		actor := *a
		actor.Why = strings.Replace(actor.Why, stageTrackerClaimedActorWhy, strings.TrimSuffix(p.Text, "."), 1)
		it.StageActor = &actor
	}
}
