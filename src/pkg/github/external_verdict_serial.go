package github

import (
	"context"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/review"
)

// How external verdict submissions are serialised (hivecommons/hive#26188).
//
// One process-wide mutex used to be held from the duplicate check through the
// record, across every forge read and write and several scans of the report
// directory. A reviewer farm delivers five perspective verdicts per review,
// so every worker's delivery queued behind every other worker's, and any that
// waited past the client's timeout was retried from the start.
//
// What has to be serial is much narrower: two submissions for the SAME pull
// request head must not both pass the duplicate check, both post and both
// record, and the "does this submission complete the head's coverage"
// question must see the previous perspective's file. So the lock is keyed on
// the head (repo#number@head). Submissions for different heads never wait on
// each other. The pull request read and the CI read happen before the lock is
// taken at all, and the rate limit is its own short in-memory section
// (externalVerdictLimiter) whose reservation is handed back when the
// submission records nothing.

const (
	// externalVerdictReadTimeout bounds each forge read on the verdict path
	// (the pull request, its checks). A read that takes longer fails the
	// same way a failed read does.
	externalVerdictReadTimeout = 8 * time.Second
	// externalVerdictPostTimeout bounds the post of the comment-only review.
	externalVerdictPostTimeout = 10 * time.Second
	// externalVerdictRecordTimeout bounds the record and its follow-through
	// (the verdict files, the evidence bundle), which read the forge too.
	externalVerdictRecordTimeout = 15 * time.Second
	// externalVerdictHeadWait is how long a submission waits for another
	// submission on the same head before it is answered "overloaded" with a
	// Retry-After, instead of holding the connection until the client's own
	// timeout cuts it.
	externalVerdictHeadWait = 5 * time.Second
	// externalVerdictOverloadRetryAfter is the wait an overloaded answer
	// names: long enough for the submission ahead to finish its post.
	externalVerdictOverloadRetryAfter = 3 * time.Second
)

// externalVerdictHeadKey is the unit of serialisation: one pull request head.
func externalVerdictHeadKey(repo string, number int, head string) string {
	return externalVerdictPRKey(repo, number) + "@" + strings.ToLower(strings.TrimSpace(head))
}

// externalVerdictKeyedLock is one mutex per key, created on first use and
// dropped when its last holder or waiter leaves, so the map holds only the
// heads being submitted right now.
type externalVerdictKeyedLock struct {
	mu    sync.Mutex
	locks map[string]*externalVerdictKeyLock
}

type externalVerdictKeyLock struct {
	// held carries one token while the key is locked.
	held chan struct{}
	// users counts the holder and every waiter.
	users int
}

// acquire locks key, waiting at most wait and no longer than ctx. It returns
// the unlock, or false when the wait ran out; nothing is held then.
func (l *externalVerdictKeyedLock) acquire(ctx context.Context, key string, wait time.Duration) (func(), bool) {
	l.mu.Lock()
	if l.locks == nil {
		l.locks = map[string]*externalVerdictKeyLock{}
	}
	lock, ok := l.locks[key]
	if !ok {
		lock = &externalVerdictKeyLock{held: make(chan struct{}, 1)}
		l.locks[key] = lock
	}
	lock.users++
	l.mu.Unlock()

	leave := func() {
		l.mu.Lock()
		lock.users--
		if lock.users == 0 {
			delete(l.locks, key)
		}
		l.mu.Unlock()
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case lock.held <- struct{}{}:
		return func() {
			<-lock.held
			leave()
		}, true
	case <-timer.C:
	case <-ctx.Done():
	}
	leave()
	return nil, false
}

// waiting reports how many submissions hold or wait for key. Tests use it to
// know a second submission has queued behind the first without sleeping.
func (l *externalVerdictKeyedLock) waiting(key string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	if lock, ok := l.locks[key]; ok {
		return lock.users
	}
	return 0
}

