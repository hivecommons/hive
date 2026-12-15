package adminmcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

// repository.clanker_requested: one repository's clanker-requested overrides
// (hivecommons/hive#23935), saved through PUT /api/config/governor/repos as
// repoClankerRequested, the same save the dashboard's repository rows use.
// The endpoint takes an entry as the repository's whole setting (null clears
// it), so the op merges the requested field changes onto the values the
// preview read and sends the whole entry.

const (
	WriteOpRepositoryClankerRequested = "repository.clanker_requested"

	clankerReposPath = "/api/config/governor/repos"
)

func clankerWriteOps() []WriteOp {
	return []WriteOp{clankerRepoOp{}, clankerBacklogOp{}}
}

type clankerRepoOp struct{}

// clankerAccount is one approved GitHub account: matched on ID, the login is
// display only.
type clankerAccount struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
}

// clankerRepoValue is one repository's own overrides. A nil field inherits
// the hive-wide value; a non-nil empty tier set approves no tier there.
type clankerRepoValue struct {
	Action        *string          `json:"action,omitempty"`
	ApprovedTiers *[]string        `json:"approved_tiers,omitempty"`
	ApprovedUsers []clankerAccount `json:"approved_users,omitempty"`
	CloseMessage  *string          `json:"close_message,omitempty"`
	ParkMessage   *string          `json:"park_message,omitempty"`
}

func (v clankerRepoValue) empty() bool {
	return v.Action == nil && v.ApprovedTiers == nil && len(v.ApprovedUsers) == 0 && v.CloseMessage == nil && v.ParkMessage == nil
}

// clankerHiveState is the hive-wide policy a repository inherits from.
type clankerHiveState struct {
	On            bool             `json:"on"`
	Action        string           `json:"action"`
	ApprovedTiers []string         `json:"approved_tiers"`
	ApprovedUsers []clankerAccount `json:"approved_users"`
}

// clankerRepoState is what the preview read and the confirm fingerprints:
// the repository's own overrides and the hive-wide values they fall back to.
type clankerRepoState struct {
	Repo         string           `json:"repo"`
	Hive         clankerHiveState `json:"hive"`
	Value        clankerRepoValue `json:"value"`
	projectRepos []string
}

// readClankerHive reads the hive-wide clanker-requested values from the
// governor settings read.
func readClankerHive(m map[string]any, what string) (clankerHiveState, error) {
	var h clankerHiveState
	rt, _ := m["reporterTrust"].(map[string]any)
	if rt == nil {
		return h, missingSetting(what, "reporterTrust")
	}
	var ok bool
	if h.On, ok = boolField(rt, "clankerRequested"); !ok {
		return h, missingSetting(what, "reporterTrust.clankerRequested")
	}
	if h.Action, ok = rt["clankerRequestedAction"].(string); !ok {
		return h, missingSetting(what, "reporterTrust.clankerRequestedAction")
	}
	if h.ApprovedTiers, ok = stringsField(rt, "clankerRequestedApprovedTiers"); !ok {
		return h, missingSetting(what, "reporterTrust.clankerRequestedApprovedTiers")
	}
	users, err := clankerAccountsValue(rt["clankerRequestedApprovedUsers"])
	if err != nil {
		return h, missingSetting(what, "reporterTrust.clankerRequestedApprovedUsers")
	}
	h.ApprovedUsers = users
	return h, nil
}

// clankerAccountsValue reads a [{id, login}] list; null reads as empty.
func clankerAccountsValue(raw any) ([]clankerAccount, error) {
	if raw == nil {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, errors.New("not a list")
	}
	out := make([]clankerAccount, 0, len(items))
	for _, item := range items {
		entry, _ := item.(map[string]any)
		id, okID := wholeNumber(entry["id"])
		login, okLogin := entry["login"].(string)
		if !okID || !okLogin || id <= 0 {
			return nil, errors.New("malformed account entry")
		}
		out = append(out, clankerAccount{ID: int64(id), Login: login})
	}
	return out, nil
}

