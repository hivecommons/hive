package config

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"log"
	"os"
	"sync"
	"testing"
)

// Config file content tracking (hivecommons/hive#19561).
//
// Every persist rewrites the config file from the in-memory config. When an
// operator hand-edits that file (on Kubernetes, /data/hive.yaml.runtime and
// the dashboard overlay) and the in-memory config has not picked the edit up
// yet, that rewrite silently reverts the edit. To stop that, a Config records
// a content hash of each layer file it was loaded from or last saved to, and
// the process records the hash of every layer file it writes. A save that
// finds a layer whose content matches neither was edited by someone else: it
// refuses to overwrite it and asks for a reload instead. The watcher uses
// the process record to tell its own writes from an operator's.

// ErrConfigChangedOnDisk is returned by Save when a config layer file was
// changed on disk since this Config last loaded or saved it. The save writes
// nothing, so the edit survives; the config is reloaded from the file instead.
var ErrConfigChangedOnDisk = errors.New("config file changed on disk since the last load or save; not overwriting it")

type contentSum [sha256.Size]byte

func sumBytes(data []byte) contentSum { return sha256.Sum256(data) }

// sumFile hashes the file at path. ok is false when it cannot be read
// (missing, or unreadable), in which case there is no edit to protect.
func sumFile(path string) (sum contentSum, ok bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return sum, false
	}
	return sumBytes(data), true
}

// diskLayers is what one Config last read from or wrote to its layer files,
// keyed by resolved path. Guarded by saveMu once the Config is in use.
type diskLayers struct {
	sums map[string]contentSum
	// warned is the on-disk content the "persist skipped" warning was last
	// logged for, per path, so a file that stays changed (for example one
	// that does not load) is reported once rather than on every persist.
	warned map[string]contentSum
}

func (c *Config) recordLayerSum(path string, sum contentSum) {
	if c.disk == nil {
		c.disk = &diskLayers{sums: map[string]contentSum{}, warned: map[string]contentSum{}}
	}
	c.disk.sums[ResolvedConfigPath(path)] = sum
}

// processWrites records the content this process last wrote to each config
// layer file, keyed by resolved path. Any Config instance's save counts, so a
// second instance saving the same file is not mistaken for an external edit.
var (
	processWritesMu sync.Mutex
	processWrites   = map[string]contentSum{}
)

// processWritesHistory keeps, per resolved path, the last few contents this
// process has written there, beyond the current one in processWrites. A
// reload read back one of them whenever it was taken between two of this
// process's own writes — which is what tells such a reload from an
// operator's edit (hivecommons/hive#27780): an edit never matches bytes this
// process wrote before.
var processWritesHistory = map[string][]contentSum{}

// processWritesHistoryCap bounds each path's history: only the writes a
// reload could still have been read from are interesting, and the map lives
// for the process's lifetime.
const processWritesHistoryCap = 8

func recordProcessWrite(path string, sum contentSum) {
	processWritesMu.Lock()
	defer processWritesMu.Unlock()
	resolved := ResolvedConfigPath(path)
	processWrites[resolved] = sum
	history := append(processWritesHistory[resolved], sum)
	if len(history) > processWritesHistoryCap {
		history = history[len(history)-processWritesHistoryCap:]
	}
	processWritesHistory[resolved] = history
}

// writtenByThisProcess reports whether sum is the content this process last
// wrote to the file at the resolved path.
func writtenByThisProcess(resolved string, sum contentSum) bool {
	processWritesMu.Lock()
	defer processWritesMu.Unlock()
	last, ok := processWrites[resolved]
	return ok && last == sum
}

// lastProcessWrite is the content this process last wrote to the file at the
// resolved path, and whether it ever wrote there.
func lastProcessWrite(resolved string) (sum contentSum, ok bool) {
	processWritesMu.Lock()
	defer processWritesMu.Unlock()
	sum, ok = processWrites[resolved]
	return sum, ok
}

// everWrittenByThisProcess reports whether sum is content this process has
// written to the file at the resolved path at some point.
func everWrittenByThisProcess(resolved string, sum contentSum) bool {
	processWritesMu.Lock()
	defer processWritesMu.Unlock()
	for _, s := range processWritesHistory[resolved] {
		if s == sum {
			return true
		}
	}
	return false
}

var (
	externalChangeObserverMu sync.Mutex
	externalChangeObserver   func(path string)
)

// SetExternalChangeObserver registers a callback invoked when a save refuses
// to overwrite a layer file that changed on disk. The main process uses it to
// schedule a config reload, so the edit reaches memory even when the file
// watcher missed it. Passing nil clears the observer.
func SetExternalChangeObserver(fn func(path string)) {
	externalChangeObserverMu.Lock()
	defer externalChangeObserverMu.Unlock()
	externalChangeObserver = fn
}

func notifyExternalChange(path string) {
	externalChangeObserverMu.Lock()
	fn := externalChangeObserver
	externalChangeObserverMu.Unlock()
	if fn != nil {
		fn(path)
	}
}

