package adminmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

// The hive-wide clanker-requested PR policy (hivecommons/hive#23935), changed
// through project.issue_filter's reporter_trust object because that is where
// it is stored (project.issue_filter.reporter_trust.clanker_requested*).

// clankerAccountResolvePath turns a login into its GitHub account ID; it
// answers 404 for a login GitHub does not know. Owner only.
const clankerAccountResolvePath = "/api/clanker-requested/accounts/resolve"

// clankerUser is one approved account as the settings read reports it.
type clankerUser struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
}

// clankerReadKeys are the reporterTrust keys the hive-wide policy is read
// from. A hive older than the policy's settings lacks some of them.
var clankerReadKeys = []string{
	"clankerRequested", "clankerRequestedLabel", "clankerRequestedAddendum",
	"clankerRequestedAction", "clankerRequestedApprovedTiers", "clankerRequestedApprovedUsers",
	"clankerRequestedCloseMessage", "clankerRequestedParkMessage",
}

// readClankerState fills the policy fields of st from the settings read's
// reporterTrust object. It returns the first key it could not read, or "".
func readClankerState(rt map[string]any, st *issueFilterState) string {
	for _, k := range clankerReadKeys {
		if _, ok := rt[k]; !ok {
			return k
		}
	}
	var ok bool
	if st.CROn, ok = boolField(rt, "clankerRequested"); !ok {
		return "clankerRequested"
	}
	for _, f := range []struct {
		key string
		dst *string
	}{
		{"clankerRequestedLabel", &st.CRLabel},
		{"clankerRequestedAddendum", &st.CRAddendum},
		{"clankerRequestedAction", &st.CRAction},
		{"clankerRequestedCloseMessage", &st.CRCloseMessage},
		{"clankerRequestedParkMessage", &st.CRParkMessage},
	} {
		s, ok := rt[f.key].(string)
		if !ok && rt[f.key] != nil {
			return f.key
		}
		*f.dst = s
	}
	if st.CRAction == "" {
		st.CRAction = string(config.ClankerActionPark)
	}
	if st.CRTiers, ok = stringsField(rt, "clankerRequestedApprovedTiers"); !ok {
		return "clankerRequestedApprovedTiers"
	}
	users, ok := clankerUsersField(rt["clankerRequestedApprovedUsers"])
	if !ok {
		return "clankerRequestedApprovedUsers"
	}
	st.CRUsers = users
	return ""
}

func clankerUsersField(raw any) ([]clankerUser, bool) {
	if raw == nil {
		return []clankerUser{}, true
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, false
	}
	out := make([]clankerUser, 0, len(items))
	for _, item := range items {
		m, _ := item.(map[string]any)
		login, _ := m["login"].(string)
		id, ok := int64Value(m["id"])
		if m == nil || !ok {
			return nil, false
		}
		out = append(out, clankerUser{ID: id, Login: login})
	}
	return out, true
}

// int64Value reads a JSON number however the transport decoded it.
func int64Value(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		return int64(n), n == float64(int64(n))
	case json.Number:
		i, err := n.Int64()
		return i, err == nil
	case int64:
		return n, true
	case int:
		return int64(n), true
	case string:
		i, err := strconv.ParseInt(n, 10, 64)
		return i, err == nil
	}
	return 0, false
}

func clankerLogins(users []clankerUser) []string {
	out := make([]string, 0, len(users))
	for _, u := range users {
		out = append(out, u.Login)
	}
	return out
}

// clankerRequest is the parsed policy part of the reporter_trust argument.
type clankerRequest struct {
	on       *bool
	label    *string
	addendum *string
	action   *string
	tiers    *listChange
	users    *listChange
	closeMsg *string
	parkMsg  *string
}

func (c clankerRequest) any() bool {
	return c.on != nil || c.label != nil || c.addendum != nil || c.action != nil ||
		c.tiers != nil || c.users != nil || c.closeMsg != nil || c.parkMsg != nil
}

