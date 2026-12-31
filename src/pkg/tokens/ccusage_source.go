package tokens

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// ccusageSource is the ccusage-backed Source of the accepted token-metering
// design (src/docs/design/token-metering-ccusage.md, "Phased implementation
// plan" step 2; hivecommons/hive#26111 stage 2). It reads one backend by
// running the pinned, bundled ccusage binary as
//
//	ccusage <backend> session --json --offline --since <YYYYMMDD>
//
// where the date opens the same 30-day window Hive's scanners read
// (ccusageSince), and maps each session into the same SessionSummary rows
// Hive's scanners produce. It is behind tokens.source.mode, which defaults to
// current, and its
// only caller is the report-only parallel run (stage 3, source_diff.go), whose
// results are never merged into the collector's totals.
//
// Subprocess hardening, per the design's security section:
//   - no shell: the binary is exec'd directly with fixed arguments, and only
//     the backend name (checked against a fixed list) and the window date
//     (computed from the clock) vary;
//   - --offline always, so metering adds no network egress or live pricing;
//   - the binary must report the pinned version before its output is used;
//   - a timeout, and a bounded stdout and stderr;
//   - an explicit environment (HOME and NO_COLOR by default, plus a fixed
//     PATH so the launcher finds its interpreter), so the hive's credentials
//     and proxies are not handed to the parser;
//   - any non-zero exit, oversize output or parse failure fails the whole
//     source: no partial success.
//
// Attribution: ccusage's projectPath is mapped to an agent by
// ccusageAttribution, which knows the hive's agent names and the owner of the
// tree being read, so per-agent accounting survives the parser swap. Costs are validated as part of the JSON shape but
// not carried: Hive's pricing layer keeps native-versus-estimated labeling
// until cutover decides how ccusage prices are labeled.
type ccusageSource struct {
	backend string
	path    string
	version string
	env     []string
	timeout time.Duration
	limit   int

	// run executes the binary; tests replace it. Nil means runCCUsage.
	run func(ctx context.Context, path string, args, env []string, limit int) ([]byte, error)
	// now is the clock the --since date is computed from; tests replace it.
	// Nil means time.Now.
	now func() time.Time
	// versionOK records that the binary reported the pinned version, so the
	// check runs once per source instead of once per scan.
	versionOK bool
}

const (
	// DefaultCCUsageTimeout bounds one ccusage scan (the version check plus
	// the session report) unless tokens.source.ccusage.timeout_seconds says
	// otherwise. A report re-reads every transcript in the window, which on a
	// busy hive is several GiB on a network volume.
	DefaultCCUsageTimeout = 180 * time.Second
	// DefaultCCUsageMaxOutput bounds ccusage's stdout unless
	// tokens.source.ccusage.max_output_mib says otherwise. The pinned release
	// prints roughly 1 KiB of JSON per session, so this admits a report of
	// about sixty thousand sessions; one far past it is a runaway, not usage.
	DefaultCCUsageMaxOutput = 64 << 20
	// ccusageMaxStderr bounds the stderr kept for the error message.
	ccusageMaxStderr = 4 << 10
	// ccusageSystemPath is the fixed interpreter search path handed to the
	// binary when its environment names none. The npm-installed ccusage is a
	// `#!/usr/bin/env node` launcher: with no PATH at all, env searches only
	// its built-in default (/bin:/usr/bin) and cannot find a node installed
	// under /usr/local/bin, so every run fails before ccusage starts. The
	// directory holding the binary is searched first, because npm puts the
	// launcher next to the node that installed it. Nothing is inherited from
	// the hive process.
	ccusageSystemPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	// ccusageSinceLayout is the date format of ccusage's --since argument.
	ccusageSinceLayout = "20060102"
)

// ccusageCommands maps a Hive backend to its focused ccusage subcommand. It
// mirrors config.CCUsageBackends; a backend missing here is refused before any
// process starts.
var ccusageCommands = map[string]string{
	"claude":   "claude",
	"codex":    "codex",
	"copilot":  "copilot",
	"gemini":   "gemini",
	"goose":    "goose",
	"kilo":     "kilo",
	"opencode": "opencode",
	"pi":       "pi",
}

