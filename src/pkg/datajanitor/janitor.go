package datajanitor

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Run triggers.
const (
	TriggerStartup   = "startup"
	TriggerSchedule  = "schedule"
	TriggerSizeGuard = "size-guard"
	TriggerManual    = "manual"
)

// maxPathsPerRule bounds how many example paths a report keeps per rule, so
// a run that trims a hundred thousand cache files does not bloat /api/status.
const maxPathsPerRule = 20

// RuleReport is what one rule selected and freed in one run.
type RuleReport struct {
	Selected int `json:"selected"`
	Removed  int `json:"removed"`
	Failed   int `json:"failed"`
	// LastError is the error of the rule's most recent failed removal.
	LastError  string   `json:"last_error,omitempty"`
	Refused    int      `json:"refused"`
	FreedBytes int64    `json:"freed_bytes"`
	FreedFiles int64    `json:"freed_files"`
	Examples   []string `json:"examples,omitempty"`
}

// Report summarises one janitor run. In dry-run mode the Freed* fields are
// what the run would have freed.
type Report struct {
	Trigger     string                 `json:"trigger"`
	Emergency   bool                   `json:"emergency,omitempty"`
	DryRun      bool                   `json:"dry_run"`
	StartedAt   time.Time              `json:"started_at"`
	FinishedAt  time.Time              `json:"finished_at"`
	FreedBytes  int64                  `json:"freed_bytes"`
	FreedFiles  int64                  `json:"freed_files"`
	FreedDirs   int64                  `json:"freed_dirs"`
	Failed      int                    `json:"failed"`
	PrunedRepos int                    `json:"pruned_repos"`
	Rules       map[string]*RuleReport `json:"rules"`
}

// GuardStatus is the size guard's view of /data.
type GuardStatus struct {
	ThresholdPercent int `json:"threshold_percent"`
	// ThresholdFiles is the file-count guard; zero means disabled.
	ThresholdFiles int64 `json:"threshold_files,omitempty"`
	Tripped        bool  `json:"tripped"`
	// Reason says which limit tripped: "bytes", "files" or "bytes+files".
	Reason          string     `json:"reason,omitempty"`
	Message         string     `json:"message,omitempty"`
	LastTriggeredAt *time.Time `json:"last_triggered_at,omitempty"`
	Stuck           bool       `json:"stuck,omitempty"`
	TopDirs         []DirCount `json:"top_dirs,omitempty"`
}

// Status is the janitor block of /api/status.
type Status struct {
	Enabled         bool        `json:"enabled"`
	DryRun          bool        `json:"dry_run"`
	IntervalSeconds int64       `json:"interval_seconds"`
	Usage           *Usage      `json:"usage,omitempty"`
	SizeGuard       GuardStatus `json:"size_guard"`
	LastRun         *Report     `json:"last_run,omitempty"`
	Runs            int         `json:"runs"`
	TotalFreedBytes int64       `json:"total_freed_bytes"`
	TotalFreedFiles int64       `json:"total_freed_files"`
}

// Remover deletes name relative to an open, validated parent directory.
// The parent remains open until the remover returns.
type Remover func(parent *os.File, name string) error

// Janitor runs the selection rules on a schedule and on demand.
type Janitor struct {
	s      Settings
	git    Git
	remove Remover
	sleep  func(ctx context.Context, d time.Duration)
	agents func() (known, removed []string)
	// agentBusy reports whether an agent is live (its tmux session is up or a
	// kick is running). Nil makes the agent_node_modules rule inert.
	agentBusy func(name string) bool
	extra     func(ctx context.Context)
	logger    *slog.Logger
	now       func() time.Time

	trigger chan string

	mu     sync.Mutex
	status Status
	// lastRunAt is when any run last finished; the guard's cooldown counts
	// from it, so a startup run over the threshold is not repeated at once.
	lastRunAt *time.Time
}

// Option customises a Janitor.
type Option func(*Janitor)

// WithGit sets the git implementation (default ExecGit).
func WithGit(g Git) Option { return func(j *Janitor) { j.git = g } }

// WithRemover sets how paths are deleted (default removes as the current user).
func WithRemover(r Remover) Option { return func(j *Janitor) { j.remove = r } }

// WithAgents supplies, at each run, the configured agent names and the
// tombstoned (removed_agents) names. Only tombstoned agents' directories are
// ever treated as orphans.
func WithAgents(f func() (known, removed []string)) Option {
	return func(j *Janitor) { j.agents = f }
}

