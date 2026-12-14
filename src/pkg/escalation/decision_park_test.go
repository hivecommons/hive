package escalation

import "testing"

func TestNoteBlocksOnDecision(t *testing.T) {
	for _, tc := range []struct {
		name string
		note string
		want bool
	}{
		{"offers the unblocking reply", "I pushed nothing. Reply `/hive decision allow the test edit` to unblock it.", true},
		{"unblock before the command", "To unblock this, a maintainer can answer with /hive decision proceed.", true},
		{"blocked on the owner's decision", "This head is blocked on the owner's decision about the test file.", true},
		{"waiting for a maintainer decision", "Waiting for a maintainer decision before touching CI config.", true},
		{"needs a decision", "The fix needs a product decision: keep the old endpoint or drop it?", true},
		{"a person must decide", "A maintainer must decide whether the docs table may grow.", true},
		{"quotes a decision already given", "Per the owner's /hive decision I pushed the two docs edits.", false},
		{"quotes a past reply", "Following the owner's reply `/hive decision docs only`, I pushed the two docs edits.", false},
		{"quotes the reply it followed", "As your reply /hive decision asked, CI is green now.", false},
		{"quotes a decision that unblocked it", "The owner's /hive decision unblocked this; restored the test.", false},
		{"denies needing a decision", "This does not need a maintainer decision; pushing the one-line test fix.", false},
		{"no longer blocked", "No longer blocked on the owner's decision: they replied, applying it now.", false},
		{"negated clause then a real blocker", "The lint fix doesn't need a decision; the test edit is blocked on the owner's decision.", true},
		{"long offered decision", "Pushed nothing. Reply `/hive decision allow editing tests/test_check_live_endpoints_skill.py so its expected row count matches the two rows the new endpoint adds to the live endpoints table, and keep the skill's documented example in step with that table` to unblock it.", true},
		{"can't unblock without a decision", "I can't unblock this head without your /hive decision reply.", true},
		{"could not unblock without a decision", "I could not unblock it without a /hive decision allow test edit from the owner.", true},
		{"plain CI triage", "The `test` failure is a flaky shard; retriggered CI.", false},
		{"marker only", "Rebased.\n<!-- hive:note blocked on a decision -->", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := NoteBlocksOnDecision(tc.note); got != tc.want {
				t.Errorf("NoteBlocksOnDecision(%q) = %v, want %v", tc.note, got, tc.want)
			}
		})
	}
}

// A note on a PR the ledger does not track red, or on a head that has since
// moved, is not quoted.
func TestAgentNoteOnTracksTheRedHead(t *testing.T) {
	s := Load("")
	s.RecordAgentNote("o/r", 1, "scanner", "Reply `/hive decision x` to unblock it.")
	if _, ok := s.AgentNoteOn("o/r", 1, ""); ok {
		t.Fatal("note recorded for a PR the ledger never saw red")
	}
	s.ObserveRed([]Observation{{Repo: "o/r", Number: 1, HeadSHA: "aaa", Red: true}})
	s.RecordAgentNote("o/r", 1, "scanner", "Reply `/hive decision x` to unblock it.")
	n, ok := s.AgentNoteOn("o/r", 1, "aaa")
	if !ok || !n.DecisionBlocked || n.Agent != "scanner" {
		t.Fatalf("AgentNoteOn(aaa) = %+v, %v; want the scanner's decision-blocked note", n, ok)
	}
	s.ObserveRed([]Observation{{Repo: "o/r", Number: 1, HeadSHA: "bbb", Red: true}})
	if _, ok := s.AgentNoteOn("o/r", 1, "bbb"); ok {
		t.Error("a note on the old head is quoted for the new one")
	}
}

// The relay carries the repo as the agent typed it; the ledger keys on the
// API's spelling. A case-only difference must still mark the tracked head.
func TestRecordAgentNoteRepoCaseMismatch(t *testing.T) {
	s := Load("")
	s.ObserveRed([]Observation{{Repo: "Danathar/goodreads-mcp", Number: 513, HeadSHA: "aaa", Red: true}})
	s.RecordAgentNote("danathar/goodreads-mcp", 513, "scanner", "Reply `/hive decision x` to unblock it.")
	n, ok := s.AgentNoteOn("Danathar/goodreads-mcp", 513, "aaa")
	if !ok || !n.DecisionBlocked {
		t.Fatalf("AgentNoteOn = %+v, %v; want the decision-blocked note recorded despite the repo case", n, ok)
	}
}