// changedLayerLocked returns the first layer file whose on-disk content is
// neither what this Config last loaded or saved nor what this process last
// wrote. Caller holds saveMu. A Config built in code (never loaded or
// saved) tracks nothing and never reports a change.
func (c *Config) changedLayerLocked() (path string, onDisk contentSum, changed bool) {
	if c.disk == nil {
		return "", onDisk, false
	}
	for p, recorded := range c.disk.sums {
		cur, ok := sumFile(p)
		if !ok || cur == recorded || writtenByThisProcess(p, cur) {
			continue
		}
		return p, cur, true
	}
	return "", onDisk, false
}

// ChangedOnDisk reports whether a config layer file this Config was loaded
// from or saved to has been changed on disk by someone other than this
// process since then, and which file. A save would refuse to overwrite it;
// the caller should reload the config from disk first.
func (c *Config) ChangedOnDisk() (path string, changed bool) {
	if c == nil {
		return "", false
	}
	saveMu.Lock()
	defer saveMu.Unlock()
	path, _, changed = c.changedLayerLocked()
	return path, changed
}

// ConfigReadEpoch brackets one read of the config files from disk
// (hivecommons/hive#27780).
type ConfigReadEpoch struct {
	seq     uint64
	blocked bool
}

// BeginConfigRead captures the save state before the config files are read
// from disk. Call it immediately before the read, and Clear after: the bytes
// read are only usable when no save of this process was in flight at either
// end and none started in between — otherwise they may be a half-finished
// mixture of two saves, which must not be taken for an outside edit.
func BeginConfigRead() ConfigReadEpoch {
	return ConfigReadEpoch{seq: saveSeq.Load(), blocked: SavesInFlight()}
}

// Clear reports whether a read bracketed by this epoch stayed clear of this
// process's own saves.
func (e ConfigReadEpoch) Clear() bool {
	if e.blocked || SavesInFlight() {
		return false
	}
	return saveSeq.Load() == e.seq
}

// ReloadSupersededByProcessWrites reports whether this Config — one loaded
// from disk as a reload candidate — holds only content this process wrote
// earlier, while every layer file it was loaded from has since moved on to a
// newer write of the same process (hivecommons/hive#27780).
//
// Such a reload can only revert those newer saves: it carries no operator
// edit, because an edit never matches bytes this process wrote before. A
// reload with a layer that still holds what it read, holds content this
// process never wrote, or no longer holds this process's newest write, is
// not superseded: it may still deliver the newest state for that layer, and
// an operator's edit must keep winning (#17467).
func (c *Config) ReloadSupersededByProcessWrites() bool {
	if c == nil || c.disk == nil {
		return false
	}
	saveMu.Lock()
	defer saveMu.Unlock()
	superseded := false
	for p, read := range c.disk.sums {
		cur, ok := sumFile(p)
		if !ok || cur == read {
			return false
		}
		if !everWrittenByThisProcess(p, read) {
			return false
		}
		if last, ok := lastProcessWrite(p); !ok || last != cur {
			return false
		}
		superseded = true
	}
	return superseded
}

// refuseSaveIfChangedLocked is saveLocked's guard. Caller holds saveMu.
func (c *Config) refuseSaveIfChangedLocked() error {
	path, onDisk, changed := c.changedLayerLocked()
	if !changed {
		return nil
	}
	if last, ok := c.disk.warned[path]; !ok || last != onDisk {
		c.disk.warned[path] = onDisk
		log.Printf("[config] config persist skipped: %s changed on disk since the last load or save; reloading it instead of overwriting the edit", path)
	}
	notifyExternalChange(path)
	return ErrConfigChangedOnDisk
}

// ErrSaveNotDurable is returned by VerifyPersisted when the file the next
// boot reads does not hold what this process last saved.
var ErrSaveNotDurable = errors.New("the saved config is not in the file the hive starts from")

// VerifyPersisted re-reads the file the next boot starts from
// (PersistedConfigPath) and reports an error unless it holds exactly what
// this process last wrote there. Save reports success when the config path
// was written even if the write of the boot source failed, and on a shared
// volume another instance can replace the file right after a save; a caller
// that tells a person "saved" calls this first (hivecommons/hive#27678).
//
// It takes the save lock, so it never observes a save half way through.
func (c *Config) VerifyPersisted() error {
	if c == nil || c.SourcePath == "" {
		return nil
	}
	saveMu.Lock()
	defer saveMu.Unlock()
	path := PersistedConfigPath(c.SourcePath)
	if testing.Testing() && (path == defaultRuntimeConfigFile || path == RuntimeConfigFileLegacy) {
		// A test binary never writes the live PVC files
		// (guardLivePVCPathUnderTest), so on a host that has them the
		// config path is the only file a test save reaches.
		path = ResolvedConfigPath(c.SourcePath)
	}
	sum, ok := sumFile(path)
	if !ok {
		return fmt.Errorf("%w: %s cannot be read back", ErrSaveNotDurable, path)
	}
	if !writtenByThisProcess(ResolvedConfigPath(path), sum) {
		return fmt.Errorf("%w: %s holds other content", ErrSaveNotDurable, path)
	}
	return nil
}
