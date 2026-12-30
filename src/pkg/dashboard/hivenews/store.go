package hivenews

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/atomicfile"
)

// Store keeps published editions on the hive's data volume, one JSON file
// per UTC day under dir: hive-news/YYYY/MM/DD.json (hivecommons/hive#28901).
// A published edition never changes: Publish writes a day's file only when
// it does not exist and never overwrites one, so a later correction is a
// new story in a later edition.
//
// A store built with an empty dir keeps everything in memory only: no file
// is written, Load always misses and the archive list is empty. The
// dashboard uses that when the hive has no data volume.
type Store struct {
	dir string
}

// NewStore returns the store rooted at dir ("" = memory only).
func NewStore(dir string) *Store {
	return &Store{dir: dir}
}

// ErrAlreadyPublished is returned by Publish when the day's edition is
// already on disk: the store is append-only by design.
var ErrAlreadyPublished = errors.New("hive news edition already published")

// editionDayRE accepts the UTC day directories and file names the store
// writes: four digits, two digits, two digits.
var editionDayRE = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// DayPath returns the file path of a day's edition. day is truncated to
// its UTC midnight; the name is the UTC date.
func (s *Store) DayPath(day time.Time) string {
	if s == nil || s.dir == "" {
		return ""
	}
	d := day.UTC()
	return filepath.Join(s.dir, fmt.Sprintf("%04d", d.Year()), fmt.Sprintf("%02d", int(d.Month())), fmt.Sprintf("%02d", d.Day())+".json")
}

// Publish writes the edition unless the day already has one, in which case
// it returns ErrAlreadyPublished. The write is atomic (temp + rename), so
// a crash cannot leave a torn edition in the archive.
func (s *Store) Publish(ed Edition) error {
	if s == nil || s.dir == "" {
		return nil
	}
	day, err := time.Parse("2006-01-02", ed.Date)
	if err != nil {
		return fmt.Errorf("hive news edition has no valid date: %w", err)
	}
	path := s.DayPath(day)
	if _, err := os.Stat(path); err == nil {
		return ErrAlreadyPublished
	} else if !os.IsNotExist(err) {
		return err
	}
	data, err := json.MarshalIndent(ed, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return atomicfile.WriteFile(path, data, 0o644)
}

// Load reads a day's published edition. ok is false when the store has no
// such day.
func (s *Store) Load(day time.Time) (Edition, bool) {
	if s == nil || s.dir == "" {
		return Edition{}, false
	}
	data, err := os.ReadFile(s.DayPath(day))
	if err != nil {
		return Edition{}, false
	}
	var ed Edition
	if json.Unmarshal(data, &ed) != nil {
		return Edition{}, false
	}
	return ed, true
}

// Has reports whether a day's edition is published.
func (s *Store) Has(day time.Time) bool {
	if s == nil || s.dir == "" {
		return false
	}
	_, err := os.Stat(s.DayPath(day))
	return err == nil
}

// ArchiveDay is one row of the archive list: a published day with its
// headline and its counts.
type ArchiveDay struct {
	Date     string `json:"date"`
	Headline string `json:"headline"`
	Items    int    `json:"items"`
	Stories  int    `json:"stories"`
	Merged   int    `json:"merged"`
	Open     int    `json:"open"`
	Late     bool   `json:"late,omitempty"`
}

// Archive lists every published edition, newest first. A directory the
// store cannot read (or an unreadable file inside it) is skipped rather
// than failing the whole list: the archive shows what it can prove.
func (s *Store) Archive() []ArchiveDay {
	if s == nil || s.dir == "" {
		return nil
	}
	var out []ArchiveDay
	years, err := os.ReadDir(s.dir)
	if err != nil {
		return nil
	}
	for _, y := range years {
		if !y.IsDir() {
			continue
		}
		months, err := os.ReadDir(filepath.Join(s.dir, y.Name()))
		if err != nil {
			continue
		}
		for _, m := range months {
			if !m.IsDir() {
				continue
			}
			files, err := os.ReadDir(filepath.Join(s.dir, y.Name(), m.Name()))
			if err != nil {
				continue
			}
			for _, f := range files {
				if f.IsDir() || filepath.Ext(f.Name()) != ".json" {
					continue
				}
				day := y.Name() + "-" + m.Name() + "-" + strings.TrimSuffix(f.Name(), ".json")
				if !editionDayRE.MatchString(day) {
					continue
				}
				if row, ok := s.archiveRow(filepath.Join(s.dir, y.Name(), m.Name(), f.Name()), day); ok {
					out = append(out, row)
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Date > out[j].Date })
	return out
}

// archiveRow reads one edition file into its archive row.
func (s *Store) archiveRow(path, day string) (ArchiveDay, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return ArchiveDay{}, false
	}
	var ed Edition
	if json.Unmarshal(data, &ed) != nil {
		return ArchiveDay{}, false
	}
	row := ArchiveDay{Date: day, Items: ed.GeneratedFrom, Stories: len(ed.Stories), Late: ed.Late}
	for _, story := range ed.Stories {
		row.Merged += story.Merged
		row.Open += story.Open
		if story.ID == ed.Lead {
			row.Headline = story.Headline
		}
	}
	if row.Headline == "" {
		row.Headline = "A quiet day: nothing to report."
	}
	return row, true
}

// ParseDay parses a YYYY-MM-DD path parameter onto its UTC midnight.
func ParseDay(s string) (time.Time, error) {
	if !editionDayRE.MatchString(s) {
		return time.Time{}, fmt.Errorf("invalid date %q: want YYYY-MM-DD", s)
	}
	day, err := time.Parse("2006-01-02", s)
	if err != nil {
		return time.Time{}, err
	}
	return day, nil
}

// UTCDay returns the UTC calendar day of t.
func UTCDay(t time.Time) time.Time {
	u := t.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
}

// DayNumber returns the date string of a UTC midnight.
func DayNumber(day time.Time) string {
	d := day.UTC()
	return strconv.Itoa(d.Year()) + "-" + fmt.Sprintf("%02d", int(d.Month())) + "-" + fmt.Sprintf("%02d", d.Day())
}
