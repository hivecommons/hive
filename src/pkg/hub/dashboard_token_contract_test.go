package hub

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The hive-secrets Secret is the single source of truth for a hosted spoke's
// dashboard token. These tests pin the three-way contract (Secret, spoken
// config, hub record) at provisioning, on rotation, and when a stale spoke
// reports its old config token over the heartbeat.

func dashboardTokenTestHub(t *testing.T, hiveID, clusterID string) *HubServer {
	t.Helper()
	s := bulkTestHub(t)
	s.clusters = map[string]ClusterConfig{clusterID: {ID: clusterID, InCluster: true}}
	s.registry.Hives = []RegistryEntry{{ID: hiveID, ClusterID: clusterID}}
	return s
}

// A beat reporting a stale config token must NOT overwrite the record when the
// hub can read the Secret: the Secret's hash wins and the drift is detected.
func TestAdoptKeepsSecretHashOverStaleSpokeReport(t *testing.T) {
	const hiveID = "hosted-h1"
	secret := "rotated-secret"
	installSecretKubectl(t, "-----BEGIN X-----", secret)

	s := dashboardTokenTestHub(t, hiveID, "hive-oke")
	stale := HashDashboardToken("stale-config-token")
	if err := saveSaaSHive(&SaaSHive{ID: hiveID, DashboardTokenHash: HashDashboardToken(secret)}); err != nil {
		t.Fatal(err)
	}

	s.adoptSpokeDashboardTokenHash(&HeartbeatPayload{HiveID: hiveID, DashboardTokenHash: stale})

	got := loadSaaSHive(hiveID)
	if got == nil {
		t.Fatal("hive record disappeared")
	}
	if want := HashDashboardToken(secret); got.DashboardTokenHash != want {
		t.Fatalf("DashboardTokenHash = %q, want the Secret hash %q (record must not follow a stale spoke)", got.DashboardTokenHash, want)
	}
}

// Rotation of the Secret alone updates the hub record from the next beat,
// with no config or meta.json edit by an operator.
func TestAdoptHealsRecordAcrossRotation(t *testing.T) {
	const hiveID = "hosted-h1"
	installSecretKubectl(t, "-----BEGIN X-----", "old-secret")

	s := dashboardTokenTestHub(t, hiveID, "hive-oke")
	if err := saveSaaSHive(&SaaSHive{ID: hiveID, DashboardTokenHash: HashDashboardToken("old-secret")}); err != nil {
		t.Fatal(err)
	}

	// Rotate the Secret out of band and drop the memoized copy, exactly as a
	// TTL expiry would.
	installSecretKubectl(t, "-----BEGIN X-----", "new-secret")
	s.spokeProxyAuthMu.Lock()
	delete(s.spokeProxyAuthCache, hiveID)
	s.spokeProxyAuthMu.Unlock()

	// The upgraded spoke now reports the NEW secret's hash.
	s.adoptSpokeDashboardTokenHash(&HeartbeatPayload{HiveID: hiveID, DashboardTokenHash: HashDashboardToken("new-secret")})

	if got := loadSaaSHive(hiveID); got == nil || got.DashboardTokenHash != HashDashboardToken("new-secret") {
		t.Fatalf("record = %+v, want the rotated Secret hash", got)
	}
}

// On a push-reported cluster the Secret is unreadable, so the authenticated
// beat remains the only source and its report is adopted.
func TestAdoptTrustsReportWhenSecretUnreadable(t *testing.T) {
	const hiveID = "hosted-h1"
	installSecretKubectl(t, "-----BEGIN X-----", "unreachable-secret")

	s := bulkTestHub(t)
	s.clusters = map[string]ClusterConfig{"hive-oke": {ID: "hive-oke", PullOnly: true}}
	s.registry.Hives = []RegistryEntry{{ID: hiveID, ClusterID: "hive-oke"}}
	if err := saveSaaSHive(&SaaSHive{ID: hiveID}); err != nil {
		t.Fatal(err)
	}

	reported := HashDashboardToken("spoke-token")
	s.adoptSpokeDashboardTokenHash(&HeartbeatPayload{HiveID: hiveID, DashboardTokenHash: reported})

	if got := loadSaaSHive(hiveID); got == nil || got.DashboardTokenHash != reported {
		t.Fatalf("record = %+v, want the heartbeat-reported hash", got)
	}
}

