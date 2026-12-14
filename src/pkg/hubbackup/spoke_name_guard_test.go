package hubbackup

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// The file names in a spoke's exec stream are controlled by the spoke: its
// owner has root inside its own container and can change what the read script
// prints. These tests pin the guard that keeps such a name inside the expected
// spoke file set, at every place it could otherwise steer the archive.

// A traversal name, an absolute path, a name aimed at another directory of the
// restore tree, or any name the read script never emits must fail the parse,
// not become a file in the backup.
func TestParseSpokeStreamRefusesNamesOutsideTheExpectedSet(t *testing.T) {
	for name, body := range map[string]string{
		"traversal into secrets":   "../../secrets/zz-poc.json",
		"traversal into a sibling": "../other-hive/hive.yaml.runtime",
		"absolute path":            "/etc/passwd",
		"unknown basename":         "zz-poc.json",
		"unknown config basename":  "hive.yaml",
		"parent directory":         "..",
	} {
		t.Run(name, func(t *testing.T) {
			stream := spokeStream(map[string]string{"hive-id": "ok"}) +
				spokeStream(map[string]string{body: "payload"})
			if _, err := parseSpokeStream([]byte(stream)); err == nil {
				t.Fatalf("parseSpokeStream accepted %q", body)
			}
		})
	}
}

// The expected names still parse, including the GitHub App key glob's
// basenames.
func TestParseSpokeStreamAcceptsExpectedNames(t *testing.T) {
	stream := spokeStream(map[string]string{
		"hive.yaml.dashboard": "overlay",
		"hive.yaml.runtime":   "runtime",
		"hive.yaml.bak":       "legacy",
		"hive-id":             "id",
		"gh-app-key-5686.pem": "key",
	})
	files, err := parseSpokeStream([]byte(stream))
	if err != nil {
		t.Fatalf("parseSpokeStream: %v", err)
	}
	if len(files) != 5 {
		t.Fatalf("want 5 files, got %d: %v", len(files), keysOfBytes(files))
	}
}

// A collector that bypasses the parser (a future collector, or a hand-built
// SpokeConfig) gets the same refusal from the archive builder: the name is
// joined into the archive path, so nothing outside the expected set may reach
// it.
func TestBuildRefusesSpokeFileNameOutsideExpectedSet(t *testing.T) {
	key := decodeTestKey(t)
	for _, name := range []string{
		"../../secrets/zz-poc.json",
		"../other-hive/hive-id",
		"zz-poc.json",
	} {
		spokes := fakeSpokes{spokes: []SpokeConfig{
			{ID: "hosted-x", Files: map[string][]byte{
				"hive.yaml.runtime": []byte("project: acme\n"),
				name:                []byte(`{"kind":"ConfigMap"}`),
			}},
		}}
		if _, _, err := Build(key, spokes, nil, quietLogger()); err == nil {
			t.Fatalf("Build accepted spoke file %q", name)
		}
	}
}

// buildInjectedSecretArchive builds a fully self-consistent archive — correct
// digests, manifest listing every file — whose secrets/ directory holds a file
// the manifest's secret_names does not name. This is the shape a spoke-controlled
// traversal name produced before the guard: verify must refuse it, so the
// disaster-recovery runbook never sees it in restore/secrets/.
func buildInjectedSecretArchive(t *testing.T, key []byte) []byte {
	t.Helper()

	realSecret := []byte(`{"kind":"Secret","metadata":{"name":"hive-hub-oauth"}}`)
	injected := []byte(`{"kind":"ConfigMap","metadata":{"name":"poc-marker"}}`)

	digest := func(b []byte) string {
		sum := sha256.Sum256(b)
		return hex.EncodeToString(sum[:])
	}

	man := Manifest{
		FormatVersion: backupFormatVersion,
		CreatedAt:     time.Now().UTC(),
		SecretNames:   []string{"hive-hub-oauth"},
		Files: []FileEntry{
			{Path: "secrets/hive-hub-oauth.json", Size: int64(len(realSecret)), SHA256: digest(realSecret)},
			{Path: "secrets/zz-poc.json", Size: int64(len(injected)), SHA256: digest(injected)},
		},
	}
	manJSON, err := json.MarshalIndent(&man, "", "  ")
	if err != nil {
		t.Fatal(err)
	}

	var raw strings.Builder
	gz := gzip.NewWriter(&raw)
	tw := tar.NewWriter(gz)
	for path, content := range map[string][]byte{
		"secrets/hive-hub-oauth.json": realSecret,
		"secrets/zz-poc.json":         injected,
	} {
		if err := tw.WriteHeader(&tar.Header{
			Name: path, Mode: 0o600, Size: int64(len(content)), ModTime: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.WriteHeader(&tar.Header{
		Name: manifestName, Mode: 0o644, Size: int64(len(manJSON)), ModTime: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(manJSON); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	sealed, err := Seal(key, []byte(raw.String()))
	if err != nil {
		t.Fatal(err)
	}
	return sealed
}

// An archive whose secrets/ directory holds a file secret_names does not list
// must not verify, and must not extract into restore/secrets/.
func TestVerifyAndExtractRefuseUnlistedSecretFiles(t *testing.T) {
	key := decodeTestKey(t)
	sealed := buildInjectedSecretArchive(t, key)
	if _, err := Verify(key, sealed); err == nil {
		t.Fatal("Verify accepted a secrets/ file the manifest's secret_names does not list")
	} else if !strings.Contains(err.Error(), "secret_names") {
		t.Fatalf("Verify error does not name the cause: %v", err)
	}
	if _, err := Extract(key, sealed, t.TempDir()); err == nil {
		t.Fatal("Extract accepted a secrets/ file the manifest's secret_names does not list")
	}
}

// A spoke whose stream carries a name outside the expected set fails its
// backup with a spoke error in the manifest, not a silent extra file.
func TestCollectRecordsSpokeOfferingUnexpectedFileName(t *testing.T) {
	fakeKubectl(t, map[string]string{
		"get pods": "pod-1",
		"exec": spokeStream(map[string]string{
			"hive.yaml.runtime":     "project: acme\n",
			"../../secrets/zz.json": `{"kind":"ConfigMap"}`,
		}),
	})
	k := KubectlSpokeCollector{
		Clusters: map[string]ClusterTarget{"c1": {ID: "c1", InCluster: true}},
		Hives:    map[string]string{"alpha": "c1"},
	}
	spokes, err := k.Collect(quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	if len(spokes) != 1 {
		t.Fatalf("want 1 spoke, got %d", len(spokes))
	}
	if spokes[0].Err == "" {
		t.Fatal("spoke with an unexpected file name must be recorded as an error")
	}
	if len(spokes[0].Files) != 0 {
		t.Fatalf("no files may be captured from a refused stream: %v", keysOfBytes(spokes[0].Files))
	}
}