// WithAgentBusy supplies, at each run, whether an agent must be treated as
// live: its tmux session is up or a kick is running. The agent_node_modules
// rule never prunes a tree while this answers true, and selects nothing at all
// when the callback is nil. Keeping the fallback closed matters: a missing
// wiring would otherwise delete deps under a working agent, and the loss shows
// up only as a failed kick.
func WithAgentBusy(f func(name string) bool) Option {
	return func(j *Janitor) { j.agentBusy = f }
}

// WithExtra runs f at the start of every run, dry-run included: the hive uses
// it for the session-state and agent-home prunes, which predate the janitor
// and are not part of its dry-run contract.
func WithExtra(f func(ctx context.Context)) Option { return func(j *Janitor) { j.extra = f } }

// WithSleep replaces the wait used to throttle deletion (tests).
func WithSleep(f func(ctx context.Context, d time.Duration)) Option {
	return func(j *Janitor) { j.sleep = f }
}

// WithClock overrides time.Now (tests).
func WithClock(now func() time.Time) Option { return func(j *Janitor) { j.now = now } }

// New builds a Janitor. A nil logger discards logs.
func New(s Settings, logger *slog.Logger, opts ...Option) *Janitor {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	j := &Janitor{
		s:       s,
		git:     ExecGit{},
		remove:  removeAnchored,
		sleep:   sleepCtx,
		agents:  func() ([]string, []string) { return nil, nil },
		logger:  logger,
		now:     time.Now,
		trigger: make(chan string, 1),
	}
	for _, o := range opts {
		o(j)
	}
	j.status = Status{
		Enabled:         s.Enabled,
		DryRun:          s.DryRun,
		IntervalSeconds: int64(s.Interval / time.Second),
		SizeGuard:       GuardStatus{ThresholdPercent: s.SizeGuardPercent, ThresholdFiles: s.SizeGuardFiles},
	}
	return j
}

// Status returns a copy of the current status.
func (j *Janitor) Status() Status {
	if j == nil {
		return Status{}
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	st := j.status
	st.SizeGuard.TopDirs = append([]DirCount(nil), st.SizeGuard.TopDirs...)
	if st.Usage != nil {
		u := *st.Usage
		st.Usage = &u
	}
	return st
}

// StatusBlock is Status as the dashboard's /api/status data_janitor block.
func (j *Janitor) StatusBlock() any {
	st := j.Status()
	return &st
}

// SizeGuardWarning reports whether the size guard is tripped, with the
// operator-facing message.
func (j *Janitor) SizeGuardWarning() (bool, string) {
	st := j.Status()
	return st.SizeGuard.Tripped, st.SizeGuard.Message
}

// Trigger asks the loop for a run as soon as possible. It never blocks; a
// trigger while one is already pending is dropped.
func (j *Janitor) Trigger(reason string) {
	select {
	case j.trigger <- reason:
	default:
	}
}

// Start runs the loop until ctx is done: once at startup, then every
// Interval, on Trigger, and whenever the size guard trips. All runs and
// measurements happen on this one goroutine, so runs never overlap.
func (j *Janitor) Start(ctx context.Context) {
	if !j.s.Enabled {
		j.logger.Info("data janitor disabled by config")
		return
	}
	j.logger.Info("data janitor enabled", "interval", j.s.Interval, "dry_run", j.s.DryRun,
		"size_guard_percent", j.s.SizeGuardPercent, "size_guard_files", j.s.SizeGuardFiles)
	// A volume that is already over a guard at startup gets the emergency
	// run now: the cooldown would otherwise hold the guard back for an hour.
	// RunOnce re-measures afterwards, so the guard state is current without
	// a second, back-to-back guard run.
	u, ok := j.measure()
	rep := j.run(ctx, TriggerStartup, ok && j.guardReason(u) != "")
	if ok {
		j.diagnoseGuard(ctx, u, rep)
	}

	interval := j.s.Interval
	if interval <= 0 {
		interval = DefaultInterval
	}
	run := time.NewTicker(interval)
	defer run.Stop()
	var guardC <-chan time.Time
	if j.guardEnabled() && j.s.SizeGuardCheckInterval > 0 {
		g := time.NewTicker(j.s.SizeGuardCheckInterval)
		defer g.Stop()
		guardC = g.C
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-run.C:
			j.RunOnce(ctx, TriggerSchedule)
		case reason := <-j.trigger:
			j.RunOnce(ctx, reason)
		case <-guardC:
			j.CheckSize(ctx)
		}
	}
}

