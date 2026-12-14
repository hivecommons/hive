package adminmcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

type hiveRestartProvider struct {
	writeProvider
	version any
	readErr error
	reads   int
}

func (p *hiveRestartProvider) Read(_ context.Context, tool string, _ map[string]any) (any, error) {
	p.reads++
	if tool != ToolVersionRead {
		return nil, fmt.Errorf("unexpected read %s", tool)
	}
	return p.version, p.readErr
}

func TestHiveRestartPreviewAndConfirm(t *testing.T) {
	for _, tc := range []struct {
		name       string
		deployment map[string]any
		mechanism  string
	}{
		{"rootless", map[string]any{"runtime": "podman-quadlet", "podmanMode": "rootless", "upgradeAction": "podman-quadlet-request"}, "Podman/Quadlet host bridge (rootless)"},
		{"rootful", map[string]any{"runtime": "podman-quadlet", "podmanMode": "rootful", "upgradeAction": "podman-quadlet-request"}, "Podman/Quadlet host bridge (rootful)"},
		{"kubernetes", map[string]any{"runtime": "kubernetes"}, "Kubernetes deployment restart patch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &hiveRestartProvider{version: map[string]any{"deployment": tc.deployment}}
			h := NewHandler(p, WithWritesEnabled(true))
			preview, id := capPreview(t, h, WriteOpHiveRestart, map[string]any{})
			if !strings.Contains(preview.Summary, tc.mechanism) ||
				!strings.Contains(preview.ConfirmationMessage, tc.mechanism) ||
				!strings.Contains(strings.Join(preview.Effects, "\n"), "interrupts every running agent turn") ||
				!strings.Contains(preview.WideningDisclosure, "This operation merges, approves and closes nothing itself.") {
				t.Fatalf("restart disclosure = %+v", preview)
			}
			if preview.Details["runtime"] != tc.deployment["runtime"] {
				t.Fatalf("runtime = %v", preview.Details)
			}
			if len(p.requests) != 0 {
				t.Fatal("preview restarted the hive")
			}
			if _, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id}); err != nil {
				t.Fatal(err)
			}
			if len(p.requests) != 1 || p.requests[0].Method != http.MethodPost ||
				p.requests[0].Path != "/api/self-restart" || p.requests[0].Body != nil {
				t.Fatalf("restart requests = %+v", p.requests)
			}
			if _, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id}); !errors.Is(err, ErrConfirmationMissing) {
				t.Fatalf("replayed restart confirmation = %v", err)
			}
			if len(p.requests) != 1 {
				t.Fatal("replayed confirmation restarted again")
			}
		})
	}
}

func TestHiveRestartRefusesUnavailableDeployment(t *testing.T) {
	for _, version := range []any{
		nil,
		"not an object",
		map[string]any{},
		map[string]any{"deployment": map[string]any{"runtime": "docker-compose"}},
		map[string]any{"deployment": map[string]any{"runtime": "unknown"}},
		map[string]any{"deployment": map[string]any{"runtime": "podman-quadlet", "podmanMode": "rootless"}},
		map[string]any{"deployment": map[string]any{"runtime": "podman-quadlet", "podmanMode": "unknown", "upgradeAction": "podman-quadlet-request"}},
	} {
		p := &hiveRestartProvider{version: version}
		h := NewHandler(p, WithWritesEnabled(true))
		if _, err := h.PreviewWrite(context.Background(), map[string]any{"operation": WriteOpHiveRestart}); err == nil {
			t.Fatalf("accepted unavailable deployment: %#v", version)
		}
		pending, err := h.PendingStore.List(context.Background())
		if err != nil || len(pending) != 0 || len(p.requests) != 0 {
			t.Fatalf("unavailable deployment created confirmation or write: %v, %v, %v", pending, p.requests, err)
		}
	}
	p := &hiveRestartProvider{readErr: errors.New("version unavailable")}
	if _, err := NewHandler(p, WithWritesEnabled(true)).PreviewWrite(context.Background(), map[string]any{"operation": WriteOpHiveRestart}); !errors.Is(err, p.readErr) {
		t.Fatalf("version read error = %v", err)
	}
	if _, err := NewHandler(nil, WithWritesEnabled(true)).PreviewWrite(context.Background(), map[string]any{"operation": WriteOpHiveRestart}); err == nil {
		t.Fatal("preview without a provider succeeded")
	}
}

func TestHiveRestartRejectsArgumentsBeforeReading(t *testing.T) {
	for _, field := range []string{"image", "runtime", "path"} {
		p := &hiveRestartProvider{}
		_, err := NewHandler(p, WithWritesEnabled(true)).PreviewWrite(context.Background(), map[string]any{
			"operation": WriteOpHiveRestart,
			"args":      map[string]any{field: "override"},
		})
		if err == nil || !strings.Contains(err.Error(), "unsupported field") || p.reads != 0 {
			t.Fatalf("%s: err=%v reads=%d", field, err, p.reads)
		}
	}
}

func TestHiveRestartRefusesChangedDeployment(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(map[string]any)
	}{
		{"runtime", func(d map[string]any) { d["runtime"] = "kubernetes" }},
		{"host service manager", func(d map[string]any) { d["podmanMode"] = "rootful" }},
		{"bridge unavailable", func(d map[string]any) { delete(d, "upgradeAction") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deployment := map[string]any{"runtime": "podman-quadlet", "podmanMode": "rootless", "upgradeAction": "podman-quadlet-request"}
			p := &hiveRestartProvider{version: map[string]any{"deployment": deployment}}
			h := NewHandler(p, WithWritesEnabled(true))
			_, id := capPreview(t, h, WriteOpHiveRestart, map[string]any{})
			tc.change(deployment)
			if _, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id}); err == nil {
				t.Fatal("confirmed a restart whose deployment changed")
			}
			if len(p.requests) != 0 {
				t.Fatalf("stale confirmation sent requests: %+v", p.requests)
			}
		})
	}
}
