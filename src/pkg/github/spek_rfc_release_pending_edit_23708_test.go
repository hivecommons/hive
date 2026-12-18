package github

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/writeback"
)

// An RFC whose children are all filed but whose body still needs its
// checklist and separate directive is not settled while the write-back
// gate refuses the parent edit: once the gate allows it, the next sweep
// makes exactly that edit even though the RFC's updated_at never changed,
// and files nothing (hivecommons/hive#23708).
func TestReleaseSpekRFCs_RetriesAParentEditTheGateHeldBack(t *testing.T) {
	s := newSpekReleaseServer(t)
	s.add(spekFakeIssue{Number: spekReleaseRFC, Title: "[dashboard] RFC: Diamond", Body: diamondRFCBody(t), Labels: []string{HumanAckLabel}})
	for n, task := range map[int]string{50: "a", 51: "b", 52: "c", 53: "d"} {
		s.add(spekFakeIssue{Number: n, Title: "[spektacular] Task " + task, Body: "Build.\n\n" + spekReleaseChildMarker(task)})
	}
	s.mu.Lock()
	s.subs[spekReleaseRFC] = []int{50, 51, 52, 53}
	s.blockedBy[51] = []int64{50000}
	s.blockedBy[52] = []int64{50000}
	s.blockedBy[53] = []int64{51000, 52000}
	s.mu.Unlock()
	c := newSpekReleaseClient(t, s)
	gate := writeback.New(writeback.Config{PerRepo: map[string]writeback.RepoOverride{"o/r": {Mode: writeback.RepoModeIssuesOnly}}}, writeback.Deps{}, "")
	c.SetWritebackGate(gate)

	updated := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	sweep := func() SpekRFCReleaseResult {
		result := &ActionableResult{}
		result.Issues = IssueResultFromItems([]Issue{{Repo: "o/r", Number: spekReleaseRFC, Labels: []string{HumanAckLabel}, UpdatedAt: updated}})
		return ReleaseSpekRFCs(context.Background(), c, result, testLogger())
	}

	if res := sweep(); res.Errors != 0 || res.Filed != 0 || res.Edited != 0 {
		t.Fatalf("pass 1 (edit refused) = %+v, want nothing filed or edited", res)
	}
	s.mu.Lock()
	if s.rfcEdits != 0 {
		t.Fatalf("pass 1 edited the RFC %d times through a refusing gate", s.rfcEdits)
	}
	s.mu.Unlock()

	gate.SetConfig(writeback.Config{})
	if res := sweep(); res.Errors != 0 || res.Filed != 0 || res.Edited != 1 {
		t.Fatalf("pass 2 (edit allowed, same updated_at) = %+v, want exactly the RFC edit", res)
	}
	if res := sweep(); res.Filed != 0 || res.Edited != 0 {
		t.Fatalf("pass 3 = %+v, want nothing more", res)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rfcEdits != 1 || len(s.created) != 0 {
		t.Fatalf("RFC edits %d, created %v; want one edit and no child filed", s.rfcEdits, s.created)
	}
	if ParseBundleDirective(s.issues[spekReleaseRFC].Body) != BundleDirectiveSeparate {
		t.Fatalf("RFC is not marked separate after the allowed edit:\n%s", s.issues[spekReleaseRFC].Body)
	}
}
