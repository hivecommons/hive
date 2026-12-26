package commands

import (
	"context"
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// connectRelayMCP connects an MCP client to a fresh `hivectl mcp` server.
func connectRelayMCP(t *testing.T) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	clientSide, serverSide := mcp.NewInMemoryTransports()
	server, err := newRelayMCPServer(ctx).Connect(ctx, serverSide, nil)
	if err != nil {
		t.Fatalf("start the server: %v", err)
	}
	t.Cleanup(func() { _ = server.Close() })
	client, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, clientSide, nil)
	if err != nil {
		t.Fatalf("connect the client: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// callRelayMCP calls one tool and returns its text and whether it is an error.
func callRelayMCP(t *testing.T, client *mcp.ClientSession, tool string, args map[string]any) (string, bool) {
	t.Helper()
	result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("call %s: %v", tool, err)
	}
	if len(result.Content) != 1 {
		t.Fatalf("%s returned %d content items, want 1", tool, len(result.Content))
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("%s returned %T, want text", tool, result.Content[0])
	}
	return text.Text, result.IsError
}

// A command added to `hivectl relay`, `hives` or `backends` must say what
// `hivectl mcp` may do with it, so the tools never fall behind the commands.
func TestEveryRelayCommandHasAnMCPClass(t *testing.T) {
	commands := mcpCommands()
	for path := range commands {
		if mcpClasses[path] == "" {
			t.Errorf("hivectl %s has no entry in mcpClasses (src/pkg/hivectl/commands/mcp.go)", path)
		}
		if group, _, _ := strings.Cut(path, " "); group != "relay" && group != "hives" && group != "backends" {
			t.Errorf("hivectl %s is not for this computer's relays, so hivectl mcp must not cover it", path)
		}
	}
	for path := range mcpClasses {
		if commands[path] == nil {
			t.Errorf("mcpClasses names %q, which is not a visible hivectl command", path)
		}
	}
}

func TestMCPToolsAreGeneratedFromReadCommands(t *testing.T) {
	result, err := connectRelayMCP(t).ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	tools := map[string]*mcp.Tool{}
	for _, tool := range result.Tools {
		tools[tool.Name] = tool
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Errorf("tool %s is not marked read-only", tool.Name)
		}
	}
	read := 0
	for path, class := range mcpClasses {
		name := strings.NewReplacer(" ", "_", "-", "_").Replace(path)
		if class == mcpRead {
			read++
		}
		if (class == mcpRead) != (tools[name] != nil) {
			t.Errorf("hivectl %s has class %q, but tool %s offered = %v", path, class, name, tools[name] != nil)
		}
	}
	if len(tools) != read {
		t.Errorf("%d tools offered, want one for each of the %d read commands", len(tools), read)
	}
	status := tools["relay_status"]
	if status == nil {
		t.Fatal("no relay_status tool")
	}
	schema, err := json.Marshal(status.InputSchema)
	if err != nil {
		t.Fatalf("read the input schema: %v", err)
	}
	if !strings.Contains(string(schema), `"required":["name"]`) {
		t.Errorf("relay_status takes %s, want a required name from the command's Use line", schema)
	}
}

func TestRelayMCPReadsRelaysWithoutTokens(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	f := newFakeRelays(t, h.dir)
	f.add(t, "acme-opus", false)
	f.add(t, "acme-opus.2", true)
	client := connectRelayMCP(t)

	running, isError := callRelayMCP(t, client, "relay_list", nil)
	var list struct {
		Relays []struct {
			Name  string `json:"name"`
			State string `json:"state"`
		} `json:"relays"`
	}
	if err := json.Unmarshal([]byte(running), &list); err != nil || isError {
		t.Fatalf("relay_list = %q (error %v): %v", running, isError, err)
	}
	var got []string
	for _, relay := range list.Relays {
		got = append(got, relay.Name+"="+relay.State)
	}
	if want := "acme-opus=idle acme-opus.2=working"; strings.Join(got, " ") != want {
		t.Fatalf("running relays = %q, want %q", strings.Join(got, " "), want)
	}

	status, isError := callRelayMCP(t, client, "relay_status", map[string]any{"name": "acme-opus.2"})
	if isError || !strings.Contains(status, `"task-1"`) {
		t.Errorf("relay_status = %q (error %v), want its task", status, isError)
	}
	saved, isError := callRelayMCP(t, client, "hives_list", nil)
	if isError || !strings.Contains(saved, `"claude-opus-4-6"`) {
		t.Errorf("hives_list = %q (error %v), want the saved model", saved, isError)
	}
	// twoHives saves the registration tokens tok-acme and tok-other.
	for _, text := range []string{running, status, saved} {
		if strings.Contains(text, "tok-") {
			t.Errorf("a tool returned a registration token: %s", text)
		}
	}
}

