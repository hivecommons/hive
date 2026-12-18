package adminmcp

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/hivecommons/hive/pkg/prnotice"
)

// pr_prefs_set: the caller's own per-event preferences
// (hivecommons/hive#25217). The endpoint replaces the record with the events
// it receives, so the preview reads the stored events, merges the named ones
// and sends all of them, leaving every event the caller did not name alone.

type prPrefsOptions struct {
	channels []string
	repos    []string
	stages   []string
	kinds    []string
}

func prPrefsOptionsFrom(m map[string]any) (prPrefsOptions, bool) {
	raw, ok := m["options"].(map[string]any)
	if !ok {
		return prPrefsOptions{}, false
	}
	var o prPrefsOptions
	if o.channels, ok = stringsField(raw, "allowedChannels"); !ok {
		return prPrefsOptions{}, false
	}
	if o.repos, ok = stringsField(raw, "repos"); !ok {
		return prPrefsOptions{}, false
	}
	if o.stages, ok = stringsField(raw, "stages"); !ok {
		return prPrefsOptions{}, false
	}
	if o.kinds, ok = stringsField(raw, "authorKinds"); !ok {
		return prPrefsOptions{}, false
	}
	return o, true
}

// prEventPrefState is one event's settings in the shape the endpoint stores.
type prEventPrefState struct {
	enabled  bool
	digest   bool
	channels []any
	repos    []string
	stages   []string
	authors  []string
	kinds    []string
}

func prEventPrefStateFrom(m map[string]any) prEventPrefState {
	var s prEventPrefState
	if m == nil {
		return s
	}
	s.enabled, _ = m["enabled"].(bool)
	s.digest, _ = m["digest"].(bool)
	s.channels = prChannelObjects(m["channels"])
	s.repos, _ = stringsField(m, "repos")
	s.stages, _ = stringsField(m, "stages")
	s.authors, _ = stringsField(m, "authors")
	s.kinds, _ = stringsField(m, "authorKinds")
	return s
}

func prChannelObjects(raw any) []any {
	out := []any{}
	items, ok := raw.([]any)
	if !ok {
		return out
	}
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		kind := strings.ToLower(strings.TrimSpace(stringField(m, "kind")))
		if kind == "" {
			continue
		}
		obj := map[string]any{"kind": kind}
		if name := strings.TrimSpace(stringField(m, "name")); name != "" {
			obj["name"] = name
		}
		out = append(out, obj)
	}
	return out
}

func (s prEventPrefState) body() map[string]any {
	return map[string]any{
		"enabled":     s.enabled,
		"digest":      s.digest,
		"channels":    append([]any{}, s.channels...),
		"repos":       append([]string{}, s.repos...),
		"stages":      append([]string{}, s.stages...),
		"authors":     append([]string{}, s.authors...),
		"authorKinds": append([]string{}, s.kinds...),
	}
}

func (s prEventPrefState) summary() string {
	if !s.enabled {
		return "off"
	}
	var parts []string
	if len(s.channels) == 0 {
		parts = append(parts, "no channels")
	} else {
		names := make([]string, 0, len(s.channels))
		for _, ch := range s.channels {
			m, _ := ch.(map[string]any)
			name := stringField(m, "kind")
			if named := strings.TrimSpace(stringField(m, "name")); named != "" {
				name += "/" + named
			}
			names = append(names, name)
		}
		parts = append(parts, "channels "+listLabel(names))
	}
	if len(s.repos) > 0 {
		parts = append(parts, "repos "+listLabel(s.repos))
	}
	if len(s.stages) > 0 {
		parts = append(parts, "stages "+listLabel(s.stages))
	}
	if len(s.authors) > 0 {
		parts = append(parts, "authors "+listLabel(s.authors))
	}
	if len(s.kinds) > 0 {
		parts = append(parts, "author kinds "+listLabel(s.kinds))
	}
	if s.digest {
		parts = append(parts, "email digest")
	}
	return "on (" + strings.Join(parts, "; ") + ")"
}

