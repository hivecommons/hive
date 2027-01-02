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
//     ReviewerLaneInPodHoldWindow (ReviewerLaneInPodOffered).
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

var reviewerLaneInPodOffers = struct {
	mu sync.Mutex
	at map[string]time.Time
}{at: map[string]time.Time{}}

// RecordReviewerLaneKick starts the hold on the rows msg handed the in-pod
// adjudicator. The caller calls it once the kick was delivered: a kick that was
// deferred, withheld or failed holds nothing (hivecommons/hive#28782). A kick
// that is not a lane kick, a review kick to the same agent among them, holds
// nothing either. The items that ask a person are held the same way, and their
// hand-out is counted on the your-turn lane's track record
// (reviewer_lane_yourturn.go) — one adjudicator at a time, wherever it runs.
func RecordReviewerLaneKick(msg KickMessage, deliveredAt time.Time) {
	holdReviewerLaneRows(msg.reviewerLaneRows, deliveredAt)
	holdReviewerLaneYourTurn(msg.reviewerLaneYourTurnItems, deliveredAt)
}

// ReleaseReviewerLaneKick ends the in-pod holds for the rows a kick carried
// when a provider gate withholds that kick before native delivery. The direct
// adjudicator role-work lane may then claim them instead of waiting out the
// hold window during a native-provider outage (hivecommons/hive#29504).
// Delivery history is left intact; only the mutual-exclusion hold is released.
func ReleaseReviewerLaneKick(msg KickMessage) {
	keys := append([]string(nil), msg.reviewerLaneRows...)
	for _, item := range msg.reviewerLaneYourTurnItems {
		keys = append(keys, reviewerLaneRowKey(item.Repo, item.Number))
	}
	reviewerLaneInPodOffers.mu.Lock()
	defer reviewerLaneInPodOffers.mu.Unlock()
	for _, key := range keys {
		delete(reviewerLaneInPodOffers.at, key)
	}
}

// holdReviewerLaneYourTurn withholds the items that ask a person from farm
// workers and counts the hand-out on the your-turn lane's track record.
// Scheduled kicks reach it through RecordReviewerLaneKick once delivered; a
// kick started by hand, which reports no delivery, holds at once. Both hand
// it the same slice the kick's message listed, read once per kick build.
func holdReviewerLaneYourTurn(items []ReviewerLaneYourTurnItem, at time.Time) {
	keys := make([]string, 0, len(items))
	for _, it := range items {
		keys = append(keys, reviewerLaneRowKey(it.Repo, it.Number))
	}
	holdReviewerLaneRows(keys, at)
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

// holdReviewerLaneRows withholds the rows from farm workers from now on.
// Entries older than the hold window are dropped here, so the record never
// outgrows the lane.
func holdReviewerLaneRows(keys []string, now time.Time) {
	if len(keys) == 0 {
		return
	}
	reviewerLaneInPodOffers.mu.Lock()
	defer reviewerLaneInPodOffers.mu.Unlock()
	for key, at := range reviewerLaneInPodOffers.at {
		if now.Sub(at) >= ReviewerLaneInPodHoldWindow {
			delete(reviewerLaneInPodOffers.at, key)
		}
	}
	for _, key := range keys {
		reviewerLaneInPodOffers.at[key] = now
	}
}

// ReviewerLaneInPodOffered reports whether a kick handed repo#number to the
// in-pod adjudicator within the hold window before now.
func ReviewerLaneInPodOffered(repo string, number int, now time.Time) bool {
	reviewerLaneInPodOffers.mu.Lock()
	defer reviewerLaneInPodOffers.mu.Unlock()
	at, ok := reviewerLaneInPodOffers.at[reviewerLaneRowKey(repo, number)]
	return ok && now.Sub(at) < ReviewerLaneInPodHoldWindow
}

// resetReviewerLaneInPodOffers clears the record (tests).
func resetReviewerLaneInPodOffers() {
	reviewerLaneInPodOffers.mu.Lock()
	defer reviewerLaneInPodOffers.mu.Unlock()
	reviewerLaneInPodOffers.at = map[string]time.Time{}
}
