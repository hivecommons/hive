package dashboard

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// Linux widget keys (hivecommons/hive#23679).
//
// The macOS and iPhone widgets share the hive's single widget token
// (widget_token.go): setting either up again replaces it and silently
// disconnects the other. So that Linux widgets never disconnect anything and
// are never disconnected by anything, each exported Linux widget gets its own
// named key in a second, independent store:
//
//   - the store is /data/widget-keys.json, a set of hash-only records capped
//     at maxWidgetKeys; it never reads or writes widget-token.json, and the
//     legacy token's mint/rotate/revoke flow never touches it;
//   - keys carry their own prefix (hwk_), so a presented key is checked
//     against exactly one store;
//   - a key travels in the same X-Hive-Widget-Token header as the legacy
//     token (never Authorization: a hosted hive's hub treats any bearer as a
//     GitHub token) and is admitted on exactly the same read-only widget
//     paths, for GET/HEAD only, as a read-role identity;
//   - the plaintext is returned once, by the export that creates the key.
const (
	widgetKeyPrefix = "hwk_"
	widgetKeyBytes  = 32
	widgetKeyIDHex  = 8
	maxWidgetKeys   = 20
	// maxWidgetKeyNameRunes bounds an owner-given key name.
	maxWidgetKeyNameRunes = 64
	// widgetKeyActorPrefix marks a request authenticated by a Linux widget
	// key; the key id follows.
	widgetKeyActorPrefix = "widget-key:"
)

// widgetKeysPath is a package var so tests can point it at a temp dir.
var widgetKeysPath = "/data/widget-keys.json"

var widgetKeysMu sync.Mutex

// errWidgetKeyCap is returned when creating keys would pass maxWidgetKeys.
var errWidgetKeyCap = errors.New("widget key limit reached")

type widgetKeyRecord struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Target     string `json:"target"`
	Widget     string `json:"widget"`
	Hash       string `json:"hash"`
	CreatedAt  string `json:"createdAt"`
	CreatedBy  string `json:"createdBy,omitempty"`
	LastUsedAt string `json:"lastUsedAt,omitempty"`
}

type widgetKeyFile struct {
	Keys map[string]widgetKeyRecord `json:"keys"`
}

// widgetKeySpec asks for one new key.
type widgetKeySpec struct {
	Name   string
	Target string
	Widget string
}

// widgetKeyCreated is a new key: its record and its plaintext, which is never
// stored and never shown again.
type widgetKeyCreated struct {
	Record widgetKeyRecord
	Token  string
}

func loadWidgetKeys() (widgetKeyFile, error) {
	out := widgetKeyFile{Keys: map[string]widgetKeyRecord{}}
	data, err := os.ReadFile(widgetKeysPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return out, nil
		}
		return out, err
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return widgetKeyFile{}, fmt.Errorf("parse widget keys: %w", err)
	}
	if out.Keys == nil {
		out.Keys = map[string]widgetKeyRecord{}
	}
	return out, nil
}

func saveWidgetKeys(f widgetKeyFile) error {
	if err := os.MkdirAll(filepath.Dir(widgetKeysPath), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	tmp := widgetKeysPath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, widgetKeysPath)
}

// widgetKeyCount is the number of stored Linux keys.
func widgetKeyCount() (int, error) {
	f, err := loadWidgetKeys()
	if err != nil {
		return 0, err
	}
	return len(f.Keys), nil
}

// createWidgetKeys creates one key per spec, all or nothing, under one lock.
// It refuses with errWidgetKeyCap, writing nothing, when the store would pass
// maxWidgetKeys.
func createWidgetKeys(specs []widgetKeySpec, createdBy string, now time.Time) ([]widgetKeyCreated, error) {
	widgetKeysMu.Lock()
	defer widgetKeysMu.Unlock()
	f, err := loadWidgetKeys()
	if err != nil {
		return nil, err
	}
	if len(f.Keys)+len(specs) > maxWidgetKeys {
		return nil, errWidgetKeyCap
	}
	created := make([]widgetKeyCreated, 0, len(specs))
	stamp := now.UTC().Format(time.RFC3339)
	for _, spec := range specs {
		id := newWidgetKeyID(f)
		token := widgetKeyPrefix + randomHex(widgetKeyBytes)
		rec := widgetKeyRecord{
			ID:        id,
			Name:      spec.Name,
			Target:    spec.Target,
			Widget:    spec.Widget,
			Hash:      sha256Hex(token),
			CreatedAt: stamp,
			CreatedBy: createdBy,
		}
		f.Keys[id] = rec
		created = append(created, widgetKeyCreated{Record: rec, Token: token})
	}
	if err := saveWidgetKeys(f); err != nil {
		return nil, err
	}
	return created, nil
}

