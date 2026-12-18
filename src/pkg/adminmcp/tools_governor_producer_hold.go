package adminmcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
)

// governor.producer_hold engages, extends, or releases Drain mode (producer
// hold, hivecommons/hive#23234). It calls the owner-only dashboard endpoint
// POST /api/producers/hold with via="admin-mcp" so the audit log records
// via=admin-mcp and the saved cadences follow the exact same engage/release
// path as the dashboard.
const (
	WriteOpGovernorProducerHold = "governor.producer_hold"

	governorProducerHoldPath    = "/api/producers/hold"
	governorProducerHoldSection = "producer_hold"
)

type governorProducerHoldOp struct{}

type governorProducerHoldArgs struct {
	action  string
	forS    int
	hasForS bool
	until   string
	reason  string
}

func (a governorProducerHoldArgs) hasDeadline() bool {
	return a.hasForS || a.until != ""
}

type producerHoldLiveState struct {
	known      bool
	engaged    bool
	until      string
	reason     string
	savedCount int
	setBy      string
	setAt      string
	producers  []string
}

func (governorProducerHoldOp) Name() string { return WriteOpGovernorProducerHold }

func (governorProducerHoldOp) Description() string {
	return "Engage, extend, or release Drain mode (producer hold) through POST " + governorProducerHoldPath + ". Owner only. action=hold pauses every producing agent in every governor mode while saving their cadences (or, when already engaged, updates the deadline and/or reason without overwriting saved cadences; omitting both for_s and until on an engaged hold preserves its current deadline, while for_s=0 explicitly clears the deadline to unbounded; omitting reason preserves the current reason); action=release restores every saved cadence exactly."
}

func (governorProducerHoldOp) InputSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"action": map[string]any{
				"type":        "string",
				"enum":        []string{"hold", "release"},
				"description": "hold engages Drain mode (or updates an engaged hold's deadline and/or reason without overwriting saved cadences); release restores every saved cadence.",
			},
			"for_s": map[string]any{
				"type":        "integer",
				"minimum":     0,
				"description": "Duration of the hold in seconds (for example 7200 for 2h, 28800 for 8h). Only valid with action=hold; cannot be combined with until. On a new hold, omitting both for_s and until (or passing 0) creates an unbounded hold until released. On an already-engaged hold, omitting both for_s and until preserves the existing deadline, while passing for_s=0 explicitly removes the deadline (unbounded until released).",
			},
			"until": map[string]any{
				"type":        "string",
				"description": "Explicit RFC3339 future timestamp when the hold expires automatically. Only valid with action=hold; cannot be combined with for_s.",
			},
			"reason": map[string]any{
				"type":        "string",
				"description": "Optional operator note shown in the Drain mode banner. Only valid with action=hold. When omitted or empty on an engaged hold, the existing reason is preserved.",
			},
		},
		"required":             []string{"action"},
		"additionalProperties": false,
	}
}

