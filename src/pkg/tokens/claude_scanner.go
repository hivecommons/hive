package tokens

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// claudeRawEntry matches Claude Code's native JSONL format where token usage
// is nested inside message.usage rather than at the top level.
//
// Claude Code session files live at ~/.claude/projects/<project-hash>/*.jsonl
// and contain entries like:
//
//	{"type":"assistant","timestamp":"2025-01-01T00:00:00Z","message":{"model":"claude-sonnet-4-20250514","usage":{"input_tokens":100,"output_tokens":50,"cache_read_input_tokens":20,"cache_creation_input_tokens":10}}}
//	{"type":"human","timestamp":"2025-01-01T00:01:00Z","message":{"text":"scan for issues"}}
type claudeRawEntry struct {
	Type      string          `json:"type"`
	Timestamp string          `json:"timestamp,omitempty"`
	Message   json.RawMessage `json:"message,omitempty"`
	// Cwd is the working directory Claude Code recorded for this entry (every
	// line in a native session file carries it). It is the authoritative
	// source for agent attribution — hive agents run with cwd under
	// /data/agents/<name>/ — unlike the project directory NAME under
	// ~/.claude/projects, whose encoding is Claude's own implementation
	// detail and not something hive controls or can assume (#10142: a live
	// hive's project dirs didn't match the assumed "-data-agents-<name>"
	// pattern, so every session fell through to "unknown").
	Cwd string `json:"cwd,omitempty"`
	// Also support the flat format used by the existing collector as a fallback.
	Role         string `json:"role,omitempty"`
	Model        string `json:"model,omitempty"`
	InputTokens  int64  `json:"input_tokens,omitempty"`
	OutputTokens int64  `json:"output_tokens,omitempty"`
	CacheRead    int64  `json:"cache_read,omitempty"`
	CacheCreate  int64  `json:"cache_creation,omitempty"`

	// Subagent identity (see subagent_attribution.go, hivecommons/hive#21084).
	// Claude Code sets IsSidechain on every record of a subagent's transcript,
	// AgentID to the subagent's id, SessionID to the PARENT session's id, and
	// AttributionAgent to the subagent type. All four are optional: an older or
	// unknown transcript leaves them zero and stays unattributed.
	IsSidechain      bool   `json:"isSidechain,omitempty"`
	AgentID          string `json:"agentId,omitempty"`
	SessionID        string `json:"sessionId,omitempty"`
	AttributionAgent string `json:"attributionAgent,omitempty"`

	// RequestID is the API request that produced the record; with the message
	// id it names one API message (see claudeSeenMessages).
	RequestID string `json:"requestId,omitempty"`
}

// claudeMessagePayload is the nested message structure in Claude Code's JSONL.
type claudeMessagePayload struct {
	ID    string             `json:"id,omitempty"`
	Model string             `json:"model,omitempty"`
	Usage claudeUsagePayload `json:"usage,omitempty"`
	Text  string             `json:"text,omitempty"`
	Role  string             `json:"role,omitempty"`
}

// claudeUsagePayload is the token usage block inside a Claude Code assistant message.
type claudeUsagePayload struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
}

// claudeSeenMessages holds, per API message of one transcript, the usage
// already counted for it. Claude Code writes one API message as several
// records, one per content block, and repeats the message's usage on each, so
// summing records counts the message several times (hivecommons/hive#26111).
type claudeSeenMessages map[string]claudeUsagePayload

