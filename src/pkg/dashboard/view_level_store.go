package dashboard

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// dashboardViewLevelsPath is where each account's chosen view level persists;
// tests point it at a temp file.
var dashboardViewLevelsPath = "/data/dashboard-view-levels.json"

// viewLevelStore keeps the view level (experience tier) each account chose, so
// every browser that account signs in with shows the same menu
// (hivecommons/hive#28959).
type viewLevelStore struct {
	mu     sync.Mutex
	path   string
	loaded bool
	// unread is set while the file cannot be read, so that is logged once.
	unread bool
	levels map[string]string
}

func newViewLevelStore(path string) *viewLevelStore {
	return &viewLevelStore{path: path, levels: map[string]string{}}
}

// load reads the file on first use. Only a file that is not there counts as
// empty: saving over one that could not be read would drop everybody's choice.
func (st *viewLevelStore) load() error {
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
func (st *viewLevelStore) Get(login string) (string, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if err := st.load(); err != nil {
		return "", err
	}
	return st.levels[strings.ToLower(login)], nil
}

// Set saves the account's choice; a failed write leaves the old one in place.
func (st *viewLevelStore) Set(login, tier string) error {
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

func (st *viewLevelStore) persist() error {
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
