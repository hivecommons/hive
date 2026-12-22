package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// Drain mode on the issue relay (hivecommons/hive#26131): while the hold is
// active a producing agent may not file a NEW issue, and nothing else changes.
func TestProducerDrainIssueAuthz(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	until := now.Add(2 * time.Hour)
	cfg := &config.Config{Agents: map[string]config.AgentConfig{
		"quality":    {Role: "quality", Enabled: true},
		"scanner":    {Role: "scanner", Enabled: true},
		"librarian":  {Role: "librarian", Enabled: true, QueueEffect: config.QueueEffectProduces},
		"brainstorm": {Role: "brainstorm", Enabled: true, QueueEffect: config.QueueEffectProduces},
		"guide":      {Role: "guide", Enabled: true},
		"operations": {Role: "operations", Enabled: true},
		"architect":  {Role: "architect", Enabled: true},
	}}
	innerCalls := 0
	innerErr := error(nil)
	authz := bindProducerDrainIssueAuthz(func(string, int, string) error {
		innerCalls++
		return innerErr
	}, func() *config.Config { return cfg }, func() time.Time { return now })

	// Drain mode off: everything the inner authorizer admits is admitted.
	if err := authz("quality", 0, "issue"); err != nil {
		t.Fatalf("drain off: producer issue refused: %v", err)
	}

	cfg.Governor.ProducerHold = config.ProducerHoldConfig{Engaged: true, Until: &until}
	err := authz("quality", 0, "issue")
	if err == nil {
		t.Fatal("drain on: a producing agent filed a new issue")
	}
	for _, want := range []string{producerDrainIssueRefusal, "Drain mode", until.Format(time.RFC3339), `"quality"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q does not name %q", err, want)
		}
	}
	// The kind is matched the way the watcher normalises it.
	if err := authz("quality", 0, " Issue "); err == nil {
		t.Error("drain on: a differently spelled issue kind slipped past")
	}
	// A configured queue_effect counts exactly like a built-in one.
	if err := authz("librarian", 0, "issue"); err == nil {
		t.Error("drain on: an agent configured queue_effect produces filed a new issue")
	}
	// Work on what already exists is untouched, for producers too.
	for _, kind := range []string{"comment", "claim", "close", "label", "request_review", "edit_pr"} {
		if err := authz("quality", 0, kind); err != nil {
			t.Errorf("drain on: producer %s refused: %v", kind, err)
		}
	}
	// guide, operations and architect are producers and are held.
	for _, held := range []string{"guide", "operations", "architect"} {
		if err := authz(held, 0, "issue"); err == nil {
			t.Errorf("drain on: producer %s filed a new issue", held)
		}
	}
	// brainstorm is exempt, even when it is configured as a producer.
	if err := authz("brainstorm", 0, "issue"); err != nil {
		t.Errorf("drain on: exempt brainstorm issue refused: %v", err)
	}
	// The exempt list is configuration: replace it and brainstorm is held.
	cfg.Governor.DrainExemptRoles = &[]string{"librarian"}
	if err := authz("brainstorm", 0, "issue"); err == nil {
		t.Error("drain on: brainstorm off the configured exempt list filed a new issue")
	}
	if err := authz("librarian", 0, "issue"); err != nil {
		t.Errorf("drain on: configured-exempt librarian refused: %v", err)
	}
	cfg.Governor.DrainExemptRoles = nil
	// Drainers keep filing: follow-ups are part of emptying the backlog.
	if err := authz("scanner", 0, "issue"); err != nil {
		t.Errorf("drain on: drainer issue refused: %v", err)
	}

	// The deadline passes; no reconcile has cleared Engaged.
	now = until
	if err := authz("quality", 0, "issue"); err != nil {
		t.Errorf("after the deadline: producer issue refused: %v", err)
	}

	// An unbounded hold refuses and says so.
	now = until.Add(-time.Hour)
	cfg.Governor.ProducerHold.Until = nil
	if err := authz("quality", 0, "issue"); err == nil || !strings.Contains(err.Error(), "until it is turned off") {
		t.Errorf("unbounded hold = %v, want a refusal that says it has no deadline", err)
	}

	// The inner refusal wins and Drain mode is not consulted for it.
	innerErr = errors.New("unknown agent")
	if err := authz("quality", 0, "issue"); err == nil || err.Error() != "unknown agent" {
		t.Errorf("inner refusal = %v, want it returned unchanged", err)
	}
	if innerCalls == 0 {
		t.Fatal("the inner authorizer was never called")
	}

	// No config, or no config source: fall back to the inner answer.
	innerErr = nil
	for name, fn := range map[string]func() *config.Config{"nil config": func() *config.Config { return nil }, "nil source": nil} {
		open := bindProducerDrainIssueAuthz(func(string, int, string) error { return nil }, fn, func() time.Time { return now })
		if err := open("quality", 0, "issue"); err != nil {
			t.Errorf("%s: refused %v", name, err)
		}
	}
}
