package dashboard

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/auditchain"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard/collect"
	"github.com/hivecommons/hive/pkg/github"
	"gopkg.in/natefinch/lumberjack.v2"
)

// auditLogPath is the production audit log location. It is a var (not a
// const) only so tests can redirect it away from the real /data/audit.jsonl
// (#8545), and it is read by background goroutines that outlive their own
// test — the stall-fallback sweep spawned by UpdateStatusIfFresh reads it
// through HasOnDiskLog after its test has returned. Every access therefore
// goes through auditLogFilePath/setAuditLogPathForTest, which guard it with
// auditLogPathMu: a bare read racing a later test's redirect is a data race
// under the shuffled -race suite (run 50892486875).
var auditLogPath = "/data/audit.jsonl"

var auditLogPathMu sync.RWMutex

// auditLogFilePath returns the current audit log path.
func auditLogFilePath() string {
	auditLogPathMu.RLock()
	defer auditLogPathMu.RUnlock()
	return auditLogPath
}

// setAuditLogPathForTest points the audit log at path and returns a func
// that restores the previous path.
func setAuditLogPathForTest(path string) func() {
	auditLogPathMu.Lock()
	prev := auditLogPath
	auditLogPath = path
	auditLogPathMu.Unlock()
	return func() {
		auditLogPathMu.Lock()
		auditLogPath = prev
		auditLogPathMu.Unlock()
	}
}

const (
	auditMaxSizeMB    = 5
	auditMaxBackups   = 3
	auditMaxAgeDays   = 90
	auditMaxEntries   = 200
	auditRingCap      = 500
	auditSummaryHours = 24
	// auditMaxTrackedActionUsers bounds the per-user last-action map so a
	// pathological stream of unique usernames cannot grow it without bound.
	// A real hive has a handful of users; this is purely defensive.
	auditMaxTrackedActionUsers = 500
)

// auditSensitiveActions is derived from the audit action vocabulary emitted by
// pkg/dashboard/api_*.go (config_* and approval decisions),
// pkg/dashboard/{api_auth,copilot_auth,claude_auth,backup_key,gateways}.go
// (auth/key/gateway changes), pkg/agentaudit/agentaudit.go (agent, token and
// lease actions, plus the relay_token_minted / relay_task_revoked credential
// boundaries of the contributor relay), pkg/github/write_surface*.go (write refusals and signed
// commit reauthorship), and pkg/convergence/publish/publisher.go (publication
// refusals), and pkg/scheduler/ioscan_enforce.go (classifier
// daily-quota exhaustion). Keep it explicit so the collapsed Audit Log risk chip changes
// only when a real audit action name is added or reclassified.
var auditSensitiveActions = map[string]bool{
	"agent_added":                             true,
	"agent_backend_changed":                   true,
	"agent_model_changed":                     true,
	"agent_removed":                           true,
	"agent_write_refused":                     true,
	"approval-bulk":                           true,
	"approval-resolve":                        true,
	"chat_config_applied":                     true,
	"chat_config_apply_failed":                true,
	"chat_config_declined":                    true,
	"chat_config_proposed":                    true,
	"chat_config_rejected":                    true,
	"chat_config_undo":                        true,
	"claude_auth_complete":                    true,
	"claude_auth_logout":                      true,
	"claude_auth_start":                       true,
	"claude_credential_rebridged":             true,
	"claude_token_missing":                    true,
	"config_admin_mcp_writes":                 true,
	"config_agent_cadences":                   true,
	"config_agent_channels":                   true,
	"config_agent_connections":                true,
	"config_agent_general":                    true,
	"config_agent_hooks":                      true,
	"config_agent_models":                     true,
	"config_agent_pipeline":                   true,
	"config_agent_prompt":                     true,
	"config_agent_restrictions":               true,
	"config_agent_stats":                      true,
	"config_agent_tools":                      true,
	"config_auto_merge":                       true,
	"config_chat_assist":                      true,
	"config_code_scanning":                    true,
	"config_compliance":                       true,
	"config_convergence":                      true,
	"config_decisions_delegate":               true,
	"config_tokens_source":                    true,
	"config_escalation":                       true,
	"config_github":                           true,
	"config_governor":                         true,
	"config_governor_advisory":                true,
	"config_governor_attribution":             true,
	"config_governor_backup_key":              true,
	"config_governor_bob_key":                 true,
	"config_governor_budget":                  true,
	"config_governor_cadence_scope":           true,
	"config_governor_features":                true,
	"config_governor_fleet_report":            true,
	"config_governor_gateway_delete":          true,
	"config_governor_gateway_upsert":          true,
	"config_governor_general_advanced":        true,
	"config_governor_health":                  true,
	"config_governor_hub":                     true,
	"config_governor_inference_auth":          true,
	"config_governor_labels":                  true,
	"config_governor_litellm":                 true,
	"config_governor_logging":                 true,
	"config_governor_notifications":           true,
	"config_governor_project_observability":   true,
	"config_governor_question_autoclose":      true,
	"config_governor_release_sentinel":        true,
	"config_governor_replan":                  true,
	"config_governor_repos":                   true,
	"config_governor_security":                true,
	"config_governor_sensing":                 true,
	"config_governor_threshold_scaling":       true,
	"config_governor_thresholds":              true,
	"config_governor_trajectory":              true,
	"config_governor_watchdog":                true,
	"config_governor_work_source":             true,
	"config_reference_repos":                  true,
	"config_remote_write_identity":            true,
	"config_repo_parent_autoclose":            true,
	"config_review":                           true,
	"config_review_feedback_rules":            true,
	"config_write_surface":                    true,
	"contributor-tier-changed":                true,
	"copilot_auth_logout":                     true,
	"copilot_auth_start":                      true,
	"copilot_token_missing":                   true,
	"design_approved":                         true,
	"finding_publication_refused":             true,
	"gh_auth_logout":                          true,
	"gh_auth_start":                           true,
	"github_link_refused":                     true,
	"github_link_revoked":                     true,
	"github_link_session":                     true,
	"github_token_rejected":                   true,
	"github_token_rotated":                    true,
	"governor_boost_started":                  true,
	"governor_boost_stopped":                  true,
	"ioscan_classifier_daily_quota_exhausted": true,
	"ioscan_fail_closed":                      true,
	"lease_stage_refused":                     true,
	"lease_stage_reset":                       true,
	"login_denied":                            true,
	"model_discovery_failed":                  true,
	"plan_approve":                            true,
	"plan_reject":                             true,
	"relay_task_revoked":                      true,
	"relay_token_minted":                      true,
	"run_stage_reset":                         true,
	"session_archived":                        true,
	"session_autostart":                       true,
	"session_closed":                          true,
	"session_created":                         true,
	"session_input":                           true,
	"session_publish":                         true,
	"session_renamed":                         true,
	"session_started":                         true,
	"session_upload":                          true,
	"signed_commit_reauthored":                true,
	"tool_approval":                           true,
	"user_session_login_adopted":              true,
}

