package config

import "sync"

// The hub block is written by the hub settings handler on a request
// goroutine and read by the contributor hub's background loops, which run
// for the life of the process. Both used c.Hub directly, field by field, so
// a save raced with every loop tick that read a hub setting
// (hivecommons/hive#27678). A writer now publishes the whole block in one
// locked step and a background reader takes a copy under the same lock.
//
// hubMu is a package lock rather than a Config field: Config is copied by
// value when it is saved, and a lock must not be copied with it. One process
// holds one live Config, so one lock is enough.
var hubMu sync.RWMutex

// HubView returns a copy of the hub block that no later save changes. The
// lists and maps inside are shared with the live block, which is safe
// because a writer replaces them and never edits one in place.
func (c *Config) HubView() HubConfig {
	hubMu.RLock()
	defer hubMu.RUnlock()
	return c.Hub
}

// SetHub replaces the hub block in one step.
func (c *Config) SetHub(h HubConfig) {
	hubMu.Lock()
	defer hubMu.Unlock()
	c.Hub = h
}

// UpdateHub changes the hub block under the lock.
func (c *Config) UpdateHub(change func(*HubConfig)) {
	hubMu.Lock()
	defer hubMu.Unlock()
	change(&c.Hub)
}
