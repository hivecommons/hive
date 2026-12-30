package config

import "gopkg.in/yaml.v3"

// SnapshotForPublish is Snapshot taken under the save lock, so it cannot
// range over a map (c.Agents, the repo policies) while a saver that takes
// the lock is writing it: Save, SetAgentPausedAndSave and the other
// SetXAndSave helpers. A copy taken right after a save, on the saving
// goroutine, races the next such saver otherwise ("concurrent map iteration
// and map write"). Code that changes the config without the save lock is not
// serialized by this. The caller must not hold the save lock; the
// after-save observer runs once it is released.
func (c *Config) SnapshotForPublish() (*Config, error) {
	// Snapshot takes the save lock itself (v5 #19640); taking it here too
	// would deadlock.
	return c.Snapshot()
}

// Snapshot copies persisted configuration for background readers. Callers must
// serialize this with writers that do not use Save's lock and treat the result
// as immutable.
// YAML (rather than JSON) includes internal notification credentials that are
// deliberately omitted from API responses. Never log the serialized bytes.
func (c *Config) Snapshot() (*Config, error) {
	saveMu.Lock()
	defer saveMu.Unlock()
	data, err := yaml.Marshal(c)
	if err != nil {
		return nil, err
	}
	var out Config
	if err := yaml.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	out.SourcePath = c.SourcePath
	repoPauseMu.RLock()
	out.archivedRepos = c.archivedRepos
	repoPauseMu.RUnlock()
	out.ReviewerAutoscaleActive = c.ReviewerAutoscaleActive
	out.ReviewerAutoscaleActiveAgent = c.ReviewerAutoscaleActiveAgent
	out.ScannerAutoscaleActive = c.ScannerAutoscaleActive
	out.LaunchCmdDegradations = append([]LaunchCmdDegradation(nil), c.LaunchCmdDegradations...)
	// Environment overrides are runtime policy, not persisted YAML.
	if p := c.GitHub.selfAuthorizationHoldEnvOverride; p != nil {
		v := *p
		out.GitHub.selfAuthorizationHoldEnvOverride = &v
	}
	if p := c.GitHub.reporterTrustHoldEnvOverride; p != nil {
		v := *p
		out.GitHub.reporterTrustHoldEnvOverride = &v
	}
	return &out, nil
}

// ReplaceFromReload installs a loaded config without racing config saves or
// readers of the live write-back policy.
func (c *Config) ReplaceFromReload(next *Config) {
	saveMu.Lock()
	defer saveMu.Unlock()
	// The hub block is replaced with the rest: under the hub locks, so a
	// background reader copies a whole block and a hub write in progress is
	// not published over the reload (hub_lock.go).
	hubWriteMu.Lock()
	defer hubWriteMu.Unlock()
	hubMu.Lock()
	defer hubMu.Unlock()
	repoPauseMu.Lock()
	defer repoPauseMu.Unlock()
	// Observed from GitHub rather than read from the file, so a reload must
	// not forget it.
	archived := c.archivedRepos
	*c = *next
	c.archivedRepos = archived
}
