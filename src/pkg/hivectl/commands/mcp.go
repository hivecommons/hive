package commands

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"
)

// The classes of mcpClasses.
const (
	mcpRead    = "read"    // only reads
	mcpChange  = "change"  // changes something that is easy to undo
	mcpConfirm = "confirm" // ends work, can cost money, registers or deletes
	mcpManual  = "manual"  // never a tool; the entry says why
)

// mcpRoots are the commands whose subcommands manage this computer's relays.
// Commands for running a hive (agent, governor, contribute and others) are not
// here on purpose: the admin MCP server covers those.
var mcpRoots = []string{"relay", "hives", "backends"}

// mcpClasses says what `hivectl mcp` may do with each command under mcpRoots.
// A new command needs one line here, or
// TestEveryRelayCommandHasAnMCPClass fails. The tool's name, description and
// arguments come from the command itself. A command is mcpRead only if it
// changes nothing when it runs without flags.
var mcpClasses = map[string]string{
	"backends check":       mcpChange,
	"backends list":        mcpRead,
	"hives activity":       mcpRead,
	"hives add":            mcpConfirm,
	"hives audit":          mcpManual, // can contain commands with secrets
	"hives disable":        mcpChange,
	"hives enable":         mcpChange,
	"hives export":         mcpManual, // moves a registration token
	"hives hub add":        mcpChange,
	"hives hub adopt":      mcpConfirm,
	"hives hub follow":     mcpConfirm,
	"hives hub list":       mcpRead,
	"hives hub refresh":    mcpConfirm,
	"hives hub remove":     mcpConfirm,
	"hives hub show":       mcpRead,
	"hives import":         mcpManual, // moves a registration token
	"hives instance":       mcpManual, // used by the launcher
	"hives list":           mcpRead,
	"hives move":           mcpChange,
	"hives optout":         mcpConfirm,
	"hives preset adopt":   mcpConfirm,
	"hives preset refresh": mcpConfirm,
	"hives reissue":        mcpManual, // replaces a registration token
	"hives relay edit":     mcpConfirm,
	"hives remove":         mcpConfirm,
	"hives rename":         mcpChange,
	"hives repos":          mcpConfirm,
	"hives session":        mcpChange,
	"hives set":            mcpChange,
	"hives stats":          mcpRead,
	"hives strategy":       mcpChange,
	"hives tree":           mcpRead,
	"hives use":            mcpChange,
	"hives waiting":        mcpRead,
	"hives web":            mcpManual, // starts a web server
	"relay drain":          mcpChange,
	"relay hand-back":      mcpConfirm,
	"relay intake":         mcpChange,
	"relay list":           mcpRead,
	"relay logs":           mcpManual, // needs its secrets removed first
	"relay pause":          mcpChange,
	"relay permit":         mcpConfirm,
	"relay resume":         mcpChange,
	"relay start":          mcpConfirm,
	"relay status":         mcpRead,
	"relay stop":           mcpConfirm,
	"relay task hand-back": mcpConfirm,
	"relay task park":      mcpChange,
	"relay task pause":     mcpChange,
	"relay task resume":    mcpChange,
	"relay task unpark":    mcpChange,
}

// newMCPCommand is `hivectl mcp`.
func newMCPCommand(_ *commandEnv) *cobra.Command {
	return &cobra.Command{
		Use:   "mcp",
		Short: "Let an AI client manage this computer's relays over MCP (stdio)",
		Long: "Run a Model Context Protocol server on stdin and stdout, for an AI client such as Claude Code to start. " +
			"Its tools are generated from hivectl's own relay, hives and backends commands. A command that ends work, " +
			"can cost money, registers or deletes first shows what it would do and needs a second call. Commands that " +
			"handle a registration token are not offered. The server opens no network port, and it does not start " +
			"inside a hive agent or a contributor relay's container.",
		Example: "  claude mcp add hive-relays -- hivectl mcp",
		Args:    argsNone(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if name := hiveAgentVariable(); name != "" {
				return fmt.Errorf("hivectl mcp does not run inside a hive agent (%s is set)", name)
			}
			ctx := cmd.Context()
			if ctx == nil {
				ctx = context.Background()
			}
			return newRelayMCPServer(ctx).Run(ctx, &mcp.StdioTransport{})
		},
	}
}

// hiveAgentVariable names the variable that marks this process as part of a
// hive agent or a contributor relay, or is "" for a person's own session.
func hiveAgentVariable() string {
	for _, name := range []string{"HIVE_AGENT_SESSION", "HIVE_AGENT_ID", "HIVE_AGENT"} {
		if os.Getenv(name) != "" {
			return name
		}
	}
	if os.Getenv("HIVE_CONTRIBUTOR_MODE") == "true" {
		return "HIVE_CONTRIBUTOR_MODE"
	}
	return ""
}

// mcpCommands returns every visible command under mcpRoots that has no
// subcommands, keyed by its words after "hivectl", such as "relay status".
func mcpCommands() map[string]*cobra.Command {
	found := map[string]*cobra.Command{}
	var walk func(command *cobra.Command, path string)
	walk = func(command *cobra.Command, path string) {
		if command.Hidden {
			return
		}
		if !command.HasSubCommands() {
			found[path] = command
			return
		}
		for _, sub := range command.Commands() {
			walk(sub, path+" "+sub.Name())
		}
	}
	root := NewRootCommand(strings.NewReader(""), io.Discard, io.Discard)
	for _, command := range root.Commands() {
		for _, name := range mcpRoots {
			if command.Name() == name {
				walk(command, name)
			}
		}
	}
	return found
}
