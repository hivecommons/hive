package contributorqueue

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/hivecommons/hive/pkg/hivelitequeue"
)

// fakeSpoke is a hive-lite spoke reduced to its pool and its leases: Claim
// offers the oldest unleased pooled item, as hive-lite does, and a lease is
// what keeps both a contributor and hive-lite's own workers off an item.
type fakeSpoke struct {
	mu     sync.Mutex
	pool   []Ref          // pooled items, longest-waiting first
	leases map[string]Ref // task ID → item
	holder map[string]string
	next   int
	// log is every relay call, "<op> <task|ref> <detail>".
	log  []string
	fail map[string]error
}

func newSpoke(pool ...Ref) *fakeSpoke {
	return &fakeSpoke{pool: pool, leases: map[string]Ref{}, holder: map[string]string{}, fail: map[string]error{}}
}

func (f *fakeSpoke) leased(ref Ref) bool {
	for _, r := range f.leases {
		if r == ref {
			return true
		}
	}
	return false
}

// take leases the oldest unleased item to who and returns it.
func (f *fakeSpoke) take(who string) (string, Ref, bool) {
	for _, r := range f.pool {
		if !f.leased(r) {
			f.next++
			id := fmt.Sprintf("t%d", f.next)
			f.leases[id], f.holder[id] = r, who
			return id, r, true
		}
	}
	return "", Ref{}, false
}

// worker is one of hive-lite's own workers asking for work.
func (f *fakeSpoke) worker() (Ref, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, r, ok := f.take("hive-lite-worker")
	return r, ok
}

func (f *fakeSpoke) Claim(_ context.Context, want hivelitequeue.Ref) (*hivelitequeue.Lease, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.fail["claim"]; err != nil {
		return nil, err
	}
	id, r, ok := f.take("contributor")
	if !ok {
		return nil, &hivelitequeue.ErrNoWork{Reason: "no_matching_work"}
	}
	got := hivelitequeue.Ref{Repo: r.Repo, Number: r.Number}
	if got != want {
		delete(f.leases, id)
		f.log = append(f.log, "decline "+got.String())
		return nil, &hivelitequeue.ErrNotOffered{Wanted: want, Offered: got}
	}
	f.log = append(f.log, "claim "+id)
	return &hivelitequeue.Lease{TaskID: id, TaskGen: 1, Ref: got, Spoke: "school"}, nil
}

// resume handles one call on an existing lease. end ends the lease; drop
// also takes the item out of the pool, as an adopted PR or a needs-human
// park does.
func (f *fakeSpoke) resume(op string, lease *hivelitequeue.Lease, detail string, end, drop bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.fail[op]; err != nil {
		return err
	}
	r, ok := f.leases[lease.TaskID]
	if !ok {
		return &hivelitequeue.ErrLeaseLost{TaskID: lease.TaskID, Reason: "expired"}
	}
	f.log = append(f.log, strings.TrimSpace(op+" "+lease.TaskID+" "+detail))
	if end {
		delete(f.leases, lease.TaskID)
	}
	if drop {
		kept := f.pool[:0]
		for _, p := range f.pool {
			if p != r {
				kept = append(kept, p)
			}
		}
		f.pool = kept
	}
	return nil
}

func (f *fakeSpoke) Heartbeat(_ context.Context, l *hivelitequeue.Lease, note string) error {
	return f.resume("heartbeat", l, note, false, false)
}
func (f *fakeSpoke) Submit(_ context.Context, l *hivelitequeue.Lease, prURL, _ string) error {
	return f.resume("submit", l, prURL, true, true)
}
func (f *fakeSpoke) Release(_ context.Context, l *hivelitequeue.Lease, reason string, _ bool) error {
	return f.resume("release", l, reason, true, false)
}
func (f *fakeSpoke) Fail(_ context.Context, l *hivelitequeue.Lease, kind, _ string) error {
	return f.resume("fail", l, kind, true, true)
}

// expire ends every lease, as hive-lite does after ClaimTTL without progress.
func (f *fakeSpoke) expire() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.leases = map[string]Ref{}
}

func (f *fakeSpoke) logged(prefix string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, l := range f.log {
		if strings.HasPrefix(l, prefix) {
			return true
		}
	}
	return false
}

func spokeService(st *fakeStore, sp *fakeSpoke) *Service {
	s, _ := newService(st, Options{HiveLite: func(Agent, string) (HiveLiteSpoke, error) { return sp, nil }})
	return s
}

