package doctor

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// DayLedger persists one hive's accepted doctor writes for a UTC day. It is an
// interface because the daily cap is only real if it survives the process: a
// doctor run is a separate process, so an in-memory counter would hand every
// run a fresh daily budget. A caller that omits a ledger gets the per-run cap
// only; a caller that supplies one gets the per-day cap across runs.
type DayLedger interface {
	// Load returns the writes already accepted on day (YYYY-MM-DD).
	Load(day string) (int, error)
	// Save records the writes accepted on day.
	Save(day string, writes int) error
}

// dayRecord is the on-disk shape of FileLedger.
type dayRecord struct {
	Day    string `json:"day"`
	Writes int    `json:"writes"`
}

// FileLedger is a DayLedger stored as one small JSON file, so a doctor run on
// a contributor's machine keeps its daily budget across runs. The zero value
// uses DefaultLedgerPath; tests point Path at a temp file.
type FileLedger struct {
	Path string
}

// DefaultLedgerPath is where a relay keeps the doctor's daily count when it
// does not choose a path: under the hive data directory, beside the other
// per-hive state the relay reads.
const DefaultLedgerPath = "/data/hive-doctor-ledger.json"

func (l FileLedger) path() string {
	if l.Path != "" {
		return l.Path
	}
	return DefaultLedgerPath
}

// Load returns the recorded writes for day. A missing file is zero writes, not
// an error; an unreadable or malformed file IS an error so the caller can
// refuse rather than silently reset the daily budget.
func (l FileLedger) Load(day string) (int, error) {
	b, err := os.ReadFile(l.path())
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	var rec dayRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		return 0, err
	}
	if rec.Day != day {
		return 0, nil
	}
	return rec.Writes, nil
}

// Save replaces the record with day and writes.
func (l FileLedger) Save(day string, writes int) error {
	path := l.path()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.Marshal(dayRecord{Day: day, Writes: writes})
	if err != nil {
		return err
	}
	// Write to a temp file and rename so a crashed run cannot leave a
	// half-written ledger that reads as malformed and blocks every later run.
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