// prApplyEventChange validates one event's change and merges it onto current.
func prApplyEventChange(current prEventPrefState, raw map[string]any, options prPrefsOptions) (prEventPrefState, error) {
	if err := rejectUnknownKeys(raw, "a PR notification event", "enabled", "channels", "repos", "stages", "authors", "author_kinds", "digest"); err != nil {
		return current, err
	}
	after := current
	if v, present := raw["enabled"]; present && v != nil {
		b, ok := v.(bool)
		if !ok {
			return current, fmt.Errorf("enabled must be true or false")
		}
		after.enabled = b
	}
	if v, present := raw["digest"]; present && v != nil {
		b, ok := v.(bool)
		if !ok {
			return current, fmt.Errorf("digest must be true or false")
		}
		after.digest = b
	}
	if v, present := raw["channels"]; present {
		channels, err := prValidateChannels(v, options.channels)
		if err != nil {
			return current, err
		}
		after.channels = channels
	}
	if v, present := raw["repos"]; present {
		repos, err := prValidateRepos(v, options.repos)
		if err != nil {
			return current, err
		}
		after.repos = repos
	}
	if _, present := raw["stages"]; present {
		list, ok := stringsField(raw, "stages")
		if !ok {
			return current, fmt.Errorf("stages must be a list of strings")
		}
		stages, err := prValidateStages(list, options.stages)
		if err != nil {
			return current, err
		}
		after.stages = stages
	}
	if _, present := raw["authors"]; present {
		list, ok := stringsField(raw, "authors")
		if !ok {
			return current, fmt.Errorf("authors must be a list of strings")
		}
		authors := make([]string, 0, len(list))
		for _, a := range list {
			if a = strings.TrimSpace(a); a != "" {
				authors = append(authors, a)
			}
		}
		after.authors = authors
	}
	if _, present := raw["author_kinds"]; present {
		list, ok := stringsField(raw, "author_kinds")
		if !ok {
			return current, fmt.Errorf("author_kinds must be a list of strings")
		}
		kinds, err := prValidateAuthorKinds(list, options.kinds)
		if err != nil {
			return current, err
		}
		after.kinds = kinds
	}
	return after, nil
}

func prValidateChannels(raw any, allowed []string) ([]any, error) {
	items, ok := raw.([]any)
	if !ok {
		if ss, ok := raw.([]string); ok {
			items = make([]any, len(ss))
			for i, s := range ss {
				items[i] = map[string]any{"kind": s}
			}
		} else {
			return nil, fmt.Errorf("channels must be a list of {kind, name} objects")
		}
	}
	out := []any{}
	seen := map[string]bool{}
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("channels entries must be objects with kind and optional name")
		}
		kind := strings.ToLower(strings.TrimSpace(stringField(m, "kind")))
		if kind == "" {
			return nil, fmt.Errorf("channel kind is required")
		}
		if !prContainsFold(allowed, kind) {
			return nil, fmt.Errorf("channel %q is not allowed by this hive's PR events channel allowlist (allowed: %s)", kind, listLabel(allowed))
		}
		name := strings.TrimSpace(stringField(m, "name"))
		key := kind + "\x00" + name
		if seen[key] {
			continue
		}
		seen[key] = true
		obj := map[string]any{"kind": kind}
		if name != "" {
			obj["name"] = name
		}
		out = append(out, obj)
	}
	return out, nil
}

func prValidateRepos(raw any, known []string) ([]string, error) {
	list, ok := stringsField(map[string]any{"repos": raw}, "repos")
	if !ok {
		return nil, fmt.Errorf("repos must be a list of repositories")
	}
	out := []string{}
	seen := map[string]bool{}
	for _, name := range list {
		full, err := prQualifyRepo(name, known)
		if err != nil {
			return nil, err
		}
		if seen[strings.ToLower(full)] {
			continue
		}
		seen[strings.ToLower(full)] = true
		out = append(out, full)
	}
	return out, nil
}

// prQualifyRepo resolves a named repository to the hive's canonical owner/repo
// form, accepting a bare name, as the endpoint's own validation does.
func prQualifyRepo(name string, known []string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", fmt.Errorf("an empty repository in repos")
	}
	for _, r := range known {
		if strings.EqualFold(r, name) {
			return r, nil
		}
		if i := strings.LastIndex(r, "/"); i >= 0 && !strings.Contains(name, "/") && strings.EqualFold(r[i+1:], name) {
			return r, nil
		}
	}
	return "", fmt.Errorf("repo %q is not one of this hive's repositories (%s)", name, listLabel(known))
}

