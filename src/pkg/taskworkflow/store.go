package taskworkflow

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Store layout under Root (design "Persistence"):
//
//	task-workflows/defs/<name>.json           a saved Definition
//	task-workflows/runs/<name>/<run_id>.json  one Run
//
// Every file carries schema_version and is written atomically (temp file,
// fsync, rename), as pkg/workflowmodel/store does.
const (
	// EnvDataDir overrides the data root (test seam and relocation).
	EnvDataDir = "HIVE_TASK_WORKFLOWS_DATA_DIR"
	// DefaultDataRoot is the spoke data volume.
	DefaultDataRoot = "/data"
	// Subdir is the store's directory under the root.
	Subdir = "task-workflows"

	dirMode  = 0o750
	fileMode = 0o640
)

// Store errors.
var (
	ErrNotFound   = errors.New("task workflow not found")
	ErrRunUnknown = errors.New("task workflow run not found")
	ErrBadRunID   = errors.New("bad run id")
	// ErrExists is CreateDefinition's refusal: the name is taken.
	ErrExists = errors.New("a task workflow with this name already exists")
)

var runIDRe = regexp.MustCompile(`^r-[0-9]{8}-[0-9]{6}-[0-9a-f]{8}$`)

// DataRoot resolves the root: EnvDataDir, else configured, else
// DefaultDataRoot.
func DataRoot(configured string) string {
	if v := strings.TrimSpace(os.Getenv(EnvDataDir)); v != "" {
		return v
	}
	if strings.TrimSpace(configured) != "" {
		return configured
	}
	return DefaultDataRoot
}

// Store persists definitions and runs. Safe for concurrent use.
type Store struct {
	root string
	mu   sync.Mutex
}

// OpenStore returns a Store under root (the data dir). Nothing is created
// until the first write.
func OpenStore(root string) *Store { return &Store{root: filepath.Join(root, Subdir)} }

// Dir is the store's directory.
func (s *Store) Dir() string { return s.root }

func (s *Store) defPath(name string) string { return filepath.Join(s.root, "defs", name+".json") }

func (s *Store) runDir(name string) string { return filepath.Join(s.root, "runs", name) }

func (s *Store) runPath(name, id string) string { return filepath.Join(s.runDir(name), id+".json") }

// NewRunID returns a sortable, unique run id: r-YYYYMMDD-HHMMSS-<8 hex>.
func NewRunID(now time.Time) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return "r-" + now.UTC().Format("20060102-150405") + "-" + hex.EncodeToString(b[:])
}

// ValidRunID reports whether id has the NewRunID shape, so it is safe in a
// path.
func ValidRunID(id string) bool { return runIDRe.MatchString(id) }

