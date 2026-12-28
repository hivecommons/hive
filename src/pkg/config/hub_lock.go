package config

import "sync"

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