type auditSummary struct {
	Histogram    []int       `json:"histogram"`
	Sensitive24h int         `json:"sensitive_24h"`
	Today        int         `json:"today"`
	Last         *AuditEntry `json:"last"`
}

// auditPseudoUsers are the audit User values that do NOT represent a real
// person acting in the dashboard: background/system writers ("system"),
// unauthenticated local access ("local"), and failed identity resolution
// ("unknown"). Entries by these must never count as user engagement.
var auditPseudoUsers = map[string]bool{
	"":        true,
	"system":  true,
	"local":   true,
	"unknown": true,
}

// AuditEntry moved to pkg/dashboard/collect with its consumers (the
// collectors); the alias keeps this package's write side (AuditLog) and every
// existing call site source-compatible, with an identical JSON contract.
type AuditEntry = collect.AuditEntry

type AuditLog struct {
	mu     sync.Mutex
	writer *lumberjack.Logger
	ring   []AuditEntry
	// lastAction maps a REAL username (never a pseudo-user; see
	// auditPseudoUsers) to the timestamp of their most recent audited action —
	// config saves, agent restarts, ACMM changes, logins, etc. It is the
	// cheap "did this person actually DO something" signal reported hub-ward
	// in the heartbeat, updated at write time rather than by scanning the log.
	// Rebuilt from the on-disk audit log at startup, and the hub keeps the
	// running maximum per user, so a spoke restart never regresses it there.
	//
	// Guarded by actMu, NOT mu: mu is held across the on-disk audit write
	// (and its lumberjack rotation) and the PR-throughput counters rewrite,
	// so on a slow /data volume a reader queued on mu can wait seconds. The
	// heartbeat's user_last_actions collector reads this map and must never
	// wait on disk I/O (#20300). actMu is a leaf lock: it may be taken while
	// holding mu, never the other way round.
	actMu      sync.Mutex
	lastAction map[string]time.Time
	// prCounters are the durable all-time PR throughput totals (opened /
	// merged / closed), bumped at write time in Log. prCountersPath is where
	// they persist; "" keeps them in memory only (no /data volume, tests).
	prCounters     PRThroughputCounters
	prCountersPath string
	// consolidatorCounters are the durable consolidator totals
	// (consolidator_counters.go, #25157); consolidatorCountersPath is where
	// they persist, "" keeps them in memory only.
	consolidatorCounters     ConsolidatorCounters
	consolidatorCountersPath string
	// consolidatorFlushPending is true while a debounced counters flush is
	// scheduled (guarded by mu). consolidatorWriteMu orders the flushes'
	// file writes; it is taken before mu, never while holding it.
	consolidatorFlushPending bool
	consolidatorWriteMu      sync.Mutex
	// Writer lease state (#13046, audit_writer_lease.go). logPath is the
	// canonical audit.jsonl; "" (bare struct literals, no /data) disables the
	// lease entirely and writer is used as-is.
	logPath       string
	writerID      string
	owner         bool
	leaseReleased bool
	stopLease     chan struct{}
	// onPRMerged holds the pr_merged observers. Each is called (outside the
	// lock, and recovering per observer) with every pr_merged entry the log
	// accepts — the first record of a PR's merge, the duplicates having been
	// dropped by notePRThroughput. Slot 0 is the legacy single observer the
	// merged ledger (merged_ledger.go) installs; AddPRMergedHook appends
	// further observers (the hook emitter, #25212) without displacing it.
	onPRMerged []func(AuditEntry)
	// onPRClosed holds the pr_closed observers, with the same slot-0
	// compatibility rule. The clanker resolution ledger counts a clanker PR
	// closed without merging from slot 0 (hivecommons/hive#20604).
	onPRClosed []func(AuditEntry)
	// chain is the head of the on-disk hash chain (#19439): the seq and
	// row_hash of the newest row written. Zero until the first chained row;
	// only advanced when a write succeeds. Meaningless when writer is nil.
	chain auditchain.Link
	// spilling is true when the lease holder encountered ENOSPC/EDQUOT on
	// the canonical audit log and temporarily switched to its spill file.
	// The lease is still held; on the next lease tick we attempt to switch
	// back and merge the spill.
	spilling bool
}

