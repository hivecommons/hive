//go:build locktest

package integration

// A harness for exercising the journal and its lock with real processes on a
// real shared volume, across machines. It is built only with the locktest
// tag and never runs in CI:
//
//	GOOS=linux go test -c -tags locktest -o locktest ./pkg/convergence/integration
//	LOCKTEST_ROLE=writer LOCKTEST_DIR=/vol/run1 LOCKTEST_ID=1 ./locktest -test.run '^TestLocktest$' -test.v
//
// Each process plays one role, chosen by LOCKTEST_ROLE, on the journal in
// LOCKTEST_DIR. The roles print what they observe; the operator (or a
// script) starts them on different machines, signals them, and compares.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/filelock"
)

func locktestEnvDuration(t *testing.T, name string, fallback time.Duration) time.Duration {
	t.Helper()
	raw := os.Getenv(name)
	if raw == "" {
		return fallback
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		t.Fatalf("%s=%q: %v", name, raw, err)
	}
	return d
}

func locktestEnvInt(t *testing.T, name string, fallback int) int {
	t.Helper()
	raw := os.Getenv(name)
	if raw == "" {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		t.Fatalf("%s=%q: %v", name, raw, err)
	}
	return n
}

// locktestAtomicSize is the size of every version the atomic roles write.
const locktestAtomicSize = 4096

func locktestStamp() string { return time.Now().UTC().Format("15:04:05.000") }

func locktestPercentiles(samples []time.Duration) string {
	if len(samples) == 0 {
		return "no samples"
	}
	sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
	at := func(p float64) time.Duration { return samples[int(float64(len(samples)-1)*p)] }
	return fmt.Sprintf("p50=%s p99=%s max=%s", at(0.50).Round(time.Microsecond), at(0.99).Round(time.Microsecond), samples[len(samples)-1].Round(time.Microsecond))
}

func locktestKeys(s *Store) []string {
	keys := []string{}
	for _, intent := range s.Intents() {
		keys = append(keys, intent.Key)
	}
	sort.Strings(keys)
	return keys
}

func locktestWriteLines(t *testing.T, path string, lines []string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
}

func locktestReadLines(path string) []string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	out := []string{}
	for _, line := range strings.Split(string(raw), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	return out
}

// locktestOpen opens the journal, trying again once a second while its lock is
// held by someone else, and prints each busy attempt.
func locktestOpen(t *testing.T, journal string) *Store {
	t.Helper()
	for {
		s, err := Open(journal)
		if err == nil {
			return s
		}
		if !errors.Is(err, ErrWriterLockBusy) {
			t.Fatal(err)
		}
		fmt.Printf("%s OPEN busy\n", locktestStamp())
		<-time.After(time.Second)
		filelock.ResetBackoffForLocktest(journal + ".lock")
	}
}

