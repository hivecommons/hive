package proxy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"
)

// On the OSS-model backends (vLLM, llm-d, LiteLLM and named gateways) the
// proxy IS the harness: it translates the CLI's Anthropic request into an
// OpenAI one and forwards every tool_result block verbatim. One large tool
// output — a full test log, a big diff, a `gh api` dump — can push the turn
// past the model's context window, and the server then refuses it
// (hivecommons/hive#19913, hivecommons/hive#22342). The CLI backends manage
// their own context; this only concerns requests the proxy builds.
//
// Each oversized tool_result is therefore compacted to a bounded size, keeping
// a head and a tail around a visible elision marker, and the full body is
// spilled to a file in the agent's workspace that the agent can read or grep
// on demand.
const (
	// DefaultToolResultMaxBytes is the default cap on one tool_result block,
	// measured on the serialized (JSON-encoded) content string. It is ~8k
	// tokens of ASCII, small enough that several oversized results in one
	// conversation still leave room for the prompt and the reply.
	DefaultToolResultMaxBytes = 32 * 1024

	// toolResultTailDivisor splits the budget between head and tail: the tail
	// gets a quarter, because the end of a command's output (the error, the
	// summary line, the exit) is usually the part that matters most.
	toolResultTailDivisor = 4

	// toolResultMinTailBytes keeps the tail meaningful on a very small budget.
	toolResultMinTailBytes = 512

	// toolResultSpillDirRel is where full tool results are spilled, relative
	// to the agent's workspace.
	toolResultSpillDirRel = ".hive/tool-results"
	// toolResultSpillDirMode and toolResultSpillFileMode keep the spilled
	// bytes private to the owning user; the file holds raw tool output.
	toolResultSpillDirMode  = 0o700
	toolResultSpillFileMode = 0o600

	// toolResultSpillSuffixFormat is appended to a compacted block so the
	// agent knows where the full result went. It counts against the cap.
	toolResultSpillSuffixFormat = "\n\n[Full tool result saved to %s]"

	// toolResultElisionFormat is the visible marker between the head and the
	// tail. %d is the number of original bytes not included.
	toolResultElisionFormat = "\n… %d bytes elided …\n"

	// toolResultFitAttempts bounds the shrink loop in fitToolResult; each pass
	// removes at least the overshoot, so a handful is always enough.
	toolResultFitAttempts = 32

	// toolResultSpillFailedKey prefixes the warned-map key for a failed spill,
	// keeping it apart from the missing-workspace key (the bare agent name).
	toolResultSpillFailedKey = "spill-failed:"
)

// toolResultCompactor caps and spills oversized tool_result blocks for one
// translated request. A nil compactor is the "not a proxy-built request" case
// and leaves every block untouched.
type toolResultCompactor struct {
	maxBytes  int
	workspace string // resolved agent workspace; "" = unknown
	agent     string
	logger    *slog.Logger
	// warned records agents already told about a missing workspace or a
	// failed spill, so the truncate-only fallback logs once per agent and
	// cause rather than on every oversized result (hivecommons/hive#22885).
	warned *sync.Map
}

// compact returns body unchanged when it fits. Otherwise it spills the full
// body (when the workspace resolves) and returns a head+tail slice with an
// elision marker and, when spilled, the path of the complete result. The
// result is guaranteed to serialize within maxBytes whenever a positive cap
// is set.
func (c *toolResultCompactor) compact(body string) string {
	if c == nil {
		return body
	}
	maxBytes := c.maxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultToolResultMaxBytes
	}
	if serializedLen(body) <= maxBytes {
		return body
	}

	suffix := ""
	if c.workspace == "" {
		c.warnNoWorkspaceOnce()
	} else if path, err := c.spill(body); err == nil {
		suffix = fmt.Sprintf(toolResultSpillSuffixFormat, path)
	} else {
		c.warnSpillFailedOnce(err)
	}

	out, _ := fitToolResult(body, suffix, maxBytes)
	return out
}