func parseGovernorProducerHoldArgs(args map[string]any) (governorProducerHoldArgs, error) {
	if err := rejectUnknownKeys(args, WriteOpGovernorProducerHold, "action", "for_s", "until", "reason"); err != nil {
		return governorProducerHoldArgs{}, err
	}
	if raw, present := args["action"]; present && raw != nil {
		if _, ok := raw.(string); !ok {
			return governorProducerHoldArgs{}, fmt.Errorf(`action must be "hold" or "release"`)
		}
	}
	action := strings.ToLower(strings.TrimSpace(stringArg(args, "action")))
	if action != "hold" && action != "release" {
		return governorProducerHoldArgs{}, fmt.Errorf(`action must be "hold" or "release"`)
	}
	if action == "release" {
		for _, key := range []string{"for_s", "until", "reason"} {
			if raw, present := args[key]; present && raw != nil {
				return governorProducerHoldArgs{}, fmt.Errorf(`action "release" cannot be combined with %q; omit %s when releasing Drain mode`, key, key)
			}
		}
		return governorProducerHoldArgs{action: "release"}, nil
	}

	forS, hasForS, err := optionalIntArg(args, "for_s")
	if err != nil {
		return governorProducerHoldArgs{}, err
	}
	if hasForS && forS < 0 {
		return governorProducerHoldArgs{}, fmt.Errorf("for_s must not be negative")
	}

	var until string
	if raw, present := args["until"]; present && raw != nil {
		s, ok := raw.(string)
		if !ok {
			return governorProducerHoldArgs{}, fmt.Errorf("until must be an RFC3339 timestamp")
		}
		until = strings.TrimSpace(s)
	}

	var reason string
	if raw, present := args["reason"]; present && raw != nil {
		s, ok := raw.(string)
		if !ok {
			return governorProducerHoldArgs{}, fmt.Errorf("reason must be a string")
		}
		reason = strings.TrimSpace(s)
	}

	if hasForS && until != "" {
		return governorProducerHoldArgs{}, fmt.Errorf("specify at most one of for_s or until, not both")
	}
	if until != "" {
		parsed, err := time.Parse(time.RFC3339, until)
		if err != nil {
			return governorProducerHoldArgs{}, fmt.Errorf("until must be an RFC3339 timestamp")
		}
		if !parsed.After(time.Now().UTC()) {
			return governorProducerHoldArgs{}, fmt.Errorf("until must be in the future")
		}
		until = parsed.UTC().Format(time.RFC3339)
	}

	return governorProducerHoldArgs{
		action:  "hold",
		forS:    forS,
		hasForS: hasForS,
		until:   until,
		reason:  reason,
	}, nil
}

func (governorProducerHoldOp) Preview(_ context.Context, args map[string]any) (WritePreview, error) {
	parsed, err := parseGovernorProducerHoldArgs(args)
	if err != nil {
		return WritePreview{}, err
	}
	return buildProducerHoldPreview(parsed, producerHoldLiveState{}), nil
}

func (governorProducerHoldOp) PreviewWithProvider(ctx context.Context, args map[string]any, provider Provider) (WritePreview, error) {
	parsed, err := parseGovernorProducerHoldArgs(args)
	if err != nil {
		return WritePreview{}, err
	}
	live, err := readProducerHoldState(ctx, provider)
	if err != nil {
		return WritePreview{}, err
	}
	return buildProducerHoldPreview(parsed, live), nil
}

func readProducerHoldState(ctx context.Context, provider Provider) (producerHoldLiveState, error) {
	if provider == nil {
		return producerHoldLiveState{}, nil
	}
	data, err := provider.Read(ctx, ToolSettingsRead, map[string]any{"section": governorProducerHoldSection})
	if err != nil {
		if errors.Is(err, ErrForbidden) {
			return producerHoldLiveState{}, fmt.Errorf("%s needs the current Drain mode state, which only the hive's verified owner can read: %w", WriteOpGovernorProducerHold, err)
		}
		return producerHoldLiveState{}, fmt.Errorf("%s could not read the current Drain mode state (settings_read section %s): %w; nothing was previewed", WriteOpGovernorProducerHold, governorProducerHoldSection, err)
	}
	m, _ := data.(map[string]any)
	if m == nil {
		return producerHoldLiveState{}, nil
	}
	engaged, _ := m["engaged"].(bool)
	savedCount, _ := numberArg(m["saved_count"])
	return producerHoldLiveState{
		known:      true,
		engaged:    engaged,
		until:      stringArg(m, "until"),
		reason:     stringArg(m, "reason"),
		savedCount: savedCount,
		setBy:      stringArg(m, "set_by"),
		setAt:      stringArg(m, "set_at"),
		producers:  stringSliceFromAny(m["producers"]),
	}, nil
}

func producerHoldRequestBody(parsed governorProducerHoldArgs, extend bool) map[string]any {
	body := map[string]any{
		"action": parsed.action,
		"via":    "admin-mcp",
	}
	if parsed.action == "hold" {
		if extend {
			body["extend"] = true
		}
		if parsed.hasForS {
			body["for_s"] = parsed.forS
		}
		if parsed.until != "" {
			body["until"] = parsed.until
		}
		if parsed.reason != "" {
			body["reason"] = parsed.reason
		}
	}
	return body
}