func TestSpokeClaimTakesTheLeaseAndKeepsThePoolLabel(t *testing.T) {
	st := newStore(actionable(1), actionable(2))
	sp := newSpoke(Ref{repo, 1}, Ref{repo, 2})
	s := spokeService(st, sp)
	ref := Ref{repo, 1}

	c := mustClaim(t, s, muse, ref)
	if c.Spoke != "school" || c.LeaseTaskID == "" {
		t.Fatalf("claim = %+v, want a school lease", c)
	}
	if !hasLabel(st.labels(ref), HiveLiteActionableLabel) {
		t.Errorf("labels = %v: a spoke claim must leave %s alone", st.labels(ref), HiveLiteActionableLabel)
	}
	if Stage(st.labels(ref)) != StageClaimed {
		t.Errorf("stage = %s", Stage(st.labels(ref)))
	}
	// hive-lite's own worker is kept off #1 by the lease, and gets #2.
	if got, ok := sp.worker(); !ok || got != (Ref{repo, 2}) {
		t.Errorf("worker took %v %v, want %s#2", got, ok, repo)
	}
	// With the pool now fully leased, nothing is left for a worker.
	if got, ok := sp.worker(); ok {
		t.Errorf("worker took %v while every item is leased", got)
	}
}

func TestSpokeClaimRefusedByHiveLiteWritesNothing(t *testing.T) {
	st := newStore(actionable(1), actionable(2))
	sp := newSpoke(Ref{repo, 2}, Ref{repo, 1}) // #2 has waited longest
	s := spokeService(st, sp)
	ctx := context.Background()

	if _, err := s.Claim(ctx, muse, Ref{repo, 1}, 0); !errors.As(err, new(*hivelitequeue.ErrNotOffered)) {
		t.Fatalf("claim err = %v, want *ErrNotOffered", err)
	}
	if st.commentCount() != 0 || Stage(st.labels(Ref{repo, 1})) != StageActionable {
		t.Errorf("a refused lease wrote to the issue: comments=%d labels=%v", st.commentCount(), st.labels(Ref{repo, 1}))
	}
	if !sp.logged("decline") {
		t.Error("the unwanted offer was not declined")
	}
	if _, err := s.Claim(ctx, muse, Ref{repo, 2}, 0); err != nil {
		t.Fatalf("claiming the offered item: %v", err)
	}
}

func TestSpokeClaimReleasesTheLeaseWhenTheClaimFails(t *testing.T) {
	st := newStore(actionable(1))
	sp := newSpoke(Ref{repo, 1})
	s := spokeService(st, sp)
	st.fail["create"] = errors.New("boom")

	if _, err := s.Claim(context.Background(), muse, Ref{repo, 1}, 0); err == nil {
		t.Fatal("claim succeeded with a failing ledger write")
	}
	if !sp.logged("release") {
		t.Error("the lease was not given back")
	}
	if got, ok := sp.worker(); !ok || got != (Ref{repo, 1}) {
		t.Errorf("worker took %v %v: the item should be back in the pool", got, ok)
	}
}

func TestSpokeListTasksShowsOnlyWhatTheSpokeLeases(t *testing.T) {
	notPooled := actionable(2)
	notPooled.Labels = []string{StageActionable, ApprovedDirectionLabel}
	assigned := actionable(3)
	assigned.Assignees = []string{"someone"}
	st := newStore(actionable(1), notPooled, assigned)
	s := spokeService(st, newSpoke(Ref{repo, 1}))

	tasks, err := s.ListTasks(context.Background(), muse, repo, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].Number != 1 {
		t.Fatalf("tasks = %+v, want only #1", tasks)
	}
	if _, err := s.Claim(context.Background(), muse, Ref{repo, 2}, 0); !errors.As(err, new(*ErrSpokeExcluded)) {
		t.Errorf("claim of an unpooled item err = %v, want *ErrSpokeExcluded", err)
	}
}

func TestSpokeRoundTripHeartbeatSubmitRelease(t *testing.T) {
	st := newStore(actionable(1), actionable(2))
	sp := newSpoke(Ref{repo, 1}, Ref{repo, 2})
	s := spokeService(st, sp)
	ctx := context.Background()
	url := "https://github.com/" + repo + "/pull/9"
	st.prs[url] = PullRequest{Repo: repo, Number: 9, URL: url, Body: "Fixes #1", State: "open", Author: "hanthor"}

	mustClaim(t, s, muse, Ref{repo, 1})
	if _, err := s.Heartbeat(ctx, muse, Ref{repo, 1}, "working", ""); err != nil {
		t.Fatal(err)
	}
	if !sp.logged("heartbeat t1 working") {
		t.Errorf("heartbeat not relayed: %v", sp.log)
	}
	sub, err := s.Submit(ctx, muse, Ref{repo, 1}, url, "done", "")
	if err != nil {
		t.Fatal(err)
	}
	if sub.HiveLiteSpoke != "school" || !sp.logged("submit t1 "+url) {
		t.Errorf("submission %+v; log %v: the PR must be reported to hive-lite", sub, sp.log)
	}
	if Stage(st.labels(Ref{repo, 1})) != StageCoveredByPR {
		t.Errorf("stage = %v", st.labels(Ref{repo, 1}))
	}

	mustClaim(t, s, muse, Ref{repo, 2})
	if err := s.Release(ctx, muse, Ref{repo, 2}, "not for me"); err != nil {
		t.Fatal(err)
	}
	if !sp.logged("release t2 not for me") {
		t.Errorf("release not relayed: %v", sp.log)
	}
	if !hasLabel(st.labels(Ref{repo, 2}), HiveLiteActionableLabel) || Stage(st.labels(Ref{repo, 2})) != StageActionable {
		t.Errorf("labels after release = %v", st.labels(Ref{repo, 2}))
	}
}

