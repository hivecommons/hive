package tui

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"sync"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/hivecommons/hive/pkg/hivectl"
	"github.com/hivecommons/hive/pkg/tui/panes"
)

// relayFake stands in for the relay launcher, contribute-stop and the PID
// record, so the overlay's relay controls are exercised without a container.
type relayFake struct {
	mu      sync.Mutex
	running map[string]bool
	started []string
	stopped []string
	checks  int
	refusal *hivectl.AdmissionCheck
}

func withRelays(t *testing.T, h *hivesHarness, backends ...string) *relayFake {
	t.Helper()
	f := &relayFake{running: map[string]bool{}}
	h.model.hivesEnv.checkedBackends = func() ([]string, error) { return backends, nil }
	h.model.hivesEnv.relayRunning = func(_ context.Context, name string) (bool, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.running[strings.ToLower(name)], nil
	}
	h.model.hivesEnv.checkAdmission = func(context.Context, string, string, string, string, string) (hivectl.AdmissionCheck, error) {
		f.checks++
		if f.refusal != nil {
			return *f.refusal, nil
		}
		return hivectl.AdmissionCheck{Allowed: true}, nil
	}
	h.model.hivesEnv.startRelay = func(name string) (relayLaunch, error) {
		f.mu.Lock()
		f.started = append(f.started, name)
		f.running[strings.ToLower(name)] = true
		f.mu.Unlock()
		// The launcher returns at once; the PID record above says running.
		return relayLaunch{log: "relay-launch.log", wait: func() error { return nil }}, nil
	}
	h.model.hivesEnv.stopRelay = func(_ context.Context, name string) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.stopped = append(f.stopped, name)
		f.running[strings.ToLower(name)] = false
		return nil
	}
	h.model.hivesEnv.watchRelay = func(string) (*exec.Cmd, error) { return nil, errors.New("no watch in tests") }
	return f
}

func typeText(h *hivesHarness, t *testing.T, s string) {
	for _, r := range s {
		h.send(t, key(string(r)))
	}
}

func seededWithRelay() *hivectl.ProfileSet {
	set := seededHives()
	set.Profiles[0].Relays = []hivectl.Relay{{Name: "acme-opus", Backend: "claude", Model: "claude-opus-4-6", Effort: "high"}}
	return set
}

func TestHivesAddRelayFormValidatesAndSaves(t *testing.T) {
	h := newHivesHarness(t, seededHives())
	f := withRelays(t, h, "claude", "codex")
	h.run(t, h.send(t, hivesKey))

	h.send(t, key("n"))
	if !h.model.hives.Typing() {
		t.Fatal("n did not open the relay form")
	}
	// Name rules: the instance-name rules refuse a space before anything is written.
	typeText(h, t, "bad name")
	h.send(t, tea.KeyMsg{Type: tea.KeyTab})
	h.send(t, tea.KeyMsg{Type: tea.KeyTab})
	typeText(h, t, "gpt-5")
	if cmd := h.send(t, tea.KeyMsg{Type: tea.KeyEnter}); cmd != nil {
		t.Fatal("a relay with an invalid name was submitted")
	}
	if !strings.Contains(h.view(), "letters,") {
		t.Errorf("invalid name not explained:\n%s", h.view())
	}
	// Backend rules: only a backend that passed contribute-check.
	h.send(t, tea.KeyMsg{Type: tea.KeyShiftTab}) // back to backend
	h.send(t, tea.KeyMsg{Type: tea.KeyShiftTab}) // back to name
	for range "bad name" {
		h.send(t, tea.KeyMsg{Type: tea.KeyBackspace})
	}
	typeText(h, t, "acme-codex")
	h.send(t, tea.KeyMsg{Type: tea.KeyTab}) // backend, prefilled claude
	for range "claude" {
		h.send(t, tea.KeyMsg{Type: tea.KeyBackspace})
	}
	typeText(h, t, "gemini")
	if cmd := h.send(t, tea.KeyMsg{Type: tea.KeyEnter}); cmd != nil {
		t.Fatal("an unchecked backend was submitted")
	}
	if !(strings.Contains(h.view(), "preflight") && strings.Contains(h.view(), "gemini")) {
		t.Errorf("unchecked backend not explained:\n%s", h.view())
	}
	// Model is required.
	for range "gemini" {
		h.send(t, tea.KeyMsg{Type: tea.KeyBackspace})
	}
	typeText(h, t, "codex")
	h.send(t, tea.KeyMsg{Type: tea.KeyTab}) // model
	for range "gpt-5" {
		h.send(t, tea.KeyMsg{Type: tea.KeyBackspace})
	}
	if cmd := h.send(t, tea.KeyMsg{Type: tea.KeyEnter}); cmd != nil {
		t.Fatal("a relay without a model was submitted")
	}
	typeText(h, t, "gpt-5")
	h.send(t, tea.KeyMsg{Type: tea.KeyTab})
	typeText(h, t, "high")
	h.send(t, tea.KeyMsg{Type: tea.KeyTab}) // quota reserve
	typeText(h, t, "20")
	h.send(t, tea.KeyMsg{Type: tea.KeyTab}) // short reserve
	typeText(h, t, "10")
	h.send(t, tea.KeyMsg{Type: tea.KeyTab}) // weekly reserve
	typeText(h, t, "0")
	h.run(t, h.send(t, tea.KeyMsg{Type: tea.KeyEnter}))

	if f.checks != 1 {
		t.Errorf("the hive's model rules were asked %d times, want 1", f.checks)
	}
	hive, relay := h.profiles(t).FindRelay("acme-codex")
	if relay == nil || hive.Name != "acme" || relay.Backend != "codex" || relay.Model != "gpt-5" || relay.Effort != "high" {
		t.Fatalf("saved relay = %+v on %+v", relay, hive)
	}
	wantReserve := hivectl.QuotaReserve{MinRemainingPct: "20", ShortMinRemainingPct: "10", WeeklyMinRemainingPct: "0"}
	if relay.QuotaReserve != wantReserve {
		t.Errorf("saved quota reserve = %+v, want %+v", relay.QuotaReserve, wantReserve)
	}
	if h.regs.Load() != 0 {
		t.Error("adding a relay registered with the hub again")
	}
	if !strings.Contains(h.view(), "acme-codex") || !strings.Contains(h.view(), "stopped") {
		t.Errorf("the new relay is not listed as stopped:\n%s", h.view())
	}
}

