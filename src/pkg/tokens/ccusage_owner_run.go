package tokens

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/hivecommons/hive/pkg/inbox/pdfbox"
)

// Per-tree ccusage runs for the report-only parallel run (#26111).
//
// Each agent's transcript tree is private to that agent's user (0700/0600,
// #19307). One ccusage process running as the hive server is refused on every
// file and prints an empty report, which reads as zero usage. So the parallel
// run starts ccusage once per tree, as the identity Hive's own scanner reads
// that tree with: claudeTreeOwnerSpec decides it, and su-exec applies it.
//
// A tree that was not read is a failure in the report, never zero usage, and
// a backend with a failed or unfinished tree has no comparison at all: a
// partial ccusage total next to Hive's full one would look like a difference
// between the parsers.

// Reason classes for a tree ccusage did not read.
const (
	treeFailUnreadable  = "unreadable"   // no identity can be used to read the tree
	treeFailStart       = "start_failed" // su-exec or ccusage did not start
	treeFailExit        = "exit"         // non-zero exit
	treeFailTimeout     = "timeout"      // the per-run timeout
	treeFailOutputLimit = "output_limit" // more stdout than max_output_mib
	treeFailUnparseable = "unparseable"  // not a session report
	treeFailMismatch    = "mismatch"     // zero sessions where Hive's scanner found some
)

// Reasons a backend's pass is incomplete.
const (
	incompleteTrees      = "trees_failed"
	incompleteBudget     = "budget_spent"
	incompleteVersion    = "version_check"
	incompleteLayout     = "layout"
	incompleteSuperseded = "settings_changed"
)

const (
	// sharedTreeLabel names the shared home's tree, which has no one agent.
	sharedTreeLabel = "shared"
	// ownerKillTimeout bounds one su-exec kill, and ownerKillAttempts and
	// ownerKillRetryDelay cover the moment before su-exec has switched user,
	// when the process is not yet the owner's to signal.
	ownerKillTimeout    = 5 * time.Second
	ownerKillAttempts   = 3
	ownerKillRetryDelay = 100 * time.Millisecond
	// netProbeTimeout bounds the check that a network namespace can be made.
	netProbeTimeout = 10 * time.Second
)

// SourceDiffTreeRun says how much of one backend ccusage actually read.
type SourceDiffTreeRun struct {
	Backend string `json:"backend"`
	// Trees = TreesScanned + TreesFailed + TreesNotFinished.
	Trees            int `json:"trees"`
	TreesScanned     int `json:"trees_scanned"`
	TreesFailed      int `json:"trees_failed"`
	TreesNotFinished int `json:"trees_not_finished"`
	// RunsAsOwner counts runs started as the tree's owner rather than as the
	// hive server; RunsNetworkIsolated is how many of those had no network.
	RunsAsOwner         int `json:"runs_as_owner"`
	RunsNetworkIsolated int `json:"runs_network_isolated"`
	// Complete is true only when every tree was read.
	Complete         bool                    `json:"complete"`
	IncompleteReason string                  `json:"incomplete_reason,omitempty"`
	Failures         []SourceDiffTreeFailure `json:"failures,omitempty"`
}

// SourceDiffTreeFailure is one tree ccusage did not read.
type SourceDiffTreeFailure struct {
	// Tree is the agent owning the tree, or "shared".
	Tree   string `json:"tree"`
	Reason string `json:"reason"`
	Detail string `json:"detail"`
}

// ccusageTree is one session tree and the environment that points ccusage at
// it and nothing else.
type ccusageTree struct {
	dir   string
	agent string
	env   []string
}

func (t ccusageTree) label() string {
	if t.agent == "" {
		return sharedTreeLabel
	}
	return t.agent
}

