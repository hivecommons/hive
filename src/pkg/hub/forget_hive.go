package hub

// forgetHive drops the in-memory bookkeeping the hub keeps for a hive that has
// left the registry. Every removal door (removeRegistryEntry, and through it
// handleRegistryDelete, plus the markStaleHives sweep) calls it, so a new
// per-hive map needs its delete added here and nowhere else (#28665).
//
// The caller holds s.mu for writing and has already taken the row out of
// s.registry.Hives. Purging inside that critical section keeps a heartbeat,
// which records its activity digest under s.mu, from slipping one in between
// the removal and the purge (#16010). Lock order is s.mu, then one map mutex at
// a time: nothing may take s.mu while holding any of the mutexes below.
func (s *HubServer) forgetHive(id string) {
	// An uncollectible hive is by definition never armed, so removal is the
	// only thing that can retire its entry (see forgetUncollectibleUpgrade).
	s.forgetUncollectibleUpgrade(id)
	s.activity.forget(id)

	// Per-beat trackers. IDs can be registered again, and a new hive must not
	// inherit its predecessor's counters.
	s.reporterMu.Lock()
	delete(s.reporterSeen, id)
	s.reporterMu.Unlock()

	s.statusFlipMu.Lock()
	delete(s.statusFlipSeen, id)
	s.statusFlipMu.Unlock()

	s.versionAbsentMu.Lock()
	delete(s.versionAbsentSeen, id)
	s.versionAbsentMu.Unlock()

	s.selfExperimentFlags.Delete(id)

	// Holds a GitHub App private key, which must not outlive the hive.
	s.pendingGitHubAppConfigsMu.Lock()
	delete(s.pendingGitHubAppConfigs, id)
	s.pendingGitHubAppConfigsMu.Unlock()

	s.forgetUnreferencedClusterHealthLocked()
}

// forgetUnreferencedClusterHealthLocked drops heartbeat-reported health for
// clusters that no registry entry references any more. The map is keyed by
// cluster, which hives share, so one hive leaving says nothing by itself. The
// caller holds s.mu.
func (s *HubServer) forgetUnreferencedClusterHealthLocked() {
	referenced := make(map[string]bool)
	for i := range s.registry.Hives {
		referenced[s.registry.Hives[i].ClusterID] = true
	}
	s.heartbeatHealthMu.Lock()
	defer s.heartbeatHealthMu.Unlock()
	for clusterID := range s.heartbeatHealth {
		if !referenced[clusterID] {
			delete(s.heartbeatHealth, clusterID)
		}
	}
}
