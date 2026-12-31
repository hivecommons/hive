package autobalance

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/atomicfile"
)

// The Flow card's long record (hivecommons/hive#28911). The card can be
// narrowed to a repository, a workflow, for whom the work is and who wrote it,
// and compares with the last 30 days. Totals cannot be split afterwards, so
// each line is written with all four from the start.
//
// It is read from the finished board and knows no forge. Nothing is made up:
// what happened while the hive did not look has no line, and a stay whose start
// was not seen is never given a length.

const (
	// FlowRecordRetention is how long a day's file is kept: the 30 days
	// compared with, and some to spare.
	FlowRecordRetention = 35 * 24 * time.Hour
	// flowRecordGapMax is the longest silence after which a change can still
	// be dated.
	flowRecordGapMax = 45 * time.Minute
	// flowRecordSaveEvery keeps the disk out of most board builds. The lines and
	// the state are saved in one go, so after a crash the next look finds what
	// was not saved again, dated by that look.
	flowRecordSaveEvery = 5 * time.Minute
	// flowRecordPendingMax bounds the lines kept while the disk refuses them.
	flowRecordPendingMax = 5000

	flowRecordState = "state.json"
	flowRecordDay   = "2006-01-02"
	flowRecordExt   = ".jsonl"
)

// The kinds of a FlowLine.
const (
	// FlowLineRead counts the items with the same tags, stage and Working at
	// the first look of a clock hour. A combination without a line had none.
	// A look at an empty board writes one line with Count 0.
	FlowLineRead = "read"
	FlowLineIn   = "in"   // an item came onto the board
	FlowLineOut  = "out"  // an item left it, merged or closed
	FlowLineStay = "stay" // an item left a stage
	// FlowLineGap ends a silence since Since, too long to date what moved in it.
	FlowLineGap = "gap"
	// FlowLineOpened is an issue opened at Since. It has the repository only.
	FlowLineOpened = "opened"
)

// Who wrote an item, "" when the hive cannot tell or it is another bot.
const (
	FlowAuthorHive        = "hive"
	FlowAuthorContributor = "contributor"
)

// FlowTags are what the card can be narrowed by.
type FlowTags struct {
	Repo     string `json:"r,omitempty"`
	Workflow string `json:"w,omitempty"` // the one the repository was bound to then
	EndUser  bool   `json:"e,omitempty"`
	Author   string `json:"a,omitempty"`
}

// FlowItem is one open item on the board.
type FlowItem struct {
	Key string
	// Stage is the column of the item's row, "" when it is drawn on another
	// item's row.
	Stage string
	// Working is whether the hive can move it now: not held, blocked, stuck or
	// waiting for a person.
	Working bool
	// Column is the workflow's own column, "" where the monitor's are used.
	Column string
	// Opened is when the item was opened, or the issue it belongs to.
	Opened time.Time
	// Reported is whether "Not moving" counts it, so it is no old item too.
	Reported bool
	Tags     FlowTags
}

// FlowLine is one line of the record.
type FlowLine struct {
	At   time.Time `json:"at"`
	Kind string    `json:"k"`
	FlowTags
	Key     string `json:"i,omitempty"`
	Stage   string `json:"s,omitempty"`
	Column  string `json:"c,omitempty"`
	Working bool   `json:"m,omitempty"`
	Count   int    `json:"n,omitempty"`
	// Since is when a stay began, and IdleSeconds how much of it the item was
	// not Working.
	Since       time.Time `json:"from,omitzero"`
	IdleSeconds int64     `json:"idle,omitempty"`
}

type flowStay struct {
	Stage   string        `json:"s,omitempty"`
	Column  string        `json:"c,omitempty"`
	Since   time.Time     `json:"from"`
	Known   bool          `json:"known,omitempty"` // the start was seen
	Working bool          `json:"m,omitempty"`
	Idle    time.Duration `json:"idle,omitempty"`
	Tags    FlowTags      `json:"t"`
}

type flowRecordFile struct {
	At     time.Time           `json:"at"`   // the last look
	ReadAt time.Time           `json:"read"` // the last FlowLineRead
	Items  map[string]flowStay `json:"items"`
}

