package proxy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unicode/utf8"
)

// On an inference backend Hive is the harness: the translator forwards tool
// results to the model, and one large result (a full test log, a big diff)
// can push the turn past the model's context window, so the server refuses it
// (hivecommons/hive#22342). Each tool_result in a request the proxy builds is
// therefore capped: a head and a tail are kept around a visible elision
// marker, and the full body is spilled to the agent's workspace so the agent
// can read or search it on demand. Requests the proxy does not build (Claude
// Code's own turns to Anthropic) never reach this code.
const (
	// DefaultToolResultMaxBytes is the cap on one tool_result when the
	// backend sets no tool_result_max_bytes.
	DefaultToolResultMaxBytes = 32 << 10

	// minToolResultMaxBytes is the smallest cap honored, so the head, tail
	// and notes always have room. A smaller configured value is raised to it.
	minToolResultMaxBytes = 1 << 10

	// toolResultSpillDir is where spilled bodies live, relative to the
	// agent's workspace.
	toolResultSpillDir = ".hive/tool-results"
)

var (
	errNoToolResultWorkspace     = errors.New("no agent workspace is known for this route")
	errToolResultWorkspaceUnsafe = errors.New("agent workspace is not a clean absolute path")
)

// toolResultLogger is the logger the compactor warns through; a var so
// tests can capture it.
var toolResultLogger = slog.Default

// toolResultSpillWarned records the agent/workspace pairs already warned
// about a failed spill, so a missing workspace logs once, not per request.
var toolResultSpillWarned sync.Map

// effectiveToolResultMaxBytes resolves a configured cap: 0 is the default,
// a negative value turns the cap off (returns 0), and a value below
// minToolResultMaxBytes is raised to it.
func effectiveToolResultMaxBytes(configured int) int {
	switch {
	case configured < 0:
		return 0
	case configured == 0:
		return DefaultToolResultMaxBytes
	case configured < minToolResultMaxBytes:
		return minToolResultMaxBytes
	}
	return configured
}