// RunOnce selects and (unless dry-run) removes candidates, then re-measures
// the volume. It returns the run's report.
func (j *Janitor) RunOnce(ctx context.Context, trigger string) Report {
	return j.run(ctx, trigger, false)
}

// run is RunOnce with the emergency switch: a run a guard triggered applies
// the shorter emergency cache retention.
func (j *Janitor) run(ctx context.Context, trigger string, emergency bool) Report {
	start := j.now()
	rep := Report{Trigger: trigger, Emergency: emergency, DryRun: j.s.DryRun, StartedAt: start, Rules: map[string]*RuleReport{}}
	if j.extra != nil {
		j.extra(ctx)
	}
	g := newGuard(j.s)
	knownNames, removedNames := j.agents()
	set := func(names []string) map[string]bool {
		m := make(map[string]bool, len(names))
		for _, n := range names {
			m[n] = true
		}
		return m
	}
	rootResolved, err := filepath.EvalSymlinks(filepath.Clean(j.s.DataRoot))
	if err != nil {
		rootResolved = filepath.Clean(j.s.DataRoot)
	}
	settings := j.s
	if emergency && settings.CacheRetention > 0 && settings.EmergencyCacheRetention > 0 && settings.EmergencyCacheRetention < settings.CacheRetention {
		settings.CacheRetention = settings.EmergencyCacheRetention
	}
	pace := newPacer(j.s, j.sleep)
	sel := &selector{s: settings, rootResolved: rootResolved, git: j.git, known: set(knownNames), removed: set(removedNames),
		now: start, prune: map[string]bool{}, picked: map[string]bool{}, agentBusy: j.agentBusy,
		warn: func(msg string, args ...any) { j.logger.Warn(msg, args...) }}

	removedWorktree := map[string]bool{}
	sel.selectAll(ctx, func(c candidate) {
		if ctx.Err() != nil {
			return
		}
		rr := rep.Rules[c.rule]
		if rr == nil {
			rr = &RuleReport{}
			rep.Rules[c.rule] = rr
		}
		rr.Selected++
		if reason := g.allow(c.path); reason != "" {
			rr.Refused++
			j.logger.Warn("data janitor: refused candidate", "rule", c.rule, "path", c.path, "reason", reason)
			return
		}
		b, f, d := treeSize(c.path)
		if !j.s.DryRun {
			if err := withParent(j.s.DataRoot, c.path, j.remove); err != nil {
				rr.Failed++
				rep.Failed++
				rr.LastError = err.Error()
				j.logger.Debug("data janitor: remove failed", "rule", c.rule, "path", c.path, "err", err)
				return
			}
			if c.repo != "" {
				removedWorktree[c.repo] = true
			}
		}
		if !j.s.DryRun {
			pace.removed(ctx, f+d)
		}
		rr.Removed++
		rr.FreedBytes += b
		rr.FreedFiles += f
		rep.FreedBytes += b
		rep.FreedFiles += f
		rep.FreedDirs += d
		if len(rr.Examples) < maxPathsPerRule {
			rr.Examples = append(rr.Examples, c.path)
		}
	})

	if !j.s.DryRun {
		for repo := range removedWorktree {
			sel.prune[repo] = true
		}
		repos := make([]string, 0, len(sel.prune))
		for r := range sel.prune {
			repos = append(repos, r)
		}
		sort.Strings(repos)
		for _, repo := range repos {
			if err := j.git.Prune(ctx, repo); err != nil {
				j.logger.Debug("data janitor: worktree prune failed", "repo", repo, "err", err)
				continue
			}
			rep.PrunedRepos++
		}
		for rule, roots := range emptyDirRules {
			if ret := j.retention(rule); ret > 0 {
				rep.FreedDirs += int64(sel.removeEmptyDirs(roots(j.s), start.Add(-ret), g))
			}
		}
	}
	rep.FinishedAt = j.now()

	// Speak up at Info only when something happened (or would have, in
	// dry-run); a quiet pass every six hours is noise.
	level := slog.LevelDebug
	if rep.FreedFiles > 0 || rep.FreedDirs > 0 || rep.Failed > 0 || rep.PrunedRepos > 0 {
		level = slog.LevelInfo
	}
	j.logger.Log(ctx, level, "data janitor run complete", "trigger", trigger, "dry_run", rep.DryRun,
		"freed_bytes", rep.FreedBytes, "freed_files", rep.FreedFiles, "freed_dirs", rep.FreedDirs,
		"failed", rep.Failed, "pruned_repos", rep.PrunedRepos, "duration", rep.FinishedAt.Sub(start).Round(time.Millisecond))
	for rule, rr := range rep.Rules {
		if rr.Failed > 0 {
			j.logger.Warn("data janitor: removals failed", "rule", rule, "failed", rr.Failed, "selected", rr.Selected, "last_error", rr.LastError)
		}
	}

	j.mu.Lock()
	finished := rep.FinishedAt
	j.lastRunAt = &finished
	j.status.Runs++
	if !rep.DryRun {
		j.status.TotalFreedBytes += rep.FreedBytes
		j.status.TotalFreedFiles += rep.FreedFiles
	}
	r := rep
	j.status.LastRun = &r
	if trigger != TriggerSizeGuard {
		j.status.SizeGuard.Stuck = false
		j.status.SizeGuard.TopDirs = nil
	}
	j.mu.Unlock()

	j.measure()
	return rep
}