// FlowRecorder keeps the record in a directory; use OpenFlowRecorder.
type FlowRecorder struct {
	dir string

	mu      sync.Mutex
	state   flowRecordFile
	pending []FlowLine
	saving  []FlowLine // on their way to the disk
	savedAt time.Time

	// files is held while the disk is read or written, and mu is not: a slow
	// volume holds up the one build that saves and no other.
	files  sync.Mutex
	pruned time.Time
}

// OpenFlowRecorder reads where the record in dir stopped. An empty dir records
// nothing.
func OpenFlowRecorder(dir string) *FlowRecorder {
	f := &FlowRecorder{dir: dir}
	if dir == "" {
		return f
	}
	data, err := os.ReadFile(filepath.Join(dir, flowRecordState))
	if err == nil {
		err = json.Unmarshal(data, &f.state)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.Warn("flow record state unreadable; stays start anew", "error", err)
		f.state = flowRecordFile{}
	}
	return f
}

// Observe compares the board with the last look. Give it every open item of a
// complete board: one that is missing counts as gone.
func (f *FlowRecorder) Observe(items []FlowItem, now time.Time) {
	if f == nil || f.dir == "" {
		return
	}
	now = now.UTC()
	f.observe(items, now)
	f.save(now)
}

func (f *FlowRecorder) observe(items []FlowItem, now time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if now.Before(f.state.At) {
		return // an older build that finished late
	}
	since := now.Sub(f.state.At)
	seen := since <= flowRecordGapMax
	if !seen && !f.state.At.IsZero() {
		f.addLocked(FlowLine{At: now, Kind: FlowLineGap, Since: f.state.At})
	}
	next := make(map[string]flowStay, len(items))
	for _, it := range items {
		if it.Key == "" {
			continue
		}
		was, had := f.state.Items[it.Key]
		if had && !was.Working {
			was.Idle += since
		}
		if had && was.Stage == it.Stage && was.Column == it.Column {
			was.Working, was.Tags = it.Working, it.Tags
			next[it.Key] = was
			continue
		}
		if seen {
			if had {
				f.endStayLocked(it.Key, was, now)
			} else {
				f.addLocked(FlowLine{At: now, Kind: FlowLineIn, FlowTags: it.Tags, Key: it.Key})
			}
		}
		next[it.Key] = flowStay{Stage: it.Stage, Column: it.Column, Since: now, Known: seen, Working: it.Working, Tags: it.Tags}
	}
	if seen {
		for _, key := range sortedKeys(f.state.Items) {
			if _, still := next[key]; still {
				continue
			}
			was := f.state.Items[key]
			if !was.Working {
				was.Idle += since
			}
			f.endStayLocked(key, was, now)
			f.addLocked(FlowLine{At: now, Kind: FlowLineOut, FlowTags: was.Tags, Key: key})
		}
	}
	f.state.At, f.state.Items = now, next
	if !now.Truncate(time.Hour).Equal(f.state.ReadAt.Truncate(time.Hour)) {
		f.state.ReadAt = now
		f.readLocked(now)
	}
}