func prValidateStages(raw []string, known []string) ([]string, error) {
	out := []string{}
	seen := map[string]bool{}
	for _, name := range raw {
		slug := prStageSlug(name)
		if slug == "" {
			continue
		}
		if !prContainsFold(known, slug) {
			return nil, fmt.Errorf("unknown stage %q (valid: %s)", name, listLabel(known))
		}
		if seen[slug] {
			continue
		}
		seen[slug] = true
		out = append(out, slug)
	}
	return out, nil
}

// prStageSlug mirrors the endpoint and the prnotice audience: drop an
// optional stage/ prefix and the numeric stage number.
func prStageSlug(stage string) string {
	s := strings.ToLower(strings.TrimSpace(stage))
	s = strings.TrimPrefix(s, "stage/")
	if i := strings.Index(s, "-"); i > 0 && i <= 4 && prAllDigits(s[:i]) {
		s = s[i+1:]
	}
	return s
}

func prAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func prValidateAuthorKinds(raw []string, known []string) ([]string, error) {
	out := []string{}
	seen := map[string]bool{}
	for _, name := range raw {
		kind := prCanonicalAuthorKind(name)
		if kind == "" {
			continue
		}
		if !prContainsFold(known, kind) {
			return nil, fmt.Errorf("unknown author_kinds entry %q (valid: %s)", name, listLabel(known))
		}
		if seen[kind] {
			continue
		}
		seen[kind] = true
		out = append(out, kind)
	}
	return out, nil
}

// prCanonicalAuthorKind mirrors the endpoint: "human" is a person, and the
// several clanker spellings are one kind.
func prCanonicalAuthorKind(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "", "any":
		return ""
	case "person", "human":
		return "person"
	case "clanker", "contributor-clanker", "agent":
		return "clanker"
	case "hive":
		return "hive"
	default:
		return strings.ToLower(strings.TrimSpace(kind))
	}
}

type prPrefsSetOp struct{}

func (prPrefsSetOp) Name() string { return WriteOpPRPrefsSet }
func (prPrefsSetOp) Description() string {
	return "Change your own operator PR notice preferences through PUT /api/notifications/pr-prefs, the endpoint the dashboard's PR notifications panel saves through. Needs read-write or above; the store always addresses the caller's own record, never someone else's. events maps an event name (merged, closed, sent_back, stalled, needs_decision, ready_for_human_merge) to the fields to change: enabled, channels (objects with kind and optional name, chosen from this hive's allowed channels), repos, stages, authors, author_kinds and digest (the email channel carries this event in the digest). A named list replaces the stored one; an omitted field keeps its value, and every other event keeps its own settings. With no filters only the PRs you watch notify you. The preview reads your current preferences, shows each event before → after and sends the merged values; write_confirm is refused if they changed after the preview."
}
func (prPrefsSetOp) InputSchema() map[string]any {
	eventSchema := map[string]any{"type": "object", "properties": map[string]any{
		"enabled":      map[string]any{"type": "boolean", "description": "Turn this event on or off for you."},
		"channels":     map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{"kind": stringSchema(), "name": map[string]any{"type": "string"}}, "required": []string{"kind"}, "additionalProperties": false}, "description": "Destinations for this event; empty selects none."},
		"repos":        map[string]any{"type": "array", "items": stringSchema(), "description": "Only PRs in these repositories (owner/repo or a bare name); empty is no repo filter."},
		"stages":       map[string]any{"type": "array", "items": stringSchema(), "description": "Only PRs in these stages (a slug such as needs-author, or a stage name); empty is no stage filter."},
		"authors":      map[string]any{"type": "array", "items": stringSchema(), "description": "Only PRs by these author logins; empty is no author filter."},
		"author_kinds": map[string]any{"type": "array", "items": stringSchema(), "description": "Only PRs by these author kinds (person, clanker, hive); empty is no kind filter."},
		"digest":       map[string]any{"type": "boolean", "description": "Carry this event in the email digest instead of its own message."},
	}, "additionalProperties": false}
	return map[string]any{"type": "object", "properties": map[string]any{
		"events": map[string]any{"type": "object", "minProperties": 1, "description": "Event name → the settings to store for it.", "additionalProperties": eventSchema},
	}, "required": []string{"events"}, "additionalProperties": false}
}