func TestSpokeSubmitRetryDoesNotReportTwice(t *testing.T) {
	st := newStore(actionable(1))
	sp := newSpoke(Ref{repo, 1})
	s := spokeService(st, sp)
	ctx := context.Background()
	url := "https://github.com/" + repo + "/pull/9"
	st.prs[url] = PullRequest{Repo: repo, Number: 9, URL: url, Body: "Fixes #1", State: "open"}

	mustClaim(t, s, muse, Ref{repo, 1})
	st.fail["add"] = errors.New("boom")
	if _, err := s.Submit(ctx, muse, Ref{repo, 1}, url, "", ""); err == nil {
		t.Fatal("submit succeeded with a failing label write")
	}
	delete(st.fail, "add")
	if _, err := s.Heartbeat(ctx, muse, Ref{repo, 1}, "", ""); err != nil {
		t.Fatalf("heartbeat after the PR was reported: %v", err)
	}
	if _, err := s.Submit(ctx, muse, Ref{repo, 1}, url, "", ""); err != nil {
		t.Fatalf("submit retry: %v", err)
	}
	if Stage(st.labels(Ref{repo, 1})) != StageCoveredByPR {
		t.Errorf("stage = %v", st.labels(Ref{repo, 1}))
	}
}

func TestSpokeLostLeaseEndsTheClaim(t *testing.T) {
	st := newStore(actionable(1))
	sp := newSpoke(Ref{repo, 1})
	s := spokeService(st, sp)
	ctx := context.Background()
	ref := Ref{repo, 1}

	mustClaim(t, s, muse, ref)
	sp.expire()
	if _, err := s.Heartbeat(ctx, muse, ref, "", ""); !errors.As(err, new(*hivelitequeue.ErrLeaseLost)) {
		t.Fatalf("heartbeat err = %v, want *ErrLeaseLost", err)
	}
	if Stage(st.labels(ref)) != StageActionable || hasLabel(st.labels(ref), ClaimedByLabel) {
		t.Errorf("labels = %v: a claim without its lease must end", st.labels(ref))
	}
	if len(s.WhoAmI(muse).Claims) != 0 {
		t.Error("the claim outlived its lease")
	}
}

func TestSpokeClaimRebuiltAfterRestartHasNoLease(t *testing.T) {
	st := newStore(actionable(1))
	sp := newSpoke(Ref{repo, 1})
	ref := Ref{repo, 1}
	mustClaim(t, spokeService(st, sp), muse, ref)

	restarted := spokeService(st, sp)
	if _, err := restarted.Heartbeat(context.Background(), muse, ref, "", ""); !errors.As(err, new(*hivelitequeue.ErrLeaseLost)) {
		t.Fatalf("heartbeat err = %v, want *ErrLeaseLost", err)
	}
	if Stage(st.labels(ref)) != StageActionable {
		t.Errorf("labels = %v", st.labels(ref))
	}
}

func TestSpokeBlockedReportsToTheLease(t *testing.T) {
	st := newStore(actionable(1), actionable(2))
	sp := newSpoke(Ref{repo, 1}, Ref{repo, 2})
	s := spokeService(st, sp)
	ctx := context.Background()

	mustClaim(t, s, muse, Ref{repo, 1})
	if err := s.ReportBlocked(ctx, muse, Ref{repo, 1}, ReasonNeedsDecision, true, "which API?"); err != nil {
		t.Fatal(err)
	}
	if !sp.logged("fail t1 " + ReasonNeedsDecision) {
		t.Errorf("park not relayed as task_failed: %v", sp.log)
	}
	mustClaim(t, s, muse, Ref{repo, 2})
	if err := s.ReportBlocked(ctx, muse, Ref{repo, 2}, ReasonInfra, false, ""); err != nil {
		t.Fatal(err)
	}
	if !sp.logged("release t2 " + ReasonInfra) {
		t.Errorf("non-human block not relayed as a release: %v", sp.log)
	}
}

func TestSpokeResolverErrorRefusesTheRepo(t *testing.T) {
	st := newStore(actionable(1))
	noToken := errors.New("no school registration for hanthor/muse")
	s, _ := newService(st, Options{HiveLite: func(Agent, string) (HiveLiteSpoke, error) { return nil, noToken }})
	if _, err := s.Claim(context.Background(), muse, Ref{repo, 1}, 0); !errors.Is(err, noToken) {
		t.Fatalf("claim err = %v", err)
	}
	if _, err := s.ListTasks(context.Background(), muse, repo, 0); !errors.Is(err, noToken) {
		t.Fatalf("list err = %v", err)
	}
	if st.commentCount() != 0 {
		t.Error("a refused repository was written to")
	}
}