// Silent reports whether the last look is too long ago to know what moved since.
func (f *FlowRecorder) Silent(now time.Time) bool {
	if f == nil {
		return true
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return now.Sub(f.state.At) > flowRecordGapMax
}

func (f *FlowRecorder) addLocked(line FlowLine) {
	if len(f.pending) >= flowRecordPendingMax {
		f.pending = f.pending[1:]
	}
	f.pending = append(f.pending, line)
}

func (f *FlowRecorder) endStayLocked(key string, was flowStay, now time.Time) {
	if was.Known && was.Stage != "" {
		f.addLocked(FlowLine{At: now, Kind: FlowLineStay, FlowTags: was.Tags, Key: key, Stage: was.Stage, Column: was.Column, Since: was.Since, IdleSeconds: int64(was.Idle / time.Second)})
	}
}

// readLocked counts what is on the board, one line for each combination.
func (f *FlowRecorder) readLocked(now time.Time) {
	at := map[FlowLine]int{}
	var lines []FlowLine
	for _, key := range sortedKeys(f.state.Items) {
		it := f.state.Items[key]
		line := FlowLine{At: now, Kind: FlowLineRead, FlowTags: it.Tags, Stage: it.Stage, Column: it.Column, Working: it.Working}
		i, ok := at[line]
		if !ok {
			i = len(lines)
			at[line] = i
			lines = append(lines, line)
		}
		lines[i].Count++
	}
	if len(lines) == 0 {
		lines = []FlowLine{{At: now, Kind: FlowLineRead}}
	}
	for _, line := range lines {
		f.addLocked(line)
	}
}

// save writes what came since the last save. The caller does not hold f.mu.
func (f *FlowRecorder) save(now time.Time) {
	f.mu.Lock()
	if f.saving != nil || now.Sub(f.savedAt) < flowRecordSaveEvery {
		f.mu.Unlock()
		return
	}
	state, err := json.Marshal(f.state)
	// After a failure too: a full disk is not tried on every build.
	lines := append([]FlowLine{}, f.pending...)
	f.pending, f.saving, f.savedAt = nil, lines, now
	f.mu.Unlock()
	if err == nil {
		err = f.write(lines, state, now)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saving = nil
	if err != nil {
		slog.Warn("flow record not saved; tried again later", "dir", f.dir, "error", err)
		f.pending = append(lines, f.pending...)
		f.pending = f.pending[max(0, len(f.pending)-flowRecordPendingMax):]
	}
}

// write appends the lines first and then moves the state on. A crash in between
// notes the same moves again at the next look, and ViewFlow counts them once.
func (f *FlowRecorder) write(lines []FlowLine, state []byte, now time.Time) error {
	f.files.Lock()
	defer f.files.Unlock()
	if err := os.MkdirAll(f.dir, 0o755); err != nil {
		return err
	}
	days := map[string]*bytes.Buffer{}
	for _, line := range lines {
		data, err := json.Marshal(line)
		if err != nil {
			return err
		}
		day := line.At.Format(flowRecordDay)
		if days[day] == nil {
			days[day] = &bytes.Buffer{}
		}
		days[day].Write(append(data, '\n'))
	}
	for _, day := range sortedKeys(days) {
		file, err := os.OpenFile(filepath.Join(f.dir, day+flowRecordExt), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		_, err = file.Write(days[day].Bytes())
		if closed := file.Close(); err == nil {
			err = closed
		}
		if err != nil {
			return err
		}
	}
	if err := atomicfile.WriteFile(filepath.Join(f.dir, flowRecordState), state, 0o600); err != nil {
		return err
	}
	if now.Sub(f.pruned) >= 24*time.Hour {
		f.pruned = now
		f.prune(now)
	}
	return nil
}

// days lists the days on disk, oldest first. Callers hold f.files.
func (f *FlowRecorder) days() []time.Time {
	entries, err := os.ReadDir(f.dir)
	if err != nil {
		return nil
	}
	var days []time.Time
	for _, e := range entries {
		if day, err := time.Parse(flowRecordDay, strings.TrimSuffix(e.Name(), flowRecordExt)); err == nil && strings.HasSuffix(e.Name(), flowRecordExt) {
			days = append(days, day)
		}
	}
	return days
}

func (f *FlowRecorder) prune(now time.Time) {
	for _, day := range f.days() {
		if day.Add(24 * time.Hour).Before(now.Add(-FlowRecordRetention)) {
			if err := os.Remove(filepath.Join(f.dir, day.Format(flowRecordDay)+flowRecordExt)); err != nil {
				slog.Warn("old flow record not removed", "error", err)
			}
		}
	}
}

// Lines reads the record from since on, oldest first, with what is not saved
// yet. A line that cannot be
// read is skipped, and one written twice counts once.
func (f *FlowRecorder) Lines(since time.Time) []FlowLine {
	if f == nil || f.dir == "" {
		return nil
	}
	f.mu.Lock()
	waiting := append(append([]FlowLine{}, f.saving...), f.pending...)
	f.mu.Unlock()
	f.files.Lock()
	defer f.files.Unlock()
	var out []FlowLine
	seen := map[FlowLine]bool{}
	for _, day := range f.days() {
		if !day.Add(24 * time.Hour).After(since) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(f.dir, day.Format(flowRecordDay)+flowRecordExt))
		if err != nil {
			slog.Warn("flow record day unreadable", "error", err)
			continue
		}
		scan := bufio.NewScanner(bytes.NewReader(data))
		for scan.Scan() {
			var line FlowLine
			if json.Unmarshal(scan.Bytes(), &line) != nil || line.Kind == "" || line.At.Before(since) || seen[line] {
				continue
			}
			seen[line] = true
			out = append(out, line)
		}
	}
	for _, line := range waiting {
		if !line.At.Before(since) && !seen[line] {
			seen[line] = true
			out = append(out, line)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
