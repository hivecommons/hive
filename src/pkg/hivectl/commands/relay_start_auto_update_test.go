package commands

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/hivectl"
)

// `relay start --auto-update` saves the choice on the named relay, and on the
// hive's own relay when the name is a hive — a saved choice, not a per-run
// one, so it survives restarts and reaches copies.
func TestRelayStartAutoUpdateIsSaved(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	newFakeRelays(t, h.dir)

	if err := h.run(t, "", "relay", "start", "acme-opus", "--auto-update"); err != nil {
		t.Fatalf("relay start --auto-update: %v", err)
	}
	if !strings.Contains(h.errs.String(), "Auto-update: saved on for relay acme-opus") {
		t.Errorf("the start did not say the choice was saved:\n%s", h.errs.String())
	}
	if err := h.run(t, "", "relay", "start", "other", "--auto-update=false"); err != nil {
		t.Fatalf("relay start --auto-update=false: %v", err)
	}
	if !strings.Contains(h.errs.String(), "Auto-update: saved off for relay other") {
		t.Errorf("the start did not say the choice was saved:\n%s", h.errs.String())
	}
	set := h.profiles(t)
	_, relay := set.FindRelay("acme-opus")
	if relay == nil || relay.AutoUpdate == nil || !*relay.AutoUpdate {
		t.Fatalf("saved relay choice = %+v, want auto_update true", relay)
	}
	profile, _ := set.Find("other")
	if profile == nil || profile.AutoUpdate == nil || *profile.AutoUpdate {
		t.Fatalf("saved hive choice = %+v, want auto_update false", profile)
	}

	// A copy inherits the saved choice, so --count needs no flag of its own.
	_, copy := set.FindInstance("acme-opus.2")
	if copy == nil || copy.AutoUpdate == nil || !*copy.AutoUpdate {
		t.Error("a copy of the relay does not inherit the saved auto-update choice")
	}
}

// A saved relay whose own name is spelled like a copy (acme-opus.2) is that
// relay, not a copy of acme-opus: the choice is saved on the named entry
// itself, the precedence FindInstance keeps, and never on the base its
// spelling suggests.
func TestRelayStartAutoUpdateOnASavedNameSpelledLikeACopy(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, &hivectl.ProfileSet{
		Version: hivectl.ProfilesVersion, Active: "acme",
		Profiles: []hivectl.Profile{{
			Name: "acme", Hub: "wss://acme.example/contribute", RegistrationToken: "tok",
			Relays: []hivectl.Relay{
				{Name: "acme-opus", Backend: "claude", Model: "claude-opus-4-6"},
				{Name: "acme-opus.2", Backend: "claude", Model: "claude-opus-4-6"},
			},
		}},
	})
	newFakeRelays(t, h.dir)

	if err := h.run(t, "", "relay", "start", "acme-opus.2", "--auto-update"); err != nil {
		t.Fatalf("relay start acme-opus.2 --auto-update: %v", err)
	}
	if !strings.Contains(h.errs.String(), "Auto-update: saved on for relay acme-opus.2") {
		t.Errorf("the start did not say the choice was saved on acme-opus.2:\n%s", h.errs.String())
	}
	set := h.profiles(t)
	_, relay := set.FindRelay("acme-opus.2")
	if relay == nil || relay.AutoUpdate == nil || !*relay.AutoUpdate {
		t.Fatalf("saved choice on acme-opus.2 = %+v, want auto_update true", relay)
	}
	if _, base := set.FindRelay("acme-opus"); base != nil && base.AutoUpdate != nil {
		t.Errorf("the choice was also written on acme-opus, the base the name suggests: %+v", base.AutoUpdate)
	}
}

// `relay status` shows the saved choice: as auto_update in the JSON object,
// and as `auto-update on` on the one-line form.
func TestRelayStatusShowsAutoUpdate(t *testing.T) {
	h := newHivesHarness(t)
	on := true
	h.seed(t, &hivectl.ProfileSet{
		Version: hivectl.ProfilesVersion, Active: "acme",
		Profiles: []hivectl.Profile{{
			Name: "acme", Hub: "wss://acme.example/contribute", RegistrationToken: "tok",
			Relays: []hivectl.Relay{{Name: "acme-opus", Backend: "claude", Model: "claude-opus-4-6", AutoUpdate: &on}},
		}},
	})

	if err := h.run(t, "", "relay", "status", "acme-opus", "-o", "json"); err != nil {
		t.Fatalf("relay status -o json: %v", err)
	}
	if !strings.Contains(h.out.String(), `"auto_update": true`) {
		t.Errorf("the status object does not report auto_update:\n%s", h.out.String())
	}
	if err := h.run(t, "", "relay", "status", "acme-opus"); err != nil {
		t.Fatalf("relay status: %v", err)
	}
	if !strings.Contains(h.out.String(), "auto-update on") {
		t.Errorf("the status line does not show the choice:\n%s", h.out.String())
	}
}

