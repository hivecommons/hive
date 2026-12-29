package commands

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/hivecommons/hive/pkg/hivectl"
)

// confirmRelayMCP calls an mcpConfirm tool twice: once for the preview and
// once with its code. between runs after the preview.
func confirmRelayMCP(t *testing.T, client *mcp.ClientSession, tool string, args map[string]any, between func(preview string)) string {
	t.Helper()
	preview, isError := callRelayMCP(t, client, tool, args)
	var first struct {
		Done    bool   `json:"done"`
		Confirm string `json:"confirm"`
	}
	if err := json.Unmarshal([]byte(preview), &first); err != nil || isError || first.Done || first.Confirm == "" {
		t.Fatalf("%s preview = %q (error %v): %v", tool, preview, isError, err)
	}
	between(preview)
	second := map[string]any{"confirm": first.Confirm}
	for name, value := range args {
		second[name] = value
	}
	text, isError := callRelayMCP(t, client, tool, second)
	if isError {
		t.Fatalf("confirmed %s failed: %s", tool, text)
	}
	return text
}

func TestMCPToolsFollowTheClasses(t *testing.T) {
	result, err := connectRelayMCP(t).ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	tools := map[string]*mcp.Tool{}
	for _, tool := range result.Tools {
		tools[tool.Name] = tool
	}
	schema := func(name string) string {
		if tools[name] == nil {
			return ""
		}
		data, err := json.Marshal(tools[name].InputSchema)
		if err != nil {
			t.Fatalf("read the inputs of %s: %v", name, err)
		}
		return string(data)
	}
	offered := 0
	for path, class := range mcpClasses {
		name := strings.NewReplacer(" ", "_", "-", "_").Replace(path)
		tool := tools[name]
		if (class != mcpManual) != (tool != nil) {
			t.Errorf("hivectl %s has class %q, but tool %s offered = %v", path, class, name, tool != nil)
		}
		if tool == nil {
			continue
		}
		offered++
		if tool.Annotations == nil || tool.Annotations.ReadOnlyHint != (class == mcpRead) {
			t.Errorf("tool %s of class %q has the wrong read-only mark", name, class)
		}
		if got := strings.Contains(schema(name), `"confirm"`); got != (class == mcpConfirm) {
			t.Errorf("tool %s of class %q takes a confirm code = %v", name, class, got)
		}
	}
	if len(tools) != offered {
		t.Errorf("%d tools offered, want %d", len(tools), offered)
	}
	for name, want := range map[string]string{
		"relay_status": `"required":["name"]`,
		"relay_start":  `"count"`,
		"hives_move":   `"enum":["up","down"]`,
	} {
		if !strings.Contains(schema(name), want) {
			t.Errorf("%s takes %s, want %s", name, schema(name), want)
		}
	}
	for _, name := range []string{"hives_add", "hives_remove"} {
		if inputs := schema(name); strings.Contains(inputs, "token_stdin") || strings.Contains(inputs, `"yes"`) {
			t.Errorf("%s takes %s, want no token and no yes input", name, inputs)
		}
	}
	if strings.Contains(schema("hives_activity"), "clear") {
		t.Error("the reading tool hives_activity can clear the history")
	}
}

// A command that asks before it acts must be mcpConfirm, and the person must
// be told what they agree to.
func TestMCPConfirmCommandsHaveAWarning(t *testing.T) {
	for path, command := range mcpCommands() {
		if command.Flags().Lookup("yes") != nil && mcpClasses[path] != mcpConfirm && mcpClasses[path] != mcpManual {
			t.Errorf("hivectl %s asks before it acts, but has class %q", path, mcpClasses[path])
		}
		if (mcpClasses[path] == mcpConfirm) != (mcpWarnings[path] != "") {
			t.Errorf("hivectl %s has class %q and the warning %q", path, mcpClasses[path], mcpWarnings[path])
		}
	}
}

