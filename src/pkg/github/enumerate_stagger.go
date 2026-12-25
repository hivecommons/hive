package github

import (
	"context"
	"log/slog"
	"math/rand"
	"sync/atomic"
	"time"
)

// Stagger and jitter for the FIRST enumeration pass (hivecommons/hive#26148,
// RFC #5691 slice 3).
//
// Where several spokes share one GitHub App installation they spend its
// hourly core budget together. The observed failure was bringup, not steady
// state: a new spoke walking its whole repo list at once — every loop's
// first pass fires together against a cold ETag cache, so every list is a
// full read — drained the shared installation's budget and failed all 18
// repos with 403 API rate limit exceeded. Steady state is already paced
// (ETags, the slow-start transport, the API budget reserve); the first pass
// had no pacing at all.
//
// The stagger is deliberately narrow: it applies ONLY to the first
// enumeration pass of the process, ONLY between repos (the walk is already
// sequential), and ONLY when the repo list is long enough that the walk is a
// burst (a two-repo hive's bringup is not a fleet problem). The jitter keeps
// multiple spokes coming online together from phase-locking into the same
// trickle-then-burst pattern, the same reason slowStartJitter exists.
const (
	// initialEnumerationGap is the minimum spacing between repos on the
	// first pass. ~2s matches the slow-start transport's post-reset gap.
	initialEnumerationGap = 2 * time.Second
	// initialEnumerationJitter is added (0..jitter) per repo so spokes
	// starting together do not phase-lock.
	initialEnumerationJitter = 2 * time.Second
	// initialEnumerationMinRepos is the repo count below which the first
	// pass is not paced: a small hive's bringup is a handful of calls, and
	// the delay would only slow its first dashboard fill. The 18-repo
	// incident is the shape this bounds; four is comfortably past "a handful".
	initialEnumerationMinRepos = 4
)

// initialEnumerationAfter is time.After, a var so tests can observe the
// staggered gaps without sleeping through them.
var initialEnumerationAfter = time.After

// initialEnumDoneProcess marks that this process has run (or claimed) one
// enumeration pass. It is process-level, NOT a field of Client: every client
// rebuild path (credential rotation through ReinitGitHubFunc, the config
// watcher, heartbeat credential delivery) constructs a fresh Client, and a
// per-instance flag would re-arm the bringup stagger on every rebuild —
// re-pacing a warm hive's repo walk and re-logging the pacing line each time
// (#26772 review). One process is one spoke bringup, so one claim.
var initialEnumDoneProcess atomic.Bool

// resetInitialEnumerationForTest restores the process's unclaimed first pass.
func resetInitialEnumerationForTest() { initialEnumDoneProcess.Store(false) }

// claimInitialEnumeration reports whether this call is the process's FIRST
// enumeration pass, marking it claimed either way so a later pass — on this
// client or any rebuilt one — never paces twice.
func claimInitialEnumeration() bool {
	return !initialEnumDoneProcess.Swap(true)
}

// paceInitialEnumeration blocks for one jittered gap between the repos of
// the first enumeration pass. It yields immediately on context cancellation
// — a shutting-down hive must not hold the loop for a stagger that no longer
// matters.
func (c *Client) paceInitialEnumeration(ctx context.Context) {
	gap := initialEnumerationGap + time.Duration(rand.Int63n(int64(initialEnumerationJitter)+1)) // #nosec G404 -- request-spacing jitter, not security-sensitive
	select {
	case <-ctx.Done():
	case <-initialEnumerationAfter(gap):
	}
}

// maybePaceInitialEnumeration is the hook EnumerateActionable calls between
// repos. firstPass is claimInitialEnumeration's verdict for this pass,
// reposLen the count of repos being walked; pacing engages only on the first
// pass of a repo list long enough to be a bringup burst.
func (c *Client) maybePaceInitialEnumeration(ctx context.Context, firstPass bool, reposLen, repoIndex int) {
	if !firstPass || repoIndex == 0 || reposLen <= initialEnumerationMinRepos {
		return
	}
	if repoIndex == 1 {
		slog.Info("github first enumeration pass paced: sharing a GitHub App installation's budget with other spokes, so initial repo enumeration is staggered",
			"repos", reposLen, "gap", initialEnumerationGap.String(), "until_pass", "first enumeration completes")
	}
	c.paceInitialEnumeration(ctx)
}
