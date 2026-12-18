package adminmcp

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// Operator PR notification operations (hivecommons/hive#25217, part of
// #25209). pr_events_set changes the owner's hive-wide switch and tuning,
// pr_prefs_set changes the caller's own per-event preferences, and
// pr_follow_set watches or unwatches one PR for the caller. Each sends the
// request the dashboard's PR notifications panel sends (PUT
// /api/notifications/pr-events, PUT /api/notifications/pr-prefs, POST
// /api/pr-follow), so the role gate, validation and durable store are the
// same and a confirmed change matches the dashboard exactly.
//
// The endpoint replaces a list or an event map it receives and leaves an
// omitted field alone (preferences) or answers them all (events), so every
// preview reads the current settings through settings_read section
// pr_notifications, merges the change onto them and sends the merged value.
// write_confirm reads them again and refuses the change if they moved.

const (
	WriteOpPREventsSet = "pr_events_set"
	WriteOpPRPrefsSet  = "pr_prefs_set"
	WriteOpPRFollowSet = "pr_follow_set"

	// The endpoints' own bounds, mirrored so a preview refuses what the write
	// would (pkg/dashboard/pr_notifications_service.go).
	prMaxWindowSeconds  = 24 * 60 * 60
	prMaxBurstThreshold = 1000
	prDisabledValue     = -1
)

func prNotificationsWriteOps() []WriteOp {
	return []WriteOp{prEventsSetOp{}, prPrefsSetOp{}, prFollowSetOp{}}
}

// readPRNotificationsState reads the section that spans the panel's three
// endpoints. A part the caller's role may not read is absent from the answer,
// with a <key>_omitted note; each operation checks for the part it needs.
func readPRNotificationsState(ctx context.Context, provider Provider) (map[string]any, error) {
	if provider == nil {
		return nil, fmt.Errorf("the current PR notification settings could not be read, so the change cannot be merged onto them; nothing was previewed")
	}
	data, err := provider.Read(ctx, ToolSettingsRead, map[string]any{"section": PRNotificationsSection})
	if err != nil {
		return nil, fmt.Errorf("the current PR notification settings could not be read (settings_read section %s): %v; nothing was previewed", PRNotificationsSection, err)
	}
	m, _ := data.(map[string]any)
	if m == nil {
		return nil, fmt.Errorf("the current PR notification settings could not be read: settings_read section %s returned no object; nothing was previewed", PRNotificationsSection)
	}
	return m, nil
}

// prSectionPart returns one part of the section's answer and whether the
// caller's role could read it.
func prSectionPart(state map[string]any, key string) (map[string]any, bool) {
	raw, present := state[key]
	if !present {
		return nil, false
	}
	m, ok := raw.(map[string]any)
	return m, ok
}

// prSectionPartRefusal explains a part the read omitted, so an operation
// tells the caller which role the change needs rather than a bare error.
func prSectionPartRefusal(state map[string]any, key, needs string) error {
	if note, _ := state[key+"_omitted"].(string); strings.TrimSpace(note) != "" {
		return fmt.Errorf("the current settings were not read: %s (%s); the change was not previewed", note, needs)
	}
	return fmt.Errorf("the current settings could not be read, so the change cannot be merged onto them (%s); nothing was previewed", needs)
}

func prIntValue(v any) (int, bool) {
	switch x := v.(type) {
	case float64:
		return int(x), x == float64(int(x))
	case int:
		return x, true
	}
	return 0, false
}

func prContainsFold(list []string, value string) bool {
	for _, item := range list {
		if strings.EqualFold(item, value) {
			return true
		}
	}
	return false
}

// --- notifications.pr_events (owner) --------------------------------------

type prEventsValue struct {
	enabled   bool
	settle    int
	threshold int
	period    int
	channels  []string
}

func prEventsValueFrom(m map[string]any) (prEventsValue, bool) {
	var v prEventsValue
	b, ok := m["enabled"].(bool)
	if !ok {
		return v, false
	}
	v.enabled = b
	for _, f := range []struct {
		key string
		dst *int
	}{
		{"settleWindowSeconds", &v.settle},
		{"burstThreshold", &v.threshold},
		{"burstPeriodSeconds", &v.period},
	} {
		n, ok := prIntValue(m[f.key])
		if !ok {
			return v, false
		}
		*f.dst = n
	}
	channels, ok := stringsField(m, "allowedChannels")
	if !ok {
		return v, false
	}
	v.channels = channels
	return v, true
}

// prEventsChange is the merged result of pr_events_set: each field set only
// when the caller named it.
type prEventsChange struct {
	enabled   *bool
	settle    *int
	threshold *int
	period    *int
	channels  *[]string
}