// readClankerRepoValue reads a repository's own overrides from its
// repoClankerRequested entry; an entry without "value" has none.
func readClankerRepoValue(entry map[string]any, what, where string) (clankerRepoValue, error) {
	var v clankerRepoValue
	raw, present := entry["value"]
	if !present || raw == nil {
		return v, nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return v, missingSetting(what, where+".value")
	}
	for _, f := range []struct {
		key string
		dst **string
	}{{"action", &v.Action}, {"closeMessage", &v.CloseMessage}, {"parkMessage", &v.ParkMessage}} {
		if rawStr, present := m[f.key]; present {
			s, ok := rawStr.(string)
			if !ok {
				return v, missingSetting(what, where+".value."+f.key)
			}
			*f.dst = &s
		}
	}
	if _, present := m["approvedTiers"]; present {
		tiers, ok := stringsField(m, "approvedTiers")
		if !ok {
			return v, missingSetting(what, where+".value.approvedTiers")
		}
		v.ApprovedTiers = &tiers
	}
	users, err := clankerAccountsValue(m["approvedUsers"])
	if err != nil {
		return v, missingSetting(what, where+".value.approvedUsers")
	}
	v.ApprovedUsers = users
	return v, nil
}

// readClankerRepoState reads repo's overrides and the hive-wide values. A
// repository outside project.repos is refused.
func readClankerRepoState(ctx context.Context, provider Provider, repoArg string) (clankerRepoState, error) {
	const what = "clanker-requested settings"
	m, err := readGovernorSettings(ctx, provider, what)
	if err != nil {
		return clankerRepoState{}, err
	}
	st := clankerRepoState{projectRepos: stringListValueLoose(m["repos"])}
	repo, err := clankerProjectRepo(repoArg, st.projectRepos)
	if err != nil {
		return st, err
	}
	st.Repo = repo
	if st.Hive, err = readClankerHive(m, what); err != nil {
		return st, err
	}
	repos, _ := m["repoClankerRequested"].(map[string]any)
	if repos == nil {
		return st, missingSetting(what, "repoClankerRequested")
	}
	entry, _ := repos[repo].(map[string]any)
	if entry == nil {
		return st, missingSetting(what, "repoClankerRequested["+repo+"]")
	}
	st.Value, err = readClankerRepoValue(entry, what, "repoClankerRequested["+repo+"]")
	return st, err
}

// clankerProjectRepo qualifies a bare name in this hive's org and refuses a
// repository that is not in project.repos.
func clankerProjectRepo(repoArg string, projectRepos []string) (string, error) {
	repo := qualifyProjectRepo(strings.TrimSpace(repoArg), projectRepos)
	for _, full := range projectRepos {
		if strings.EqualFold(full, repo) {
			return full, nil
		}
	}
	return "", fmt.Errorf("repo: %q is not a repository in project.repos", repoArg)
}

// clankerEffective is a repository's policy in force, resolved the way
// config.ClankerRequestedPolicyForRepo resolves it.
type clankerEffective struct {
	action string
	tiers  []string
	users  []clankerAccount
}

func clankerEffectiveFor(h clankerHiveState, v clankerRepoValue) clankerEffective {
	var e clankerEffective
	switch {
	case v.Action != nil:
		e.action = clankerActionName(*v.Action)
	case h.On:
		e.action = clankerActionName(h.Action)
	default:
		e.action = string(config.ClankerActionOff)
	}
	if v.ApprovedTiers != nil {
		e.tiers = *v.ApprovedTiers
	} else {
		e.tiers = h.ApprovedTiers
	}
	e.users = append(e.users, h.ApprovedUsers...)
	for _, u := range v.ApprovedUsers {
		if !clankerHasID(e.users, u.ID) {
			e.users = append(e.users, u)
		}
	}
	return e
}

// clankerActionName reads an action the way the hive does: an unset or
// unknown value is park.
func clankerActionName(v string) string {
	v = strings.TrimSpace(v)
	for _, a := range config.KnownClankerActions {
		if v == string(a) {
			return v
		}
	}
	return string(config.ClankerActionPark)
}

// clankerActionRankString orders action names by how strictly they treat an
// unapproved author: close, then park, then report and off, which only observe.
func clankerActionRankString(action string) int {
	switch config.ClankerAction(action) {
	case config.ClankerActionClose:
		return 2
	case config.ClankerActionPark:
		return 1
	}
	return 0
}