// newWidgetKeyID picks a key id not already in the store.
func newWidgetKeyID(f widgetKeyFile) string {
	for {
		id := "wk_" + randomHex(widgetKeyIDHex)
		if _, taken := f.Keys[id]; !taken {
			return id
		}
	}
}

// listWidgetKeys returns every Linux key, oldest first.
func listWidgetKeys() ([]widgetKeyRecord, error) {
	f, err := loadWidgetKeys()
	if err != nil {
		return nil, err
	}
	out := make([]widgetKeyRecord, 0, len(f.Keys))
	for _, rec := range f.Keys {
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt < out[j].CreatedAt
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// revokeWidgetKey deletes one key and reports whether it existed. Idempotent;
// every other key, and the legacy widget token, keep working.
func revokeWidgetKey(id string) (bool, error) {
	widgetKeysMu.Lock()
	defer widgetKeysMu.Unlock()
	f, err := loadWidgetKeys()
	if err != nil {
		return false, err
	}
	if _, ok := f.Keys[id]; !ok {
		return false, nil
	}
	delete(f.Keys, id)
	return true, saveWidgetKeys(f)
}

// validWidgetKey returns the record of a valid Linux key. It fails closed on
// any read or parse error, and on any value without the Linux key prefix (so
// the legacy token is never checked here).
func validWidgetKey(token string, now time.Time) (widgetKeyRecord, bool) {
	token = strings.TrimSpace(token)
	if !strings.HasPrefix(token, widgetKeyPrefix) || len(token) <= len(widgetKeyPrefix) {
		return widgetKeyRecord{}, false
	}
	hash := sha256Hex(token)
	f, err := loadWidgetKeys()
	if err != nil {
		return widgetKeyRecord{}, false
	}
	for _, rec := range f.Keys {
		if secureCompare(hash, rec.Hash) {
			touchWidgetKey(rec.ID, hash, now)
			return rec, true
		}
	}
	return widgetKeyRecord{}, false
}

// touchWidgetKey records when a key was last used. Best-effort and throttled
// like the legacy token. It re-reads the store under the lock and writes only
// when the same key is still there, so it can never bring back a key revoked
// concurrently.
func touchWidgetKey(id, hash string, now time.Time) {
	widgetKeysMu.Lock()
	defer widgetKeysMu.Unlock()
	f, err := loadWidgetKeys()
	if err != nil {
		return
	}
	rec, ok := f.Keys[id]
	if !ok || !secureCompare(hash, rec.Hash) {
		return
	}
	if last, err := time.Parse(time.RFC3339, rec.LastUsedAt); err == nil && now.Sub(last) < widgetTokenTouchInterval {
		return
	}
	rec.LastUsedAt = now.UTC().Format(time.RFC3339)
	f.Keys[id] = rec
	_ = saveWidgetKeys(f)
}

// linuxWidgetKeyAuthenticates is authenticate's hook for Linux widget keys:
// the same gate as widgetTokenAuthenticates (a GET/HEAD of a read-only widget
// path, with the key in X-Hive-Widget-Token only). On success it marks the
// request with a read-role identity naming the key.
func linuxWidgetKeyAuthenticates(r *http.Request) bool {
	if !widgetReadPathAllowed(r.URL.Path) {
		return false
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	rec, ok := validWidgetKey(r.Header.Get(widgetTokenHeader), time.Now())
	if !ok {
		return false
	}
	r.Header.Set("X-Hive-User", widgetKeyActorPrefix+rec.ID)
	r.Header.Set("X-Hive-Role", config.RoleRead)
	return true
}
