package integration

import (
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/filelock"
)

// errInjected is the failure the fault tests put into one filesystem call.
var errInjected = errors.New("injected filesystem failure")

// faultPlan fails the nth call (counted from 1) of one journalFS operation.
// With n == 0 it fails nothing and only counts, which is how a test learns
// how many calls of each operation a scenario makes.
type faultPlan struct {
	op    string
	n     int
	calls map[string]int
}

func (p *faultPlan) hit(op string) bool {
	p.calls[op]++
	return p.op == op && p.calls[op] == p.n
}

// installFaults replaces journalFS with a table that applies plan, and
// returns the function that restores the real one.
func installFaults(plan *faultPlan) (restore func()) {
	real := defaultJournalFS()
	journalFS = journalFileOps{
		openFile: func(name string, flag int, perm os.FileMode) (*os.File, error) {
			if plan.hit("openFile") {
				return nil, errInjected
			}
			return real.openFile(name, flag, perm)
		},
		open: func(name string) (*os.File, error) {
			if plan.hit("open") {
				return nil, errInjected
			}
			return real.open(name)
		},
		rename: func(oldpath, newpath string) error {
			if plan.hit("rename") {
				return errInjected
			}
			return real.rename(oldpath, newpath)
		},
		link: func(oldname, newname string) error {
			if plan.hit("link") {
				return errInjected
			}
			return real.link(oldname, newname)
		},
		remove: func(name string) error {
			if plan.hit("remove") {
				return errInjected
			}
			return real.remove(name)
		},
		write: func(f *os.File, b []byte) (int, error) {
			if plan.hit("write") {
				// The worst a failed write does: part of the record reaches
				// the file.
				n, _ := real.write(f, b[:len(b)/2])
				return n, errInjected
			}
			return real.write(f, b)
		},
		sync: func(f *os.File) error {
			if plan.hit("sync") {
				return errInjected
			}
			return real.sync(f)
		},
		truncate: func(f *os.File, size int64) error {
			if plan.hit("truncate") {
				return errInjected
			}
			return real.truncate(f, size)
		},
		glob: func(pattern string) ([]string, error) {
			if plan.hit("glob") {
				return nil, errInjected
			}
			return real.glob(pattern)
		},
		refreshDir: real.refreshDir,
	}
	return func() { journalFS = real }
}

// faultScenario drives one journal through every path that writes it: plain
// appends, a compaction, appends after it, the rewrite that follows a lock
// takeover, an append onto an incomplete last record, and a restart in
// between. A step that fails is not retried by the scenario; a store that
// keeps failing is reopened, as a restart would. It returns the keys whose
// append was acknowledged.
func faultScenario(t *testing.T, path string) (acked []string) {
	t.Helper()
	var s *Store
	open := func() {
		opened, err := Open(path)
		if err == nil {
			s = opened
		}
	}
	appendIntent := func(n int) {
		if s == nil {
			open()
		}
		if s == nil {
			return
		}
		if err := s.EnsureIntent(testIntent(n)); err == nil {
			acked = append(acked, testIntent(n).Key)
		} else {
			// What a hive does with a ledger that fails: the next use
			// reopens it only after a restart. Model the restart.
			s = nil
		}
	}
	compact := func() {
		if s == nil {
			open()
		}
		if s == nil {
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		unlock, err := s.writerLock()
		if err != nil {
			return
		}
		defer unlock()
		_ = s.compactLocked()
	}
	open()
	appendIntent(10)
	appendIntent(11)
	compact()
	appendIntent(12)
	// A lock takeover: the next holder has to rewrite the journal first.
	if lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600); err == nil {
		owner := filelock.ReadOwner(lock)
		_ = filelock.WriteOwner(lock, filelock.Owner{Generation: owner.Generation + 1, TakenOver: true})
		_ = lock.Close()
	}
	appendIntent(13)
	// A write cut short by something other than this plan (a crash): the
	// next append has to remove it.
	if f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0600); err == nil {
		_, _ = f.WriteString(`{"version":1,"id":"cut-short`)
		_ = f.Close()
	}
	s = nil // restart
	appendIntent(14)
	compact()
	appendIntent(15)
	return acked
}

// seedJournal writes a journal with two recorded intents and a checkpoint, the
// state every fault run starts from.
func seedJournal(t *testing.T, path string) {
	t.Helper()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	putIntent(t, s, testIntent(1))
	s.mu.Lock()
	unlock, err := s.writerLock()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.compactLocked(); err != nil {
		t.Fatal(err)
	}
	unlock()
	s.mu.Unlock()
	putIntent(t, s, testIntent(2))
}

