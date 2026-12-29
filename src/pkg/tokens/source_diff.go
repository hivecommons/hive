package tokens

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Parallel-run diff: stage 3 of the accepted ccusage sourcing design
// (src/docs/design/token-metering-ccusage.md, "Phased implementation plan"
// step 3; hivecommons/hive#26111). For each backend listed in
// tokens.source.ccusage.parallel_diff the collector runs the pinned ccusage
// source next to Hive's own scanners and stores the structured delta in
// Diagnostics. It is report-only: nothing here is merged into the collector's
// aggregate, so totals and budget input are exactly what mode current reports.
//
// Both sides must read the same session trees, or the deltas measure
// directory layout rather than parser agreement. The scanners read the shared
// home (/data/home) plus every per-agent home beside it (#17031), while the
// hive server process runs with its own HOME, so the ccusage binary is pointed
// at the scanner trees through the per-backend environment it understands
// (CLAUDE_CONFIG_DIR, CODEX_HOME, GEMINI_DATA_DIR or HOME); see sourceDiffEnv
// for what each backend gets and where the alignment is best effort. The
// scanners re-glob the per-agent homes on every scan and agents get fresh
// homes at launch, so that environment is rebuilt at every run
// (scanSourceDiff), not frozen at boot: a home created after boot is read by
// both sides instead of showing up as a current-only delta. Naming a tree
// does not grant access to it, so each run checks Claude tree access too.

// sourceDiffInterval spaces ccusage runs. The collector scans every 30s, but a
// ccusage run re-reads every transcript, so the report refreshes on a slower
// cadence; the last report stays visible in between.
const sourceDiffInterval = 5 * time.Minute

// SourceDiffSettings is the resolved tokens.source block the collector needs.
type SourceDiffSettings struct {
	// Mode is the configured tokens.source.mode, reported verbatim.
	Mode string
	// Path and Version are the bundled ccusage binary and its pinned release.
	Path    string
	Version string
	// Backends are the backends ccusage covers (tokens.source.ccusage.backends).
	Backends []string
	// ParallelDiff are the backends to run side by side.
	ParallelDiff []string
	// Timeout bounds one ccusage scan and MaxOutputBytes its stdout
	// (tokens.source.ccusage.timeout_seconds and max_output_mib). Zero means
	// DefaultCCUsageTimeout and DefaultCCUsageMaxOutput.
	Timeout        time.Duration
	MaxOutputBytes int
}

// SourceDiffTotals is one side's usage for a backend.
type SourceDiffTotals struct {
	Sessions    int   `json:"sessions"`
	Input       int64 `json:"input"`
	Output      int64 `json:"output"`
	CacheRead   int64 `json:"cache_read"`
	CacheCreate int64 `json:"cache_create"`
	Total       int64 `json:"total"`
}

// SourceDiffEntry is the delta for one agent or model key.
type SourceDiffEntry struct {
	Key     string `json:"key"`
	Current int64  `json:"current"`
	CCUsage int64  `json:"ccusage"`
	// Delta is ccusage minus current.
	Delta int64 `json:"delta"`
}

// BackendSourceDiff is the parallel-run result for one backend.
type BackendSourceDiff struct {
	Backend string           `json:"backend"`
	Current SourceDiffTotals `json:"current"`
	CCUsage SourceDiffTotals `json:"ccusage"`
	// DeltaTotal is ccusage total tokens minus current total tokens.
	DeltaTotal int64             `json:"delta_total"`
	ByAgent    []SourceDiffEntry `json:"by_agent,omitempty"`
	ByModel    []SourceDiffEntry `json:"by_model,omitempty"`
	// Note explains differences in the inputs to a successful comparison.
	Note string `json:"note,omitempty"`
	// Error is set when the comparison failed; only the current side is known.
	Error string `json:"error,omitempty"`
}

