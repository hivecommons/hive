package dashboard

import (
	"context"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/autobalance"
	spoke "github.com/hivecommons/hive/pkg/hub/spoke"
	"github.com/hivecommons/hive/pkg/releasenotes"
)

// The Flow panel's upgrade card (hivecommons/hive#28744): how far the running
// build is behind its target, how many of the missing changes are fixes, when
// an upgrade last landed, and whether the panel's one button — Request
// upgrade, which calls the existing POST /api/self-upgrade — may show. The
// state machine reuses the auto-update vocabulary (autoupdate_status.go) plus
// one state of its own for a roll under way; the sentence that an upgrade is
// running is autobalance.SayFlow's, third in its order.

// flowUpgradeStateUpgrading marks a roll under way: the spoke is draining,
// pulling or restarting, or the dashboard's own request is still outstanding.
// Every other state the panel reports is an autoUpdateState constant.
const flowUpgradeStateUpgrading = "upgrading"

// flowUpgradeRequestEvery is the least time between two upgrade requests the
// panel offers. Every restart makes the readings unreliable for about 20
// minutes (autobalance.FlowRestartHold), so a request that lands inside this
// window buys a second restart before the first one has settled; six hours is
// also the hub's default cooldown between two automatic upgrades
// (defaultAutoUpgradeCooldown), so the panel and a hub that manages this hive
// agree by default.
const flowUpgradeRequestEvery = 6 * time.Hour

// flowUpgradeReadEvery spaces the reads the card needs: the upgrade marker
// and the last landed outcome are file reads and the commit compare can reach
// GitHub, and the board is built several times a minute. One reading a minute
// also keeps the stage-tracker payload stable between refreshes.
const flowUpgradeReadEvery = time.Minute

// flowFixesRetryAfter is how long a failed changelog-gap build is left alone
// before the background builder tries the pair again. Without it a hive whose
// GitHub read fails would start a doomed fetch on every board build.
const flowFixesRetryAfter = 10 * time.Minute

// StageTrackerFlowUpgrade is the running build against its target, on the
// flow.control block of /api/stage-tracker. Every count is nil when it is not
// known: the panel says unknown, never up to date (#6963's invariant).
type StageTrackerFlowUpgrade struct {
	// State is one of behind, up_to_date, unknown, paused or failed — the
	// auto-update vocabulary (autoupdate_status.go) minus retrying and
	// disabled — or upgrading while a roll is under way. A present, not
	// failed upgrade marker reports upgrading rather than retrying: the
	// restart it is working towards is about to stale every reading, which
	// is what the panel must say. There is no disabled state: the card
	// measures the running build against its target whether or not anything
	// manages this hive's upgrades.
	State string `json:"state"`
	// CommitsBehind is how far the running build is behind the target it can
	// actually reach; nil when the comparison is unavailable.
	CommitsBehind *int `json:"commits_behind,omitempty"`
	// FixesBehind is how many of the changes between the running build and its
	// target carry a fixed or security changelog fragment. nil when not known
	// (still being built, or the read failed).
	FixesBehind *int `json:"fixes_behind,omitempty"`
	// LastUpgradeAt is when an upgrade last landed on this hive (RFC3339);
	// "" when none is recorded.
	LastUpgradeAt string `json:"last_upgrade_at,omitempty"`
	// Request is true when the panel's one button may show: the sentence names
	// no other problem, merged fixes are not deployed, and the last upgrade is
	// longer ago than the minimum interval. The owner check is the client's,
	// like every other control on the panel.
	Request bool `json:"request,omitempty"`
}

// flowUpgradeInputs is what the dashboard knows about its own build when the
// card is drawn. Passed explicitly so buildFlowUpgrade is a pure function the
// tests exercise directly, like buildAutoUpdateStatus.
type flowUpgradeInputs struct {
	// Policy is the hub's heartbeat upgrade policy when one has been
	// delivered; its Paused kill switch is the panel's paused state.
	Policy *spoke.HeartbeatUpgradePolicy
	// CommitsBehind is the compare of the running commit against the target
	// the hive can actually land on; nil when it is unknown.
	CommitsBehind *int
	// Marker is the spoke's persisted self-upgrade attempt state; nil when no
	// upgrade is in flight or failing.
	Marker map[string]any
	// LastUpdate is the persisted last-landed upgrade record.
	LastUpdate *upgradeOutcome
	// Progress is the derived upgrade progress; InFlight() covers the hub's
	// drain, pull and roll, which the marker does not see.
	Progress *spoke.UpgradeProgress
	// Manual is the dashboard's own upgrade request record (started or queued
	// means a request the operator made is still outstanding).
	Manual *dashboardUpgradeState
	// FixesBehind is the count of undeployed fixes, when it is already known.
	FixesBehind *int
}