// SetPRMergedHook installs the pr_merged observer in slot 0, the position
// the merged ledger has always used; nil clears slot 0. Observers appended
// with AddPRMergedHook keep their places.
func (a *AuditLog) SetPRMergedHook(fn func(AuditEntry)) {
	a.mu.Lock()
	a.onPRMerged = replaceFirstPRHook(a.onPRMerged, fn)
	a.mu.Unlock()
}

// AddPRMergedHook appends a pr_merged observer. It never replaces the slot-0
// observer SetPRMergedHook owns, so the merged ledger and the hook emitter
// both see each accepted merge.
func (a *AuditLog) AddPRMergedHook(fn func(AuditEntry)) {
	if fn == nil {
		return
	}
	a.mu.Lock()
	a.onPRMerged = append(a.onPRMerged, fn)
	a.mu.Unlock()
}

// SetPRClosedHook installs the pr_closed observer in slot 0; nil clears it.
func (a *AuditLog) SetPRClosedHook(fn func(AuditEntry)) {
	a.mu.Lock()
	a.onPRClosed = replaceFirstPRHook(a.onPRClosed, fn)
	a.mu.Unlock()
}

// AddPRClosedHook appends a pr_closed observer alongside the slot-0 one.
func (a *AuditLog) AddPRClosedHook(fn func(AuditEntry)) {
	if fn == nil {
		return
	}
	a.mu.Lock()
	a.onPRClosed = append(a.onPRClosed, fn)
	a.mu.Unlock()
}

// replaceFirstPRHook keeps the legacy Set* contract on a hook slice: the
// observer occupies slot 0, replacing whatever was there, and nil removes
// slot 0 while leaving appended observers intact.
func replaceFirstPRHook(hooks []func(AuditEntry), fn func(AuditEntry)) []func(AuditEntry) {
	if len(hooks) == 0 {
		if fn == nil {
			return nil
		}
		return []func(AuditEntry){fn}
	}
	if fn == nil {
		return hooks[1:]
	}
	hooks[0] = fn
	return hooks
}

// firePRHooks calls every observer for one accepted terminal PR entry, with
// the lock released and a recover per observer: a hook that panics is logged
// and cannot stop the observers after it (notably the merged ledger, or the
// operator notice emitter).
func firePRHooks(action string, hooks []func(AuditEntry), entry AuditEntry) {
	for i, fn := range hooks {
		if fn == nil {
			continue
		}
		func() {
			defer func() {
				if r := recover(); r != nil {
					slog.Error("audit log: pr hook panicked",
						"action", action, "hook", i, "panic", r)
				}
			}()
			fn(entry)
		}()
	}
}