// NewCCUsageSource returns the ccusage Source for one backend. path must be
// the absolute path of the bundled binary and version its exact pinned
// release. env is the environment the binary runs with; nil means HOME (from
// this process) and NO_COLOR only. The parallel run instead passes the
// per-backend data-directory variables (CLAUDE_CONFIG_DIR, CODEX_HOME or
// GEMINI_DATA_DIR) naming the same trees Hive's scanners read, plus that
// shared home as HOME — see sourceDiffEnv. An env without a PATH entry gets
// the fixed one from ccusageExecEnv when the binary runs.
func NewCCUsageSource(backend, path, version string, env []string) (Source, error) {
	if _, ok := ccusageCommands[backend]; !ok {
		return nil, fmt.Errorf("ccusage: backend %q has no ccusage adapter", backend)
	}
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("ccusage: binary path %q is not absolute", path)
	}
	version = strings.TrimPrefix(strings.TrimSpace(version), "v")
	if version == "" {
		return nil, errors.New("ccusage: a pinned version is required")
	}
	if env == nil {
		env = []string{"HOME=" + os.Getenv("HOME"), "NO_COLOR=1"}
	}
	return &ccusageSource{
		backend: backend,
		path:    path,
		version: version,
		env:     env,
		timeout: DefaultCCUsageTimeout,
		limit:   DefaultCCUsageMaxOutput,
	}, nil
}

// setLimits replaces the scan timeout and the stdout bound. A zero or
// negative value keeps the current one.
func (s *ccusageSource) setLimits(timeout time.Duration, maxOutput int) {
	if timeout > 0 {
		s.timeout = timeout
	}
	if maxOutput > 0 {
		s.limit = maxOutput
	}
}

// ccusageExecEnv returns env with a fixed PATH appended when env names none:
// the directory holding the binary, then ccusageSystemPath. An env that
// already carries PATH is returned unchanged.
func ccusageExecEnv(env []string, binary string) []string {
	for _, kv := range env {
		if strings.HasPrefix(kv, "PATH=") {
			return env
		}
	}
	out := make([]string, 0, len(env)+1)
	out = append(out, env...)
	return append(out, "PATH="+filepath.Dir(binary)+":"+ccusageSystemPath)
}

// ccusageSince is the --since date for a scan at now: the UTC day the Hive
// scanners' window (maxSessionAgeDays) opens. ccusage keeps a whole session
// whose last activity is on or after that day, which is how the scanners
// treat a transcript file by its modification time, so both sides count the
// same window instead of ccusage counting every transcript still on disk.
// The boundary is a day, not an instant: ccusage can include up to one more
// day of sessions than the scanners.
func ccusageSince(now time.Time) string {
	return now.UTC().Add(-maxSessionAgeDays * 24 * time.Hour).Format(ccusageSinceLayout)
}

func (s *ccusageSource) Name() string { return s.backend }

// Scan reads the whole backend in one run, as the hive server. The parallel
// run instead goes tree by tree, each as the tree's owner (perTreeSource).
func (s *ccusageSource) Scan() (*AggregateSummary, error) {
	env := ccusageExecEnv(s.env, s.path)
	ctx, cancel := context.WithTimeout(context.Background(), s.timeout)
	defer cancel()
	if err := s.checkVersion(ctx, env); err != nil {
		return nil, err
	}
	return s.report(ctx, env, ccusageAttribution{}, s.exec)
}

// runner is the function that executes a program: runCCUsage outside tests.
func (s *ccusageSource) runner() func(ctx context.Context, path string, args, env []string, limit int) ([]byte, error) {
	if s.run != nil {
		return s.run
	}
	return runCCUsage
}

// exec runs the binary as the hive server.
func (s *ccusageSource) exec(ctx context.Context, args, env []string, limit int) ([]byte, error) {
	return s.runner()(ctx, s.path, args, env, limit)
}

// checkVersion fails unless the binary reports the pinned release.
func (s *ccusageSource) checkVersion(ctx context.Context, env []string) error {
	if s.versionOK {
		return nil
	}
	out, err := s.exec(ctx, []string{"--version"}, env, ccusageMaxStderr)
	if err != nil {
		return fmt.Errorf("ccusage %s: version check: %w", s.backend, err)
	}
	if !ccusageVersionMatches(out, s.version) {
		return fmt.Errorf("ccusage %s: binary reports version %q, pinned %q", s.backend, strings.TrimSpace(string(out)), s.version)
	}
	s.versionOK = true
	return nil
}

