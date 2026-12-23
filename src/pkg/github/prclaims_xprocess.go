package github

import (
	"encoding/json"
	"os"
	"time"
)

// claimLedgerLockWait bounds how long Save waits for the ledger's
// cross-process lock. A save takes milliseconds; a peer holding the lock
// longer is wedged, and Save then degrades to an unserialized merged write
// rather than to no write, because refusing to write would drop this pod's
// claims during every roll. flock is not dependable on NFSv3
// (hivecommons/hive#13046), so the merge is what keeps both pods' claims
// across saves that do not overlap. Without the lock, two saves that do
// overlap can still lose the earlier writer's new claims; the window is a
// few milliseconds, and the losing pod restores them on its next save.
var claimLedgerLockWait = 2 * time.Second

// claimFingerprint is the identity of one stored claim's exact contents.
func claimFingerprint(c IssueClaim) string {
	b, err := json.Marshal(c)
	if err != nil {
		return ""
	}
	return string(b)
}

// seenFingerprints maps each claim's key, spelled as stored, to its
// fingerprint.
func seenFingerprints(claims []IssueClaim) map[string]string {
	seen := make(map[string]string, len(claims))
	for _, c := range claims {
		seen[claimKey(c.Repo, c.Issue)] = claimFingerprint(c)
	}
	return seen
}

// mergeFromDiskLocked folds into memory the claims and churn history a peer
// pod persisted since this process last read or wrote the file
// (hivecommons/hive#26414). Callers hold saveMu, and the cross-process lock
// when it could be taken. Per claim key:
//
//   - A record whose contents are exactly what this process last read or
//     wrote is not news: this process's memory already accounts for it, so
//     its absence from memory is a deliberate drop (the PR closed, an
//     authoritative reconcile replaced it, Delete, a prune) and is kept.
//   - Any other record was written by a peer. With no claim of ours on the
//     key it is adopted. Against our claim from the same PR the newer
//     observation wins and the timestamps that only ever move forward (the
//     reopen void, the close-on-merge verdict, the last-open sighting) are
//     carried from both, so neither pod's webhook or sweep result is lost.
//     Against a claim from a different PR the usual rank rule decides, a
//     tie going to the newer observation.
//
// A peer's drop of a claim this process still holds is not applied; the
// ledger stays fail-closed, and this process's own next scan drops the claim
// if its PR is really gone. Churn history merges per pull request, newer
// observation first, never demoting a terminal state.
//
// A missing file adds nothing. An unreadable or torn one adds nothing either:
// the write that follows replaces it.
func (l *ClaimLedger) mergeFromDiskLocked() {
	data, err := os.ReadFile(l.path)
	if err != nil {
		if !os.IsNotExist(err) {
			l.logger.Warn("claim ledger unreadable before save; rewriting it from memory", "path", l.path, "error", err)
		}
		return
	}
	var file ledgerFile
	if err := json.Unmarshal(data, &file); err != nil {
		l.logger.Warn("claim ledger unparseable before save; rewriting it from memory", "path", l.path, "error", err)
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	for _, d := range file.Claims {
		if l.seen[claimKey(d.Repo, d.Issue)] == claimFingerprint(d) {
			continue
		}
		if !l.loadableClaim(d, now) {
			continue
		}
		l.mergePeerClaimLocked(normalizeLoadedClaim(d))
	}
	churnCutoff := now.Add(-l.churnTTL)
	for _, r := range file.History {
		if r.ObservedAt.Before(churnCutoff) {
			continue
		}
		l.mergePeerHistoryLocked(r)
	}
}

// mergePeerClaimLocked applies one claim a peer pod wrote. Callers hold l.mu.
func (l *ClaimLedger) mergePeerClaimLocked(d IssueClaim) {
	d.Repo = l.repoLocked(d.Repo)
	key := d.Key()
	cur, ok := l.claims[key]
	if !ok {
		l.insertLocked(d)
		return
	}
	if cur.PRNumber == d.PRNumber && cur.PRRepo == d.PRRepo {
		l.claims[key] = mergeSamePRClaim(cur, d)
		return
	}
	if claimRank(d) == claimRank(cur) && cur.NeverMerges == d.NeverMerges && !d.ObservedAt.After(cur.ObservedAt) {
		l.rememberDisplacedLocked(key, d, cur)
		return
	}
	l.insertLocked(d)
}

// mergeSamePRClaim combines two copies of one PR's claim on one issue: the
// newer observation is the base, and every timestamp that only moves forward
// takes the later of the two, so one pod's reopen void or close-on-merge
// verdict survives the other pod's fresher re-observation. FirstObservedAt
// takes the earlier anchor so the weak-claim window keeps aging (#4929).
func mergeSamePRClaim(a, b IssueClaim) IssueClaim {
	out, other := a, b
	if b.ObservedAt.After(a.ObservedAt) {
		out, other = b, a
	}
	if !other.FirstObservedAt.IsZero() && (out.FirstObservedAt.IsZero() || other.FirstObservedAt.Before(out.FirstObservedAt)) {
		out.FirstObservedAt = other.FirstObservedAt
	}
	out.IssueOpenAt = laterTime(out.IssueOpenAt, other.IssueOpenAt)
	out.CloseOnMergeSettledAt = laterTime(out.CloseOnMergeSettledAt, other.CloseOnMergeSettledAt)
	out.ReopenCheckedAt = laterTime(out.ReopenCheckedAt, other.ReopenCheckedAt)
	if out.MergedPR {
		out.ReopenedAt = laterTime(out.ReopenedAt, other.ReopenedAt)
	}
	return out
}

func laterTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// mergePeerHistoryLocked applies one churn record a peer pod wrote: it is
// taken when this process has none for the PR, when it is the newer
// observation, or when it records a terminal outcome this process has not
// seen yet. insertHistoryLocked then keeps a terminal state from being
// demoted. Callers hold l.mu.
func (l *ClaimLedger) mergePeerHistoryLocked(r IssuePRRecord) {
	if r.Issue <= 0 || r.Repo == "" || r.PRNumber <= 0 || r.State == "" {
		return
	}
	cur, ok := l.history[claimKey(l.repoLocked(r.Repo), r.Issue)][r.PRNumber]
	if ok && !r.ObservedAt.After(cur.ObservedAt) && !(r.terminal() && !cur.terminal()) {
		return
	}
	l.insertHistoryLocked(r)
}
