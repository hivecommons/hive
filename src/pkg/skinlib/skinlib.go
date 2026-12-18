// Package skinlib is the spoke's marketplace-install store (RFC #22969,
// S-38): verified marketplace skins saved under the hive's data dir, an
// index of what is installed, and the rollback/auto-update bookkeeping
// around them.
//
// Layout under Root (the hive data dir):
//
//	skinmarketplace/<owner>/<slug>/<version>.hiveskin.json  the verified bundle bytes
//	skinmarketplace/index.json                              install records
//	skinmarketplace/apply-failures.json                     unreported apply failures
//
// The subtree is deliberately separate from the local skin library's
// <data>/skins (S-07, skin_library.go): both store skin documents per
// owner/slug@version, but their index.json shapes and bookkeeping differ,
// and one shared directory would have the two stores rewrite each other's
// index. Bundle files are written once and never modified; version records
// live in index.json. The store keeps the last KeepVersions versions of
// each skin (never the selected or pinned one) so Rollback always has
// somewhere to go.
package skinlib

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
	"github.com/hivecommons/hive/pkg/dashboard/skin"
	"github.com/hivecommons/hive/pkg/spoke"
)

const (
	// EnvRoot overrides the data dir at runtime.
	EnvRoot = "HIVE_SKINS_DATA_DIR"
	// DefaultRoot is the hive data dir.
	DefaultRoot = "/data"
	// Subdir is the directory under the data root, kept separate from the
	// local skin library's skins/ tree (see the package comment).
	Subdir = "skinmarketplace"
	// KeepVersions is how many versions of one skin the store keeps.
	KeepVersions = 3
	// MaxApplyFailures bounds the unreported apply-failure queue.
	MaxApplyFailures = 32
)

var (
	// ErrNotInstalled names a skin or version this hive does not have.
	ErrNotInstalled = errors.New("skinlib: not installed")
	// ErrBadID names a malformed skin id or version.
	ErrBadID = errors.New("skinlib: invalid skin id or version")
	// ErrVerification means a bundle failed digest, schema or signature
	// verification. Install is refused; nothing is written.
	ErrVerification = errors.New("skinlib: bundle verification failed")
)

// Root resolves the data root: EnvRoot, else configured, else DefaultRoot
// (mirroring workflowmodel/store.Root).
func Root(configured string) string {
	if v := strings.TrimSpace(os.Getenv(EnvRoot)); v != "" {
		return v
	}
	if strings.TrimSpace(configured) != "" {
		return configured
	}
	return DefaultRoot
}

// VersionRecord is one installed version.
type VersionRecord struct {
	Version     string    `json:"version"`
	Digest      string    `json:"digest"`
	Signature   string    `json:"signature,omitempty"`
	Channel     string    `json:"channel,omitempty"`
	Tier        string    `json:"tier,omitempty"`
	RemixOf     string    `json:"remixOf,omitempty"`
	InstalledAt time.Time `json:"installedAt"`
	InstalledBy string    `json:"installedBy,omitempty"`
}

// SkinRecord is one installed skin: its versions, the applied one and the pin.
type SkinRecord struct {
	ID       string          `json:"id"`
	Versions []VersionRecord `json:"versions"`
	// Selected is the version currently applied (the newest install unless
	// a rollback or pin says otherwise).
	Selected string `json:"selected,omitempty"`
	// Pinned freezes the skin: auto-update skips it until the owner unpins.
	Pinned bool `json:"pinned,omitempty"`
}

// Index is the installed-skin index document.
type Index struct {
	Skins map[string]*SkinRecord `json:"skins"`
}

// ApplyFailure is one apply result waiting to ride the next heartbeat.
type ApplyFailure struct {
	ID      string    `json:"id"`
	Version string    `json:"version"`
	Reason  string    `json:"reason,omitempty"`
	At      time.Time `json:"at"`
}

// Store is the on-disk installed-skin library.
type Store struct {
	root string
	mu   sync.Mutex
}

// Open returns a Store rooted at root (the data dir; bundles live under
// root/skins). Nothing is created until the first install.
func Open(root string) *Store { return &Store{root: root} }

func (s *Store) dir() string       { return filepath.Join(s.root, Subdir) }
func (s *Store) indexPath() string { return filepath.Join(s.dir(), "index.json") }
func (s *Store) applyPath() string { return filepath.Join(s.dir(), "apply-failures.json") }
func (s *Store) bundlePath(id, version string) string {
	return filepath.Join(s.dir(), filepath.FromSlash(id), version+".hiveskin.json")
}

// splitID validates owner/slug.
func splitID(id string) (string, string, error) {
	owner, slug, ok := strings.Cut(strings.TrimSpace(id), "/")
	if !ok || owner == "" || slug == "" || strings.ContainsAny(owner+slug, `/\ ..`) {
		return "", "", fmt.Errorf("%w: %q", ErrBadID, id)
	}
	return owner, slug, nil
}