// parsePRPrefsArgs checks the shape of the events argument. Value validation
// against this hive's options happens in PreviewWithProvider, which can read
// them.
func parsePRPrefsArgs(args map[string]any) (map[string]any, error) {
	if err := rejectUnknownKeys(args, WriteOpPRPrefsSet, "events"); err != nil {
		return nil, err
	}
	requested, ok := args["events"].(map[string]any)
	if !ok || len(requested) == 0 {
		return nil, fmt.Errorf("%s.events is required: an object of event name → settings", WriteOpPRPrefsSet)
	}
	for name, raw := range requested {
		if !prKnownEventName(name) {
			return nil, fmt.Errorf("unknown event %q (valid: %s)", name, strings.Join(prnotice.AllEvents, ", "))
		}
		m, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s.events.%s must be an object of settings", WriteOpPRPrefsSet, name)
		}
		if err := rejectUnknownKeys(m, "a PR notification event", "enabled", "channels", "repos", "stages", "authors", "author_kinds", "digest"); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	return requested, nil
}

// Preview checks the arguments only: ConfirmWrite re-runs it without a
// provider to compare the method and path.
func (op prPrefsSetOp) Preview(_ context.Context, args map[string]any) (WritePreview, error) {
	if _, err := parsePRPrefsArgs(args); err != nil {
		return WritePreview{}, err
	}
	return unreadSettingsPreview(WriteOpPRPrefsSet, "notifications.pr_prefs", prPrefsPath, "PR notification preferences"), nil
}

func (op prPrefsSetOp) ConfirmGuard(ctx context.Context, args map[string]any, provider Provider) (string, error) {
	return confirmGuardFingerprint(op.PreviewWithProvider(ctx, args, provider))
}

