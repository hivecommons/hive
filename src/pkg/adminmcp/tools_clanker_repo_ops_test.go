package adminmcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
)

// clankerProvider answers the governor settings read and the policy's POST
// lookups the way the dashboard does, and records every write it executes.
type clankerProvider struct {
	governor map[string]any
	accounts map[string]clankerAccount // lower-case login → account
	backlogs []map[string]any          // successive backlog preview answers
	backlogN int
	requests []WriteRequest
}

func (p *clankerProvider) Read(_ context.Context, tool string, args map[string]any) (any, error) {
	if tool != ToolSettingsRead || args["section"] != SettingsSectionDefault {
		return map[string]any{}, nil
	}
	return roundTripJSON(p.governor)
}

func (p *clankerProvider) ExecuteWrite(_ context.Context, req WriteRequest) (any, error) {
	switch req.Path {
	case clankerAccountResolvePath:
		login, _ := req.Body.(map[string]any)["login"].(string)
		a, ok := p.accounts[strings.ToLower(login)]
		if !ok {
			return nil, &HiveRefusalError{StatusCode: http.StatusNotFound, Message: `{"error":"unknown GitHub login: ` + login + `"}`, Body: []byte(`{"error":"unknown GitHub login: ` + login + `"}`)}
		}
		return roundTripJSON(map[string]any{"id": a.ID, "login": a.Login})
	case clankerBacklogPreviewPath:
		i := min(p.backlogN, len(p.backlogs)-1)
		p.backlogN++
		return roundTripJSON(p.backlogs[i])
	}
	p.requests = append(p.requests, req)
	return map[string]any{"status": "updated"}, nil
}

func roundTripJSON(v any) (any, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out any
	err = json.Unmarshal(data, &out)
	return out, err
}

// clankerGovernor is a hive with the hive-wide switch on in park, the default
// tiers and one hive-wide account; acme/widget closes with its own tier set
// and account, acme/docs has no override.
func clankerGovernor() map[string]any {
	return map[string]any{
		"repos": []string{"acme/widget", "acme/docs"},
		"reporterTrust": map[string]any{
			"clankerRequested":              true,
			"clankerRequestedAction":        "park",
			"clankerRequestedApprovedTiers": []string{"trusted", "merger", "advisor"},
			"clankerRequestedApprovedUsers": []map[string]any{{"id": 10, "login": "hive-friend"}},
		},
		"repoClankerRequested": map[string]any{
			"acme/widget": map[string]any{
				"effective": map[string]any{"action": "close"},
				"value": map[string]any{
					"action":        "close",
					"approvedTiers": []string{"merger"},
					"approvedUsers": []map[string]any{{"id": 20, "login": "widget-friend"}},
				},
			},
			"acme/docs": map[string]any{"effective": map[string]any{"action": "park"}},
		},
	}
}

func newClankerProvider() *clankerProvider {
	return &clankerProvider{
		governor: clankerGovernor(),
		accounts: map[string]clankerAccount{"newfriend": {ID: 30, Login: "NewFriend"}},
	}
}

func clankerRepoPreview(t *testing.T, p *clankerProvider, args map[string]any) (WritePreview, string) {
	t.Helper()
	return capPreview(t, clankerHandler(p), WriteOpRepositoryClankerRequested, args)
}

func clankerHandler(p *clankerProvider) *Handler {
	return NewHandler(p, WithWritesEnabled(true), WithPendingStore(NewMemoryPendingStore()), WithHiveID("hive-a"))
}

func TestClankerWriteOpsRegisteredOnTheirEndpoints(t *testing.T) {
	for name, path := range map[string]string{
		WriteOpRepositoryClankerRequested: "/api/config/governor/repos",
		WriteOpRepositoryClankerBacklog:   "/api/clanker-requested/backlog/confirm",
	} {
		op, ok := DefaultWriteRegistry().Get(name)
		if !ok {
			t.Fatalf("%s is not registered", name)
		}
		if !strings.Contains(op.Description(), path) || !strings.Contains(op.Description(), "Owner only") {
			t.Errorf("%s description does not name %s and the owner-only rule", name, path)
		}
	}
}