// spill writes the full body to <workspace>/.hive/tool-results/<sha256>.txt
// with mode 0600 and returns the path. The file is content-addressed, so a
// conversation that resends the same result reuses one file. All writes go
// through an os.Root at the workspace, so no symlink in the agent-controlled
// workspace can redirect the spill outside it (#23748). The error names
// the step that failed (for example a workspace the proxy cannot write to).
func (c *toolResultCompactor) spill(body string) (string, error) {
	if c.workspace == "" {
		return "", errors.New("agent workspace unknown")
	}
	sum := sha256.Sum256([]byte(body))
	name := hex.EncodeToString(sum[:])
	path, ok := toolResultSpillPath(c.workspace, name)
	if !ok {
		return "", errors.New("unsafe spill path")
	}
	// The workspace is the agent's own directory and the agent controls its
	// contents, while the spill runs here with the proxy's privileges,
	// outside the agent's sandbox. A plain MkdirAll/OpenFile would follow a
	// planted symlink — in .hive/tool-results or in the spill file itself,
	// whose content-addressed name the agent can predict from its own
	// request body — and create, truncate, overwrite and chmod a file
	// outside the workspace (#23748). Every operation therefore goes
	// through an os.Root pinned at the workspace: a symlink escaping it
	// fails the spill and the caller falls back to truncating only.
	root, err := os.OpenRoot(filepath.Clean(c.workspace))
	if err != nil {
		return "", fmt.Errorf("open workspace root: %w", err)
	}
	defer root.Close()
	dirRel := filepath.FromSlash(toolResultSpillDirRel)
	if err := root.MkdirAll(dirRel, toolResultSpillDirMode); err != nil {
		return "", fmt.Errorf("create spill dir: %w", err)
	}
	f, err := root.OpenFile(filepath.Join(dirRel, name+".txt"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, toolResultSpillFileMode)
	if err != nil {
		return "", fmt.Errorf("open spill file: %w", err)
	}
	// O_CREATE's mode applies on create only; a file left behind by an older
	// build could still be group/world readable, so pin it every write. The
	// chmod is on the already-confined file descriptor, not a re-resolved
	// path, so it cannot be redirected by a swapped symlink.
	if err := f.Chmod(toolResultSpillFileMode); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("chmod spill file: %w", err)
	}
	if _, err := f.WriteString(body); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("write spill file: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("close spill file: %w", err)
	}
	return path, nil
}

// warnSpillFailedOnce logs a failed spill one time per agent, with the cause.
// The fallback (truncate without a spill path) is safe, and a workspace the
// proxy cannot write to fails the same way on every oversized result, so a
// warning per request only floods the log and trips the fleet's repeated-error
// self-report (hivecommons/hive#22885).
func (c *toolResultCompactor) warnSpillFailedOnce(err error) {
	if c.logger == nil {
		return
	}
	if c.warned != nil {
		if _, loaded := c.warned.LoadOrStore(toolResultSpillFailedKey+c.agent, struct{}{}); loaded {
			return
		}
	}
	c.logger.Warn("tool result spill failed; truncating only",
		"agent", c.agent, "workspace", c.workspace, "error", err)
}

// warnNoWorkspaceOnce logs the truncate-only fallback one time per agent.
func (c *toolResultCompactor) warnNoWorkspaceOnce() {
	if c.logger == nil || c.warned == nil {
		return
	}
	if _, loaded := c.warned.LoadOrStore(c.agent, struct{}{}); loaded {
		return
	}
	c.logger.Warn("tool result compaction: agent workspace unknown, truncating without spill",
		"agent", c.agent)
}

// fitToolResult returns body (plus suffix) cut to at most maxBytes of
// serialized JSON. It keeps a head and a tail around the elision marker.
// The second result reports whether anything was elided.
func fitToolResult(body, suffix string, maxBytes int) (string, bool) {
	if serializedLen(body+suffix) <= maxBytes {
		return body + suffix, false
	}
	// The outer quotes cost two bytes and suffix costs its serialized length
	// (quotes included), so this is the encoded room left for head and tail.
	budget := maxBytes - serializedLen(suffix)
	for attempt := 0; attempt < toolResultFitAttempts && budget > 1; attempt++ {
		headN, tailStart := splitToolResult(body, budget)
		elided := tailStart - headN
		if elided <= 0 {
			break
		}
		out := body[:headN] + fmt.Sprintf(toolResultElisionFormat, elided) + body[tailStart:] + suffix
		got := serializedLen(out)
		if got <= maxBytes {
			return out, true
		}
		budget -= got - maxBytes
	}
	// Pathological input (dense escapes): keep the largest prefix that fits.
	prefix, _ := fitToolResultPrefix(body, suffix, maxBytes)
	return prefix, true
}