func TestRelayMCPTreatsTheNameAsAName(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	newFakeRelays(t, h.dir)
	client := connectRelayMCP(t)

	for name, want := range map[string]string{
		"--help": `no saved hive or relay named "--help"`,
		"":       "name is required",
	} {
		text, isError := callRelayMCP(t, client, "relay_status", map[string]any{"name": name})
		if !isError || !strings.Contains(text, want) {
			t.Errorf("relay_status %q = %q (error %v), want an error with %q", name, text, isError, want)
		}
	}
}

func TestRelayMCPDoesNotStartInsideAnAgent(t *testing.T) {
	h := newHivesHarness(t)
	for _, name := range []string{"HIVE_AGENT_SESSION", "HIVE_AGENT_ID", "HIVE_AGENT"} {
		t.Setenv(name, "")
	}
	t.Setenv("HIVE_CONTRIBUTOR_MODE", "true")
	err := h.run(t, "", "mcp")
	if err == nil || !strings.Contains(err.Error(), "HIVE_CONTRIBUTOR_MODE") {
		t.Fatalf("hivectl mcp inside a relay returned %v, want a refusal that names HIVE_CONTRIBUTOR_MODE", err)
	}
}

// recipesWithoutHivectl are the `just contribute-*` recipes that do not run
// hivectl, so `hivectl mcp` cannot offer them, each with the reason.
var recipesWithoutHivectl = map[string]string{
	"contribute-browse":        "opens The Commons in a web browser",
	"contribute-check":         "checks an AI tool; the backends tools cover it",
	"contribute-check-backend": "checks an AI tool; the backends tools cover it",
	"contribute-k8s":           "writes a Kubernetes manifest, not a relay on this computer",
	"contribute-k8s-brokered":  "runs relays on Kubernetes, not on this computer",
	"contribute-mlx":           "runs a local model",
	"contribute-mlx-serve":     "runs a local model server",
	"contribute-mlx-setup":     "installs a local model",
	"contribute-quota":         "maintains the quota readings",
	"contribute-setup":         "first registration, which creates a credential",
	"contribute-standby":       "hands work over between AI tools",
	"contribute-status":        "shows the hub, not this computer's relays",
	"contribute-stop":          "same as hivectl relay stop",
}

// A new `just contribute-*` recipe must run a hivectl command, which gives the
// MCP server the same feature, or say here why it does not.
func TestContributeRecipesRunHivectl(t *testing.T) {
	justfile, err := os.ReadFile("../../../../Justfile")
	if err != nil {
		t.Fatalf("read the Justfile: %v", err)
	}
	header := regexp.MustCompile(`^(contribute[a-z0-9-]*)[^:]*:`)
	runsHivectl, current := map[string]bool{}, ""
	for _, line := range strings.Split(string(justfile), "\n") {
		if line != "" && !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") {
			current = ""
			if match := header.FindStringSubmatch(line); match != nil {
				current = match[1]
				runsHivectl[current] = false
			}
		} else if current != "" && strings.Contains(line, "hivectl") {
			runsHivectl[current] = true
		}
	}
	if len(runsHivectl) == 0 {
		t.Fatal("found no contribute recipe in the Justfile")
	}
	for recipe, runs := range runsHivectl {
		if !runs && recipesWithoutHivectl[recipe] == "" {
			t.Errorf("just %s does not run hivectl; call a hivectl command, or add it to recipesWithoutHivectl with the reason", recipe)
		}
	}
	for recipe := range recipesWithoutHivectl {
		if _, ok := runsHivectl[recipe]; !ok {
			t.Errorf("recipesWithoutHivectl names %q, which is not in the Justfile", recipe)
		}
	}
}