func TestClankerRepoOpSetsAnOverrideThroughTheReposSave(t *testing.T) {
	p := newClankerProvider()
	h := clankerHandler(p)
	preview, id := capPreview(t, h, WriteOpRepositoryClankerRequested, map[string]any{"repo": "docs", "action": "close", "close_message": "Please file an issue first."})
	if preview.Request.Method != http.MethodPut || preview.Request.Path != "/api/config/governor/repos" {
		t.Fatalf("request = %s %s", preview.Request.Method, preview.Request.Path)
	}
	if got, want := bodyJSON(t, preview.Request.Body), `{"repoClankerRequested":{"acme/docs":{"action":"close","closeMessage":"Please file an issue first."}}}`; got != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
	effects := strings.Join(preview.Effects, "\n")
	for _, want := range []string{
		"repo_policies[acme/docs].clanker_requested_action: inherits the hive-wide action → close",
		"repo_policies[acme/docs].clanker_requested_close_message: inherits the hive-wide notice → own notice (27 bytes)",
		"After this change: acme/docs: action close",
	} {
		if !strings.Contains(effects, want) {
			t.Errorf("effects lack %q:\n%s", want, effects)
		}
	}
	if isWidening(preview) || !strings.HasPrefix(preview.WideningDisclosure, "No widening") {
		t.Fatalf("tightening to close is disclosed as %q", preview.WideningDisclosure)
	}
	if _, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id}); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if len(p.requests) != 1 || p.requests[0].Path != "/api/config/governor/repos" {
		t.Fatalf("executed %+v", p.requests)
	}
}

// Clearing acme/widget's overrides lets the hive-wide park action and tier
// set apply: both are looser, so the preview flags the widening and says the
// looser hive-wide value applies. The repository's own account is dropped,
// which is not widening.
func TestClankerRepoOpClearFlagsLooserHiveWideValues(t *testing.T) {
	preview, _ := clankerRepoPreview(t, newClankerProvider(), map[string]any{"repo": "acme/widget", "clear": true})
	if got, want := bodyJSON(t, preview.Request.Body), `{"repoClankerRequested":{"acme/widget":null}}`; got != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
	d := preview.WideningDisclosure
	if !strings.HasPrefix(d, "Widening: authors are treated more leniently in acme/widget") {
		t.Fatalf("disclosure = %q", d)
	}
	for _, want := range []string{
		"the action moves from close to park, so PRs from unapproved authors are parked rather than closed (the repository's own value is removed, so the looser hive-wide value applies)",
		"verified contributors in the trusted, advisor tier(s) now count as approved (the repository's own value is removed",
	} {
		if !strings.Contains(d, want) {
			t.Errorf("disclosure lacks %q: %q", want, d)
		}
	}
	if strings.Contains(d, "accounts") {
		t.Errorf("dropping a repository account is disclosed as widening: %q", d)
	}
	// Removing an override whose hive-wide value is stricter is no widening.
	p := newClankerProvider()
	p.governor["repoClankerRequested"].(map[string]any)["acme/widget"].(map[string]any)["value"] = map[string]any{"action": "report"}
	preview, _ = clankerRepoPreview(t, p, map[string]any{"repo": "acme/widget", "action": nil})
	if isWidening(preview) {
		t.Fatalf("report → inherited park is disclosed as %q", preview.WideningDisclosure)
	}
	if got, want := bodyJSON(t, preview.Request.Body), `{"repoClankerRequested":{"acme/widget":null}}`; got != want {
		t.Fatalf("an entry left with no override must clear: body = %s, want %s", got, want)
	}
	// With the hive-wide switch off, inheriting means off.
	p = newClankerProvider()
	p.governor["reporterTrust"].(map[string]any)["clankerRequested"] = false
	preview, _ = clankerRepoPreview(t, p, map[string]any{"repo": "acme/widget", "action": nil})
	if !strings.Contains(preview.WideningDisclosure, "the action moves from close to off, so PRs from unapproved authors are left alone") {
		t.Fatalf("disclosure = %q", preview.WideningDisclosure)
	}
	if strings.Contains(preview.WideningDisclosure, "tier") {
		t.Fatalf("an untouched tier override is disclosed: %q", preview.WideningDisclosure)
	}
}

func TestClankerRepoOpTierSets(t *testing.T) {
	// A wider set names the added tiers; an empty set is a real value that
	// approves no tier, which only tightens.
	preview, _ := clankerRepoPreview(t, newClankerProvider(), map[string]any{"repo": "acme/widget", "approved_tiers": []any{"Merger", "contributor"}})
	if got, want := bodyJSON(t, preview.Request.Body), `{"repoClankerRequested":{"acme/widget":{"action":"close","approvedTiers":["merger","contributor"],"approvedUsers":[{"id":20,"login":"widget-friend"}]}}}`; got != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
	if !strings.Contains(preview.WideningDisclosure, "verified contributors in the contributor tier(s) now count as approved") {
		t.Fatalf("disclosure = %q", preview.WideningDisclosure)
	}
	preview, _ = clankerRepoPreview(t, newClankerProvider(), map[string]any{"repo": "acme/widget", "approved_tiers": []any{}})
	if !strings.Contains(bodyJSON(t, preview.Request.Body), `"approvedTiers":[]`) {
		t.Fatalf("an empty tier set must be sent as []: %s", bodyJSON(t, preview.Request.Body))
	}
	if isWidening(preview) || !strings.Contains(strings.Join(preview.Effects, "\n"), "[merger] → no tier approves") {
		t.Fatalf("empty tier set: disclosure %q, effects %q", preview.WideningDisclosure, preview.Effects)
	}
}

