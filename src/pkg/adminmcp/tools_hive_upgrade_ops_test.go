package adminmcp

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

const upgradeOp = "hive.upgrade"

func upgradeVersion() map[string]any {
	return map[string]any{
		"deployment": map[string]any{"runtime": "podman-quadlet", "podmanMode": "rootless", "upgradeAction": "podman-quadlet-request"},
		"behind":     true, "hash": "aaaaaaa",
		"target": map[string]any{"sha": "bbbbbbb", "channel": "candidate"},
	}
}

func TestHiveUpgradePreviewAndConfirm(t *testing.T) {
	p := &hiveRestartProvider{version: upgradeVersion()}
	h := NewHandler(p, WithWritesEnabled(true))
	preview, id := capPreview(t, h, upgradeOp, map[string]any{})
	if !strings.Contains(strings.Join(preview.Effects, "\n"), "interrupts every running agent turn") ||
		!strings.Contains(preview.WideningDisclosure, "This operation merges, approves and closes nothing itself.") ||
		preview.Details["running"] != "aaaaaaa" || preview.Details["target"] != "bbbbbbb" {
		t.Fatalf("upgrade disclosure = %+v", preview)
	}
	if len(p.requests) != 0 {
		t.Fatal("preview upgraded the hive")
	}
	if _, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id}); err != nil {
		t.Fatal(err)
	}
	if len(p.requests) != 1 || p.requests[0].Method != http.MethodPost ||
		p.requests[0].Path != "/api/self-upgrade" || p.requests[0].Body != nil {
		t.Fatalf("upgrade requests = %+v", p.requests)
	}
}

func TestHiveUpgradeRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(map[string]any)
		args   map[string]any
		want   string
	}{
		"kubernetes": {func(v map[string]any) {
			v["deployment"] = map[string]any{"runtime": "kubernetes", "upgradeAction": "hub"}
		}, nil, "only on Podman/Quadlet"},
		"docker compose": {func(v map[string]any) { v["deployment"] = map[string]any{"runtime": "docker-compose"} }, nil, "only on Podman/Quadlet"},
		"no bridge":      {func(v map[string]any) { delete(v["deployment"].(map[string]any), "upgradeAction") }, nil, "only on Podman/Quadlet"},
		"up to date":     {func(v map[string]any) { v["behind"] = false }, nil, "no change"},
		"image argument": {func(map[string]any) {}, map[string]any{"image": "x"}, "unsupported field"},
	} {
		v := upgradeVersion()
		tc.change(v)
		p := &hiveRestartProvider{version: v}
		_, err := NewHandler(p, WithWritesEnabled(true)).PreviewWrite(context.Background(), map[string]any{"operation": upgradeOp, "args": tc.args})
		if err == nil || !strings.Contains(err.Error(), tc.want) || len(p.requests) != 0 {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}

func TestHiveUpgradeAllowsRootfulPodman(t *testing.T) {
	v := upgradeVersion()
	v["deployment"].(map[string]any)["podmanMode"] = "rootful"
	h := NewHandler(&hiveRestartProvider{version: v}, WithWritesEnabled(true))
	capPreview(t, h, upgradeOp, map[string]any{})
}

func TestHiveUpgradeRefusesChangedTarget(t *testing.T) {
	v := upgradeVersion()
	p := &hiveRestartProvider{version: v}
	h := NewHandler(p, WithWritesEnabled(true))
	_, id := capPreview(t, h, upgradeOp, map[string]any{})
	v["target"].(map[string]any)["sha"] = "ccccccc"
	if _, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id}); err == nil || len(p.requests) != 0 {
		t.Fatalf("stale upgrade confirmed: err = %v, requests = %+v", err, p.requests)
	}
}
