package scheduler

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// The adjudication lane shared with farm workers (hivecommons/hive#26216).
//
// The in-pod adjudicator reads its work list from ci-failing.json on every
// kick and had the lane to itself. A ClankeR farm running the adjudicator
// role now reads the same rows through the dashboard's role-work lane, so the
// two must not work one pull request at the same time:
//
//   - a row a farm worker holds a live lane claim on is left out of the in-pod
//     work list (SetReviewerLaneFarmClaimed, applied by reviewerWorkRows);
//   - a row a kick handed the in-pod adjudicator is withheld from the farm for
//     ReviewerLaneInPodHoldWindow (ReviewerLaneInPodOffered) — a hold a kick
//     failover release may end early, but only for the delivery that created
//     it and only once that delivery's turn is over
//     (ReleaseReviewerLaneKick).
//
// The in-pod adjudicator keeps its cap of reviewerMaxPRsPerKick rows per
// kick, oldest first, so with both running it takes the oldest rows and the
// farm takes the rest.

// ReviewerLaneMinACMMLevel is the level below which the adjudication lane is
// dormant, for the in-pod adjudicator and for a farm alike.
const ReviewerLaneMinACMMLevel = reviewerLaneMinACMMLevel

// ReviewerLaneInPodHoldWindow is how long a row handed to the in-pod
// adjudicator on a kick stays withheld from farm workers. It is the packs'
// adjudicator cadence: a row the in-pod adjudicator did not rule on is either
// handed to it again on its next kick, renewing the hold, or becomes the
// farm's once the window passes.
const ReviewerLaneInPodHoldWindow = 30 * time.Minute

// ReviewerLaneRow is one pull request awaiting adjudication.
type ReviewerLaneRow struct {
	Repo          string
	Number        int
	Title         string
	Labels        []string
	FailingChecks []string
	CIStatus      string
	Mergeable     string
	CreatedAt     time.Time
	// HeadSHA is the head the work file lists, which can be minutes behind
	// the forge.
	HeadSHA string
}

// reviewerLaneFarmClaimed reports whether a farm worker holds a live claim on
// repo#number. Nil until the dashboard installs it.
var reviewerLaneFarmClaimed atomic.Pointer[func(repo string, number int) bool]

// SetReviewerLaneFarmClaimed installs (or, with nil, removes) the predicate
// that tells the in-pod lane which rows a farm adjudicator holds.
func SetReviewerLaneFarmClaimed(claimed func(repo string, number int) bool) {
	if claimed == nil {
		reviewerLaneFarmClaimed.Store(nil)
		return
	}
	reviewerLaneFarmClaimed.Store(&claimed)
}

// reviewerLaneRepoLevel reports the ACMM level in force for a repository
// (Config.EffectiveACMMLevelForRepo — the hive's level, lowered by a repo
// policy). Nil until the boot installs it, so tests and a stripped binary see
// no held repositories and keep the lane's previous behavior. A repository
// held below the lane's minimum level is not adjudicated at all, and one held
// below the close-authority level is adjudicated without close authority
// (hivecommons/hive#28677): the relays gate every other write at the
// repository's own level, and the lane must not be the one place that
// ignores it.
var reviewerLaneRepoLevel atomic.Pointer[func(repo string) int]

// SetReviewerLaneRepoLevel installs (or, with nil, removes) the resolver that
// tells the lane the ACMM level in force for a repository. The resolver is
// read on every call, so a config reload takes effect without a restart.
func SetReviewerLaneRepoLevel(fn func(repo string) int) {
	if fn == nil {
		reviewerLaneRepoLevel.Store(nil)
		return
	}
	reviewerLaneRepoLevel.Store(&fn)
}

// reviewerLaneRepoLevelFor is the level in force for repo, 0 when no resolver
// is installed or it names none. 0 means "not held": every consumer fails
// toward the lane's previous, hive-level behavior.
func reviewerLaneRepoLevelFor(repo string) int {
	fnp := reviewerLaneRepoLevel.Load()
	if fnp == nil || *fnp == nil {
		return 0
	}
	return (*fnp)(repo)
}

// ErrReviewerLaneNotWritten reports that the hive's work file does not exist
// yet. It lives on the container's own filesystem and is written at the end of
// the merge-eligibility pass, so it is absent from every restart until the
// first eval cycle completes that pass (hivecommons/hive#26530). It is not a
// fault: nothing is listed yet, and nothing is known about any row.
var ErrReviewerLaneNotWritten = errors.New("the hive's work file has not been written yet")

