package dashboard

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// Chat config assist, hive-wide fields (issue #23516, part of RFC #23416).
// Besides one field of one agent, a proposal may set one of a small, fixed
// set of hive-wide fields:
//
//   - governor.explain_mode, applied through PUT
//     /api/config/governor/general-advanced as {"explain_mode": v};
//   - backends.deny, applied through PUT /api/config/backends as the new deny
//     list with the current allow list unchanged.
//
// backends.allow is left out on purpose: a non-empty allow list refuses
// every backend not on it, so one proposal could redirect the placements of
// every agent. Everything else under governor.* and backends.* is refused.
//
// A hive-wide proposal uses the same store, TTL, rate limit, per-user caps,
// owner check, X-Hive-Chat-Proposal binding check, audit lines and Undo as a
// per-agent one. Its card names the agents the change reaches (Affects).

// chatConfigScopeHive marks a proposal for a hive-wide field.
const chatConfigScopeHive = "hive"

// chatConfigMaxDeny bounds the backends.deny list a proposal may set.
const chatConfigMaxDeny = 16

// chatConfigHiveAuditActions is the audit action of each hive-wide settings
// endpoint a proposal applies through.
var chatConfigHiveAuditActions = map[string]string{
	"governor": "config_governor_general_advanced",
	"backends": "config_backends_policy",
}

// chatConfigIsHiveSection reports whether section names hive-wide settings.
func chatConfigIsHiveSection(section string) bool {
	_, ok := chatConfigHiveAuditActions[section]
	return ok
}

// chatConfigHiveRow is the hive-wide allowlisted values in the turn input.
type chatConfigHiveRow struct {
	ExplainMode   string   `json:"governor_explain_mode"`
	ExplainModes  []string `json:"allowed_explain_modes"`
	BackendsAllow []string `json:"backends_allow"`
	BackendsDeny  []string `json:"backends_deny"`
	Backends      []string `json:"known_backends"`
}

func (s *Server) chatConfigHiveInput() chatConfigHiveRow {
	cfg := s.deps.Config
	return chatConfigHiveRow{
		ExplainMode:   cfg.Governor.ExplainMode,
		ExplainModes:  []string{"", config.ExplainModeOff, config.ExplainModeBrief, config.ExplainModeFull},
		BackendsAllow: chatConfigNonNil(cfg.Backends.Allow),
		BackendsDeny:  chatConfigNonNil(cfg.Backends.Deny),
		Backends:      config.SupportedBackends(),
	}
}

func chatConfigNonNil(list []string) []string {
	return append([]string{}, list...)
}

// chatConfigSplitList reads a backends list in the proposal's before/after
// form: names joined by "," (no space, so an audit detail stays parseable).
func chatConfigSplitList(v string) []string {
	return trimNonEmpty(strings.Split(v, ","))
}