// MarshalJSON keeps an unavailable comparison distinct from a measured zero
// on both the diagnostics and cost endpoints.
func (d BackendSourceDiff) MarshalJSON() ([]byte, error) {
	if d.Error != "" {
		return json.Marshal(struct {
			Backend string           `json:"backend"`
			Current SourceDiffTotals `json:"current"`
			Error   string           `json:"error"`
		}{Backend: d.Backend, Current: d.Current, Error: d.Error})
	}
	type report BackendSourceDiff
	return json.Marshal(report(d))
}

// SourceDiffReport is the operator-visible parallel-run report.
type SourceDiffReport struct {
	Mode            string              `json:"mode"`
	CCUsageVersion  string              `json:"ccusage_version"`
	CoveredBackends []string            `json:"covered_backends"`
	ReportOnly      bool                `json:"report_only"`
	GeneratedAtMs   int64               `json:"generated_at_ms"`
	Backends        []BackendSourceDiff `json:"backends"`
}

// sourceDiffState holds the parallel run's configuration and last report.
type sourceDiffState struct {
	mu       sync.Mutex
	settings SourceDiffSettings
	sources  map[string]Source
	running  bool
	lastRun  time.Time
	report   *SourceDiffReport
	// generation counts SetSourceDiff calls. A run stores its report only if
	// the settings it started under are still the ones in force.
	generation uint64
}

// SetSourceDiff applies tokens.source to the report-only parallel run. A mode
// of current, or an empty parallel_diff list, turns it off. Unknown backends,
// a bad binary path or a backend whose session trees ccusage cannot be pointed
// at are an error, and the run is left exactly as it was.
//
// It is safe to call while the collector runs, so the settings can change
// without a restart: the next scan after a change starts a parallel run at
// once instead of waiting out the interval, the previous report is dropped
// (it describes settings that no longer apply), and a run still in flight
// under the old settings does not store its report.
func (c *Collector) SetSourceDiff(s SourceDiffSettings) error {
	// "current" mirrors config.TokenSourceModeCurrent (pkg/config).
	if s.Mode == "" || s.Mode == "current" || len(s.ParallelDiff) == 0 {
		c.diff.mu.Lock()
		c.diff.settings = SourceDiffSettings{}
		c.diff.sources = nil
		c.diff.report = nil
		c.diff.lastRun = time.Time{}
		c.diff.generation++
		c.diff.mu.Unlock()
		return nil
	}
	sources := make(map[string]Source, len(s.ParallelDiff))
	for _, b := range s.ParallelDiff {
		env, err := c.sourceDiffEnv(b, false)
		if err != nil {
			return err
		}
		src, err := NewCCUsageSource(b, s.Path, s.Version, env)
		if err != nil {
			return err
		}
		if cc, ok := src.(*ccusageSource); ok {
			cc.setLimits(s.Timeout, s.MaxOutputBytes)
		}
		sources[b] = src
	}
	c.diff.mu.Lock()
	c.diff.settings = s
	c.diff.sources = sources
	c.diff.report = nil
	c.diff.lastRun = time.Time{}
	c.diff.generation++
	c.diff.mu.Unlock()
	return nil
}

// SourceDiffEnabled reports whether the parallel run is configured to run.
func (c *Collector) SourceDiffEnabled() bool {
	c.diff.mu.Lock()
	defer c.diff.mu.Unlock()
	return len(c.diff.sources) > 0
}