// clankerArgKeys are the reporter_trust argument keys for the policy.
var clankerArgKeys = []string{
	"clanker_requested", "clanker_requested_label", "clanker_requested_addendum",
	"clanker_requested_action", "clanker_requested_approved_tiers", "clanker_requested_approved_users",
	"clanker_requested_close_message", "clanker_requested_park_message",
}

func parseClankerArgs(rt map[string]any, where string) (clankerRequest, error) {
	var req clankerRequest
	if raw, present := rt["clanker_requested"]; present && raw != nil {
		b, ok := raw.(bool)
		if !ok {
			return req, fmt.Errorf("%s.clanker_requested must be true or false", where)
		}
		req.on = &b
	}
	str := func(key string, max int, allowEmpty bool) (*string, error) {
		raw, present := rt[key]
		if !present || raw == nil {
			return nil, nil
		}
		s, ok := raw.(string)
		if !ok {
			return nil, fmt.Errorf("%s.%s must be a string", where, key)
		}
		s = strings.TrimSpace(s)
		if s == "" && !allowEmpty {
			return nil, fmt.Errorf("%s.%s must not be empty", where, key)
		}
		if max > 0 && len(s) > max {
			return nil, fmt.Errorf("%s.%s is %d bytes; the limit is %d", where, key, len(s), max)
		}
		return &s, nil
	}
	var err error
	if req.label, err = str("clanker_requested_label", 0, false); err != nil {
		return req, err
	}
	if req.addendum, err = str("clanker_requested_addendum", config.MaxClankerRequestedAddendumLen, true); err != nil {
		return req, err
	}
	if req.closeMsg, err = str("clanker_requested_close_message", config.MaxClankerRequestedMessageLen, true); err != nil {
		return req, err
	}
	if req.parkMsg, err = str("clanker_requested_park_message", config.MaxClankerRequestedMessageLen, true); err != nil {
		return req, err
	}
	if req.action, err = str("clanker_requested_action", 0, false); err != nil {
		return req, err
	}
	if req.action != nil {
		a := strings.ToLower(*req.action)
		if !clankerActionKnown(a, config.KnownHiveClankerActions) {
			return req, fmt.Errorf("%s.clanker_requested_action: %q is not one of %s (turn the policy off with clanker_requested: false)", where, *req.action, clankerActionList(config.KnownHiveClankerActions))
		}
		req.action = &a
	}
	if c, ok, err := listChangeArg(rt, "clanker_requested_approved_tiers", where); err != nil {
		return req, err
	} else if ok {
		for i, t := range c.add {
			low := strings.ToLower(t)
			if !containsFold(config.KnownContributorTiers, low, foldCase) {
				return req, fmt.Errorf("%s.clanker_requested_approved_tiers: %q is not a contributor tier (one of %s)", where, t, strings.Join(config.KnownContributorTiers, ", "))
			}
			c.add[i] = low
		}
		req.tiers = &c
	}
	if c, ok, err := listChangeArg(rt, "clanker_requested_approved_users", where); err != nil {
		return req, err
	} else if ok {
		req.users = &c
	}
	return req, nil
}

func clankerActionKnown(a string, set []config.ClankerAction) bool {
	for _, k := range set {
		if string(k) == a {
			return true
		}
	}
	return false
}

func clankerActionList(set []config.ClankerAction) string {
	out := make([]string, 0, len(set))
	for _, k := range set {
		out = append(out, string(k))
	}
	return strings.Join(out, ", ")
}