// buildFlowUpgrade classifies the running build for the panel. The order
// matters: a roll under way outranks everything (its restart is about to make
// every other reading stale), the hub's pause outranks a commit count (a
// paused hive is not upgrading whatever the count says), and an unknown
// comparison outranks an assumed "up to date".
func buildFlowUpgrade(in flowUpgradeInputs) *StageTrackerFlowUpgrade {
	out := &StageTrackerFlowUpgrade{
		CommitsBehind: in.CommitsBehind,
		FixesBehind:   in.FixesBehind,
	}
	if o := in.LastUpdate; o != nil && !o.CompletedAt.IsZero() {
		out.LastUpgradeAt = o.CompletedAt.UTC().Format(time.RFC3339)
	}
	failedMarker := false
	if in.Marker != nil {
		failedMarker, _ = in.Marker["failed"].(bool)
	}
	switch {
	case in.Progress != nil && in.Progress.InFlight():
		out.State = flowUpgradeStateUpgrading
	case in.Marker != nil && !failedMarker:
		out.State = flowUpgradeStateUpgrading
	case in.Manual != nil && (in.Manual.State == dashboardUpgradeStateStarted || in.Manual.State == dashboardUpgradeStateQueued):
		out.State = flowUpgradeStateUpgrading
	case in.Marker != nil && failedMarker:
		out.State = autoUpdateStateFailed
	case in.Policy != nil && in.Policy.Paused:
		out.State = autoUpdateStatePaused
	case in.CommitsBehind == nil:
		out.State = autoUpdateStateUnknown
	case *in.CommitsBehind <= 0:
		out.State = autoUpdateStateUpToDate
	default:
		out.State = autoUpdateStateBehind
	}
	return out
}

// requestUpgrade reports whether the panel's one button may show. sayAbout is
// what the panel's sentence is about: the button is the panel's only
// suggestion, so it never competes with a problem the sentence already names.
func (u *StageTrackerFlowUpgrade) requestUpgrade(sayAbout string, now time.Time) bool {
	switch u.State {
	case autoUpdateStateUpToDate, autoUpdateStatePaused, flowUpgradeStateUpgrading:
		return false
	}
	if sayAbout != autobalance.FlowSayOnTarget {
		return false
	}
	// Merged fixes must be known to be undeployed: an unknown count is never
	// read as "nothing to deploy".
	if u.FixesBehind == nil || *u.FixesBehind <= 0 {
		return false
	}
	if at, err := time.Parse(time.RFC3339, u.LastUpgradeAt); err == nil && now.Before(at.Add(flowUpgradeRequestEvery)) {
		return false
	}
	return true
}

// flowUpgradeCache is the panel's reading of the running build, rebuilt at
// most once a minute, and the one changelog-gap build it keeps in flight for
// the running...target pair.
type flowUpgradeCache struct {
	mu       sync.Mutex
	readAt   time.Time
	snapshot *StageTrackerFlowUpgrade

	fixesKey      string // the running...target pair the count belongs to
	fixesAt       time.Time
	fixes         *int
	fixesInFlight bool
}

