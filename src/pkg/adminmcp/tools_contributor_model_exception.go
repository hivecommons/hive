package adminmcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

const (
	WriteOpContributorModelException      = "contributor.model_exception"
	WriteOpContributorModelExceptionClear = "contributor.model_exception_clear"

	// Internal reads used only by the write operations.
	ContributorModelExceptionStateRead = "contributor_model_exception_state"
	ContributorModelExceptionRunsRead  = "contributor_model_exception_runs"

	modelExceptionRunLimit = 100
)

type contributorModelExceptionOp struct{ clear bool }

func (op contributorModelExceptionOp) Name() string {
	if op.clear {
		return WriteOpContributorModelExceptionClear
	}
	return WriteOpContributorModelException
}

func (op contributorModelExceptionOp) Description() string {
	if op.clear {
		return "Clear one contributor's model and reasoning effort exception. Owner only. Preview shows the stored exception. Confirmation refuses a stale preview and reads the exception back."
	}
	return "Grant or replace one contributor's model and reasoning effort exception. Owner only. Preview shows the expiry, recent models that would pass the model filter because of the exception, and the widening. Confirmation refuses a stale preview and reads the exception back."
}

func (op contributorModelExceptionOp) InputSchema() map[string]any {
	schema := contributorIDSchema()
	props := schema["properties"].(map[string]any)
	props["contributor_id"] = map[string]any{"type": "string", "description": "Contributor GitHub login or profile ID."}
	if !op.clear {
		props["models"] = map[string]any{"type": "array", "items": stringSchema(), "description": "Model patterns to admit for this contributor. Match-all patterns are refused."}
		props["min_reasoning_effort"] = map[string]any{"type": "string", "enum": append([]string{"", config.ModelExceptionNoFloor}, config.ReasoningEffortLadder...), "description": "Replacement effort floor, none to waive the floor, or empty to inherit the hive floor."}
		props["expires_in_days"] = map[string]any{"type": "integer", "minimum": 1, "maximum": 365, "default": config.DefaultModelExceptionDays}
		props["no_expiry"] = map[string]any{"type": "boolean", "description": "Grant without expiry, overriding expires_in_days."}
		props["note"] = map[string]any{"type": "string", "description": "Optional operator note."}
	}
	return schema
}

func modelExceptionPath(args map[string]any) (string, error) {
	id := stringArg(args, "contributor_id")
	if id == "" {
		return "", fmt.Errorf("contributor_id is required")
	}
	if id == "." || strings.Contains(id, "..") || strings.ContainsAny(id, "/\\") {
		return "", fmt.Errorf("contributor_id must be a GitHub login or profile ID")
	}
	path := "/api/contributors/" + url.PathEscape(id) + "/model-exception"
	return path, CheckRequestPath(path)
}

func ContributorModelExceptionReadPath(tool string, args map[string]any) (string, error) {
	switch tool {
	case ContributorModelExceptionStateRead:
		return modelExceptionPath(args)
	case ContributorModelExceptionRunsRead:
		login := stringArg(args, "username")
		if login == "" {
			return "", fmt.Errorf("username is required to read contributor runs")
		}
		query := url.Values{
			"username": {login},
			"days":     {strconv.Itoa(contributeAdmissionStatsDays)},
			"limit":    {strconv.Itoa(modelExceptionRunLimit)},
		}
		return "/api/contribute/runs?" + query.Encode(), nil
	default:
		return "", fmt.Errorf("unsupported contributor model exception read %q", tool)
	}
}