// uncounted returns the part of u not yet counted for the message, and whether
// the message was seen before. A repeat normally adds nothing; one that reports
// more than an earlier record adds the difference, so the message ends at its
// largest usage. A record without a message id cannot be matched and always
// counts whole.
func (seen claudeSeenMessages) uncounted(messageID, requestID string, u claudeUsagePayload) (claudeUsagePayload, bool) {
	if messageID == "" {
		return u, false
	}
	key := messageID + "\x00" + requestID
	old, repeat := seen[key]
	largest := claudeUsagePayload{
		InputTokens:              max(old.InputTokens, u.InputTokens),
		OutputTokens:             max(old.OutputTokens, u.OutputTokens),
		CacheReadInputTokens:     max(old.CacheReadInputTokens, u.CacheReadInputTokens),
		CacheCreationInputTokens: max(old.CacheCreationInputTokens, u.CacheCreationInputTokens),
	}
	seen[key] = largest
	return claudeUsagePayload{
		InputTokens:              largest.InputTokens - old.InputTokens,
		OutputTokens:             largest.OutputTokens - old.OutputTokens,
		CacheReadInputTokens:     largest.CacheReadInputTokens - old.CacheReadInputTokens,
		CacheCreationInputTokens: largest.CacheCreationInputTokens - old.CacheCreationInputTokens,
	}, repeat
}

const (
	// maxSessionAgeDays is how far back to scan Claude session files.
	maxSessionAgeDays = 30
	// maxScanBufSizeClaude is the buffer size for scanning large JSONL lines.
	maxScanBufSizeClaude = 10 * 1024 * 1024
)

// parseClaudeSessionFile reads a single Claude Code session JSONL file and
// extracts token usage from the nested message.usage structure.
func parseClaudeSessionFile(path string, agentDetector func(string) string) (*SessionSummary, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }() // read-only fd; nothing to lose on close error
	return parseClaudeSessionReader(f, path, agentDetector)
}

