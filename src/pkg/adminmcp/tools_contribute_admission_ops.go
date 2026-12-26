package adminmcp

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

// contribute.admission changes the contributor model filter, model notice,
// and reasoning effort floor (Governor → Hub) through the owner-only PUT
// /api/config/governor/hub the dashboard saves them with
// (hivecommons/hive#24106). The endpoint takes pointers and nil lists, so
// only the fields sent change.
//
// The preview reads settings_read section governor (hub.*), shows each named
// field before and after, says when a change has no effect, lists which
// models recent contributor runs reported would be admitted or rejected, and
// discloses loosening as widening. ConfirmGuard reads the settings again
// and refuses with ErrConfirmationStale when a named field moved.
const (
	WriteOpContributeAdmission = "contribute.admission"

	contributeAdmissionPath = "/api/config/governor/hub"

	// contributeAdmissionStatsDays is the window of contributor runs whose
	// reported models the preview checks against the new filter.
	contributeAdmissionStatsDays = 30
)

type contributeAdmissionOp struct{}

func contributeAdmissionWriteOps() []WriteOp { return []WriteOp{contributeAdmissionOp{}} }

// contributeAdmissionField is one argument and the body/read key it maps to.
type contributeAdmissionField struct {
	arg, key, kind, desc string
}

var contributeAdmissionFields = []contributeAdmissionField{
	{"allow_models", "contribute_allow_models", "list", "hub.contribute_allow_models: model name patterns (glob or /regex/) a contributor relay must match; the whole new list, [] clears it."},
	{"reject_unknown_models", "contribute_reject_unknown_models", "bool", "hub.contribute_reject_unknown_models: reject a relay whose model matches no pattern (or reports none). With it off, the allowlist rejects nobody."},
	{"model_preference", "contribute_model_preference", "groups", "hub.contribute_model_preference: who is offered tasks and rework first, by model. One group per entry, the most preferred first, patterns (as in allow_models) separated by spaces; an accepted model in no group comes last. Send the whole new list, or [] for no preference."},
	{"accepted_model_names", "contribute_accepted_model_names", "names", "hub.contribute_accepted_model_names: readable model names shown to contributors when the filter is enforced. Display only. Send the whole new list, or [] to use the allowlist-derived notice."},
	{"model_request_url", "contribute_model_request_url", "url", "hub.contribute_model_request_url: absolute HTTP or HTTPS link for requesting a model, or empty to restore the default."},
	{"min_reasoning_effort", "contribute_min_reasoning_effort", "effort", "hub.contribute_min_reasoning_effort: the lowest reasoning effort a relay may run at, one of " + strings.Join(config.ReasoningEffortLadder, ", ") + ", or empty for no floor."},
	{"reject_unknown_effort", "contribute_reject_unknown_effort", "bool", "hub.contribute_reject_unknown_effort: reject a relay whose effort cannot be ranked when a floor is set."},
}

func contributeAdmissionArgs() []string {
	out := make([]string, 0, len(contributeAdmissionFields))
	for _, f := range contributeAdmissionFields {
		out = append(out, f.arg)
	}
	return out
}

func (contributeAdmissionOp) Name() string { return WriteOpContributeAdmission }

func (contributeAdmissionOp) Description() string {
	return "Change the contributor model filter, model preference, model notice, and reasoning effort floor (Governor → Hub) through PUT " + contributeAdmissionPath +
		", the owner-only endpoint the dashboard uses. Pass only what changes: " + strings.Join(contributeAdmissionArgs(), ", ") +
		". The preview reads settings_read section governor and shows each field before and after. It flags display names and allowlist entries that do not match" +
		" and warns when an enforced regex needs display names. When the model filter changes, the preview shows which models from recent contributor runs would be admitted or rejected." +
		" It says when the change has no effect (an allowlist with reject_unknown_models off rejects nobody) and discloses clearing the list, turning rejection off, or lowering the floor as widening." +
		" The filter applies at each relay's next connection. write_confirm refuses if a named field changed after the preview, sends only changed fields, and reads the settings back."
}