func (op contributorModelExceptionOp) Preview(_ context.Context, args map[string]any) (WritePreview, error) {
	path, err := modelExceptionPath(args)
	if err != nil {
		return WritePreview{}, err
	}
	id := stringArg(args, "contributor_id")
	if op.clear {
		if err := rejectUnknownKeys(args, op.Name(), "contributor_id"); err != nil {
			return WritePreview{}, err
		}
		return contributorPreview(op.Name(), "Clear model exception for "+id, id, http.MethodDelete, path, nil,
			[]string{"The hive-wide admission rules apply on the contributor's next connection."},
			"No widening: clearing removes the contributor's exception.", "Confirm clearing the model exception for "+id+".")
	}

	body, expiry, err := modelExceptionGrant(args)
	if err != nil {
		return WritePreview{}, err
	}
	return contributorPreview(op.Name(), "Grant or replace model exception for "+id, id, http.MethodPut, path, body,
		[]string{"Expiry: " + expiry + ".", "The exception applies on the contributor's next connection."},
		"Widening: one contributor can bypass the hive-wide model filter or effort floor within the granted rules.",
		"Confirm granting or replacing the model exception for "+id+" with "+expiry+".")
}

func modelExceptionGrant(args map[string]any) (map[string]any, string, error) {
	if err := rejectUnknownKeys(args, WriteOpContributorModelException,
		"contributor_id", "models", "min_reasoning_effort", "expires_in_days", "no_expiry", "note"); err != nil {
		return nil, "", err
	}
	patterns, hasModels, err := stringSliceArg(args, "models")
	if err != nil {
		return nil, "", err
	}
	effort, hasEffort := args["min_reasoning_effort"].(string)
	if _, set := args["min_reasoning_effort"]; set && !hasEffort {
		return nil, "", fmt.Errorf("min_reasoning_effort must be a string")
	}
	models, effort, err := config.NormalizeModelExceptionRules(patterns, effort)
	if err != nil {
		return nil, "", err
	}
	body := map[string]any{}
	if hasModels {
		body["models"] = nilAsEmpty(models)
	}
	if hasEffort {
		body["min_reasoning_effort"] = effort
	}
	noExpiry, hasNoExpiry := boolArg(args, "no_expiry")
	if _, set := args["no_expiry"]; set {
		if !hasNoExpiry {
			return nil, "", fmt.Errorf("no_expiry must be true or false")
		}
		body["no_expiry"] = noExpiry
	}
	days := config.DefaultModelExceptionDays
	if v, set := args["expires_in_days"]; set {
		var ok bool
		days, ok = wholeNumber(v)
		if !ok || (!noExpiry && (days < 1 || days > 365)) {
			return nil, "", fmt.Errorf("expires_in_days must be a whole number between 1 and 365 (or set no_expiry)")
		}
		body["expires_in_days"] = days
	}
	if v, set := args["note"]; set {
		note, ok := v.(string)
		if !ok {
			return nil, "", fmt.Errorf("note must be a string")
		}
		body["note"] = note
	}
	if noExpiry {
		return body, "no expiry", nil
	}
	expiry := fmt.Sprintf("%d days from confirmation", days)
	if days == 1 {
		expiry = "1 day from confirmation"
	}
	return body, expiry, nil
}

type modelExceptionState struct {
	exception map[string]any
	revision  string
	login     string
	revoked   bool
}

func readModelException(ctx context.Context, provider Provider, args map[string]any) (modelExceptionState, error) {
	data, err := provider.Read(ctx, ContributorModelExceptionStateRead, args)
	if err != nil {
		return modelExceptionState{}, err
	}
	row, _ := data.(map[string]any)
	state := modelExceptionState{
		revision: stringArg(row, "revision"),
		login:    stringArg(row, "github_username"),
		revoked:  stringArg(row, "trust_tier") == "revoked",
	}
	value, present := row["model_exception"]
	state.exception, _ = value.(map[string]any)
	if !present || (value != nil && state.exception == nil) || state.revision == "" || state.login == "" {
		return modelExceptionState{}, fmt.Errorf("the hive returned an incomplete contributor model exception state")
	}
	return state, nil
}

func (op contributorModelExceptionOp) ConfirmGuard(ctx context.Context, args map[string]any, provider Provider) (string, error) {
	st, err := readModelException(ctx, provider, args)
	return st.revision, err
}

func (op contributorModelExceptionOp) ConfirmResult(ctx context.Context, args map[string]any, provider Provider) (any, error) {
	st, err := readModelException(ctx, provider, args)
	if st.exception == nil {
		return nil, err
	}
	return st.exception, err
}