func TestClankerRepoOpAccounts(t *testing.T) {
	p := newClankerProvider()
	preview, _ := clankerRepoPreview(t, p, map[string]any{"repo": "acme/widget", "approved_users": map[string]any{"add": []any{"newfriend"}, "remove": []any{"Widget-Friend"}}})
	if got := bodyJSON(t, preview.Request.Body); !strings.Contains(got, `"approvedUsers":[{"id":30,"login":"NewFriend"}]`) {
		t.Fatalf("body = %s", got)
	}
	if !strings.Contains(preview.WideningDisclosure, "the accounts NewFriend (id 30) now count as approved") {
		t.Fatalf("disclosure = %q", preview.WideningDisclosure)
	}
	if len(p.requests) != 0 {
		t.Fatalf("the preview wrote: %+v", p.requests)
	}
	// An unknown login is refused with the hive's reason; nothing is stored.
	h := clankerHandler(newClankerProvider())
	_, err := h.PreviewWrite(context.Background(), map[string]any{"operation": WriteOpRepositoryClankerRequested, "args": map[string]any{"repo": "acme/widget", "approved_users": map[string]any{"add": []any{"ghost"}}}})
	if err == nil || !strings.Contains(err.Error(), `cannot add "ghost": unknown GitHub login: ghost`) {
		t.Fatalf("unknown login: err = %v", err)
	}
	// Removing an account that is not the repository's own is refused.
	_, err = h.PreviewWrite(context.Background(), map[string]any{"operation": WriteOpRepositoryClankerRequested, "args": map[string]any{"repo": "acme/widget", "approved_users": map[string]any{"remove": []any{"hive-friend"}}}})
	if err == nil || !strings.Contains(err.Error(), `cannot remove "hive-friend"`) {
		t.Fatalf("remove hive-wide account: err = %v", err)
	}
	// An account already approved hive-wide adds nothing in force.
	p = newClankerProvider()
	p.accounts["hive-friend"] = clankerAccount{ID: 10, Login: "hive-friend"}
	preview, _ = clankerRepoPreview(t, p, map[string]any{"repo": "acme/docs", "approved_users": map[string]any{"add": []any{"hive-friend"}}})
	if isWidening(preview) {
		t.Fatalf("a hive-wide account added per repository is disclosed as %q", preview.WideningDisclosure)
	}
}

func TestClankerRepoOpRefusesStaleConfirm(t *testing.T) {
	p := newClankerProvider()
	h := clankerHandler(p)
	_, id := capPreview(t, h, WriteOpRepositoryClankerRequested, map[string]any{"repo": "acme/docs", "action": "close"})
	p.governor["reporterTrust"].(map[string]any)["clankerRequestedAction"] = "report"
	if _, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id}); !errors.Is(err, ErrConfirmationStale) {
		t.Fatalf("confirm after a hive-wide change = %v, want ErrConfirmationStale", err)
	}
	if len(p.requests) != 0 {
		t.Fatalf("a stale confirm wrote: %+v", p.requests)
	}
}

func TestClankerRepoOpRejectsBadArgs(t *testing.T) {
	h := clankerHandler(newClankerProvider())
	long := strings.Repeat("x", 4001)
	for name, args := range map[string]map[string]any{
		"no repo":             {"action": "close"},
		"unknown field":       {"repo": "acme/docs", "mode": "close"},
		"unknown action":      {"repo": "acme/docs", "action": "delete"},
		"unknown tier":        {"repo": "acme/docs", "approved_tiers": []any{"maintainer"}},
		"tiers not a list":    {"repo": "acme/docs", "approved_tiers": "trusted"},
		"clear and fields":    {"repo": "acme/widget", "clear": true, "action": "park"},
		"no change named":     {"repo": "acme/docs"},
		"nothing to clear":    {"repo": "acme/docs", "clear": true},
		"same value":          {"repo": "acme/widget", "action": "close"},
		"not watched":         {"repo": "other/repo", "action": "close"},
		"notice too long":     {"repo": "acme/docs", "park_message": long},
		"notice not a string": {"repo": "acme/docs", "park_message": 3},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := h.PreviewWrite(context.Background(), map[string]any{"operation": WriteOpRepositoryClankerRequested, "args": args}); err == nil {
				t.Fatalf("args %v accepted", args)
			}
		})
	}
}
