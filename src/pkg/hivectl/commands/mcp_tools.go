package commands

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/pflag"

	"github.com/hivecommons/hive/pkg/hivectl"
)

const (
	// mcpConfirmInput is the extra input of an mcpConfirm tool.
	mcpConfirmInput = "confirm"
	// mcpConfirmFor is how long a confirm code can be used.
	mcpConfirmFor = 10 * time.Minute
	// mcpStartWait is how long the relay_start tool waits for a relay's first
	// status. An AI client may give up on a slower call; the relay goes on
	// starting.
	mcpStartWait = "2m"
)

// mcpFlagsNotOffered are flags that never become a tool's input.
var mcpFlagsNotOffered = map[string]string{ // #nosec G101 -- hivectl flag names and their descriptions; no credential value
	"yes":            "the server passes it after the person confirmed",
	"token-stdin":    "reads a registration token",
	"contributor-id": "is only for --token-stdin",
	"client-name":    "is for programs that register for a person",
	"client-version": "is for programs that register for a person",
	"onboard":        "asks its question on a terminal",
}

// mcpWarnings says, for each mcpConfirm command, what the person agrees to.
var mcpWarnings = map[string]string{
	"hives add":            "Saves a new relay for a saved hive, or, without the relay input, registers this computer's GitHub account with a new hive.",
	"hives hub adopt":      "Registers with the hives the hub lists.",
	"hives hub follow":     "Changes whether you are also registered with hives the hub adds later.",
	"hives hub refresh":    "Can register with hives the hub has added.",
	"hives hub remove":     "Forgets a saved hub.",
	"hives optout":         "Changes whether the hive shows your name on its public leaderboard.",
	"hives preset adopt":   "Changes which repositories you contribute to.",
	"hives preset refresh": "Changes which repositories you contribute to.",
	"hives relay edit":     "Changes what the relay runs from its next start, which can change what it costs.",
	"hives remove":         "Deletes a saved relay or a saved hive. Deleting a hive also discards its registration token, which cannot be shown again: using that hive later means registering again.",
	"hives repos":          "Shows or changes which repositories you contribute to.",
	"relay hand-back":      "Stops the relay's current task and gives it back to the hive. Work that was not pushed is lost.",
	"relay permit":         "Lets the relay take one more task past the limit you set for it.",
	"relay start":          "Starts relays, which use your AI subscription or cost money. With a count lower than the number running, it stops idle copies and lets busy ones finish. With a count it also puts the copies an earlier, lower count drained back to work — the preview's resumes names them, and so does its result — while a drain asked for with relay_drain, or by the launcher's image update, is left alone and that copy still counts towards the count. The auto_update input is a saved choice, not a per-run one: from this start on, the relay's contributor image is kept current. If it reports that a relay is still starting, make the same call again to start the rest.",
	"relay stop":           "Stops the relay and its copies now. A task in progress ends and work that was not pushed is lost. Use relay_drain first to let the task finish.",
	"relay task hand-back": "Stops this task and gives it back to the hive. Work that was not pushed is lost.",
}

// mcpTool is one tool, generated from one hivectl command.
type mcpTool struct {
	name        string
	description string
	class       string
	path        string // the command's words after "hivectl", such as "relay stop"
	arguments   []mcpArgument
	flags       []mcpFlag
	tasks       bool // the command has a --yes flag
}

// mcpArgument is one positional argument of a command.
type mcpArgument struct {
	name     string
	required bool
	choices  []string
}

// mcpFlag is one flag of a command, and the tool input that sets it.
type mcpFlag struct {
	input string
	flag  string
	kind  string // pflag's type name
	usage string
}

// mcpUseArgument matches one positional argument in a command's Use line:
// <name>, [name], [<name>], or choices such as up|down and [ranked|spread].
var mcpUseArgument = regexp.MustCompile(`^(\[?)<?([a-z][a-z|-]*)>?\]?$`)

// mcpArguments reads the positional arguments from a command's Use line, such
// as "status <name>". They end at the first flag. Choices become an argument
// named "choice".
func mcpArguments(use string) []mcpArgument {
	var arguments []mcpArgument
	for _, word := range strings.Fields(use)[1:] {
		match := mcpUseArgument.FindStringSubmatch(word)
		if match == nil {
			break
		}
		argument := mcpArgument{name: match[2], required: match[1] == ""}
		if strings.Contains(match[2], "|") {
			argument.name, argument.choices = "choice", strings.Split(match[2], "|")
		}
		arguments = append(arguments, argument)
	}
	return arguments
}

