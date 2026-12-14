package beads

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// ReadArchive calls fn for each record in the store's archive log, oldest
// first. A missing archive has no records. Lines that do not parse are
// skipped, as in loadRetired, and there is no line length limit.
func (s *Store) ReadArchive(fn func(ArchivedBead)) error {
	f, err := os.Open(filepath.Join(s.dir, archiveFileName))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("opening bead archive: %w", err)
	}
	defer func() { _ = f.Close() }() // read-only fd; nothing to lose on close error
	r := bufio.NewReader(f)
	for {
		raw, err := r.ReadString('\n')
		if line := bytes.TrimSpace([]byte(raw)); len(line) > 0 {
			var entry ArchivedBead
			if json.Unmarshal(line, &entry) == nil && entry.ID != "" {
				fn(entry)
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading bead archive: %w", err)
		}
	}
}
