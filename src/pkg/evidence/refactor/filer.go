package refactor

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/hivecommons/hive/pkg/beads"
)

// FileOptions controls advisory refactor filing. The zero value is disabled.
// StoreDir must be the directory of the supplied quality bead store.
type FileOptions struct {
	Enabled   bool
	StoreDir  string
	WeeklyCap int
	Now       time.Time
}

const referencePrefix = "evidence-refactor:"

// filing is embedded in the external reference at creation, so a crash between
// Create and Update cannot erase the identity, cap accounting, or evidence.
type filing struct {
	Repo        string    `json:"repo"`
	File        string    `json:"file"`
	Function    string    `json:"function,omitempty"`
	EvidenceIDs []string  `json:"evidence_ids"`
	FiledAt     time.Time `json:"filed_at"`
	Score       int64     `json:"score"`
}

func reference(f filing) string {
	b, _ := json.Marshal(f)
	return referencePrefix + base64.RawURLEncoding.EncodeToString(b)
}

func parseReference(s string) (filing, bool) {
	var f filing
	if !strings.HasPrefix(s, referencePrefix) {
		return f, false
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(s, referencePrefix))
	if err != nil || json.Unmarshal(b, &f) != nil {
		return f, false
	}
	return f, true
}

func identity(repo, file, function string) string { return repo + "\x00" + file + "\x00" + function }

// File creates quality-lane tasks for the highest-scoring regressions, subject
// to one open task per location, deduplication of previously filed evidence,
// and a per-repository calendar-week cap. The returned slice contains only
// newly created beads. Callers must use the same store directory for every
// filer writing to that store.
func File(store *beads.Store, opts FileOptions, candidates []Candidate) ([]*beads.Bead, error) {
	if !opts.Enabled {
		return nil, nil
	}
	if store == nil || opts.StoreDir == "" {
		return nil, fmt.Errorf("refactor filing requires a store and its directory")
	}
	if opts.WeeklyCap < 0 {
		return nil, fmt.Errorf("weekly cap must not be negative")
	}
	cap := opts.WeeklyCap
	if cap == 0 {
		cap = 3
	}
	now := opts.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}

	lock, err := os.OpenFile(filepath.Join(opts.StoreDir, "refactor-filer.lock"), os.O_CREATE|os.O_RDWR, 0660)
	if err != nil {
		return nil, fmt.Errorf("open refactor filing lock: %w", err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return nil, fmt.Errorf("lock refactor filing: %w", err)
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)

	if err := store.Reload(); err != nil {
		return nil, fmt.Errorf("reload bead store: %w", err)
	}
	open := make(map[string]bool)
	filed := make(map[string][][]string)
	counts := make(map[string]int)
	seen := make(map[string]bool)
	year, week := now.ISOWeek()
	account := func(id, ref string, status beads.Status, live bool) error {
		if !strings.HasPrefix(ref, referencePrefix) {
			return nil
		}
		f, ok := parseReference(ref)
		if !ok || f.Repo == "" || f.File == "" || f.FiledAt.IsZero() {
			return fmt.Errorf("invalid refactor filing reference on bead %s", id)
		}
		if seen[id] {
			return nil
		}
		seen[id] = true
		key := identity(f.Repo, f.File, f.Function)
		filed[key] = append(filed[key], f.EvidenceIDs)
		if live && status != beads.StatusDone && status != beads.StatusClosed {
			open[key] = true
		}
		y, w := f.FiledAt.UTC().ISOWeek()
		if y == year && w == week {
			counts[f.Repo]++
		}
		return nil
	}
	var scanErr error
	store.ReadEach(beads.ListFilter{}, func(b *beads.Bead) {
		if scanErr == nil {
			scanErr = account(b.ID, b.ExternalRef, b.Status, true)
		}
	})
	if scanErr != nil {
		return nil, scanErr
	}
	// Read after the live snapshot: archive appends before removing a bead, so
	// a concurrent archive cannot disappear between the two observations.
	archive, err := os.Open(filepath.Join(opts.StoreDir, "archive.jsonl"))
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("open bead archive: %w", err)
	}
	if err == nil {
		scanner := bufio.NewScanner(archive)
		scanner.Buffer(make([]byte, 4096), 16*1024*1024)
		for scanner.Scan() {
			var b beads.ArchivedBead
			if err := json.Unmarshal(scanner.Bytes(), &b); err != nil {
				archive.Close()
				return nil, fmt.Errorf("decode bead archive: %w", err)
			}
			if err := account(b.ID, b.ExternalRef, b.Status, false); err != nil {
				archive.Close()
				return nil, err
			}
		}
		err = scanner.Err()
		archive.Close()
		if err != nil {
			return nil, fmt.Errorf("read bead archive: %w", err)
		}
	}

	ordered := append([]Candidate(nil), candidates...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Score > ordered[j].Score })
	var created []*beads.Bead
	for _, c := range ordered {
		if c.Repo == "" || c.File == "" || len(c.EvidenceIDs) == 0 {
			continue
		}
		key := identity(c.Repo, c.File, c.Function)
		if open[key] || counts[c.Repo] >= cap {
			continue
		}
		duplicate := false
		for _, evidence := range filed[key] {
			if slices.Equal(evidence, c.EvidenceIDs) {
				duplicate = true
				break
			}
		}
		if duplicate {
			continue
		}
		location := c.File
		if c.Function != "" {
			location += ":" + c.Function
		}
		f := filing{Repo: c.Repo, File: c.File, Function: c.Function, EvidenceIDs: c.EvidenceIDs, FiledAt: now, Score: c.Score}
		b, err := store.Create("[quality] Refactor complexity regression: "+location, beads.TypeTask, beads.PriorityMedium, "quality", reference(f))
		if err != nil {
			return created, fmt.Errorf("create refactor bead: %w", err)
		}
		created = append(created, b)
		open[key] = true
		counts[c.Repo]++
		notes := fmt.Sprintf("Repository: %s\nLocation: %s\nComplexity: %d → %d (regression %d); churn: %d; score: %d\nEvidence: %s\n\nDo no harm: preserve observable behavior and existing public interfaces; add or retain focused tests and avoid unrelated changes.", c.Repo, location, c.PreviousComplexity, c.Complexity, c.Regression, c.Churn, c.Score, strings.Join(c.EvidenceIDs, ", "))
		if err := store.Update(b.ID, func(b *beads.Bead) {
			b.Notes = notes
			if b.Metadata == nil {
				b.Metadata = make(map[string]interface{})
			}
			// The hive files this bead under the quality actor; stamp it so
			// kick outcomes do not count it as the quality agent's work.
			b.Metadata[beads.HiveFiledKey] = beads.HiveProvenance
			b.Metadata["evidence_ids"] = append([]string(nil), c.EvidenceIDs...)
			b.Metadata["repo"] = c.Repo
			b.Metadata["refactor_score"] = c.Score
		}); err != nil {
			return created, fmt.Errorf("update refactor bead %s: %w", b.ID, err)
		}
		// Update may refresh the store from disk, replacing the Create pointer.
		created[len(created)-1], err = store.Get(b.ID)
		if err != nil {
			return created, fmt.Errorf("read refactor bead %s: %w", b.ID, err)
		}
	}
	return created, nil
}