func producerHoldDurationLabel(parsed governorProducerHoldArgs) string {
	switch {
	case parsed.until != "":
		return "until " + parsed.until
	case parsed.forS > 0:
		return "for " + (time.Duration(parsed.forS) * time.Second).String()
	default:
		return "until released"
	}
}

func producerHoldCurrentDurationLabel(live producerHoldLiveState) string {
	if live.until != "" {
		return "until " + live.until
	}
	return "until released"
}

func producerHoldProducersLabel(producers []string) string {
	if len(producers) == 0 {
		return ""
	}
	return strings.Join(producers, ", ")
}

func buildProducerHoldPreview(parsed governorProducerHoldArgs, live producerHoldLiveState) WritePreview {
	extend := parsed.action == "hold" && live.known && live.engaged && (parsed.hasDeadline() || parsed.reason != "")
	req := WriteRequest{
		Method: http.MethodPost,
		Path:   governorProducerHoldPath,
		Body:   producerHoldRequestBody(parsed, extend),
	}
	details := map[string]any{"action": parsed.action}
	if extend {
		details["extend"] = true
	}
	if parsed.hasForS {
		details["for_s"] = parsed.forS
	}
	if parsed.until != "" {
		details["until"] = parsed.until
	}
	if parsed.reason != "" {
		details["reason"] = parsed.reason
	}
	if live.known {
		details["currently_engaged"] = live.engaged
		details["saved_count"] = live.savedCount
		if live.until != "" {
			details["current_until"] = live.until
		}
		if len(live.producers) > 0 {
			details["producers"] = live.producers
		}
	}

	producers := producerHoldProducersLabel(live.producers)

	if parsed.action == "release" {
		var summary, widening, confirmMsg string
		var effects []string
		switch {
		case live.known && !live.engaged:
			summary = "Release Drain mode (currently not engaged; no-op)"
			effects = []string{
				"Drain mode is not currently engaged, so releasing is a no-op and changes no cadences.",
			}
			if producers != "" {
				effects = append(effects, "Producing agents currently configured: "+producers+".")
			}
			widening = "No widening: Drain mode is already off, so releasing changes nothing."
			confirmMsg = "Confirm releasing Drain mode (no-op while not engaged)."
		default:
			if producers != "" {
				summary = "Release Drain mode, restoring saved cadences for: " + producers
				effects = append(effects, fmt.Sprintf("Restore saved cadences across all governor modes (%d saved entries) for: %s.", live.savedCount, producers))
				widening = "Widening: releasing Drain mode resumes producing agents (" + producers + ") at their saved cadences, which will create new work and spend tokens again."
				confirmMsg = "Confirm releasing Drain mode and restoring saved cadences for: " + producers + "."
			} else {
				summary = "Release Drain mode and restore every saved producer cadence"
				effects = append(effects, "Restore every saved producer cadence across all governor modes.")
				widening = "Widening: releasing Drain mode resumes producing agents at their saved cadences, which will create new work and spend tokens again."
				confirmMsg = "Confirm releasing Drain mode and restoring saved producer cadences."
			}
			effects = append(effects,
				"Clear governor.producer_hold and remove the producer-hold system alert.",
				"Record a producer_release audit entry with via=admin-mcp.",
			)
		}
		return WritePreview{
			Operation:           WriteOpGovernorProducerHold,
			Summary:             summary,
			Target:              "Drain mode (governor.producer_hold)",
			Request:             req,
			Effects:             effects,
			WideningDisclosure:  widening,
			ConfirmationMessage: confirmMsg,
			Details:             details,
		}
	}

	dur := producerHoldDurationLabel(parsed)
	var summary, widening, confirmMsg string
	var effects []string
	if live.known && live.engaged {
		curDur := producerHoldCurrentDurationLabel(live)
		keepPaused := "Keep producing agents paused without overwriting their saved cadences."
		summarySuffix := ""
		if producers != "" {
			keepPaused = "Keep producing agents paused without overwriting their saved cadences: " + producers + "."
			summarySuffix = ": " + producers
		}
		switch {
		case !parsed.hasDeadline() && parsed.reason == "":
			summary = "Drain mode is already engaged (" + curDur + "; no-op)"
			effects = append(effects, "Drain mode is already engaged ("+curDur+"); omitting for_s, until, and reason preserves the current deadline and reason as a no-op.")
			if producers != "" {
				summary += ", keeping producing agents paused: " + producers
				effects = append(effects, keepPaused)
			}
			widening = "No widening: Drain mode is already engaged and nothing changes."
			confirmMsg = "Confirm no-op hold while Drain mode is already engaged (" + curDur + ")."
		case !parsed.hasDeadline():
			summary = "Update Drain mode reason (preserving " + curDur + "), keeping producing agents paused" + summarySuffix
			effects = append(effects,
				keepPaused,
				"Preserve the current hold deadline ("+curDur+") and update the reason in governor.producer_hold.",
				"Record a producer_hold audit entry with via=admin-mcp.",
			)
			widening = "No widening: Drain mode remains engaged on the same producing agents; only the reason changes while the deadline and saved cadences stay intact."
			confirmMsg = "Confirm updating Drain mode reason (preserving " + curDur + ")."
		case parsed.hasForS && parsed.forS == 0 && live.until != "":
			durDesc := "until released, removing deadline " + live.until
			summary = "Update Drain mode (" + durDesc + "), keeping producing agents paused" + summarySuffix
			effects = append(effects,
				keepPaused,
				"Remove the current hold deadline ("+live.until+") so Drain mode stays engaged until released, and persist governor.producer_hold.",
				"Record a producer_hold audit entry with via=admin-mcp.",
			)
			widening = "No widening: Drain mode remains engaged on the same producing agents without an automatic expiry; saved cadences stay intact."
			confirmMsg = "Confirm updating Drain mode (" + durDesc + ")."
		default:
			summary = "Update Drain mode (" + dur + "), keeping producing agents paused" + summarySuffix
			effects = append(effects,
				keepPaused,
				"Update the hold deadline ("+dur+") and persist governor.producer_hold.",
				"Record a producer_hold audit entry with via=admin-mcp.",
			)
			widening = "No widening: Drain mode remains engaged on the same producing agents; only the expiry deadline and/or reason change while saved cadences stay intact."
			confirmMsg = "Confirm updating Drain mode (" + dur + ")."
		}
	} else {
		if producers != "" {
			summary = "Engage Drain mode (" + dur + "), pausing producing agents: " + producers
			effects = append(effects, "Pause producing agents in every governor mode: "+producers+".")
			confirmMsg = "Confirm engaging Drain mode (" + dur + "), pausing: " + producers + "."
		} else {
			summary = "Engage Drain mode (" + dur + "), pausing every producing agent"
			effects = append(effects, "Pause every producing agent in every governor mode.")
			confirmMsg = "Confirm engaging Drain mode (" + dur + ")."
		}
		effects = append(effects,
			"Save each producing agent's current cadence in every governor mode so releasing Drain mode restores them exactly.",
			"Persist governor.producer_hold ("+dur+") and raise the producer-hold system alert.",
			"Record a producer_hold audit entry with via=admin-mcp.",
		)
		widening = "Narrowing (no widening): Drain mode pauses producing agents and slows new work creation; resolving and gating agents keep running, and releasing restores the saved cadences."
	}

	return WritePreview{
		Operation:           WriteOpGovernorProducerHold,
		Summary:             summary,
		Target:              "Drain mode (governor.producer_hold)",
		Request:             req,
		Effects:             effects,
		WideningDisclosure:  widening,
		ConfirmationMessage: confirmMsg,
		Details:             details,
	}
}

func stringSliceFromAny(v any) []string {
	switch list := v.(type) {
	case []string:
		out := make([]string, 0, len(list))
		for _, s := range list {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
		sort.Strings(out)
		return out
	case []any:
		out := make([]string, 0, len(list))
		for _, item := range list {
			if s, ok := item.(string); ok {
				if s = strings.TrimSpace(s); s != "" {
					out = append(out, s)
				}
			}
		}
		sort.Strings(out)
		return out
	default:
		return nil
	}
}