// parseClaudeSessionReader is parseClaudeSessionFile over an already-open
// stream; path names the session (its base is the session id). The owner-read
// path (claude_owner_read.go) streams agent-owned files through it.
func parseClaudeSessionReader(r io.Reader, path string, agentDetector func(string) string) (*SessionSummary, error) {
	sessionID := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	summary := &SessionSummary{
		SessionID: sessionID,
		Agent:     "unknown",
		Backend:   BackendClaude,
	}

	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, maxScanBufSizeClaude), maxScanBufSizeClaude)

	firstHumanMsg := ""
	firstCwd := ""
	var firstTimestamp int64
	var lastTimestamp int64
	// timeline retains the per-message usage grain that the loop below would
	// otherwise sum away. It is additive — the summed fields are still the
	// authoritative totals — and bounded by coalescing, not truncation.
	var timeline usageTimeline
	seen := claudeSeenMessages{}

	// Subagent attribution state (subagent_attribution.go). Subagent records
	// are still summed into the same totals as before; this only retains the
	// per-subagent split and the transcript's identity.
	isSubagentFile := filepath.Base(filepath.Dir(path)) == subagentsDirName
	var (
		subagents       map[string]*subagentAccum
		ownAgentID      string
		ownLabel        string
		parentSessionID string
		hasMainUsage    bool
	)
	// noteSubagent folds one usage event into its subagent's row when the
	// record is a sidechain record carrying an agentId. It reports whether the
	// event was a sidechain event.
	noteSubagent := func(raw claudeRawEntry, ev UsageEvent) bool {
		if raw.AgentID != "" && ownAgentID == "" {
			ownAgentID = raw.AgentID
		}
		if raw.AttributionAgent != "" && ownLabel == "" {
			ownLabel = raw.AttributionAgent
		}
		// The record's sessionId is the parent's id; the transcript's own id is
		// its filename, so only a differing value is a parent link.
		if raw.SessionID != "" && raw.SessionID != sessionID && parentSessionID == "" {
			parentSessionID = raw.SessionID
		}
		if !raw.IsSidechain || raw.AgentID == "" {
			return false
		}
		if subagents == nil {
			subagents = make(map[string]*subagentAccum)
		}
		a := subagents[raw.AgentID]
		if a == nil {
			a = newSubagentAccum(raw.AgentID, raw.AttributionAgent)
			subagents[raw.AgentID] = a
		}
		if a.label == "" && raw.AttributionAgent != "" {
			a.label = raw.AttributionAgent
		}
		a.add(ev)
		return true
	}

	for scanner.Scan() {
		var raw claudeRawEntry
		if err := json.Unmarshal(scanner.Bytes(), &raw); err != nil {
			continue
		}

		if firstCwd == "" && raw.Cwd != "" {
			firstCwd = raw.Cwd
		}

		switch raw.Type {
		case "assistant":
			// Parse nested message payload for model and usage
			entryTS := parseTimestampToUnixMilli(raw.Timestamp)
			var msg claudeMessagePayload
			repeat := false
			if len(raw.Message) > 0 {
				if err := json.Unmarshal(raw.Message, &msg); err == nil {
					if msg.Model != "" && summary.Model == "" {
						summary.Model = msg.Model
					}
					var usage claudeUsagePayload
					usage, repeat = seen.uncounted(msg.ID, raw.RequestID, msg.Usage)
					summary.InputTokens += usage.InputTokens
					summary.OutputTokens += usage.OutputTokens
					summary.CacheRead += usage.CacheReadInputTokens
					summary.CacheCreate += usage.CacheCreationInputTokens
					// Retain the same numbers at their own timestamp. This is
					// the ONLY place the per-message time distribution exists;
					// everything downstream is summed.
					ev := UsageEvent{
						TimestampMs: entryTS,
						Model:       msg.Model,
						Input:       usage.InputTokens,
						Output:      usage.OutputTokens,
						CacheRead:   usage.CacheReadInputTokens,
						CacheCreate: usage.CacheCreationInputTokens,
					}
					timeline.add(ev)
					if !noteSubagent(raw, ev) {
						hasMainUsage = true
					}
				}
			}
			if !repeat {
				summary.Messages++
			}
			lastTimestamp = entryTS
			if firstTimestamp == 0 {
				firstTimestamp = lastTimestamp
			}

		case "human":
			// Extract first human message for agent detection
			if firstHumanMsg == "" && len(raw.Message) > 0 {
				var msg claudeMessagePayload
				if json.Unmarshal(raw.Message, &msg) == nil && msg.Text != "" {
					firstHumanMsg = msg.Text
				}
				// Also try direct string unmarshal for simpler message formats
				if firstHumanMsg == "" {
					var text string
					if json.Unmarshal(raw.Message, &text) == nil && text != "" {
						firstHumanMsg = text
					}
				}
			}
			summary.Messages++
			lastTimestamp = parseTimestampToUnixMilli(raw.Timestamp)
			if firstTimestamp == 0 {
				firstTimestamp = lastTimestamp
			}

		default:
			// Flat format fallback: entries with top-level input_tokens/output_tokens
			if raw.InputTokens > 0 || raw.OutputTokens > 0 {
				summary.InputTokens += raw.InputTokens
				summary.OutputTokens += raw.OutputTokens
				summary.CacheRead += raw.CacheRead
				summary.CacheCreate += raw.CacheCreate
				if raw.Model != "" && summary.Model == "" {
					summary.Model = raw.Model
				}
				// Flat-format entries carry a timestamp only when the writer
				// supplied one; parseTimestampToUnixMilli yields 0 otherwise.
				// A zero stamp is retained deliberately (the tokens are real)
				// but marks the event as unplaceable in time, so an interval
				// join must send it to `unattributed` rather than guessing.
				ev := UsageEvent{
					TimestampMs: parseTimestampToUnixMilli(raw.Timestamp),
					Model:       raw.Model,
					Input:       raw.InputTokens,
					Output:      raw.OutputTokens,
					CacheRead:   raw.CacheRead,
					CacheCreate: raw.CacheCreate,
				}
				timeline.add(ev)
				if !noteSubagent(raw, ev) {
					hasMainUsage = true
				}
			}
			if raw.Role == "user" || raw.Role == "assistant" {
				summary.Messages++
				lastTimestamp = time.Now().UnixMilli()
				if firstTimestamp == 0 {
					firstTimestamp = lastTimestamp
				}
			}
			if raw.Role == "user" && firstHumanMsg == "" {
				// Try Message field as a string for flat-format files
				if raw.Message != nil {
					var text string
					if json.Unmarshal(raw.Message, &text) == nil {
						firstHumanMsg = text
					}
				}
			}
		}
	}

	summary.TotalTokens = summary.InputTokens + summary.OutputTokens + summary.CacheRead + summary.CacheCreate
	summary.FirstActive = firstTimestamp
	summary.LastActive = lastTimestamp
	summary.Usage, summary.UsageCoalesced = timeline.finish()
	attachSubagentAttribution(summary, isSubagentFile, ownAgentID, ownLabel, parentSessionID, hasMainUsage, subagents)

	// Run the detector even without a first human message: current Claude
	// Code transcripts record the prompt as type "user", which the switch
	// above does not read, and the path / tree-owner detectors do not need
	// the message at all. Gating on it left every such session "unknown",
	// so its spend never reached the agent's per-run line (#19307).
	// Prefer the cwd Claude Code itself recorded on each entry: it is the
	// real working directory, not a guess decoded from the project
	// directory's name (whose encoding is Claude's implementation detail,
	// see claudeRawEntry.Cwd). Fall back to path/keyword detection only when
	// no entry carried a cwd (older session files, or non-native formats).
	if agent := detectAgentFromCwd(firstCwd); agent != "" {
		summary.Agent = agent
	} else if agentDetector != nil {
		if agent := agentDetector(firstHumanMsg); agent != "" {
			summary.Agent = agent
		}
	}

	return summary, nil
}