// flowUpgradeSnapshot is the card's reading, gathered at most once a minute.
func (s *Server) flowUpgradeSnapshot(now time.Time) *StageTrackerFlowUpgrade {
	c := &s.flowUpgrade
	c.mu.Lock()
	if c.snapshot != nil && now.Sub(c.readAt) < flowUpgradeReadEvery {
		snap := c.snapshot
		c.mu.Unlock()
		return snap
	}
	c.mu.Unlock()

	s.versionMu.RLock()
	policy := s.hubUpgradePolicy
	cached := s.cachedLatestHash
	s.versionMu.RUnlock()
	// The same target and the same distance the /api/version handler
	// reports: resolveReportedUpgradeTarget's chain (the hub policy's target,
	// the branch tip's, or the standalone deployment's tracked channel) and
	// commitsBehindReportedTarget's image-ready gate, so the card and the
	// version chip cannot disagree — a target whose image is not published
	// yet is unknown, not behind (#4804).
	target := resolveReportedUpgradeTarget(policy, cached, s.detectDeployment())
	behind := s.commitsBehindReportedTarget(target)
	// Only a hive that is known to be behind can name undeployed fixes; the
	// gap is built in the background, so the first reading after a new target
	// says unknown and the next one carries the count.
	var fixes *int
	if behind != nil && *behind > 0 {
		fixes = s.flowFixesBehind(versionHash, target.SHA, now)
	}
	outcome := readUpgradeOutcome()
	snap := buildFlowUpgrade(flowUpgradeInputs{
		Policy:        policy,
		CommitsBehind: behind,
		Marker:        readUpgradeMarker(),
		LastUpdate:    outcome,
		Progress:      s.upgradeProgress(nil, now),
		// The panel's own upgrade request is reconciled before it is
		// classified — the same settlement /api/version performs — so a
		// request whose upgrade has landed does not pin the card on
		// "upgrading" on a hive where nothing polls that endpoint.
		Manual:      s.reconcileDashboardUpgradeState(readDashboardUpgradeState(), versionHash, now, outcome, target.SHA),
		FixesBehind: fixes,
	})
	c.mu.Lock()
	c.readAt, c.snapshot = now, snap
	c.mu.Unlock()
	return snap
}

// flowFixesBehind counts the merged changes between the running build and its
// target that carry a fixed or security changelog fragment — the fixes that
// are not deployed yet. The changelog gap is fetched in the background (it is
// several GitHub reads); nil means not known yet or not readable, and the
// panel says so rather than guessing zero.
func (s *Server) flowFixesBehind(from, to string, now time.Time) *int {
	key := shortSHADashboard(from) + "..." + shortSHADashboard(to)
	c := &s.flowUpgrade
	c.mu.Lock()
	if c.fixesKey == key && (c.fixes != nil || now.Sub(c.fixesAt) < flowFixesRetryAfter) {
		n := c.fixes
		c.mu.Unlock()
		return n
	}
	if c.fixesInFlight {
		c.mu.Unlock()
		return nil
	}
	c.fixesInFlight = true
	c.mu.Unlock()
	go func() {
		defer func() {
			c.mu.Lock()
			c.fixesInFlight = false
			c.mu.Unlock()
		}()
		n := s.fetchFlowFixesBehind(from, to)
		c.mu.Lock()
		c.fixesKey, c.fixesAt, c.fixes = key, time.Now(), n
		c.mu.Unlock()
	}()
	return nil
}

// fetchFlowFixesBehind builds the changelog gap between two revisions and
// counts its fixed and security entries. It reuses the release-notes builder
// (api_version_release_notes.go), so the panel and the version chip read the
// same gap; a target given as a SHA is untagged there, so the changelog.d
// fragments not yet in a release are included. A gap the builder truncated is
// an undercount, so it is unknown too: the panel never guesses a number.
func (s *Server) fetchFlowFixesBehind(from, to string) *int {
	if s.deps == nil || s.deps.Ctx == nil || shortSHADashboard(from) == "" || shortSHADashboard(to) == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(s.deps.Ctx, releaseNotesFetchBudget)
	defer cancel()
	resp := buildReleaseNotes(ctx, newReleaseNotesFetcher(s), releaseNotesResponse{
		From: releaseNotesFrom{SHA: from},
		To:   releaseNotesTo{SHA: to, Ref: to},
	})
	if resp.Source != "changelog" || resp.Truncated {
		return nil
	}
	count := func(sec *releasenotes.Section) int {
		if sec == nil {
			return 0
		}
		return len(sec.Categories["fixed"]) + len(sec.Categories["security"])
	}
	n := count(resp.Unreleased)
	for i := range resp.Sections {
		n += count(&resp.Sections[i])
	}
	return &n
}