func clankerHasID(users []clankerAccount, id int64) bool {
	return slices.ContainsFunc(users, func(u clankerAccount) bool { return u.ID == id })
}

func clankerAccountsLabel(users []clankerAccount) []string {
	out := make([]string, 0, len(users))
	for _, u := range users {
		out = append(out, fmt.Sprintf("%s (id %d)", u.Login, u.ID))
	}
	return out
}

// optionalString is a field the request names: value nil means inherit.
type optionalString struct {
	set   bool
	value *string
}

type clankerRepoRequest struct {
	repo         string
	clear        bool
	action       optionalString
	tiersSet     bool
	tiers        *[]string
	users        *listChange
	closeMessage optionalString
	parkMessage  optionalString
}

func parseClankerRepoArgs(args map[string]any) (clankerRepoRequest, error) {
	const where = WriteOpRepositoryClankerRequested
	var req clankerRepoRequest
	if err := rejectUnknownKeys(args, where, "repo", "clear", "action", "approved_tiers", "approved_users", "close_message", "park_message"); err != nil {
		return req, err
	}
	repo, _ := args["repo"].(string)
	if req.repo = strings.TrimSpace(repo); req.repo == "" {
		return req, fmt.Errorf("%s.repo is required: owner/repo, or a bare name in this hive's org", where)
	}
	if raw, present := args["clear"]; present && raw != nil {
		b, ok := raw.(bool)
		if !ok {
			return req, fmt.Errorf("%s.clear must be true or false", where)
		}
		req.clear = b
	}
	var err error
	if req.action, err = clankerOptionalString(args, "action", where); err != nil {
		return req, err
	}
	if req.action.value != nil {
		action := strings.ToLower(strings.TrimSpace(*req.action.value))
		if !slices.Contains(config.KnownClankerActions, config.ClankerAction(action)) {
			return req, fmt.Errorf("%s.action: %q is not one of close, park, report, off (null inherits the hive-wide action)", where, *req.action.value)
		}
		req.action.value = &action
	}
	if raw, present := args["approved_tiers"]; present {
		req.tiersSet = true
		if raw != nil {
			tiers, err := clankerTierSet(raw, where+".approved_tiers")
			if err != nil {
				return req, err
			}
			req.tiers = &tiers
		}
	}
	if c, ok, err := listChangeArg(args, "approved_users", where); err != nil {
		return req, err
	} else if ok {
		req.users = &c
	}
	for _, f := range []struct {
		key string
		dst *optionalString
	}{{"close_message", &req.closeMessage}, {"park_message", &req.parkMessage}} {
		if *f.dst, err = clankerOptionalString(args, f.key, where); err != nil {
			return req, err
		}
		if v := f.dst.value; v != nil && len(*v) > config.MaxClankerRequestedMessageLen {
			return req, fmt.Errorf("%s.%s: %d bytes exceeds the %d-byte limit", where, f.key, len(*v), config.MaxClankerRequestedMessageLen)
		}
	}
	names := req.action.set || req.tiersSet || req.users != nil || req.closeMessage.set || req.parkMessage.set
	if req.clear && names {
		return req, fmt.Errorf("%s: give clear or field changes, not both", where)
	}
	if !req.clear && !names {
		return req, fmt.Errorf("%s names no change: give action, approved_tiers, approved_users, close_message or park_message, or clear true", where)
	}
	return req, nil
}

func clankerOptionalString(args map[string]any, key, where string) (optionalString, error) {
	raw, present := args[key]
	if !present {
		return optionalString{}, nil
	}
	if raw == nil {
		return optionalString{set: true}, nil
	}
	s, ok := raw.(string)
	if !ok {
		return optionalString{}, fmt.Errorf("%s.%s must be a string, or null to inherit", where, key)
	}
	return optionalString{set: true, value: &s}, nil
}

