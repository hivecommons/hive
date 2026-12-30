package hub

import (
	"context"
	"testing"
)

// findContributeHive must not hold the registry mutex while the SSRF guard
// resolves DNS (#28662).
func TestFindContributeHiveDoesNotHoldRegistryLockDuringDNS(t *testing.T) {
	srv := newHubServerForTest(t)
	srv.mu.Lock()
	srv.registry.Hives = []RegistryEntry{
		{ID: "pub", Online: true, IsPublic: true, DashboardURL: "https://pub.example.com", Owner: "user1"},
	}
	srv.mu.Unlock()

	orig := privateURLResolver
	t.Cleanup(func() { privateURLResolver = orig })
	lockFree := false
	privateURLResolver = func(ctx context.Context, host string) ([]string, error) {
		if srv.mu.TryLock() {
			lockFree = true
			srv.mu.Unlock()
		}
		return []string{"93.184.216.34"}, nil
	}

	if h := srv.findContributeHive(); h == nil || h.ID != "pub" {
		t.Fatalf("findContributeHive = %v, want hive pub", h)
	}
	if !lockFree {
		t.Fatal("registry mutex was held while resolving DNS")
	}
}
