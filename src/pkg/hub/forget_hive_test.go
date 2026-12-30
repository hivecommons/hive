package hub

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/nous"
)

const (
	forgetDropID        = "byo-alice--demo"
	forgetKeepID        = "byo-bob--demo"
	forgetDropCluster   = "cluster-dropped"
	forgetSharedCluster = "cluster-shared"
)

// seedPerHiveState puts one entry for id into every map forgetHive owns.
func seedPerHiveState(t *testing.T, s *HubServer, id string) {
	t.Helper()
	s.noteUncollectibleUpgrade(id, "7cd059b", "never heartbeated")
	s.activity.record(id, activityDigest("o/r", 1), time.Now().UTC())
	s.noteReporter(id, "pod-a/1")
	s.noteStatusFlip(id, "")
	s.noteVersionAbsent(id, "")
	if err := s.SetSelfExperimentFlag(id, &nous.SelfFlagAssignment{ExperimentID: "exp-1", Flag: "flag-1", Enabled: true}); err != nil {
		t.Fatalf("seed self-experiment flag: %v", err)
	}
	s.pendingGitHubAppConfigsMu.Lock()
	s.pendingGitHubAppConfigs[id] = &HeartbeatGitHubAppConfig{AppID: 42, InstallationID: 7, PrivateKey: "test-key"}
	s.pendingGitHubAppConfigsMu.Unlock()
}

// perHiveState reports, per map, whether it still holds an entry for id.
func perHiveState(s *HubServer, id string) map[string]bool {
	held := map[string]bool{}

	s.uncollectibleUpgradeMu.Lock()
	_, held["uncollectibleUpgradeNoted"] = s.uncollectibleUpgradeNoted[id]
	s.uncollectibleUpgradeMu.Unlock()

	held["activity"] = len(s.activity.snapshot([]string{id})) != 0

	s.reporterMu.Lock()
	_, held["reporterSeen"] = s.reporterSeen[id]
	s.reporterMu.Unlock()

	s.statusFlipMu.Lock()
	_, held["statusFlipSeen"] = s.statusFlipSeen[id]
	s.statusFlipMu.Unlock()

	s.versionAbsentMu.Lock()
	_, held["versionAbsentSeen"] = s.versionAbsentSeen[id]
	s.versionAbsentMu.Unlock()

	_, held["selfExperimentFlags"] = s.selfExperimentFlags.Load(id)

	s.pendingGitHubAppConfigsMu.Lock()
	_, held["pendingGitHubAppConfigs"] = s.pendingGitHubAppConfigs[id]
	s.pendingGitHubAppConfigsMu.Unlock()

	return held
}

func hasClusterHealth(s *HubServer, clusterID string) bool {
	s.heartbeatHealthMu.RLock()
	defer s.heartbeatHealthMu.RUnlock()
	_, ok := s.heartbeatHealth[clusterID]
	return ok
}

// removalDoors are the ways a hive leaves the registry (#28665).
var removalDoors = map[string]func(t *testing.T, s *HubServer, id string){
	"removeRegistryEntry": func(t *testing.T, s *HubServer, id string) {
		if !s.removeRegistryEntry(id, "tester") {
			t.Error("removeRegistryEntry reported a registered hive as absent")
		}
	},
	"handleRegistryDelete": func(t *testing.T, s *HubServer, id string) {
		ensureSaaSUser(hubAdminUsername)
		mux := http.NewServeMux()
		mux.HandleFunc("DELETE /api/hub/registry/{id}", s.handleRegistryDelete)
		req := httptest.NewRequest("DELETE", "/api/hub/registry/"+id, nil)
		req.AddCookie(testAuthCookie(hubAdminUsername))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("admin delete: got %d, want 200: %s", w.Code, w.Body.String())
		}
	},
	"markStaleHives": func(t *testing.T, s *HubServer, id string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		for i := range s.registry.Hives {
			if s.registry.Hives[i].ID == id {
				s.registry.Hives[i].LastHeartbeat = time.Now().Add(-2 * staleRemoveAge).UTC().Format(time.RFC3339)
			}
		}
		s.markStaleHives()
	},
}