func newAuditLog() *AuditLog {
	a := &AuditLog{
		ring:       make([]AuditEntry, 0, auditRingCap),
		lastAction: make(map[string]time.Time),
	}

	dir := "/data"
	if _, err := os.Stat(dir); err == nil {
		logPath := auditLogFilePath()
		// initWriterLease must run before loadFromDisk: acquiring the lease
		// merges orphaned spill files into audit.jsonl, and loadFromDisk is
		// the only replay of that file into the in-memory ring.
		a.initWriterLease(logPath, auditWriterID())
		a.loadFromDisk()
		a.loadPRThroughputCounters(prThroughputCountersPath, logPath)
		a.loadConsolidatorCounters(consolidatorCountersPath, logPath)
		a.startChain(logPath)
		go a.runWriterLease(a.stopLease)
	}

	return a
}

func (a *AuditLog) loadFromDisk() {
	a.loadFromDiskPath(auditLogFilePath())
}

// parseAuditLine is the single accept-rule for a persisted audit line, shared
// by the boot-time replay and the spill merge: non-empty, valid JSON, and
// carrying a timestamp.
func parseAuditLine(line []byte) (AuditEntry, bool) {
	var entry AuditEntry
	if len(line) == 0 || json.Unmarshal(line, &entry) != nil || entry.Timestamp == "" {
		return AuditEntry{}, false
	}
	return entry, true
}

// isDiskPressureError reports whether err indicates a full disk or exceeded
// quota (ENOSPC/EDQUOT), matching the same strings the slog feed uses to
// classify data_disk_pressure (pkg/fleetreport/slogfeed/slogfeed.go).
func isDiskPressureError(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "no space left on device") || strings.Contains(s, "disk quota exceeded")
}

func (a *AuditLog) loadFromDiskPath(path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	lines := bytes.Split(data, []byte("\n"))
	for _, line := range lines {
		if entry, ok := parseAuditLine(bytes.TrimSpace(line)); ok {
			a.ring = append(a.ring, entry)
			a.noteUserAction(entry.User, entry.Timestamp)
		}
	}
	if len(a.ring) > auditRingCap {
		a.ring = a.ring[len(a.ring)-auditRingCap:]
	}
}

func (a *AuditLog) Log(user, action, detail, agent string) {
	a.LogRecord(user, action, detail, agent, "", 0)
}

// LogRecord is Log for a hive-mediated GitHub write (#9587): repo and target
// are stored as typed fields next to the detail string. Empty repo and zero
// target are omitted from the JSON, so a plain Log line is byte-identical to
// what it was before these fields existed.
func (a *AuditLog) LogRecord(user, action, detail, agent, repo string, target int) {
	a.logRecordAt(time.Now().UTC().Format(time.RFC3339), user, action, detail, agent, repo, target)
}

func (a *AuditLog) LogRecordAt(timestamp, user, action, detail, agent, repo string, target int) {
	if _, err := time.Parse(time.RFC3339, timestamp); err != nil {
		timestamp = time.Now().UTC().Format(time.RFC3339)
	}
	a.logRecordAt(timestamp, user, action, detail, agent, repo, target)
}

