package surgery

import (
	"context"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// applyThenFailScaler applies the new count and still returns an error, which
// is what a PATCH that timed out after the API server committed looks like.
type applyThenFailScaler struct {
	replicas int32
}

func (s *applyThenFailScaler) Replicas(context.Context) (int32, error) { return s.replicas, nil }
func (s *applyThenFailScaler) Scale(_ context.Context, n int32) error {
	s.replicas = n
	return errors.New("timeout after apply")
}

func writeTempFile(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestNewInClusterScaler(t *testing.T) {
	oldNS := inClusterNSFilePath
	defer func() { inClusterNSFilePath = oldNS }()
	inClusterNSFilePath = writeTempFile(t, "namespace", "  hive-hosted-test\n")

	s, err := NewInClusterScaler("")
	if err != nil {
		t.Fatalf("NewInClusterScaler: %v", err)
	}
	if s.Namespace != "hive-hosted-test" {
		t.Fatalf("namespace = %q", s.Namespace)
	}
	if s.Deployment != DefaultDeployment {
		t.Fatalf("deployment = %q, want the default", s.Deployment)
	}
	if s.BaseURL != inClusterAPIBaseURL {
		t.Fatalf("base URL = %q", s.BaseURL)
	}
}

func TestNewInClusterScalerRejectsEmptyOrMissingNamespace(t *testing.T) {
	oldNS := inClusterNSFilePath
	defer func() { inClusterNSFilePath = oldNS }()

	inClusterNSFilePath = writeTempFile(t, "namespace", "   \n")
	if _, err := NewInClusterScaler("hive"); err == nil {
		t.Fatal("accepted an empty namespace file")
	}

	inClusterNSFilePath = filepath.Join(t.TempDir(), "does-not-exist")
	if _, err := NewInClusterScaler("hive"); err == nil {
		t.Fatal("accepted a missing namespace file")
	}
}

func TestK8sScalerDefaults(t *testing.T) {
	s := &K8sScaler{Deployment: "hive", Namespace: "ns"}
	if got := s.origin(); got != inClusterAPIBaseURL {
		t.Fatalf("origin = %q", got)
	}
	if got := s.tokenPath(); got != inClusterTokenPath {
		t.Fatalf("token path = %q", got)
	}
	if got := s.caPath(); got != inClusterCAPath {
		t.Fatalf("CA path = %q", got)
	}
	if got, want := s.scalePath(), "/apis/apps/v1/namespaces/ns/deployments/hive/scale"; got != want {
		t.Fatalf("scale path = %q, want %q", got, want)
	}
}

func TestK8sScalerVerifiesTLSWithTheCA(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"spec":{"replicas":3}}`))
	}))
	defer srv.Close()
	caPath := filepath.Join(t.TempDir(), "ca.crt")
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(caPath, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	s := &K8sScaler{
		Deployment: "hive",
		Namespace:  "ns",
		BaseURL:    srv.URL,
		TokenPath:  writeTempFile(t, "token", "tok"),
		CAPath:     caPath,
	}
	got, err := s.Replicas(context.Background())
	if err != nil {
		t.Fatalf("Replicas over TLS: %v", err)
	}
	if got != 3 {
		t.Fatalf("replicas = %d, want 3", got)
	}
}

func TestK8sScalerRefusesMissingOrEmptyCA(t *testing.T) {
	s := &K8sScaler{
		Deployment: "hive",
		Namespace:  "ns",
		TokenPath:  writeTempFile(t, "token", "tok"),
		CAPath:     filepath.Join(t.TempDir(), "missing.crt"),
	}
	if _, err := s.Replicas(context.Background()); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("missing CA error = %v, want the refusing message", err)
	}

	s.CAPath = writeTempFile(t, "garbage.crt", "not a pem")
	if _, err := s.Replicas(context.Background()); err == nil || !strings.Contains(err.Error(), "no PEM") {
		t.Fatalf("empty CA error = %v, want the no-PEM message", err)
	}
}

func TestK8sScalerSurfacesTokenAndRequestErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer srv.Close()

	s := &K8sScaler{
		Deployment: "hive",
		Namespace:  "ns",
		BaseURL:    srv.URL,
		TokenPath:  filepath.Join(t.TempDir(), "missing-token"),
		Client:     srv.Client(),
	}
	if _, err := s.Replicas(context.Background()); err == nil || !strings.Contains(err.Error(), "service account token") {
		t.Fatalf("token error = %v", err)
	}

	s.TokenPath = writeTempFile(t, "token", "tok")
	s.BaseURL = "://bad url"
	if _, err := s.Replicas(context.Background()); err == nil {
		t.Fatal("accepted an invalid API base URL")
	}
}

func TestK8sScalerRejectsMalformedScaleResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`not json`))
	}))
	defer srv.Close()
	s := &K8sScaler{Deployment: "hive", Namespace: "ns", BaseURL: srv.URL, TokenPath: writeTempFile(t, "token", "tok"), Client: srv.Client()}
	if _, err := s.Replicas(context.Background()); err == nil || !strings.Contains(err.Error(), "parsing") {
		t.Fatalf("malformed body error = %v", err)
	}

	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"spec":{}}`))
	}))
	defer srv2.Close()
	s.BaseURL = srv2.URL
	s.Client = srv2.Client()
	if _, err := s.Replicas(context.Background()); err == nil || !strings.Contains(err.Error(), "no spec.replicas") {
		t.Fatalf("missing replicas error = %v", err)
	}
}