// report runs one session report through invoke and parses it.
func (s *ccusageSource) report(ctx context.Context, env []string, who ccusageAttribution, invoke func(ctx context.Context, args, env []string, limit int) ([]byte, error)) (*AggregateSummary, error) {
	now := s.now
	if now == nil {
		now = time.Now
	}
	args := []string{ccusageCommands[s.backend], "session", "--json", "--offline", "--since", ccusageSince(now())}
	out, err := invoke(ctx, args, env, s.limit)
	if err != nil {
		return nil, fmt.Errorf("ccusage %s: %w", s.backend, err)
	}
	sessions, err := parseCCUsageSessions(out, s.backend)
	if err != nil {
		return nil, fmt.Errorf("ccusage %s: %w: %w", s.backend, errCCUsageUnparseable, err)
	}
	return ccusageAggregate(sessions, s.backend, who), nil
}

var (
	errCCUsageOutputLimit = errors.New("output exceeds")
	errCCUsageUnparseable = errors.New("unusable report")
)

// ccusageVersionMatches reports whether `ccusage --version` output names the
// pinned version as one of its words ("20.0.20", "v20.0.20" or
// "ccusage 20.0.20").
func ccusageVersionMatches(out []byte, version string) bool {
	for _, field := range strings.Fields(string(out)) {
		if strings.TrimPrefix(field, "v") == version {
			return true
		}
	}
	return false
}

// runCCUsage execs the binary without a shell, with exactly env as its
// environment, and returns its stdout. stdout past limit bytes, a non-zero
// exit and the context deadline are all errors. When path is su-exec, the
// first argument is the user the process ends up running as, and ending it
// early is delegated to that user.
func runCCUsage(ctx context.Context, path string, args, env []string, limit int) ([]byte, error) {
	// Overflowing stdout kills the process at once rather than leaving it
	// blocked on a full pipe until the timeout.
	runCtx, kill := context.WithCancel(ctx)
	defer kill()
	cmd := exec.CommandContext(runCtx, path, args...)
	// A nil Env would inherit this process's environment; never hand the
	// hive's credentials to the parser.
	if env == nil {
		env = []string{}
	}
	cmd.Env = env
	cmd.Dir = "/"
	user := ""
	if path == suExecBinary && len(args) > 0 {
		user = args[0]
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killCCUsageGroup(cmd.Process.Pid, user) }
	stdout := &boundedBuffer{limit: limit, onOverflow: kill}
	stderr := &boundedBuffer{limit: ccusageMaxStderr, truncate: true}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	// Bound the wait for output pipes after the process is killed, so a child
	// holding stdout open cannot outlive the timeout.
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	if stdout.overflow {
		return nil, fmt.Errorf("%w %d bytes", errCCUsageOutputLimit, limit)
	}
	if ctx.Err() != nil {
		return nil, fmt.Errorf("timed out: %w", ctx.Err())
	}
	if err != nil {
		if msg := strings.TrimSpace(stderr.buf.String()); msg != "" {
			return nil, fmt.Errorf("%w: %s", err, msg)
		}
		return nil, err
	}
	return stdout.buf.Bytes(), nil
}

// boundedBuffer keeps at most limit bytes. Past the limit it either drops the
// rest (truncate, for stderr) or fails the write and calls onOverflow
// (stdout), which ends the process instead of buffering its output.
type boundedBuffer struct {
	buf        bytes.Buffer
	limit      int
	truncate   bool
	overflow   bool
	onOverflow func()
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	room := b.limit - b.buf.Len()
	if len(p) <= room {
		return b.buf.Write(p)
	}
	if room > 0 {
		b.buf.Write(p[:room])
	}
	if b.truncate {
		return len(p), nil
	}
	b.overflow = true
	if b.onOverflow != nil {
		b.onOverflow()
	}
	return 0, errors.New("ccusage output limit exceeded")
}

// ccusageSession is one validated ccusage session row.
type ccusageSession struct {
	SessionID     string
	ProjectPath   string
	FirstActivity int64
	LastActivity  int64
	TotalCost     float64
	Models        []ccusageModelUsage
}

// ccusageModelUsage is one model's share of a session.
type ccusageModelUsage struct {
	Model       string
	Input       int64
	Output      int64
	CacheRead   int64
	CacheCreate int64
}