func (a *AuditLog) logRecordAt(timestamp, user, action, detail, agent, repo string, target int) {
	if user == "" {
		user = "system"
	}
	entry := AuditEntry{
		Timestamp: timestamp,
		User:      user,
		Action:    action,
		Detail:    detail,
		Agent:     agent,
		Repo:      repo,
		Target:    target,
	}

	a.mu.Lock()
	// A consolidator row repeating a counted event_key is the same event
	// re-decided (a later kick, or the first pass after a restart): drop it.
	if !a.noteConsolidator(entry) {
		a.mu.Unlock()
		return
	}
	if len(a.ring) >= auditRingCap {
		a.ring = a.ring[1:]
	}
	if prThroughputActions[entry.Action] && !a.notePRThroughput(entry) && prThroughputDedupedAction(entry.Action) {
		a.mu.Unlock()
		return
	}
	a.reopenSpillIfRemovedLocked()
	var data []byte
	chained := a.shouldChainLocked()
	if chained {
		data = a.chainEntryLocked(&entry)
	} else if a.writer != nil {
		var err error
		data, err = json.Marshal(entry)
		if err != nil {
			slog.Error("audit log marshal failed", "error", err)
		}
	}
	a.ring = append(a.ring, entry)
	a.noteUserAction(entry.User, entry.Timestamp)

	if data != nil {
		if _, err := a.writer.Write(append(data, '\n')); err != nil {
			if a.owner && !a.spilling && isDiskPressureError(err) {
				a.spilling = true
				a.switchWriterLocked(auditSpillPath(a.logPath, a.writerID), false)
				slog.Warn("audit log write failed with disk pressure; spilling to per-pod file", "error", err, "spill", a.writer.Filename)
				// Retry the write to the spill file (unchained).
				if _, err := a.writer.Write(append(data, '\n')); err != nil {
					slog.Error("audit log spill write failed", "error", err)
				}
			} else {
				slog.Error("audit log write failed", "error", err)
			}
		} else if chained && entry.RowHash != "" {
			a.chain = auditchain.Link{Seq: entry.Seq, Hash: entry.RowHash}
		}
	}
	onMerged := slices.Clone(a.onPRMerged)
	onClosed := slices.Clone(a.onPRClosed)
	a.mu.Unlock()
	if entry.Action == github.AuditActionPRClosed {
		firePRHooks(entry.Action, onClosed, entry)
	}
	if entry.Action == github.AuditActionPRMerged {
		firePRHooks(entry.Action, onMerged, entry)
	}
}

// noteUserAction records ts as user's most recent audited action, skipping
// pseudo-users and never moving a user's timestamp backwards (the on-disk
// replay in loadFromDisk feeds entries oldest-first, but ordering is not
// guaranteed across rotated files). It takes a.actMu itself, so callers may
// or may not hold a.mu.
func (a *AuditLog) noteUserAction(user, ts string) {
	if auditPseudoUsers[user] {
		return
	}
	t, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		return
	}
	a.actMu.Lock()
	defer a.actMu.Unlock()
	// Lazy init: several tests (and any future caller) construct AuditLog as a
	// bare struct literal rather than through newAuditLog.
	if a.lastAction == nil {
		a.lastAction = make(map[string]time.Time)
	}
	prev, known := a.lastAction[user]
	if !known && len(a.lastAction) >= auditMaxTrackedActionUsers {
		return
	}
	if !known || t.After(prev) {
		a.lastAction[user] = t
	}
}

// LastUserActions returns a copy of the per-user last-audited-action
// timestamps as RFC3339 strings, keyed by username. Non-secret by
// construction: bare usernames and timestamps only — no entry details, no
// tokens. It rides the heartbeat so the hub can tell users who DO things
// apart from users who merely leave a tab open.
//
// It takes only a.actMu, never a.mu, so a concurrent audit write blocked on a
// slow disk cannot stall the heartbeat collect (#20300).
func (a *AuditLog) LastUserActions() map[string]string {
	a.actMu.Lock()
	defer a.actMu.Unlock()
	out := make(map[string]string, len(a.lastAction))
	for user, t := range a.lastAction {
		out[user] = t.UTC().Format(time.RFC3339)
	}
	return out
}

// OutputActionsSince reads the on-disk audit log (auditLogPath) and returns
// every entry whose Action is in `actions` and whose timestamp is at or after
// `since`. It reads the FILES, not the in-memory ring, because the ring is
// capped at auditRingCap (500) and reset on restart — cost-attribution activity
// needs the full audit window across busy hives. Lumberjack rotated backups
// adjacent to filePath are included, including compressed ".gz" backups.
// Malformed lines and unparseable timestamps are skipped. A missing current file
// returns an empty slice (clean first-boot).
//
// filePath is a parameter (defaulting to auditLogPath when "") so tests can
// point it at a fixture without touching /data.
func (a *AuditLog) OutputActionsSince(since time.Time, actions map[string]bool, filePath string) []AuditEntry {
	match := func(action string) bool { return len(actions) == 0 || actions[action] }
	return a.actionsSince(since, match, nil, filePath)
}

// ActionsWithPrefixSince is OutputActionsSince for a whole FAMILY of actions
// named by prefix — the watchdog's `watchdog-*` entries (#7254) — rather than
// an enumerated set. Same sources (current file plus rotated/compressed
// backups), same ordering (oldest first), same tolerance of malformed lines.
//
// The prefix doubles as a byte-level pre-filter: a line that does not contain
// the serialized `"action":"<prefix>` fragment cannot decode to a matching
// entry, so it is skipped without a JSON decode. On the hive this was built
// against, that is the difference between decoding 28,775 entries to find 0
// and decoding 0 — every line in the file was written by this package's own
// json.Marshal, whose field order and spacing are fixed, so the fragment is
// exact rather than heuristic. A line that somehow lacks it but still names a
// matching action would only ever have come from a hand-edited file.
func (a *AuditLog) ActionsWithPrefixSince(since time.Time, prefix, filePath string) []AuditEntry {
	match := func(action string) bool { return strings.HasPrefix(action, prefix) }
	var hint []byte
	if prefix != "" {
		hint = []byte(`"action":"` + prefix)
	}
	return a.actionsSince(since, match, hint, filePath)
}