// ccusageTrees lists the trees Hive's scanner reads for backend, each with
// the variables sourceDiffEnv would set, narrowed to that tree. A tree that
// does not exist is left out: both sides have nothing to read there. Backends
// ccusage can only find through HOME get the shared home as their one tree.
func (c *Collector) ccusageTrees(backend string) ([]ccusageTree, error) {
	base := c.ccusageBaseEnv()
	var trees []ccusageTree
	add := func(dir, agent, variable, value string) {
		if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
			return
		}
		env := append(append([]string{}, base...), variable+"="+value)
		trees = append(trees, ccusageTree{dir: dir, agent: agent, env: env})
	}
	switch backend {
	case sourceClaude:
		sessionTrees := ClaudeSessionTrees(c.claudeSessionsDir)
		dirs, err := claudeConfigDirs(sessionTrees)
		if err != nil {
			return nil, err
		}
		for i, dir := range dirs {
			add(dir, sessionTrees[i].Agent, "CLAUDE_CONFIG_DIR", dir)
		}
	case sourceCodex:
		for _, home := range codexAgentHomes(c.codexHomesRoot) {
			agent := strings.TrimPrefix(filepath.Base(home), codexAgentHomePrefix)
			add(codexTreeDir(home), agent, "CODEX_HOME", home)
		}
	case sourceGemini:
		sessionTrees := GeminiSessionTrees(c.geminiSessionsDir)
		for i, dir := range geminiDataDirs(sessionTrees) {
			add(dir, sessionTrees[i].Agent, "GEMINI_DATA_DIR", dir)
		}
	default:
		trees = []ccusageTree{{dir: c.sourceDiffHome(), env: base}}
	}
	return trees, nil
}

// ccusageBaseEnv is what every ccusage run gets; ccusageExecEnv adds a fixed
// PATH. Nothing is taken from the hive server's own environment.
func (c *Collector) ccusageBaseEnv() []string {
	return []string{"HOME=" + c.sourceDiffHome(), "NO_COLOR=1"}
}

// codexTreeDir is the directory whose access and owner decide how a CODEX_HOME
// is read: its sessions directory, or the home itself before one exists.
func codexTreeDir(home string) string {
	dir := filepath.Join(home, "sessions")
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return home
	}
	return dir
}

// recordTreeSessions stores how many sessions Hive's scanners found per tree
// in this scan, keyed by ccusageTree.dir. The map is not modified afterwards.
func (c *Collector) recordTreeSessions(found map[string]int, agg *AggregateSummary) {
	for _, sess := range agg.Sessions {
		if sess.Backend == BackendCodex && strings.HasPrefix(sess.SessionID, codexSessionIDPrefix) {
			found[codexTreeDir(filepath.Join(c.codexHomesRoot, codexAgentHomePrefix+sess.Agent))]++
		}
	}
	c.diff.mu.Lock()
	c.diff.treeSessions = found
	c.diff.mu.Unlock()
}

// sourceDiffPass is one parallel run over every configured backend.
type sourceDiffPass struct {
	ctx          context.Context
	c            *Collector
	generation   uint64
	treeSessions map[string]int
	runs         []SourceDiffTreeRun

	// The network probe is made once per pass: whether a namespace can be
	// created depends on the container, not on the tree.
	netProbed   bool
	netIsolated bool
}

// sourceDiffPassBudget bounds a whole pass, however many trees there are: the
// interval between passes, or one full per-run timeout when that is longer.
func sourceDiffPassBudget(timeout time.Duration) time.Duration {
	return max(sourceDiffInterval, timeout)
}

// startPass returns the pass and sources with every ccusage source replaced
// by one that runs per tree and records its trees in the pass.
func (c *Collector) startPass(sources map[string]Source, timeout time.Duration, generation uint64) (*sourceDiffPass, map[string]Source, context.CancelFunc) {
	c.diff.mu.Lock()
	budget, treeSessions := c.diff.passBudget, c.diff.treeSessions
	c.diff.mu.Unlock()
	if budget <= 0 {
		budget = sourceDiffPassBudget(timeout)
	}
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	pass := &sourceDiffPass{ctx: ctx, c: c, generation: generation, treeSessions: treeSessions, runs: []SourceDiffTreeRun{}}
	perTree := make(map[string]Source, len(sources))
	for name, src := range sources {
		if cc, ok := src.(*ccusageSource); ok {
			src = perTreeSource{pass: pass, src: cc}
		}
		perTree[name] = src
	}
	return pass, perTree, cancel
}

