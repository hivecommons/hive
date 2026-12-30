package hivenews

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/atomicfile"
)

// ErrAlreadyPublished is returned by Publish when an edition for that date
// is already in the archive: a published edition is never changed
// (#28901 rule 6).
var ErrAlreadyPublished = errors.New("hive news edition already published")

// Store is the archive of published editions on the data volume, one JSON
// file per day under dir (hive-news/YYYY/MM/DD.json). A Store with an empty
// dir keeps editions in memory only, mirroring how the merged ledger
// degrades when the hive has no data volume. The zero value is unusable;
// use NewStore.
type Store struct {
	dir string

	mu       sync.Mutex
	inMemory map[string]*Edition
}

// NewStore returns a store rooted at dir ("" for memory only).
func NewStore(dir string) *Store {
	return &Store{dir: dir, inMemory: map[string]*Edition{}}
}

// Dir reports the store's root directory ("" when memory only).
func (s *Store) Dir() string { return s.dir }

// editionPath returns the archive path for a YYYY-MM-DD date.
func (s *Store) editionPath(date string) string {
	y, m, d, ok := splitDate(date)
	if !ok {
		return ""
	}
	return filepath.Join(s.dir, y, m, d+".json")
}

// splitDate splits a YYYY-MM-DD date into its parts.
func splitDate(date string) (year, month, day string, ok bool) {
	parts := strings.Split(date, "-")
	if len(parts) != 3 || len(parts[0]) != 4 || len(parts[1]) != 2 || len(parts[2]) != 2 {
		return "", "", "", false
	}
	for _, p := range parts {
		for _, c := range p {
			if c < '0' || c > '9' {
				return "", "", "", false
			}
		}
	}
	return parts[0], parts[1], parts[2], true
}

// Publish writes the edition to the archive, once. A second Publish for
// the same date fails with ErrAlreadyPublished and leaves the stored
// edition untouched, so a catch-up loop re-running after a crash cannot
// rewrite history. The write is atomic (temp file, fsync, rename).
func (s *Store) Publish(e *Edition) error {
	if e == nil {
		return errors.New("hive news: nil edition")
	}
	if _, _, _, ok := splitDate(e.Date); !ok {
		return fmt.Errorf("hive news: edition date %q is not YYYY-MM-DD", e.Date)
	}
	if e.OnDemand {
		return errors.New("hive news: on-demand editions are not archived")
	}
	data, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return fmt.Errorf("hive news: marshalling edition %s: %w", e.Date, err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dir == "" {
		if _, exists := s.inMemory[e.Date]; exists {
			return ErrAlreadyPublished
		}
		s.inMemory[e.Date] = e
		return nil
	}
	path := s.editionPath(e.Date)
	if _, err := os.Stat(path); err == nil {
		return ErrAlreadyPublished
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("hive news: stating %s: %w", path, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("hive news: creating %s: %w", filepath.Dir(path), err)
	}
	if err := atomicfile.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("hive news: writing %s: %w", path, err)
	}
	return nil
}

// Load returns the published edition for a YYYY-MM-DD date, or an error
// wrapping os.ErrNotExist when the archive has none.
func (s *Store) Load(date string) (*Edition, error) {
	if _, _, _, ok := splitDate(date); !ok {
		return nil, fmt.Errorf("hive news: edition date %q is not YYYY-MM-DD", date)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dir == "" {
		e, ok := s.inMemory[date]
		if !ok {
			return nil, fmt.Errorf("hive news: edition %s: %w", date, os.ErrNotExist)
		}
		return e, nil
	}
	data, err := os.ReadFile(s.editionPath(date))
	if err != nil {
		return nil, fmt.Errorf("hive news: edition %s: %w", date, err)
	}
	var e Edition
	if err := json.Unmarshal(data, &e); err != nil {
		return nil, fmt.Errorf("hive news: edition %s: %w", date, err)
	}
	// Older entries without newer fields still load (zero values).
	return &e, nil
}

// Has reports whether an edition for the date is archived.
func (s *Store) Has(date string) bool {
	_, err := s.Load(date)
	return err == nil
}

// List returns the archived dates, newest first. Unparsable file names are
// skipped rather than failing the whole archive.
func (s *Store) List() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dir == "" {
		out := make([]string, 0, len(s.inMemory))
		for date := range s.inMemory {
			out = append(out, date)
		}
		sort.Sort(sort.Reverse(sort.StringSlice(out)))
		return out
	}
	var out []string
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil
	}
	for _, year := range entries {
		if !year.IsDir() || !isDigits(year.Name()) || len(year.Name()) != 4 {
			continue
		}
		months, err := os.ReadDir(filepath.Join(s.dir, year.Name()))
		if err != nil {
			continue
		}
		for _, month := range months {
			if !month.IsDir() || !isDigits(month.Name()) || len(month.Name()) != 2 {
				continue
			}
			days, err := os.ReadDir(filepath.Join(s.dir, year.Name(), month.Name()))
			if err != nil {
				continue
			}
			for _, day := range days {
				name := day.Name()
				if day.IsDir() || !strings.HasSuffix(name, ".json") {
					continue
				}
				date := year.Name() + "-" + month.Name() + "-" + strings.TrimSuffix(name, ".json")
				if len(date) != 10 {
					continue
				}
				out = append(out, date)
			}
		}
	}
	// Dates are YYYY-MM-DD so a plain string sort is chronological.
	sort.Sort(sort.Reverse(sort.StringSlice(out)))
	return out
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// Latest returns the newest archived edition, or (nil, os.ErrNotExist).
func (s *Store) Latest() (*Edition, error) {
	for _, date := range s.List() {
		return s.Load(date)
	}
	return nil, os.ErrNotExist
}

// UTCDayStart returns the UTC midnight that starts t's day.
func UTCDayStart(t time.Time) time.Time {
	u := t.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
}