// mcpTools generates one tool for each command that is not mcpManual. Only
// tools that change something take flags: a flag such as --clear would make a
// reading command delete something.
func mcpTools() []mcpTool {
	var tools []mcpTool
	for path, command := range mcpCommands() {
		class := mcpClasses[path]
		if class != mcpRead && class != mcpChange && class != mcpConfirm {
			continue
		}
		tool := mcpTool{
			name:        strings.NewReplacer(" ", "_", "-", "_").Replace(path),
			description: command.Short + ". Same as `hivectl " + path + "`.",
			class:       class,
			path:        path,
			arguments:   mcpArguments(command.Use),
			tasks:       command.Flags().Lookup("yes") != nil,
		}
		if class == mcpConfirm {
			tool.description += " " + mcpWarnings[path] + " The first call does nothing and returns a confirm code; " +
				"show the person what it says, and call again with the code only after they agree."
		}
		if class != mcpRead {
			command.Flags().VisitAll(func(flag *pflag.Flag) {
				if flag.Hidden || mcpFlagsNotOffered[flag.Name] != "" {
					return
				}
				input := strings.ReplaceAll(flag.Name, "-", "_")
				if slices.ContainsFunc(tool.arguments, func(a mcpArgument) bool { return a.name == input }) {
					input += "_option"
				}
				tool.flags = append(tool.flags, mcpFlag{input: input, flag: flag.Name, kind: flag.Value.Type(), usage: flag.Usage})
			})
		}
		tools = append(tools, tool)
	}
	return tools
}

// schema is the tool's input schema.
func (t mcpTool) schema() map[string]any {
	properties, required := map[string]any{}, []string{}
	for _, argument := range t.arguments {
		property := map[string]any{"type": "string"}
		if argument.choices != nil {
			property["enum"] = argument.choices
		}
		properties[argument.name] = property
		if argument.required {
			required = append(required, argument.name)
		}
	}
	for _, flag := range t.flags {
		property := map[string]any{"type": "string", "description": flag.usage}
		switch flag.kind {
		case "bool":
			property["type"] = "boolean"
		case "int":
			property["type"] = "integer"
		case "float64":
			property["type"] = "number"
		case "stringArray", "stringSlice":
			property["type"], property["items"] = "array", map[string]any{"type": "string"}
		}
		properties[flag.input] = property
	}
	if t.class == mcpConfirm {
		properties[mcpConfirmInput] = map[string]any{
			"type": "string", "description": "The code from the first call, once the person has agreed. Leave it out on the first call.",
		}
	}
	return map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
}

// commandLine turns a call's inputs into the command's arguments. Flags are
// written as --flag=value and the positional arguments follow "--", so no
// value can be read as another flag.
func (t mcpTool) commandLine(given map[string]any) ([]string, error) {
	args := strings.Fields(t.path)
	known := map[string]bool{}
	for _, flag := range t.flags {
		known[flag.input] = true
		value, ok := given[flag.input]
		if !ok || value == nil {
			continue
		}
		values := []any{value}
		if list, isList := value.([]any); isList {
			values = list
		}
		for _, one := range values {
			text, err := mcpValue(flag.input, one)
			if err != nil {
				return nil, err
			}
			args = append(args, "--"+flag.flag+"="+text)
		}
	}
	if t.path == "relay start" && given["wait"] == nil {
		args = append(args, "--wait="+mcpStartWait)
	}
	args = append(args, "--")
	skipped := ""
	for _, argument := range t.arguments {
		known[argument.name] = true
		text := ""
		if value := given[argument.name]; value != nil {
			var err error
			if text, err = mcpValue(argument.name, value); err != nil {
				return nil, err
			}
		}
		switch text = strings.TrimSpace(text); {
		case text == "" && argument.required:
			return nil, fmt.Errorf("%s is required", argument.name)
		case text == "":
			skipped = argument.name
		case skipped != "":
			return nil, fmt.Errorf("%s is required when %s is given", skipped, argument.name)
		default:
			args = append(args, text)
		}
	}
	for input := range given {
		if !known[input] && (input != mcpConfirmInput || t.class != mcpConfirm) {
			return nil, fmt.Errorf("%s has no input %q", t.name, input)
		}
	}
	return args, nil
}