func (op prPrefsSetOp) PreviewWithProvider(ctx context.Context, args map[string]any, provider Provider) (WritePreview, error) {
	requested, err := parsePRPrefsArgs(args)
	if err != nil {
		return WritePreview{}, err
	}
	state, err := readPRNotificationsState(ctx, provider)
	if err != nil {
		return WritePreview{}, err
	}
	prefs, ok := prSectionPart(state, "prefs")
	if !ok {
		return WritePreview{}, prSectionPartRefusal(state, "prefs", "your own PR notice preferences need read-write or above, and this hive's notice store must be available")
	}
	stored, _ := prefs["events"].(map[string]any)
	if stored == nil {
		return WritePreview{}, fmt.Errorf("your current PR notice preferences could not be read: the prefs answer carries no events; nothing was previewed")
	}
	options, ok := prPrefsOptionsFrom(prefs)
	if !ok {
		return WritePreview{}, fmt.Errorf("your current PR notice preferences could not be read: the prefs answer carries no options, so the channels, repos, stages and author kinds cannot be checked; nothing was previewed")
	}
	names := make([]string, 0, len(requested))
	for name := range requested {
		names = append(names, name)
	}
	sort.Strings(names)
	before := map[string]prEventPrefState{}
	merged := map[string]prEventPrefState{}
	var changes []settingChange
	for _, name := range names {
		if !prKnownEventName(name) {
			return WritePreview{}, fmt.Errorf("unknown event %q (valid: %s)", name, strings.Join(prnotice.AllEvents, ", "))
		}
		raw, ok := requested[name].(map[string]any)
		if !ok {
			return WritePreview{}, fmt.Errorf("%s.events.%s must be an object of settings", WriteOpPRPrefsSet, name)
		}
		current := prEventPrefStateFrom(prEventMap(stored, name))
		before[name] = current
		after, err := prApplyEventChange(current, raw, options)
		if err != nil {
			return WritePreview{}, fmt.Errorf("%s: %w", name, err)
		}
		merged[name] = after
		beforePrint, err := stateFingerprint(current.body())
		if err != nil {
			return WritePreview{}, err
		}
		afterPrint, err := stateFingerprint(after.body())
		if err != nil {
			return WritePreview{}, err
		}
		if beforePrint == afterPrint {
			continue
		}
		c := settingChange{Field: name, Before: current.summary(), After: after.summary()}
		if after.enabled && len(after.channels) == 0 {
			c.Note = "enabled with no channel: nothing is delivered until you choose one"
		} else if after.enabled && len(after.repos) == 0 && len(after.stages) == 0 && len(after.authors) == 0 && len(after.kinds) == 0 {
			c.Note = "no filters: only the PRs you watch notify you"
		}
		changes = append(changes, c)
	}
	if len(changes) == 0 {
		return WritePreview{}, fmt.Errorf("%s changes nothing: your preferences already read that way", WriteOpPRPrefsSet)
	}
	eventsBody := map[string]any{}
	for _, name := range prnotice.AllEvents {
		if after, ok := merged[name]; ok {
			eventsBody[name] = after.body()
			continue
		}
		eventsBody[name] = prEventPrefStateFrom(prEventMap(stored, name)).body()
	}
	fingerprint, err := stateFingerprint(stored)
	if err != nil {
		return WritePreview{}, err
	}
	fields := make([]string, 0, len(changes))
	effects := make([]string, 0, len(changes)+3)
	for _, c := range changes {
		fields = append(fields, c.Field)
		effects = append(effects, c.effect())
	}
	effects = append(effects,
		"Hive saves these as your own preferences through PUT /api/notifications/pr-prefs and records a config_pr_prefs audit entry. Nobody else's preferences or watch list change.",
		"Events you did not name keep their settings. A watch you added is kept.",
		"The next notice after the change uses it; nothing is sent and no pull request is written by this change.",
	)
	return WritePreview{
		Operation:           WriteOpPRPrefsSet,
		Summary:             "Change your PR notification preferences: " + strings.Join(fields, ", "),
		Target:              "notifications.pr_prefs",
		Request:             WriteRequest{Method: http.MethodPut, Path: prPrefsPath, Body: map[string]any{"events": eventsBody}},
		Effects:             effects,
		WideningDisclosure:  prPrefsDisclosure(before, merged),
		ConfirmationMessage: "Confirm changing your PR notification preferences: " + strings.Join(fields, ", ") + ".",
		Details:             map[string]any{"changes": changeDetails(changes)},
		StateFingerprint:    fingerprint,
	}, nil
}

// prEventMap reads one event's stored payload, tolerating a missing or
// non-object entry (a preference that was never set).
func prEventMap(events map[string]any, name string) map[string]any {
	m, _ := events[name].(map[string]any)
	return m
}

func prKnownEventName(name string) bool {
	for _, known := range prnotice.AllEvents {
		if known == name {
			return true
		}
	}
	return false
}

// prPrefsDisclosure names the events that now send more to the caller than
// before: an event newly enabled, or a channel newly chosen for it.
func prPrefsDisclosure(before, after map[string]prEventPrefState) string {
	var widen []string
	names := make([]string, 0, len(after))
	for name := range after {
		names = append(names, name)
	}
	sort.Strings(names)
	channelNames := func(s prEventPrefState) []string {
		out := make([]string, 0, len(s.channels))
		for _, ch := range s.channels {
			m, _ := ch.(map[string]any)
			out = append(out, stringField(m, "kind"))
		}
		return out
	}
	for _, name := range names {
		now := after[name]
		if !now.enabled || len(now.channels) == 0 {
			continue
		}
		was := before[name]
		if !was.enabled {
			widen = append(widen, name+" notices may now reach you on "+listLabel(channelNames(now)))
			continue
		}
		if added, _ := listDiff(channelNames(was), channelNames(now), foldCase); len(added) > 0 {
			widen = append(widen, name+" notices may now also reach you on "+listLabel(added))
		}
	}
	if len(widen) > 0 {
		return "Widening (for you only): " + strings.Join(widen, "; ") + ". A notice still needs the hive-wide switch on."
	}
	return "No widening: this change turns events off, narrows their filters or reaches no new channel. It changes nothing for anyone else."
}