// actionsSince is the shared file scanner behind OutputActionsSince and
// ActionsWithPrefixSince. match decides per action name; lineHint, when
// non-empty, lets a line be dropped before decoding when it cannot contain a
// match (callers that pass it must guarantee every matching line contains it).
func (a *AuditLog) actionsSince(since time.Time, match func(action string) bool, lineHint []byte, filePath string) []AuditEntry {
	if filePath == "" {
		filePath = auditLogFilePath()
	}
	var out []AuditEntry
	for _, path := range auditLogFiles(filePath) {
		data, err := readAuditLogFile(path)
		if err != nil {
			continue
		}
		for _, line := range bytes.Split(data, []byte("\n")) {
			line = bytes.TrimSpace(line)
			if len(line) == 0 {
				continue
			}
			if len(lineHint) > 0 && !bytes.Contains(line, lineHint) {
				continue
			}
			var e AuditEntry
			if json.Unmarshal(line, &e) != nil || e.Timestamp == "" {
				continue
			}
			if !match(e.Action) {
				continue
			}
			t, perr := time.Parse(time.RFC3339, e.Timestamp)
			if perr != nil || t.Before(since) {
				continue
			}
			out = append(out, e)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Timestamp < out[j].Timestamp })
	return out
}

// RecentWithPrefixSince is the in-memory counterpart of ActionsWithPrefixSince:
// matching entries from the ring, oldest first. It exists for a hive with no
// /data volume (local runs, tests), where nothing is ever written to disk and
// the ring is the only record. It is a fallback, not an alternative — the ring
// holds auditRingCap entries and is emptied by a restart, so on a real hive the
// file is the source of truth and callers must prefer it.
func (a *AuditLog) RecentWithPrefixSince(since time.Time, prefix string) []AuditEntry {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []AuditEntry
	for _, e := range a.ring {
		if !strings.HasPrefix(e.Action, prefix) {
			continue
		}
		t, err := time.Parse(time.RFC3339, e.Timestamp)
		if err != nil || t.Before(since) {
			continue
		}
		out = append(out, e)
	}
	return out
}

// HasOnDiskLog reports whether any audit file exists at filePath ("" → the
// production path) — the test that decides whether a reader may trust the
// files or must fall back to the ring.
func (a *AuditLog) HasOnDiskLog(filePath string) bool {
	if filePath == "" {
		filePath = auditLogFilePath()
	}
	return len(auditLogFiles(filePath)) > 0
}

func auditLogFiles(filePath string) []string {
	dir := filepath.Dir(filePath)
	base := filepath.Base(filePath)
	ext := filepath.Ext(base)
	prefix := strings.TrimSuffix(base, ext)
	patterns := []string{
		filePath,
		filePath + ".*",
		filepath.Join(dir, prefix+"-*"+ext),
		filepath.Join(dir, prefix+"-*"+ext+".gz"),
	}
	seen := map[string]bool{}
	files := make([]string, 0, len(patterns))
	for _, pattern := range patterns {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			continue
		}
		for _, p := range matches {
			if seen[p] {
				continue
			}
			seen[p] = true
			files = append(files, p)
		}
	}
	sort.Strings(files)
	return files
}

// maxAuditFileReadBytes caps how many decompressed bytes readAuditLogFile will
// load from a single audit file. Lumberjack rotates at auditMaxSizeMB (5MB), so
// a legitimate file — compressed or not — decompresses to roughly that size.
// Without a cap, a crafted or corrupted ".gz" in /data (a gzip bomb: a few KB
// expanding to many GB) would let io.ReadAll exhaust dashboard memory. 64MB is
// >10x the rotation size, so no legitimate file is ever truncated; a truncated
// trailing line simply fails json.Unmarshal and is skipped by the caller.
const maxAuditFileReadBytes = 64 << 20

func readAuditLogFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var r io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		gz, err := gzip.NewReader(f)
		if err != nil {
			return nil, err
		}
		defer func() { _ = gz.Close() }()
		r = gz
	}
	return io.ReadAll(io.LimitReader(r, maxAuditFileReadBytes))
}

