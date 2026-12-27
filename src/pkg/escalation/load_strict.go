package escalation

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// LoadStrict reads the ledger at path like Load, but reports a ledger that
// exists and cannot be read or parsed. It is for a caller about to undo an
// escalation, where Load's empty store would read as "nobody escalated". A
// missing file is not an error: no sweep has recorded anything yet.
func LoadStrict(path string) (*Store, error) {
	s := &Store{path: path, entries: map[string]*Entry{}}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the escalation ledger: %w", err)
	}
	var m map[string]*Entry
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parsing the escalation ledger: %w", err)
	}
	if m != nil {
		s.entries = m
	}
	return s, nil
}
