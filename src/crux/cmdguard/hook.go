package cmdguard

import (
	"encoding/json"
	"io"
	"path"
	"slices"
	"strings"
	"unicode"
)

// BlockExitCode is the PreToolUse exit code that blocks the tool call. Every
// backend that runs the guard as a hook treats only this code as a block, so
// a missing or crashing guard binary must be made to block too (the hook
// command appends `|| exit 2` for exactly that).
const BlockExitCode = 2

// MaxHookPayloadBytes bounds one PreToolUse payload.
const MaxHookPayloadBytes = 4 << 20

type hookPayload struct {
	ToolName  string         `json:"tool_name"`
	ToolInput map[string]any `json:"tool_input"`
}

var editToolMarkers = []string{"write", "edit", "replace", "patch", "create", "delete", "move", "rename", "insert", "apply"}

// pathInputKeys are the tool_input keys that carry a filesystem path for the
// file-access tools (Read, Write, Edit, NotebookEdit, Grep, Glob). A payload
// with no command key is checked through them for literal sensitive paths.
var pathInputKeys = []string{"file_path", "path", "notebook_path"}

// SensitivePathMarkers are substrings that name credential files and token
// stores: the fleet's shared CLI logins under the shared agent home, and the
// hive's own key material. The same literal match applies to command text
// (including `python -c "open(...)"`) and file-tool paths. The list is
// compiled in and has no opt-out.
var SensitivePathMarkers = []string{
	// Fleet CLI logins (the same set the contributor session homes copy).
	".claude/.credentials.json",
	".copilot/config.json",
	".gemini/oauth_creds.json",
	".gemini/google_accounts.json",
	".gemini/antigravity-cli",
	".codex/auth.json",
	"opencode/auth.json",
	// Hive-owned token stores and key material.
	"/data/copilot-user-token",
	"/data/secrets",
	"/etc/hive/hive.yaml",
	"hive.yaml.runtime",
}

// TouchesSensitivePath reports whether s names a credential file or token
// store. It is a lexical test, like the protected markers it sits beside: a
// path assembled at run time from pieces the string does not spell out stays
// outside its reach.
func TouchesSensitivePath(s string) bool {
	return namesMarker(s, SensitivePathMarkers)
}

// namesMarker reports whether s, a path or text that embeds paths, contains one
// of markers as written or once redundant slashes, `.` and `..` are resolved.
// The as-written test stays, so cleaning can only add refusals.
func namesMarker(s string, markers []string) bool {
	contains := func(t string) bool {
		return slices.ContainsFunc(markers, func(m string) bool { return strings.Contains(t, m) })
	}
	// The whole string covers a path with spaces or punctuation in it; the
	// fields cover paths embedded in commands or interpreter source.
	if contains(s) || contains(path.Clean(s)) {
		return true
	}
	return slices.ContainsFunc(strings.FieldsFunc(s, isPathDelimiter), func(f string) bool {
		return contains(path.Clean(f))
	})
}

func isPathDelimiter(r rune) bool {
	return unicode.IsSpace(r) || strings.ContainsRune("\"'`()<>;|&=,", r)
}

// CheckHook decides one PreToolUse payload read from r. A payload it cannot
// read is denied.
func CheckHook(r io.Reader, denied []string) Decision {
	return New(denied, Options{}).CheckHook(r)
}

// CheckHook decides one PreToolUse payload read from r. A payload it cannot
// read is denied.
func (g *Guard) CheckHook(r io.Reader) Decision {
	raw, err := io.ReadAll(io.LimitReader(r, MaxHookPayloadBytes+1))
	if err != nil || len(raw) > MaxHookPayloadBytes {
		return refuse("", "hook payload could not be read")
	}
	var p hookPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return refuse("", "hook payload is not valid JSON")
	}
	for _, key := range []string{"command", "cmd"} {
		if cmd, ok := p.ToolInput[key].(string); ok {
			return g.Decide(cmd)
		}
	}
	for _, key := range pathInputKeys {
		if s, ok := p.ToolInput[key].(string); ok && TouchesSensitivePath(s) {
			return refuse("", "tool call touches a sensitive credential or token path")
		}
	}
	name := strings.ToLower(p.ToolName)
	for _, m := range editToolMarkers {
		if !strings.Contains(name, m) {
			continue
		}
		for key, v := range p.ToolInput {
			// These fields carry file contents. Keep checking other inputs
			// such as the source and destination of a rename.
			switch key {
			case "content", "old_string", "new_string", "new_source":
				continue
			}
			if s, ok := v.(string); ok && len(s) < MaxCommandBytes && g.touchesProtected(s) {
				return refuse("", "tool call touches a Hive-managed settings or hook file")
			}
		}
	}
	return Decision{}
}

// touchesProtected also checks an operand naming the containing directory.
// Removing or renaming ~/.claude removes the settings link even when the
// command never spells out settings.json. Other files inside it stay usable.
func (g *Guard) touchesProtected(s string) bool {
	if namesMarker(s, g.protected) {
		return true
	}
	clean := path.Clean(s)
	for _, marker := range g.protected {
		parent := path.Dir(marker)
		if parent != "." && (clean == parent || strings.HasSuffix(clean, "/"+parent)) {
			return true
		}
	}
	return false
}
