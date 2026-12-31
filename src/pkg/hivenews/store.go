package hivenews

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/atomicfile"
)

const (
	storeDirMode  = 0o755
	storeFileMode = 0o644
	fileSuffix    = ".json"
)

var (
	// ErrPublished is returned when the day already has an edition.
	ErrPublished = errors.New("this day's edition is already published")
	// ErrNotFound is returned for a day without an edition.
	ErrNotFound = errors.New("no edition for this day")
	// ErrBadDate is returned for a date that is not a real YYYY-MM-DD day.
	ErrBadDate = errors.New("not a date")
)

// Store keeps one file per edition under dir/YYYY/MM/DD.json. The files are
// the only state, so a restart changes nothing. Safe for concurrent use.
type Store struct {
	dir string

	mu sync.Mutex
	// archive holds the archive line of every edition read so far. An
	// edition does not change, so an entry is never read again.
	archive map[string]Summary
}

// NewStore keeps editions under dir. The directory is made with the first
// edition.
func NewStore(dir string) *Store {
	return &Store{dir: dir, archive: map[string]Summary{}}
}

func (s *Store) path(date string) (string, error) {
	t, err := time.Parse(DateLayout, date)
	if err != nil {
		return "", fmt.Errorf("%w: %q", ErrBadDate, date)
	}
	return filepath.Join(s.dir, t.Format("2006"), t.Format("01"), t.Format("02")+fileSuffix), nil
}

// Has reports whether the day has an edition.
func (s *Store) Has(date string) bool {
	path, err := s.path(date)
	if err != nil {
		return false
	}
	_, err = os.Stat(path)
	return err == nil
}

// Publish stores an edition. A day that has one keeps it: ErrPublished.
func (s *Store) Publish(e Edition) error {
	path, err := s.path(e.Date)
	if err != nil {
		return err
	}
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(path), storeDirMode); err != nil {
		return err
	}
	// The finished file is put in place with a link, which fails when the
	// day is taken: two processes that overlap during an update cannot
	// replace each other's edition.
	tmp := fmt.Sprintf("%s.%d.new", path, os.Getpid())
	if err := atomicfile.WriteFile(tmp, data, storeFileMode); err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp) }()
	if err := os.Link(tmp, path); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return ErrPublished
		}
		return err
	}
	atomicfile.SyncDir(filepath.Dir(path))
	s.archive[e.Date] = e.Summary()
	return nil
}

// Get reads one edition.
func (s *Store) Get(date string) (Edition, error) {
	path, err := s.path(date)
	if err != nil {
		return Edition{}, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Edition{}, ErrNotFound
	}
	if err != nil {
		return Edition{}, err
	}
	var e Edition
	if err := json.Unmarshal(data, &e); err != nil {
		return Edition{}, fmt.Errorf("edition %s cannot be read: %w", date, err)
	}
	return e, nil
}

// Newest reads the newest edition that can be read, looking through archive
// (as Archive returned it). One damaged file must not empty the front page:
// the page then shows the edition before it, under that edition's own date,
// and the archive line of the damaged day says it cannot be read. ok is false
// when there is no edition to show.
func (s *Store) Newest(archive []Summary) (e Edition, ok bool) {
	for _, line := range archive {
		if e, err := s.Get(line.Date); err == nil {
			return e, true
		}
	}
	return Edition{}, false
}

// Archive lists every edition, newest first. A file that cannot be read is
// listed by its date with a headline that says so, not left out.
func (s *Store) Archive() ([]Summary, error) {
	files, err := filepath.Glob(filepath.Join(s.dir, "[0-9][0-9][0-9][0-9]", "[0-9][0-9]", "[0-9][0-9]"+fileSuffix))
	if err != nil {
		return nil, err
	}
	out := make([]Summary, 0, len(files))
	for _, f := range files {
		month := filepath.Dir(f)
		date := filepath.Base(filepath.Dir(month)) + "-" + filepath.Base(month) + "-" + strings.TrimSuffix(filepath.Base(f), fileSuffix)
		if _, err := s.path(date); err != nil {
			continue
		}
		s.mu.Lock()
		line, ok := s.archive[date]
		s.mu.Unlock()
		if !ok {
			e, err := s.Get(date)
			if err != nil {
				out = append(out, Summary{Date: date, Headline: "This edition cannot be read"})
				continue
			}
			line = e.Summary()
			s.mu.Lock()
			s.archive[date] = line
			s.mu.Unlock()
		}
		out = append(out, line)
	}
	slices.SortFunc(out, func(a, b Summary) int { return strings.Compare(b.Date, a.Date) })
	return out, nil
}

// imageDir is where an edition's pictures are copied: next to the editions,
// outside the year folders the archive lists.
func (s *Store) imageDir(date string) (string, error) {
	t, err := time.Parse(DateLayout, date)
	if err != nil {
		return "", fmt.Errorf("%w: %q", ErrBadDate, date)
	}
	return filepath.Join(s.dir, "images", t.Format(DateLayout)), nil
}

// SaveImage keeps a copy. The same content under the same name is kept once.
func (s *Store) SaveImage(date, file string, data []byte) error {
	dir, err := s.imageDir(date)
	if err != nil || !ImageFileName.MatchString(file) {
		return fmt.Errorf("not a picture name: %q", file)
	}
	if err := os.MkdirAll(dir, storeDirMode); err != nil {
		return err
	}
	return atomicfile.WriteFile(filepath.Join(dir, file), data, storeFileMode)
}

// Image reads a copy; ErrNotFound when there is none.
func (s *Store) Image(date, file string) ([]byte, error) {
	dir, err := s.imageDir(date)
	if err != nil || !ImageFileName.MatchString(file) {
		return nil, ErrNotFound
	}
	data, err := os.ReadFile(filepath.Join(dir, file))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	return data, err
}

// ImageBytes is the space every copy uses.
func (s *Store) ImageBytes() (int64, error) {
	var total int64
	err := filepath.WalkDir(filepath.Join(s.dir, "images"), func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total, err
}
