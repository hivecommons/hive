package contributorqueue

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"

	"github.com/hivecommons/hive/pkg/hivelitequeue"
)

// fakeHiveLite is a hive-lite spoke reduced to its lease store: one holder
// per item, whether a relay contributor or one of hive-lite's own workers.
type fakeHiveLite struct {
	mu     sync.Mutex
	held   map[hivelitequeue.Ref]string // item -> task id
	nextID int
	// offer, when set, is the item hive-lite hands out instead of the one
	// asked for (its longest-waiting item).
	offer      *hivelitequeue.Ref
	heartbeats []string
	submitted  []string
	released   []string
	failed     []string
}

func newFakeHiveLite() *fakeHiveLite {
	return &fakeHiveLite{held: map[hivelitequeue.Ref]string{}}
}

func (h *fakeHiveLite) Claim(_ context.Context, want hivelitequeue.Ref) (*hivelitequeue.Lease, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.offer != nil && *h.offer != want {
		return nil, &hivelitequeue.ErrNotOffered{Wanted: want, Offered: *h.offer}
	}
	if _, ok := h.held[want]; ok {
		return nil, &hivelitequeue.ErrNoWork{Reason: "no_matching_work"}
	}
	h.nextID++
	id := fmt.Sprintf("task-%d", h.nextID)
	h.held[want] = id
	return &hivelitequeue.Lease{TaskID: id, Ref: want}, nil
}

// workerTake is one of hive-lite's own workers picking the item up: it
// succeeds only when no lease stands on it.
func (h *fakeHiveLite) workerTake(ref Ref) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := hivelitequeue.Ref{Repo: ref.Repo, Number: ref.Number}
	if _, ok := h.held[r]; ok {
		return false
	}
	h.held[r] = "worker"
	return true
}

func (h *fakeHiveLite) holds(l *hivelitequeue.Lease) bool {
	return l != nil && h.held[l.Ref] == l.TaskID
}

func (h *fakeHiveLite) end(l *hivelitequeue.Lease) error {
	if !h.holds(l) {
		return &hivelitequeue.ErrLeaseLost{TaskID: l.TaskID, Reason: "expired"}
	}
	delete(h.held, l.Ref)
	return nil
}

func (h *fakeHiveLite) Heartbeat(_ context.Context, l *hivelitequeue.Lease, note string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.holds(l) {
		return &hivelitequeue.ErrLeaseLost{TaskID: l.TaskID, Reason: "expired"}
	}
	h.heartbeats = append(h.heartbeats, l.Ref.String())
	return nil
}

func (h *fakeHiveLite) Submit(_ context.Context, l *hivelitequeue.Lease, prURL, _ string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.end(l); err != nil {
		return err
	}
	h.submitted = append(h.submitted, prURL)
	return nil
}

func (h *fakeHiveLite) Release(_ context.Context, l *hivelitequeue.Lease, _ string, _ bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.end(l); err != nil {
		return err
	}
	h.released = append(h.released, l.Ref.String())
	return nil
}

func (h *fakeHiveLite) Fail(_ context.Context, l *hivelitequeue.Lease, kind, _ string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.end(l); err != nil {
		return err
	}
	h.failed = append(h.failed, l.Ref.String()+":"+kind)
	return nil
}

func spokeService(st *fakeStore, hl *fakeHiveLite) *Service {
	s, _ := newService(st, Options{HiveLite: func(_ Agent, r string) LeaseClient {
		if r == repo {
			return hl
		}
		return nil
	}})
	return s
}

// TestSpokeToolsGoThroughTheHiveLiteLease is hivecommons/hive#25290: on a
// hive-lite spoke every tool must use hive-lite's lease, so a contributor
// claim and a hive-lite worker never hold the same item, the pool label is
// never removed, and a submitted PR is reported for adoption.
func TestSpokeToolsGoThroughTheHiveLiteLease(t *testing.T) {
	ctx := context.Background()
	unpooled := actionable(3)
	unpooled.Labels = []string{StageActionable, ApprovedDirectionLabel}
	st := newStore(actionable(1), actionable(2), unpooled, actionable(4))
	hl := newFakeHiveLite()
	s := spokeService(st, hl)
	a, b, d := Ref{repo, 1}, Ref{repo, 2}, Ref{repo, 4}

	// list_tasks offers only what hive-lite would lease.
	tasks, err := s.ListTasks(ctx, muse, repo, 0)
	if err != nil {
		t.Fatal(err)
	}
	var nums []int
	for _, task := range tasks {
		nums = append(nums, task.Number)
	}
	if want := []int{1, 2, 4}; !reflect.DeepEqual(nums, want) {
		t.Fatalf("spoke tasks = %v, want %v (#3 is outside hive-lite's pool)", nums, want)
	}

	// claim_task takes the lease and leaves the pool label on.
	mustClaim(t, s, muse, a)
	if hl.workerTake(a) {
		t.Fatal("a hive-lite worker took an item a contributor claim holds")
	}
	if !hasLabel(st.labels(a), HiveLiteActionableLabel) {
		t.Errorf("claim removed %s on a spoke: %v", HiveLiteActionableLabel, st.labels(a))
	}

	// heartbeat extends the lease.
	if _, err := s.Heartbeat(ctx, muse, a, "working", ""); err != nil {
		t.Fatal(err)
	}
	if len(hl.heartbeats) != 1 {
		t.Errorf("lease heartbeats = %v", hl.heartbeats)
	}

	// submit_work reports the PR to hive-lite.
	url := "https://github.com/" + repo + "/pull/9"
	st.prs[url] = PullRequest{Repo: repo, Number: 9, URL: url, Body: "Fixes #1", State: "open", Author: "hanthor"}
	if _, err := s.Submit(ctx, muse, a, url, "", ""); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(hl.submitted, []string{url}) {
		t.Errorf("reported PRs = %v, want %v", hl.submitted, url)
	}

	// release_task gives the lease back, so hive-lite may offer it again.
	mustClaim(t, s, muse, b)
	if err := s.Release(ctx, muse, b, "wrong item"); err != nil {
		t.Fatal(err)
	}
	if len(hl.released) != 1 || !hl.workerTake(b) {
		t.Errorf("release did not free the lease: released=%v", hl.released)
	}

	// A claim hive-lite will not lease writes nothing on the issue.
	before := st.commentCount()
	if _, err := s.Claim(ctx, muse, b, 0); !errors.As(err, new(*hivelitequeue.ErrNoWork)) {
		t.Fatalf("claim on a worker-held item err = %v", err)
	}
	hl.offer = &hivelitequeue.Ref{Repo: repo, Number: 1}
	if _, err := s.Claim(ctx, muse, d, 0); !errors.As(err, new(*hivelitequeue.ErrNotOffered)) {
		t.Fatalf("claim on an item hive-lite did not offer err = %v", err)
	}
	hl.offer = nil
	if st.commentCount() != before || Stage(st.labels(d)) != StageActionable {
		t.Errorf("a refused lease still wrote: comments %d -> %d, labels %v", before, st.commentCount(), st.labels(d))
	}

	// A claim that fails after taking the lease gives it back.
	st.fail["create"] = errors.New("create failed")
	if _, err := s.Claim(ctx, muse, d, 0); err == nil {
		t.Fatal("claim with a failing ledger write succeeded")
	}
	delete(st.fail, "create")
	if !hl.workerTake(d) {
		t.Error("a failed claim kept hive-lite's lease")
	}
}