// mcpValue writes one JSON value the way a command line takes it.
func mcpValue(input string, value any) (string, error) {
	switch v := value.(type) {
	case string:
		return v, nil
	case bool:
		return strconv.FormatBool(v), nil
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64), nil
	default:
		return "", fmt.Errorf("%s has a value of the wrong type", input)
	}
}

// mcpConfirmations are the confirm codes handed out and not used yet. Each
// code works once, for the exact command line it was made for.
type mcpConfirmations struct {
	mu      sync.Mutex
	pending map[string]mcpPending
}

type mcpPending struct {
	command string
	expires time.Time
}

// add returns a new code for a command line.
func (c *mcpConfirmations) add(command string) (string, error) {
	random := make([]byte, 8)
	if _, err := rand.Read(random); err != nil {
		return "", fmt.Errorf("make a confirm code: %w", err)
	}
	code := hex.EncodeToString(random)
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	for old, entry := range c.pending {
		if now.After(entry.expires) {
			delete(c.pending, old)
		}
	}
	c.pending[code] = mcpPending{command: command, expires: now.Add(mcpConfirmFor)}
	return code, nil
}

// use reports whether code was made for this command line, and spends it.
func (c *mcpConfirmations) use(code, command string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.pending[code]
	delete(c.pending, code)
	return ok && entry.command == command && time.Now().Before(entry.expires)
}

// mcpPreview is what the first call of an mcpConfirm tool returns.
type mcpPreview struct {
	Done    bool            `json:"done"`
	Command string          `json:"command"`
	Warning string          `json:"warning"`
	Running json.RawMessage `json:"running,omitempty"` // what `relay list` prints
	// Resumes names the copies this call would put back to work, for
	// `relay start --count`: the ones an earlier, lower count drained (#28143).
	Resumes []string `json:"resumes,omitempty"`
	Confirm string   `json:"confirm"`
	Next    string   `json:"next"`
}

// newRelayMCPServer builds the server with every tool of mcpTools.
func newRelayMCPServer(ctx context.Context) *mcp.Server {
	version := hivectl.CurrentVersion(ctx).HivectlVersion
	server := mcp.NewServer(&mcp.Implementation{Name: "hive-relays", Version: version}, nil)
	confirmations := &mcpConfirmations{pending: map[string]mcpPending{}}
	for _, tool := range mcpTools() {
		destructive := tool.class == mcpConfirm
		server.AddTool(&mcp.Tool{
			Name:        tool.name,
			Description: tool.description,
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: tool.class == mcpRead, DestructiveHint: &destructive},
			InputSchema: tool.schema(),
		}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return tool.handle(ctx, req, confirmations), nil
		})
	}
	return server
}

// handle answers one call. A failure is an error result, not a Go error, so
// the AI client sees the reason.
func (t mcpTool) handle(ctx context.Context, req *mcp.CallToolRequest, confirmations *mcpConfirmations) *mcp.CallToolResult {
	given := map[string]any{}
	if len(req.Params.Arguments) > 0 {
		if err := json.Unmarshal(req.Params.Arguments, &given); err != nil {
			return mcpText("the inputs are not valid: "+err.Error(), true)
		}
	}
	args, err := t.commandLine(given)
	if err != nil {
		return mcpText(err.Error(), true)
	}
	if t.class == mcpConfirm {
		key := strings.Join(args, "\x00")
		code, _ := given[mcpConfirmInput].(string)
		if code == "" {
			return t.preview(ctx, args, key, confirmations)
		}
		if !confirmations.use(code, key) {
			return mcpText("nothing was done: this confirm code is unknown, used, older than 10 minutes, or was made for other inputs; "+
				"call without confirm to get a new one", true)
		}
		if t.tasks {
			at := slices.Index(args, "--")
			args = slices.Insert(args, at, "--yes")
		}
	}
	out, err := runMCPCommand(ctx, args)
	if err != nil {
		// Some commands print what they could do before they fail.
		return mcpText(strings.TrimSpace(out+"\n"+err.Error()), true)
	}
	return mcpText(out, false)
}

