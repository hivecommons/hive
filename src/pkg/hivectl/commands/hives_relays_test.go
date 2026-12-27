package commands

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/hivectl"
)

// relayDeps layers the relay controls (#24315) over the hives harness: the
// hive's admission preview and the relay's PID-record read.
type relayDeps struct {
	admission      hivectl.AdmissionCheck
	admissionErr   error
	admissionCalls int
	running        bool
	runningErr     error
}

func withRelayDeps(t *testing.T, h *hivesHarness, backends ...string) *relayDeps {
	t.Helper()
	if len(backends) > 0 {
		if err := os.WriteFile(filepath.Join(h.dir, "checked-backends"), []byte(strings.Join(backends, "\n")+"\n"), 0o600); err != nil {
			t.Fatalf("write checked-backends: %v", err)
		}
	}
	r := &relayDeps{admission: hivectl.AdmissionCheck{Allowed: true}}
	prev := hivesDepsFor
	hivesDepsFor = func(env *commandEnv) (*hivesDeps, error) {
		deps, err := prev(env)
		if err != nil {
			return nil, err
		}
		deps.admission = func(context.Context, string, string, string, string, string) (hivectl.AdmissionCheck, error) {
			r.admissionCalls++
			return r.admission, r.admissionErr
		}
		deps.relayRunning = func(context.Context, *hivectl.ProfileStore) (bool, error) {
			return r.running, r.runningErr
		}
		return deps, nil
	}
	t.Cleanup(func() { hivesDepsFor = prev })
	return r
}

func twoHivesWithRelay() *hivectl.ProfileSet {
	set := twoHives()
	set.Profiles[0].Relays = []hivectl.Relay{{Name: "acme-opus", Backend: "claude", Model: "claude-opus-4-6", Effort: "high"}}
	return set
}

func TestHivesAddRelaySavesWithoutRegistering(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())
	r := withRelayDeps(t, h, "claude", "codex")

	if err := h.run(t, "", "hives", "add", "acme", "--relay", "acme-codex", "--backend", "codex", "--model", "gpt-5", "--effort", "high", "--quota-reserve", "10", "--quota-reserve-short", "0"); err != nil {
		t.Fatalf("hives add --relay: %v", err)
	}
	if len(h.reg.calls) != 0 {
		t.Errorf("adding a relay registered with the hub: %v", h.reg.calls)
	}
	if r.admissionCalls != 1 {
		t.Errorf("the hive's model rules were asked %d times, want 1", r.admissionCalls)
	}
	hive, relay := h.profiles(t).FindRelay("acme-codex")
	if relay == nil || hive.Name != "acme" || relay.Backend != "codex" || relay.Model != "gpt-5" || relay.Effort != "high" ||
		relay.QuotaReserve != (hivectl.QuotaReserve{MinRemainingPct: "10", ShortMinRemainingPct: "0"}) {
		t.Fatalf("saved relay = %+v on %+v", relay, hive)
	}
	if !strings.Contains(h.out.String(), "just contribute-hive-instance acme-codex") {
		t.Errorf("the receipt does not say how to start the relay:\n%s", h.out.String())
	}

	// `hives list` shows the relay under its hive.
	if err := h.run(t, "", "hives", "list"); err != nil {
		t.Fatalf("hives list: %v", err)
	}
	if out := h.out.String(); !strings.Contains(out, "acme-codex on acme: codex, gpt-5, effort high") {
		t.Errorf("hives list does not list the relay:\n%s", out)
	}
}

// An unreachable hub does not block the save: the relay checks again at launch.
func TestHivesAddRelayNotesAnUncheckableHub(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())
	r := withRelayDeps(t, h, "claude")
	r.admissionErr = errors.New("dial tcp: refused")

	if err := h.run(t, "", "hives", "add", "acme", "--relay", "acme-opus", "--backend", "claude", "--model", "claude-opus-4-6"); err != nil {
		t.Fatalf("hives add --relay: %v", err)
	}
	if !strings.Contains(h.errs.String(), "could not check acme's model rules") {
		t.Errorf("the failed check is not noted:\n%s", h.errs.String())
	}
	if !strings.Contains(h.out.String(), "effort -") {
		t.Errorf("an empty effort is not shown as the default:\n%s", h.out.String())
	}
	if _, relay := h.profiles(t).FindRelay("acme-opus"); relay == nil {
		t.Fatal("the relay was not saved")
	}
}

