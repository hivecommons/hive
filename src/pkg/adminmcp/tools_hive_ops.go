package adminmcp

import (
	"context"
	"fmt"
	"net/http"
)

const WriteOpHiveRestart = "hive.restart"

type hiveRestartOp struct{}

func (hiveRestartOp) Name() string { return WriteOpHiveRestart }
func (hiveRestartOp) Description() string {
	return "Restart the connected hive on its current image through POST /api/self-restart. Interrupts every running agent turn. Owner only."
}
func (hiveRestartOp) InputSchema() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}
}
func (op hiveRestartOp) Preview(_ context.Context, args map[string]any) (WritePreview, error) {
	if err := rejectUnknownKeys(args, op.Name()); err != nil {
		return WritePreview{}, err
	}
	return WritePreview{
		Operation: op.Name(),
		Summary:   "Restart the connected hive on its current image",
		Target:    "connected hive",
		Request:   WriteRequest{Method: http.MethodPost, Path: "/api/self-restart"},
		Effects: []string{
			"This interrupts every running agent turn.",
			"The existing restart endpoint enforces the owner role and records the request in the audit log.",
			"Acceptance is not proof of completion, and the connection may close. Reconnect and check version_read.startedAt for a new process start before retrying.",
		},
		WideningDisclosure:  "No widening: this restarts only the connected hive on its current image. This operation merges, approves and closes nothing itself.",
		ConfirmationMessage: "Confirm restarting the connected hive and interrupting every running agent turn.",
	}, nil
}

func (op hiveRestartOp) PreviewWithProvider(ctx context.Context, args map[string]any, p Provider) (WritePreview, error) {
	preview, err := op.Preview(ctx, args)
	if err != nil {
		return WritePreview{}, err
	}
	if p == nil {
		return WritePreview{}, fmt.Errorf("hive.restart requires deployment information from version_read")
	}
	raw, err := p.Read(ctx, ToolVersionRead, map[string]any{})
	if err != nil {
		return WritePreview{}, fmt.Errorf("read deployment before restart: %w", err)
	}
	version, _ := raw.(map[string]any)
	deployment, _ := version["deployment"].(map[string]any)
	runtime, _ := deployment["runtime"].(string)
	state := map[string]any{"runtime": runtime}
	var mechanism string
	switch runtime {
	case "podman-quadlet":
		mode, _ := deployment["podmanMode"].(string)
		action, _ := deployment["upgradeAction"].(string)
		if (mode != "rootless" && mode != "rootful") || action != "podman-quadlet-request" {
			return WritePreview{}, fmt.Errorf("hive.restart requires an available Podman/Quadlet host bridge; configure the bridge or restart hive.service on the host")
		}
		state["podmanMode"] = mode
		state["upgradeAction"] = action
		mechanism = "Podman/Quadlet host bridge (" + mode + ")"
		preview.Effects = append(preview.Effects, "File one image-free restart request for the host bridge. The host helper must support restart requests; an older helper will reject it.")
	case "kubernetes":
		mechanism = "Kubernetes deployment restart patch"
		preview.Effects = append(preview.Effects, "After confirmation, the endpoint checks self-upgrade RBAC and patches only deployment/hive's pod-template restartedAt annotation. It refuses while an upgrade is in progress.")
	default:
		return WritePreview{}, fmt.Errorf("hive.restart is unavailable for deployment runtime %q; only Podman/Quadlet with the host bridge and Kubernetes are supported", runtime)
	}
	preview.Summary += " via " + mechanism
	preview.ConfirmationMessage = "Confirm restarting the connected hive via " + mechanism + " and interrupting every running agent turn."
	preview.Details = state
	preview.StateFingerprint, err = stateFingerprint(state)
	if err != nil {
		return WritePreview{}, err
	}
	return preview, nil
}

func (op hiveRestartOp) ConfirmGuard(ctx context.Context, args map[string]any, p Provider) (string, error) {
	return confirmGuardFingerprint(op.PreviewWithProvider(ctx, args, p))
}