// superseded reports whether tokens.source changed since the pass started.
func (p *sourceDiffPass) superseded() bool {
	p.c.diff.mu.Lock()
	defer p.c.diff.mu.Unlock()
	return p.c.diff.generation != p.generation
}

// perTreeSource runs one backend's ccusage source tree by tree.
type perTreeSource struct {
	pass *sourceDiffPass
	src  *ccusageSource
}

func (s perTreeSource) Name() string { return s.src.Name() }

// Scan returns the merged usage of every tree, or an error when any tree was
// not read. What happened per tree is recorded in the pass either way.
func (s perTreeSource) Scan() (*AggregateSummary, error) {
	run := SourceDiffTreeRun{Backend: s.src.backend}
	agg, err := s.scanTrees(&run)
	run.TreesNotFinished = run.Trees - run.TreesScanned - run.TreesFailed
	run.Complete = err == nil
	s.pass.runs = append(s.pass.runs, run)
	return agg, err
}

func (s perTreeSource) scanTrees(run *SourceDiffTreeRun) (*AggregateSummary, error) {
	trees, err := s.pass.c.ccusageTrees(s.src.backend)
	if err != nil {
		run.IncompleteReason = incompleteLayout
		return nil, err
	}
	run.Trees = len(trees)
	agg := ccusageAggregate(nil, s.src.backend, ccusageAttribution{})
	if len(trees) == 0 {
		return agg, nil
	}
	if err := s.checkVersion(); err != nil {
		run.IncompleteReason = incompleteVersion
		if s.pass.ctx.Err() != nil {
			run.IncompleteReason = incompleteBudget
		}
		return nil, err
	}
	var known []string
	for _, tree := range trees {
		if tree.agent != "" {
			known = append(known, tree.agent)
		}
	}
	for _, tree := range trees {
		if s.pass.ctx.Err() != nil {
			run.IncompleteReason = incompleteBudget
			break
		}
		if s.pass.superseded() {
			run.IncompleteReason = incompleteSuperseded
			break
		}
		usage, reason, err := s.scanTree(run, tree, known)
		if err != nil && s.pass.ctx.Err() != nil {
			// Cut off by the pass, not by a fault of this tree.
			run.IncompleteReason = incompleteBudget
			break
		}
		if err != nil {
			run.TreesFailed++
			run.Failures = append(run.Failures, SourceDiffTreeFailure{Tree: tree.label(), Reason: reason, Detail: boundedDetail(err)})
			continue
		}
		run.TreesScanned++
		MergeAggregates(agg, usage)
	}
	if run.TreesScanned == run.Trees {
		return agg, nil
	}
	if run.IncompleteReason == "" {
		run.IncompleteReason = incompleteTrees
	}
	msg := fmt.Sprintf("ccusage %s: comparison incomplete (%s): read %d of %d session trees, %d failed",
		s.src.backend, run.IncompleteReason, run.TreesScanned, run.Trees, run.TreesFailed)
	if len(run.Failures) > 0 {
		f := run.Failures[0]
		msg += fmt.Sprintf("; first failure: %s: %s: %s", f.Tree, f.Reason, f.Detail)
	}
	return nil, errors.New(msg)
}

// checkVersion confirms the pinned release once, as the hive server, before
// any run under another user.
func (s perTreeSource) checkVersion() error {
	ctx, cancel := context.WithTimeout(s.pass.ctx, s.src.timeout)
	defer cancel()
	return s.src.checkVersion(ctx, ccusageExecEnv(s.pass.c.ccusageBaseEnv(), s.src.path))
}

