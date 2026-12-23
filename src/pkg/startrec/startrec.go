// Package startrec records each start of the hive process and how the
// previous run ended, and keeps the Go runtime's crash trace of each start
// (hivecommons/hive#11945). An operator with no shell on the host reads both
// through the admin MCP's log_read tool as the sources "starts" and "crash".
//
// The files live in the output log directory (crux/logread.OutputDir), which
// the container start-up script keeps owned by the hive's own user with mode
// 0700, so agent users cannot read them; every file is created 0600.
//
//   - start-<id>.json is one start's record: its identifier, start time, when
//     it was last seen alive (rewritten by Heartbeat about every 30 seconds,
//     with the last memory and out-of-memory reading) and, once Close ran, how
//     it ended. Each start writes only its own file, so two hive processes
//     that share the directory during a rolling upgrade cannot overwrite each
//     other's record (hivecommons/hive#24215).
//   - starts.log holds one line per start (the newest MaxStartLines lines),
//     each carrying the verdict on the run before it: the newest other start's
//     record as that run left it, or the newest start still alive when one
//     is (hivecommons/hive#24355). When that run was still alive (a rolling
//     upgrade's overlap), the line reads overlapping and a second line
//     follows once it closes or its heartbeat goes stale. Any other record
//     that has closed or gone stale without a verdict (its judging start
//     died first) gets a line of its own after the start's line.
//   - crash-<start time>.log is one file per start that the Go runtime writes
//     an unrecovered panic or fatal runtime error into (debug.SetCrashOutput).
//
// A process killed by SIGKILL or the out-of-memory killer runs no code on the
// way out: it leaves no trace, and its start reads not-closed.
package startrec

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux/logread"
)

const (
	// VerdictClean: the previous run finished shutting down.
	VerdictClean = "clean"
	// VerdictNotClosed: the previous run stopped without finishing shutdown,
	// for any reason (SIGKILL, out-of-memory kill, crash, a fatal start-up
	// exit, power loss).
	VerdictNotClosed = "not-closed"
	// VerdictSelfUpgradeFailed: the previous run exited after a failed
	// self-upgrade.
	VerdictSelfUpgradeFailed = "self-upgrade-failed"
	// VerdictUnknown: there is no record of a previous run.
	VerdictUnknown = "unknown"
	// VerdictOverlapping: the previous run was still alive when this start
	// began (its heartbeat was fresh and it had not closed), as during a
	// rolling upgrade that starts the new process before stopping the old
	// one. The start settles it later with a second starts.log line once that
	// run closes or its heartbeat goes stale.
	VerdictOverlapping = "overlapping"

	// HeartbeatInterval is how often a running start refreshes its
	// last-seen-alive time and memory reading.
	HeartbeatInterval = 30 * time.Second

	// StaleAfter is how old a record's last-seen-alive time may be for its
	// run to count as still alive: two heartbeats and some slack.
	StaleAfter = 2*HeartbeatInterval + 10*time.Second

	// LogKey is the attribute that ties a hive log line to its start.
	LogKey = "start"

	// StatePrefix and StateSuffix frame each start's record file name:
	// start-<id>.json (StateFileName).
	StatePrefix = "start-"
	StateSuffix = ".json"
	// LegacyStateFilename is the single shared record that builds before
	// hivecommons/hive#24215 wrote. Begin still reads it as a previous run
	// and then removes it.
	LegacyStateFilename = "start-current.json"
	// StartsFilename holds one line per start: the starts source.
	StartsFilename = logread.SourceStarts + ".log"

	// MaxStartLines bounds starts.log.
	MaxStartLines = 200
	// MaxCrashTraces is how many crash files are kept, the running start's
	// file included.
	MaxCrashTraces = 10
	// MaxCrashBytes bounds each kept crash trace.
	MaxCrashBytes = 1 << 20

	// LimitUnlimited and LimitUnknown are MemoryReading.Limit values.
	LimitUnlimited = "unlimited"
	LimitUnknown   = "unknown"

	idBytes  = 4
	fileMode = 0o600
	dirMode  = 0o700
	// maxStartsFileBytes bounds what Begin reads back of starts.log.
	maxStartsFileBytes = 4 << 20
	// maxHeaderBytes bounds what is read to find a crash file's first line.
	maxHeaderBytes = 4 << 10
)

