package commands

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// workflowTestServer serves the workflow-model API surface the commands
// read: the catalogue, one model with its entry, the save that stores a
// copy, and the delete.
func workflowTestServer(t *testing.T, saved *map[string]any) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/workflows":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"workflows": []any{
					map[string]any{"name": "hive-default", "version": "1", "source": "built-in", "provenance": "built-in", "compiled": true, "states": 12, "columns": 6, "readOnly": true},
					map[string]any{"name": "cncf-techdocs", "version": "1", "source": "hand", "provenance": "local", "compiled": true, "states": 5, "columns": 4},
				},
				"bindings": []any{},
				"enabled":  true,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/workflows/hive-default/1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"entry": map[string]any{"name": "hive-default", "version": "1", "source": "built-in", "provenance": "built-in", "compiled": true, "states": 12, "columns": 6, "readOnly": true, "description": "Hive's built-in issue and pull-request lifecycle"},
				"model": map[string]any{
					"apiVersion": "workflow.hivecommons.dev/v1alpha1",
					"metadata":   map[string]any{"name": "hive-default"},
					"spec": map[string]any{
						"meta":        map[string]any{"source": "built-in", "provenance": "built-in", "description": "Hive's built-in issue and pull-request lifecycle"},
						"initial":     "open",
						"columns":     []any{map[string]any{"id": "open", "label": "Open", "states": []any{"open"}}},
						"states":      []any{map[string]any{"id": "open", "label": "Open"}},
						"transitions": []any{},
					},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/workflows":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if saved != nil {
				*saved = body
			}
			meta, _ := body["spec"].(map[string]any)["meta"].(map[string]any)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"entry": map[string]any{
				"name": body["metadata"].(map[string]any)["name"], "version": "2", "provenance": meta["provenance"], "compiled": true,
			}})
		case r.Method == http.MethodDelete && r.URL.Path == "/api/workflows/cncf-techdocs/1":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestWorkflowList(t *testing.T) {
	server := workflowTestServer(t, nil)
	defer server.Close()
	out, _, err := execute(t, server, "", "workflow", "list")
	if err != nil {
		t.Fatalf("workflow list: %v", err)
	}
	for _, want := range []string{"hive-default", "cncf-techdocs", "built-in", "local"} {
		if !strings.Contains(out, want) {
			t.Errorf("list output missing %q:\n%s", want, out)
		}
	}
	// The default output mode is a table: rows of cells, not the indented
	// JSON blob printTable falls back to for a slice it cannot lay out.
	if strings.Contains(out, "{") || strings.Contains(out, "\"") {
		t.Errorf("list must render a catalogue table, got JSON:\n%s", out)
	}
	for _, header := range []string{"name", "provenance", "compiled"} {
		if !strings.Contains(out, header) {
			t.Errorf("list table missing column %q:\n%s", header, out)
		}
	}
}

func TestWorkflowGet(t *testing.T) {
	server := workflowTestServer(t, nil)
	defer server.Close()
	out, _, err := execute(t, server, "", "workflow", "get", "hive-default", "1")
	if err != nil {
		t.Fatalf("workflow get: %v", err)
	}
	for _, want := range []string{"hive-default@1", "source=built-in", "compiled=true"} {
		if !strings.Contains(out, want) {
			t.Errorf("get output missing %q:\n%s", want, out)
		}
	}
}

// A copy is the dashboard's Duplicate from the terminal (hivecommons/hive#28667):
// a new name, provenance local, the next free version, the origin named in
// the description — and meta.source kept exactly as the original's: it
// records where the model came from, a value the model carries.
func TestWorkflowCopy(t *testing.T) {
	var saved map[string]any
	server := workflowTestServer(t, &saved)
	defer server.Close()
	out, _, err := execute(t, server, "", "workflow", "copy", "hive-default", "1", "my-lifecycle")
	if err != nil {
		t.Fatalf("workflow copy: %v", err)
	}
	if !strings.Contains(out, "Saved my-lifecycle@2") {
		t.Errorf("copy output = %q", out)
	}
	if saved == nil {
		t.Fatal("no model was posted")
	}
	if name := saved["metadata"].(map[string]any)["name"]; name != "my-lifecycle" {
		t.Errorf("copy name = %v", name)
	}
	meta := saved["spec"].(map[string]any)["meta"].(map[string]any)
	if meta["provenance"] != "local" {
		t.Errorf("copy provenance = %v", meta["provenance"])
	}
	if meta["source"] != "built-in" {
		t.Errorf("copy must keep the original source, got %v", meta["source"])
	}
	if v, _ := meta["version"].(string); v != "" {
		t.Errorf("copy must post an empty version so the store assigns the next free one, got %q", v)
	}
	if d, _ := meta["description"].(string); !strings.Contains(d, "(copy of hive-default@1)") {
		t.Errorf("copy description = %q", d)
	}
}

func TestWorkflowCopyRefusesBadName(t *testing.T) {
	server := workflowTestServer(t, nil)
	defer server.Close()
	_, _, err := execute(t, server, "", "workflow", "copy", "hive-default", "1", "My Lifecycle")
	if err == nil {
		t.Fatal("copy should refuse a name the store would refuse")
	}
	var usage *usageError
	if !errors.As(err, &usage) {
		t.Errorf("bad name: err = %v, want a usage error", err)
	}
}

func TestWorkflowDelete(t *testing.T) {
	server := workflowTestServer(t, nil)
	defer server.Close()
	if _, _, err := execute(t, server, "", "workflow", "delete", "cncf-techdocs", "1"); err == nil {
		t.Fatal("delete must refuse without --yes")
	}
	out, _, err := execute(t, server, "", "workflow", "delete", "cncf-techdocs", "1", "--yes")
	if err != nil {
		t.Fatalf("workflow delete --yes: %v", err)
	}
	if !strings.Contains(out, "ok") {
		t.Errorf("delete output = %q", out)
	}
}
