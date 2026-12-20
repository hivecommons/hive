package adminmcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

// contribute.clanker_grant gives, changes or removes one contributor's grant
// to run one hive agent role, through the owner-only PUT
// /api/config/governor/hub the dashboard uses. The endpoint replaces the whole
// list, so the operation merges the one grant onto the list it reads.
const (
	WriteOpClankerGrant = "contribute.clanker_grant"

	clankerGrantPath = "/api/config/governor/hub"
)

type clankerGrantOp struct{}

type clankerGrant struct {
	Login      string `json:"login"`
	Role       string `json:"role"`
	MaxRunners int    `json:"max_runners,omitempty"`
}

type clankerGrantArgs struct {
	clankerGrant
	granted    bool
	capSent    bool
	permitRole bool
}

type clankerGrantState struct {
	Roles  []string       `json:"clanker_agent_roles"`
	Grants []clankerGrant `json:"clanker_agent_grants"`
}

func (clankerGrantOp) Name() string { return WriteOpClankerGrant }

func (clankerGrantOp) Description() string {
	return "Give, change or remove one contributor's grant to run one hive agent role in a ClankeR, through PUT " + clankerGrantPath +
		", the owner-only endpoint the dashboard uses. Args: login, role, granted (true gives or changes the grant, false removes it), max_runners (0 means no cap; omitted keeps the current cap)," +
		" and permit_role (true also adds the role to hub.clanker_agent_roles when it is not there). The preview reads settings_read section governor and shows the grant before and after." +
		" Removing a grant closes that contributor's live runners of the role. write_confirm refuses if the roles or grants changed after the preview."
}

func (clankerGrantOp) InputSchema() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{
		"login":       map[string]any{"type": "string", "description": "The contributor's GitHub login."},
		"role":        map[string]any{"type": "string", "description": "One configured hive agent role. supervisor is refused."},
		"granted":     map[string]any{"type": "boolean", "description": "true gives or changes the grant; false removes it."},
		"max_runners": map[string]any{"type": "integer", "minimum": 0, "description": "Most runners this login may have on this role at once; 0 means no cap."},
		"permit_role": map[string]any{"type": "boolean", "description": "Also allow ClankeRs to run this role when hub.clanker_agent_roles does not list it."},
	}, "required": []string{"login", "role", "granted"}, "additionalProperties": false}
}

func clankerGrantParseArgs(args map[string]any) (clankerGrantArgs, error) {
	var out clankerGrantArgs
	if err := rejectUnknownKeys(args, WriteOpClankerGrant, "login", "role", "granted", "max_runners", "permit_role"); err != nil {
		return out, err
	}
	login, _ := args["login"].(string)
	role, _ := args["role"].(string)
	out.Login = strings.ToLower(strings.TrimSpace(login))
	out.Role = strings.ToLower(strings.TrimSpace(role))
	if out.Login == "" || out.Role == "" {
		return out, fmt.Errorf("login and role are required")
	}
	if out.Role == config.ClankerRoleSupervisor {
		return out, fmt.Errorf("supervisor is never runnable by a ClankeR")
	}
	var ok bool
	if out.granted, ok = args["granted"].(bool); !ok {
		return out, fmt.Errorf("granted must be true or false")
	}
	if raw, present := args["permit_role"]; present {
		if out.permitRole, ok = raw.(bool); !ok {
			return out, fmt.Errorf("permit_role must be true or false")
		}
	}
	var err error
	if out.MaxRunners, out.capSent, err = optionalNonNegativeIntArg(args, "max_runners"); err != nil {
		return out, err
	}
	if !out.granted && (out.capSent || out.permitRole) {
		return out, fmt.Errorf("max_runners and permit_role apply only when granted is true")
	}
	return out, nil
}