// VerifyBundle is the verified-install gate: it decodes the exact bytes the
// hub served, requires the digest field to be present and to match the
// canonical bytes, runs the full document validation, and checks the Ed25519
// signature against the hub's public key. Fail-closed on every miss; an
// unsigned bundle (empty signature or public key) never passes.
func VerifyBundle(raw []byte, signature, publicKey string) (*skin.Skin, error) {
	var sk skin.Skin
	if err := json.Unmarshal(raw, &sk); err != nil {
		return nil, fmt.Errorf("%w: not a skin document: %v", ErrVerification, err)
	}
	if sk.Digest == "" {
		return nil, fmt.Errorf("%w: the bundle carries no digest", ErrVerification)
	}
	digest, err := skin.Digest(&sk)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrVerification, err)
	}
	if digest != sk.Digest {
		return nil, fmt.Errorf("%w: digest %s does not match the contents", ErrVerification, sk.Digest)
	}
	if err := skin.Validate(&sk); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrVerification, err)
	}
	if signature == "" || publicKey == "" {
		return nil, fmt.Errorf("%w: the bundle is not signed", ErrVerification)
	}
	if !spoke.VerifySkinArtifact(publicKey, spoke.SkinSigBundleDomain, signature, raw) {
		return nil, fmt.Errorf("%w: the signature does not verify", ErrVerification)
	}
	return &sk, nil
}