// SaveDefinition writes d, bumping its revision over the stored one.
func (s *Store) SaveDefinition(d *Definition) error {
	if !validName(d.Name) {
		return fmt.Errorf("%w: bad name %q", ErrNotFound, d.Name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, err := s.readDefinition(d.Name)
	switch {
	case err == nil:
		d.Revision = prev.Revision + 1
	case errors.Is(err, ErrNotFound):
		d.Revision = 1
	default:
		return err
	}
	d.SchemaVersion = SchemaVersion
	d.Hash = Hash(&d.Workflow)
	return writeJSONAtomic(s.defPath(d.Name), d)
}

// CreateDefinition writes d only if no definition has its name; the check
// and the write happen under one lock, so it never replaces a workflow.
func (s *Store) CreateDefinition(d *Definition) error {
	if !idRe.MatchString(d.Name) || ReservedName(d.Name) {
		return fmt.Errorf("%w: bad name %q", ErrNotFound, d.Name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.readDefinition(d.Name)
	switch {
	case err == nil:
		return ErrExists
	case !errors.Is(err, ErrNotFound):
		return err
	}
	d.Revision = 1
	d.SchemaVersion = SchemaVersion
	d.Hash = Hash(&d.Workflow)
	return writeJSONAtomic(s.defPath(d.Name), d)
}

// Definition reads one definition.
func (s *Store) Definition(name string) (*Definition, error) {
	if !validName(name) {
		return nil, ErrNotFound
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readDefinition(name)
}

func (s *Store) readDefinition(name string) (*Definition, error) {
	b, err := os.ReadFile(s.defPath(name))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var d Definition
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, fmt.Errorf("task workflow %s: %w", name, err)
	}
	return &d, nil
}

// Definitions lists every saved definition, by name. An unreadable file is
// skipped rather than hiding the rest.
func (s *Store) Definitions() ([]*Definition, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := os.ReadDir(filepath.Join(s.root, "defs"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []*Definition
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || e.IsDir() || !validName(name) {
			continue
		}
		if d, err := s.readDefinition(name); err == nil {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// DeleteDefinition removes a definition. Its runs are kept until retention
// prunes them.
func (s *Store) DeleteDefinition(name string) error {
	if !validName(name) {
		return ErrNotFound
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	err := os.Remove(s.defPath(name))
	if errors.Is(err, os.ErrNotExist) {
		return ErrNotFound
	}
	return err
}

// SaveRun writes a run.
func (s *Store) SaveRun(r *Run) error {
	if !validName(r.Workflow) || !ValidRunID(r.ID) {
		return ErrBadRunID
	}
	r.SchemaVersion = SchemaVersion
	s.mu.Lock()
	defer s.mu.Unlock()
	return writeJSONAtomic(s.runPath(r.Workflow, r.ID), r)
}

// UpdateRun applies fn to a stored run and writes it back, under the store
// lock, only if the run file still exists. A run pruned in the meantime
// stays pruned.
func (s *Store) UpdateRun(name, id string, fn func(*Run)) error {
	if !idRe.MatchString(name) || !ValidRunID(id) {
		return ErrRunUnknown
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	path := s.runPath(name, id)
	r, err := s.readRun(path)
	if err != nil {
		return err
	}
	fn(r)
	r.SchemaVersion = SchemaVersion
	return writeJSONAtomic(path, r)
}

// Run reads one run.
func (s *Store) Run(name, id string) (*Run, error) {
	if !validName(name) || !ValidRunID(id) {
		return nil, ErrRunUnknown
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readRun(s.runPath(name, id))
}

func (s *Store) readRun(path string) (*Run, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrRunUnknown
	}
	if err != nil {
		return nil, err
	}
	var r Run
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("task workflow run %s: %w", filepath.Base(path), err)
	}
	return &r, nil
}

// Runs lists a workflow's runs, newest first.
func (s *Store) Runs(name string) ([]*Run, error) {
	if !validName(name) {
		return nil, ErrNotFound
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runsLocked(name)
}

func (s *Store) runsLocked(name string) ([]*Run, error) {
	entries, err := os.ReadDir(s.runDir(name))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []*Run
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || e.IsDir() || !ValidRunID(id) {
			continue
		}
		if r, err := s.readRun(filepath.Join(s.runDir(name), e.Name())); err == nil {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out, nil
}

// ActiveRuns returns every run that has not ended, across workflows, oldest
// first.
func (s *Store) ActiveRuns() ([]*Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := os.ReadDir(filepath.Join(s.root, "runs"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []*Run
	for _, e := range entries {
		if !e.IsDir() || !validName(e.Name()) {
			continue
		}
		runs, err := s.runsLocked(e.Name())
		if err != nil {
			continue
		}
		for _, r := range runs {
			if !r.Status.Terminal() {
				out = append(out, r)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Prune removes a workflow's finished runs beyond keep (newest kept) or
// finished before now minus maxAge. Active runs are never pruned. It returns
// how many runs it removed.
func (s *Store) Prune(name string, keep int, maxAge time.Duration, now time.Time) (int, error) {
	if !validName(name) {
		return 0, ErrNotFound
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	runs, err := s.runsLocked(name)
	if err != nil {
		return 0, err
	}
	removed, finished := 0, 0
	for _, r := range runs {
		if !r.Status.Terminal() {
			continue
		}
		finished++
		old := r.FinishedAt != nil && maxAge > 0 && now.Sub(*r.FinishedAt) > maxAge
		if (keep > 0 && finished > keep) || old {
			if err := os.Remove(s.runPath(name, r.ID)); err == nil {
				removed++
			}
		}
	}
	return removed, nil
}

// writeJSONAtomic writes v as indented JSON to path through a temp file in
// the same directory, fsynced and renamed into place.
func writeJSONAtomic(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), dirMode); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(append(b, '\n')); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(fileMode); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	ok = true
	return nil
}

// validName reports whether name can name a stored workflow: the id shape,
// and not a word the API reserves for its own routes ("hooks", "validate").
func validName(name string) bool { return idRe.MatchString(name) && !ReservedName(name) }