// resolveClankerLogin asks the hive for the GitHub account behind login. An
// unknown login is refused, so the list never gains an entry that matches
// nobody.
func resolveClankerLogin(ctx context.Context, provider Provider, login string) (clankerUser, error) {
	client, ok := provider.(WriteClient)
	if !ok || client == nil {
		return clankerUser{}, fmt.Errorf("clanker_requested_approved_users: the hive's account lookup (%s) cannot be reached from here, so %q cannot be added; nothing was previewed", clankerAccountResolvePath, login)
	}
	data, err := client.ExecuteWrite(ctx, WriteRequest{Method: http.MethodPost, Path: clankerAccountResolvePath, Body: map[string]any{"login": login}})
	if err != nil {
		var refusal *HiveRefusalError
		if errors.As(err, &refusal) && refusal.StatusCode == http.StatusNotFound {
			return clankerUser{}, fmt.Errorf("clanker_requested_approved_users: %q is not a GitHub account, so it cannot be approved; the list is unchanged and nothing was previewed", login)
		}
		return clankerUser{}, fmt.Errorf("clanker_requested_approved_users: looking up %q failed: %v; nothing was previewed", login, err)
	}
	m, _ := data.(map[string]any)
	id, ok := int64Value(m["id"])
	resolved, _ := m["login"].(string)
	if !ok || id <= 0 {
		return clankerUser{}, fmt.Errorf("clanker_requested_approved_users: the lookup of %q returned no account ID; nothing was previewed", login)
	}
	if strings.TrimSpace(resolved) == "" {
		resolved = login
	}
	return clankerUser{ID: id, Login: resolved}, nil
}

// applyClankerUsers merges the change onto the approved accounts. Removal is
// by login; an added login is looked up for its account ID, and an account
// already in the list (by ID, so also under an old login) is kept once.
func applyClankerUsers(ctx context.Context, provider Provider, c listChange, before []clankerUser) ([]clankerUser, error) {
	const field = "reporter_trust.clanker_requested_approved_users"
	after := []clankerUser{}
	if !c.clear {
		after = append(after, before...)
	}
	for _, r := range c.remove {
		kept := after[:0:0]
		found := false
		for _, u := range after {
			if foldCase(u.Login) == foldCase(r) {
				found = true
				continue
			}
			kept = append(kept, u)
		}
		if !found {
			return nil, fmt.Errorf("%s: cannot remove %q, it is not in the current list (%s)", field, r, listLabel(clankerLogins(before)))
		}
		after = kept
	}
	for _, a := range c.add {
		if containsFold(clankerLogins(after), a, foldCase) {
			continue
		}
		u, err := resolveClankerLogin(ctx, provider, a)
		if err != nil {
			return nil, err
		}
		dup := false
		for _, have := range after {
			if have.ID == u.ID {
				dup = true
				break
			}
		}
		if !dup {
			after = append(after, u)
		}
	}
	return after, nil
}

func clankerUsersBody(users []clankerUser) []map[string]any {
	out := make([]map[string]any, 0, len(users))
	for _, u := range users {
		out = append(out, map[string]any{"id": u.ID, "login": u.Login})
	}
	return out
}

func clankerUserLabels(users []clankerUser) []string {
	out := make([]string, 0, len(users))
	for _, u := range users {
		out = append(out, fmt.Sprintf("%s (id %d)", u.Login, u.ID))
	}
	return out
}

// clankerUsersDiff compares two account lists by ID.
func clankerUsersDiff(before, after []clankerUser) (added, removed []clankerUser) {
	has := func(list []clankerUser, id int64) bool {
		for _, u := range list {
			if u.ID == id {
				return true
			}
		}
		return false
	}
	for _, u := range after {
		if !has(before, u.ID) {
			added = append(added, u)
		}
	}
	for _, u := range before {
		if !has(after, u.ID) {
			removed = append(removed, u)
		}
	}
	return added, removed
}

// clankerActionRank orders the effective hive-wide action from strictest to
// most lenient, as the spec's widening rule does: close, park, then report or
// off (neither stops a PR).
func clankerActionRank(st issueFilterState) int {
	if !st.CROn {
		return 0
	}
	switch config.ClankerAction(st.CRAction) {
	case config.ClankerActionClose:
		return 2
	case config.ClankerActionPark:
		return 1
	}
	return 0
}

func clankerActionLabel(st issueFilterState) string {
	if !st.CROn {
		return "off"
	}
	return st.CRAction
}

