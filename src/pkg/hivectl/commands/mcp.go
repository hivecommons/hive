package commands

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"
)

// The classes of mcpClasses.
const mcpRead = "read"

// mcpClasses says what `hivectl mcp` may do with each command.
var mcpClasses = map[string]string{}

// newMCPCommand is `hivectl mcp`.
func newMCPCommand(_ *commandEnv) *cobra.Command {
	return &cobra.Command{
		Use:     "mcp",
		Short:   "Let an AI client read this computer's relays over MCP (stdio)",
		Example: "  claude mcp add hive-relays -- hivectl mcp",
		Args:    argsNone(),
		RunE:    func(*cobra.Command, []string) error { return nil },
	}
}

// mcpCommands returns the commands the tools are generated from.
func mcpCommands() map[string]*cobra.Command {
	return map[string]*cobra.Command{"relay list": {Use: "list"}}
}

// newRelayMCPServer builds the server; its tools answer nothing useful yet.
func newRelayMCPServer(_ context.Context) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "hive-relays"}, nil)
	for _, name := range []string{"relay_list", "relay_status", "hives_list"} {
		server.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}},
			func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "{}"}}}, nil
			})
	}
	return server
}
