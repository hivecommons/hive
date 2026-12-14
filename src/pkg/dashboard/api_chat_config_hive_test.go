package dashboard

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// Hive-wide chat config proposals (#23516): governor.explain_mode and
// backends.deny only, applied by the card's click through the dashboard's own
// settings endpoints, with the same binding check, audit and Undo.

const (
	chatConfigGovernorPath = "/api/config/governor/general-advanced"
	chatConfigBackendsPath = "/api/config/backends"
)

func chatConfigStoredProposal(t *testing.T, resp map[string]any) map[string]any {
	t.Helper()
	p, ok := resp["config_proposal"].(map[string]any)
	if !ok {
		t.Fatalf("no config_proposal in %v", resp)
	}
	return p
}

func TestChatConfigHive_GovernorExplainModeProposedAndApplied(t *testing.T) {
	s, deps, _ := chatConfigServer(t, `{"section":"governor","set":{"explain_mode":"brief"},"why":"Short explanations."}`)
	p := chatConfigStoredProposal(t, chatConfigAsk(t, s, "set the governor explain mode to brief", true))
	if p["scope"] != "hive" || p["section"] != "governor" || p["field"] != "explain_mode" || p["before"] != "" || p["after"] != "brief" {
		t.Fatalf("proposal = %v", p)
	}
	if aff, _ := p["affects"].([]any); len(aff) != 1 || aff[0] != "scanner" {
		t.Fatalf("affects = %v, want [scanner]", p["affects"])
	}
	// The proposal alone writes nothing: only the Apply click does.
	if deps.Config.Governor.ExplainMode != "" {
		t.Fatalf("explain_mode changed to %q by a proposal", deps.Config.Governor.ExplainMode)
	}
	id := p["id"].(string)
	if rec := chatConfigApplyPut(s, chatConfigGovernorPath, "", id, p["body"]); rec.Code != http.StatusOK {
		t.Fatalf("apply: %d %s", rec.Code, rec.Body.String())
	}
	if got := deps.Config.Governor.ExplainMode; got != "brief" {
		t.Fatalf("explain_mode = %q, want brief", got)
	}
	if d := agentConfigAuditDetail(t, s, "config_governor_general_advanced"); !strings.Contains(d, ", via=chat, proposal="+id) {
		t.Fatalf("apply detail = %q", d)
	}
	if chatConfigAuditCount(s, "chat_config_applied") != 1 {
		t.Fatal("want one chat_config_applied line")
	}
	// Single use.
	if rec := chatConfigApplyPut(s, chatConfigGovernorPath, "", id, p["body"]); rec.Code != http.StatusConflict {
		t.Fatalf("second apply: %d, want 409", rec.Code)
	}

	// Undo returns a reverse proposal applied through the same endpoint.
	rec := chatConfigUndo(t, s, id)
	if rec.Code != http.StatusOK {
		t.Fatalf("undo: %d %s", rec.Code, rec.Body.String())
	}
	rev := chatConfigStoredProposal(t, decodeJSON(t, rec))
	if rev["scope"] != "hive" || rev["before"] != "brief" || rev["after"] != "" || rev["reverses"] != id {
		t.Fatalf("reverse proposal = %v", rev)
	}
	if rec := chatConfigApplyPut(s, chatConfigGovernorPath, "", rev["id"].(string), rev["body"]); rec.Code != http.StatusOK {
		t.Fatalf("apply undo: %d %s", rec.Code, rec.Body.String())
	}
	if got := deps.Config.Governor.ExplainMode; got != "" {
		t.Fatalf("explain_mode after undo = %q, want empty", got)
	}
	if chatConfigAuditCount(s, "chat_config_undo") != 1 {
		t.Fatal("want one chat_config_undo line")
	}
}

