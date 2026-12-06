package main

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var maintainerMergeTestStart = time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)

type maintainerMergeSent struct{ title, message string }

func maintainerMergeTestRow() maintainerMergeWaiting {
	return maintainerMergeWaiting{
		Number: 24983, Repo: "kubestellar/console", Title: "fix nightly", HeadSHA: "abc1234",
		Reason: "contributor-lane policy refuses the merge relay for @contrib's PR: contributor-lane:claim-tier-untrusted (author tier \"none\", require_tiers trusted)",
	}
}

func TestMaintainerMergeSLARaisesOnceWithinSLA(t *testing.T) {
	store := loadMaintainerMergeSLAStore("")
	var sent []maintainerMergeSent
	send := func(title, message string) { sent = append(sent, maintainerMergeSent{title, message}) }
	rows := []maintainerMergeWaiting{maintainerMergeTestRow()}

	for _, at := range []time.Duration{0, time.Hour, maintainerMergeEscalateAfter - time.Minute} {
		runMaintainerMergeSLA(rows, store, send, maintainerMergeTestStart.Add(at), nil)
	}
	if len(sent) != 0 {
		t.Fatalf("raised before %s: %+v", maintainerMergeEscalateAfter, sent)
	}
	runMaintainerMergeSLA(rows, store, send, maintainerMergeTestStart.Add(maintainerMergeEscalateAfter), nil)
	if len(sent) != 1 {
		t.Fatalf("want one raise at %s, got %d", maintainerMergeEscalateAfter, len(sent))
	}
	if maintainerMergeEscalateAfter >= maintainerMergeSLA {
		t.Fatalf("raise at %s does not land inside the %s SLA", maintainerMergeEscalateAfter, maintainerMergeSLA)
	}
	for _, want := range []string{"kubestellar/console#24983", "claim-tier-untrusted", "/hive decision approve"} {
		if !strings.Contains(sent[0].message, want) {
			t.Errorf("message missing %q: %s", want, sent[0].message)
		}
	}
	// A new head does not re-raise: the author's trust is still the blocker.
	rows[0].HeadSHA = "def5678"
	runMaintainerMergeSLA(rows, store, send, maintainerMergeTestStart.Add(maintainerMergeSLA), nil)
	if len(sent) != 1 {
		t.Fatalf("raised again on a later tick: %d raises", len(sent))
	}
}

func TestMaintainerMergeSLAClockSurvivesRestartAndShortAbsence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "maintainer-merge-sla.json")
	rows := []maintainerMergeWaiting{maintainerMergeTestRow()}
	runMaintainerMergeSLA(rows, loadMaintainerMergeSLAStore(path), nil, maintainerMergeTestStart, nil)

	store := loadMaintainerMergeSLAStore(path)
	// One tick off the list (a pending head) must not restart the clock.
	runMaintainerMergeSLA(nil, store, nil, maintainerMergeTestStart.Add(2*time.Hour), nil)
	var sent int
	runMaintainerMergeSLA(rows, store, func(string, string) { sent++ }, maintainerMergeTestStart.Add(maintainerMergeEscalateAfter), nil)
	if sent != 1 {
		t.Fatalf("want the wait to survive a restart and a short absence, got %d raises", sent)
	}
}

func TestMaintainerMergeSLAForgetsPRThatLeftTheList(t *testing.T) {
	store := loadMaintainerMergeSLAStore("")
	rows := []maintainerMergeWaiting{maintainerMergeTestRow()}
	runMaintainerMergeSLA(rows, store, nil, maintainerMergeTestStart, nil)
	gone := maintainerMergeTestStart.Add(maintainerMergeForgetAfter + time.Hour)
	runMaintainerMergeSLA(nil, store, nil, gone, nil)
	var sent int
	runMaintainerMergeSLA(rows, store, func(string, string) { sent++ }, gone.Add(time.Hour), nil)
	if sent != 0 {
		t.Fatalf("a PR that left the list restarted its wait yet was raised: %d", sent)
	}
}

func TestReadNeedsMaintainerMerge(t *testing.T) {
	path := filepath.Join(t.TempDir(), "merge-eligible.json")
	body := `{"merge_eligible":[],"needs_maintainer_merge":[{"number":7,"repo":"o/r","title":"t","head_sha":"s","reason":"why"}]}`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	got := readNeedsMaintainerMerge(path)
	if len(got) != 1 || got[0].Number != 7 || got[0].Repo != "o/r" || got[0].Reason != "why" {
		t.Fatalf("got %+v", got)
	}
	if readNeedsMaintainerMerge(filepath.Join(t.TempDir(), "missing.json")) != nil {
		t.Fatal("missing file should yield nil")
	}
}

func TestMaintainerMergeSLARaiseLogIsNotAWarning(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	store := loadMaintainerMergeSLAStore("")
	rows := []maintainerMergeWaiting{maintainerMergeTestRow()}
	runMaintainerMergeSLA(rows, store, nil, maintainerMergeTestStart, logger)
	runMaintainerMergeSLA(rows, store, nil, maintainerMergeTestStart.Add(maintainerMergeEscalateAfter), logger)
	out := buf.String()
	if !strings.Contains(out, "raised to a person") {
		t.Fatalf("raise was not logged: %q", out)
	}
	if strings.Contains(out, "level=WARN") || strings.Contains(out, "level=ERROR") {
		t.Fatalf("expected policy outcome logged above info, which trips the self-report: %q", out)
	}
}
