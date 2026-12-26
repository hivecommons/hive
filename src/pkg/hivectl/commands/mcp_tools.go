package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/hivecommons/hive/pkg/hivectl"
)

// mcpTool is one tool, generated from one hivectl command.
type mcpTool struct {
	name        string
	description string
	command     []string
	arguments   []mcpArgument
}

// mcpArgument is one positional argument of a command.
type mcpArgument struct {
	name     string
	required bool
}

// mcpUseArgument matches one positional argument in a command's Use line:
// <name>, [name] or [<name>].
var mcpUseArgument = regexp.MustCompile(`^(\[?)<?([a-z][a-z-]*)>?\]?$`)

// mcpArguments reads the positional arguments from a command's Use line, such
// as "status <name>". They end at the first flag.
func mcpArguments(use string) []mcpArgument {
	var arguments []mcpArgument
	for _, word := range strings.Fields(use)[1:] {
		match := mcpUseArgument.FindStringSubmatch(word)
		if match == nil {
			break
		}
		arguments = append(arguments, mcpArgument{name: match[2], required: match[1] == ""})
	}
	return arguments
}

// mcpTools generates one tool for each mcpRead command. The other classes are
// not offered yet.
func mcpTools() []mcpTool {
	var tools []mcpTool
	for path, command := range mcpCommands() {
		if mcpClasses[path] != mcpRead {
			continue
		}
		tools = append(tools, mcpTool{
			name:        strings.NewReplacer(" ", "_", "-", "_").Replace(path),
			description: command.Short + ". Same as `hivectl " + path + "`.",
			command:     strings.Fields(path),
			arguments:   mcpArguments(command.Use),
		})
	}
	return tools
}

// newRelayMCPServer builds the server with every tool of mcpTools.
func newRelayMCPServer(ctx context.Context) *mcp.Server {
	version := hivectl.CurrentVersion(ctx).HivectlVersion
	server := mcp.NewServer(&mcp.Implementation{Name: "hive-relays", Version: version}, nil)
	for _, tool := range mcpTools() {
		properties, required := map[string]any{}, []string{}
		for _, argument := range tool.arguments {
			properties[argument.name] = map[string]any{"type": "string"}
			if argument.required {
				required = append(required, argument.name)
			}
		}
		server.AddTool(&mcp.Tool{
			Name:        tool.name,
			Description: tool.description,
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
			InputSchema: map[string]any{
				"type": "object", "properties": properties, "required": required, "additionalProperties": false,
			},
		}, tool.handle)
	}
	return server
}

// handle answers one call by running the tool's command in this process. A
// failure is an error result, not a Go error, so the AI client sees the reason.
func (t mcpTool) handle(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	given := map[string]string{}
	if len(req.Params.Arguments) > 0 {
		if err := json.Unmarshal(req.Params.Arguments, &given); err != nil {
			return mcpText("the arguments are not valid: "+err.Error(), true), nil
		}
	}
	// After "--" a value is always a value, never a flag.
	args := append([]string{"-o", "json"}, t.command...)
	args = append(args, "--")
	for _, argument := range t.arguments {
		value := strings.TrimSpace(given[argument.name])
		if value == "" {
			if argument.required {
				return mcpText(argument.name+" is required", true), nil
			}
			break
		}
		args = append(args, value)
	}
	var out, errOut bytes.Buffer
	root := NewRootCommand(strings.NewReader(""), &out, &errOut)
	root.SetArgs(args)
	if err := root.ExecuteContext(ctx); err != nil {
		// Some commands print what they could read before they fail.
		return mcpText(strings.TrimSpace(out.String()+"\n"+err.Error()), true), nil
	}
	return mcpText(out.String(), false), nil
}

// mcpText is a one-text result, with token-shaped values removed.
func mcpText(text string, isError bool) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: RedactTokens(text)}}, IsError: isError}
}

// mcpWarnings says, for each mcpConfirm command, what the person agrees to.
var mcpWarnings = map[string]string{}