// splitToolResult splits a budget between the head and the tail of body,
// aligned to UTF-8 rune boundaries. It returns the head length and the byte
// offset where the tail starts.
func splitToolResult(body string, budget int) (headN, tailStart int) {
	tailN := budget / toolResultTailDivisor
	if tailN < toolResultMinTailBytes && budget >= 2*toolResultMinTailBytes {
		tailN = toolResultMinTailBytes
	}
	if tailN > len(body) {
		tailN = len(body)
	}
	headN = budget - tailN
	if headN < 0 {
		headN = 0
	}
	if headN+tailN > len(body) {
		headN = len(body) - tailN
	}
	// Never cut a rune in half: move the head back and the tail forward to the
	// nearest rune start.
	for headN > 0 && headN < len(body) && !utf8.RuneStart(body[headN]) {
		headN--
	}
	tailStart = len(body) - tailN
	for tailStart < len(body) && !utf8.RuneStart(body[tailStart]) {
		tailStart++
	}
	return headN, tailStart
}

// fitToolResultPrefix is the last-resort truncation: the largest run of body
// that fits, then the suffix. n shrinks by at least one byte each pass (by the
// measured overshoot when it is larger), so this always terminates.
func fitToolResultPrefix(body, suffix string, maxBytes int) (string, bool) {
	n := maxBytes - serializedLen(suffix)
	if n > len(body) {
		n = len(body)
	}
	for n > 0 {
		for n > 0 && n < len(body) && !utf8.RuneStart(body[n]) {
			n--
		}
		if got := serializedLen(body[:n] + suffix); got <= maxBytes {
			return body[:n] + suffix, true
		} else if step := got - maxBytes; step > 0 {
			n -= step
		} else {
			n--
		}
	}
	return suffix, true
}

// serializedLen is the byte length of s as a JSON string value. That is the
// measure the cap is defined on: quoting and escapes included, so a log full
// of quotes or control bytes is bounded by what the gateway actually receives.
func serializedLen(s string) int {
	b, err := json.Marshal(s)
	if err != nil {
		return len(s) + 2
	}
	return len(b)
}

// toolResultSpillPath validates that workspace is an absolute, traversal-free
// directory and returns <workspace>/.hive/tool-results/<name>.txt. name must
// be a bare file name (the caller passes a hex digest).
func toolResultSpillPath(workspace, name string) (string, bool) {
	if !absWithoutDotDot(workspace) {
		return "", false
	}
	if name == "" || name == "." || name == ".." || filepath.Base(name) != name {
		return "", false
	}
	if strings.ContainsAny(name, `/\`) {
		return "", false
	}
	ws := filepath.Clean(workspace)
	dir := filepath.Join(ws, filepath.FromSlash(toolResultSpillDirRel))
	rel, err := filepath.Rel(ws, dir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.Join(dir, name+".txt"), true
}

// agentWorkspacePath resolves <root>/<agent> for the spill, refusing relative
// roots, dot-dot segments and agent names that are not a single path element.
func agentWorkspacePath(root, agentName string) (string, bool) {
	if !absWithoutDotDot(root) {
		return "", false
	}
	if agentName == "" || agentName == "." || agentName == ".." {
		return "", false
	}
	if filepath.Base(agentName) != agentName || strings.ContainsAny(agentName, `/\`) {
		return "", false
	}
	ws := filepath.Join(filepath.Clean(root), agentName)
	rel, err := filepath.Rel(filepath.Clean(root), ws)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return ws, true
}

// absWithoutDotDot reports whether p is absolute and names no parent
// directory.
func absWithoutDotDot(p string) bool {
	if p == "" || !filepath.IsAbs(p) {
		return false
	}
	for _, part := range strings.Split(filepath.ToSlash(p), "/") {
		if part == ".." {
			return false
		}
	}
	return true
}