// ccusageReport is the JSON ccusage prints for a session report. A focused
// report (`ccusage claude session`) carries a "sessions" array keyed by
// sessionId with projectPath at the top level; the unified shape carries a
// "session" array keyed by period with agent and metadata. Both are accepted
// so a ccusage release that moves a backend between them still parses; any
// other shape is a failure.
type ccusageReport struct {
	Sessions *[]ccusageRow `json:"sessions"`
	Session  *[]ccusageRow `json:"session"`
}

type ccusageRow struct {
	SessionID     string   `json:"sessionId"`
	Period        string   `json:"period"`
	Agent         string   `json:"agent"`
	ProjectPath   string   `json:"projectPath"`
	FirstActivity string   `json:"firstActivity"`
	LastActivity  string   `json:"lastActivity"`
	Metadata      *rowMD   `json:"metadata"`
	ModelsUsed    []string `json:"modelsUsed"`

	ccusageCounts
	TotalTokens     *int64             `json:"totalTokens"`
	TotalCost       *float64           `json:"totalCost"`
	ModelBreakdowns []ccusageBreakdown `json:"modelBreakdowns"`
}

type rowMD struct {
	ProjectPath  string `json:"projectPath"`
	LastActivity string `json:"lastActivity"`
}

type ccusageCounts struct {
	InputTokens         *int64 `json:"inputTokens"`
	OutputTokens        *int64 `json:"outputTokens"`
	CacheCreationTokens *int64 `json:"cacheCreationTokens"`
	CacheReadTokens     *int64 `json:"cacheReadTokens"`
}

type ccusageBreakdown struct {
	ModelName string `json:"modelName"`
	ccusageCounts
	Cost *float64 `json:"cost"`
}

// counts returns the four token counts, failing when one is missing or
// negative: a moved field must not read as zero usage.
func (c ccusageCounts) counts(where string) (in, out, read, create int64, err error) {
	vals := []struct {
		name string
		v    *int64
	}{
		{"inputTokens", c.InputTokens},
		{"outputTokens", c.OutputTokens},
		{"cacheReadTokens", c.CacheReadTokens},
		{"cacheCreationTokens", c.CacheCreationTokens},
	}
	got := make([]int64, len(vals))
	for i, f := range vals {
		if f.v == nil {
			return 0, 0, 0, 0, fmt.Errorf("%s: missing %s", where, f.name)
		}
		if *f.v < 0 {
			return 0, 0, 0, 0, fmt.Errorf("%s: negative %s", where, f.name)
		}
		got[i] = *f.v
	}
	return got[0], got[1], got[2], got[3], nil
}

// parseCCUsageSessions validates a ccusage session report for backend and
// returns its sessions. Any shape violation fails the whole report.
func parseCCUsageSessions(data []byte, backend string) ([]ccusageSession, error) {
	var rep ccusageReport
	if err := json.Unmarshal(data, &rep); err != nil {
		return nil, fmt.Errorf("parse session report: %w", err)
	}
	var rows []ccusageRow
	unified := false
	switch {
	case rep.Sessions != nil:
		rows = *rep.Sessions
	case rep.Session != nil:
		rows = *rep.Session
		unified = true
	default:
		return nil, errors.New("parse session report: no sessions or session array")
	}
	out := make([]ccusageSession, 0, len(rows))
	seen := make(map[string]bool, len(rows))
	for i, row := range rows {
		where := fmt.Sprintf("session %d", i)
		id := row.SessionID
		if unified {
			id = row.Period
			if row.Agent != backend {
				return nil, fmt.Errorf("%s: agent %q in a %s report", where, row.Agent, backend)
			}
		}
		if id == "" {
			return nil, fmt.Errorf("%s: missing session id", where)
		}
		if seen[id] {
			return nil, fmt.Errorf("%s: duplicate session id %q", where, id)
		}
		seen[id] = true
		where = fmt.Sprintf("session %q", id)
		in, outTok, read, create, err := row.counts(where)
		if err != nil {
			return nil, err
		}
		if row.TotalTokens == nil {
			return nil, fmt.Errorf("%s: missing totalTokens", where)
		}
		if row.TotalCost == nil {
			return nil, fmt.Errorf("%s: missing totalCost", where)
		}
		sess := ccusageSession{SessionID: id, ProjectPath: row.ProjectPath, TotalCost: *row.TotalCost}
		last := row.LastActivity
		if row.Metadata != nil {
			if sess.ProjectPath == "" {
				sess.ProjectPath = row.Metadata.ProjectPath
			}
			if last == "" {
				last = row.Metadata.LastActivity
			}
		}
		if sess.FirstActivity, err = ccusageTime(row.FirstActivity); err != nil {
			return nil, fmt.Errorf("%s: firstActivity: %w", where, err)
		}
		if sess.LastActivity, err = ccusageTime(last); err != nil {
			return nil, fmt.Errorf("%s: lastActivity: %w", where, err)
		}
		if len(row.ModelBreakdowns) == 0 {
			if len(row.ModelsUsed) == 0 || row.ModelsUsed[0] == "" {
				return nil, fmt.Errorf("%s: no modelBreakdowns or modelsUsed", where)
			}
			sess.Models = []ccusageModelUsage{{Model: row.ModelsUsed[0], Input: in, Output: outTok, CacheRead: read, CacheCreate: create}}
		}
		for j, b := range row.ModelBreakdowns {
			bwhere := fmt.Sprintf("%s model %d", where, j)
			if b.ModelName == "" {
				return nil, fmt.Errorf("%s: missing modelName", bwhere)
			}
			if b.Cost == nil {
				return nil, fmt.Errorf("%s: missing cost", bwhere)
			}
			bin, bout, bread, bcreate, err := b.counts(bwhere)
			if err != nil {
				return nil, err
			}
			sess.Models = append(sess.Models, ccusageModelUsage{Model: b.ModelName, Input: bin, Output: bout, CacheRead: bread, CacheCreate: bcreate})
		}
		out = append(out, sess)
	}
	return out, nil
}

