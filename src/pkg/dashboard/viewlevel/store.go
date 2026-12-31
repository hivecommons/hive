// Package viewlevel keeps the view level (experience tier) each account
// chose, so every browser that account signs in with shows the same menu
// (hivecommons/hive#28959). It is a subpackage of pkg/dashboard on purpose:
// the Server type must not grow a field, a method and a root file per
// feature (shape_admission_test.go, hivecommons/hive#28368), so the store
// and the route handlers live here and server.go wires them through the
// signed-in-account closure.
package viewlevel

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// DefaultPath is where each account's chosen view level persists.
var DefaultPath = "/data/dashboard-view-levels.json"

// Store keeps the view level (experience tier) each account chose.
type Store struct {
	mu     sync.Mutex
	path   string
	loaded bool
	// unread is set while the file cannot be read, so that is logged once.
	unread bool
	levels map[string]string
}

// New returns a store persisting to path. An empty path keeps everything in
// memory, which tests use to see a choice survive a "restart" of the store.
func New(path string) *Store {
	return &Store{path: path, levels: map[string]string{}}
}

var (
	defaultMu    sync.Mutex
	defaultStore *Store
)

// Default returns the store the dashboard's view-level routes serve,
// creating it from DefaultPath on first use.
func Default() *Store {
	defaultMu.Lock()
	defer defaultMu.Unlock()
	if defaultStore == nil {
		defaultStore = New(DefaultPath)
	}
	return defaultStore
}

// SetDefault replaces the store the routes serve; nil restores the lazy
// DefaultPath one. Tests point the routes at a temp file with it.
func SetDefault(st *Store) {
	defaultMu.Lock()
	defer defaultMu.Unlock()
	defaultStore = st
}

// load reads the file on first use. Only a file that is not there counts as
// empty: saving over one that could not be read would drop everybody's choice.
func (st *Store) load() error {
	if st.loaded || st.path == "" {
		return nil
	}
	data, err := os.ReadFile(st.path)
	if errors.Is(err, os.ErrNotExist) {
		st.loaded = true
		return nil
	}
	if err != nil {
		if !st.unread {
			slog.Warn("saved view levels cannot be read; trying again on the next request", "path", st.path, "error", err)
		}
		st.unread = true
		return err
	}
	st.unread = false
	var levels map[string]string
	if err := json.Unmarshal(data, &levels); err != nil {
		slog.Warn("saved view levels are not valid JSON; starting empty", "path", st.path, "error", err)
	} else if levels != nil {
		st.levels = levels
	}
	st.loaded = true
	return nil
}

// Get returns the account's chosen level, "" when it never chose one.
func (st *Store) Get(login string) (string, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if err := st.load(); err != nil {
		return "", err
	}
	return st.levels[strings.ToLower(login)], nil
}

// Set saves the account's choice; a failed write leaves the old one in place.
func (st *Store) Set(login, tier string) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if err := st.load(); err != nil {
		return err
	}
	login = strings.ToLower(login)
	previous, had := st.levels[login]
	st.levels[login] = tier
	if err := st.persist(); err != nil {
		if had {
			st.levels[login] = previous
		} else {
			delete(st.levels, login)
		}
		return err
	}
	return nil
}

func (st *Store) persist() error {
	if st.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(st.path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(st.levels, "", "  ")
	if err != nil {
		return err
	}
	tmp := st.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, st.path)
}