func forgetHiveTestServer(t *testing.T, dropCluster string) *HubServer {
	t.Helper()
	t.Cleanup(helperSetupTempDirs(t))
	s := newHubServerForTest(t)
	now := time.Now().UTC().Format(time.RFC3339)
	s.mu.Lock()
	s.registry.Hives = []RegistryEntry{
		{ID: forgetDropID, ClusterID: dropCluster, LastHeartbeat: now},
		{ID: forgetKeepID, ClusterID: forgetSharedCluster, LastHeartbeat: now},
	}
	s.mu.Unlock()
	s.heartbeatHealthMu.Lock()
	for _, clusterID := range []string{dropCluster, forgetSharedCluster} {
		s.heartbeatHealth[clusterID] = &HeartbeatHealthEntry{Report: sampleHeartbeatReport(), ReceivedAt: time.Now()}
	}
	s.heartbeatHealthMu.Unlock()
	return s
}

func TestEveryRemovalDoorForgetsPerHiveState(t *testing.T) {
	for door, remove := range removalDoors {
		t.Run(door, func(t *testing.T) {
			s := forgetHiveTestServer(t, forgetDropCluster)
			for _, id := range []string{forgetDropID, forgetKeepID} {
				seedPerHiveState(t, s, id)
				for name, held := range perHiveState(s, id) {
					if !held {
						t.Fatalf("precondition: %s holds nothing for %s", name, id)
					}
				}
			}

			remove(t, s, forgetDropID)

			if helperRegistryHasHive(s, forgetDropID) {
				t.Fatal("hive is still registered")
			}
			for name, held := range perHiveState(s, forgetDropID) {
				if held {
					t.Errorf("%s still holds the removed hive", name)
				}
			}
			for name, held := range perHiveState(s, forgetKeepID) {
				if !held {
					t.Errorf("%s lost an unrelated hive", name)
				}
			}
			if hasClusterHealth(s, forgetDropCluster) {
				t.Error("heartbeatHealth still holds a cluster no hive references")
			}
			if !hasClusterHealth(s, forgetSharedCluster) {
				t.Error("heartbeatHealth lost a cluster another hive references")
			}
		})
	}
}

func TestRemovalKeepsHealthOfSharedCluster(t *testing.T) {
	for door, remove := range removalDoors {
		t.Run(door, func(t *testing.T) {
			s := forgetHiveTestServer(t, forgetSharedCluster)
			remove(t, s, forgetDropID)
			if !hasClusterHealth(s, forgetSharedCluster) {
				t.Error("removing one hive dropped the health of a cluster another hive still uses")
			}
		})
	}
}

// A self-service ID is chosen by the user and can be registered again. The new
// hive starts its counters from zero.
func TestReregisteredHiveDoesNotInheritCounters(t *testing.T) {
	for door, remove := range removalDoors {
		t.Run(door, func(t *testing.T) {
			s := forgetHiveTestServer(t, forgetDropCluster)
			for range versionAbsentBeatsToConfirm {
				s.noteVersionAbsent(forgetDropID, "")
			}
			flipping := false
			for i := range 2 * (statusFlipsToConfirm + 1) {
				state := ""
				if i%2 == 1 {
					state = "degraded"
				}
				flipping = s.noteStatusFlip(forgetDropID, state)
			}
			if !flipping {
				t.Fatal("precondition: the old hive should be flipping")
			}

			remove(t, s, forgetDropID)
			s.mu.Lock()
			s.registry.Hives = append(s.registry.Hives, RegistryEntry{ID: forgetDropID})
			s.mu.Unlock()

			if s.noteVersionAbsent(forgetDropID, "") {
				t.Error("first version-less beat of the new hive was declared version-absent")
			}
			if s.noteStatusFlip(forgetDropID, "") {
				t.Error("first beat of the new hive was declared flipping")
			}
		})
	}
}