func TestChatConfigHive_BackendsDenyProposedAndApplied(t *testing.T) {
	s, deps, _ := chatConfigServer(t, `{"section":"backends","set":{"deny":["claude"]}}`)
	p := chatConfigStoredProposal(t, chatConfigAsk(t, s, "update the backends to deny claude", true))
	if p["scope"] != "hive" || p["section"] != "backends" || p["field"] != "deny" || p["before"] != "" || p["after"] != "claude" {
		t.Fatalf("proposal = %v", p)
	}
	// Blast radius: scanner runs on claude, which the new policy refuses.
	if aff, _ := p["affects"].([]any); len(aff) != 1 || aff[0] != "scanner" {
		t.Fatalf("affects = %v, want [scanner]", p["affects"])
	}
	body, _ := p["body"].(map[string]any)
	if allow, _ := body["allow"].([]any); allow == nil || len(allow) != 0 {
		t.Fatalf("body allow = %v, want the current (empty) allow list", body["allow"])
	}
	if len(deps.Config.Backends.Deny) != 0 {
		t.Fatalf("deny changed to %v by a proposal", deps.Config.Backends.Deny)
	}
	id := p["id"].(string)
	// A governor proposal endpoint does not take a backends proposal.
	if rec := chatConfigApplyPut(s, chatConfigGovernorPath, "", id, map[string]any{"explain_mode": "brief"}); rec.Code != http.StatusConflict {
		t.Fatalf("apply to the wrong endpoint: %d, want 409", rec.Code)
	}
	if rec := chatConfigApplyPut(s, chatConfigBackendsPath, "", id, body); rec.Code != http.StatusOK {
		t.Fatalf("apply: %d %s", rec.Code, rec.Body.String())
	}
	if got := deps.Config.Backends.Deny; !slices.Equal(got, []string{"claude"}) || len(deps.Config.Backends.Allow) != 0 {
		t.Fatalf("backends = %+v, want deny [claude] and allow unchanged", deps.Config.Backends)
	}
	if d := agentConfigAuditDetail(t, s, "config_backends_policy"); !strings.Contains(d, ", via=chat, proposal="+id) {
		t.Fatalf("apply detail = %q", d)
	}
}

// Anything outside the allowlist is refused at proposal time and nothing is
// stored or written; backends.allow is refused on purpose.
func TestChatConfigHive_RejectsOutsideAllowlist(t *testing.T) {
	cases := []string{
		`{"section":"backends","set":{"allow":["claude"]}}`,
		`{"section":"backends","set":{"deny":["claude"],"allow":[]}}`,
		`{"section":"backends","set":{"deny":["no-such-backend"]}}`,
		`{"section":"backends","set":{"deny":"claude"}}`,
		`{"section":"governor","set":{"eval_interval_s":60}}`,
		`{"section":"governor","set":{"explain_mode":"verbose"}}`,
		`{"section":"governor","set":{"explain_mode":""}}`,
		`{"section":"hub","set":{"enabled":true}}`,
		`{"section":"github","set":{"token":"x"}}`,
	}
	for _, answer := range cases {
		s, deps, _ := chatConfigServer(t, answer)
		resp := chatConfigAsk(t, s, "set the governor explain mode", true)
		if resp["status"] != "config_proposal_rejected" || resp["config_proposal"] != nil {
			t.Fatalf("%s: resp = %v, want rejected", answer, resp)
		}
		if deps.Config.Governor.ExplainMode != "" || len(deps.Config.Backends.Allow) != 0 || len(deps.Config.Backends.Deny) != 0 {
			t.Fatalf("%s: config changed", answer)
		}
		if chatConfigAuditCount(s, "chat_config_rejected") != 1 {
			t.Fatalf("%s: want one chat_config_rejected line", answer)
		}
	}
}

// The Apply's own allowlist refuses a stored hive proposal for any other
// field, or one whose body would change backends.allow.
func TestChatConfigHiveFieldAllowed(t *testing.T) {
	s, _, _ := chatConfigServer(t, "")
	cases := []struct {
		section, field string
		body           map[string]any
		ok             bool
	}{
		{"governor", "explain_mode", map[string]any{"explain_mode": "full"}, true},
		{"backends", "deny", map[string]any{"allow": []string{}, "deny": []string{"claude"}}, true},
		{"backends", "deny", map[string]any{"allow": []string{"claude"}, "deny": []string{}}, false},
		{"backends", "allow", map[string]any{"allow": []string{"claude"}, "deny": []string{}}, false},
		{"governor", "eval_interval_s", map[string]any{"eval_interval_s": 60}, false},
		{"governor", "explain_mode", map[string]any{"explain_mode": "full", "eval_interval_s": 60}, false},
		{"governor", "token", map[string]any{"token": "x"}, false},
	}
	for _, c := range cases {
		err := s.chatConfigHiveFieldAllowed(c.section, c.field, c.body)
		if (err == nil) != c.ok {
			t.Errorf("%s.%s %v: err = %v, want ok=%v", c.section, c.field, c.body, err, c.ok)
		}
	}
	// Driven through the endpoint: a stored proposal that would change the
	// allow list is refused with 403 and nothing is written.
	now := time.Now()
	body := map[string]any{"allow": []string{"claude"}, "deny": []string{}}
	p := &chatConfigProposal{
		ID: newChatConfigProposalID(), User: "local", Scope: chatConfigScopeHive, Section: "backends", Field: "deny",
		Body: body, Hash: s.chatConfigHiveHash("backends"), Expires: now.Add(chatConfigProposalTTL),
	}
	if err := s.chatConfigProposals.add(p, now); err != nil {
		t.Fatal(err)
	}
	if rec := chatConfigApplyPut(s, chatConfigBackendsPath, "", p.ID, body); rec.Code != http.StatusForbidden {
		t.Fatalf("apply: %d %s, want 403", rec.Code, rec.Body.String())
	}
	if len(s.deps.Config.Backends.Allow) != 0 {
		t.Fatalf("allow changed to %v", s.deps.Config.Backends.Allow)
	}
}