func TestMCPCreatesAndDeletesASavedRelay(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())
	withRelayDeps(t, h, "codex")
	client := connectRelayMCP(t)
	saved := func() bool { _, relay := h.profiles(t).FindRelay("acme-codex"); return relay != nil }

	added := confirmRelayMCP(t, client, "hives_add", map[string]any{
		"name": "acme", "relay": "acme-codex", "backend": "codex", "model": "gpt-5", "effort": "high",
	}, func(string) {
		if saved() {
			t.Fatal("the preview already saved the relay")
		}
	})
	if !saved() {
		t.Fatalf("the relay was not saved: %s", added)
	}
	removed := confirmRelayMCP(t, client, "hives_remove", map[string]any{"name": "acme-codex"}, func(string) {
		if !saved() {
			t.Fatal("the preview already deleted the relay")
		}
	})
	if saved() {
		t.Fatalf("the relay was not deleted: %s", removed)
	}
	if strings.Contains(added+removed, "tok-") {
		t.Errorf("a tool returned a registration token: %s %s", added, removed)
	}
}

func TestMCPStartsAndStopsRelays(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	f := newFakeRelays(t, h.dir)
	client := connectRelayMCP(t)

	confirmRelayMCP(t, client, "relay_start", map[string]any{"name": "acme-opus", "count": 2}, func(preview string) {
		f.wantRunning(t)
		if !strings.Contains(preview, "hivectl relay start --count=2") {
			t.Errorf("preview = %s, want the command", preview)
		}
	})
	f.wantRunning(t, "acme-opus", "acme-opus.2")

	f.add(t, "acme-opus", true)
	confirmRelayMCP(t, client, "relay_stop", map[string]any{"name": "acme-opus"}, func(preview string) {
		f.wantRunning(t, "acme-opus", "acme-opus.2")
		if !strings.Contains(preview, "task-1") {
			t.Errorf("preview = %s, want the task that would end", preview)
		}
	})
	f.wantRunning(t)
}

// The relay_start preview names the copies a confirmed call would put back to
// work, and only those: a drain a person asked for is never cancelled (#28143).
func TestMCPRelayStartPreviewNamesTheCopiesItResumes(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	f := newFakeRelays(t, h.dir)
	client := connectRelayMCP(t)

	f.add(t, "acme-opus", false)
	f.add(t, "acme-opus.2", true)
	f.running["acme-opus.2"].State, f.running["acme-opus.2"].Reason = hivectl.RelayStateDraining, "drain_requested"
	f.running["acme-opus.2"].DrainRequestedBy = hivectl.RelayDrainByStartCount
	f.add(t, "acme-opus.3", true)
	f.running["acme-opus.3"].State, f.running["acme-opus.3"].Reason = hivectl.RelayStateDraining, "drain_requested"

	preview, isError := callRelayMCP(t, client, "relay_start", map[string]any{"name": "acme-opus", "count": 3})
	if isError {
		t.Fatalf("relay_start preview = %q", preview)
	}
	var first struct {
		Resumes []string `json:"resumes"`
	}
	if err := json.Unmarshal([]byte(preview), &first); err != nil {
		t.Fatalf("preview = %q: %v", preview, err)
	}
	if len(first.Resumes) != 1 || first.Resumes[0] != "acme-opus.2" {
		t.Fatalf("resumes = %v, want only acme-opus.2, the copy an earlier count drained", first.Resumes)
	}
}

func TestMCPConfirmCodeWorksOnceForItsOwnInputs(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	f := newFakeRelays(t, h.dir)
	f.add(t, "acme-opus", false)
	f.add(t, "other", false)
	client := connectRelayMCP(t)

	preview, _ := callRelayMCP(t, client, "relay_stop", map[string]any{"name": "acme-opus"})
	var first struct {
		Confirm string `json:"confirm"`
	}
	if err := json.Unmarshal([]byte(preview), &first); err != nil {
		t.Fatalf("relay_stop preview = %q: %v", preview, err)
	}
	// The wrong relay is refused, and the code is spent.
	for _, name := range []string{"other", "acme-opus"} {
		text, isError := callRelayMCP(t, client, "relay_stop", map[string]any{"name": name, "confirm": first.Confirm})
		if !isError || !strings.Contains(text, "nothing was done") {
			t.Errorf("relay_stop %s with a wrong or spent code = %q (error %v)", name, text, isError)
		}
	}
	f.wantRunning(t, "acme-opus", "other")
}
