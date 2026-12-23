package dashboard

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// The reviewer lane's claim path (hivecommons/hive#26188).
//
// A claim used to rebuild the whole review queue to answer a question about
// one pull request: every claim of a fleet waited for a rebuild that took
// seconds on a busy board, while the claim client gives up after five. A
// claim now builds the ONE entry it asks about, from the same inputs a full
// rebuild reads (the last enumeration, the verdict artifact, the dispatch
// state, the stage store), so its answer is the listing's answer for that
// head and is never older than the files on disk. The two state files are
// parsed once per change, not once per claim.

// laneClaimWireTime is the instant a claim time is serialised as for a
// worker: UTC, so RFC 3339 renders it with a Z suffix. The farm scripts parse
// it with jq's fromdateiso8601, which accepts only that form; a local offset
// read as an expired claim and sent every worker to rows already held.
func laneClaimWireTime(t time.Time) time.Time {
	return t.UTC()
}

// MarshalJSON writes every claim time in UTC (laneClaimWireTime), wherever a
// claim is serialised: a claim answer, a held refusal, the durable ledger.
func (c clankerLaneClaim) MarshalJSON() ([]byte, error) {
	type wire clankerLaneClaim
	out := wire(c)
	out.ClaimedAt = laneClaimWireTime(out.ClaimedAt)
	out.ExpiresAt = laneClaimWireTime(out.ExpiresAt)
	out.RenewedAt = laneClaimWireTime(out.RenewedAt)
	return json.Marshal(out)
}

// liveClaimForRoleItem returns role's live claim on the item under any
// spelling of its repository (short or qualified), so a caller that has not
// resolved the canonical spelling yet still finds the holder.
func (st *clankerLaneClaimStore) liveClaimForRoleItem(role, repo string, number int) (clankerLaneClaim, bool) {
	if st == nil || number <= 0 {
		return clankerLaneClaim{}, false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.refreshIfChangedLocked()
	st.pruneLocked(st.now())
	wantRole := normalizeAgentRole(role)
	want := normalizeClankerLaneRepo(repo)
	for _, claim := range st.claims {
		if claim.Number != number || claim.Role != wantRole {
			continue
		}
		if laneRepoMatches(claim.Repo, want) || laneRepoMatches(want, normalizeClankerLaneRepo(claim.Repo)) {
			return claim, true
		}
	}
	return clankerLaneClaim{}, false
}

// reviewLaneForeignHolder reports the live claim another holder has on a
// review-queue item. Only the review-queue lane is answered here: its claim
// take refuses a held item with nothing else to decide, while a fixing lane's
// take also consults the fix queue under the fixer exclusion lock.
func (s *Server) reviewLaneForeignHolder(kind clankerLaneKind, role, repo string, number int, holder string) (clankerLaneClaim, bool) {
	if s == nil || kind != clankerLaneReviewQueue {
		return clankerLaneClaim{}, false
	}
	claim, held := s.clankerLaneClaims().liveClaimForRoleItem(role, repo, number)
	if !held || strings.EqualFold(claim.Holder, holder) {
		return clankerLaneClaim{}, false
	}
	return claim, true
}

// reviewStateMemo remembers the last parse of one review state file, keyed on
// the file's identity (path, inode, size, modification time). The writers
// replace these files by rename, so a new version is a new file and is read
// again; an unchanged file is not parsed twice.
type reviewStateMemo[T any] struct {
	mu   sync.Mutex
	path string
	info os.FileInfo
	val  T
}

// load returns read(path)'s value, from the memo when the file is the one
// last parsed. A file that cannot be stat'ed is not memoised: read decides
// what a missing or unreadable file means, exactly as an unmemoised caller's
// read does. The value is shared between callers and must not be modified.
func (m *reviewStateMemo[T]) load(path string, read func() (T, error)) (T, error) {
	info, err := os.Stat(path)
	if err != nil {
		return read()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.info != nil && m.path == path && os.SameFile(m.info, info) &&
		m.info.Size() == info.Size() && m.info.ModTime().Equal(info.ModTime()) {
		return m.val, nil
	}
	val, err := read()
	if err != nil {
		var zero T
		return zero, err
	}
	// info was taken before the read: a file replaced while it was being
	// read no longer matches, and the next caller reads it again.
	m.path, m.info, m.val = path, info, val
	return val, nil
}

var (
	reviewArtifactMemo reviewStateMemo[review.Artifact]
	reviewDispatchMemo reviewStateMemo[review.DispatchState]
)

// reviewQueueState reads the verdict artifact and the dispatch state for a
// review queue build: a missing file is an empty state, any other failure is
// an error the caller reports. With shared set the two files are parsed once
// per change and the parsed value is shared between callers, which must only
// read it: the worker routes (the reviewer lane's listing and its claim) ask
// that way, because a fleet calls them in the same second. Every other
// caller gets its own parse.
func reviewQueueState(shared bool) (review.Artifact, review.DispatchState, error) {
	loadArtifact := func() (review.Artifact, error) { return review.LoadArtifact("") }
	loadDispatch := func() (review.DispatchState, error) { return review.LoadDispatchState("") }
	var artifact review.Artifact
	var dispatch review.DispatchState
	var err error
	if shared {
		artifact, err = reviewArtifactMemo.load(review.ReviewVerdictsPath, loadArtifact)
	} else {
		artifact, err = loadArtifact()
	}
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return review.Artifact{}, review.DispatchState{}, errors.New("review verdicts unreadable: " + err.Error())
		}
		artifact = review.Artifact{}
	}
	if shared {
		dispatch, err = reviewDispatchMemo.load(review.ReviewDispatchStatePath, loadDispatch)
	} else {
		dispatch, err = loadDispatch()
	}
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return review.Artifact{}, review.DispatchState{}, errors.New("review dispatch state unreadable: " + err.Error())
		}
		dispatch = review.DispatchState{}
	}
	return artifact, dispatch, nil
}

// reviewQueueEntryFor builds the review queue entry for one pull request, or
// reports that the last enumeration does not hold it. The entry is what a
// full rebuild would produce for that pull request, except its Position (a
// rank among the others) and the superseded annotation, neither of which the
// lane's admission reads.
func (s *Server) reviewQueueEntryFor(repo string, number int, now time.Time) (ghpkg.ReviewQueueEntry, bool, error) {
	artifact, dispatch, err := reviewQueueState(true)
	if err != nil {
		return ghpkg.ReviewQueueEntry{}, false, err
	}
	opts := s.reviewQueueOptions(now, artifact, dispatch)
	actionable := s.lastActionableForPRModels()
	want := normalizeClankerLaneRepo(repo)
	match := func(prs []ghpkg.PullRequest) []ghpkg.PullRequest {
		var out []ghpkg.PullRequest
		for _, pr := range prs {
			if pr.Number == number && laneRepoMatches(ghpkg.ReviewQueueFullRepo(pr.Repo, opts.Org), want) {
				out = append(out, pr)
			}
		}
		return out
	}
	// The enumeration's other fields (the red-main facts the entry reads)
	// are carried as they are; only the pull request lists are narrowed.
	one := *actionable
	one.PRs.Items = match(actionable.PRs.Items)
	one.PRs.Held = match(actionable.PRs.Held)
	queue := ghpkg.ReviewQueueFromActionable(&one, opts)
	if len(queue) == 0 {
		return ghpkg.ReviewQueueEntry{}, false, nil
	}
	return queue[0], true, nil
}
