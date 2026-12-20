package adminmcp

import (
	"context"
	"fmt"
	"net/http"
)

const (
	WriteOpUpgradePause  = "upgrade.pause"
	WriteOpUpgradeResume = "upgrade.resume"

	upgradePausePath       = "/api/upgrade-pause"
	upgradePauseMaxMinutes = 7 * 24 * 60
)

type upgradePauseOp struct{}

func (upgradePauseOp) Name() string { return WriteOpUpgradePause }

func (upgradePauseOp) Description() string {
	return "Pause the connected hive's automatic upgrades for a number of minutes (1 to 10080, which is 7 days), through PUT " + upgradePausePath + ". The hub holds the pause and ends it on its own. Owner only."
}

func (upgradePauseOp) InputSchema() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{
		"minutes": map[string]any{"type": "integer", "minimum": 1, "maximum": upgradePauseMaxMinutes, "description": "How long to pause, counted from confirmation."},
	}, "required": []string{"minutes"}, "additionalProperties": false}
}

func (op upgradePauseOp) Preview(_ context.Context, args map[string]any) (WritePreview, error) {
	if err := rejectUnknownKeys(args, op.Name(), "minutes"); err != nil {
		return WritePreview{}, err
	}
	minutes, _, err := optionalNonNegativeIntArg(args, "minutes")
	if err != nil {
		return WritePreview{}, err
	}
	if minutes < 1 || minutes > upgradePauseMaxMinutes {
		return WritePreview{}, fmt.Errorf("minutes must be between 1 and %d", upgradePauseMaxMinutes)
	}
	return WritePreview{
		Operation: op.Name(),
		Summary:   fmt.Sprintf("Pause this hive's automatic upgrades for %d minutes", minutes),
		Target:    "connected hive",
		Request:   WriteRequest{Method: http.MethodPut, Path: upgradePausePath, Body: map[string]any{"minutes": minutes}},
		Effects: []string{
			"No automatic upgrade starts until the pause ends. Fixes, security fixes included, wait too.",
			"A pause already in place is replaced, so its end time changes.",
			"An upgrade already in progress continues, and Upgrade now still works.",
			"The hub decides: it refuses when the caller does not own the hive or automatic upgrades are off, and its answer comes back unchanged.",
		},
		WideningDisclosure:  "No widening: this only delays automatic upgrades, for at most 7 days.",
		ConfirmationMessage: fmt.Sprintf("Confirm pausing this hive's automatic upgrades for %d minutes.", minutes),
	}, nil
}

type upgradeResumeOp struct{}

func (upgradeResumeOp) Name() string { return WriteOpUpgradeResume }

func (upgradeResumeOp) Description() string {
	return "End the pause on the connected hive's automatic upgrades, through DELETE " + upgradePausePath + ". Owner only."
}

func (upgradeResumeOp) InputSchema() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}
}

func (op upgradeResumeOp) Preview(_ context.Context, args map[string]any) (WritePreview, error) {
	if err := rejectUnknownKeys(args, op.Name()); err != nil {
		return WritePreview{}, err
	}
	return WritePreview{
		Operation: op.Name(),
		Summary:   "Resume this hive's automatic upgrades",
		Target:    "connected hive",
		Request:   WriteRequest{Method: http.MethodDelete, Path: upgradePausePath},
		Effects: []string{
			"Automatic upgrades follow their normal schedule again. One that is already due may start soon.",
			"If there is no pause, the hub says so and nothing changes.",
		},
		WideningDisclosure:  "No widening: this restores the hive's own upgrade schedule.",
		ConfirmationMessage: "Confirm resuming this hive's automatic upgrades.",
	}, nil
}