// parseTimestampToUnixMilli converts an ISO 8601 timestamp string to Unix milliseconds.
// Returns 0 if parsing fails.
func parseTimestampToUnixMilli(ts string) int64 {
	if ts == "" {
		return 0
	}
	// Handle Z suffix
	ts = strings.Replace(ts, "Z", "+00:00", 1)
	t, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		// Try with nanosecond precision
		t, err = time.Parse(time.RFC3339Nano, ts)
		if err != nil {
			return 0
		}
	}
	return t.UnixMilli()
}

// MergeAggregates combines two AggregateSummary results into the first one.
// This is used to merge Claude native session data with flat-format metrics data.
func MergeAggregates(dst, src *AggregateSummary) {
	if src == nil {
		return
	}

	// Deduplicate by session ID — if a session already exists in dst, skip it
	existing := make(map[string]bool, len(dst.Sessions))
	for _, s := range dst.Sessions {
		existing[s.SessionID] = true
	}

	for _, sess := range src.Sessions {
		if existing[sess.SessionID] {
			continue
		}

		dst.Sessions = append(dst.Sessions, sess)
		dst.TotalTokens += sess.TotalTokens
		dst.TotalInput += sess.InputTokens
		dst.TotalOutput += sess.OutputTokens
		dst.TotalCacheRead += sess.CacheRead
		dst.TotalCacheCreate += sess.CacheCreate
		dst.TotalMessages += sess.Messages
		dst.ByAgent[sess.Agent] += sess.TotalTokens
		dst.ByModel[sess.Model] += sess.TotalTokens

		// Per-agent detail
		ab, ok := dst.ByAgentDetail[sess.Agent]
		if !ok {
			ab = &AgentModelBucket{}
			dst.ByAgentDetail[sess.Agent] = ab
		}
		ab.Input += sess.InputTokens
		ab.Output += sess.OutputTokens
		ab.CacheRead += sess.CacheRead
		ab.CacheCreate += sess.CacheCreate
		ab.Messages += sess.Messages
		ab.Sessions++

		// Per-model detail
		mb, ok := dst.ByModelDetail[sess.Model]
		if !ok {
			mb = &AgentModelBucket{}
			dst.ByModelDetail[sess.Model] = mb
		}
		mb.Input += sess.InputTokens
		mb.Output += sess.OutputTokens
		mb.CacheRead += sess.CacheRead
		mb.CacheCreate += sess.CacheCreate
		mb.Messages += sess.Messages
		mb.Sessions++
	}

	dst.SessionCount = len(dst.Sessions)
}

