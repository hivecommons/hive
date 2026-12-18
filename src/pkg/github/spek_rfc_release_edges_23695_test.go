package github

import "testing"

func spekReleaseChildMarker(task string) string {
	return "<!-- spek:publish name=diamond artifact_id=hive/spec/diamond target=github task=" + task + " -->"
}

// A family whose children were all filed and linked, but whose b<-a edge
// was never written (the pass stopped, or the write failed), gets exactly
// that edge on the next sweep: no issue is filed, no other edge is posted,
// and a later sweep writes nothing (hivecommons/hive#23695).
func TestReleaseSpekRFCs_RepairsAMissingEdgeOfAFiledChild(t *testing.T) {
	s := newSpekReleaseServer(t)
	s.add(spekFakeIssue{Number: spekReleaseRFC, Title: "[dashboard] RFC: Diamond", Body: diamondRFCBody(t), Labels: []string{HumanAckLabel}})
	for n, task := range map[int]string{50: "a", 51: "b", 52: "c", 53: "d"} {
		s.add(spekFakeIssue{Number: n, Title: "[spektacular] Task " + task, Body: "Build.\n\n" + spekReleaseChildMarker(task)})
	}
	s.mu.Lock()
	s.subs[spekReleaseRFC] = []int{50, 51, 52, 53}
	s.blockedBy[52] = []int64{50000}
	s.blockedBy[53] = []int64{51000, 52000}
	s.mu.Unlock()
	c := newSpekReleaseClient(t, s)

	res := runSpekRelease(t, c, HumanAckLabel)
	if res.Errors != 0 || res.Filed != 0 {
		t.Fatalf("result = %+v, want nothing filed and no errors", res)
	}
	s.mu.Lock()
	if len(s.created) != 0 || s.blockedByPosts != 1 {
		t.Fatalf("created %v, blocked-by posts %d; want no issue and exactly one edge", s.created, s.blockedByPosts)
	}
	if got := s.blockedBy[51]; len(got) != 1 || got[0] != 50000 {
		t.Fatalf("b blocked by %v, want a (id 50000)", got)
	}
	if len(s.blockedBy[52]) != 1 || len(s.blockedBy[53]) != 2 {
		t.Fatalf("existing edges changed: c %v, d %v", s.blockedBy[52], s.blockedBy[53])
	}
	s.mu.Unlock()

	if again := runSpekRelease(t, c, HumanAckLabel); again.Errors != 0 || again.Filed != 0 {
		t.Fatalf("rerun = %+v, want nothing to do", again)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.created) != 0 || s.blockedByPosts != 1 {
		t.Fatalf("rerun wrote: created %v, blocked-by posts %d", s.created, s.blockedByPosts)
	}
}

// An edge write that fails once leaves the RFC unsettled; the next sweep
// links the edge on the same child and files the rest, with every edge
// posted exactly once (hivecommons/hive#23695).
func TestReleaseSpekRFCs_RecoversAnEdgeThatFailedOnce(t *testing.T) {
	s := newSpekReleaseServer(t)
	s.add(spekFakeIssue{Number: spekReleaseRFC, Title: "[dashboard] RFC: Diamond", Body: diamondRFCBody(t), Labels: []string{HumanAckLabel}})
	s.failBlockedBy = 1
	c := newSpekReleaseClient(t, s)

	if res := runSpekRelease(t, c, HumanAckLabel); res.Errors != 1 {
		t.Fatalf("first pass = %+v, want the failed edge reported as an error", res)
	}
	s.mu.Lock()
	firstPass := len(s.created)
	s.mu.Unlock()

	if res := runSpekRelease(t, c, HumanAckLabel); res.Errors != 0 {
		t.Fatalf("second pass = %+v, want it to recover", res)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.created) != 4 {
		t.Fatalf("created %v, want each task filed once (first pass filed %d)", s.created, firstPass)
	}
	byTask := map[string]int{}
	for _, n := range s.created {
		byTask[s.taskOf(n)] = n
	}
	id := func(task string) int64 { return s.issues[byTask[task]].ID }
	for task, want := range map[string][]int64{"b": {id("a")}, "c": {id("a")}, "d": {id("b"), id("c")}} {
		got := s.blockedBy[byTask[task]]
		if len(got) != len(want) {
			t.Fatalf("task %s blocked by %v, want %v", task, got, want)
		}
		for _, w := range want {
			found := false
			for _, g := range got {
				found = found || g == w
			}
			if !found {
				t.Fatalf("task %s blocked by %v, want %v", task, got, want)
			}
		}
	}
	if s.blockedByPosts != 4 {
		t.Fatalf("blocked-by posts = %d, want 4 (one per edge)", s.blockedByPosts)
	}
}