func (a *AuditLog) Recent(n int) []AuditEntry {
	a.mu.Lock()
	defer a.mu.Unlock()

	if n <= 0 || n > len(a.ring) {
		n = len(a.ring)
	}
	start := len(a.ring) - n
	result := make([]AuditEntry, n)
	copy(result, a.ring[start:])
	// reverse so newest first
	for i, j := 0, len(result)-1; i < j; i, j = i+1, j-1 {
		result[i], result[j] = result[j], result[i]
	}
	return result
}

func auditLogSummary(entries []AuditEntry, now time.Time) auditSummary {
	now = now.UTC()
	currentHour := now.Truncate(time.Hour)
	histogramStart := currentHour.Add(-(auditSummaryHours - 1) * time.Hour)
	histogramEnd := currentHour.Add(time.Hour)
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	sensitiveStart := now.Add(-auditSummaryHours * time.Hour)
	summary := auditSummary{
		Histogram: make([]int, auditSummaryHours),
	}
	var latest time.Time
	for i := range entries {
		entry := entries[i]
		ts, err := time.Parse(time.RFC3339, entry.Timestamp)
		if err != nil {
			continue
		}
		ts = ts.UTC()
		if summary.Last == nil || ts.After(latest) {
			last := entry
			summary.Last = &last
			latest = ts
		}
		if !ts.Before(todayStart) && !ts.After(now) {
			summary.Today++
		}
		if !ts.Before(sensitiveStart) && !ts.After(now) && auditEntryIsSensitive(entry) {
			summary.Sensitive24h++
		}
		if ts.Before(histogramStart) || !ts.Before(histogramEnd) {
			continue
		}
		bucket := int(ts.Truncate(time.Hour).Sub(histogramStart) / time.Hour)
		if bucket >= 0 && bucket < len(summary.Histogram) {
			summary.Histogram[bucket]++
		}
	}
	return summary
}

func auditEntryIsSensitive(entry AuditEntry) bool {
	return auditSensitiveActions[entry.Action]
}

func auditEntryInWindow(entry AuditEntry, since, until time.Time) bool {
	ts, err := time.Parse(time.RFC3339, entry.Timestamp)
	if err != nil {
		return false
	}
	ts = ts.UTC()
	return !ts.Before(since) && !ts.After(until)
}

func auditMarkSensitiveEntries(entries []AuditEntry) {
	for i := range entries {
		entries[i].Sensitive = auditEntryIsSensitive(entries[i])
	}
}

func auditSensitiveWindowEntries(entries []AuditEntry, now time.Time) []AuditEntry {
	now = now.UTC()
	since := now.Add(-auditSummaryHours * time.Hour)
	filtered := make([]AuditEntry, 0)
	for i := range entries {
		if !auditEntryIsSensitive(entries[i]) || !auditEntryInWindow(entries[i], since, now) {
			continue
		}
		entry := entries[i]
		entry.Sensitive = true
		filtered = append(filtered, entry)
	}
	return filtered
}