// preview says what a confirmed call would do, and does nothing.
func (t mcpTool) preview(ctx context.Context, args []string, key string, confirmations *mcpConfirmations) *mcp.CallToolResult {
	shown := make([]string, 0, len(args))
	for _, arg := range args {
		if arg == "--" {
			continue
		}
		if strings.ContainsAny(arg, " \t\n\"'") {
			arg = strconv.Quote(arg)
		}
		shown = append(shown, arg)
	}
	preview := mcpPreview{
		Command: "hivectl " + strings.Join(shown, " "),
		Warning: mcpWarnings[t.path],
		Next:    "Nothing has been done. Show the person the command and the warning. If they agree, call the same tool with the same inputs and this confirm code.",
	}
	if strings.HasPrefix(t.path, "relay ") {
		// An unknown name fails here, before anyone is asked to agree.
		statusOut, err := runMCPCommand(ctx, []string{"relay", "status", "--", args[slices.Index(args, "--")+1]})
		if err != nil {
			return mcpText(err.Error(), true)
		}
		running, err := runMCPCommand(ctx, []string{"relay", "list"})
		if err != nil {
			return mcpText(err.Error(), true)
		}
		preview.Running = json.RawMessage(running)
		if t.path == "relay start" {
			preview.Resumes = relayStartResumes(args, statusOut, running)
		}
	}
	code, err := confirmations.add(key)
	if err != nil {
		return mcpText(err.Error(), true)
	}
	preview.Confirm = code
	text, err := json.Marshal(preview)
	if err != nil {
		return mcpText(err.Error(), true)
	}
	return mcpText(string(text), false)
}

// relayStartResumes names the copies a confirmed `relay start --count` would
// put back to work, from the same plan the command uses: the copies an
// earlier, lower count drained, and never the ones a person or the launcher's
// image update drained (#28143). statusOut is what `relay status -- <name>`
// printed (it names the saved relay the copies derive from) and runningOut
// what `relay list` printed. Without a count, or when either output cannot be
// read, it returns nil; the confirmed call remains the authority.
func relayStartResumes(args []string, statusOut, runningOut string) []string {
	sep := slices.Index(args, "--")
	if sep < 0 || sep+1 >= len(args) {
		return nil
	}
	count := 0
	for _, arg := range args[:sep] {
		if value, ok := strings.CutPrefix(arg, "--count="); ok {
			if n, err := strconv.Atoi(value); err == nil {
				count = n
			}
		}
	}
	if count < 1 {
		return nil
	}
	var status hivectl.RelayStatusV1
	if json.Unmarshal([]byte(statusOut), &status) != nil || status.Name == "" {
		return nil
	}
	var list struct {
		Relays []hivectl.RelayStatusV1 `json:"relays"`
	}
	if json.Unmarshal([]byte(runningOut), &list) != nil {
		return nil
	}
	var running []hivectl.RelayCopy
	for _, row := range list.Relays {
		number := 1
		if row.Name != status.Name {
			base, n, ok := hivectl.SplitRelayCopyName(row.Name)
			if !ok || base != status.Name {
				continue
			}
			number = n
		}
		running = append(running, hivectl.RelayCopy{Number: number, Status: row})
	}
	var names []string
	for _, n := range hivectl.PlanRelayCopies(running, count).Resume {
		names = append(names, hivectl.RelayCopyName(status.Name, n))
	}
	return names
}

// mcpCallKey marks the context of a command that runMCPCommand runs.
type mcpCallKey struct{}

// runMCPCommand runs one hivectl command in this process and returns what it
// prints with -o json.
func runMCPCommand(ctx context.Context, args []string) (string, error) {
	var out, errOut bytes.Buffer
	root := NewRootCommand(strings.NewReader(""), &out, &errOut)
	root.SetArgs(append([]string{"-o", "json"}, args...))
	err := root.ExecuteContext(context.WithValue(ctx, mcpCallKey{}, true))
	return out.String(), err
}

// mcpText is a one-text result, with token-shaped values removed.
func mcpText(text string, isError bool) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: RedactTokens(text)}}, IsError: isError}
}