func clankerGrantRead(ctx context.Context, provider Provider) (clankerGrantState, error) {
	var st clankerGrantState
	settings, err := readGovernorSettings(ctx, provider, "ClankeR role grants")
	if err != nil {
		return st, err
	}
	hub, ok := settings["hub"].(map[string]any)
	if !ok {
		return st, missingSetting("the hub settings", "hub")
	}
	if st.Roles, ok = stringsField(hub, "clanker_agent_roles"); !ok {
		return st, missingSetting("the ClankeR role list", "hub.clanker_agent_roles")
	}
	raw, present := hub["clanker_agent_grants"]
	if !present {
		return st, missingSetting("the ClankeR role grants", "hub.clanker_agent_grants")
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(data, &st.Grants); err != nil {
		return st, fmt.Errorf("the current ClankeR role grants could not be understood: %w; nothing was previewed", err)
	}
	return st, nil
}

func (g *clankerGrant) label() string {
	if g == nil {
		return "no grant"
	}
	if g.MaxRunners == 0 {
		return "granted, no runner cap"
	}
	return fmt.Sprintf("granted, at most %d runners", g.MaxRunners)
}

func (clankerGrantOp) Preview(_ context.Context, args map[string]any) (WritePreview, error) {
	if _, err := clankerGrantParseArgs(args); err != nil {
		return WritePreview{}, err
	}
	return unreadSettingsPreview(WriteOpClankerGrant, "Governor → Hub ClankeR role grants", clankerGrantPath, "ClankeR role grants"), nil
}

func (clankerGrantOp) ConfirmGuard(ctx context.Context, args map[string]any, provider Provider) (string, error) {
	if _, err := clankerGrantParseArgs(args); err != nil {
		return "", err
	}
	st, err := clankerGrantRead(ctx, provider)
	if err != nil {
		return "", err
	}
	return stateFingerprint(st)
}

func (clankerGrantOp) ConfirmResult(ctx context.Context, _ map[string]any, provider Provider) (any, error) {
	return clankerGrantRead(ctx, provider)
}

func (clankerGrantOp) PreviewWithProvider(ctx context.Context, args map[string]any, provider Provider) (WritePreview, error) {
	want, err := clankerGrantParseArgs(args)
	if err != nil {
		return WritePreview{}, err
	}
	st, err := clankerGrantRead(ctx, provider)
	if err != nil {
		return WritePreview{}, err
	}
	fingerprint, err := stateFingerprint(st)
	if err != nil {
		return WritePreview{}, err
	}
	var before, after *clankerGrant
	grants := []any{}
	for _, g := range st.Grants {
		if strings.EqualFold(g.Login, want.Login) && strings.EqualFold(g.Role, want.Role) {
			held := g
			before = &held
			continue
		}
		grants = append(grants, g)
	}
	body := map[string]any{}
	permitted := false
	for _, role := range st.Roles {
		permitted = permitted || strings.EqualFold(role, want.Role)
	}
	if want.granted {
		next := want.clankerGrant
		if !want.capSent && before != nil {
			next.MaxRunners = before.MaxRunners
		}
		after = &next
		grants = append(grants, next)
		if !permitted {
			if !want.permitRole {
				return WritePreview{}, fmt.Errorf("hub.clanker_agent_roles does not allow ClankeRs to run %s; pass permit_role true to add it", want.Role)
			}
			body["clanker_agent_roles"] = append(append([]string{}, st.Roles...), want.Role)
		}
	}
	if before.label() == after.label() && len(body) == 0 {
		return WritePreview{}, fmt.Errorf("%s changes nothing: %s on %s is already %s", WriteOpClankerGrant, want.Login, want.Role, after.label())
	}
	body["clanker_agent_grants"] = grants
	effects := []string{fmt.Sprintf("%s on %s: %s → %s", want.Login, want.Role, before.label(), after.label())}
	if body["clanker_agent_roles"] != nil {
		effects = append(effects, "ClankeRs may now run "+want.Role+" (added to hub.clanker_agent_roles). Each contributor still needs a grant.")
	}
	disclosure := "No widening: this removes or tightens one contributor's grant."
	switch {
	case after == nil:
		effects = append(effects, "That contributor's live runners of this role are disconnected as soon as this is saved.")
	case before == nil:
		disclosure = "Widening: " + want.Login + " may run the " + want.Role + " role on their own machine, if they also meet the role's trust tier."
	case after.MaxRunners == 0 || (before.MaxRunners > 0 && after.MaxRunners > before.MaxRunners):
		disclosure = "Widening: " + want.Login + " may have more " + want.Role + " runners at once."
	}
	effects = append(effects, "Every other grant is kept. The endpoint is owner only and its refusals come back unchanged.")
	return WritePreview{
		Operation:           WriteOpClankerGrant,
		Summary:             "Change " + want.Login + "'s ClankeR grant for " + want.Role,
		Target:              "Governor → Hub ClankeR role grants",
		Request:             WriteRequest{Method: http.MethodPut, Path: clankerGrantPath, Body: body},
		Effects:             effects,
		WideningDisclosure:  disclosure,
		ConfirmationMessage: "Confirm: " + effects[0] + ".",
		Details:             map[string]any{"before": before, "after": after},
		StateFingerprint:    fingerprint,
	}, nil
}