// Bob picks its own model, so its relay has none to save.
func TestHivesAddRelayForBobNeedsNoModel(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())
	withRelayDeps(t, h, "bob", "claude")

	if err := h.run(t, "", "hives", "add", "acme", "--relay", "acme-bob", "--backend", "bob"); err != nil {
		t.Fatalf("hives add --relay for bob: %v", err)
	}
	if !strings.Contains(h.out.String(), "(bob, -, effort -)") {
		t.Errorf("the receipt does not show the missing model as -:\n%s", h.out.String())
	}
	// Read back from the saved file, which is validated too.
	if _, relay := h.profiles(t).FindRelay("acme-bob"); relay == nil || relay.Backend != "bob" || relay.Model != "" {
		t.Fatalf("saved relay = %+v, want bob without a model", relay)
	}
	if err := h.run(t, "", "hives", "list"); err != nil {
		t.Fatalf("hives list: %v", err)
	}
	if out := h.out.String(); !strings.Contains(out, "acme-bob on acme: bob, -, effort -") {
		t.Errorf("hives list does not show the missing model as -:\n%s", out)
	}

	err := h.run(t, "", "hives", "add", "acme", "--relay", "acme-claude", "--backend", "claude")
	if err == nil || !strings.Contains(err.Error(), `relay "acme-claude" needs a model`) {
		t.Errorf("a claude relay without a model: err = %v, want it to say that it needs a model", err)
	}
}