// clankerTierSet checks a whole tier set against the known tiers, keeping
// their spelling and dropping repeats. An empty set is a real value.
func clankerTierSet(raw any, name string) ([]string, error) {
	items, err := namedStringList(raw, name)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, item := range items {
		i := slices.IndexFunc(config.KnownContributorTiers, func(k string) bool { return strings.EqualFold(k, item) })
		if i < 0 {
			return nil, fmt.Errorf("%s: %q is not a tier (one of %s)", name, item, strings.Join(config.KnownContributorTiers, ", "))
		}
		if !slices.Contains(out, config.KnownContributorTiers[i]) {
			out = append(out, config.KnownContributorTiers[i])
		}
	}
	return out, nil
}

func (clankerRepoOp) Name() string { return WriteOpRepositoryClankerRequested }
func (clankerRepoOp) Description() string {
	return "Set or clear one repository's clanker-requested overrides (project.repo_policies[].clanker_requested_action, clanker_requested_approved_tiers, clanker_requested_approved_users, clanker_requested_close_message, clanker_requested_park_message) through PUT /api/config/governor/repos, the save Settings → Repos uses for the repository row. repo is owner/repo or a bare name in project.repos. action is close, park, report or off; approved_tiers is the repository's whole tier set ([] approves no tier there); close_message and park_message are notice texts; null on any of them removes the override so the hive-wide value applies. approved_users takes {add, remove, clear} of GitHub logins: an added login is resolved to its account ID and an unknown login is refused; these accounts add to the hive-wide list. clear true removes every override. The preview reads the current settings, shows each before → after and the policy in force afterwards, flags widening when any author is treated more leniently in the repository (the action moves down close, park, report or off; a tier or account added; or an override removed so a looser hive-wide value applies), and write_confirm is refused if the settings changed since the preview. Owner only: the endpoint refuses any other role. It closes, parks and labels nothing by itself."
}
func (clankerRepoOp) InputSchema() map[string]any {
	orNull := func(schema map[string]any, desc string) map[string]any {
		return map[string]any{"description": desc, "anyOf": []any{schema, map[string]any{"type": "null"}}}
	}
	return map[string]any{"type": "object", "properties": map[string]any{
		"repo":  map[string]any{"type": "string", "description": "owner/repo, or a bare name in this hive's org; must be in project.repos."},
		"clear": map[string]any{"type": "boolean", "description": "Remove every clanker-requested override of the repository, so it follows the hive-wide policy."},
		"action": orNull(map[string]any{"type": "string", "enum": []string{"close", "park", "report", "off"}},
			"The repository's own action; null inherits the hive-wide action (off while the hive-wide switch is off)."),
		"approved_tiers": orNull(map[string]any{"type": "array", "items": stringSchema()},
			"The repository's whole approved tier set (newcomer, contributor, trusted, merger, advisor), replacing the hive-wide set here; [] approves no tier; null inherits."),
		"approved_users": listChangeSchema("GitHub logins approved in this repository on top of the hive-wide accounts; each added login is resolved to its account ID."),
		"close_message":  orNull(stringSchema(), "The repository's own close notice (at most 4000 bytes); null inherits."),
		"park_message":   orNull(stringSchema(), "The repository's own park notice (at most 4000 bytes); null inherits."),
	}, "required": []string{"repo"}, "additionalProperties": false}
}

// Preview without a provider checks the arguments and names the endpoint.
func (clankerRepoOp) Preview(_ context.Context, args map[string]any) (WritePreview, error) {
	if _, err := parseClankerRepoArgs(args); err != nil {
		return WritePreview{}, err
	}
	return unreadSettingsPreview(WriteOpRepositoryClankerRequested, "project.repo_policies[].clanker_requested", clankerReposPath, "clanker-requested settings"), nil
}

// ConfirmGuard reads the repository's overrides and the hive-wide values
// again at write_confirm; they must still be the ones the preview read.
func (clankerRepoOp) ConfirmGuard(ctx context.Context, args map[string]any, provider Provider) (string, error) {
	req, err := parseClankerRepoArgs(args)
	if err != nil {
		return "", err
	}
	st, err := readClankerRepoState(ctx, provider, req.repo)
	if err != nil {
		return "", fmt.Errorf("write_confirm reads the settings again before writing, and could not; preview it again: %w", err)
	}
	return stateFingerprint(st)
}