// agentProjectDirPrefix is how Claude Code encodes /data/agents/ in a project
// directory's name.
const agentProjectDirPrefix = "-data-agents-"

// claudeProjectDirRE matches the characters Claude Code replaces with "-" when
// it names a project directory after a path.
var claudeProjectDirRE = regexp.MustCompile(`[^a-z0-9-]`)

// AgentFromTmuxEnv attempts to detect the agent name by checking if the session
// file's parent directory path contains a known agent work directory pattern.
// Agent work dirs follow the pattern /data/agents/<name>/, and Claude creates
// project hashes from the working directory path.
func AgentFromTmuxEnv(filePath string) string {
	// The file path structure for Claude sessions started from agent work dirs:
	// ~/.claude/projects/-data-agents-<name>/session.jsonl
	// The project hash replaces / with - in the path.
	dir := filepath.Dir(filePath)
	base := filepath.Base(dir)
	baseLower := strings.ToLower(base)

	// Check for -data-agents-<name> pattern in the project directory name
	idx := strings.Index(baseLower, agentProjectDirPrefix)
	if idx >= 0 {
		remainder := baseLower[idx+len(agentProjectDirPrefix):]
		// The agent name is the next path segment (until the next -)
		parts := strings.SplitN(remainder, "-", 2)
		if len(parts) > 0 && parts[0] != "" {
			return parts[0]
		}
	}

	return ""
}

// agentFromProjectDir is AgentFromTmuxEnv for a caller that knows agent names.
// The encoded directory name does not say where an agent's name ends ("/" and
// "-" both become "-"), so AgentFromTmuxEnv stops at the first dash and reads
// "scanner-2" as "scanner" and "ci-maintainer" as "ci" (hivecommons/hive#26111).
// The longest known name the directory starts with wins; with none, the
// first-dash reading stands.
func agentFromProjectDir(filePath string, known ...string) string {
	first := AgentFromTmuxEnv(filePath)
	if first == "" {
		return ""
	}
	_, rest, _ := strings.Cut(strings.ToLower(filepath.Base(filepath.Dir(filePath))), agentProjectDirPrefix)
	best, bestLen := first, 0
	for _, name := range known {
		encoded := claudeProjectDirRE.ReplaceAllString(strings.ToLower(name), "-")
		if len(encoded) > bestLen && (rest == encoded || strings.HasPrefix(rest, encoded+"-")) {
			best, bestLen = name, len(encoded)
		}
	}
	return best
}

// HiveAgentDetector creates an agent detector that first checks the file path
// for agent name hints (from the Claude project directory structure), then falls
// back to keyword-based detection from the first user message.
func HiveAgentDetector(filePath string) func(string) string {
	return func(firstMsg string) string {
		// Try path-based detection first
		if agent := AgentFromTmuxEnv(filePath); agent != "" {
			return agent
		}
		// Fall back to keyword detection
		return DefaultAgentDetector(firstMsg)
	}
}

// treeAgentDetector is HiveAgentDetector with the tree owner as the fallback
// instead of the keyword guess: the path hint still wins when present (a
// session started from another agent's work dir is attributed there).
func treeAgentDetector(filePath, defaultAgent string) func(string) string {
	return func(string) string {
		if agent := agentFromProjectDir(filePath, defaultAgent); agent != "" {
			return agent
		}
		return defaultAgent
	}
}

// ScanClaudeSessionsWithPathDetection reads Claude Code's native session JSONL
// files from the given projects directory (typically ~/.claude/projects),
// using the file path to help determine which agent owns each session. It
// scans all *.jsonl files in all subdirectories (project hashes), plus any
// subagent files in */subagents/*.jsonl.
func ScanClaudeSessionsWithPathDetection(projectsDir string) (*AggregateSummary, error) {
	return ScanClaudeSessionTree(projectsDir, "")
}