func (contributeAdmissionOp) InputSchema() map[string]any {
	props := map[string]any{}
	for _, f := range contributeAdmissionFields {
		switch f.kind {
		case "list", "names", "groups":
			props[f.arg] = map[string]any{"type": "array", "items": stringSchema(), "description": f.desc}
		case "bool":
			props[f.arg] = map[string]any{"type": "boolean", "description": f.desc}
		case "url":
			props[f.arg] = map[string]any{"type": "string", "description": f.desc}
		default:
			props[f.arg] = map[string]any{"type": "string", "enum": append([]string{""}, config.ReasoningEffortLadder...), "description": f.desc}
		}
	}
	return map[string]any{"type": "object", "properties": props, "required": []string{}, "additionalProperties": false}
}

// contributeAdmissionParseArgs returns the requested value per body key.
func contributeAdmissionParseArgs(args map[string]any) (map[string]any, error) {
	if err := rejectUnknownKeys(args, WriteOpContributeAdmission, contributeAdmissionArgs()...); err != nil {
		return nil, err
	}
	out := map[string]any{}
	for _, f := range contributeAdmissionFields {
		raw, present := args[f.arg]
		if !present {
			continue
		}
		switch f.kind {
		case "list", "names", "groups":
			list, ok := reviewSettingsStrings(raw)
			if !ok {
				return nil, fmt.Errorf("%s must be a list of strings", f.arg)
			}
			if f.kind == "names" {
				// Send [] to clear the setting. The dashboard treats JSON null as omitted.
				out[f.key] = append([]string{}, config.NormalizeContributeAcceptedModelNames(list)...)
				continue
			}
			if f.kind == "groups" {
				groups, err := config.NormalizeContributeModelPreference(list)
				if err != nil {
					return nil, err
				}
				out[f.key] = groups
				continue
			}
			clean := make([]string, 0, len(list))
			for _, s := range list {
				if s = strings.TrimSpace(s); s != "" {
					clean = append(clean, s)
				}
			}
			out[f.key] = clean
		case "bool":
			b, ok := raw.(bool)
			if !ok {
				return nil, fmt.Errorf("%s must be true or false", f.arg)
			}
			out[f.key] = b
		default:
			s, ok := raw.(string)
			if !ok {
				return nil, fmt.Errorf("%s must be a string", f.arg)
			}
			normalize := config.NormalizeContributeMinReasoningEffort
			if f.kind == "url" {
				normalize = config.NormalizeContributeModelRequestURL
			}
			value, err := normalize(s)
			if err != nil {
				return nil, err
			}
			out[f.key] = value
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s names no setting: give one or more of %s", WriteOpContributeAdmission, strings.Join(contributeAdmissionArgs(), ", "))
	}
	return out, nil
}

// contributeAdmissionState is the settings as the hive holds them.
type contributeAdmissionState struct {
	AllowModels         []string `json:"contribute_allow_models"`
	RejectUnknownModels bool     `json:"contribute_reject_unknown_models"`
	ModelPreference     []string `json:"contribute_model_preference"`
	AcceptedModelNames  []string `json:"contribute_accepted_model_names"`
	ModelRequestURL     string   `json:"contribute_model_request_url"`
	MinReasoningEffort  string   `json:"contribute_min_reasoning_effort"`
	RejectUnknownEffort bool     `json:"contribute_reject_unknown_effort"`
}

func (s contributeAdmissionState) value(key string) any {
	switch key {
	case "contribute_allow_models":
		return s.AllowModels
	case "contribute_reject_unknown_models":
		return s.RejectUnknownModels
	case "contribute_model_preference":
		return s.ModelPreference
	case "contribute_accepted_model_names":
		return s.AcceptedModelNames
	case "contribute_model_request_url":
		return s.ModelRequestURL
	case "contribute_min_reasoning_effort":
		return s.MinReasoningEffort
	}
	return s.RejectUnknownEffort
}

func (s contributeAdmissionState) with(key string, v any) contributeAdmissionState {
	switch key {
	case "contribute_allow_models":
		s.AllowModels = v.([]string)
	case "contribute_reject_unknown_models":
		s.RejectUnknownModels = v.(bool)
	case "contribute_model_preference":
		s.ModelPreference = v.([]string)
	case "contribute_accepted_model_names":
		s.AcceptedModelNames = v.([]string)
	case "contribute_model_request_url":
		s.ModelRequestURL = v.(string)
	case "contribute_min_reasoning_effort":
		s.MinReasoningEffort = v.(string)
	default:
		s.RejectUnknownEffort = v.(bool)
	}
	return s
}

// filtering reports whether the model filter rejects anyone, mirroring the
// relay connect check (checkModelAllowed in pkg/dashboard).
func (s contributeAdmissionState) filtering() bool {
	return len(s.AllowModels) > 0 && s.RejectUnknownModels
}

// admits uses the same matcher as checkModelAllowed (config.MatchesModel: the
// full reported name, then the bare name). If the relay's matching rule changes, change it
// here too so the preview keeps listing exactly who the relay admits.
func (s contributeAdmissionState) admits(model string) bool {
	if !s.filtering() {
		return true
	}
	return model != "" && config.MatchesModel(model, s.AllowModels)
}

func contributeAdmissionRead(ctx context.Context, provider Provider) (contributeAdmissionState, error) {
	settings, err := readGovernorSettings(ctx, provider, "contributor admission settings")
	if err != nil {
		return contributeAdmissionState{}, err
	}
	hub, ok := settings["hub"].(map[string]any)
	if !ok {
		return contributeAdmissionState{}, missingSetting("the hub settings", "hub")
	}
	var st contributeAdmissionState
	if st.AllowModels, ok = stringsField(hub, "contribute_allow_models"); !ok {
		return st, missingSetting("the contributor model allowlist", "hub.contribute_allow_models")
	}
	if st.RejectUnknownModels, ok = boolField(hub, "contribute_reject_unknown_models"); !ok {
		return st, missingSetting("the contributor reject-unknown-models switch", "hub.contribute_reject_unknown_models")
	}
	if st.ModelPreference, ok = stringsField(hub, "contribute_model_preference"); !ok {
		return st, missingSetting("the contributor model preference", "hub.contribute_model_preference")
	}
	if st.AcceptedModelNames, ok = stringsField(hub, "contribute_accepted_model_names"); !ok {
		return st, missingSetting("the contributor accepted model names", "hub.contribute_accepted_model_names")
	}
	if st.ModelRequestURL, ok = hub["contribute_model_request_url"].(string); !ok {
		return st, missingSetting("the contributor model request URL", "hub.contribute_model_request_url")
	}
	if st.MinReasoningEffort, ok = hub["contribute_min_reasoning_effort"].(string); !ok {
		return st, missingSetting("the contributor reasoning effort floor", "hub.contribute_min_reasoning_effort")
	}
	if st.RejectUnknownEffort, ok = boolField(hub, "contribute_reject_unknown_effort"); !ok {
		return st, missingSetting("the contributor reject-unknown-effort switch", "hub.contribute_reject_unknown_effort")
	}
	return st, nil
}

// contributeAdmissionRecentModels reads the models recent contributor runs
// reported. A failed read is reported, never fatal: the preview says so.
func contributeAdmissionRecentModels(ctx context.Context, provider Provider) ([]string, error) {
	data, err := provider.Read(ctx, ToolContributorModelStatsRead, map[string]any{"days": contributeAdmissionStatsDays, "limit": MaxResultLimit})
	if err != nil {
		return nil, err
	}
	body, _ := data.(map[string]any)
	rows, _ := body["models"].([]any)
	seen := map[string]bool{}
	var out []string
	for _, r := range rows {
		m, _ := r.(map[string]any)
		name, _ := m["model"].(string)
		if name = strings.TrimSpace(name); name != "" && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out, nil
}

func contributeAdmissionFingerprint(want map[string]any, st contributeAdmissionState) (string, error) {
	before := map[string]any{}
	for key := range want {
		before[key] = st.value(key)
	}
	return stateFingerprint(before)
}

func (contributeAdmissionOp) Preview(_ context.Context, args map[string]any) (WritePreview, error) {
	if _, err := contributeAdmissionParseArgs(args); err != nil {
		return WritePreview{}, err
	}
	return unreadSettingsPreview(WriteOpContributeAdmission, "Governor → Hub contributor admission", contributeAdmissionPath, "contributor admission settings"), nil
}

func (contributeAdmissionOp) ConfirmGuard(ctx context.Context, args map[string]any, provider Provider) (string, error) {
	want, err := contributeAdmissionParseArgs(args)
	if err != nil {
		return "", err
	}
	st, err := contributeAdmissionRead(ctx, provider)
	if err != nil {
		return "", err
	}
	return contributeAdmissionFingerprint(want, st)
}

func (contributeAdmissionOp) ConfirmResult(ctx context.Context, args map[string]any, provider Provider) (any, error) {
	want, err := contributeAdmissionParseArgs(args)
	if err != nil {
		return nil, err
	}
	st, err := contributeAdmissionRead(ctx, provider)
	if err != nil {
		return nil, err
	}
	after := map[string]any{}
	for key := range want {
		after[key] = st.value(key)
	}
	return after, nil
}

func (contributeAdmissionOp) PreviewWithProvider(ctx context.Context, args map[string]any, provider Provider) (WritePreview, error) {
	want, err := contributeAdmissionParseArgs(args)
	if err != nil {
		return WritePreview{}, err
	}
	before, err := contributeAdmissionRead(ctx, provider)
	if err != nil {
		return WritePreview{}, err
	}
	after := before
	body := map[string]any{}
	var changes []settingChange
	var unchanged []string
	for _, f := range contributeAdmissionFields {
		v, named := want[f.key]
		if !named {
			continue
		}
		was := before.value(f.key)
		if compactJSON(was) == compactJSON(v) {
			unchanged = append(unchanged, f.key)
			continue
		}
		after = after.with(f.key, v)
		body[f.key] = v
		c := settingChange{Field: f.key, Before: was, After: v}
		if f.kind == "effort" {
			c.Before, c.After = effortLabel(was.(string)), effortLabel(v.(string))
		}
		changes = append(changes, c)
	}
	if len(changes) == 0 {
		return WritePreview{}, fmt.Errorf("%s changes nothing: %s already as requested", WriteOpContributeAdmission, listLabel(unchanged))
	}
	fingerprint, err := contributeAdmissionFingerprint(want, before)
	if err != nil {
		return WritePreview{}, err
	}
	fields := make([]string, 0, len(changes))
	effects := make([]string, 0, len(changes)+8)
	for _, c := range changes {
		fields = append(fields, c.Field)
		effects = append(effects, c.effect())
	}
	details := map[string]any{"fields": fields, "changes": changeDetails(changes)}
	effects = append(effects, contributeAdmissionNoEffect(after)...)
	effects = append(effects, contributeAdmissionModelNoticeWarnings(after, details)...)
	if _, modelChange := body["contribute_allow_models"]; modelChange || body["contribute_reject_unknown_models"] != nil {
		effects = append(effects, contributeAdmissionModelImpact(ctx, provider, after, details))
	}
	if body["contribute_model_preference"] != nil {
		effects = append(effects, contributeAdmissionPreferenceImpact(ctx, provider, after, details),
			"The model preference applies at the next hand-out, to relays already connected too. It admits and rejects nobody.")
	}
	effects = append(effects,
		"Hive sends PUT "+contributeAdmissionPath+" with only the fields listed here; every other hub setting is kept.",
		"The filter applies when a contributor relay next connects. Relays already connected are not disconnected and keep their current work.",
		"The endpoint is owner only, validates the change and saves it; its refusals come back unchanged. write_confirm refuses if a named field changed after the preview, then reads the settings back.",
	)
	if len(unchanged) > 0 {
		effects = append(effects, "Already as requested, so not sent: "+strings.Join(unchanged, ", ")+".")
		details["unchanged"] = unchanged
	}
	return WritePreview{
		Operation:           WriteOpContributeAdmission,
		Summary:             "Change contributor admission: " + strings.Join(fields, ", "),
		Target:              "Governor → Hub contributor admission",
		Request:             WriteRequest{Method: http.MethodPut, Path: contributeAdmissionPath, Body: body},
		Effects:             effects,
		WideningDisclosure:  contributeAdmissionDisclosure(before, after),
		ConfirmationMessage: "Confirm changing contributor admission: " + strings.Join(effects[:len(changes)], "; ") + ".",
		Details:             details,
		StateFingerprint:    fingerprint,
	}, nil
}

func effortLabel(s string) string {
	if s == "" {
		return "no floor"
	}
	return s
}

// contributeAdmissionNoEffect names settings that will hold but reject nobody.
func contributeAdmissionNoEffect(after contributeAdmissionState) []string {
	var out []string
	if len(after.AllowModels) > 0 && !after.RejectUnknownModels {
		out = append(out, "No effect: contribute_allow_models is set but contribute_reject_unknown_models is off, so the allowlist rejects nobody.")
	}
	if after.RejectUnknownModels && len(after.AllowModels) == 0 {
		out = append(out, "No effect: contribute_reject_unknown_models is on but contribute_allow_models is empty, so no relay is rejected for its model.")
	}
	if after.RejectUnknownEffort && after.MinReasoningEffort == "" {
		out = append(out, "No effect: contribute_reject_unknown_effort is on but no effort floor is set, so no relay is rejected for its effort.")
	}
	return out
}

// contributeAdmissionModelNoticeWarnings uses the same checks as the Model
// Filter settings, with the values the hive would hold after confirmation.
func contributeAdmissionModelNoticeWarnings(after contributeAdmissionState, details map[string]any) []string {
	hub := config.HubConfig{
		ContributeAllowModels:         after.AllowModels,
		ContributeRejectUnknownModels: after.RejectUnknownModels,
		ContributeAcceptedModelNames:  after.AcceptedModelNames,
	}
	unmatched, uncovered := hub.ContributeAcceptedModelNamesDrift()
	var effects []string
	if len(unmatched) > 0 {
		details["contribute_accepted_model_names_unmatched"] = unmatched
		effects = append(effects, "Display names that match no allowlist entry: "+listLabel(unmatched)+".")
	}
	if len(uncovered) > 0 {
		details["contribute_allow_models_without_display_name"] = uncovered
		effects = append(effects, "Allowlist entries without a display name: "+listLabel(uncovered)+".")
	}
	if warning := hub.ContributeModelNamesWarning(); warning != "" {
		details["contribute_model_names_warning"] = warning
		effects = append(effects, warning)
	}
	return effects
}

// contributeAdmissionModelImpact lists which models recent contributor runs
// reported the new filter admits and rejects.
func contributeAdmissionModelImpact(ctx context.Context, provider Provider, after contributeAdmissionState, details map[string]any) string {
	models, err := contributeAdmissionRecentModels(ctx, provider)
	if err != nil {
		return fmt.Sprintf("The models recent contributor runs reported could not be read (%v), so this preview cannot say which working relays the filter would reject.", err)
	}
	if len(models) == 0 {
		return fmt.Sprintf("No contributor runs in the last %d days reported a model, so this preview cannot say which relays the filter would reject.", contributeAdmissionStatsDays)
	}
	admitted, rejected := []string{}, []string{}
	for _, m := range models {
		if after.admits(m) {
			admitted = append(admitted, m)
		} else {
			rejected = append(rejected, m)
		}
	}
	details["recent_models_admitted"] = admitted
	details["recent_models_rejected"] = rejected
	line := fmt.Sprintf("Models contributor runs reported in the last %d days: admitted %s; rejected %s.", contributeAdmissionStatsDays, "["+listLabel(admitted)+"]", "["+listLabel(rejected)+"]")
	if len(rejected) > 0 {
		line += " Relays running a rejected model are refused at their next connection."
	}
	return line
}

// contributeAdmissionPreferenceImpact lists which preference group each model
// that recent contributor runs reported falls in.
func contributeAdmissionPreferenceImpact(ctx context.Context, provider Provider, after contributeAdmissionState, details map[string]any) string {
	if len(after.ModelPreference) == 0 {
		return "No model is preferred: every accepted model is offered work the same way."
	}
	models, err := contributeAdmissionRecentModels(ctx, provider)
	if err != nil {
		return fmt.Sprintf("The models recent contributor runs reported could not be read (%v), so this preview cannot say which group each falls in.", err)
	}
	groups := make([][]string, len(after.ModelPreference)+1)
	for _, m := range models {
		rank := config.ModelPreferenceRank(m, after.ModelPreference)
		groups[rank] = append(groups[rank], m)
	}
	details["recent_models_by_preference"] = groups
	parts := make([]string, 0, len(groups))
	for i, g := range groups {
		name := fmt.Sprintf("group %d", i+1)
		if i == len(after.ModelPreference) {
			name = "no group (last)"
		}
		parts = append(parts, name+" ["+listLabel(g)+"]")
	}
	return fmt.Sprintf("Models contributor runs reported in the last %d days: %s.", contributeAdmissionStatsDays, strings.Join(parts, "; "))
}

// contributeAdmissionDisclosure states loosening as widening.
func contributeAdmissionDisclosure(before, after contributeAdmissionState) string {
	var widen []string
	if before.filtering() {
		switch {
		case !after.filtering() && len(after.AllowModels) == 0:
			widen = append(widen, "the model allowlist is cleared, so relays running any model are admitted")
		case !after.filtering():
			widen = append(widen, "contribute_reject_unknown_models turns off, so relays running any model are admitted")
		default:
			if added := newPatterns(before.AllowModels, after.AllowModels); len(added) > 0 {
				widen = append(widen, "the model allowlist gains "+listLabel(added)+", so more models may be admitted")
			}
		}
	}
	if b, a := config.ReasoningEffortRank(before.MinReasoningEffort), config.ReasoningEffortRank(after.MinReasoningEffort); b >= 0 && a < b {
		widen = append(widen, fmt.Sprintf("the effort floor drops from %s to %s, so relays at lower reasoning effort are admitted", before.MinReasoningEffort, effortLabel(after.MinReasoningEffort)))
	}
	if before.RejectUnknownEffort && !after.RejectUnknownEffort && after.MinReasoningEffort != "" {
		widen = append(widen, "contribute_reject_unknown_effort turns off, so relays whose effort cannot be ranked are admitted")
	}
	const never = " This operation disconnects, merges and closes nothing itself."
	if len(widen) == 0 {
		return "No widening: no relay is admitted that the current settings reject." + never
	}
	return "Widening: " + strings.Join(widen, "; ") + "." + never
}

func newPatterns(before, after []string) []string {
	had := map[string]bool{}
	for _, p := range before {
		had[p] = true
	}
	var out []string
	for _, p := range after {
		if !had[p] {
			out = append(out, p)
		}
	}
	return out
}