// sourceDiffEnv builds the environment the ccusage binary runs with for
// backend, so its side of the diff reads the same session trees Hive's own
// scanners read instead of the hive server process's HOME. The pinned ccusage
// release discovers a backend's transcripts through CLAUDE_CONFIG_DIR,
// CODEX_HOME or GEMINI_DATA_DIR — each a comma-separated list of directories
// that replaces the adapter's HOME default — or through HOME itself:
//
//   - claude gets every tree the claude scanner reads (the shared
//     .claude/projects plus each per-agent tree beside it, #17031) as a
//     CLAUDE_CONFIG_DIR list;
//   - codex gets the per-agent CODEX_HOME directories (<root>/.codex-<agent>)
//     the rollout scanner reads, as a CODEX_HOME list;
//   - gemini gets every <home>/.gemini/tmp the gemini scanner reads, as a
//     GEMINI_DATA_DIR list;
//   - every other backend runs against the shared HOME only, best effort:
//     ccusage's copilot adapter reads Copilot's OTEL exports rather than the
//     session-state tree Hive scans and offers no env to point elsewhere, and
//     the backends without a Hive scanner (goose, kilo, opencode, pi) have no
//     current side to align with. Their deltas compare recording surfaces,
//     not just parsers, until the stage-4 cutover decides otherwise.
//
// HOME always names the shared home the session trees live under, never the
// process's own. An empty list leaves the variable unset, so ccusage keeps
// its HOME-default discovery under that shared home. SetSourceDiff validates
// the layout only. Each background run also checks access, so permission
// failures appear in that backend's report and can recover on the next run.
func (c *Collector) sourceDiffEnv(backend string, checkAccess bool) ([]string, error) {
	env := []string{"HOME=" + c.sourceDiffHome(), "NO_COLOR=1"}
	switch backend {
	case sourceClaude:
		dirs, err := claudeConfigDirs(ClaudeSessionTrees(c.claudeSessionsDir))
		if err != nil {
			return nil, err
		}
		if checkAccess {
			if err := checkClaudeDiffAccess(dirs); err != nil {
				return nil, err
			}
		}
		if len(dirs) > 0 {
			env = append(env, "CLAUDE_CONFIG_DIR="+strings.Join(dirs, ","))
		}
	case sourceCodex:
		if homes := codexAgentHomes(c.codexHomesRoot); len(homes) > 0 {
			env = append(env, "CODEX_HOME="+strings.Join(homes, ","))
		}
	case sourceGemini:
		if dirs := geminiDataDirs(GeminiSessionTrees(c.geminiSessionsDir)); len(dirs) > 0 {
			env = append(env, "GEMINI_DATA_DIR="+strings.Join(dirs, ","))
		}
	}
	return env, nil
}

// checkClaudeDiffAccess uses the scanner's own test for private trees
// (#19307). The scanner can read those as their owner, but ccusage runs as
// the hive server and silently skips them. Even one skipped tree invalidates
// the comparison, including when the shared tree has sessions.
func checkClaudeDiffAccess(dirs []string) error {
	for _, dir := range dirs {
		_, needsOwner, err := claudeTreeOwnerSpec(dir)
		if err != nil {
			return fmt.Errorf("ccusage claude: cannot check access to %q: %w", dir, err)
		}
		if needsOwner {
			return fmt.Errorf("ccusage claude: the hive server cannot read %q; the Hive scanner reads this tree as its owner", dir)
		}
	}
	return nil
}

// sourceDiffHome is the HOME handed to the ccusage binary: the shared home
// the session trees live under, or the deployment default /data/home when the
// claude sessions dir is not in the <home>/.claude/projects layout.
func (c *Collector) sourceDiffHome() string {
	if home := SharedHomeOfDir(c.claudeSessionsDir, claudeProjectsRel); home != "" {
		return home
	}
	return "/data/home"
}

// claudeConfigDirs lists the Claude config directories covering every tree
// Hive's claude scanner reads — the shared .claude/projects plus each
// per-agent tree beside it (#17031) — for ccusage's comma-separated
// CLAUDE_CONFIG_DIR. ccusage accepts a config root or the projects directory
// itself (it normalizes a trailing "projects" component to its parent), but
// no layout it cannot express as <config-root>/projects, so a sessions dir in
// any other shape is refused rather than silently diffed against disjoint
// trees.
func claudeConfigDirs(trees []SessionTree) ([]string, error) {
	var dirs []string
	for _, tree := range trees {
		if filepath.Base(filepath.Clean(tree.Dir)) != "projects" {
			return nil, fmt.Errorf("ccusage cannot follow claude sessions dir %q: CLAUDE_CONFIG_DIR reads a <home>/.claude/projects layout; point data.claude_sessions_dir at that layout or drop claude from tokens.source.ccusage.parallel_diff", tree.Dir)
		}
		dirs = append(dirs, tree.Dir)
	}
	return dirs, nil
}