// clankerActionDoes says what the policy does to an unapproved author's PR.
func clankerActionDoes(st issueFilterState) string {
	switch {
	case !st.CROn:
		return "nothing hive-wide (repositories with their own action still apply it)"
	case st.CRAction == string(config.ClankerActionClose):
		return "closes it with the close notice"
	case st.CRAction == string(config.ClankerActionReport):
		return "only reports it as \"would close\", leaving it open and unlabelled"
	default:
		return "parks it with the " + st.CRLabel + " label and the park notice, so agents leave it alone"
	}
}

// clankerPolicyRule states in plain words what the hive-wide policy does.
func clankerPolicyRule(st issueFilterState) string {
	if !st.CROn {
		return "the clanker-requested PR policy is off hive-wide; only repositories with their own clanker_requested_action apply it."
	}
	approved := "trusted reporters (associations " + listLabel(st.RTAssociations)
	if len(st.RTLogins) > 0 {
		approved += "; logins " + listLabel(st.RTLogins)
	}
	approved += "), verified contributors at tiers [" + listLabel(st.CRTiers) + "]"
	if len(st.CRUsers) > 0 {
		approved += " and the accounts " + listLabel(clankerLogins(st.CRUsers))
	}
	return "in every repository that inherits the hive-wide action (" + st.CRAction + "), a pull request opened directly by a person who is not approved — approved are " + approved + "; relay contributors are never touched — the policy " + clankerActionDoes(st) + "."
}

// clankerDisclosure lists every way the change treats a PR author more
// leniently, under the spec's widening rule, and every way it tightens.
func clankerDisclosure(before, after issueFilterState) (widen, narrow []string) {
	switch rb, ra := clankerActionRank(before), clankerActionRank(after); {
	case before.CROn && !after.CROn:
		widen = append(widen, "the clanker-requested switch is turned off: in repositories that inherit the hive-wide policy, pull requests from unapproved authors are no longer "+map[bool]string{true: "parked or closed", false: "reported"}[rb > 0]+", and the "+before.CRLabel+" label stops holding pull requests")
	case ra < rb:
		widen = append(widen, "the hive-wide action moves from "+clankerActionLabel(before)+" to "+clankerActionLabel(after)+": in repositories that inherit it, the policy now "+clankerActionDoes(after))
	case !before.CROn && after.CROn:
		narrow = append(narrow, "the clanker-requested policy is turned on with action "+after.CRAction+": in repositories that inherit it, it "+clankerActionDoes(after))
	case ra > rb:
		narrow = append(narrow, "the hive-wide action moves from "+clankerActionLabel(before)+" to "+clankerActionLabel(after)+": in repositories that inherit it, the policy now "+clankerActionDoes(after))
	}
	if before.CROn && after.CROn && foldCase(before.CRLabel) != foldCase(after.CRLabel) {
		widen = append(widen, "the policy label changes from "+before.CRLabel+" to "+after.CRLabel+": pull requests still carrying "+before.CRLabel+" are no longer held by it")
	}
	gate := ""
	if !after.CROn {
		gate = " (in repositories with their own action now, and hive-wide once the switch is on)"
	}
	if added, removed := listDiff(before.CRTiers, after.CRTiers, foldCase); len(added) > 0 || len(removed) > 0 {
		if len(added) > 0 {
			widen = append(widen, "verified contributors at tier "+listLabel(added)+" now count as approved, so the policy leaves their pull requests open"+gate)
		}
		if len(removed) > 0 {
			narrow = append(narrow, "contributors at tier "+listLabel(removed)+" no longer count as approved by tier")
		}
	}
	if added, removed := clankerUsersDiff(before.CRUsers, after.CRUsers); len(added) > 0 || len(removed) > 0 {
		if len(added) > 0 {
			widen = append(widen, "pull requests by "+listLabel(clankerUserLabels(added))+" count as approved, so the policy leaves them open"+gate)
		}
		if len(removed) > 0 {
			narrow = append(narrow, listLabel(clankerLogins(removed))+" no longer count as approved accounts")
		}
	}
	if added, _ := listDiff(before.RTAssociations, after.RTAssociations, foldCase); len(added) > 0 {
		widen = append(widen, "pull requests by authors GitHub marks "+listLabel(added)+" count as approved by the clanker-requested policy, which trusts the same reporters"+gate)
	}
	if added, _ := listDiff(before.RTLogins, after.RTLogins, foldCase); len(added) > 0 {
		widen = append(widen, "pull requests by "+listLabel(added)+" count as approved by the clanker-requested policy, which trusts the same reporters"+gate)
	}
	return widen, narrow
}