// Install stores one verified bundle and selects it. The bundle must already
// have passed VerifyBundle; Install re-checks the digest against the bytes so
// a mismatched pair can never land on disk.
func (s *Store) Install(sk *skin.Skin, raw []byte, signature, channel, tier, by string, now time.Time) (VersionRecord, error) {
	if sk == nil {
		return VersionRecord{}, ErrNotInstalled
	}
	if _, _, err := splitID(sk.Metadata.ID); err != nil {
		return VersionRecord{}, err
	}
	digest, err := skin.Digest(sk)
	if err != nil {
		return VersionRecord{}, err
	}
	if sk.Digest != digest {
		return VersionRecord{}, fmt.Errorf("%w: digest %s does not match the contents", ErrVerification, sk.Digest)
	}
	if err := skin.Validate(sk); err != nil {
		return VersionRecord{}, fmt.Errorf("%w: %v", ErrVerification, err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	idx, err := s.loadIndexLocked()
	if err != nil {
		return VersionRecord{}, err
	}
	rec := idx.Skins[sk.Metadata.ID]
	if rec == nil {
		rec = &SkinRecord{ID: sk.Metadata.ID}
		if idx.Skins == nil {
			idx.Skins = map[string]*SkinRecord{}
		}
		idx.Skins[sk.Metadata.ID] = rec
	}
	for _, v := range rec.Versions {
		if v.Version == sk.Metadata.Version {
			if v.Digest != digest {
				return VersionRecord{}, fmt.Errorf("%w: %s@%s already installed with a different digest", ErrVerification, sk.Metadata.ID, sk.Metadata.Version)
			}
			// Idempotent reinstall: keep the earlier record, just re-select.
			rec.Selected = v.Version
			if err := s.saveIndexLocked(idx); err != nil {
				return VersionRecord{}, err
			}
			return v, nil
		}
	}
	if err := writeBundle(s.bundlePath(sk.Metadata.ID, sk.Metadata.Version), raw); err != nil {
		return VersionRecord{}, err
	}
	vr := VersionRecord{
		Version: sk.Metadata.Version, Digest: digest, Signature: signature,
		Channel: channel, Tier: tier, RemixOf: sk.Metadata.RemixOf,
		InstalledAt: now.UTC(), InstalledBy: by,
	}
	rec.Versions = append(rec.Versions, vr)
	sort.SliceStable(rec.Versions, func(i, j int) bool {
		return rec.Versions[i].InstalledAt.Before(rec.Versions[j].InstalledAt)
	})
	rec.Selected = vr.Version
	s.pruneVersionsLocked(rec)
	if err := s.saveIndexLocked(idx); err != nil {
		return VersionRecord{}, err
	}
	return vr, nil
}

// writeBundle lands the immutable bundle file.
func writeBundle(path string, raw []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return atomicfile.WriteFile(path, raw, 0o600)
}

// pruneVersionsLocked keeps the last KeepVersions versions, never removing
// the selected or pinned one.
func (s *Store) pruneVersionsLocked(rec *SkinRecord) {
	for len(rec.Versions) > KeepVersions {
		removed := false
		for i, v := range rec.Versions {
			if v.Version != rec.Selected {
				_ = os.Remove(s.bundlePath(rec.ID, v.Version))
				rec.Versions = append(rec.Versions[:i], rec.Versions[i+1:]...)
				removed = true
				break
			}
		}
		if !removed {
			return // only the selected version is left
		}
	}
}

// Bundle returns the stored bytes of id@version.
func (s *Store) Bundle(id, version string) ([]byte, error) {
	if _, _, err := splitID(id); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, err := os.ReadFile(s.bundlePath(id, version))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotInstalled
	}
	return raw, err
}

// Get returns one skin's record.
func (s *Store) Get(id string) (SkinRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx, err := s.loadIndexLocked()
	if err != nil {
		return SkinRecord{}, false
	}
	rec, ok := idx.Skins[id]
	if !ok {
		return SkinRecord{}, false
	}
	return *rec, true
}

// List returns every installed skin, sorted by id.
func (s *Store) List() []SkinRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx, err := s.loadIndexLocked()
	if err != nil {
		return nil
	}
	out := make([]SkinRecord, 0, len(idx.Skins))
	for _, rec := range idx.Skins {
		out = append(out, *rec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Select applies a version (install and rollback both land here).
func (s *Store) Select(id, version string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx, err := s.loadIndexLocked()
	if err != nil {
		return err
	}
	rec, ok := idx.Skins[id]
	if !ok {
		return ErrNotInstalled
	}
	found := false
	for _, v := range rec.Versions {
		if v.Version == version {
			found = true
			break
		}
	}
	if !found {
		return ErrNotInstalled
	}
	rec.Selected = version
	return s.saveIndexLocked(idx)
}

// Pin freezes (or unfreezes) a skin against auto-update.
func (s *Store) Pin(id string, pinned bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx, err := s.loadIndexLocked()
	if err != nil {
		return err
	}
	rec, ok := idx.Skins[id]
	if !ok {
		return ErrNotInstalled
	}
	rec.Pinned = pinned
	return s.saveIndexLocked(idx)
}

// Rollback re-applies the version before the selected one and pins it, so
// auto-update cannot immediately undo the rollback. Returns the version now
// applied.
func (s *Store) Rollback(id string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx, err := s.loadIndexLocked()
	if err != nil {
		return "", err
	}
	rec, ok := idx.Skins[id]
	if !ok {
		return "", ErrNotInstalled
	}
	pos := -1
	for i, v := range rec.Versions {
		if v.Version == rec.Selected {
			pos = i
			break
		}
	}
	if pos <= 0 {
		return "", fmt.Errorf("%w: no earlier version to roll back to", ErrNotInstalled)
	}
	previous := rec.Versions[pos-1].Version
	rec.Selected = previous
	rec.Pinned = true
	if err := s.saveIndexLocked(idx); err != nil {
		return "", err
	}
	return previous, nil
}

// RecordApplyFailure queues one apply failure for the next heartbeat.
func (s *Store) RecordApplyFailure(id, version, reason string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	failures := s.loadFailuresLocked()
	failures = append(failures, ApplyFailure{ID: id, Version: version, Reason: reason, At: now.UTC()})
	if len(failures) > MaxApplyFailures {
		failures = failures[len(failures)-MaxApplyFailures:]
	}
	s.saveFailuresLocked(failures)
}

// TakeApplyFailures returns the queued apply failures and clears the queue;
// the heartbeat reports each failure once.
func (s *Store) TakeApplyFailures() []ApplyFailure {
	s.mu.Lock()
	defer s.mu.Unlock()
	failures := s.loadFailuresLocked()
	if len(failures) > 0 {
		s.saveFailuresLocked(nil)
	}
	return failures
}

func (s *Store) loadFailuresLocked() []ApplyFailure {
	data, err := os.ReadFile(s.applyPath())
	if err != nil {
		return nil
	}
	var failures []ApplyFailure
	if json.Unmarshal(data, &failures) != nil {
		return nil
	}
	return failures
}

func (s *Store) saveFailuresLocked(failures []ApplyFailure) {
	if len(failures) == 0 {
		_ = os.Remove(s.applyPath())
		return
	}
	data, err := json.MarshalIndent(failures, "", "  ")
	if err != nil {
		return
	}
	_ = writeAtomic(s.applyPath(), data)
}

// writeAtomic lands a small JSON file atomically.
func writeAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return atomicfile.WriteFile(path, data, 0o600)
}

// loadIndexLocked reads (or initialises) index.json.
func (s *Store) loadIndexLocked() (*Index, error) {
	data, err := os.ReadFile(s.indexPath())
	switch {
	case err == nil:
		var idx Index
		if jerr := json.Unmarshal(data, &idx); jerr == nil && idx.Skins != nil {
			return &idx, nil
		}
		// Corrupt index: fall through to a fresh one; the immutable bundle
		// files remain on disk for manual recovery.
	case !errors.Is(err, os.ErrNotExist):
		return nil, err
	}
	return &Index{Skins: map[string]*SkinRecord{}}, nil
}

func (s *Store) saveIndexLocked(idx *Index) error {
	data, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(s.indexPath(), data)
}