// scanTree runs ccusage on one tree with the identity Hive's scanner uses for
// it: directly when the hive server can read the tree, otherwise as its owner.
// known are the agents of all trees, which tell scanner-2 from scanner.
func (s perTreeSource) scanTree(run *SourceDiffTreeRun, tree ccusageTree, known []string) (*AggregateSummary, string, error) {
	spec, asOwner, err := claudeTreeOwnerSpec(tree.dir)
	if err != nil {
		return nil, treeFailUnreadable, err
	}
	if !asOwner {
		// The owner check only recognises permission errors; anything else
		// that stops the listing would also reach ccusage as "no sessions".
		if _, err := os.ReadDir(tree.dir); err != nil {
			return nil, treeFailUnreadable, err
		}
	}
	env := ccusageExecEnv(tree.env, s.src.path)
	invoke := s.src.exec
	if asOwner {
		isolate := s.pass.networkIsolation(s.src, spec, env)
		run.RunsAsOwner++
		if isolate {
			run.RunsNetworkIsolated++
		}
		invoke = func(ctx context.Context, args, env []string, limit int) ([]byte, error) {
			argv := append([]string{s.src.path}, args...)
			if isolate {
				argv = append(pdfbox.NetIsolationPrefix(), argv...)
			}
			return s.src.runner()(ctx, suExecBinary, ownerArgs(spec, env, argv), env, limit)
		}
	}
	ctx, cancel := context.WithTimeout(s.pass.ctx, s.src.timeout)
	defer cancel()
	usage, err := s.src.report(ctx, env, ccusageAttribution{owner: tree.agent, known: known}, invoke)
	if err != nil {
		return nil, treeFailReason(err), err
	}
	if found := s.pass.treeSessions[tree.dir]; found > 0 && usage.SessionCount == 0 {
		return nil, treeFailMismatch, fmt.Errorf("ccusage saw nothing the hive saw: no sessions, where Hive's scanner found %d", found)
	}
	return usage, "", nil
}

// networkIsolation reports whether runs under another user can be given an
// empty network namespace, the isolation the PDF reader uses. It needs
// unprivileged user namespaces, which some container runtimes refuse; ccusage
// then runs with --offline only, and the report shows it.
func (p *sourceDiffPass) networkIsolation(src *ccusageSource, spec string, env []string) bool {
	if !p.netProbed {
		ctx, cancel := context.WithTimeout(p.ctx, netProbeTimeout)
		defer cancel()
		_, err := src.runner()(ctx, suExecBinary, ownerArgs(spec, env, append(pdfbox.NetIsolationPrefix(), "true")), env, ccusageMaxStderr)
		p.netProbed, p.netIsolated = true, err == nil
	}
	return p.netIsolated
}

// ownerArgs are the su-exec arguments that run argv as spec with exactly env.
// su-exec replaces HOME with the user's own, so env is applied after it; the
// process that carries them is given the same env, so no step of the chain
// holds anything else.
func ownerArgs(spec string, env, argv []string) []string {
	args := append([]string{spec, "env", "-i"}, env...)
	return append(args, argv...)
}

func treeFailReason(err error) string {
	var exit *exec.ExitError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return treeFailTimeout
	case errors.Is(err, errCCUsageOutputLimit):
		return treeFailOutputLimit
	case errors.Is(err, errCCUsageUnparseable):
		return treeFailUnparseable
	case errors.As(err, &exit):
		return treeFailExit
	}
	return treeFailStart
}

func boundedDetail(err error) string {
	msg := err.Error()
	if len(msg) > ownerStderrLimit {
		msg = strings.ToValidUTF8(msg[:ownerStderrLimit], "")
	}
	return msg
}

// killCCUsageGroup SIGKILLs the process group pgid: the bundled ccusage is a
// launcher that starts the native parser as a child. spec is the su-exec user
// it runs as, "" for the hive server's own. The hive server may not signal
// another user's process, so that kill goes through su-exec too.
func killCCUsageGroup(pgid int, spec string) error {
	if spec == "" {
		return syscall.Kill(-pgid, syscall.SIGKILL)
	}
	var err error
	for attempt := 0; attempt < ownerKillAttempts; attempt++ {
		if attempt > 0 {
			time.Sleep(ownerKillRetryDelay)
		}
		if err = ownerKill(spec, pgid); err == nil {
			return nil
		}
	}
	return err
}

func ownerKill(spec string, pgid int) error {
	ctx, cancel := context.WithTimeout(context.Background(), ownerKillTimeout)
	defer cancel()
	// "-s KILL", not "-KILL": dash, the image's sh, rejects "--" after the latter.
	cmd := exec.CommandContext(ctx, suExecBinary, spec, "sh", "-c", `kill -s KILL -- "-$1"`, "sh", strconv.Itoa(pgid))
	cmd.Env = []string{"PATH=" + ccusageSystemPath}
	return cmd.Run()
}