// applyClankerChange merges the policy change onto after, writes the fields
// it sends into rtBody (the reporter_trust object of the Labels PUT) and
// returns the before → after rows for fields whose value changes.
func applyClankerChange(ctx context.Context, provider Provider, req clankerRequest, before issueFilterState, after *issueFilterState, rtBody map[string]any) ([]settingChange, error) {
	var changes []settingChange
	if req.on != nil {
		after.CROn = *req.on
		rtBody["clanker_requested"] = *req.on
		if before.CROn != after.CROn {
			changes = append(changes, settingChange{Field: "reporter_trust.clanker_requested", Before: before.CROn, After: after.CROn})
		}
	}
	if req.action != nil {
		after.CRAction = *req.action
		rtBody["clanker_requested_action"] = *req.action
		if before.CRAction != after.CRAction {
			c := settingChange{Field: "reporter_trust.clanker_requested_action", Before: before.CRAction, After: after.CRAction}
			if !after.CROn {
				c.Note = "read only while clanker_requested is on"
			}
			changes = append(changes, c)
		}
	}
	if req.label != nil {
		after.CRLabel = *req.label
		rtBody["clanker_requested_label"] = *req.label
		if before.CRLabel != after.CRLabel {
			changes = append(changes, settingChange{Field: "reporter_trust.clanker_requested_label", Before: before.CRLabel, After: after.CRLabel})
		}
	}
	for _, f := range []struct {
		field, key, def string
		val             *string
		before          string
		dst             *string
	}{
		{"reporter_trust.clanker_requested_addendum", "clanker_requested_addendum", "no addendum", req.addendum, before.CRAddendum, &after.CRAddendum},
		{"reporter_trust.clanker_requested_close_message", "clanker_requested_close_message", "the built-in close notice", req.closeMsg, before.CRCloseMessage, &after.CRCloseMessage},
		{"reporter_trust.clanker_requested_park_message", "clanker_requested_park_message", "the built-in park notice", req.parkMsg, before.CRParkMessage, &after.CRParkMessage},
	} {
		if f.val == nil {
			continue
		}
		*f.dst = *f.val
		rtBody[f.key] = *f.val
		if f.before != *f.val {
			label := func(s string) string {
				if s == "" {
					return "(" + f.def + ")"
				}
				return fmt.Sprintf("%q", s)
			}
			changes = append(changes, settingChange{Field: f.field, Before: label(f.before), After: label(*f.val)})
		}
	}
	if req.tiers != nil {
		const field = "reporter_trust.clanker_requested_approved_tiers"
		list, err := req.tiers.apply(field, before.CRTiers, foldCase)
		if err != nil {
			return nil, err
		}
		after.CRTiers = list
		rtBody["clanker_requested_approved_tiers"] = list
		if !sameList(before.CRTiers, list, foldCase) {
			c := settingChange{Field: field, Before: before.CRTiers, After: list}
			if len(list) == 0 {
				c.Note = "empty: no contributor tier approves anyone; this is not the default " + listLabel(config.DefaultClankerApprovedTiers)
			}
			changes = append(changes, c)
		}
	}
	if req.users != nil {
		users, err := applyClankerUsers(ctx, provider, *req.users, before.CRUsers)
		if err != nil {
			return nil, err
		}
		after.CRUsers = users
		rtBody["clanker_requested_approved_users"] = clankerUsersBody(users)
		if added, removed := clankerUsersDiff(before.CRUsers, users); len(added) > 0 || len(removed) > 0 {
			changes = append(changes, settingChange{Field: "reporter_trust.clanker_requested_approved_users", Before: clankerUserLabels(before.CRUsers), After: clankerUserLabels(users)})
		}
	}
	return changes, nil
}
