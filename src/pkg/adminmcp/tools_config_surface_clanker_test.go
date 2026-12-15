package adminmcp

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// hivecommons/hive#24144: the issue filter op reads and writes every
// hive-wide clanker-requested setting.

func clankerRT(g map[string]any) map[string]any { return g["reporterTrust"].(map[string]any) }

// Every hive-wide setting can be changed in one preview, which sends exactly
// the named fields and shows each before → after; the confirm writes it.
func TestIssueFilterOpWritesEveryClankerSetting(t *testing.T) {
	provider := &surfaceProvider{governor: surfaceGovernor(), accounts: map[string]int64{"New-Helper": 202}}
	h := surfaceHandler(provider)
	p, id := capPreview(t, h, WriteOpProjectIssueFilter, map[string]any{"reporter_trust": map[string]any{
		"clanker_requested":                false,
		"clanker_requested_label":          "relay-only",
		"clanker_requested_addendum":       "Questions? Ask in #hive.",
		"clanker_requested_action":         "Close",
		"clanker_requested_approved_tiers": map[string]any{"add": []any{"contributor"}, "remove": []any{"advisor"}},
		"clanker_requested_approved_users": map[string]any{"add": []any{"new-helper"}, "remove": []any{"KNOWN-HELPER"}},
		"clanker_requested_close_message":  "Closed: please file an issue first.",
		"clanker_requested_park_message":   "Parked: a maintainer will look.",
	}})
	want := `{"reporter_trust":{"clanker_requested":false,"clanker_requested_action":"close","clanker_requested_addendum":"Questions? Ask in #hive.","clanker_requested_approved_tiers":["trusted","merger","contributor"],"clanker_requested_approved_users":[{"id":202,"login":"New-Helper"}],"clanker_requested_close_message":"Closed: please file an issue first.","clanker_requested_label":"relay-only","clanker_requested_park_message":"Parked: a maintainer will look."}}`
	if got := bodyJSON(t, p.Request.Body); got != want {
		t.Fatalf("body = %s\nwant   %s", got, want)
	}
	joined := strings.Join(p.Effects, "\n")
	for _, line := range []string{
		"reporter_trust.clanker_requested: on → off",
		"reporter_trust.clanker_requested_action: park → close (read only while clanker_requested is on)",
		"reporter_trust.clanker_requested_label: clanker-requested → relay-only",
		"reporter_trust.clanker_requested_approved_tiers: [trusted, merger, advisor] → [trusted, merger, contributor]",
		"reporter_trust.clanker_requested_approved_users: [known-helper (id 101)] → [New-Helper (id 202)]",
		`reporter_trust.clanker_requested_close_message: (the built-in close notice) → "Closed: please file an issue first."`,
		"Pull requests after this change: the clanker-requested PR policy is off hive-wide",
	} {
		if !strings.Contains(joined, line) {
			t.Errorf("effects miss %q:\n%s", line, joined)
		}
	}
	if len(provider.lookups) != 1 || provider.lookups[0] != "new-helper" {
		t.Fatalf("lookups = %v, want one for new-helper", provider.lookups)
	}
	if _, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id}); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if len(provider.requests) != 1 || bodyJSON(t, provider.requests[0].Body) != want {
		t.Fatalf("executed %+v, want one write with body %s", provider.requests, want)
	}
}