// codexAgentHomes lists the per-agent CODEX_HOME directories under root
// (<root>/.codex-<agent>) that Hive's codex scanner reads rollouts from, for
// ccusage's comma-separated CODEX_HOME. The shared <root>/.codex stays off
// the list: Hive's scanner does not read it (it has no owner).
func codexAgentHomes(root string) []string {
	if root == "" {
		return nil
	}
	matches, err := filepath.Glob(filepath.Join(root, codexAgentHomePrefix+"*"))
	if err != nil {
		return nil
	}
	var homes []string
	for _, m := range matches {
		if info, err := os.Stat(m); err == nil && info.IsDir() {
			homes = append(homes, m)
		}
	}
	return homes
}

// geminiDataDirs lists the Gemini data directories (<home>/.gemini/tmp, where
// the CLI writes its chat recordings) covering every tree Hive's gemini
// scanner reads, for ccusage's comma-separated GEMINI_DATA_DIR.
func geminiDataDirs(trees []SessionTree) []string {
	dirs := make([]string, 0, len(trees))
	for _, tree := range trees {
		dirs = append(dirs, filepath.Join(tree.Dir, "tmp"))
	}
	return dirs
}

// SourceDiff returns the last parallel-run report, or nil when the run is off
// or has not completed yet. Callers must not mutate it.
func (c *Collector) SourceDiff() *SourceDiffReport {
	c.diff.mu.Lock()
	defer c.diff.mu.Unlock()
	return c.diff.report
}

// maybeRunSourceDiff starts a parallel run in the background when one is
// configured, none is running and the interval has passed. current is the
// final aggregate of this scan; only its per-backend totals are read, up front,
// so the goroutine never touches collector state.
func (c *Collector) maybeRunSourceDiff(current *AggregateSummary) {
	c.diff.mu.Lock()
	if len(c.diff.sources) == 0 || c.diff.running || time.Since(c.diff.lastRun) < sourceDiffInterval {
		c.diff.mu.Unlock()
		return
	}
	c.diff.running = true
	c.diff.mu.Unlock()
	snapshot := currentByBackend(current)
	go c.runSourceDiff(snapshot)
}

// runSourceDiff runs every configured ccusage source and stores the report.
func (c *Collector) runSourceDiff(current map[string]*AggregateSummary) {
	c.diff.mu.Lock()
	settings := c.diff.settings
	sources := c.diff.sources
	generation := c.diff.generation
	c.diff.mu.Unlock()

	rep := &SourceDiffReport{
		Mode:            settings.Mode,
		CCUsageVersion:  settings.Version,
		CoveredBackends: append([]string(nil), settings.Backends...),
		ReportOnly:      true,
	}
	names := make([]string, 0, len(sources))
	for name := range sources {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		cur := current[name]
		if cur == nil {
			cur = &AggregateSummary{}
		}
		bd := BackendSourceDiff{Backend: name, Current: diffTotals(cur)}
		cc, err := c.scanSourceDiff(name, sources[name], cur)
		if err != nil {
			bd.Error = err.Error()
			c.logger.Warn("ccusage parallel-run failed", "backend", name, "error", err)
		} else {
			if name == sourceCopilot {
				bd.Note = "ccusage reads Copilot OTEL exports under the shared home. Hive reads session-state and captured usage."
			}
			bd.CCUsage = diffTotals(cc)
			bd.DeltaTotal = bd.CCUsage.Total - bd.Current.Total
			bd.ByAgent = diffEntries(cur.ByAgent, cc.ByAgent)
			bd.ByModel = diffEntries(cur.ByModel, cc.ByModel)
		}
		rep.Backends = append(rep.Backends, bd)
	}
	rep.GeneratedAtMs = time.Now().UnixMilli()

	c.diff.mu.Lock()
	// Settings changed while this run was in flight: its report describes
	// settings that no longer apply (or a run that was switched off), so it
	// is dropped and the next scan starts a fresh one.
	if c.diff.generation == generation {
		c.diff.report = rep
		c.diff.lastRun = time.Now()
	}
	c.diff.running = false
	c.diff.mu.Unlock()
}