// PreviewWithProvider reads the current overrides, merges the requested
// changes onto them, resolves added logins, and discloses any widening.
func (clankerRepoOp) PreviewWithProvider(ctx context.Context, args map[string]any, provider Provider) (WritePreview, error) {
	op := WriteOpRepositoryClankerRequested
	req, err := parseClankerRepoArgs(args)
	if err != nil {
		return WritePreview{}, err
	}
	before, err := readClankerRepoState(ctx, provider, req.repo)
	if err != nil {
		return WritePreview{}, err
	}
	repo := before.Repo
	if req.clear && before.Value.empty() {
		return WritePreview{}, fmt.Errorf("%s changes nothing: %s has no clanker-requested override to clear", op, repo)
	}
	next, err := clankerMergeRepoValue(ctx, provider, before.Value, req)
	if err != nil {
		return WritePreview{}, err
	}
	changes := clankerRepoChanges(repo, before.Value, next)
	if len(changes) == 0 {
		return WritePreview{}, fmt.Errorf("%s changes nothing: %s's clanker-requested overrides already read that way", op, repo)
	}
	fingerprint, err := stateFingerprint(before)
	if err != nil {
		return WritePreview{}, err
	}
	var entry any
	if !next.empty() {
		entry = clankerRepoBody(next)
	}
	body := map[string]any{"repoClankerRequested": map[string]any{repo: entry}}

	effBefore := clankerEffectiveFor(before.Hive, before.Value)
	effAfter := clankerEffectiveFor(before.Hive, next)
	fields := make([]string, 0, len(changes))
	effects := make([]string, 0, len(changes)+4)
	for _, c := range changes {
		fields = append(fields, c.Field)
		effects = append(effects, c.effect())
	}
	effects = append(effects,
		"After this change: "+clankerPolicyLabel(repo, effAfter),
		"Hive saves it through Settings → Repos (PUT "+clankerReposPath+"), records a config_governor_repos audit entry with the clanker-requested settings before and after, and applies it from the next evaluation, with no restart. Other repositories and the hive-wide policy keep their values.",
		"A repository that moves to close or report acts only on PRs opened from then on; PRs the policy already parked stay parked until repository.clanker_requested_backlog closes them.",
		"This write itself closes, parks, labels and comments on nothing.",
	)
	return WritePreview{
		Operation:           op,
		Summary:             "Change " + repo + "'s clanker-requested overrides: " + strings.Join(fields, ", "),
		Target:              repo,
		Request:             WriteRequest{Method: http.MethodPut, Path: clankerReposPath, Body: body},
		Effects:             effects,
		WideningDisclosure:  clankerRepoDisclosure(repo, before.Value, next, effBefore, effAfter),
		ConfirmationMessage: "Confirm changing " + repo + "'s clanker-requested overrides: " + strings.Join(fields, ", ") + ".",
		Details:             map[string]any{"repo": repo, "changes": changeDetails(changes), "after": clankerPolicyLabel(repo, effAfter)},
		StateFingerprint:    fingerprint,
	}, nil
}

// clankerMergeRepoValue applies the request to the repository's current
// overrides. Added logins are resolved to account IDs through the hive.
func clankerMergeRepoValue(ctx context.Context, provider Provider, cur clankerRepoValue, req clankerRepoRequest) (clankerRepoValue, error) {
	if req.clear {
		return clankerRepoValue{}, nil
	}
	next := cur
	next.ApprovedUsers = slices.Clone(cur.ApprovedUsers)
	if req.action.set {
		next.Action = req.action.value
	}
	if req.tiersSet {
		next.ApprovedTiers = req.tiers
	}
	if req.closeMessage.set {
		next.CloseMessage = req.closeMessage.value
	}
	if req.parkMessage.set {
		next.ParkMessage = req.parkMessage.value
	}
	if req.users == nil {
		return next, nil
	}
	const field = WriteOpRepositoryClankerRequested + ".approved_users"
	if req.users.clear {
		next.ApprovedUsers = nil
	}
	for _, login := range req.users.remove {
		i := slices.IndexFunc(next.ApprovedUsers, func(u clankerAccount) bool { return foldCase(u.Login) == foldCase(login) })
		if i < 0 {
			return next, fmt.Errorf("%s: cannot remove %q, it is not one of the repository's own accounts (%s)", field, login, listLabel(clankerAccountsLabel(cur.ApprovedUsers)))
		}
		next.ApprovedUsers = slices.Delete(next.ApprovedUsers, i, i+1)
	}
	for _, login := range req.users.add {
		if slices.ContainsFunc(next.ApprovedUsers, func(u clankerAccount) bool { return foldCase(u.Login) == foldCase(login) }) {
			continue
		}
		account, err := resolveClankerAccount(ctx, provider, login)
		if err != nil {
			return next, fmt.Errorf("%s: %w", field, err)
		}
		if !clankerHasID(next.ApprovedUsers, account.ID) {
			next.ApprovedUsers = append(next.ApprovedUsers, account)
		}
	}
	return next, nil
}