// The card's before value comes from the stored copy, read from the config,
// never from model text; a changed setting makes the stored copy stale and
// the Apply refuses it; a body other than the stored one is refused.
func TestChatConfigHive_BeforeAfterFromStoredCopy(t *testing.T) {
	s, deps, _ := chatConfigServer(t, `{"section":"governor","set":{"explain_mode":"off"},"before":"brief","after":"full"}`)
	deps.Config.Governor.ExplainMode = "full"
	p := chatConfigStoredProposal(t, chatConfigAsk(t, s, "set the governor explain mode to off", true))
	if p["before"] != "full" || p["after"] != "off" {
		t.Fatalf("before/after = %v/%v, want full/off from the config", p["before"], p["after"])
	}
	id := p["id"].(string)
	stored, ok := s.chatConfigProposals.lookup(id, "local", time.Now())
	if !ok || stored.Before != "full" || stored.After != "off" || stored.Body["explain_mode"] != "off" {
		t.Fatalf("stored = %+v", stored)
	}
	if rec := chatConfigApplyPut(s, chatConfigGovernorPath, "", id, map[string]any{"explain_mode": "brief"}); rec.Code != http.StatusConflict {
		t.Fatalf("other body: %d, want 409", rec.Code)
	}
	deps.Config.Governor.ExplainMode = "brief"
	if rec := chatConfigApplyPut(s, chatConfigGovernorPath, "", id, p["body"]); rec.Code != http.StatusConflict {
		t.Fatalf("stale apply: %d, want 409", rec.Code)
	}
	if deps.Config.Governor.ExplainMode != "brief" {
		t.Fatalf("explain_mode = %q, a refused Apply wrote", deps.Config.Governor.ExplainMode)
	}
}

// Undo after a restart is rebuilt from the audit log, as for per-agent
// proposals.
func TestChatConfigHive_UndoFromAudit(t *testing.T) {
	s, deps, _ := chatConfigServer(t, `{"section":"governor","set":{"explain_mode":"full"}}`)
	p := chatConfigStoredProposal(t, chatConfigAsk(t, s, "set the governor explain mode to full", true))
	id := p["id"].(string)
	if rec := chatConfigApplyPut(s, chatConfigGovernorPath, "", id, p["body"]); rec.Code != http.StatusOK {
		t.Fatalf("apply: %d %s", rec.Code, rec.Body.String())
	}
	s.chatConfigProposals.drop(id)
	rec := chatConfigUndo(t, s, id)
	if rec.Code != http.StatusOK {
		t.Fatalf("undo from audit: %d %s", rec.Code, rec.Body.String())
	}
	rev := chatConfigStoredProposal(t, decodeJSON(t, rec))
	if rev["scope"] != "hive" || rev["after"] != "" {
		t.Fatalf("reverse proposal = %v", rev)
	}
	if rec := chatConfigApplyPut(s, chatConfigGovernorPath, "", rev["id"].(string), rev["body"]); rec.Code != http.StatusOK {
		t.Fatalf("apply undo: %d %s", rec.Code, rec.Body.String())
	}
	if deps.Config.Governor.ExplainMode != "" {
		t.Fatalf("explain_mode after undo = %q", deps.Config.Governor.ExplainMode)
	}
}

// The UI half: a hive card shows the blast radius and offers no agent
// dialog; Apply goes to the governor or backends settings endpoint.
func TestChatRendersHiveConfigProposalCard(t *testing.T) {
	html := indexHTML(t)
	card := jsFunctionBody(t, html, "function chatConfigProposalCardHtml(p)")
	for _, want := range []string{"p.scope === 'hive'", "p.affects", "Affects no agent right now.", "escapeHtml(affects.join(', '))"} {
		if !strings.Contains(card, want) {
			t.Errorf("chatConfigProposalCardHtml does not contain %q", want)
		}
	}
	url := jsFunctionBody(t, html, "function chatConfigProposalApplyUrl(p)")
	for _, want := range []string{"'" + chatConfigBackendsPath + "'", "'" + chatConfigGovernorPath + "'"} {
		if !strings.Contains(url, want) {
			t.Errorf("chatConfigProposalApplyUrl does not contain %q", want)
		}
	}
	apply := jsFunctionBody(t, html, "async function chatApplyConfigProposal(card, p)")
	if !strings.Contains(apply, "fetch(chatConfigProposalApplyUrl(p)") {
		t.Error("chatApplyConfigProposal does not use chatConfigProposalApplyUrl")
	}
}