func (j *Janitor) retention(rule string) time.Duration {
	switch rule {
	case RuleTmp:
		return j.s.TmpRetention
	case RuleTranscripts:
		return j.s.TranscriptRetention
	case RuleLogs:
		return j.s.LogRetention
	case RuleCodex:
		return j.s.CodexSessionRetention
	}
	return 0
}

// Guard reasons, reported in GuardStatus.Reason.
const (
	reasonBytes = "bytes"
	reasonFiles = "files"
	reasonBoth  = "bytes+files"
)

func (j *Janitor) guardEnabled() bool { return j.s.SizeGuardPercent > 0 || j.s.SizeGuardFiles > 0 }

// guardReason names the limits u is over, or "" when it is under both. The
// bytes guard needs a known capacity; the file guard does not.
func (j *Janitor) guardReason(u Usage) string {
	byBytes := j.s.SizeGuardPercent > 0 && u.CapacityBytes > 0 && u.Percent >= float64(j.s.SizeGuardPercent)
	byFiles := j.s.SizeGuardFiles > 0 && u.FileGuard == "" && u.Files >= j.s.SizeGuardFiles
	switch {
	case byBytes && byFiles:
		return reasonBoth
	case byBytes:
		return reasonBytes
	case byFiles:
		return reasonFiles
	}
	return ""
}

// measure refreshes Status.Usage and the guard state, returning the usage.
func (j *Janitor) measure() (Usage, bool) {
	u, err := MeasureUsage(j.s.DataRoot, j.s.CapacityBytes, j.s.WalkMaxFiles, j.now())
	if err != nil {
		j.logger.Debug("data janitor: measuring data volume failed", "root", j.s.DataRoot, "err", err)
		return u, false
	}
	if j.s.SizeGuardFiles > 0 {
		u.FilesPercent = float64(u.Files) * percentScale / float64(j.s.SizeGuardFiles)
	}
	reason := j.guardReason(u)
	j.mu.Lock()
	j.status.Usage = &u
	j.status.SizeGuard.Tripped = reason != ""
	j.status.SizeGuard.Reason = reason
	if reason == "" || (reason != reasonFiles && reason != reasonBoth) {
		j.status.SizeGuard.Stuck = false
		j.status.SizeGuard.TopDirs = nil
	}
	j.status.SizeGuard.Message = guardStatusMessage(u, j.s.SizeGuardPercent, j.s.SizeGuardFiles, j.status.SizeGuard, j.status.LastRun)
	j.mu.Unlock()
	return u, true
}

// CheckSize measures /data and, when it is over a guard threshold (bytes or
// file count), runs the janitor immediately in emergency mode unless a run
// finished within the cooldown. It returns whether a run was started.
func (j *Janitor) CheckSize(ctx context.Context) bool {
	u, ok := j.measure()
	if !ok || !j.guardEnabled() {
		return false
	}
	reason := j.guardReason(u)
	if reason == "" {
		return false
	}
	now := j.now()
	j.mu.Lock()
	last := j.lastRunAt
	if last != nil && now.Sub(*last) < j.s.SizeGuardCooldown {
		j.mu.Unlock()
		return false
	}
	j.status.SizeGuard.LastTriggeredAt = &now
	j.mu.Unlock()
	j.logger.Warn("data janitor: size guard tripped, running now",
		"reason", reason, "percent", fmt.Sprintf("%.1f", u.Percent), "threshold", j.s.SizeGuardPercent,
		"files", u.Files, "threshold_files", j.s.SizeGuardFiles,
		"bytes", u.Bytes, "capacity_bytes", u.CapacityBytes)
	rep := j.run(ctx, TriggerSizeGuard, true)
	j.diagnoseGuard(ctx, u, rep)
	return true
}