// A login GitHub does not know is refused, and nothing is previewed or
// written.
func TestIssueFilterOpRefusesUnknownClankerLogin(t *testing.T) {
	provider := &surfaceProvider{governor: surfaceGovernor(), accounts: map[string]int64{}}
	_, err := surfaceHandler(provider).PreviewWrite(context.Background(), map[string]any{"operation": WriteOpProjectIssueFilter, "args": map[string]any{
		"reporter_trust": map[string]any{"clanker_requested_approved_users": map[string]any{"add": []any{"no-such-user"}}},
	}})
	if err == nil || !strings.Contains(err.Error(), `"no-such-user" is not a GitHub account`) {
		t.Fatalf("err = %v", err)
	}
	if len(provider.requests) != 0 {
		t.Fatalf("an unknown login wrote %+v", provider.requests)
	}
	// Adding an account already in the list under a new login (same ID)
	// changes nothing, so it is refused as a no-op.
	provider.accounts = map[string]int64{"renamed-helper": 101}
	if _, err := surfaceHandler(provider).PreviewWrite(context.Background(), map[string]any{"operation": WriteOpProjectIssueFilter, "args": map[string]any{
		"reporter_trust": map[string]any{"clanker_requested_approved_users": map[string]any{"add": []any{"renamed-helper"}}},
	}}); err == nil || !strings.Contains(err.Error(), "changes nothing") {
		t.Fatalf("re-adding a renamed account: err = %v", err)
	}
	// Removing a login that is not in the list is refused, not ignored.
	if _, err := surfaceHandler(provider).PreviewWrite(context.Background(), map[string]any{"operation": WriteOpProjectIssueFilter, "args": map[string]any{
		"reporter_trust": map[string]any{"clanker_requested_approved_users": map[string]any{"remove": []any{"stranger"}}},
	}}); err == nil || !strings.Contains(err.Error(), "not in the current list") {
		t.Fatalf("removing a missing account: err = %v", err)
	}
}

// The spec's widening rule: every change that treats a PR author more
// leniently says so; a change that only tightens does not.
func TestIssueFilterOpFlagsClankerWidening(t *testing.T) {
	setAction := func(a string) func(map[string]any) {
		return func(g map[string]any) { clankerRT(g)["clankerRequestedAction"] = a }
	}
	switchOff := func(g map[string]any) { clankerRT(g)["clankerRequested"] = false }
	rt := func(m map[string]any) map[string]any { return map[string]any{"reporter_trust": m} }
	for _, tc := range []struct {
		name   string
		mutate func(g map[string]any)
		args   map[string]any
		widen  bool
		phrase string
	}{
		{"close to park", setAction("close"), rt(map[string]any{"clanker_requested_action": "park"}), true, "moves from close to park"},
		{"park to report", nil, rt(map[string]any{"clanker_requested_action": "report"}), true, "moves from park to report"},
		{"close to report", setAction("close"), rt(map[string]any{"clanker_requested_action": "report"}), true, "moves from close to report"},
		{"switch off", nil, rt(map[string]any{"clanker_requested": false}), true, "switch is turned off"},
		{"switch off from report", setAction("report"), rt(map[string]any{"clanker_requested": false}), true, "switch is turned off"},
		{"tier added", nil, rt(map[string]any{"clanker_requested_approved_tiers": map[string]any{"add": []any{"contributor"}}}), true, "tier contributor now count as approved"},
		{"account added", nil, rt(map[string]any{"clanker_requested_approved_users": map[string]any{"add": []any{"new-helper"}}}), true, "new-helper (id 202) count as approved"},
		{"account added while off", switchOff, rt(map[string]any{"clanker_requested_approved_users": map[string]any{"add": []any{"new-helper"}}}), true, "once the switch is on"},
		{"trusted association added", nil, rt(map[string]any{"trusted_associations": map[string]any{"add": []any{"CONTRIBUTOR"}}}), true, "authors GitHub marks CONTRIBUTOR count as approved by the clanker-requested policy"},
		{"trusted login added", nil, rt(map[string]any{"trusted_logins": map[string]any{"add": []any{"new-maint"}}}), true, "new-maint count as approved by the clanker-requested policy"},
		{"label renamed", nil, rt(map[string]any{"clanker_requested_label": "relay-only"}), true, "still carrying clanker-requested are no longer held"},
		{"park to close", nil, rt(map[string]any{"clanker_requested_action": "close"}), false, "moves from park to close"},
		{"report to park", setAction("report"), rt(map[string]any{"clanker_requested_action": "park"}), false, "moves from report to park"},
		{"switch on", switchOff, rt(map[string]any{"clanker_requested": true}), false, "policy is turned on with action park"},
		{"tier removed", nil, rt(map[string]any{"clanker_requested_approved_tiers": map[string]any{"remove": []any{"advisor"}}}), false, "tier advisor no longer count"},
		{"tiers emptied", nil, rt(map[string]any{"clanker_requested_approved_tiers": map[string]any{"clear": true}}), false, "no longer count as approved by tier"},
		{"account removed", nil, rt(map[string]any{"clanker_requested_approved_users": map[string]any{"remove": []any{"known-helper"}}}), false, "known-helper no longer count"},
		{"action changed while off", switchOff, rt(map[string]any{"clanker_requested_action": "report"}), false, "No widening"},
		{"notice edited", nil, rt(map[string]any{"clanker_requested_park_message": "Parked."}), false, "No widening"},
		{"addendum edited", nil, rt(map[string]any{"clanker_requested_addendum": "See CONTRIBUTING."}), false, "No widening"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := surfaceGovernor()
			if tc.mutate != nil {
				tc.mutate(g)
			}
			p, _ := capPreview(t, surfaceHandler(&surfaceProvider{governor: g, accounts: map[string]int64{"new-helper": 202}}), WriteOpProjectIssueFilter, tc.args)
			if isWidening(p) != tc.widen {
				t.Fatalf("widening = %v, want %v: %q", isWidening(p), tc.widen, p.WideningDisclosure)
			}
			prWidening := strings.Contains(p.WideningDisclosure, "Widening: more pull requests let through by the clanker-requested policy.")
			if prWidening != tc.widen {
				t.Fatalf("PR widening = %v, want %v: %q", prWidening, tc.widen, p.WideningDisclosure)
			}
			if !strings.Contains(p.WideningDisclosure, tc.phrase) {
				t.Fatalf("disclosure %q does not say %q", p.WideningDisclosure, tc.phrase)
			}
		})
	}
}