// Each filesystem call in the append, compaction, takeover rewrite and
// replay paths is failed in turn, one call per run. Whatever fails: every
// append that was acknowledged is in the replay from disk, the records that
// were there before are still there, and the replay itself succeeds.
func TestNoAcknowledgedRecordIsLostWhenAnyFilesystemCallFails(t *testing.T) {
	shortWriterLock(t, testWriterLockWait, time.Hour)
	// A clean run counts the calls of each operation.
	count := &faultPlan{calls: map[string]int{}}
	restore := installFaults(count)
	cleanPath := filepath.Join(t.TempDir(), "ledger.jsonl")
	seedJournal(t, cleanPath)
	seedCalls := map[string]int{}
	for op, n := range count.calls {
		seedCalls[op] = n
	}
	cleanAcked := faultScenario(t, cleanPath)
	restore()
	if len(cleanAcked) != 6 {
		t.Fatalf("the scenario must acknowledge all six appends when nothing fails, got %v", cleanAcked)
	}
	ops := make([]string, 0, len(count.calls))
	for op := range count.calls {
		ops = append(ops, op)
	}
	sort.Strings(ops)
	for _, op := range []string{"openFile", "open", "rename", "link", "remove", "write", "sync", "truncate", "glob"} {
		if count.calls[op]-seedCalls[op] == 0 {
			t.Fatalf("the scenario never calls %s, so it cannot test its failure (calls: %v)", op, count.calls)
		}
	}
	runs := 0
	for _, op := range ops {
		for n := seedCalls[op] + 1; n <= count.calls[op]; n++ {
			runs++
			filelock.ResetForTest()
			path := filepath.Join(t.TempDir(), "ledger.jsonl")
			plan := &faultPlan{op: op, n: n, calls: map[string]int{}}
			restore := installFaults(plan)
			seedJournal(t, path) // calls before the failing one are the seed's
			acked := faultScenario(t, path)
			restore()
			filelock.ResetForTest()

			fresh, err := Open(path)
			if err != nil {
				t.Fatalf("%s call %d failed: replay from disk fails: %v", op, n, err)
			}
			for _, key := range append([]string{testIntent(1).Key, testIntent(2).Key}, acked...) {
				if _, found := fresh.Intent(key); !found {
					t.Fatalf("%s call %d failed: acknowledged record %s is not in the replay (acknowledged: %v, replayed: %v)",
						op, n, key, acked, intentKeys(fresh))
				}
			}
			// And the journal keeps working.
			if err := fresh.EnsureIntent(testIntent(99)); err != nil {
				t.Fatalf("%s call %d failed: the journal does not accept a write afterwards: %v", op, n, err)
			}
			if _, err := Open(path); err != nil {
				t.Fatalf("%s call %d failed: second replay fails: %v", op, n, err)
			}
		}
	}
	t.Logf("%d single-call failures over %v", runs, count.calls)
}