func parsePREventsArgs(args map[string]any, known []string) (prEventsChange, error) {
	var ch prEventsChange
	if err := rejectUnknownKeys(args, WriteOpPREventsSet, "enabled", "settle_window_seconds", "burst_threshold", "burst_period_seconds", "allowed_channels"); err != nil {
		return ch, err
	}
	if raw, present := args["enabled"]; present && raw != nil {
		b, ok := raw.(bool)
		if !ok {
			return ch, fmt.Errorf("%s.enabled must be true or false", WriteOpPREventsSet)
		}
		ch.enabled = &b
	}
	for _, f := range []struct {
		key string
		max int
		dst **int
	}{
		{"settle_window_seconds", prMaxWindowSeconds, &ch.settle},
		{"burst_threshold", prMaxBurstThreshold, &ch.threshold},
		{"burst_period_seconds", prMaxWindowSeconds, &ch.period},
	} {
		if raw, present := args[f.key]; !present || raw == nil {
			continue
		}
		n, ok, err := optionalIntArg(args, f.key)
		if err != nil || !ok {
			return ch, fmt.Errorf("%s.%s must be an integer", WriteOpPREventsSet, f.key)
		}
		if n < prDisabledValue || n > f.max {
			return ch, fmt.Errorf("%s.%s must be between %d (disabled) and %d", WriteOpPREventsSet, f.key, prDisabledValue, f.max)
		}
		*f.dst = &n
	}
	if _, present := args["allowed_channels"]; present {
		list, ok := stringsField(args, "allowed_channels")
		if !ok {
			return ch, fmt.Errorf("%s.allowed_channels must be a list of channel names", WriteOpPREventsSet)
		}
		normalized, err := prNormalizeChannels(list, known)
		if err != nil {
			return ch, err
		}
		ch.channels = &normalized
	}
	if ch.enabled == nil && ch.settle == nil && ch.threshold == nil && ch.period == nil && ch.channels == nil {
		return ch, fmt.Errorf("give at least one of enabled, settle_window_seconds, burst_threshold, burst_period_seconds or allowed_channels")
	}
	return ch, nil
}

// prNormalizeChannels mirrors the endpoint: lower-case each name, drop an
// empty entry, refuse an unknown one and sort the result.
func prNormalizeChannels(in, known []string) ([]string, error) {
	seen := map[string]bool{}
	out := []string{}
	for _, raw := range in {
		name := strings.ToLower(strings.TrimSpace(raw))
		if name == "" {
			continue
		}
		if known != nil && !prContainsFold(known, name) {
			return nil, fmt.Errorf("unknown channel %q (valid: %s)", raw, listLabel(known))
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	sort.Strings(out)
	return out, nil
}

type prEventsSetOp struct{}

func (prEventsSetOp) Name() string { return WriteOpPREventsSet }
func (prEventsSetOp) Description() string {
	return "Change the hive-wide operator PR notice settings through PUT /api/notifications/pr-events, the endpoint Settings → Notifications saves through. Owner only: the endpoint refuses any other role. enabled turns notices on or off for the whole hive (off by default, so an upgrade sends nothing). settle_window_seconds is how long a stage event must hold before its notice goes out (0 is the 5m default, -1 disables the wait). burst_threshold is how many notices one channel may receive inside burst_period_seconds before the rest are coalesced into one summary (0 is the default 5, -1 disables coalescing). allowed_channels limits which channels may carry a notice (empty allows every configured channel; operators can only choose from this list). The preview reads the current values and shows each change; write_confirm is refused if they changed after the preview."
}
func (prEventsSetOp) InputSchema() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{
		"enabled":               map[string]any{"type": "boolean", "description": "Turn operator PR notices on or off for the whole hive."},
		"settle_window_seconds": map[string]any{"type": "integer", "minimum": prDisabledValue, "maximum": prMaxWindowSeconds, "description": "Seconds a stage event must hold before its notice goes out; 0 is the 5m default, -1 sends at once."},
		"burst_threshold":       map[string]any{"type": "integer", "minimum": prDisabledValue, "maximum": prMaxBurstThreshold, "description": "Notices one channel may receive inside the burst period before the rest are summarised; 0 is the default 5, -1 disables coalescing."},
		"burst_period_seconds":  map[string]any{"type": "integer", "minimum": prDisabledValue, "maximum": prMaxWindowSeconds, "description": "The coalescing window in seconds; 0 is the 2m default."},
		"allowed_channels":      map[string]any{"type": "array", "items": stringSchema(), "description": "Channel kinds notices may use (ntfy, slack, discord, push, email_digest); an empty list allows every configured channel."},
	}, "additionalProperties": false}
}

// Preview checks the arguments only: ConfirmWrite re-runs it without a
// provider to compare the method and path, and ConfirmGuard reads the current
// settings through PreviewWithProvider.
func (op prEventsSetOp) Preview(_ context.Context, args map[string]any) (WritePreview, error) {
	if _, err := parsePREventsArgs(args, nil); err != nil {
		return WritePreview{}, err
	}
	return unreadSettingsPreview(WriteOpPREventsSet, "notifications.pr_events", prEventsPath, "operator PR notice settings"), nil
}

func (op prEventsSetOp) ConfirmGuard(ctx context.Context, args map[string]any, provider Provider) (string, error) {
	return confirmGuardFingerprint(op.PreviewWithProvider(ctx, args, provider))
}