// MemoryReading is one memory and out-of-memory reading of the hive's
// container. Field names avoid the words the admin MCP masks.
type MemoryReading struct {
	ReadAt    string `json:"read_at,omitempty"`
	UsedBytes int64  `json:"used_bytes,omitempty"`
	// Limit is LimitUnlimited, LimitUnknown or a set limit such as
	// "2048 MiB"; LimitBytes repeats a set limit in bytes.
	Limit      string `json:"limit"`
	LimitBytes int64  `json:"limit_bytes,omitempty"`
	// OOMKills is the container's out-of-memory kill count; nil when the
	// container's memory controller does not report one.
	OOMKills *int64 `json:"oom_kills,omitempty"`
}

// state is one start's record file.
type state struct {
	Start         string         `json:"start"`
	PID           int            `json:"pid"`
	StartedAt     string         `json:"started_at"`
	LastSeenAlive string         `json:"last_seen_alive"`
	Ended         string         `json:"ended,omitempty"`
	EndedAt       string         `json:"ended_at,omitempty"`
	CrashFile     string         `json:"crash_file,omitempty"`
	Memory        *MemoryReading `json:"memory,omitempty"`
}

// Previous is what a start records about the run before it.
type Previous struct {
	Verdict       string         `json:"verdict"`
	Start         string         `json:"start,omitempty"`
	StartedAt     string         `json:"started_at,omitempty"`
	LastSeenAlive string         `json:"last_seen_alive,omitempty"`
	EndedAt       string         `json:"ended_at,omitempty"`
	Memory        *MemoryReading `json:"memory,omitempty"`
	// CrashTrace is set when that run left a crash trace (source crash).
	CrashTrace bool `json:"crash_trace,omitempty"`
	// Overlapped is set when that run was still alive as this start began;
	// Verdict is then overlapping, or how it ended once settled.
	Overlapped bool `json:"overlapped,omitempty"`
}

// Record is one line of starts.log. Time and level come first, in the shape
// of the hive's own slog JSON lines, so log_read can filter on them.
type Record struct {
	Time      string   `json:"time"`
	Level     string   `json:"level"`
	Msg       string   `json:"msg"`
	Start     string   `json:"start"`
	PID       int      `json:"pid"`
	StartedAt string   `json:"started_at"`
	Previous  Previous `json:"previous"`
}

// Options carries what Begin needs. Dir and ID are required.
type Options struct {
	// Dir is the output log directory.
	Dir string
	// ID is this start's short identifier (NewID).
	ID string
	// PID defaults to os.Getpid().
	PID int
	// Now defaults to time.Now.
	Now func() time.Time
	// Memory takes a memory and out-of-memory reading; nil, or a false
	// second result, records none.
	Memory func() (MemoryReading, bool)
	// SetCrashOutput installs the crash file; nil uses debug.SetCrashOutput.
	SetCrashOutput func(f *os.File) error
	// Logger, when set, receives Heartbeat's persist failures: the first
	// failing beat is logged at Warn and its recovery at Info, so a start
	// record that stops persisting (disk full, permissions, a vanished output
	// directory) never goes silent while LastSeenAlive goes stale
	// (hivecommons/hive#26098). nil logs nothing.
	Logger *slog.Logger
}