// ReviewerLaneRows returns every pull request awaiting adjudication, oldest
// first, including rows a farm worker has claimed (the lane listing shows who
// holds them). The file is read on every call, so the lane follows it without
// a restart. The error is ErrReviewerLaneNotWritten (test with errors.Is)
// while the file is missing or blank; any other error names the file and why
// it could not be read or parsed.
func ReviewerLaneRows() ([]ReviewerLaneRow, error) {
	data, err := os.ReadFile(ciFailingPath)
	if errors.Is(err, fs.ErrNotExist) || (err == nil && len(bytes.TrimSpace(data)) == 0) {
		return nil, fmt.Errorf("%w: %s", ErrReviewerLaneNotWritten, ciFailingPath)
	}
	if err != nil {
		return nil, fmt.Errorf("read the adjudication work file: %w", err)
	}
	raw, err := parseReviewerLaneRows(data)
	if err != nil {
		return nil, fmt.Errorf("parse the adjudication work file %s: %w", ciFailingPath, err)
	}
	sortReviewerLaneRows(raw)
	rows := make([]ReviewerLaneRow, 0, len(raw))
	for _, r := range raw {
		rows = append(rows, ReviewerLaneRow{
			Repo: r.Repo, Number: r.Number, Title: r.Title, Labels: r.Labels,
			FailingChecks: r.FailingChecks, CIStatus: r.CIStatus, Mergeable: r.Mergeable, CreatedAt: r.CreatedAt,
			HeadSHA: r.HeadSHA,
		})
	}
	return rows, nil
}

// ReviewerLaneListedAt is when the work file behind ReviewerLaneRows was last
// written, the zero time when there is none.
func ReviewerLaneListedAt() time.Time {
	fi, err := os.Stat(ciFailingPath)
	if err != nil {
		return time.Time{}
	}
	return fi.ModTime()
}

func reviewerLaneRowKey(repo string, number int) string {
	return fmt.Sprintf("%s#%d", strings.ToLower(strings.TrimSpace(repo)), number)
}

// reviewerLaneInPodHold is one row withheld from farm workers: when the
// delivery that handed it to the in-pod adjudicator happened, and which
// agent's kick that was. A failover release matches both — a withheld or
// failed kick holds nothing itself (hivecommons/hive#28782), so the only
// holds it may end are its own agent's, and only once that delivery's turn
// is over (ReviewerLaneTurnEnded).
type reviewerLaneInPodHold struct {
	at    time.Time
	agent string
}

var reviewerLaneInPodOffers = struct {
	mu sync.Mutex
	at map[string]reviewerLaneInPodHold
}{at: map[string]reviewerLaneInPodHold{}}

// ReviewerLaneTurnEnded reports whether the agent's turn from the kick
// delivered at deliveredAt is over. The governor implements it from the
// runtime's classified turn endings (Governor.KickTurnEnded). Nil means no
// evidence exists — no turn is ever known to have ended — which keeps every
// hold and leaves the hold window alone: the fail-safe side of #26216's
// mutual exclusion.
type ReviewerLaneTurnEnded func(agent string, deliveredAt time.Time) bool

// RecordReviewerLaneKick starts the hold on the rows msg handed the in-pod
// adjudicator. The caller calls it once the kick was delivered: a kick that was
// deferred, withheld or failed holds nothing (hivecommons/hive#28782). A kick
// that is not a lane kick, a review kick to the same agent among them, holds
// nothing either. The items that ask a person are held the same way, and their
// hand-out is counted on the your-turn lane's track record
// (reviewer_lane_yourturn.go) — one adjudicator at a time, wherever it runs.
func RecordReviewerLaneKick(msg KickMessage, deliveredAt time.Time) {
	holdReviewerLaneRows(msg.reviewerLaneRows, msg.Agent, deliveredAt)
	holdReviewerLaneYourTurn(msg.reviewerLaneYourTurnItems, msg.Agent, deliveredAt)
}