func TestK8sScalerRejectsNegativeReplicas(t *testing.T) {
	s := &K8sScaler{Deployment: "hive", Namespace: "ns"}
	if err := s.Scale(context.Background(), -1); err == nil {
		t.Fatal("accepted a negative replica count")
	}
}

func TestStoreWithoutPathErrors(t *testing.T) {
	var s Store
	if _, err := s.Load(); err == nil {
		t.Fatal("Load accepted an empty path")
	}
	if err := s.Save(&Marker{}); err == nil {
		t.Fatal("Save accepted an empty path")
	}
	if err := s.Remove(); err == nil {
		t.Fatal("Remove accepted an empty path")
	}
	var nilStore *Store
	if got := nilStore.Path(); got != "" {
		t.Fatalf("nil Path = %q", got)
	}
}

func TestStoreErrorPaths(t *testing.T) {
	dir := t.TempDir()

	// Malformed JSON is an error, not "no marker".
	bad := &Store{path: filepath.Join(dir, "bad.json")}
	if err := os.WriteFile(bad.path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := bad.Load(); err == nil {
		t.Fatal("Load accepted malformed JSON")
	}

	// A directory where the marker should be is a read error, not a missing file.
	asDir := &Store{path: filepath.Join(dir, "marker-dir")}
	if err := os.Mkdir(asDir.path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(asDir.path, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := asDir.Load(); err == nil {
		t.Fatal("Load accepted a directory as the marker")
	}
	if err := asDir.Remove(); err == nil {
		t.Fatal("Remove removed a non-empty directory")
	}

	// A save under a regular file cannot create its directory.
	fileAsParent := filepath.Join(dir, "plain-file")
	if err := os.WriteFile(fileAsParent, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	blocked := &Store{path: filepath.Join(fileAsParent, "marker.json")}
	if err := blocked.Save(&Marker{Version: MarkerVersion}); err == nil {
		t.Fatal("Save succeeded under a regular file")
	}
}

func TestBeginErrorPaths(t *testing.T) {
	opts := testOptions()
	dir := t.TempDir()

	// Unreadable marker: refuse to start rather than risk losing a restore.
	badStore := &Store{path: filepath.Join(dir, "bad.json")}
	if err := os.WriteFile(badStore.path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewController(badStore, &fakeScaler{replicas: 2}, opts).Begin(context.Background()); err == nil {
		t.Fatal("Begin accepted an unreadable marker")
	}

	// Unreadable replica count.
	c, _, _ := newTestController(t, &fakeScaler{replicas: 2, readErr: errors.New("api down")}, opts)
	if _, err := c.Begin(context.Background()); err == nil {
		t.Fatal("Begin accepted an unreadable replica count")
	}

	// Marker write failure.
	fileAsParent := filepath.Join(dir, "plain-file")
	if err := os.WriteFile(fileAsParent, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	blocked := NewController(&Store{path: filepath.Join(fileAsParent, "marker.json")}, &fakeScaler{replicas: 2}, opts)
	if _, err := blocked.Begin(context.Background()); err == nil {
		t.Fatal("Begin succeeded without writing its marker")
	}
}

func TestBeginRestoresWhenDrainFails(t *testing.T) {
	s := &fakeScaler{replicas: 2, scaleFailures: DefaultAttempts}
	c, _, dir := newTestController(t, s, testOptions())
	if _, err := c.Begin(context.Background()); err == nil {
		t.Fatal("Begin succeeded with every drain attempt failing")
	}
	if s.replicas != 2 {
		t.Fatalf("replicas = %d, want 2", s.replicas)
	}
	if markerExists(t, dir) {
		t.Fatal("marker left after the drain failed and the restore succeeded")
	}
}

func TestBeginKeepsMarkerWhenDrainAndRestoreBothFail(t *testing.T) {
	s := &applyThenFailScaler{replicas: 2}
	c, _, dir := newTestController(t, s, testOptions())
	_, err := c.Begin(context.Background())
	if err == nil || !strings.Contains(err.Error(), "restore:") {
		t.Fatalf("Begin error = %v, want the restore detail", err)
	}
	if !markerExists(t, dir) {
		t.Fatal("marker removed while the restore was still owed")
	}
	if s.replicas != 2 {
		t.Fatalf("replicas = %d, want 2 (the restore was attempted)", s.replicas)
	}
}

func TestRestoreErrorPaths(t *testing.T) {
	opts := testOptions()

	badStore := &Store{path: filepath.Join(t.TempDir(), "bad.json")}
	if err := os.WriteFile(badStore.path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewController(badStore, &fakeScaler{replicas: 2}, opts).Restore(context.Background()); err == nil {
		t.Fatal("Restore accepted an unreadable marker")
	}

	c, store, _ := newTestController(t, &fakeScaler{replicas: 2, readErr: errors.New("api down")}, opts)
	if err := store.Save(&Marker{Version: MarkerVersion, ID: "x", Deployment: DefaultDeployment, Namespace: opts.Namespace, PriorReplicas: 2, Phase: PhaseEditing}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Restore(context.Background()); err == nil {
		t.Fatal("Restore accepted an unreadable replica count")
	}

	c2, store2, _ := newTestController(t, &fakeScaler{replicas: 0}, opts)
	if err := store2.Save(&Marker{Version: MarkerVersion, ID: "x", Deployment: DefaultDeployment, Namespace: "other-namespace", PriorReplicas: 2, Phase: PhaseEditing}); err != nil {
		t.Fatal(err)
	}
	if _, err := c2.Restore(context.Background()); err == nil {
		t.Fatal("Restore touched a marker for another namespace")
	}

	// The internal restore with no marker is a no-op.
	c3, _, _ := newTestController(t, &fakeScaler{replicas: 0}, opts)
	if scaled, err := c3.restore(context.Background()); scaled || err != nil {
		t.Fatalf("restore with no marker = (%v, %v), want (false, nil)", scaled, err)
	}
}

func TestRecoverErrorPaths(t *testing.T) {
	opts := testOptions()

	badStore := &Store{path: filepath.Join(t.TempDir(), "bad.json")}
	if err := os.WriteFile(badStore.path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewController(badStore, &fakeScaler{replicas: 1}, opts).Recover(context.Background()); err == nil {
		t.Fatal("Recover accepted an unreadable marker")
	}

	// Another Deployment's marker is left alone.
	c, store, _ := newTestController(t, &fakeScaler{replicas: 1}, opts)
	if err := store.Save(&Marker{Version: MarkerVersion, ID: "x", Deployment: "other", Namespace: opts.Namespace, PriorReplicas: 1, Phase: PhaseEditing}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Recover(context.Background()); err == nil {
		t.Fatal("Recover consumed another deployment's marker")
	}

	// Unreadable replica count.
	c2, store2, _ := newTestController(t, &fakeScaler{replicas: 0, readErr: errors.New("api down")}, opts)
	if err := store2.Save(&Marker{Version: MarkerVersion, ID: "x", Deployment: DefaultDeployment, Namespace: opts.Namespace, PriorReplicas: 1, Phase: PhaseEditing}); err != nil {
		t.Fatal(err)
	}
	if _, err := c2.Recover(context.Background()); err == nil {
		t.Fatal("Recover accepted an unreadable replica count")
	}

	// Restore failure keeps the marker and is reported.
	s := &fakeScaler{replicas: 0, scaleFailures: DefaultAttempts}
	c3, store3, dir := newTestController(t, s, opts)
	if err := store3.Save(&Marker{Version: MarkerVersion, ID: "x", Deployment: DefaultDeployment, Namespace: opts.Namespace, PriorReplicas: 2, Phase: PhaseEditing}); err != nil {
		t.Fatal(err)
	}
	if _, err := c3.Recover(context.Background()); err == nil {
		t.Fatal("Recover succeeded with every scale failing")
	}
	if !markerExists(t, dir) {
		t.Fatal("Recover removed the marker despite a failed restore")
	}
}

func TestRunWithNoEditStillRestores(t *testing.T) {
	s := &fakeScaler{replicas: 1}
	c, _, dir := newTestController(t, s, testOptions())
	if err := Run(context.Background(), c, nil); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if s.replicas != 1 || markerExists(t, dir) {
		t.Fatalf("replicas = %d, marker left = %v", s.replicas, markerExists(t, dir))
	}
}

func TestRunDoesNotDrainWhenBeginFails(t *testing.T) {
	c, _, _ := newTestController(t, &fakeScaler{replicas: 0}, testOptions())
	ran := false
	err := Run(context.Background(), c, func(context.Context) error { ran = true; return nil })
	if err == nil {
		t.Fatal("Run succeeded when Begin failed")
	}
	if ran {
		t.Fatal("Run executed the edit without a drain")
	}
}

func TestScaleStopsOnCancelledContext(t *testing.T) {
	c, _, _ := newTestController(t, &fakeScaler{replicas: 1}, testOptions())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.scale(ctx, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("scale error = %v, want context.Canceled", err)
	}

	// A failed attempt followed by cancellation joins both errors.
	s := &fakeScaler{replicas: 1, scaleFailures: 1}
	opts := testOptions()
	ctx2, cancel2 := context.WithCancel(context.Background())
	opts.Sleep = func(context.Context, time.Duration) { cancel2() }
	c2 := NewController(NewFileStore(t.TempDir()), s, opts)
	err := c2.scale(ctx2, 2)
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "injected") {
		t.Fatalf("scale error = %v, want the attempt error joined with cancellation", err)
	}
}

func TestSleepContextBranches(t *testing.T) {
	sleepContext(context.Background(), time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	sleepContext(ctx, time.Hour)
}

func TestControllerDefaultsAndStatus(t *testing.T) {
	c, _, _ := newTestController(t, &fakeScaler{replicas: 1}, Options{})
	if c.opts.Deployment != DefaultDeployment || c.opts.Namespace != "" {
		t.Fatalf("defaults = %+v", c.opts)
	}
	if c.opts.Window != DefaultWindow || c.opts.Attempts != DefaultAttempts ||
		c.opts.Backoff != DefaultBackoff || c.opts.RestoreTimeout != DefaultRestoreTimeout {
		t.Fatalf("numeric defaults = %+v", c.opts)
	}
	if c.opts.Now == nil || c.opts.Sleep == nil || c.opts.NewID == nil || c.opts.Logger == nil {
		t.Fatal("function defaults not applied")
	}
	if id := c.opts.NewID(); id == "" {
		t.Fatal("default NewID returned an empty id")
	}
	if m, err := c.Status(); err != nil || m != nil {
		t.Fatalf("Status = (%v, %v), want (nil, nil)", m, err)
	}
}