func (op contributorModelExceptionOp) PreviewWithProvider(ctx context.Context, args map[string]any, provider Provider) (WritePreview, error) {
	preview, err := op.Preview(ctx, args)
	if err != nil {
		return WritePreview{}, err
	}
	st, err := readModelException(ctx, provider, args)
	if err != nil {
		return WritePreview{}, err
	}
	preview.StateFingerprint = st.revision
	preview.Request.IfMatch = st.revision
	preview.Details["before"] = nil
	if st.exception != nil {
		preview.Details["before"] = scrubPendingMap(st.exception)
	}
	preview.Details["after"] = nil
	if op.clear {
		if st.exception == nil {
			return WritePreview{}, fmt.Errorf("%s has no model exception to clear", st.login)
		}
		return preview, nil
	}

	body := preview.Request.Body.(map[string]any)
	after := map[string]any{}
	for _, key := range []string{"models", "min_reasoning_effort", "note"} {
		if v, ok := body[key]; ok {
			after[key] = v
		}
	}
	if note, ok := body["note"].(string); ok {
		after["note"] = config.NormalizeModelExceptionNote(note)
	}
	if noExpiry, _ := body["no_expiry"].(bool); noExpiry {
		after["no_expiry"] = true
	} else {
		days, ok := body["expires_in_days"].(int)
		if !ok {
			days = config.DefaultModelExceptionDays
		}
		after["expires_in_days"] = days
	}
	preview.Details["after"] = after
	models, _ := body["models"].([]string)
	preview.Effects = append(preview.Effects, modelExceptionRecentImpact(ctx, provider, st, models, preview.Details))
	return preview, nil
}

func modelExceptionRecentImpact(ctx context.Context, provider Provider, st modelExceptionState, patterns []string, details map[string]any) string {
	if st.revoked {
		return "No effect today: this contributor is revoked."
	}
	if len(patterns) == 0 {
		return "The exception only changes the reasoning effort floor."
	}
	filter, err := contributeAdmissionRead(ctx, provider)
	if err != nil {
		return fmt.Sprintf("Could not read the hive-wide model filter: %v", err)
	}
	if !filter.RejectUnknownModels {
		return "No effect on model admission today: Reject Unknown Models is off."
	}
	if !filter.filtering() {
		return "No effect on model admission today: the hive-wide model allowlist is empty."
	}
	models, err := readModelExceptionRecentModels(ctx, provider, st.login)
	if err != nil {
		return fmt.Sprintf("Could not read this contributor's recent models: %v", err)
	}
	admitted, alreadyAllowed := []string{}, []string{}
	for _, model := range models {
		if !config.MatchesModel(model, patterns) {
			continue
		}
		if filter.admits(model) {
			alreadyAllowed = append(alreadyAllowed, model)
		} else {
			admitted = append(admitted, model)
		}
	}
	details["recent_models_admitted_by_exception"] = admitted
	effect := fmt.Sprintf("Among the contributor's last %d runs within %d days, models that would pass the model filter with this exception: [%s].",
		modelExceptionRunLimit, contributeAdmissionStatsDays, listLabel(admitted))
	if len(alreadyAllowed) != 0 {
		effect += " No effect today for models the hive-wide filter already admits: [" + listLabel(alreadyAllowed) + "]."
	}
	return effect
}

func readModelExceptionRecentModels(ctx context.Context, provider Provider, login string) ([]string, error) {
	data, err := provider.Read(ctx, ContributorModelExceptionRunsRead, map[string]any{"username": login})
	if err != nil {
		return nil, err
	}
	body, _ := data.(map[string]any)
	rows, ok := body["runs"].([]any)
	if !ok {
		return nil, errors.New("unexpected contributor run history")
	}
	seen := map[string]bool{}
	var models []string
	for _, raw := range rows {
		row, _ := raw.(map[string]any)
		model, _ := row["model"].(string)
		if model != "" && !seen[model] {
			seen[model] = true
			models = append(models, model)
		}
	}
	sort.Strings(models)
	return models, nil
}
