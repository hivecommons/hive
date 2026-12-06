package adminmcp

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// governor.boost starts and stops the timed governor boost (#21677). It calls
// the owner-only dashboard endpoints from api_governor_boost.go:
//
//	POST   /api/governor/boost  {"duration":"2h","agents":["scanner"],"autoscaleMax":false}
//	DELETE /api/governor/boost
//
// The boost is runtime state with an end time, not a config edit: it survives
// a restart, and ending it restores the configured cadences. The governor
// audits every start, stop and expiry, so this op relies on that audit path
// rather than writing its own entry.
const (
	WriteOpGovernorBoost = "governor.boost"

	governorBoostPath = "/api/governor/boost"

	// The endpoint's bounds (pkg/governor: MinBoostDuration, MaxBoostDuration).
	governorBoostMinDuration = time.Hour
	governorBoostMaxDuration = 72 * time.Hour
	governorBoostDefault     = "24h"
)

type governorBoostOp struct{}

func (governorBoostOp) Name() string { return WriteOpGovernorBoost }
func (governorBoostOp) Description() string {
	return "Start or stop the timed governor boost through POST/DELETE " + governorBoostPath + ". A boost runs the selected agents continuously for a limited time, then restores their configured cadences; it costs tokens at the continuous rate."
}
func (governorBoostOp) InputSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"stop":          map[string]any{"type": "boolean", "description": "Stop the running boost instead of starting one. When true, duration, agents and autoscale_max must be omitted."},
			"duration":      map[string]any{"type": "string", "description": "How long the boost runs, a Go duration such as 2h or 90m. Default 24h; allowed range 1h to 72h."},
			"agents":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Agents or roles to boost, such as scanner or reviewer. Default every agent whose role is scanner."},
			"autoscale_max": map[string]any{"type": "boolean", "description": "Also run the selected agents' autoscaled lanes at autoscale.max for the duration."},
		},
		"additionalProperties": false,
	}
}

func (governorBoostOp) Preview(_ context.Context, args map[string]any) (WritePreview, error) {
	stop, _ := boolArg(args, "stop")
	if stop {
		for _, key := range []string{"duration", "agents", "autoscale_max"} {
			if _, present := args[key]; present {
				return WritePreview{}, fmt.Errorf("stop cannot be combined with %q; stop the running boost or start one, not both", key)
			}
		}
		return WritePreview{
			Operation: WriteOpGovernorBoost,
			Summary:   "Stop the running governor boost",
			Target:    "timed governor boost",
			Request:   WriteRequest{Method: http.MethodDelete, Path: governorBoostPath},
			Effects: []string{
				"End the boost now; every boosted agent returns to its configured cadence in the current mode.",
				"No saved configuration changes.",
				"The stop is written to the audit log with who asked for it.",
			},
			ConfirmationMessage: "Confirm stopping the governor boost.",
			Details:             map[string]any{"stop": true},
		}, nil
	}

	duration := strings.TrimSpace(stringArg(args, "duration"))
	if duration == "" {
		duration = governorBoostDefault
	}
	parsed, err := time.ParseDuration(duration)
	if err != nil {
		return WritePreview{}, fmt.Errorf("duration %q is not a duration like 2h: %w", duration, err)
	}
	if parsed < governorBoostMinDuration || parsed > governorBoostMaxDuration {
		return WritePreview{}, fmt.Errorf("duration must be between %s and %s, got %s", governorBoostMinDuration, governorBoostMaxDuration, duration)
	}
	agents, _, err := stringSliceArg(args, "agents")
	if err != nil {
		return WritePreview{}, err
	}
	autoscale, _ := boolArg(args, "autoscale_max")

	body := map[string]any{"duration": duration}
	if len(agents) > 0 {
		body["agents"] = agents
	}
	if autoscale {
		body["autoscaleMax"] = true
	}
	who := "every scanner-role agent"
	if len(agents) > 0 {
		who = strings.Join(agents, ", ")
	}
	summary := "Start a governor boost for " + duration + " on " + who
	effects := []string{
		"Run the selected agents continuously, in the current governor mode, until the boost ends.",
		"The boost ends at its end time, when the contributor queue empties, when the token budget reaches continuous_budget_pct, or when an owner stops it.",
		"It costs tokens at the continuous rate; holds, pauses, quota and rate-limit backoff, provider budget gates and every merge rule still apply.",
		"No saved configuration changes; a restart keeps the end time.",
	}
	if autoscale {
		effects = append(effects, "Run the selected agents' autoscaled lanes at autoscale.max for the duration.")
	}
	return WritePreview{
		Operation:           WriteOpGovernorBoost,
		Summary:             summary,
		Target:              "timed governor boost",
		Request:             WriteRequest{Method: http.MethodPost, Path: governorBoostPath, Body: body},
		Effects:             effects,
		WideningDisclosure:  "A boost spends tokens at the continuous rate for up to " + duration + ". It is temporary and ends itself at the end time or an empty queue.",
		ConfirmationMessage: "Confirm starting " + summary + ".",
		Details:             map[string]any{"duration": duration, "agents": agents, "autoscale_max": autoscale},
	}, nil
}
