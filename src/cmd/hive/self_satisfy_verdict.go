package main

import (
	"os"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/review"
)

// selfSatisfyVerdictCacheTTL bounds how often the merge-gate self-satisfaction
// pass re-reads review-verdicts.json. The pass resolves a verdict for every
// candidate PR it lists, so an uncached read would be one file read per open
// PR per sweep. The TTL is far shorter than the pass interval and the head
// binding below means a stale snapshot can only ever refuse labels, never
// apply them to a head it did not judge.
const selfSatisfyVerdictCacheTTL = 5 * time.Second

// selfSatisfyVerdictCache holds the last artifact read for the resolver.
var selfSatisfyVerdictCache struct {
	mu        sync.Mutex
	artifact  review.Artifact
	loaded    bool
	loadedAt  time.Time
	loadError error
}

// selfSatisfyVerdictFunc is the governor.merge_gate_self_satisfy_* policy's
// view of the recorded review aggregate: the evidence the pass needs to turn
// an approving aggregate into Prow's `lgtm` and `approved`. It reads the same
// durable review-verdicts.json every merge gate reads, so a verdict that
// arrived through the external Clanker route (recorded by the same
// recordReviewVerdict path a resident verdict uses) reaches this decision
// exactly as a resident verdict does.
func selfSatisfyVerdictFunc() automerge.SelfSatisfyVerdictFunc {
	return func(repo string, number int, head, bodyDigest string) (automerge.SelfSatisfyVerdict, bool) {
		artifact, err := loadSelfSatisfyVerdictArtifact(time.Now())
		if err != nil {
			return automerge.SelfSatisfyVerdict{}, false
		}
		return selfSatisfyVerdictFor(artifact, repo, number, head, bodyDigest)
	}
}

// loadSelfSatisfyVerdictArtifact returns the artifact, re-reading it at most
// once per selfSatisfyVerdictCacheTTL. A read error is cached for the same
// window so a missing or corrupt file does not turn into one failed read per
// PR.
func loadSelfSatisfyVerdictArtifact(now time.Time) (review.Artifact, error) {
	selfSatisfyVerdictCache.mu.Lock()
	defer selfSatisfyVerdictCache.mu.Unlock()
	if selfSatisfyVerdictCache.loaded && now.Sub(selfSatisfyVerdictCache.loadedAt) < selfSatisfyVerdictCacheTTL {
		return selfSatisfyVerdictCache.artifact, selfSatisfyVerdictCache.loadError
	}
	artifact, err := review.LoadArtifact("")
	if os.IsNotExist(err) {
		// No artifact is not an error: the pass keeps its stage rule.
		artifact, err = review.Artifact{}, nil
	}
	selfSatisfyVerdictCache.artifact = artifact
	selfSatisfyVerdictCache.loadError = err
	selfSatisfyVerdictCache.loadedAt = now
	selfSatisfyVerdictCache.loaded = true
	return artifact, err
}

// selfSatisfyVerdictFor picks the aggregate for repo#number. The artifact
// keys an aggregate by repo#number@head plus body digest (review.reviewKey),
// so one head can hold several aggregates: a body or title edit without a
// push re-dispatches a review and mergeCollected appends the new key after
// the old one.
//
// RecordedAt cannot tell those apart: mergeCollected stamps every freshly
// collected item with the same time, and the superseded key's reports stay on
// disk for the retention window, so both same-head aggregates carry an
// identical RecordedAt after every collect. Selection therefore goes by the
// PR's current body digest first, the same rule Artifact.AggregateForBody
// uses. When no same-head aggregate carries that digest (an unknown digest,
// or a digestless report), the newest by FirstRecorded then RecordedAt is
// taken, and an approve never wins over a withholding aggregate for the same
// head: when the current one cannot be identified, refusing the labels is the
// safe direction.
//
// When the artifact holds only aggregates for other heads, the newest is
// returned so the pass refuses it as stale rather than falling back to the
// stage label. ok is false when the artifact holds no aggregate for the PR at
// all.
func selfSatisfyVerdictFor(artifact review.Artifact, repo string, number int, head, bodyDigest string) (automerge.SelfSatisfyVerdict, bool) {
	wantHead := strings.TrimSpace(head)
	wantBody := strings.TrimSpace(bodyDigest)
	var newest review.Aggregate
	var found bool
	var sameHead []review.Aggregate
	for _, item := range artifact.Items {
		item = item.Normalize()
		if item.Number != number || !sameVerdictRepo(item.Repo, repo) {
			continue
		}
		if wantHead != "" && review.SameHeadSHA(item.HeadSHA, wantHead) {
			if wantBody != "" && strings.TrimSpace(item.BodyDigest) == wantBody {
				return automerge.NewSelfSatisfyVerdict(item), true
			}
			sameHead = append(sameHead, item)
			continue
		}
		if !found || item.RecordedAt.After(newest.RecordedAt) {
			newest, found = item, true
		}
	}
	if len(sameHead) > 0 {
		return selfSatisfyNewestSameHead(sameHead), true
	}
	if !found {
		return automerge.SelfSatisfyVerdict{}, false
	}
	return automerge.NewSelfSatisfyVerdict(newest), true
}

// selfSatisfyNewestSameHead resolves several aggregates for one head when
// none is known to be for the PR's current body. It takes the newest by
// FirstRecorded, then RecordedAt, with a later artifact position winning a
// full tie (mergeCollected appends a new key after the old ones). If that
// pick approves while any other candidate withholds, the newest withholding
// candidate is returned instead.
func selfSatisfyNewestSameHead(items []review.Aggregate) automerge.SelfSatisfyVerdict {
	newer := func(a, b review.Aggregate) bool {
		if fa, fb := a.FirstRecorded(), b.FirstRecorded(); !fa.Equal(fb) {
			return fa.After(fb)
		}
		return !a.RecordedAt.Before(b.RecordedAt)
	}
	var pick, withhold automerge.SelfSatisfyVerdict
	var pickAgg, withholdAgg review.Aggregate
	var havePick, haveWithhold bool
	for _, item := range items {
		v := automerge.NewSelfSatisfyVerdict(item)
		if !havePick || newer(item, pickAgg) {
			pick, pickAgg, havePick = v, item, true
		}
		if !v.Approved && (!haveWithhold || newer(item, withholdAgg)) {
			withhold, withholdAgg, haveWithhold = v, item, true
		}
	}
	if pick.Approved && haveWithhold {
		return withhold
	}
	return pick
}

// sameVerdictRepo compares repo names case-insensitively, treating a bare name
// as equal to any owner/name with that name: aggregates carry GitHub's full
// name while a governed PR may carry a bare repo.
func sameVerdictRepo(a, b string) bool {
	a = strings.ToLower(strings.TrimSpace(a))
	b = strings.ToLower(strings.TrimSpace(b))
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	if _, name, ok := strings.Cut(b, "/"); ok {
		return a == name
	}
	if _, name, ok := strings.Cut(a, "/"); ok {
		return b == name
	}
	return false
}
