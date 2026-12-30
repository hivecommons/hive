package scheduler

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"strconv"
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
//   - a row a kick DELIVERED to the in-pod adjudicator handed it is withheld
//     from the farm for ReviewerLaneInPodHoldWindow (ReviewerLaneInPodOffered,
//     noted by NoteReviewerLaneKickDelivered — on delivery, not on the kick's
//     message being written, hivecommons/hive#28782).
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

// noteReviewerLaneInPodOffer records the rows a kick handed the in-pod
// adjudicator: the first reviewerMaxPRsPerKick of its work list, the same
// rows formatReviewerWorkList prints. It runs when a kick is DELIVERED
// (NoteReviewerLaneKickDelivered), never while the kick's message is being
// written. A delivered stand-down records nothing (see
// isReviewerLaneStandDownMessage). Entries older than the hold window are
// dropped here, so the record never outgrows the lane.
func noteReviewerLaneInPodOffer(message string, now time.Time) {
	keys := reviewerLaneKickRowKeys(message)
	if len(keys) == 0 {
		// A delivered stand-down handed the adjudicator nothing, so it holds
		// nothing — even when the work file has grown rows since the message
		// was built.
		if isReviewerLaneStandDownMessage(message) {
			return
		}
		// A kick whose work list cannot be read back (an operator template
		// that reshapes it): fall back to the file's current top rows.
		data, err := os.ReadFile(ciFailingPath)
		if err != nil {
			return
		}
		rows := reviewerWorkRows(data)
		sortReviewerLaneRows(rows)
		if len(rows) > reviewerMaxPRsPerKick {
			rows = rows[:reviewerMaxPRsPerKick]
		}
		for _, row := range rows {
			keys = append(keys, reviewerLaneRowKey(row.Repo, row.Number))
		}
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

var reviewerLaneKickRowLine = regexp.MustCompile(`^  (\S+/\S+)#(\d+) — `)

// reviewerLaneKickRowKeys returns the rows a delivered lane kick's own work
// list names, so the hold covers what the adjudicator was handed and not what
// the work file says by the time the kick lands (it is rewritten every eval
// pass, and delivery can wait up to inputPromptTimeout). It reads the section
// that opens at the "ESCALATED PRs AWAITING ADJUDICATION" line and ends at the
// first blank line.
func reviewerLaneKickRowKeys(message string) []string {
	var keys []string
	inList := false
	for _, line := range strings.Split(message, "\n") {
		switch {
		case !inList:
			inList = strings.HasPrefix(line, "ESCALATED PRs AWAITING ADJUDICATION")
		case strings.TrimSpace(line) == "":
			return keys
		default:
			if m := reviewerLaneKickRowLine.FindStringSubmatch(line); m != nil {
				if n, err := strconv.Atoi(m[2]); err == nil {
					keys = append(keys, reviewerLaneRowKey(m[1], n))
				}
			}
		}
	}
	return keys
}

// isReviewerLaneKickMessage reports whether message is the lane's own kick: an
// optional "[agent:<name>]" line, then the marker as the first line of the
// body. Anchored, not a substring match, because a review kick to the same
// agent embeds an untrusted PR title that could repeat the marker.
func isReviewerLaneKickMessage(message string) bool {
	body := message
	if strings.HasPrefix(body, "[agent:") {
		_, rest, ok := strings.Cut(body, "\n")
		if !ok {
			return false
		}
		body = rest
	}
	return strings.HasPrefix(body, reviewerLaneKickMarker)
}

// reviewerLaneStandDownPhrase is the sentence both compiled-in stand-down
// renderings carry (reviewer_lane.go: the dormant-below-ACMM notice and the
// empty-lane "(none)" notice). The work contract never contains it.
const reviewerLaneStandDownPhrase = "stand down this kick"

// isReviewerLaneStandDownMessage reports whether message is one of the lane's
// stand-down renderings. Matched case-insensitively: the dormant notice opens
// a sentence with it ("… close any PR. Stand down this kick.") and the
// empty-lane one runs it mid-sentence ("Nothing to adjudicate — stand down
// this kick."). A delivered stand-down holds nothing even when the work file
// was rewritten between build and delivery (hivecommons/hive#28782): falling
// back to the file's current rows there would withhold rows the adjudicator
// was told NOT to work.
func isReviewerLaneStandDownMessage(message string) bool {
	return strings.Contains(strings.ToLower(message), reviewerLaneStandDownPhrase)
}

// IsReviewerLaneKickMessage is isReviewerLaneKickMessage for callers outside
// this package: delivery paths that render an agent's full kick prompt
// outside kick dispatch (the release-feed watcher) use it to tell the lane's
// own contract from every other prompt the same agent receives, so they never
// hand the in-pod adjudicator escalated rows where no delivery — and so no
// in-pod hold — would be recorded (hivecommons/hive#28782).
func IsReviewerLaneKickMessage(message string) bool {
	return isReviewerLaneKickMessage(message)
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

// NoteReviewerLaneKickDelivered records the in-pod adjudicator's hold for a
// kick that was DELIVERED to agentName carrying message: the rows that kick's
// work list hands the in-pod adjudicator are its own for
// ReviewerLaneInPodHoldWindow, so a farm adjudicator is not offered them
// meanwhile.
//
// The hold is recorded here, on delivery, and not while the kick's message is
// being written (hivecommons/hive#28782): a kick can still be dropped after
// its message is built — deferred when the agent is busy or got another kick
// in the same delivery pass, withheld by a provider backoff, or failed
// outright — and a kick nobody received holds rows nobody is working, which
// kept them from every adjudicator for the whole window.
//
// The held rows are the ones message's work list names, not a fresh read of
// the work file. message must be the lane's own kick (its body opens with
// reviewerLaneKickMarker, matched anchored) for an agent that routes to the reviewer lane: the
// in-pod adjudicator also receives review kicks (#28781), which reach the
// same agent with a different prompt and hand the lane nothing. A kick whose
// lane went dormant or idle before delivery records nothing, and so does a
// delivered stand-down even when the lane refilled before the kick landed
// (isReviewerLaneStandDownMessage).
func (s *Scheduler) NoteReviewerLaneKickDelivered(agentName, message string, now time.Time) {
	if !isReviewerLaneKickMessage(message) || !s.routesToReviewerLane(agentName) {
		return
	}
	if _, _, idleReason := s.reviewerLaneGate(); idleReason != "" {
		return
	}
	noteReviewerLaneInPodOffer(message, now)
}