// chatConfigHiveHash is the hash of a hive-wide section as it is now, stored
// with the proposal and compared on Apply and Undo. For backends it covers
// both lists, so an Apply also refuses an allow list changed since.
func (s *Server) chatConfigHiveHash(section string) string {
	cfg := s.deps.Config
	var v any
	switch section {
	case "governor":
		v = map[string]string{"explain_mode": cfg.Governor.ExplainMode}
	case "backends":
		v = map[string][]string{"allow": chatConfigNonNil(cfg.Backends.Allow), "deny": chatConfigNonNil(cfg.Backends.Deny)}
	}
	raw, _ := json.Marshal(map[string]any{"section": section, "values": v})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// chatConfigHiveFieldValue is the current value of a hive-wide field in the
// proposal's before/after form.
func (s *Server) chatConfigHiveFieldValue(section, field string) string {
	cfg := s.deps.Config
	switch {
	case section == "governor" && field == "explain_mode":
		return cfg.Governor.ExplainMode
	case section == "backends" && field == "deny":
		return strings.Join(cfg.Backends.Deny, ",")
	}
	return ""
}

// chatConfigHiveBody validates value for a hive-wide field and returns the
// settings endpoint body that sets it. A backends body carries the current
// allow list unchanged.
func (s *Server) chatConfigHiveBody(section, field, value string) (map[string]any, error) {
	cfg := s.deps.Config
	switch {
	case section == "governor" && field == "explain_mode":
		if !config.ValidateExplainMode(value) {
			return nil, fmt.Errorf("explain_mode must be %s, %s, %s or empty", config.ExplainModeOff, config.ExplainModeBrief, config.ExplainModeFull)
		}
		return map[string]any{"explain_mode": value}, nil
	case section == "backends" && field == "deny":
		deny := chatConfigSplitList(value)
		if len(deny) > chatConfigMaxDeny {
			return nil, fmt.Errorf("backends.deny may list at most %d backends", chatConfigMaxDeny)
		}
		for _, b := range deny {
			if err := cfg.Governor.ValidateBackend(b); err != nil {
				return nil, err
			}
		}
		return map[string]any{"allow": chatConfigNonNil(cfg.Backends.Allow), "deny": chatConfigNonNil(deny)}, nil
	}
	return nil, fmt.Errorf("field %q of section %q cannot be changed from chat", chatTruncate(field, 64), chatTruncate(section, 32))
}

// chatConfigHiveAffects is the blast radius of setting a hive-wide field to
// value: for governor.explain_mode the agents without their own explain_mode,
// for backends.deny the agents whose current backend (live override
// included) the new policy refuses.
func (s *Server) chatConfigHiveAffects(section, field, value string) []string {
	cfg := s.deps.Config
	out := []string{}
	switch {
	case section == "governor" && field == "explain_mode":
		for name, a := range cfg.Agents {
			if strings.TrimSpace(a.ExplainMode) == "" {
				out = append(out, name)
			}
		}
	case section == "backends" && field == "deny":
		policy := config.BackendsConfig{Allow: cfg.Backends.Allow, Deny: chatConfigSplitList(value)}
		for name, a := range cfg.Agents {
			if !policy.Allowed(s.chatConfigAgentValues(name, a).Backend) {
				out = append(out, name)
			}
		}
	}
	sort.Strings(out)
	return out
}

// chatConfigHiveEffect is the side-effect line the card shows.
func chatConfigHiveEffect(section string) string {
	switch section {
	case "governor":
		return "Hive-wide default for every agent without its own explain_mode; their next session picks it up."
	case "backends":
		return "Hive-wide: no agent can be placed on a denied backend from now on. Agents already running on one are listed and are not moved."
	}
	return ""
}

// checkChatConfigHiveReply checks a model reply for a hive-wide section and
// returns the proposal to store (without id, user or expiry), or the reason
// it is refused. Only the allowlisted fields pass.
func (s *Server) checkChatConfigHiveReply(rep chatConfigReply) (*chatConfigProposal, error) {
	if len(rep.Set) != 1 {
		return nil, errors.New("a proposal must set exactly one field")
	}
	var field string
	var raw json.RawMessage
	for k, v := range rep.Set {
		field, raw = k, v
	}
	p := &chatConfigProposal{Scope: chatConfigScopeHive, Section: rep.Section, Field: field}
	switch rep.Section {
	case "governor":
		if field != "explain_mode" {
			return nil, fmt.Errorf("field %q is not allowed in section governor", chatTruncate(field, 64))
		}
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, errors.New("governor.explain_mode value must be a string")
		}
		p.After = strings.TrimSpace(value)
	case "backends":
		if field != "deny" {
			return nil, fmt.Errorf("field %q is not allowed in section backends; only deny can be proposed", chatTruncate(field, 64))
		}
		var list []string
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, errors.New("backends.deny value must be a list of backend names")
		}
		list = trimNonEmpty(list)
		for _, b := range list {
			if strings.Contains(b, ",") {
				return nil, fmt.Errorf("backend name %q is not valid", chatTruncate(b, 64))
			}
		}
		p.After = strings.Join(list, ",")
	default:
		return nil, fmt.Errorf("section %q is not allowed", chatTruncate(rep.Section, 64))
	}
	body, err := s.chatConfigHiveBody(p.Section, p.Field, p.After)
	if err != nil {
		return nil, err
	}
	p.Before = s.chatConfigHiveFieldValue(p.Section, p.Field)
	if p.Before == p.After {
		return nil, errors.New("the proposed value equals the current value")
	}
	p.Body = body
	p.Affects = s.chatConfigHiveAffects(p.Section, p.Field, p.After)
	p.Effect = chatConfigHiveEffect(p.Section)
	p.Why = chatTruncate(strings.Join(strings.Fields(rep.Why), " "), chatConfigMaxWhy)
	p.Hash = s.chatConfigHiveHash(p.Section)
	return p, nil
}

