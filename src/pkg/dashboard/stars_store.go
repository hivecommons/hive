package dashboard

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// dashboardStarsPath is where per-user Activity Monitor stars persist; tests
// point it at a temp file (or "" for memory only).
var dashboardStarsPath = "/data/dashboard-stars.json"

// maxStarsPerUser caps one user's stars so the file stays small.
const maxStarsPerUser = 500

var starKeyRe = regexp.MustCompile(`^[a-z0-9_.-]+/[a-z0-9_.-]+#[1-9][0-9]{0,9}$`)

// normalizeStarKey lowercases and trims a key; "" means invalid.
func normalizeStarKey(k string) string {
	k = strings.ToLower(strings.TrimSpace(k))
	if !starKeyRe.MatchString(k) {
		return ""
	}
	return k
}

type starStore struct {
	mu     sync.Mutex
	path   string
	loaded bool
	// unread is set while the file cannot be read, so that is logged once and
	// not on every read of the store.
	unread bool
	items  map[string][]string
	// roles is the role the request path last established for each starring
	// user (priority_items.go); it decides whose stars reorder the hive's
	// work when the access list does not name the user.
	rolesLoaded bool
	roles       map[string]starRoleSeen
	// inherited is the last stage-tracker build's index of the reasons a pull
	// request takes from the open issues it closes, keyed by
	// github.PriorityItemKey (priority_items.go). It is replaced whole and
	// never changed after it is stored.
	inherited map[string][]string
	// issueOpened is the same build's index of when the oldest open issue each
	// pull request closes was opened.
	issueOpened map[string]time.Time
}

func newStarStore(path string) *starStore {
	return &starStore{path: path, items: map[string][]string{}}
}

// load reads the file on first use. Only a file that is not there counts as
// empty: any other read error (the volume right after a restart) is returned
// and the next call reads again, because saving over an unread file would drop
// everyone's keys (hivecommons/hive#28262).
func (st *starStore) load() error {
	if st.loaded {
		return nil
	}
	if st.path == "" {
		st.loaded = true
		return nil
	}
	data, err := os.ReadFile(st.path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		if !st.unread {
			slog.Warn("saved stars or dismissals cannot be read; showing none until they can", "path", st.path, "error", err)
		}
		st.unread = true
		return err
	}
	st.loaded, st.unread = true, false
	var items map[string][]string
	if json.Unmarshal(data, &items) == nil && items != nil {
		st.items = items
	}
	return nil
}

func (st *starStore) persist() error {
	if st.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(st.path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(st.items, "", "  ")
	if err != nil {
		return err
	}
	tmp := st.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, st.path)
}

// List returns a copy of login's stars, sorted.
func (st *starStore) List(login string) []string {
	st.mu.Lock()
	defer st.mu.Unlock()
	_ = st.load() // load logged it: this lists nothing, and the next call reads again
	out := append([]string{}, st.items[strings.ToLower(login)]...)
	sort.Strings(out)
	return out
}

// errStarLimit is returned when adding would exceed maxStarsPerUser.
var errStarLimit = &starLimitError{}

type starLimitError struct{}

func (*starLimitError) Error() string { return "star limit reached (500)" }

// Set stars or unstars key for login and returns the new sorted list.
func (st *starStore) Set(login, key string, starred bool) ([]string, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if err := st.load(); err != nil {
		return nil, err
	}
	login = strings.ToLower(login)
	previous := st.items[login]
	cur := append([]string{}, previous...)
	idx := -1
	for i, k := range cur {
		if k == key {
			idx = i
			break
		}
	}
	switch {
	case starred && idx < 0:
		if len(cur) >= maxStarsPerUser {
			return nil, errStarLimit
		}
		cur = append(cur, key)
	case !starred && idx >= 0:
		cur = append(cur[:idx], cur[idx+1:]...)
	}
	if len(cur) == 0 {
		delete(st.items, login)
	} else {
		st.items[login] = cur
	}
	if err := st.persist(); err != nil {
		if len(previous) == 0 {
			delete(st.items, login)
		} else {
			st.items[login] = previous
		}
		return nil, err
	}
	out := append([]string{}, cur...)
	sort.Strings(out)
	return out, nil
}