// resolveClankerAccount asks the hive for a login's GitHub account ID, the
// lookup the dashboard's account editor uses. It writes nothing.
func resolveClankerAccount(ctx context.Context, provider Provider, login string) (clankerAccount, error) {
	data, err := clankerPost(ctx, provider, clankerAccountResolvePath, map[string]any{"login": login})
	if err != nil {
		return clankerAccount{}, fmt.Errorf("cannot add %q: %s", login, clankerRefusalReason(err))
	}
	m, _ := data.(map[string]any)
	id, okID := wholeNumber(m["id"])
	resolved, _ := m["login"].(string)
	if !okID || id <= 0 || strings.TrimSpace(resolved) == "" {
		return clankerAccount{}, fmt.Errorf("cannot add %q: the hive's account lookup returned no account", login)
	}
	return clankerAccount{ID: int64(id), Login: resolved}, nil
}

// clankerPost sends one of the policy's read-only POST lookups (account
// resolve, backlog preview) through the caller's write transport, which is
// the only transport that can POST. Nothing is changed by these endpoints.
func clankerPost(ctx context.Context, provider Provider, path string, body map[string]any) (any, error) {
	client, ok := provider.(WriteClient)
	if !ok {
		return nil, fmt.Errorf("this admin MCP transport cannot call POST %s", path)
	}
	return client.ExecuteWrite(ctx, WriteRequest{Method: http.MethodPost, Path: path, Body: body})
}

// clankerRefusalReason is the hive's own reason for refusing a request: the
// "error" field of its JSON answer when it sent one.
func clankerRefusalReason(err error) string {
	if r, ok := HiveRefusalFromError(err); ok {
		if body, _ := r.Body.(map[string]any); body != nil {
			if msg, _ := body["error"].(string); msg != "" {
				return msg
			}
		}
	}
	return err.Error()
}

// clankerRepoBody is one repository's entry in the shape the Repos save
// takes (repoClankerRequested): the whole setting, omitted fields inherit.
func clankerRepoBody(v clankerRepoValue) map[string]any {
	out := map[string]any{}
	if v.Action != nil {
		out["action"] = *v.Action
	}
	if v.ApprovedTiers != nil {
		out["approvedTiers"] = slices.Clone(*v.ApprovedTiers)
	}
	if len(v.ApprovedUsers) > 0 {
		users := make([]map[string]any, 0, len(v.ApprovedUsers))
		for _, u := range v.ApprovedUsers {
			users = append(users, map[string]any{"id": u.ID, "login": u.Login})
		}
		out["approvedUsers"] = users
	}
	if v.CloseMessage != nil {
		out["closeMessage"] = *v.CloseMessage
	}
	if v.ParkMessage != nil {
		out["parkMessage"] = *v.ParkMessage
	}
	return out
}