// A confirm is refused when any policy setting changed since the preview,
// including one the change does not name.
func TestIssueFilterOpRefusesStaleClankerPreview(t *testing.T) {
	for name, change := range map[string]func(rt map[string]any){
		"action":   func(rt map[string]any) { rt["clankerRequestedAction"] = "close" },
		"switch":   func(rt map[string]any) { rt["clankerRequested"] = false },
		"tiers":    func(rt map[string]any) { rt["clankerRequestedApprovedTiers"] = []string{"trusted"} },
		"accounts": func(rt map[string]any) { rt["clankerRequestedApprovedUsers"] = []any{} },
		"notice":   func(rt map[string]any) { rt["clankerRequestedCloseMessage"] = "Closed." },
		"label":    func(rt map[string]any) { rt["clankerRequestedLabel"] = "other" },
		"addendum": func(rt map[string]any) { rt["clankerRequestedAddendum"] = "More." },
	} {
		t.Run(name, func(t *testing.T) {
			provider := &surfaceProvider{governor: surfaceGovernor()}
			h := surfaceHandler(provider)
			_, id := capPreview(t, h, WriteOpProjectIssueFilter, map[string]any{"reporter_trust": map[string]any{"clanker_requested_park_message": "Parked."}})
			change(clankerRT(provider.governor))
			if _, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id}); !errors.Is(err, ErrConfirmationStale) {
				t.Fatalf("stale confirm err = %v, want ErrConfirmationStale", err)
			}
			if len(provider.requests) != 0 {
				t.Fatalf("a stale confirm wrote %+v", provider.requests)
			}
		})
	}
}

// A hive older than the policy's settings still takes the rest of the issue
// filter, but a policy change is refused rather than guessed.
func TestIssueFilterOpClankerNeedsTheSettings(t *testing.T) {
	g := surfaceGovernor()
	delete(clankerRT(g), "clankerRequestedApprovedUsers")
	h := surfaceHandler(&surfaceProvider{governor: g})
	if _, err := h.PreviewWrite(context.Background(), map[string]any{"operation": WriteOpProjectIssueFilter, "args": map[string]any{"reporter_trust": map[string]any{"clanker_requested": false}}}); err == nil || !strings.Contains(err.Error(), "clankerRequestedApprovedUsers") {
		t.Fatalf("policy change on an older hive: err = %v", err)
	}
	capPreview(t, h, WriteOpProjectIssueFilter, map[string]any{"require_labels": map[string]any{"add": []any{"x"}}})
}