// sourceEnvSetter is a Source whose subprocess environment can be replaced
// between scans; the ccusage source implements it.
type sourceEnvSetter interface {
	setEnv(env []string)
}

// scanSourceDiff scans one parallel-run source, first re-deriving its
// environment from the session trees present now, so per-agent homes created
// after SetSourceDiff are covered by the ccusage side too. Only the parallel
// run scans these sources, one run at a time (diff.running), so updating the
// env here does not race a scan.
func (c *Collector) scanSourceDiff(name string, src Source, current *AggregateSummary) (*AggregateSummary, error) {
	if es, ok := src.(sourceEnvSetter); ok {
		env, err := c.sourceDiffEnv(name, true)
		if err != nil {
			return nil, err
		}
		es.setEnv(env)
	}
	cc, err := src.Scan()
	if err != nil {
		return nil, err
	}
	if cc == nil {
		cc = &AggregateSummary{}
	}
	// A valid empty session array on an active backend can mean that
	// ccusage saw none of Hive's inputs. Keep genuine idle runs comparable.
	if current.TotalTokens > 0 && cc.SessionCount == 0 {
		switch name {
		case sourceClaude:
			return nil, fmt.Errorf("ccusage claude: no sessions returned for %d Hive session rows with usage; check transcript access", current.SessionCount)
		case sourceCopilot:
			return nil, fmt.Errorf("ccusage copilot: no sessions returned from Copilot OTEL exports for %d Hive session rows with usage; Hive reads session-state and captured usage", current.SessionCount)
		}
	}
	return cc, nil
}

// currentByBackend splits the collector's aggregate into one aggregate per
// backend, from the sessions each scanner labeled.
func currentByBackend(agg *AggregateSummary) map[string]*AggregateSummary {
	out := map[string]*AggregateSummary{}
	if agg == nil {
		return out
	}
	for _, sess := range agg.Sessions {
		if sess.Backend == "" {
			continue
		}
		b := out[sess.Backend]
		if b == nil {
			b = &AggregateSummary{ByAgent: map[string]int64{}, ByModel: map[string]int64{}}
			out[sess.Backend] = b
		}
		b.SessionCount++
		b.TotalInput += sess.InputTokens
		b.TotalOutput += sess.OutputTokens
		b.TotalCacheRead += sess.CacheRead
		b.TotalCacheCreate += sess.CacheCreate
		b.TotalTokens += sess.TotalTokens
		b.ByAgent[sess.Agent] += sess.TotalTokens
		b.ByModel[sess.Model] += sess.TotalTokens
	}
	return out
}

func diffTotals(a *AggregateSummary) SourceDiffTotals {
	return SourceDiffTotals{
		Sessions:    a.SessionCount,
		Input:       a.TotalInput,
		Output:      a.TotalOutput,
		CacheRead:   a.TotalCacheRead,
		CacheCreate: a.TotalCacheCreate,
		Total:       a.TotalTokens,
	}
}

// diffEntries lists the keys whose totals differ, largest absolute delta first.
func diffEntries(current, ccusage map[string]int64) []SourceDiffEntry {
	keys := map[string]bool{}
	for k := range current {
		keys[k] = true
	}
	for k := range ccusage {
		keys[k] = true
	}
	var out []SourceDiffEntry
	for k := range keys {
		e := SourceDiffEntry{Key: k, Current: current[k], CCUsage: ccusage[k]}
		e.Delta = e.CCUsage - e.Current
		if e.Delta != 0 {
			out = append(out, e)
		}
	}
	abs := func(v int64) int64 {
		if v < 0 {
			return -v
		}
		return v
	}
	sort.Slice(out, func(i, j int) bool {
		if ai, aj := abs(out[i].Delta), abs(out[j].Delta); ai != aj {
			return ai > aj
		}
		return out[i].Key < out[j].Key
	})
	return out
}