func (j *Janitor) diagnoseGuard(ctx context.Context, u Usage, rep Report) {
	reason := j.guardReason(u)
	excess := u.Files - j.s.SizeGuardFiles
	freed := rep.FreedFiles
	if rep.DryRun {
		freed = 0
	}
	stuck := (reason == reasonFiles || reason == reasonBoth) && excess > 0 &&
		float64(freed) < float64(excess)/100
	var dirs []DirCount
	if stuck && ctx.Err() == nil {
		dirs = topDirs(j.s, u.Source == SourceCephFS)
	}
	j.mu.Lock()
	j.status.SizeGuard.Stuck = stuck && (j.status.SizeGuard.Reason == reasonFiles || j.status.SizeGuard.Reason == reasonBoth)
	if j.status.SizeGuard.Stuck {
		j.status.SizeGuard.TopDirs = dirs
	} else {
		j.status.SizeGuard.TopDirs = nil
	}
	if j.status.Usage != nil {
		j.status.SizeGuard.Message = guardStatusMessage(*j.status.Usage, j.s.SizeGuardPercent, j.s.SizeGuardFiles, j.status.SizeGuard, j.status.LastRun)
	}
	j.mu.Unlock()
}

// GuardMessage is the operator-facing warning for a tripped guard. Either
// threshold may be zero (that guard is off).
func GuardMessage(u Usage, thresholdPercent int, thresholdFiles int64) string {
	byBytes := thresholdPercent > 0 && u.CapacityBytes > 0 && u.Percent >= float64(thresholdPercent)
	byFiles := thresholdFiles > 0 && u.FileGuard == "" && u.Files >= thresholdFiles
	var parts []string
	if byBytes {
		parts = append(parts, fmt.Sprintf("/data is %.0f%% full (%s of %s), over the %d%% size guard",
			u.Percent, HumanBytes(u.Bytes), HumanBytes(u.CapacityBytes), thresholdPercent))
	}
	if byFiles {
		msg := fmt.Sprintf("/data holds %d files, over the %d-file guard", u.Files, thresholdFiles)
		if u.RelabelApplies {
			msg += "; every pod start relabels each file, so a large count can keep the hive from restarting"
		} else {
			msg += "; a large tree slows backups and scans"
		}
		parts = append(parts, msg)
	}
	return strings.Join(parts, "; ") + ". The data janitor ran with a shorter cache retention; check /api/status data_janitor.last_run for what it freed."
}

func guardStatusMessage(u Usage, thresholdPercent int, thresholdFiles int64, guard GuardStatus, last *Report) string {
	if !guard.Tripped {
		return ""
	}
	msg := GuardMessage(u, thresholdPercent, thresholdFiles)
	if !guard.Stuck || last == nil {
		return msg
	}
	freed := last.FreedFiles
	if last.DryRun {
		freed = 0
	}
	msg += fmt.Sprintf(" The janitor freed %d files and could not substantially lower the count; remaining files may be retained by rules or outside them.", freed)
	if last.Failed > 0 {
		msg += fmt.Sprintf(" %d selected paths could not be removed; see last_error under data_janitor.last_run.rules in /api/status.", last.Failed)
	}
	if len(guard.TopDirs) > 0 {
		msg += " Largest directories:"
		for i, dir := range guard.TopDirs {
			if i == 3 {
				break
			}
			rule := dir.Rule
			switch {
			case dir.Protected:
				rule = "protected"
			case rule == "":
				rule = "no rule"
			}
			bound := ""
			if dir.Partial {
				bound = "at least "
			}
			msg += fmt.Sprintf(" %s (%s%d, %s);", dir.Path, bound, dir.Files, rule)
		}
	}
	// When the biggest tree cannot be touched, no retention change will help;
	// name the two levers the operator actually has.
	if len(guard.TopDirs) > 0 && guard.TopDirs[0].Protected {
		msg += " The largest tree is protected from the janitor: reduce it (for example old sandbox workspaces) or raise data.janitor.size_guard_files."
	}
	return msg
}

// HumanBytes formats n with binary units.
func HumanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