// chatConfigHiveFieldAllowed is the Apply's own allowlist for a hive-wide
// proposal: governor.explain_mode set by a body with only that key, or
// backends.deny set by an allow+deny body whose allow list is the current
// one, so a chat Apply never changes backends.allow.
func (s *Server) chatConfigHiveFieldAllowed(section, field string, body map[string]any) error {
	if err := chatConfigNoSeedOrSecret(section, field, body); err != nil {
		return err
	}
	switch {
	case section == "governor" && field == "explain_mode":
		if _, ok := body["explain_mode"]; ok && len(body) == 1 {
			return nil
		}
	case section == "backends" && field == "deny":
		_, hasDeny := body["deny"]
		allow, hasAllow := body["allow"]
		if hasDeny && hasAllow && len(body) == 2 {
			if chatConfigCanonicalJSON(allow) != chatConfigCanonicalJSON(chatConfigNonNil(s.deps.Config.Backends.Allow)) {
				return errors.New("a chat proposal cannot change backends.allow")
			}
			return nil
		}
	default:
		return fmt.Errorf("field %q of section %q cannot be changed from chat", chatTruncate(field, 64), chatTruncate(section, 32))
	}
	return errors.New("a chat proposal must set exactly its one field")
}

// chatConfigHiveApplyBegin is chatConfigApplyBegin for a hive-wide settings
// endpoint. Callers hold agentConfigMu and pass the raw request body.
func (s *Server) chatConfigHiveApplyBegin(w http.ResponseWriter, r *http.Request, section string, raw json.RawMessage) (*chatConfigApply, bool) {
	if strings.TrimSpace(r.Header.Get(chatConfigProposalHeader)) == "" {
		return nil, true
	}
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	return s.chatConfigApplyBind(w, r, chatConfigScopeHive, "", section, body)
}

// chatConfigHiveUndo builds the reverse proposal of an applied hive-wide
// proposal. Callers hold agentConfigMu.
func (s *Server) chatConfigHiveUndo(w http.ResponseWriter, orig chatConfigProposal, user string, now time.Time) {
	hash := s.chatConfigHiveHash(orig.Section)
	if (orig.AppliedHash != "" && hash != orig.AppliedHash) ||
		(orig.AppliedHash == "" && s.chatConfigHiveFieldValue(orig.Section, orig.Field) != orig.After) {
		jsonError(w, chatConfigUndoStaleMsg(orig.Scope), http.StatusConflict)
		return
	}
	body, err := s.chatConfigHiveBody(orig.Section, orig.Field, orig.Before)
	if err != nil {
		jsonError(w, err.Error(), http.StatusConflict)
		return
	}
	if err := s.chatConfigHiveFieldAllowed(orig.Section, orig.Field, body); err != nil {
		jsonError(w, err.Error(), http.StatusForbidden)
		return
	}
	rev := &chatConfigProposal{
		ID: newChatConfigProposalID(), User: user, Scope: chatConfigScopeHive, Section: orig.Section, Field: orig.Field,
		Before: orig.After, After: orig.Before, Effect: chatConfigHiveEffect(orig.Section),
		Affects: s.chatConfigHiveAffects(orig.Section, orig.Field, orig.Before),
		Body:    body, Hash: hash, Expires: now.Add(chatConfigProposalTTL), Reverses: orig.ID,
	}
	if err := s.chatConfigProposals.add(rev, now); err != nil {
		jsonError(w, err.Error(), http.StatusTooManyRequests)
		return
	}
	jsonResponse(w, map[string]any{"ok": true, "config_proposal": rev})
}

// chatConfigUndoStaleMsg is the 409 text for an Undo whose settings changed
// since the Apply.
func chatConfigUndoStaleMsg(scope string) string {
	if scope == chatConfigScopeHive {
		return "the hive-wide setting changed since the change was applied; undo it in the governor or backends settings"
	}
	return "the agent's settings changed since the change was applied; undo it in the agent config dialog"
}

// chatConfigIsSectionAuditAction reports whether action is the audit line of
// a settings write a proposal can be applied through.
func chatConfigIsSectionAuditAction(action string) bool {
	return strings.HasPrefix(action, "config_agent_") || slices.Contains([]string{
		chatConfigHiveAuditActions["governor"], chatConfigHiveAuditActions["backends"],
	}, action)
}