// Recorder is the running start's record. Its methods are safe for
// concurrent use and do nothing on a nil Recorder.
type Recorder struct {
	opts Options

	mu       sync.Mutex
	st       state
	closed   bool
	previous Previous
	// pending is the record file of an overlapping previous run whose end is
	// not yet known; Heartbeat and Close settle it.
	pending  string
	crashErr error
	// persistFailing is whether the last Heartbeat persist failed, so a
	// persist failure is logged as it begins and as it ends, never per beat
	// (hivecommons/hive#26098). The caller of Heartbeat holds r.mu.
	persistFailing bool

	beatOnce sync.Once
	stopOnce sync.Once
	stop     chan struct{}
	done     chan struct{}
}

// NewID returns a start identifier of 8 hex characters.
func NewID() string {
	b := make([]byte, idBytes)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%08x", uint32(time.Now().UnixNano())) // #nosec G115 -- fallback start id when crypto/rand fails; keeping the low 32 bits of the clock is the intended truncation
	}
	return hex.EncodeToString(b)
}

// Begin records a new start in opts.Dir: it judges how the previous run
// ended, keeps that run's crash trace, points the Go runtime's crash output
// at a new file for this start, writes this start's record and appends its
// line to starts.log. Only the process that becomes the running hive may call
// it (after the singleton lock). A crash output that cannot be set up is not
// fatal; CrashOutputErr reports it.
func Begin(opts Options) (*Recorder, error) {
	if strings.TrimSpace(opts.Dir) == "" || strings.TrimSpace(opts.ID) == "" {
		return nil, errors.New("start record needs a directory and an identifier")
	}
	if strings.ContainsAny(opts.ID, `/\`) || strings.Contains(opts.ID, "..") {
		return nil, fmt.Errorf("start identifier %q is not a plain name", opts.ID)
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.PID == 0 {
		opts.PID = os.Getpid()
	}
	if opts.SetCrashOutput == nil {
		opts.SetCrashOutput = func(f *os.File) error { return debug.SetCrashOutput(f, debug.CrashOptions{}) }
	}
	if err := os.MkdirAll(opts.Dir, dirMode); err != nil {
		return nil, err
	}
	_ = os.Chmod(opts.Dir, dirMode)

	r := &Recorder{opts: opts}
	now := r.now()
	others := readOtherStates(opts.Dir, opts.ID)
	prevState, havePrev := previousRun(others, now)
	prevTrace := keepCrashTraces(opts.Dir, prevState.CrashFile)
	r.previous = judge(prevState.state, havePrev, prevTrace, now)
	if r.previous.Verdict == VerdictOverlapping {
		r.pending = prevState.file
	}
	unjudged := r.judgeOthers(others, prevState.file, now)
	pruneStates(opts.Dir, others, r.pending, now)

	r.st = state{
		Start:         opts.ID,
		PID:           opts.PID,
		StartedAt:     stamp(now),
		LastSeenAlive: stamp(now),
	}
	r.st.CrashFile, r.crashErr = openCrashOutput(opts, now)
	r.st.Memory = r.reading(now)
	if err := writeState(opts.Dir, r.st); err != nil {
		return nil, err
	}
	if err := appendStart(opts.Dir, r.record(now, r.previous, "")); err != nil {
		return r, err
	}
	for _, p := range unjudged {
		if err := appendStart(opts.Dir, r.recordOther(now, p)); err != nil {
			return r, err
		}
	}
	return r, nil
}

// judgeOthers judges every other record that has closed or gone stale but is
// not the previous run's (file): a start that died before it judged or
// settled them leaves them behind, and Begin prunes them, so this is their
// only verdict (hivecommons/hive#24355). Newest first.
func (r *Recorder) judgeOthers(others []storedState, file string, now time.Time) []Previous {
	var rest []storedState
	for _, s := range others {
		if s.file != file && !isLive(s, now) {
			rest = append(rest, s)
		}
	}
	sort.SliceStable(rest, func(i, j int) bool { return startedAt(rest[i]).After(startedAt(rest[j])) })
	out := make([]Previous, 0, len(rest))
	for _, s := range rest {
		trace := s.CrashFile != "" && hasTrace(filepath.Join(r.opts.Dir, s.CrashFile))
		out = append(out, judge(s.state, true, trace, now))
	}
	return out
}

// settle looks again at an overlapping previous run. Once that run has
// closed its record, or its heartbeat has gone stale without a close, the
// verdict is replaced and a second starts.log line records it. The caller
// holds r.mu.
func (r *Recorder) settle(now time.Time) error {
	if r.pending == "" {
		return nil
	}
	path := filepath.Join(r.opts.Dir, r.pending)
	prev, ok := readStateFile(path)
	if !ok {
		// Its record is gone (pruned by a later start): nothing to settle.
		r.pending = ""
		return nil
	}
	if prev.Ended == "" && fresh(prev.LastSeenAlive, now) {
		return nil
	}
	trace := prev.CrashFile != "" && hasTrace(filepath.Join(r.opts.Dir, prev.CrashFile))
	p := judge(prev, true, trace, now)
	p.Overlapped = true
	r.previous = p
	r.pending = ""
	_ = os.Remove(path)
	return appendStart(r.opts.Dir, r.record(now, p, " (it was still running when this start began)"))
}

func (r *Recorder) now() time.Time { return r.opts.Now().UTC() }

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// ID is this start's identifier.
func (r *Recorder) ID() string {
	if r == nil {
		return ""
	}
	return r.opts.ID
}

// Previous is what this start recorded about the run before it.
func (r *Recorder) Previous() Previous {
	if r == nil {
		return Previous{Verdict: VerdictUnknown}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.previous
}

// CrashOutputErr is why the crash output could not be set up, or nil.
func (r *Recorder) CrashOutputErr() error {
	if r == nil {
		return nil
	}
	return r.crashErr
}

// Heartbeat refreshes the last-seen-alive time and the memory reading, and
// settles an overlapping previous run that has since closed or gone stale.
// It does nothing once the record is closed. A persist failure is reported to
// opts.Logger as it begins and as it ends, never per beat.
func (r *Recorder) Heartbeat() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	now := r.now()
	r.st.LastSeenAlive = stamp(now)
	if m := r.reading(now); m != nil {
		r.st.Memory = m
	}
	err := errors.Join(writeState(r.opts.Dir, r.st), r.settle(now))
	r.reportPersist(err)
	return err
}

// reportPersist logs a persist failure's beginning and end. The heartbeat
// loop discards Heartbeat's error, so without this a start record that stops
// persisting fails silently: LastSeenAlive goes stale, an overlapping
// previous run is never settled and the next start's verdict on this run is
// wrong (hivecommons/hive#26098). The caller holds r.mu.
func (r *Recorder) reportPersist(err error) {
	if r.opts.Logger == nil {
		return
	}
	switch {
	case err != nil && !r.persistFailing:
		r.persistFailing = true
		r.opts.Logger.Warn("start record heartbeat failing; last-seen-alive is going stale and the next start cannot say how this run ended", "error", err)
	case err == nil && r.persistFailing:
		r.persistFailing = false
		r.opts.Logger.Info("start record heartbeat recovered; last-seen-alive is fresh again")
	}
}

// StartHeartbeat calls Heartbeat every interval until Close. Calls after the
// first do nothing. Persist failures the loop would otherwise discard are
// reported through opts.Logger (see reportPersist).
func (r *Recorder) StartHeartbeat(interval time.Duration) {
	if r == nil || interval <= 0 {
		return
	}
	r.beatOnce.Do(func() {
		r.mu.Lock()
		if r.closed {
			r.mu.Unlock()
			return
		}
		r.stop, r.done = make(chan struct{}), make(chan struct{})
		stop, done := r.stop, r.done
		r.mu.Unlock()
		go func() {
			defer close(done)
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				select {
				case <-stop:
					return
				case <-ticker.C:
					_ = r.Heartbeat()
				}
			}
		}()
	})
}

func (r *Recorder) stopHeartbeat() {
	r.stopOnce.Do(func() {
		r.mu.Lock()
		stop, done := r.stop, r.done
		r.mu.Unlock()
		if stop != nil {
			close(stop)
			<-done
		}
	})
}

// Close records how this run ended: VerdictSelfUpgradeFailed for an exit
// after a failed self-upgrade, otherwise VerdictClean. The first call wins.
func (r *Recorder) Close(verdict string) error {
	if r == nil {
		return nil
	}
	r.stopHeartbeat()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	r.closed = true
	if verdict != VerdictSelfUpgradeFailed {
		verdict = VerdictClean
	}
	now := r.now()
	r.st.LastSeenAlive = stamp(now)
	r.st.Ended, r.st.EndedAt = verdict, stamp(now)
	if m := r.reading(now); m != nil {
		r.st.Memory = m
	}
	settleErr := r.settle(now)
	return errors.Join(writeState(r.opts.Dir, r.st), settleErr)
}

func (r *Recorder) reading(now time.Time) *MemoryReading {
	if r.opts.Memory == nil {
		return nil
	}
	m, ok := r.opts.Memory()
	if !ok {
		return nil
	}
	m.ReadAt = stamp(now)
	if m.Limit == "" {
		m.Limit = LimitUnknown
	}
	return &m
}

func verdictLevel(verdict string) string {
	if verdict == VerdictNotClosed || verdict == VerdictSelfUpgradeFailed {
		return "WARN"
	}
	return "INFO"
}

// recordOther is the starts.log line for an earlier run that is not this
// start's previous run (judgeOthers). Its Previous names that run.
func (r *Recorder) recordOther(now time.Time, prev Previous) Record {
	rec := r.record(now, prev, "")
	rec.Msg = "hive start " + r.opts.ID + ": earlier run " + prev.Start + " " + prev.Verdict + " (not the previous run; no start had judged it)"
	return rec
}

func (r *Recorder) record(now time.Time, prev Previous, note string) Record {
	return Record{
		Time:      stamp(now),
		Level:     verdictLevel(prev.Verdict),
		Msg:       "hive start " + r.opts.ID + ": previous run " + prev.Verdict + note,
		Start:     r.opts.ID,
		PID:       r.opts.PID,
		StartedAt: r.st.StartedAt,
		Previous:  prev,
	}
}

// judge turns the previous run's record, as that run left it, into a
// verdict. A run that has not closed is overlapping while its heartbeat is
// fresh at now and it left no crash trace, otherwise not-closed.
func judge(prev state, ok, crashTrace bool, now time.Time) Previous {
	if !ok {
		return Previous{Verdict: VerdictUnknown}
	}
	p := Previous{
		Start:         prev.Start,
		StartedAt:     prev.StartedAt,
		LastSeenAlive: prev.LastSeenAlive,
		EndedAt:       prev.EndedAt,
		Memory:        prev.Memory,
		CrashTrace:    crashTrace,
	}
	switch {
	case prev.Ended == VerdictClean:
		p.Verdict = VerdictClean
	case prev.Ended == VerdictSelfUpgradeFailed:
		p.Verdict = VerdictSelfUpgradeFailed
	case !crashTrace && fresh(prev.LastSeenAlive, now):
		p.Verdict = VerdictOverlapping
		p.Overlapped = true
	default:
		p.Verdict = VerdictNotClosed
	}
	return p
}

// fresh reports whether a last-seen-alive time is within StaleAfter of now.
// A time ahead of now (clock skew between two hosts) counts as fresh.
func fresh(lastSeen string, now time.Time) bool {
	t, err := time.Parse(time.RFC3339Nano, lastSeen)
	if err != nil {
		return false
	}
	return now.Sub(t) <= StaleAfter
}

// StateFileName is the record file of the start with identifier id.
func StateFileName(id string) string { return StatePrefix + id + StateSuffix }

// storedState is a record read back with the file it came from.
type storedState struct {
	state
	file string
}

// readOtherStates reads every start record in dir but self's, the legacy
// shared record included.
func readOtherStates(dir, self string) []storedState {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []storedState
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || !strings.HasPrefix(name, StatePrefix) || !strings.HasSuffix(name, StateSuffix) || name == StateFileName(self) {
			continue
		}
		st, ok := readStateFile(filepath.Join(dir, name))
		if !ok {
			// Unreadable or garbage: no use to anyone.
			_ = os.Remove(filepath.Join(dir, name))
			continue
		}
		if st.Start == self {
			continue
		}
		out = append(out, storedState{state: st, file: name})
	}
	return out
}

// isLive reports whether a record's run is still running at now: not the
// legacy shared record, not closed, and its heartbeat fresh.
func isLive(s storedState, now time.Time) bool {
	return s.file != LegacyStateFilename && s.Ended == "" && fresh(s.LastSeenAlive, now)
}

// startedAt is a record's start time, the zero time when unreadable.
func startedAt(s storedState) time.Time {
	at, _ := time.Parse(time.RFC3339Nano, s.StartedAt)
	return at
}

// previousRun picks the run this start judges as its previous one: the
// newest run still alive, which this start overlaps and later settles, or,
// with none alive, the newest record. A short-lived start that began after
// the serving run and died must not hide that run (hivecommons/hive#24355).
func previousRun(states []storedState, now time.Time) (storedState, bool) {
	var live []storedState
	for _, s := range states {
		if isLive(s, now) {
			live = append(live, s)
		}
	}
	if best, ok := newest(live); ok {
		return best, true
	}
	return newest(states)
}

// newest is the record with the latest start time.
func newest(states []storedState) (storedState, bool) {
	var best storedState
	var bestAt time.Time
	found := false
	for _, s := range states {
		at, err := time.Parse(time.RFC3339Nano, s.StartedAt)
		if err != nil {
			continue
		}
		if !found || at.After(bestAt) {
			best, bestAt, found = s, at, true
		}
	}
	return best, found
}

// pruneStates removes the records Begin no longer needs: every other
// start's record that has closed or gone stale has been judged (or was
// superseded by a newer start), so only records of runs still alive and the
// pending overlapping run's are kept. The legacy shared record goes unless it
// is the pending one.
func pruneStates(dir string, others []storedState, pending string, now time.Time) {
	for _, s := range others {
		if isLive(s, now) || s.file == pending {
			continue
		}
		_ = os.Remove(filepath.Join(dir, s.file))
	}
}

func readStateFile(path string) (state, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return state{}, false
	}
	var st state
	if err := json.Unmarshal(data, &st); err != nil || st.Start == "" {
		return state{}, false
	}
	return st, true
}

// readState reads the record of the start with identifier id.
func readState(dir, id string) (state, bool) {
	return readStateFile(filepath.Join(dir, StateFileName(id)))
}

func writeState(dir string, st state) error {
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, StateFileName(st.Start)), append(data, '\n'))
}

// writeFileAtomic replaces path with data through a 0600 temporary file in
// the same directory, so a kill mid-write leaves the old or the new content.
func writeFileAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, fileMode)
	if err != nil {
		return err
	}
	_ = f.Chmod(fileMode)
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// appendStart adds rec to starts.log, keeping the newest MaxStartLines lines.
func appendStart(dir string, rec Record) error {
	line, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, StartsFilename)
	var lines [][]byte
	if data, err := readTail(path, maxStartsFileBytes); err == nil {
		for _, l := range bytes.Split(data, []byte("\n")) {
			if len(bytes.TrimSpace(l)) > 0 {
				lines = append(lines, l)
			}
		}
	}
	lines = append(lines, line)
	if len(lines) > MaxStartLines {
		lines = lines[len(lines)-MaxStartLines:]
	}
	return writeFileAtomic(path, append(bytes.Join(lines, []byte("\n")), '\n'))
}

// readTail reads at most n bytes from the end of path, dropping a partial
// first line when it did not start at the beginning.
func readTail(path string, n int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	start := max(st.Size()-n, 0)
	buf := make([]byte, st.Size()-start)
	if _, err := f.ReadAt(buf, start); err != nil {
		return nil, err
	}
	if start > 0 {
		if i := bytes.IndexByte(buf, '\n'); i >= 0 {
			buf = buf[i+1:]
		} else {
			buf = nil
		}
	}
	return buf, nil
}

// crashHeader is the first line of each crash file, in the shape of the
// hive's slog JSON lines.
type crashHeader struct {
	Time  string `json:"time"`
	Level string `json:"level"`
	Msg   string `json:"msg"`
	Start string `json:"start"`
}

// openCrashOutput creates this start's crash file and points the Go
// runtime's crash output at it. The runtime keeps its own copy of the
// descriptor, so the file is closed here.
func openCrashOutput(opts Options, now time.Time) (string, error) {
	name := logread.HistoryFileName(logread.SourceCrash, now)
	var f *os.File
	var err error
	for i := 0; i < 1000; i++ {
		f, err = os.OpenFile(filepath.Join(opts.Dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY|os.O_APPEND, fileMode)
		if !errors.Is(err, os.ErrExist) {
			break
		}
		now = now.Add(time.Millisecond)
		name = logread.HistoryFileName(logread.SourceCrash, now)
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	_ = f.Chmod(fileMode)
	header, _ := json.Marshal(crashHeader{
		Time:  stamp(now),
		Level: "INFO",
		Msg:   "crash output of hive start " + opts.ID + ": any lines after this one are the Go runtime's trace of how that process died",
		Start: opts.ID,
	})
	if _, err := f.Write(append(header, '\n')); err != nil {
		return name, err
	}
	if err := opts.SetCrashOutput(f); err != nil {
		return name, err
	}
	return name, nil
}

// keepCrashTraces bounds the crash files before a new one is created: a file
// holding only its header (its process did not crash) is removed, a trace
// over MaxCrashBytes is cut to that size, and only the newest
// MaxCrashTraces-1 traces are kept so the new start's file makes
// MaxCrashTraces. It reports whether prevFile holds a trace.
func keepCrashTraces(dir, prevFile string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	prefix := logread.SourceCrash + "-"
	var names []string
	for _, e := range entries {
		name := e.Name()
		if e.Type().IsRegular() && strings.HasPrefix(name, prefix) && strings.HasSuffix(name, ".log") {
			names = append(names, name)
		}
	}
	// The time in the name sorts lexically; newest first.
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	kept, prevTrace := 0, false
	for _, name := range names {
		path := filepath.Join(dir, name)
		if !hasTrace(path) || kept >= MaxCrashTraces-1 {
			_ = os.Remove(path)
			continue
		}
		kept++
		if st, err := os.Stat(path); err == nil && st.Size() > MaxCrashBytes {
			_ = os.Truncate(path, MaxCrashBytes)
		}
		if prevFile != "" && name == prevFile {
			prevTrace = true
		}
	}
	return prevTrace
}

// hasTrace reports whether a crash file holds anything after its header.
func hasTrace(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return false
	}
	buf := make([]byte, min(st.Size(), maxHeaderBytes))
	n, _ := f.ReadAt(buf, 0)
	buf = buf[:n]
	i := bytes.IndexByte(buf, '\n')
	if i < 0 || !bytes.HasPrefix(buf, []byte(`{"time":`)) {
		// No header line of ours: keep whatever is there.
		return st.Size() > 0
	}
	return st.Size() > int64(i+1)
}