// Detection flags the drift without changing anything.
func TestDetectDashboardTokenDrift(t *testing.T) {
	const hiveID = "hosted-h1"
	installSecretKubectl(t, "-----BEGIN X-----", "the-secret")

	s := dashboardTokenTestHub(t, hiveID, "hive-oke")

	drift := s.detectDashboardTokenDrift(hiveID, HashDashboardToken("stale-config-token"))
	if !drift.SecretReadable {
		t.Fatal("Secret should be readable for a reachable cluster")
	}
	if !drift.Drifted() {
		t.Fatal("stale report must be flagged as drift")
	}

	ok := s.detectDashboardTokenDrift(hiveID, HashDashboardToken("the-secret"))
	if ok.Drifted() {
		t.Fatal("matching report must not be flagged as drift")
	}

	old := s.detectDashboardTokenDrift(hiveID, "")
	if old.Drifted() {
		t.Fatal("a spoke too old to report a hash must not be flagged as drift")
	}
}

// The provisioning template must never write a static dashboard.auth_token
// into the ConfigMap seed: the token belongs only in the Secret, which the
// Deployment projects as DASHBOARD_AUTH_TOKEN. A static seed value is what
// placeholders compared against and rejected the hub's per-hive proof with.
func TestProvisionManifestHasNoStaticConfigToken(t *testing.T) {
	manifest := renderProvisionManifest(t, true, true)

	var cfgMapHiveYAML string
	var secretToken string
	dec := yaml.NewDecoder(strings.NewReader(manifest))
	for {
		var doc map[string]any
		if err := dec.Decode(&doc); err != nil {
			break
		}
		kind, _ := doc["kind"].(string)
		meta, _ := doc["metadata"].(map[string]any)
		name, _ := meta["name"].(string)
		switch {
		case kind == "ConfigMap" && name == "hive-config":
			data, _ := doc["data"].(map[string]any)
			cfgMapHiveYAML, _ = data["hive.yaml"].(string)
		case kind == "Secret" && name == "hive-secrets":
			data, _ := doc["stringData"].(map[string]any)
			secretToken, _ = data["dashboard-token"].(string)
		}
	}
	if cfgMapHiveYAML == "" {
		t.Fatal("rendered manifest has no hive-config ConfigMap")
	}
	if strings.Contains(cfgMapHiveYAML, "auth_token") {
		t.Fatalf("ConfigMap seed pins dashboard.auth_token; the token must live only in the Secret:\n%s", cfgMapHiveYAML)
	}
	if secretToken != "dt" {
		t.Fatalf("hive-secrets dashboard-token = %q, want the template's per-hive token", secretToken)
	}
	if !strings.Contains(manifest, "name: DASHBOARD_AUTH_TOKEN") {
		t.Fatal("Deployment does not project DASHBOARD_AUTH_TOKEN from hive-secrets")
	}
}

// Provisioning a placeholder must mint a PER-HIVE token, write it to the
// Secret, and record the SAME hash — the three-way agreement the contract
// requires. A shared template token anywhere here is the regression.
func TestProvisionWritesPerHiveTokenConsistentWithRecord(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()

	capture := filepath.Join(t.TempDir(), "applied.yaml")
	dir := t.TempDir()
	script := "#!/bin/sh\n" +
		"case \"$*\" in\n" +
		"  *apply*f*)\n" +
		"    for a in \"$@\"; do last=\"$a\"; done\n" +
		"    cp \"$last\" '" + capture + "' 2>/dev/null\n" +
		"    ;;\n" +
		"esac\n" +
		"exit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	h := &SaaSHive{ID: "hosted-available-oke-260101-abcd", Owner: "admin", Org: "available-oke-260101-abcd", ACMMLevel: 2}
	req := &CreateHiveRequest{Org: h.Org, ClusterID: "hive-oke", ACMMLevel: 2}
	if err := provisionHive(h, req, dynamicCluster(), nil, slog.Default()); err != nil {
		t.Fatalf("provisionHive: %v", err)
	}

	applied, err := os.ReadFile(capture)
	if err != nil {
		t.Fatalf("fake kubectl captured no manifest: %v", err)
	}
	var secretToken string
	dec := yaml.NewDecoder(strings.NewReader(string(applied)))
	for {
		var doc map[string]any
		if err := dec.Decode(&doc); err != nil {
			break
		}
		if kind, _ := doc["kind"].(string); kind != "Secret" {
			continue
		}
		meta, _ := doc["metadata"].(map[string]any)
		if name, _ := meta["name"].(string); name != "hive-secrets" {
			continue
		}
		data, _ := doc["stringData"].(map[string]any)
		secretToken, _ = data["dashboard-token"].(string)
	}
	if len(secretToken) < 32 {
		t.Fatalf("Secret dashboard-token = %q, want a freshly minted per-hive token", secretToken)
	}
	if secretToken == "shared-template-token" {
		t.Fatal("placeholder received the shared template token")
	}
	if h.DashboardTokenHash != HashDashboardToken(secretToken) {
		t.Fatalf("record hash %q != hash of the Secret token %q — secret and record disagree", h.DashboardTokenHash, HashDashboardToken(secretToken))
	}
}
