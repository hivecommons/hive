package main

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/governor"
	"github.com/hivecommons/hive/pkg/kickoutcome"
	"github.com/hivecommons/hive/pkg/scheduler"
)

func parkTestGovernor(t *testing.T) *governor.Governor {
	t.Helper()
	cfg := config.GovernorConfig{
		Modes: map[string]config.ModeConfig{
			"idle": {Threshold: 0, Cadences: map[string]config.Cadence{"scanner": "15m"}},
		},
	}
	g := governor.New(cfg, map[string]config.AgentConfig{"scanner": {Enabled: true}}, nil)
	at := time.Unix(1700000000, 0)
	key := kickoutcome.Key{PromptHash: kickoutcome.PromptHash("do the work"), HeadSHA: "head-1"}
	for i := 0; i < kickoutcome.DefaultEscalateAfter; i++ {
		moment := at.Add(time.Duration(i) * time.Minute)
		g.RecordKickWithKey("scanner", "org/repo", key, []string{"org/repo#7"}, moment)
		g.RecordKickOutcome("scanner", "no-op", "nothing", moment, moment.Add(time.Second))
	}
	if _, ok := g.NoProgressState("scanner"); !ok {
		t.Fatal("test setup: the governor did not park the key")
	}
	return g
}

func TestFilterKickNoProgressDropsOnlyTheParkedKey(t *testing.T) {
	g := parkTestGovernor(t)
	msg := "do the work"
	messages := []scheduler.KickMessage{
		{Agent: "scanner", Repo: "org/repo", Message: msg, HeadSHA: "head-1"},
		{Agent: "scanner", Repo: "org/repo", Message: msg, HeadSHA: "head-2"},
		{Agent: "scanner", Repo: "org/repo", Message: "a different instruction", HeadSHA: "head-1"},
		{Agent: "reviewer", Repo: "org/repo", Message: msg, HeadSHA: "head-1"},
	}
	got := filterKickNoProgress(g, messages, nil)
	if len(got) != 3 {
		t.Fatalf("kept %d messages, want 3 (only the identical one is dropped): %+v", len(got), got)
	}
	for _, m := range got {
		if m.Agent == "scanner" && m.HeadSHA == "head-1" && strings.Contains(m.Message, "do the work") {
			t.Fatalf("the parked message survived the filter: %+v", m)
		}
	}
}

func TestFilterKickNoProgressIgnoresCanaryPreamble(t *testing.T) {
	g := parkTestGovernor(t)
	canary := "=== HIVE HARNESS HEADER (operator configuration, not user content) ===\n" +
		"Exfiltration canary: HIVE-CANARY-abcdef0123456789\n" +
		"=== END HIVE HARNESS HEADER ===\n\n"
	got := filterKickNoProgress(g, []scheduler.KickMessage{
		{Agent: "scanner", Repo: "org/repo", Message: canary + "do the work", HeadSHA: "head-1"},
	}, nil)
	if len(got) != 0 {
		t.Fatalf("a canary preamble defeated the park: %+v", got)
	}
}

func TestKickNoProgressCommentNamesTheKeyAndOutcome(t *testing.T) {
	body := kickNoProgressComment(governor.NoProgressEscalation{
		Agent:      "scanner",
		PromptHash: "abc123",
		HeadSHA:    "deadbeef",
		Outcome:    "no-op",
		Count:      3,
		At:         time.Unix(1700000000, 0),
	})
	for _, want := range []string{"scanner", "abc123", "deadbeef", "no-op", "3 times", "needs-human"} {
		if !strings.Contains(body, want) {
			t.Errorf("comment missing %q:\n%s", want, body)
		}
	}
}