// reserveN is admitN that can be undone: it returns a release that hands the
// admissions back. A submission that is admitted and then records nothing (a
// failed post, a refusal found after admission, a failed record) releases its
// reservation, so the retry is not charged for the attempt that left nothing
// behind, and a run of forge failures cannot spend the hour's budget.
// release is nil when the submission was refused, and is safe to call twice.
func (l *externalVerdictLimiter) reserveN(login, prKey string, now time.Time, need int,
	reviewerLimit int, reviewerWindow time.Duration,
	prLimit int, prWindow time.Duration) (reason string, retryAfter time.Duration, release func(), ok bool) {
	reason, retryAfter, ok = l.admitN(login, prKey, now, need, reviewerLimit, reviewerWindow, prLimit, prWindow)
	if !ok {
		return reason, retryAfter, nil, false
	}
	if l == nil {
		return "", 0, func() {}, true
	}
	var once sync.Once
	return "", 0, func() {
		once.Do(func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.reviewer[login] = dropExternalVerdictTimes(l.reviewer[login], now, need)
			l.pr[prKey] = dropExternalVerdictTimes(l.pr[prKey], now, need)
		})
	}, true
}

// dropExternalVerdictTimes removes up to n admissions recorded at exactly at,
// newest first, leaving every other admission in order.
func dropExternalVerdictTimes(times []time.Time, at time.Time, n int) []time.Time {
	for i := len(times) - 1; i >= 0 && n > 0; i-- {
		if times[i].Equal(at) {
			times = append(times[:i], times[i+1:]...)
			n--
		}
	}
	return times
}

// externalVerdictReportFiles names the report files on disk for one pull
// request, sorted. It reads names only: os.ReadDir stats every entry on a
// volume that does not report file types, and the report directory holds the
// reports of every pull request the hive has reviewed, so each scan cost one
// stat per historical report while the submission lock was held.
func externalVerdictReportFiles(dir, repo string, number int) []string {
	return externalVerdictReportNames(externalVerdictDirNames(dir), repo, number)
}

func externalVerdictDirNames(dir string) []string {
	f, err := os.Open(review.ReportDir(dir))
	if err != nil {
		return nil
	}
	defer f.Close()
	// A partial listing is still used: names read before an error are real.
	names, _ := f.Readdirnames(-1)
	return names
}

// externalVerdictReportNames keeps the names that belong to one pull request,
// sorted. names is not modified.
func externalVerdictReportNames(names []string, repo string, number int) []string {
	prefix := strings.ToLower(review.ReportFilePrefix(repo, number))
	var kept []string
	for _, name := range names {
		if strings.HasPrefix(strings.ToLower(name), prefix) && strings.HasSuffix(name, review.ReviewReportFileSuffix) {
			kept = append(kept, name)
		}
	}
	sort.Strings(kept)
	return kept
}

// externalVerdictBounded derives the context one step of the verdict path
// runs under: at most d, and cut short by the caller only while cancel is
// true. The steps after admission pass false: once the hive has posted or
// recorded for a submission, a client that hung up must not turn that into a
// posted-but-unrecorded review its retry then posts a second time.
func externalVerdictBounded(ctx context.Context, d time.Duration, cancel bool) (context.Context, context.CancelFunc) {
	if !cancel {
		ctx = context.WithoutCancel(ctx)
	}
	return context.WithTimeout(ctx, d)
}

// HoldExternalVerdictHeadForTest takes the submission lock for one pull
// request head, as a submission that is still posting holds it, and returns
// the release. It exists so a test outside this package can drive the
// overloaded answer; nothing in the hive calls it.
func (c *Client) HoldExternalVerdictHeadForTest(repo string, number int, head string) func() {
	state := c.externalVerdictState()
	if state == nil {
		return func() {}
	}
	unlock, ok := state.submitLocks.acquire(context.Background(), externalVerdictHeadKey(repo, number, head), externalVerdictHeadWait)
	if !ok {
		return func() {}
	}
	return unlock
}
