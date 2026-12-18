package doctor

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrDailyCapExceeded is returned by DayLedger.Reserve when the day's budget
// is already spent. Filer turns it into a refusal that names the cap.
var ErrDailyCapExceeded = errors.New("hive doctor daily write cap reached")

// DayLedger records accepted doctor writes across runs sharing one local
// ledger for a hive ID.
//
// Reserve is the enforcement point, not Save-after-the-fact: a caller that
// reserves first and writes second cannot overrun the cap by crashing between
// the write and the count. A doctor run is a separate process, so an in-memory
// counter would hand every run a fresh daily budget; a ledger makes the cap
// real across runs and across concurrent runs.
type DayLedger interface {
	// Current returns the writes accepted on day for hiveID.
	Current(day, hiveID string) (int, error)
	// Reserve adds one to day's count for hiveID and returns the new count.
	// It returns ErrDailyCapExceeded when max is already reached.
	Reserve(day, hiveID string, max int) (int, error)
	// Release undoes one reservation when the write it guarded failed.
	Release(day, hiveID string) error
}

// dayRecord is the on-disk shape of FileLedger. HiveID is stored so a ledger
// file moved or shared between hives is refused rather than read as the wrong
// hive's budget.
type dayRecord struct {
	HiveID string `json:"hive_id"`
	Day    string `json:"day"`
	Writes int    `json:"writes"`
}

// FileLedger is a DayLedger stored as one small JSON file. A ClankeR runs on a
// contributor's machine, so the default path is under that user's home, never
// the hive container's /data.
type FileLedger struct {
	// HiveID scopes the ledger. Required: the record and the default filename
	// both carry it, so two hives cannot share one day count.
	HiveID string
	// Path overrides the default file location. Tests use it.
	Path string
}

// safeHiveName reduces a hive id to a filename-safe fragment.
func safeHiveName(hiveID string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(hiveID) {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-.")
	if out == "" {
		out = "hive"
	}
	return out
}

// path resolves the ledger file. The default lives under the contributor's
// home directory, one file per hive.
func (l FileLedger) path() string {
	if l.Path != "" {
		return l.Path
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		home = os.TempDir()
	}
	return filepath.Join(home, ".hive-doctor", "ledger-"+safeHiveName(l.HiveID)+".json")
}

// Current returns the recorded writes for day. A missing file is zero writes;
// an unreadable or malformed file is an error so the caller refuses rather
// than silently resetting the cap. A record for another hive is an error.
func (l FileLedger) Current(day, hiveID string) (int, error) {
	if err := l.checkHive(hiveID); err != nil {
		return 0, err
	}
	var writes int
	err := l.withLock(func() error {
		rec, err := l.readLocked()
		if err != nil {
			return err
		}
		if rec.Day == day {
			writes = rec.Writes
		}
		return nil
	})
	return writes, err
}

// Reserve takes one write from the day's budget under an exclusive lock.
func (l FileLedger) Reserve(day, hiveID string, max int) (int, error) {
	if err := l.checkHive(hiveID); err != nil {
		return 0, err
	}
	var writes int
	err := l.withLock(func() error {
		rec, err := l.readLocked()
		if err != nil {
			return err
		}
		if rec.Day == day {
			writes = rec.Writes
		} else {
			writes = 0
		}
		if writes >= max {
			return ErrDailyCapExceeded
		}
		writes++
		return l.writeLocked(day, writes)
	})
	return writes, err
}

// Release returns one reservation after a write failed.
func (l FileLedger) Release(day, hiveID string) error {
	if err := l.checkHive(hiveID); err != nil {
		return err
	}
	return l.withLock(func() error {
		rec, err := l.readLocked()
		if err != nil {
			return err
		}
		if rec.Day != day || rec.Writes == 0 {
			return nil
		}
		return l.writeLocked(day, rec.Writes-1)
	})
}

func (l FileLedger) checkHive(hiveID string) error {
	if strings.TrimSpace(l.HiveID) == "" {
		return errors.New("hive doctor ledger has no hive id")
	}
	if strings.TrimSpace(hiveID) == "" {
		return errors.New("hive doctor ledger reservation has no hive id")
	}
	if strings.TrimSpace(hiveID) != strings.TrimSpace(l.HiveID) {
		return fmt.Errorf("hive doctor ledger for %q refused a reservation for %q", l.HiveID, hiveID)
	}
	return nil
}

// readLocked reads the record. Callers must hold the lock.
func (l FileLedger) readLocked() (dayRecord, error) {
	// #nosec G304 -- the path is either the caller's explicit --ledger value or
	// a filename derived from the hive id under the user's home directory.
	b, err := os.ReadFile(l.path())
	if err != nil {
		if os.IsNotExist(err) {
			return dayRecord{HiveID: l.HiveID}, nil
		}
		return dayRecord{}, err
	}
	var rec dayRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		return dayRecord{}, err
	}
	if rec.HiveID != "" && rec.HiveID != l.HiveID {
		return dayRecord{}, fmt.Errorf("hive doctor ledger file %s belongs to hive %q, not %q", l.path(), rec.HiveID, l.HiveID)
	}
	return rec, nil
}

// writeLocked replaces the record atomically: a unique temp file in the same
// directory, then rename, so a crash cannot leave a half-written ledger that
// blocks every later run. Callers must hold the lock.
func (l FileLedger) writeLocked(day string, writes int) error {
	path := l.path()
	b, err := json.Marshal(dayRecord{HiveID: l.HiveID, Day: day, Writes: writes})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".ledger-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, path)
}

// withLock runs fn while holding an exclusive lock on the ledger's lock file.
// The lock serialises concurrent doctor runs on the same machine, which is
// what stops two runs from both reading nine writes and both reserving the
// tenth.
func (l FileLedger) withLock(fn func() error) error {
	path := l.path()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	if err := lockFile(lock); err != nil {
		return err
	}
	defer func() { _ = unlockFile(lock) }()
	return fn()
}