// A power cut leaves the journal shorter: the last write, or the last two,
// may be missing or cut anywhere. For every length from the start of the
// second-last record to the full file, the replay succeeds and holds exactly
// the records that are whole, reports a cut record, and the next append
// removes the cut record and lands cleanly.
func TestReplayAfterTruncationAtEveryByteOfTheLastTwoRecords(t *testing.T) {
	shortWriterLock(t, testWriterLockWait, time.Hour)
	source := filepath.Join(t.TempDir(), "ledger.jsonl")
	seedJournal(t, source) // checkpoint holding intent 1, then intent 2
	s, err := Open(source)
	if err != nil {
		t.Fatal(err)
	}
	var ends []int64
	for n := 3; n <= 5; n++ {
		putIntent(t, s, testIntent(n))
		ends = append(ends, s.offset)
	}
	full, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	lockRecord, err := os.ReadFile(source + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	// cutCopy is the journal as a power cut leaves it: shorter, with its lock
	// file as it was.
	cutCopy := func(size int64) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "ledger.jsonl")
		if err := os.WriteFile(path, full[:size], 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path+".lock", lockRecord, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	// ends[0] is the end of intent 3: the start of the last two records.
	for size := ends[0]; size <= int64(len(full)); size++ {
		path := cutCopy(size)
		want := []int{1, 2, 3}
		whole := ends[0]
		if size >= ends[1] {
			want, whole = append(want, 4), ends[1]
		}
		if size >= ends[2] {
			want, whole = append(want, 5), ends[2]
		}
		fresh, err := Open(path)
		if err != nil {
			t.Fatalf("journal cut at byte %d of %d: replay fails: %v", size, len(full), err)
		}
		wantIntents(t, fmt.Sprintf("replay of a journal cut at byte %d", size), fresh, want...)
		status := fresh.JournalStatus()
		if status.TornTailBytes != size-whole || (size != whole) != strings.Contains(status.Warning, "cut short") {
			t.Fatalf("journal cut at byte %d: status %+v, want %d incomplete bytes reported", size, status, size-whole)
		}
		if err := fresh.EnsureIntent(testIntent(9)); err != nil {
			t.Fatalf("journal cut at byte %d: append fails: %v", size, err)
		}
		if fresh.JournalStatus().TornTailBytes != 0 {
			t.Fatalf("journal cut at byte %d: the append must remove the incomplete record", size)
		}
		again, err := Open(path)
		if err != nil {
			t.Fatalf("journal cut at byte %d: replay after the append fails: %v", size, err)
		}
		wantIntents(t, fmt.Sprintf("replay after appending to a journal cut at byte %d", size), again, append(want, 9)...)
		if again.JournalStatus().TornTailBytes != 0 || canonical(t, again) != canonical(t, fresh) {
			t.Fatalf("journal cut at byte %d: the writer and the replay differ after the append", size)
		}
	}
	// A file with no complete record at all is still refused: nothing vouches
	// for it being a journal.
	if _, err := Open(cutCopy(20)); err == nil || !strings.Contains(err.Error(), "no complete one") {
		t.Fatalf("a journal with no complete record = %v, want a refusal", err)
	}
	// Removing the incomplete record can fail; the append is then refused.
	fresh, err := Open(cutCopy(ends[1] + 7))
	if err != nil {
		t.Fatal(err)
	}
	restore := installFaults(&faultPlan{op: "truncate", n: 1, calls: map[string]int{}})
	err = fresh.EnsureIntent(testIntent(9))
	restore()
	if !errors.Is(err, errInjected) || !strings.Contains(err.Error(), "removing the incomplete last record") {
		t.Fatalf("append when the incomplete record cannot be removed = %v", err)
	}
}

// modelWriter is one process in the interleaving test: its store, and the
// keys it was told were recorded.
type modelWriter struct {
	store *Store
}

// interleaving runs one random schedule of several writers over one journal:
// appends, compactions, restarts, and writers stopped between their lock
// check and their write (or at either stopping point of a compaction) while
// the others take the lock over and carry on, to any depth the schedule
// draws. It returns the keys that were acknowledged and the keys that were
// attempted.
type interleaving struct {
	t        *testing.T
	rng      *rand.Rand
	path     string
	writers  []*modelWriter
	frozen   map[int]bool
	acked    map[string]bool
	next     int
	depth    int
	maxDepth int
	trace    []string
}

func (m *interleaving) log(format string, args ...any) {
	m.trace = append(m.trace, strings.Repeat("  ", m.depth)+fmt.Sprintf(format, args...))
}

func (m *interleaving) fail(format string, args ...any) {
	m.t.Helper()
	m.t.Fatalf("%s\nschedule:\n%s", fmt.Sprintf(format, args...), strings.Join(m.trace, "\n"))
}

// running picks a writer that is not stopped.
func (m *interleaving) running() int {
	for {
		if i := m.rng.Intn(len(m.writers)); !m.frozen[i] {
			return i
		}
	}
}

func (m *interleaving) store(i int) *Store {
	if m.writers[i].store == nil {
		s, err := Open(m.path)
		if err != nil {
			m.fail("writer %d cannot open the journal: %v", i, err)
		}
		m.writers[i].store = s
	}
	return m.writers[i].store
}

func (m *interleaving) appendOne(i int) {
	m.next++
	intent := testIntent(1000 + m.next)
	err := m.store(i).EnsureIntent(intent)
	m.log("writer %d appends %s: %v", i, intent.Key, err)
	switch {
	case err == nil:
		m.acked[intent.Key] = true
	case errors.Is(err, errWriterLockReplaced), errors.Is(err, errJournalReplaced), errors.Is(err, ErrWriterLockBusy):
		// Told plainly that the write was not recorded.
	default:
		m.fail("writer %d append failed with an error that is not a refusal: %v", i, err)
	}
}

func (m *interleaving) compactOne(i int) {
	s := m.store(i)
	s.mu.Lock()
	unlock, err := s.writerLock()
	if err == nil {
		err = s.compactLocked()
		unlock()
	}
	s.mu.Unlock()
	m.log("writer %d compacts: %v", i, err)
	if err != nil && !errors.Is(err, errWriterLockReplaced) && !errors.Is(err, errJournalReplaced) && !errors.Is(err, ErrWriterLockBusy) {
		m.fail("writer %d compaction failed with an error that is not a refusal: %v", i, err)
	}
}

// step performs one operation by a running writer. An operation may be
// "stopped": the hook then runs further steps by the other writers before
// the stopped writer's write goes ahead.
func (m *interleaving) step() {
	i := m.running()
	canStop := m.depth < m.maxDepth && len(m.frozen) < len(m.writers)-1
	switch choice := m.rng.Intn(10); {
	case choice < 4:
		m.appendOne(i)
	case choice == 4:
		m.compactOne(i)
	case choice == 5:
		m.log("writer %d restarts", i)
		m.writers[i].store = nil
	case !canStop:
		m.appendOne(i)
	default:
		point := []string{"append", "compact", "compact-rename"}[m.rng.Intn(3)]
		s := m.store(i)
		previous := journalWriteHook
		stopped := false
		journalWriteHook = func(hooked *Store, op string) {
			if hooked != s || op != point || stopped {
				if previous != nil {
					previous(hooked, op)
				}
				return
			}
			stopped = true
			m.log("writer %d is stopped at %s", i, point)
			m.frozen[i] = true
			m.depth++
			for n := 1 + m.rng.Intn(4); n > 0; n-- {
				m.step()
			}
			m.depth--
			delete(m.frozen, i)
			m.log("writer %d resumes", i)
		}
		if point == "append" {
			m.appendOne(i)
		} else {
			m.compactOne(i)
		}
		journalWriteHook = previous
	}
}

// check replays the journal from disk and compares it with what was
// acknowledged and with every writer.
func (m *interleaving) check() {
	fresh, err := Open(m.path)
	if err != nil {
		m.fail("replay from disk fails: %v", err)
	}
	replayed := map[string]bool{}
	for _, key := range intentKeys(fresh) {
		replayed[key] = true
	}
	for key := range m.acked {
		if !replayed[key] {
			m.fail("acknowledged record %s is not in the replay", key)
		}
	}
	for key := range replayed {
		if !m.acked[key] {
			m.fail("the replay holds %s, which no writer was told was recorded", key)
		}
	}
	// Every writer converges on the replay at its next lock.
	for i := range m.writers {
		s := m.store(i)
		s.mu.Lock()
		unlock, err := s.writerLock()
		if err == nil {
			unlock()
		}
		s.mu.Unlock()
		if err != nil {
			m.fail("writer %d cannot take the lock after the schedule: %v", i, err)
		}
		if got := strings.Join(intentKeys(s), " "); got != strings.Join(intentKeys(fresh), " ") {
			m.fail("writer %d holds %v, the replay holds %v", i, intentKeys(s), intentKeys(fresh))
		}
	}
}

// Random schedules of several writers, lock takeovers at every stopping point
// and compactions, checked against one oracle: the set of acknowledged
// records equals the set a replay from disk produces, and every writer
// converges on it. LOCKTEST_INTERLEAVINGS sets how many schedules to run and
// LOCKTEST_SEED the first seed; a failure prints its seed and its schedule.
func TestRandomInterleavingsKeepAcknowledgedEqualToReplayed(t *testing.T) {
	const (
		defaultSchedules = 60
		stepsPerSchedule = 14
		writersPerRun    = 3
		interleaveWait   = 3 * time.Millisecond
	)
	schedules := defaultSchedules
	if raw := os.Getenv("LOCKTEST_INTERLEAVINGS"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			t.Fatalf("LOCKTEST_INTERLEAVINGS=%q is not a positive number", raw)
		}
		schedules = n
	}
	firstSeed := int64(1)
	if raw := os.Getenv("LOCKTEST_SEED"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			t.Fatalf("LOCKTEST_SEED=%q is not a number", raw)
		}
		firstSeed = n
	}
	// Any lock found busy is taken over as soon as the wait ends: in a
	// schedule the only holder of a busy lock is a stopped writer.
	shortWriterLock(t, interleaveWait, time.Nanosecond)
	t.Cleanup(func() { journalWriteHook = nil })
	acknowledged, takeovers := 0, 0
	for seed := firstSeed; seed < firstSeed+int64(schedules); seed++ {
		filelock.ResetForTest()
		journalWriteHook = nil
		m := &interleaving{t: t, rng: rand.New(rand.NewSource(seed)), path: filepath.Join(t.TempDir(), "ledger.jsonl"),
			frozen: map[int]bool{}, acked: map[string]bool{}, maxDepth: 2}
		m.trace = append(m.trace, fmt.Sprintf("seed %d", seed))
		for range writersPerRun {
			m.writers = append(m.writers, &modelWriter{})
		}
		for range stepsPerSchedule {
			m.step()
		}
		m.check()
		acknowledged += len(m.acked)
		for _, entry := range filelock.Health() {
			takeovers += entry.Takeovers
		}
	}
	if acknowledged == 0 || takeovers == 0 {
		t.Fatalf("the schedules exercised nothing: %d acknowledged, %d takeovers", acknowledged, takeovers)
	}
	t.Logf("%d schedules from seed %d: %d records acknowledged, %d lock takeovers, acknowledged == replayed in all", schedules, firstSeed, acknowledged, takeovers)
}
