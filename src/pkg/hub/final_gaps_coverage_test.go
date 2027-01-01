package hub

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

// ============================================================
// saas_provision.go — provisionHive NFS+OCI branch + readSAToken success
// ============================================================

func TestProvisionHiveNFSWithOCI(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	installScriptedKubectl(t)

	// OCI FSS + export creation succeed against a local server -> the NFS/OCI
	// branch of provisionHive runs and stores the returned OCIDs.
	ociSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"id":"ocid1.thing.test"}`))
	}))
	defer ociSrv.Close()
	injectOCIConfig(t, testOCIConfig(t))
	pointOCIEndpointAt(t, ociSrv)

	h := &SaaSHive{ID: "hosted-nfs", Owner: "alice", Org: "acme", Repos: []string{"repo"}, PrimaryRepo: "repo", ACMMLevel: 2}
	req := &CreateHiveRequest{Org: "acme", Repos: "repo", PrimaryRepo: "repo", ACMMLevel: 2, ClusterID: "hive-oke"}
	// NFS storage triggers the OCI create branch.
	cluster := &ClusterConfig{ID: "hive-oke", InCluster: true, StorageType: storageTypeNFS, Domain: "hive.hivecommons.dev"}

	if err := provisionHive(h, req, cluster, nil, slog.Default()); err != nil {
		t.Fatalf("provisionHive NFS+OCI: %v", err)
	}
	if h.OCIFileSystemID == "" || h.OCIExportID == "" {
		t.Errorf("expected OCI IDs recorded, got fs=%q export=%q", h.OCIFileSystemID, h.OCIExportID)
	}
}