// ReleaseReviewerLaneKick ends the in-pod holds for the rows a kick carried
// when a provider gate withholds that kick before native delivery or its
// delivery fails, so the direct adjudicator role-work lane may claim them
// during a native-provider outage instead of waiting out the hold window
// (hivecommons/hive#29504). A withheld or failed kick holds nothing itself
// (#28782): every hold it can name was created by a delivered kick, so the
// release ends one only when that delivery was the same agent's — one lane's
// death says nothing about a turn another agent's pane is still working, a
// replica's included — and its turn is over (turnEnded, the governor's
// kick-outcome record). A live turn keeps its holds either way: that is the
// mutual exclusion the holds exist for (#26216), and the release never breaks
// it to save the farm a wait. With no turnEnded the release keeps every hold
// and the hold window alone decides. Delivery history is left intact; only
// the mutual-exclusion hold is released.
func ReleaseReviewerLaneKick(msg KickMessage, turnEnded ReviewerLaneTurnEnded) {
	keys := append([]string(nil), msg.reviewerLaneRows...)
	for _, item := range msg.reviewerLaneYourTurnItems {
		keys = append(keys, reviewerLaneRowKey(item.Repo, item.Number))
	}
	reviewerLaneInPodOffers.mu.Lock()
	defer reviewerLaneInPodOffers.mu.Unlock()
	for _, key := range keys {
		hold, ok := reviewerLaneInPodOffers.at[key]
		if !ok || hold.agent != msg.Agent || turnEnded == nil || !turnEnded(msg.Agent, hold.at) {
			continue
		}
		delete(reviewerLaneInPodOffers.at, key)
	}
}

// holdReviewerLaneYourTurn withholds the items that ask a person from farm
// workers and counts the hand-out on the your-turn lane's track record.
// Scheduled kicks reach it through RecordReviewerLaneKick once delivered; a
// kick started by hand, which reports no delivery, holds at once. Both hand
// it the same slice the kick's message listed, read once per kick build.
func holdReviewerLaneYourTurn(items []ReviewerLaneYourTurnItem, agent string, at time.Time) {
	keys := make([]string, 0, len(items))
	for _, it := range items {
		keys = append(keys, reviewerLaneRowKey(it.Repo, it.Number))
	}
	holdReviewerLaneRows(keys, agent, at)
	noteReviewerLaneYourTurnHandOut(items, at)
}

// reviewerLaneKickRows are the rows a kick built now hands the in-pod
// adjudicator: the first reviewerMaxPRsPerKick of its work list, the same
// rows formatReviewerWorkList prints.
func reviewerLaneKickRows() []string {
	data, err := os.ReadFile(ciFailingPath)
	if err != nil {
		return nil
	}
	rows := reviewerWorkRows(data)
	sortReviewerLaneRows(rows)
	if len(rows) > reviewerMaxPRsPerKick {
		rows = rows[:reviewerMaxPRsPerKick]
	}
	keys := make([]string, 0, len(rows))
	for _, row := range rows {
		keys = append(keys, reviewerLaneRowKey(row.Repo, row.Number))
	}
	return keys
}

// holdReviewerLaneRows withholds the rows from farm workers from now on,
// attributed to the agent whose kick handed them over. Entries older than the
// hold window are dropped here, so the record never outgrows the lane.
func holdReviewerLaneRows(keys []string, agent string, now time.Time) {
	if len(keys) == 0 {
		return
	}
	reviewerLaneInPodOffers.mu.Lock()
	defer reviewerLaneInPodOffers.mu.Unlock()
	for key, hold := range reviewerLaneInPodOffers.at {
		if now.Sub(hold.at) >= ReviewerLaneInPodHoldWindow {
			delete(reviewerLaneInPodOffers.at, key)
		}
	}
	for _, key := range keys {
		reviewerLaneInPodOffers.at[key] = reviewerLaneInPodHold{at: now, agent: agent}
	}
}

// ReviewerLaneInPodOffered reports whether a kick handed repo#number to the
// in-pod adjudicator within the hold window before now.
func ReviewerLaneInPodOffered(repo string, number int, now time.Time) bool {
	reviewerLaneInPodOffers.mu.Lock()
	defer reviewerLaneInPodOffers.mu.Unlock()
	hold, ok := reviewerLaneInPodOffers.at[reviewerLaneRowKey(repo, number)]
	return ok && now.Sub(hold.at) < ReviewerLaneInPodHoldWindow
}

// resetReviewerLaneInPodOffers clears the record (tests).
func resetReviewerLaneInPodOffers() {
	reviewerLaneInPodOffers.mu.Lock()
	defer reviewerLaneInPodOffers.mu.Unlock()
	reviewerLaneInPodOffers.at = map[string]reviewerLaneInPodHold{}
}