// An AI client turns auto-update on through the relay_start tool: the input
// becomes --auto-update=true, and the confirmed call saves it.
func TestRelayStartAutoUpdateThroughMCP(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	newFakeRelays(t, h.dir)

	confirmRelayMCP(t, connectRelayMCP(t), "relay_start", map[string]any{
		"name": "acme-opus", "auto_update": true,
	}, func(preview string) {
		if !strings.Contains(preview, "--auto-update=true") {
			t.Errorf("preview = %s, want it to show --auto-update=true", preview)
		}
	})
	_, relay := h.profiles(t).FindRelay("acme-opus")
	if relay == nil || relay.AutoUpdate == nil || !*relay.AutoUpdate {
		t.Fatalf("the confirmed relay_start call did not save the choice: %+v", relay)
	}
}

// Saving the choice a relay already holds changes nothing and says nothing:
// the second start leaves the saved entry as it is and prints no new note.
func TestRelayStartAutoUpdateSameChoiceIsQuiet(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	newFakeRelays(t, h.dir)

	if err := h.run(t, "", "relay", "start", "acme-opus", "--auto-update"); err != nil {
		t.Fatalf("relay start --auto-update: %v", err)
	}
	h.errs.Reset()
	if err := h.run(t, "", "relay", "start", "acme-opus", "--auto-update"); err != nil {
		t.Fatalf("second relay start --auto-update: %v", err)
	}
	if strings.Contains(h.errs.String(), "Auto-update: saved") {
		t.Errorf("an unchanged choice was announced again:\n%s", h.errs.String())
	}
	_, relay := h.profiles(t).FindRelay("acme-opus")
	if relay == nil || relay.AutoUpdate == nil || !*relay.AutoUpdate {
		t.Fatalf("saved choice = %+v, want auto_update true", relay)
	}
}

// `relay start --count` writes the choice once, on the saved relay every copy
// derives from, before any copy starts.
func TestRelayStartCountSavesAutoUpdate(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	newFakeRelays(t, h.dir)

	if err := h.run(t, "", "relay", "start", "acme-opus", "--count", "2", "--auto-update"); err != nil {
		t.Fatalf("relay start --count 2 --auto-update: %v", err)
	}
	if !strings.Contains(h.errs.String(), "Auto-update: saved on for relay acme-opus") {
		t.Errorf("the count start did not say the choice was saved:\n%s", h.errs.String())
	}
	_, relay := h.profiles(t).FindRelay("acme-opus")
	if relay == nil || relay.AutoUpdate == nil || !*relay.AutoUpdate {
		t.Fatalf("saved choice = %+v, want auto_update true", relay)
	}
}

// Naming a copy (acme-opus.2) that is not a saved entry saves the choice on
// its base, the entry every copy derives from.
func TestRelayStartAutoUpdateOnACopySavesOnItsBase(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	newFakeRelays(t, h.dir)

	if err := h.run(t, "", "relay", "start", "acme-opus.2", "--auto-update"); err != nil {
		t.Fatalf("relay start acme-opus.2 --auto-update: %v", err)
	}
	if !strings.Contains(h.errs.String(), "Auto-update: saved on for relay acme-opus;") {
		t.Errorf("the choice was not reported against the base relay:\n%s", h.errs.String())
	}
	_, base := h.profiles(t).FindRelay("acme-opus")
	if base == nil || base.AutoUpdate == nil || !*base.AutoUpdate {
		t.Fatalf("saved choice on the base = %+v, want auto_update true", base)
	}
}

// Turning it off is a saved choice too, and an unknown relay saves nothing:
// each form of the command names what it could not find.
func TestRelayStartAutoUpdateOffAndUnknownRelay(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	newFakeRelays(t, h.dir)

	if err := h.run(t, "", "relay", "start", "acme-opus", "--auto-update=false"); err != nil {
		t.Fatalf("relay start --auto-update=false: %v", err)
	}
	if !strings.Contains(h.errs.String(), "Auto-update: saved off for relay acme-opus;") {
		t.Errorf("the start did not say the choice was saved:\n%s", h.errs.String())
	}
	_, relay := h.profiles(t).FindRelay("acme-opus")
	if relay == nil || relay.AutoUpdate == nil || *relay.AutoUpdate {
		t.Fatalf("saved choice = %+v, want auto_update false", relay)
	}
	for _, args := range [][]string{
		{"relay", "start", "nobody", "--auto-update"},
		{"relay", "start", "nobody", "--count", "2", "--auto-update"},
		{"relay", "stop", "nobody"},
		{"relay", "logs", "nobody"},
		{"relay", "launch", "nobody"},
		{"relay", "permit", "nobody"},
		{"relay", "intake", "nobody", "--stop"},
		{"relay", "task", "pause", "nobody", "3f9c1d"},
	} {
		if err := h.run(t, "", args...); err == nil || !strings.Contains(err.Error(), `no saved hive or relay named "nobody"`) {
			t.Errorf("%v = %v, want the unknown relay named", args, err)
		}
	}
	if err := h.run(t, "", "relay", "intake", "acme-opus"); err == nil || !strings.Contains(err.Error(), "exactly one of --stop or --resume") {
		t.Errorf("relay intake with neither flag = %v, want a usage error", err)
	}
}
