package config

import (
	"reflect"
	"sync"
)

// The hub block (Config.Hub) is written by request handlers, by the
// heartbeat callbacks in the main process and by a config reload, and read
// by the contributor hub's background loops for the life of the process.
// All of them used c.Hub directly, field by field: a data race, and a reader
// could see a block that was half the old settings and half the new
// (hivecommons/hive#27732).
//
// Two locks, both package-level because Config is copied by value when it is
// saved and a lock must not be copied with it (one process holds one live
// Config):
//
//   - hubWriteMu serialises writers and is held across a whole
//     read-modify-write, so two writers cannot lose each other's change;
//   - hubMu guards the block itself. A writer holds it only for the one
//     assignment that publishes the new block; a reader holds it only to
//     copy the block out.
//
// A reader therefore never waits on a writer's work, only on that one
// assignment, and always sees a whole block.
var (
	hubWriteMu sync.Mutex
	hubMu      sync.RWMutex
)

// HubView returns a copy of the hub block that no later write changes. The
// lists and maps inside are shared with the live block, which is safe
// because a writer replaces them and never edits one in place.
func (c *Config) HubView() HubConfig {
	hubMu.RLock()
	defer hubMu.RUnlock()
	return c.Hub
}

// UpdateHub changes the hub block as one step: change edits a private copy
// and the copy is then published whole. change may read the config,
// including HubView; it must not call UpdateHub or BeginHubUpdate.
func (c *Config) UpdateHub(change func(*HubConfig)) {
	hubWriteMu.Lock()
	defer hubWriteMu.Unlock()
	next := c.Hub // only writers change the block, and this is the only writer now
	change(&next)
	c.publishHub(next)
}

func (c *Config) publishHub(next HubConfig) {
	hubMu.Lock()
	c.Hub = next
	hubMu.Unlock()
}

// HubUpdate is a hub block change that is built up in several steps, with
// validation in between, and published or dropped as a whole. It holds the
// writers' lock from BeginHubUpdate until Commit or Abort, so no other
// writer can publish in between and be overwritten.
type HubUpdate struct {
	// Hub is the block being built. Nothing reads it until Commit.
	Hub HubConfig
	// Previous is the block as it was when the update began.
	Previous HubConfig

	cfg  *Config
	done bool
}

// BeginHubUpdate starts a multi-step change of the hub block. The caller
// must call Commit or Abort; Abort after either is a no-op, so
// `defer u.Abort()` covers every early return.
func (c *Config) BeginHubUpdate() *HubUpdate {
	hubWriteMu.Lock()
	return &HubUpdate{Hub: c.Hub, Previous: c.Hub, cfg: c}
}

// Commit publishes the built block and ends the update.
func (u *HubUpdate) Commit() {
	if u.done {
		return
	}
	u.done = true
	u.cfg.publishHub(u.Hub)
	hubWriteMu.Unlock()
}

// Abort drops the built block and ends the update.
func (u *HubUpdate) Abort() {
	if u.done {
		return
	}
	u.done = true
	hubWriteMu.Unlock()
}

// Rollback undoes a committed update after its save failed: the fields this
// update changed go back to what they were. See RevertHubChange.
func (u *HubUpdate) Rollback() {
	u.cfg.RevertHubChange(u.Previous, u.Hub)
}

// RevertHubChange puts back what one writer changed, field by field, after
// that writer's save failed. previous is the block before the writer's
// change and published is the block the writer published. A field goes back
// to its previous value only if the writer changed it and it still holds
// what the writer published; a field another writer has changed since is
// left alone, so a failed save never drops someone else's change.
func (c *Config) RevertHubChange(previous, published HubConfig) {
	c.UpdateHub(func(h *HubConfig) {
		live := reflect.ValueOf(h).Elem()
		was := reflect.ValueOf(previous)
		put := reflect.ValueOf(published)
		for i := 0; i < live.NumField(); i++ {
			field := live.Field(i)
			if !field.CanSet() {
				continue
			}
			if reflect.DeepEqual(was.Field(i).Interface(), put.Field(i).Interface()) {
				continue // this writer did not change it
			}
			if !reflect.DeepEqual(field.Interface(), put.Field(i).Interface()) {
				continue // another writer changed it since
			}
			field.Set(was.Field(i))
		}
	})
}

// CopyForRollback returns a copy of the whole config, taken under the hub
// read lock, for a handler that restores the config if its save fails.
func (c *Config) CopyForRollback() Config {
	hubMu.RLock()
	defer hubMu.RUnlock()
	return *c
}

// RestoreKeepingHub puts a CopyForRollback copy back, except the hub block:
// the handler that took the copy did not change the hub block, and a hub
// write published while that handler ran must not be undone by its rollback.
func (c *Config) RestoreKeepingHub(before Config) {
	hubWriteMu.Lock()
	defer hubWriteMu.Unlock()
	hubMu.Lock()
	defer hubMu.Unlock()
	live := c.Hub
	*c = before
	c.Hub = live
}