// clankerRepoChanges is the preview's before → after rows for the
// repository's own overrides.
func clankerRepoChanges(repo string, before, after clankerRepoValue) []settingChange {
	row := "repo_policies[" + repo + "]."
	var changes []settingChange
	if a, b := clankerStringLabel(before.Action, "inherits the hive-wide action"), clankerStringLabel(after.Action, "inherits the hive-wide action"); a != b {
		changes = append(changes, settingChange{Field: row + "clanker_requested_action", Before: a, After: b})
	}
	if a, b := clankerTiersLabel(before.ApprovedTiers), clankerTiersLabel(after.ApprovedTiers); a != b {
		changes = append(changes, settingChange{Field: row + "clanker_requested_approved_tiers", Before: a, After: b})
	}
	if a, b := clankerAccountsLabel(before.ApprovedUsers), clankerAccountsLabel(after.ApprovedUsers); !slices.Equal(a, b) {
		changes = append(changes, settingChange{Field: row + "clanker_requested_approved_users", Before: a, After: b, Note: "these accounts add to the hive-wide list"})
	}
	if a, b := clankerMessageLabel(before.CloseMessage), clankerMessageLabel(after.CloseMessage); a != b || clankerTextChanged(before.CloseMessage, after.CloseMessage) {
		changes = append(changes, settingChange{Field: row + "clanker_requested_close_message", Before: a, After: b})
	}
	if a, b := clankerMessageLabel(before.ParkMessage), clankerMessageLabel(after.ParkMessage); a != b || clankerTextChanged(before.ParkMessage, after.ParkMessage) {
		changes = append(changes, settingChange{Field: row + "clanker_requested_park_message", Before: a, After: b})
	}
	return changes
}

func clankerStringLabel(v *string, unset string) string {
	if v == nil {
		return unset
	}
	return *v
}

func clankerTiersLabel(v *[]string) string {
	if v == nil {
		return "inherits the hive-wide tiers"
	}
	if len(*v) == 0 {
		return "no tier approves"
	}
	return "[" + strings.Join(*v, ", ") + "]"
}

func clankerMessageLabel(v *string) string {
	if v == nil {
		return "inherits the hive-wide notice"
	}
	return fmt.Sprintf("own notice (%d bytes)", len(*v))
}

func clankerTextChanged(a, b *string) bool {
	return a != nil && b != nil && *a != *b
}

// clankerPolicyLabel states the policy in force on repo in plain words.
func clankerPolicyLabel(repo string, e clankerEffective) string {
	return fmt.Sprintf("%s: action %s; approved tiers [%s]; approved accounts [%s]", repo, e.action, listLabel(e.tiers), listLabel(clankerAccountsLabel(e.users)))
}

// clankerRepoDisclosure names every way the change treats an author in repo
// more leniently, and says so plainly when it treats none.
func clankerRepoDisclosure(repo string, beforeVal, afterVal clankerRepoValue, before, after clankerEffective) string {
	inherits := func(was, now bool) string {
		if was && !now {
			return " (the repository's own value is removed, so the looser hive-wide value applies)"
		}
		return ""
	}
	var reasons []string
	if clankerActionRankString(after.action) < clankerActionRankString(before.action) {
		reasons = append(reasons, fmt.Sprintf("the action moves from %s to %s, so PRs from unapproved authors are %s%s",
			before.action, after.action, clankerActionEffect(after.action), inherits(beforeVal.Action != nil, afterVal.Action != nil)))
	}
	if added, _ := listDiff(before.tiers, after.tiers, foldCase); len(added) > 0 {
		reasons = append(reasons, fmt.Sprintf("verified contributors in the %s tier(s) now count as approved%s",
			strings.Join(added, ", "), inherits(beforeVal.ApprovedTiers != nil, afterVal.ApprovedTiers != nil)))
	}
	var addedUsers []clankerAccount
	for _, u := range after.users {
		if !clankerHasID(before.users, u.ID) {
			addedUsers = append(addedUsers, u)
		}
	}
	if len(addedUsers) > 0 {
		reasons = append(reasons, "the accounts "+strings.Join(clankerAccountsLabel(addedUsers), ", ")+" now count as approved")
	}
	if len(reasons) == 0 {
		return "No widening: no author is treated more leniently in " + repo + "."
	}
	return "Widening: authors are treated more leniently in " + repo + ": " + strings.Join(reasons, "; ") + "."
}

func clankerActionEffect(action string) string {
	switch config.ClankerAction(action) {
	case config.ClankerActionPark:
		return "parked rather than closed"
	case config.ClankerActionReport:
		return "only reported, not parked or closed"
	}
	return "left alone"
}