// ToolResultWorkspace returns the workspace of agentName under workRoot, the
// directory its CLI runs in. It refuses an agent name that is not a single
// path element and a workRoot that is not a clean absolute path, so a crafted
// name cannot point the spill outside the work root.
func ToolResultWorkspace(workRoot, agentName string) (string, error) {
	if !filepath.IsAbs(workRoot) || filepath.Clean(workRoot) != workRoot {
		return "", fmt.Errorf("%w: work root %q", errToolResultWorkspaceUnsafe, workRoot)
	}
	if agentName == "" || agentName == "." || agentName == ".." || strings.ContainsAny(agentName, `/\`) || !filepath.IsLocal(agentName) {
		return "", fmt.Errorf("%w: agent name %q", errToolResultWorkspaceUnsafe, agentName)
	}
	return filepath.Join(workRoot, agentName), nil
}

// toolResultCompactor caps tool results for one translated request. A nil
// compactor leaves every result unchanged.
type toolResultCompactor struct {
	maxBytes  int
	workspace string
	agent     string
}

// newToolResultCompactor returns the compactor for route, or nil when the
// cap is turned off.
func newToolResultCompactor(route *InferenceRoute, agentName string) *toolResultCompactor {
	if route == nil {
		return nil
	}
	maxBytes := effectiveToolResultMaxBytes(route.ToolResultMaxBytes)
	if maxBytes == 0 {
		return nil
	}
	return &toolResultCompactor{maxBytes: maxBytes, workspace: route.Workspace, agent: agentName}
}

// compact returns content unchanged when its JSON encoding fits the cap.
// Otherwise it spills the full body and returns the head, the elision
// marker, the tail and a note naming the spill file. When the spill fails
// the result is truncated only, and the failure is logged once per agent
// and workspace.
func (c *toolResultCompactor) compact(content string) string {
	if c == nil || serializedLen(content) <= c.maxBytes {
		return content
	}
	spillPath, err := spillToolResult(c.workspace, []byte(content))
	if err != nil {
		c.warnOnce(err)
		spillPath = ""
	}
	return compactToolResult(content, c.maxBytes, spillPath)
}

func (c *toolResultCompactor) warnOnce(err error) {
	if _, seen := toolResultSpillWarned.LoadOrStore(c.agent+"\x00"+c.workspace, struct{}{}); seen {
		return
	}
	toolResultLogger().Warn("inference tool result not spilled; truncating only",
		"agent", c.agent, "workspace", c.workspace, "max_bytes", c.maxBytes, "error", err)
}

// serializedLen is the size of s as it goes on the wire: its JSON encoding,
// which is what the translated request carries.
func serializedLen(s string) int {
	b, err := json.Marshal(s)
	if err != nil {
		return len(s)
	}
	return len(b)
}

// compactToolResult keeps a head and a tail of content around an elision
// marker, followed by a note that names spillPath (or says nothing was
// saved), such that the JSON encoding of the result is at most maxBytes.
func compactToolResult(content string, maxBytes int, spillPath string) string {
	note := fmt.Sprintf("\n\n[hive: this tool result was %d bytes, over the %d-byte limit. The full output was not saved.]", len(content), maxBytes)
	if spillPath != "" {
		note = fmt.Sprintf("\n\n[hive: this tool result was %d bytes, over the %d-byte limit. The full output is saved at %s; read or grep that file for the elided part.]", len(content), maxBytes, spillPath)
	}
	budget := maxBytes
	for {
		head, tail := headAndTail(content, budget)
		out := head + fmt.Sprintf("\n\n… %d bytes elided …\n\n", len(content)-len(head)-len(tail)) + tail + note
		over := serializedLen(out) - maxBytes
		if over <= 0 || budget == 0 {
			return out
		}
		budget = max(budget-over, 0)
	}
}

// headAndTail splits budget bytes of s between a head and a tail, cut on
// UTF-8 boundaries so no rune is split.
func headAndTail(s string, budget int) (head, tail string) {
	h := min(budget/2, len(s))
	for h > 0 && h < len(s) && !utf8.RuneStart(s[h]) {
		h--
	}
	start := max(len(s)-(budget-budget/2), h)
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[:h], s[start:]
}

// spillToolResult writes data to <workspace>/.hive/tool-results/<sha256>.txt
// (mode 0600) and returns the file's path. The workspace must be a clean
// absolute directory; everything under it is opened through os.Root, so a
// symlink that leads out of the workspace fails the write instead of being
// followed. When the proxy runs as root the files are given to the
// workspace's owner, the agent, so it can read them.
func spillToolResult(workspace string, data []byte) (string, error) {
	if workspace == "" {
		return "", errNoToolResultWorkspace
	}
	if !filepath.IsAbs(workspace) || filepath.Clean(workspace) != workspace {
		return "", fmt.Errorf("%w: %q", errToolResultWorkspaceUnsafe, workspace)
	}
	info, err := os.Stat(workspace)
	if err != nil {
		return "", fmt.Errorf("agent workspace: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("agent workspace %s is not a directory", workspace)
	}
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()

	_, statErr := root.Lstat(path.Dir(toolResultSpillDir))
	createdParent := errors.Is(statErr, os.ErrNotExist)
	if err := root.MkdirAll(toolResultSpillDir, 0o700); err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	rel := path.Join(toolResultSpillDir, hex.EncodeToString(sum[:])+".txt")
	f, err := root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	_, werr := f.Write(data)
	cerr := f.Close()
	if err := errors.Join(werr, cerr); err != nil {
		return "", err
	}
	// O_CREATE's mode does not apply to a file that already existed.
	if err := root.Chmod(rel, 0o600); err != nil {
		return "", err
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && os.Geteuid() == 0 && int(st.Uid) != 0 {
		owned := []string{toolResultSpillDir, rel}
		if createdParent {
			owned = append(owned, path.Dir(toolResultSpillDir))
		}
		for _, name := range owned {
			if err := root.Lchown(name, int(st.Uid), int(st.Gid)); err != nil {
				return "", err
			}
		}
	}
	return filepath.Join(workspace, filepath.FromSlash(rel)), nil
}