func TestHivesAddRelayRefusals(t *testing.T) {
	cases := []struct {
		name     string
		backends []string
		refuse   bool
		args     []string
		want     string
	}{
		{name: "hub flag", backends: []string{"claude"}, args: []string{"acme", "--relay", "r1", "--backend", "claude", "--model", "m", "--hub", "wss://x/contribute"}, want: "do not apply"},
		{name: "invalid name", backends: []string{"claude"}, args: []string{"acme", "--relay", "bad name", "--backend", "claude", "--model", "m"}, want: "bad name"},
		{name: "nothing checked", args: []string{"acme", "--relay", "r1", "--backend", "claude", "--model", "m"}, want: "run 'just contribute-check claude' first"},
		{name: "unchecked backend", backends: []string{"codex", "gemini"}, args: []string{"acme", "--relay", "r1", "--backend", "claude", "--model", "m"}, want: "(checked: codex, gemini)"},
		{name: "unknown hive", backends: []string{"claude"}, args: []string{"nope", "--relay", "r1", "--backend", "claude", "--model", "m"}, want: "configured: acme, other"},
		{name: "model rules", backends: []string{"claude"}, refuse: true, args: []string{"acme", "--relay", "r1", "--backend", "claude", "--model", "small"}, want: "accepted models: opus"},
		{name: "name taken", backends: []string{"claude"}, args: []string{"acme", "--relay", "other", "--backend", "claude", "--model", "m"}, want: `hive "other"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHivesHarness(t)
			h.seed(t, twoHives())
			r := withRelayDeps(t, h, tc.backends...)
			if tc.refuse {
				r.admission = hivectl.AdmissionCheck{Reason: "model small is not accepted", AcceptedModels: []string{"opus"}}
			}
			err := h.run(t, "", append([]string{"hives", "add"}, tc.args...)...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to mention %q", err, tc.want)
			}
			for _, p := range h.profiles(t).Profiles {
				if len(p.Relays) != 0 {
					t.Fatalf("a refused relay was saved: %+v", p.Relays)
				}
			}
		})
	}
}

func TestHivesRemoveRelayNeedsItsNameAndForgetsCredentials(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	withRelayDeps(t, h, "claude")
	instance := h.store.InstanceStore("acme-opus")
	if err := os.MkdirAll(filepath.Dir(instance.EnvPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(instance.EnvPath(), []byte("TOKEN=x\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := h.run(t, "acme\n", "hives", "remove", "acme-opus"); err != nil {
		t.Fatalf("hives remove (wrong name): %v", err)
	}
	if !strings.Contains(h.out.String(), "Left \"acme-opus\" in place") {
		t.Errorf("a wrong confirmation was not refused:\n%s", h.out.String())
	}
	if _, relay := h.profiles(t).FindRelay("acme-opus"); relay == nil {
		t.Fatal("a wrong confirmation removed the relay")
	}

	if err := h.run(t, "ACME-OPUS\n", "hives", "remove", "acme-opus"); err != nil {
		t.Fatalf("hives remove: %v", err)
	}
	set := h.profiles(t)
	if _, relay := set.FindRelay("acme-opus"); relay != nil {
		t.Fatal("the relay is still listed")
	}
	if p, _ := set.Find("acme"); p == nil || p.RegistrationToken != "tok-acme" {
		t.Fatalf("removing a relay touched its hive: %+v", p)
	}
	if _, err := os.Stat(instance.EnvPath()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the relay's credential copy survived: %v", err)
	}
	if !strings.Contains(h.out.String(), "Removed relay \"acme-opus\" from hive \"acme\"") {
		t.Errorf("no removal receipt:\n%s", h.out.String())
	}
}

func TestHivesRemoveRelayRefusesARunningOrUnreadableRelay(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	r := withRelayDeps(t, h, "claude")

	r.running = true
	err := h.run(t, "", "hives", "remove", "acme-opus", "--yes")
	if err == nil || !strings.Contains(err.Error(), "just contribute-stop acme-opus") {
		t.Fatalf("removing a running relay = %v", err)
	}
	r.running, r.runningErr = false, errors.New("docker unavailable")
	if err := h.run(t, "", "hives", "remove", "acme-opus", "--yes"); err == nil || !strings.Contains(err.Error(), "docker unavailable") {
		t.Fatalf("removing a relay whose status cannot be read = %v", err)
	}
	if _, relay := h.profiles(t).FindRelay("acme-opus"); relay == nil {
		t.Fatal("a refused removal removed the relay")
	}
}

// Failures reading this machine's state stop the command before any write.
func TestHivesRelayCommandsSurfaceStateErrors(t *testing.T) {
	h := newHivesHarness(t)
	withRelayDeps(t, h, "claude")
	if err := h.run(t, "", "hives", "add", "acme", "--relay", "r1", "--backend", "claude", "--model", "m"); err == nil || !strings.Contains(err.Error(), "no hives configured") {
		t.Fatalf("add --relay with no hives = %v", err)
	}

	h.seed(t, twoHivesWithRelay())
	checked := filepath.Join(h.dir, "checked-backends")
	if err := os.Remove(checked); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(checked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := h.run(t, "", "hives", "add", "acme", "--relay", "r1", "--backend", "claude", "--model", "m"); err == nil || !strings.Contains(err.Error(), "checked backends") {
		t.Fatalf("add --relay with an unreadable checked list = %v", err)
	}

	// A credential copy that cannot be deleted is reported, not ignored.
	stuck := h.store.InstanceStore("acme-opus").EnvPath()
	if err := os.MkdirAll(filepath.Join(stuck, "keep"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := h.run(t, "", "hives", "remove", "acme-opus", "--yes"); err == nil || !strings.Contains(err.Error(), "remove "+stuck) {
		t.Fatalf("remove with an undeletable credential copy = %v", err)
	}

	prev := hivesDepsFor
	hivesDepsFor = func(*commandEnv) (*hivesDeps, error) { return nil, errors.New("no config dir") }
	t.Cleanup(func() { hivesDepsFor = prev })
	if err := h.run(t, "", "hives", "add", "acme", "--relay", "r1", "--backend", "claude", "--model", "m"); err == nil || !strings.Contains(err.Error(), "no config dir") {
		t.Fatalf("add --relay without deps = %v", err)
	}
}

// With no PID record the instance is simply not running.
func TestRelayInstanceRunningWithoutAPIDRecord(t *testing.T) {
	running, err := relayInstanceRunning(context.Background(), hivectl.NewProfileStore(t.TempDir()))
	if err != nil || running {
		t.Fatalf("relayInstanceRunning = %v, %v; want false, nil", running, err)
	}
}