func (op prEventsSetOp) PreviewWithProvider(ctx context.Context, args map[string]any, provider Provider) (WritePreview, error) {
	state, err := readPRNotificationsState(ctx, provider)
	if err != nil {
		return WritePreview{}, err
	}
	events, ok := prSectionPart(state, "events")
	if !ok {
		return WritePreview{}, prSectionPartRefusal(state, "events", "the hive-wide PR notice switch is owner only")
	}
	before, ok := prEventsValueFrom(events)
	if !ok {
		return WritePreview{}, fmt.Errorf("the current PR notice settings could not be read: the events answer is missing enabled, the settle window, the burst limits or the channels; nothing was previewed")
	}
	known, _ := stringsField(events, "knownChannels")
	ch, err := parsePREventsArgs(args, known)
	if err != nil {
		return WritePreview{}, err
	}
	after := before
	body := map[string]any{}
	var changes []settingChange
	if ch.enabled != nil && *ch.enabled != before.enabled {
		after.enabled = *ch.enabled
		body["enabled"] = after.enabled
		changes = append(changes, settingChange{Field: "enabled", Before: before.enabled, After: after.enabled})
	}
	for _, f := range []struct {
		field, bodyKey string
		change         *int
		before, after  *int
		zero           int
		note           string
	}{
		{"settle_window_seconds", "settleWindowSeconds", ch.settle, &before.settle, &after.settle, int(config.DefaultPREventsSettleWindow / time.Second), "a stage event must hold this long before its notice goes out"},
		{"burst_threshold", "burstThreshold", ch.threshold, &before.threshold, &after.threshold, config.DefaultPREventsBurstThreshold, "one channel may receive this many notices per burst period before the rest are summarised"},
		{"burst_period_seconds", "burstPeriodSeconds", ch.period, &before.period, &after.period, int(config.DefaultPREventsBurstPeriod / time.Second), "the coalescing window"},
	} {
		if f.change == nil {
			continue
		}
		value := *f.change
		if value == 0 {
			value = f.zero
		}
		*f.after = value
		body[f.bodyKey] = value
		if value != *f.before {
			note := f.note
			if value == prDisabledValue {
				note = "disabled"
			}
			changes = append(changes, settingChange{Field: f.field, Before: *f.before, After: value, Note: note})
		}
	}
	if ch.channels != nil {
		after.channels = *ch.channels
		body["allowedChannels"] = after.channels
		if !sameList(before.channels, after.channels, foldCase) {
			c := settingChange{Field: "allowed_channels", Before: before.channels, After: after.channels}
			if len(after.channels) == 0 {
				c.Note = "empty: every configured channel is allowed"
			}
			changes = append(changes, c)
		}
	}
	if len(changes) == 0 {
		return WritePreview{}, fmt.Errorf("%s changes nothing: the settings already read that way", WriteOpPREventsSet)
	}
	fingerprint, err := stateFingerprint(events)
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
		"Hive saves it through PUT /api/notifications/pr-events, re-syncs the managed dashboard-notify-pr-* hooks and records a config_pr_events audit entry, with no restart.",
		"Only what the switch allows changes: every operator's own per-event choices, channels and filters stay as they are, and an event an operator has not enabled sends nothing.",
		"This write itself sends no notice and writes nothing to any pull request.",
	)
	return WritePreview{
		Operation:           WriteOpPREventsSet,
		Summary:             "Change the hive-wide operator PR notice settings: " + strings.Join(fields, ", "),
		Target:              "notifications.pr_events",
		Request:             WriteRequest{Method: http.MethodPut, Path: prEventsPath, Body: body},
		Effects:             effects,
		WideningDisclosure:  prEventsDisclosure(before, after),
		ConfirmationMessage: "Confirm changing the hive-wide operator PR notice settings: " + strings.Join(fields, ", ") + ".",
		Details:             map[string]any{"changes": changeDetails(changes)},
		StateFingerprint:    fingerprint,
	}, nil
}

// prEventsDisclosure names what the change lets the hive send that it could
// not before.
func prEventsDisclosure(before, after prEventsValue) string {
	var widen []string
	if !before.enabled && after.enabled {
		widen = append(widen, "the hive starts sending PR notices to the channels each operator chose")
	}
	if before.enabled && after.enabled {
		added, _ := listDiff(before.channels, after.channels, foldCase)
		if len(added) > 0 {
			widen = append(widen, "channels newly permitted to carry notices: "+listLabel(added))
		}
		if after.settle >= 0 && (before.settle < 0 || after.settle < before.settle) {
			widen = append(widen, fmt.Sprintf("stage notices go out after %ds instead of %ds", after.settle, before.settle))
		} else if after.settle < 0 && before.settle >= 0 {
			widen = append(widen, "stage notices go out at once, with no settle window")
		}
	}
	if len(widen) > 0 {
		return "Widening: " + strings.Join(widen, "; ") + "."
	}
	return "No widening: fewer or no notices are sent than before. The switch is still the ceiling: no event sends until an operator enables it."
}