func TestLocktest(t *testing.T) {
	role := os.Getenv("LOCKTEST_ROLE")
	dir := os.Getenv("LOCKTEST_DIR")
	if role == "" || dir == "" {
		t.Skip("set LOCKTEST_ROLE and LOCKTEST_DIR")
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	id := locktestEnvInt(t, "LOCKTEST_ID", 1)
	duration := locktestEnvDuration(t, "LOCKTEST_DURATION", 30*time.Second)
	lockWaitNanos.Store(int64(locktestEnvDuration(t, "LOCKTEST_WAIT", 2*time.Second)))
	lockStaleNanos.Store(int64(locktestEnvDuration(t, "LOCKTEST_STALE", 30*time.Second)))
	journal := filepath.Join(dir, "ledger.jsonl")
	host, _ := os.Hostname()
	fmt.Printf("%s role=%s id=%d host=%s pid=%d dir=%s wait=%s stale=%s\n", locktestStamp(), role, id, host, os.Getpid(), dir, writerLockWait(), writerLockStaleAfter())
	key := func(i int) int { return id*1_000_000 + i }

	switch role {
	case "mount":
		raw, _ := os.ReadFile("/proc/mounts")
		best, bestPoint := "", ""
		for _, line := range strings.Split(string(raw), "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 4 && strings.HasPrefix(dir, fields[1]) && len(fields[1]) > len(bestPoint) {
				best, bestPoint = line, fields[1]
			}
		}
		fmt.Printf("MOUNT %s\n", best)

	case "contend":
		// Mutual exclusion and wait times of the bare lock: while holding it
		// the process writes its mark to a shared file, waits, and reads it
		// back. Any other holder in that window would have replaced it.
		iterations := locktestEnvInt(t, "LOCKTEST_N", 200)
		hold := locktestEnvDuration(t, "LOCKTEST_HOLD", 5*time.Millisecond)
		lockPath, markPath := filepath.Join(dir, "contend.lock"), filepath.Join(dir, "contend.mark")
		var waits []time.Duration
		violations, busy := 0, 0
		for i := 0; i < iterations; i++ {
			f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0644)
			if err != nil {
				t.Fatal(err)
			}
			started := time.Now()
			if err := filelock.LockExclusive(f, 60*time.Second); err != nil {
				busy++
				_ = f.Close()
				continue
			}
			waits = append(waits, time.Since(started))
			mark := fmt.Sprintf("%d-%d", id, i)
			if err := os.WriteFile(markPath, []byte(mark), 0644); err != nil {
				t.Fatal(err)
			}
			<-time.After(hold)
			if got, _ := os.ReadFile(markPath); string(got) != mark {
				violations++
				fmt.Printf("%s VIOLATION wrote %s read %s\n", locktestStamp(), mark, got)
			}
			filelock.Unlock(f)
			_ = f.Close()
		}
		fmt.Printf("CONTEND id=%d acquired=%d busy=%d violations=%d wait %s\n", id, len(waits), busy, violations, locktestPercentiles(waits))
		if violations > 0 {
			t.Fatalf("%d mutual exclusion violations", violations)
		}

	case "hold":
		// Takes the journal's writer lock and keeps it until killed.
		s, err := Open(journal)
		if err != nil {
			t.Fatal(err)
		}
		s.mu.Lock()
		if _, err := s.writerLock(); err != nil {
			t.Fatal(err)
		}
		fmt.Printf("%s HELD pid=%d generation=%d\n", locktestStamp(), os.Getpid(), s.lockGen)
		_ = os.WriteFile(filepath.Join(dir, fmt.Sprintf("held-%d.pid", id)), []byte(strconv.Itoa(os.Getpid())), 0644)
		select {}

	case "probe":
		// Tries one write a second and prints when the lock is busy, when it
		// is free, and when it was taken over.
		s := locktestOpen(t, journal)
		deadline := time.Now().Add(duration)
		for i := 0; time.Now().Before(deadline); i++ {
			filelock.ResetBackoffForLocktest(journal + ".lock")
			started := time.Now()
			err := s.EnsureIntent(testIntent(key(i)))
			takeovers := 0
			for _, entry := range filelock.Health() {
				takeovers += entry.Takeovers
			}
			fmt.Printf("%s PROBE write %d err=%v took=%s takeovers=%d generation=%d\n", locktestStamp(), i, err, time.Since(started).Round(time.Millisecond), takeovers, s.lockGen)
			<-time.After(time.Second)
		}

	case "writer":
		// Appends for the duration and records every acknowledged key.
		s := locktestOpen(t, journal)
		ackPath := filepath.Join(dir, fmt.Sprintf("acks-%d.txt", id))
		ackFile, err := os.OpenFile(ackPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
		if err != nil {
			t.Fatal(err)
		}
		acks := bufio.NewWriter(ackFile)
		pause := locktestEnvDuration(t, "LOCKTEST_PAUSE", 0)
		var latencies []time.Duration
		failures := map[string]int{}
		acked := 0
		deadline := time.Now().Add(duration)
		for i := 0; time.Now().Before(deadline); {
			intent := testIntent(key(i))
			started := time.Now()
			if err := s.EnsureIntent(intent); err != nil {
				failures[err.Error()]++
				// Try the same key again, a little later: a refusal inside
				// the lock's backoff returns at once.
				<-time.After(20 * time.Millisecond)
			} else {
				latencies = append(latencies, time.Since(started))
				fmt.Fprintln(acks, intent.Key)
				acked++
				i++
			}
			if pause > 0 {
				<-time.After(pause)
			}
		}
		if err := acks.Flush(); err != nil {
			t.Fatal(err)
		}
		if err := ackFile.Sync(); err != nil {
			t.Fatal(err)
		}
		_ = ackFile.Close()
		// Once every writer has stopped, one more lock so this writer has
		// folded everything, then its view.
		<-time.After(locktestEnvDuration(t, "LOCKTEST_SETTLE", 10*time.Second))
		var lockErr error
		for attempt := 0; attempt < 30; attempt++ {
			filelock.ResetBackoffForLocktest(journal + ".lock")
			s.mu.Lock()
			unlock, err := s.writerLock()
			if err == nil {
				unlock()
			}
			s.mu.Unlock()
			if lockErr = err; err == nil {
				break
			}
			<-time.After(time.Second)
		}
		locktestWriteLines(t, filepath.Join(dir, fmt.Sprintf("state-%d.txt", id)), locktestKeys(s))
		status, _ := json.Marshal(s.JournalStatus())
		fmt.Printf("WRITER id=%d acknowledged=%d failures=%v final-lock=%v latency %s\nSTATUS %s\n", id, acked, failures, lockErr, locktestPercentiles(latencies), status)

	case "crash-compact":
		// Appends a few records, starts a compaction, and dies (SIGKILL to
		// itself) after the rename over the journal path and before the
		// replaced file is marked retired: the one point at which a machine
		// with an old view of the path would find no retirement record.
		s := locktestOpen(t, journal)
		for i := 0; i < 5; i++ {
			if err := s.EnsureIntent(testIntent(key(i))); err != nil {
				t.Fatalf("append %d: %v", i, err)
			}
		}
		journalWriteHook = func(hooked *Store, op string) {
			if hooked == s && op == "compact-retire" {
				fmt.Printf("%s CRASH after the rename, before the retirement record pid=%d\n", locktestStamp(), os.Getpid())
				_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
				select {}
			}
		}
		s.mu.Lock()
		if _, err := s.writerLock(); err != nil {
			t.Fatal(err)
		}
		t.Fatalf("compaction returned instead of dying: %v", s.compactLocked())

	case "compactor":
		// Compacts the journal over and over while writers append.
		s := locktestOpen(t, journal)
		pause := locktestEnvDuration(t, "LOCKTEST_PAUSE", 200*time.Millisecond)
		done, failures := 0, map[string]int{}
		deadline := time.Now().Add(duration)
		for time.Now().Before(deadline) {
			s.mu.Lock()
			unlock, err := s.writerLock()
			if err == nil {
				err = s.compactLocked()
				unlock()
			}
			s.mu.Unlock()
			if err != nil {
				failures[err.Error()]++
			} else {
				done++
			}
			<-time.After(pause)
		}
		fmt.Printf("COMPACTOR id=%d compactions=%d failures=%v\n", id, done, failures)

	case "frozen-append", "frozen-compact":
		// Stops itself with SIGSTOP at the exact point between the lock check
		// and the write, and reports what its write did once it is resumed.
		point := map[string]string{"frozen-append": "append", "frozen-compact": "compact-rename"}[role]
		s, err := Open(journal)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.EnsureIntent(testIntent(key(0))); err != nil {
			t.Fatalf("first append: %v", err)
		}
		stopped := false
		journalWriteHook = func(hooked *Store, op string) {
			if hooked == s && op == point && !stopped {
				stopped = true
				fmt.Printf("%s FROZEN at %s pid=%d generation=%d\n", locktestStamp(), point, os.Getpid(), s.lockGen)
				_ = os.WriteFile(filepath.Join(dir, fmt.Sprintf("frozen-%d.pid", id)), []byte(strconv.Itoa(os.Getpid())), 0644)
				// SIGSTOP reaches a multi-threaded process a moment after
				// kill returns, so this goroutine must not run on by itself:
				// it waits for the SIGCONT that ends the stop.
				resumed := make(chan os.Signal, 1)
				signal.Notify(resumed, syscall.SIGCONT)
				_ = syscall.Kill(os.Getpid(), syscall.SIGSTOP)
				<-resumed
				signal.Stop(resumed)
				fmt.Printf("%s RESUMED\n", locktestStamp())
			}
		}
		late := testIntent(key(1))
		var writeErr error
		if role == "frozen-append" {
			writeErr = s.EnsureIntent(late)
		} else {
			s.mu.Lock()
			unlock, lockErr := s.writerLock()
			if lockErr != nil {
				t.Fatal(lockErr)
			}
			writeErr = s.compactLocked()
			unlock()
			s.mu.Unlock()
		}
		journalWriteHook = nil
		fmt.Printf("%s LATE-WRITE err=%v\n", locktestStamp(), writeErr)
		needle := []byte(`"` + late.Key + `"`)
		current, _ := os.ReadFile(journal)
		inArchive := []string{}
		archives, _ := filepath.Glob(journal + ".*.archive")
		for _, archive := range archives {
			if raw, _ := os.ReadFile(archive); bytes.Contains(raw, needle) {
				inArchive = append(inArchive, filepath.Base(archive))
			}
		}
		fmt.Printf("LATE-RECORD in-journal=%v in-archives=%v\n", bytes.Contains(current, needle), inArchive)
		// Converge: the next write replays from the start.
		filelock.ResetBackoffForLocktest(journal + ".lock")
		convergeErr := s.EnsureIntent(testIntent(key(2)))
		locktestWriteLines(t, filepath.Join(dir, fmt.Sprintf("state-%d.txt", id)), locktestKeys(s))
		status, _ := json.Marshal(s.JournalStatus())
		fmt.Printf("%s CONVERGED err=%v intents=%d\nSTATUS %s\n", locktestStamp(), convergeErr, len(locktestKeys(s)), status)

	case "replay":
		// Replays the journal from disk as a starting hive does and, with
		// LOCKTEST_VERIFY=1, accounts for every acknowledged key.
		s, err := Open(journal)
		if err != nil {
			t.Fatalf("REPLAY FAILED: %v", err)
		}
		keys := locktestKeys(s)
		locktestWriteLines(t, filepath.Join(dir, fmt.Sprintf("replay-%d.txt", id)), keys)
		status, _ := json.Marshal(s.JournalStatus())
		fmt.Printf("REPLAY intents=%d\nSTATUS %s\n", len(keys), status)
		replayed := map[string]bool{}
		for _, k := range keys {
			replayed[k] = true
		}
		states, _ := filepath.Glob(filepath.Join(dir, "state-*.txt"))
		for _, state := range states {
			fmt.Printf("STATE %s equal-to-replay=%v\n", filepath.Base(state), strings.Join(locktestReadLines(state), " ") == strings.Join(keys, " "))
		}
		if os.Getenv("LOCKTEST_VERIFY") != "1" {
			return
		}
		ackFiles, _ := filepath.Glob(filepath.Join(dir, "acks-*.txt"))
		acked, duplicates, missing := map[string]bool{}, 0, 0
		for _, ackFile := range ackFiles {
			for _, k := range locktestReadLines(ackFile) {
				if acked[k] {
					duplicates++
				}
				acked[k] = true
				if !replayed[k] {
					missing++
					if missing <= 10 {
						fmt.Printf("MISSING %s (acknowledged in %s)\n", k, filepath.Base(ackFile))
					}
				}
			}
		}
		unacknowledged := 0
		for k := range replayed {
			if !acked[k] {
				unacknowledged++
			}
		}
		fmt.Printf("VERIFY ack-files=%d acknowledged=%d replayed=%d missing=%d duplicate-acks=%d replayed-but-never-acknowledged=%d\n",
			len(ackFiles), len(acked), len(replayed), missing, duplicates, unacknowledged)
		if missing > 0 || duplicates > 0 {
			t.Fatalf("%d acknowledged records are not in the replay, %d were acknowledged twice", missing, duplicates)
		}

	case "observe":
		// What a second client sees, and when, of a file another client
		// changes: its size by name, its size through a descriptor opened
		// before the change, its content through a new open (how the lock
		// record is read), and whether the descriptor is still the file at
		// the name (how a writer learns its lock file was replaced). Prints
		// a line whenever any of the four changes.
		probe := filepath.Join(dir, "probe.dat")
		var held *os.File
		for held == nil {
			held, _ = os.Open(probe)
			if held == nil {
				<-time.After(50 * time.Millisecond)
			}
		}
		last := ""
		deadline := time.Now().Add(duration)
		for time.Now().Before(deadline) {
			byName, byFD := int64(-1), int64(-1)
			if info, err := os.Stat(probe); err == nil {
				byName = info.Size()
			}
			if info, err := held.Stat(); err == nil {
				byFD = info.Size()
			}
			content := "<unreadable>"
			if raw, err := os.ReadFile(probe); err == nil {
				content = strings.TrimSpace(string(raw))
				if len(content) > 40 {
					content = content[len(content)-40:]
				}
			}
			line := fmt.Sprintf("size-by-name=%d size-by-open-fd=%d fresh-read-tail=%q fd-still-current=%v", byName, byFD, content, filelock.StillCurrent(held, probe))
			if line != last {
				fmt.Printf("%s OBSERVE %s\n", locktestStamp(), line)
				last = line
			}
			<-time.After(50 * time.Millisecond)
		}

	case "mutate":
		// The other side of "observe": changes the file at known times.
		probe := filepath.Join(dir, "probe.dat")
		step := locktestEnvDuration(t, "LOCKTEST_STEP", 8*time.Second)
		if err := os.WriteFile(probe, []byte("v0\n"), 0644); err != nil {
			t.Fatal(err)
		}
		fmt.Printf("%s MUTATE created v0\n", locktestStamp())
		<-time.After(step)
		f, err := os.OpenFile(probe, os.O_WRONLY|os.O_APPEND, 0644)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString("v1-appended\n"); err != nil {
			t.Fatal(err)
		}
		_ = f.Sync()
		fmt.Printf("%s MUTATE appended v1 (synced, descriptor still open)\n", locktestStamp())
		<-time.After(step)
		_ = f.Close()
		rewrite, err := os.OpenFile(probe, os.O_RDWR, 0644)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rewrite.WriteAt([]byte("v2-inplace\n"), 0); err != nil {
			t.Fatal(err)
		}
		_ = rewrite.Truncate(int64(len("v2-inplace\n")))
		_ = rewrite.Sync()
		fmt.Printf("%s MUTATE rewrote in place to v2 (synced, descriptor still open)\n", locktestStamp())
		<-time.After(step)
		_ = rewrite.Close()
		if err := os.WriteFile(probe+".new", []byte("v3-renamed-over\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(probe+".new", probe); err != nil {
			t.Fatal(err)
		}
		fmt.Printf("%s MUTATE renamed a new file over the name (v3)\n", locktestStamp())
		<-time.After(step)

	case "atomic-observe":
		// Opens and reads a name as fast as it can while another client keeps
		// replacing the file behind it by rename and by link-then-rename.
		// Every read must be one whole version: never missing, never empty,
		// never partial.
		target := filepath.Join(dir, "atomic.dat")
		for {
			if _, err := os.Stat(target); err == nil {
				break
			}
			<-time.After(50 * time.Millisecond)
		}
		reads, missing, stale, partial, versions := 0, 0, 0, 0, map[string]bool{}
		otherErrors := map[string]int{}
		deadline := time.Now().Add(duration)
		for time.Now().Before(deadline) {
			raw, err := os.ReadFile(target)
			reads++
			switch {
			case errors.Is(err, os.ErrNotExist):
				missing++
			case errors.Is(err, syscall.ESTALE):
				stale++
			case err != nil:
				otherErrors[err.Error()]++
			case !bytes.HasPrefix(raw, []byte("BEGIN ")) || !bytes.HasSuffix(raw, []byte(" END\n")) || len(raw) != locktestAtomicSize:
				partial++
			default:
				versions[string(raw[:16])] = true
			}
		}
		fmt.Printf("ATOMIC-OBSERVE reads=%d versions-seen=%d missing=%d stale-handle=%d partial-or-empty=%d other=%v\n", reads, len(versions), missing, stale, partial, otherErrors)

	case "atomic-mutate":
		target := filepath.Join(dir, "atomic.dat")
		replaced := 0
		deadline := time.Now().Add(duration)
		for i := 0; time.Now().Before(deadline); i++ {
			body := []byte(fmt.Sprintf("BEGIN %09d ", i))
			body = append(body, bytes.Repeat([]byte("x"), locktestAtomicSize-len(body)-len(" END\n"))...)
			body = append(body, []byte(" END\n")...)
			tmp := fmt.Sprintf("%s.tmp-%d", target, id)
			if err := writeSynced(tmp, body); err != nil {
				t.Fatal(err)
			}
			if i%2 == 1 {
				// The compaction's sequence: a second name first, then the
				// rename over the target.
				staging := target + ".live.tmp"
				_ = os.Remove(staging)
				if err := os.Link(tmp, staging); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(staging, target+".live"); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Rename(tmp, target); err != nil {
				t.Fatal(err)
			}
			replaced++
		}
		fmt.Printf("ATOMIC-MUTATE replacements=%d\n", replaced)

	default:
		t.Fatalf("unknown LOCKTEST_ROLE %q", role)
	}
}