func auditRequestSensitiveOnly(r *http.Request) bool {
	v := strings.TrimSpace(strings.ToLower(r.URL.Query().Get("sensitive")))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

// auditRequestContributor returns the ?contributor=<login> filter, or "" when
// the request does not narrow the page to one contributor.
func auditRequestContributor(r *http.Request) string {
	return strings.TrimSpace(r.URL.Query().Get("contributor"))
}

// auditContributorEntries keeps the entries whose user is login (GitHub logins
// are case-insensitive), newest first as given, capped at limit.
func auditContributorEntries(entries []AuditEntry, login string, limit int) []AuditEntry {
	filtered := make([]AuditEntry, 0)
	for i := range entries {
		if !strings.EqualFold(entries[i].User, login) {
			continue
		}
		filtered = append(filtered, entries[i])
		if len(filtered) >= limit {
			break
		}
	}
	return filtered
}

func (s *Server) handleAuditLog(w http.ResponseWriter, r *http.Request) {
	role := r.Header.Get("X-Hive-Role")
	if !config.RoleAtLeast(role, config.RoleReadWrite) {
		http.Error(w, "insufficient access", http.StatusForbidden)
		return
	}
	entries := s.audit.Recent(auditMaxEntries)
	summaryEntries := s.audit.Recent(0)
	// Cosmetic: attach display names for opaque OIDC actor keys. Recent()
	// returns copies, so the ring itself is never mutated.
	for i := range entries {
		if dn := s.authorizedDisplayName(entries[i].User); dn != "" && dn != entries[i].User {
			entries[i].UserName = dn
		}
	}
	for i := range summaryEntries {
		if dn := s.authorizedDisplayName(summaryEntries[i].User); dn != "" && dn != summaryEntries[i].User {
			summaryEntries[i].UserName = dn
		}
	}
	now := time.Now()
	summary := auditLogSummary(summaryEntries, now)
	contributor := auditRequestContributor(r)
	query, err := parseAuditQuery(r, now)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if query.active() {
		// repo, number, action or since: scan every retained audit file and
		// filter before the cap (audit_query.go). contributor and sensitive
		// apply on the same pass.
		filtered, matched, scanned := s.filteredAuditEntries(query, contributor, auditRequestSensitiveOnly(r), now)
		if summary.Last != nil {
			summary.Last.Sensitive = auditEntryIsSensitive(*summary.Last)
		}
		jsonResponse(w, map[string]any{
			"entries":                filtered,
			"matched":                matched,
			"truncated":              matched > len(filtered),
			"scanned":                scanned,
			"histogram":              summary.Histogram,
			"sensitive_24h":          summary.Sensitive24h,
			"sensitive_window_hours": auditSummaryHours,
			"today":                  summary.Today,
			"last":                   summary.Last,
		})
		return
	}
	switch {
	case auditRequestSensitiveOnly(r):
		entries = auditSensitiveWindowEntries(summaryEntries, now)
	case contributor != "":
		// Scan the whole ring, like ?sensitive=1, so a contributor's rows
		// older than the default 200-row page can still be found.
		entries = append([]AuditEntry(nil), summaryEntries...)
		auditMarkSensitiveEntries(entries)
	default:
		auditMarkSensitiveEntries(entries)
	}
	if contributor != "" {
		entries = auditContributorEntries(entries, contributor, auditMaxEntries)
	}
	if summary.Last != nil {
		summary.Last.Sensitive = auditEntryIsSensitive(*summary.Last)
	}
	jsonResponse(w, map[string]any{
		"entries":                entries,
		"histogram":              summary.Histogram,
		"sensitive_24h":          summary.Sensitive24h,
		"sensitive_window_hours": auditSummaryHours,
		"today":                  summary.Today,
		"last":                   summary.Last,
	})
}

// requestUser resolves the acting user behind an authenticated dashboard
// request — the X-Hive-User header set by the auth proxy, or "local" for an
// unproxied deployment. Shared by the audit log and the pause-provenance
// path (#4041) so "who did this" is answered identically everywhere.
func requestUser(r *http.Request) string {
	user := r.Header.Get("X-Hive-User")
	if user == "" {
		user = "local"
	}
	return user
}

func (s *Server) auditFromRequest(r *http.Request, action, detail, agent string) {
	s.audit.Log(requestUser(r), action, detail, agent)
}

// AuditLog records an audit event from non-HTTP contexts (governor eval,
// config watcher, startup, login detector).
func (s *Server) AuditLog(user, action, detail, agent string) {
	s.audit.Log(user, action, detail, agent)
}

// ReleaseAuditWriter hands the shared audit.jsonl to the replacement pod at
// shutdown (#13046); see AuditLog.ReleaseWriterLease.
func (s *Server) ReleaseAuditWriter() {
	if s == nil {
		return
	}
	s.audit.ReleaseWriterLease()
}

// AuditLogRecord records a hive-mediated GitHub write with its typed repo and
// target (#9587). See AuditLog.LogRecord.
func (s *Server) AuditLogRecord(user, action, detail, agent, repo string, target int) {
	s.audit.LogRecord(user, action, detail, agent, repo, target)
}

// AuditLogRecordAt records an observed forge event at the forge's terminal
// timestamp instead of the poll time.
func (s *Server) AuditLogRecordAt(timestamp, user, action, detail, agent, repo string, target int) {
	s.audit.LogRecordAt(timestamp, user, action, detail, agent, repo, target)
}

// GetAudit returns the underlying AuditLog for use by background goroutines.
func (s *Server) GetAudit() *AuditLog {
	return s.audit
}

// UserLastActions exposes the audit log's per-user last-action timestamps for
// the heartbeat sender (see AuditLog.LastUserActions for the contract).
func (s *Server) UserLastActions() map[string]string {
	return s.audit.LastUserActions()
}

func auditDetail(kv ...string) string {
	if len(kv) == 0 {
		return ""
	}
	parts := ""
	for i := 0; i+1 < len(kv); i += 2 {
		if parts != "" {
			parts += ", "
		}
		parts += fmt.Sprintf("%s=%s", kv[i], kv[i+1])
	}
	return parts
}