// ccusageTime parses an optional RFC 3339 timestamp into unix milliseconds.
func ccusageTime(v string) (int64, error) {
	if v == "" {
		return 0, nil
	}
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return 0, err
	}
	return t.UnixMilli(), nil
}

// ccusageAttribution is what a run knows about whose usage it reads.
type ccusageAttribution struct {
	// owner is the agent whose tree is read, "" for a shared one.
	owner string
	// known are the agent names the hive has session trees for.
	known []string
}

// agent maps a ccusage projectPath to a Hive agent the way the Claude scanner
// attributes a transcript. ccusage reports Claude project paths in Claude's
// encoded form ("-data-agents-scanner-2"), read against the known names; a
// plain path ("/data/agents/scanner-2") names the agent exactly. A path naming
// no agent is the tree owner's; without an owner it is "unknown", as in
// DefaultAgentDetector.
func (a ccusageAttribution) agent(projectPath string) string {
	if agent := detectAgentFromCwd(filepath.ToSlash(projectPath)); agent != "" {
		return agent
	}
	if projectPath != "" {
		known := append([]string{a.owner}, a.known...)
		if agent := agentFromProjectDir(filepath.Join(projectPath, "session.jsonl"), known...); agent != "" {
			return agent
		}
	}
	if a.owner != "" {
		return a.owner
	}
	return "unknown"
}

// ccusageAggregate turns validated sessions into an aggregate. A session that
// used several models becomes one SessionSummary per model, so by-model
// totals stay exact; its ID is suffixed with the model so MergeAggregates
// keeps every part. TotalTokens is the sum of the four counts, matching the
// Hive scanners, so a parallel-run diff compares like with like.
func ccusageAggregate(sessions []ccusageSession, backend string, who ccusageAttribution) *AggregateSummary {
	agg := &AggregateSummary{
		ByAgent:       make(map[string]int64),
		ByModel:       make(map[string]int64),
		ByAgentDetail: make(map[string]*AgentModelBucket),
		ByModelDetail: make(map[string]*AgentModelBucket),
	}
	var rows []SessionSummary
	for _, sess := range sessions {
		agent := who.agent(sess.ProjectPath)
		for _, m := range sess.Models {
			id := sess.SessionID
			if len(sess.Models) > 1 {
				id += "/" + m.Model
			}
			rows = append(rows, SessionSummary{
				SessionID:    id,
				Agent:        agent,
				Model:        m.Model,
				InputTokens:  m.Input,
				OutputTokens: m.Output,
				CacheRead:    m.CacheRead,
				CacheCreate:  m.CacheCreate,
				TotalTokens:  m.Input + m.Output + m.CacheRead + m.CacheCreate,
				FirstActive:  sess.FirstActivity,
				LastActive:   sess.LastActivity,
				Backend:      backend,
			})
		}
	}
	MergeAggregates(agg, &AggregateSummary{Sessions: rows})
	return agg
}