// ScanClaudeSessionTree is ScanClaudeSessionsWithPathDetection for one tree
// whose owner is already known: defaultAgent, when non-empty, is the agent
// whose per-agent HOME holds projectsDir (hivecommons/hive#17031) and is used
// whenever the project-directory name does not itself encode an agent work
// dir, instead of the keyword guess from the first user message.
func ScanClaudeSessionTree(projectsDir, defaultAgent string) (*AggregateSummary, error) {
	agg := &AggregateSummary{
		ByAgent:       make(map[string]int64),
		ByModel:       make(map[string]int64),
		ByAgentDetail: make(map[string]*AgentModelBucket),
		ByModelDetail: make(map[string]*AgentModelBucket),
	}

	if projectsDir == "" {
		return agg, nil
	}

	// A per-UID agent's tree is private to that agent's UID (Claude Code
	// creates it 0700 with 0600 transcripts), so the hive process cannot
	// list it and the glob below would silently match nothing. Read it as
	// its owner instead (hivecommons/hive#19307).
	if spec, ok, err := claudeTreeOwnerSpec(projectsDir); err != nil {
		return nil, err
	} else if ok {
		return scanClaudeTreeAsOwner(agg, projectsDir, defaultAgent, spec)
	}

	patterns := []string{
		filepath.Join(projectsDir, "*", "*.jsonl"),
		filepath.Join(projectsDir, "*", "subagents", "*.jsonl"),
	}

	var files []string
	for _, pattern := range patterns {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			continue
		}
		files = append(files, matches...)
	}

	now := time.Now()
	cutoff := now.Add(-maxSessionAgeDays * 24 * time.Hour)

	for _, file := range files {
		info, err := os.Stat(file)
		if err != nil || info.ModTime().Before(cutoff) {
			continue
		}

		detector := HiveAgentDetector(file)
		if defaultAgent != "" {
			detector = treeAgentDetector(file, defaultAgent)
		}
		summary, err := parseClaudeSessionFile(file, detector)
		if err != nil || summary == nil || summary.TotalTokens == 0 {
			continue
		}

		addClaudeSession(agg, summary)
	}

	linkSubagentSessions(agg)
	agg.SessionCount = len(agg.Sessions)
	return agg, nil
}

// addClaudeSession folds one parsed session into agg's totals and buckets.
func addClaudeSession(agg *AggregateSummary, summary *SessionSummary) {
	agg.Sessions = append(agg.Sessions, *summary)
	agg.TotalTokens += summary.TotalTokens
	agg.TotalInput += summary.InputTokens
	agg.TotalOutput += summary.OutputTokens
	agg.TotalCacheRead += summary.CacheRead
	agg.TotalCacheCreate += summary.CacheCreate
	agg.TotalMessages += summary.Messages
	agg.ByAgent[summary.Agent] += summary.TotalTokens
	agg.ByModel[summary.Model] += summary.TotalTokens

	ab, ok := agg.ByAgentDetail[summary.Agent]
	if !ok {
		ab = &AgentModelBucket{}
		agg.ByAgentDetail[summary.Agent] = ab
	}
	ab.Input += summary.InputTokens
	ab.Output += summary.OutputTokens
	ab.CacheRead += summary.CacheRead
	ab.CacheCreate += summary.CacheCreate
	ab.Messages += summary.Messages
	ab.Sessions++

	mb, ok := agg.ByModelDetail[summary.Model]
	if !ok {
		mb = &AgentModelBucket{}
		agg.ByModelDetail[summary.Model] = mb
	}
	mb.Input += summary.InputTokens
	mb.Output += summary.OutputTokens
	mb.CacheRead += summary.CacheRead
	mb.CacheCreate += summary.CacheCreate
	mb.Messages += summary.Messages
	mb.Sessions++
}