func TestHivesAddRelayRefusedByTheHivesModelRules(t *testing.T) {
	h := newHivesHarness(t, seededHives())
	f := withRelays(t, h, "claude")
	f.refusal = &hivectl.AdmissionCheck{Reason: "model small is not accepted", AcceptedModels: []string{"opus"}, MinReasoningEffort: "high"}
	h.run(t, h.send(t, hivesKey))
	h.send(t, key("n"))
	typeText(h, t, "acme-small")
	h.send(t, tea.KeyMsg{Type: tea.KeyTab})
	h.send(t, tea.KeyMsg{Type: tea.KeyTab})
	typeText(h, t, "small")
	h.run(t, h.send(t, tea.KeyMsg{Type: tea.KeyEnter}))
	if view := h.view(); !strings.Contains(view, "opus") || !strings.Contains(view, "minimum") {
		t.Errorf("the hive's rules are not shown on the form:\n%s", view)
	}
	if _, r := h.profiles(t).FindRelay("acme-small"); r != nil {
		t.Error("a refused relay was saved")
	}
}

func selectRelay(t *testing.T, h *hivesHarness, name string) {
	t.Helper()
	for i := 0; i < 10; i++ {
		if r, ok := h.model.hives.SelectedRelay(); ok && r.Name == name {
			return
		}
		h.send(t, key("j"))
	}
	t.Fatalf("relay %s is not in the list", name)
}

func relayStatus(h *hivesHarness, name string) panes.RelayStatus {
	for _, row := range h.model.hives.Rows() {
		for _, r := range row.Relays {
			if r.Name == name {
				return r.Status
			}
		}
	}
	return "missing"
}

func TestHivesStartStopUpdatesTheRelayStatusAndEditIsRefusedWhileRunning(t *testing.T) {
	h := newHivesHarness(t, seededWithRelay())
	f := withRelays(t, h, "claude")
	h.run(t, h.send(t, hivesKey))
	if got := relayStatus(h, "acme-opus"); got != panes.RelayStatusStopped {
		t.Fatalf("status after open = %q, want stopped", got)
	}
	selectRelay(t, h, "acme-opus")

	// enter on a relay line must not switch the active hive.
	if cmd := h.send(t, tea.KeyMsg{Type: tea.KeyEnter}); cmd != nil {
		t.Fatal("enter on a relay line started a hive action")
	}

	h.run(t, h.send(t, key("o")))
	if len(f.started) != 1 || f.started[0] != "acme-opus" {
		t.Fatalf("started = %v", f.started)
	}
	if got := relayStatus(h, "acme-opus"); got != panes.RelayStatusRunning {
		t.Fatalf("status after start = %q, want running", got)
	}

	// Editing a running relay is refused with a clear message, before any form.
	h.send(t, key("m"))
	if h.model.hives.Typing() {
		t.Fatal("the edit form opened on a running relay")
	}
	if !strings.Contains(h.view(), "(o)") {
		t.Errorf("the refusal is not explained:\n%s", h.view())
	}
	// The app re-checks too: an edit that raced a start is refused on save.
	note, err := applyHivesAction(h.model.hivesEnv, h.profiles(t), panes.HivesAction{Kind: panes.HivesActionEditRelay, Name: "acme-opus", Relay: "acme-opus", Backend: "claude", Model: "x"})
	if err == nil || !strings.Contains(err.Error(), "is running") {
		t.Fatalf("edit of a running relay = %q, %v", note, err)
	}

	h.run(t, h.send(t, key("o")))
	if len(f.stopped) != 1 || relayStatus(h, "acme-opus") != panes.RelayStatusStopped {
		t.Fatalf("stopped = %v, status %q", f.stopped, relayStatus(h, "acme-opus"))
	}

	h.send(t, key("m"))
	if !h.model.hives.Typing() {
		t.Fatalf("the edit form did not open on a stopped relay:\n%s", h.view())
	}
	h.send(t, tea.KeyMsg{Type: tea.KeyTab}) // backend -> model
	for range "claude-opus-4-6" {
		h.send(t, tea.KeyMsg{Type: tea.KeyBackspace})
	}
	typeText(h, t, "claude-sonnet-4-6")
	h.send(t, tea.KeyMsg{Type: tea.KeyTab}) // effort
	h.send(t, tea.KeyMsg{Type: tea.KeyTab}) // base quota reserve
	typeText(h, t, "0")
	h.run(t, h.send(t, tea.KeyMsg{Type: tea.KeyEnter}))
	if _, r := h.profiles(t).FindRelay("acme-opus"); r == nil || r.Model != "claude-sonnet-4-6" || r.Effort != "high" || r.QuotaReserve.MinRemainingPct != "0" {
		t.Fatalf("edited relay = %+v", r)
	}
}
