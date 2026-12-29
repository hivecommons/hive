package dashboard

import "testing"

// A runtime refresh says what each listed agent does now. It lists no other
// agent and changes no setting (hivecommons/hive#27873).
func TestBroadcastAgentRuntimeChangesOnlyWhatRuns(t *testing.T) {
	s := newTestServer()
	s.BroadcastAgentRuntime(&AgentStatusPayload{Agents: []FrontendAgent{{Name: "scanner"}}}, false)
	if s.status != nil {
		t.Fatal("a runtime refresh made up a status")
	}
	base := minimalPayload()
	base.Agents = []FrontendAgent{
		{Name: "reviewer", State: "stopped", Starting: true, Emoji: "new"},
		{Name: "added", State: "stopped"},
	}
	s.UpdateStatus(base)
	held := s.status
	payload := &AgentStatusPayload{Agents: []FrontendAgent{
		{Name: "reviewer", State: "running", Busy: "working", Emoji: "old"},
		{Name: "removed", State: "running"},
	}}
	for _, immediate := range []bool{false, true} {
		s.BroadcastAgentRuntime(payload, immediate)
	}
	got := s.status.Agents
	if len(got) != 2 || got[0].Name != "reviewer" || got[1].Name != "added" {
		t.Fatalf("agents = %+v, want the two the status listed", got)
	}
	if got[0].State != "running" || got[0].Starting || got[0].Busy != "working" || got[0].Emoji != "new" {
		t.Fatalf("reviewer = %+v, want it running with its published settings", got[0])
	}
	if held.Agents[0].State != "stopped" {
		t.Fatal("a status already handed to a reader was changed in place")
	}
}

// The digest is built after the status is published, so it joins the status
// that is served.
func TestSetAdvisoryDigestReachesTheServedStatus(t *testing.T) {
	s := newTestServer()
	s.UpdateStatus(minimalPayload())
	before := s.status
	s.SetAdvisoryDigest("digest")
	if s.status.AdvisoryDigest != "digest" {
		t.Fatalf("served digest = %v", s.status.AdvisoryDigest)
	}
	if before.AdvisoryDigest != nil {
		t.Fatal("a status already handed to a reader was changed in place")
	}
}
