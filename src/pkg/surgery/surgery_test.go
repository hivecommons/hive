package surgery

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeScaler is an in-memory Scaler. scaleFailures makes the next N Scale
// calls fail, so the retry paths can be driven deterministically.
type fakeScaler struct {
	replicas      int32
	scaleCalls    []int32
	readCalls     int
	scaleFailures int
	readErr       error
}

func (f *fakeScaler) Replicas(context.Context) (int32, error) {
	f.readCalls++
	if f.readErr != nil {
		return 0, f.readErr
	}
	return f.replicas, nil
}

func (f *fakeScaler) Scale(_ context.Context, n int32) error {
	f.scaleCalls = append(f.scaleCalls, n)
	if f.scaleFailures > 0 {
		f.scaleFailures--
		return errors.New("injected scale failure")
	}
	f.replicas = n
	return nil
}

func testOptions() Options {
	o := DefaultOptions()
	o.Namespace = "hive-hosted-test"
	o.Sleep = func(context.Context, time.Duration) {}
	o.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	return o
}

func newTestController(t *testing.T, s Scaler, opts Options) (*Controller, *Store, string) {
	t.Helper()
	dir := t.TempDir()
	store := NewFileStore(dir)
	return NewController(store, s, opts), store, dir
}

func markerExists(t *testing.T, dir string) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(dir, MarkerFileName))
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil {
		t.Fatalf("stat marker: %v", err)
	}
	return true
}

// Restore on success: Run drains to 0, the edit sees the drained hive, and the
// prior count is back before Run returns.
func TestRunRestoresOnSuccess(t *testing.T) {
	s := &fakeScaler{replicas: 3}
	c, _, dir := newTestController(t, s, testOptions())
	sawDrained := false
	err := Run(context.Background(), c, func(context.Context) error {
		if s.replicas != 0 {
			t.Fatalf("edit ran with replicas = %d, want 0", s.replicas)
		}
		sawDrained = true
		return nil
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !sawDrained {
		t.Fatal("edit did not run")
	}
	if s.replicas != 3 {
		t.Fatalf("replicas after Run = %d, want 3", s.replicas)
	}
	if markerExists(t, dir) {
		t.Fatal("marker left behind after a successful surgery")
	}
	if got := s.scaleCalls; len(got) < 2 || got[0] != 0 || got[len(got)-1] != 3 {
		t.Fatalf("scale calls = %v, want 0 then 3", got)
	}
}

// Restore on edit failure: the edit error is returned, and the drain is still
// undone.
func TestRunRestoresOnEditFailure(t *testing.T) {
	s := &fakeScaler{replicas: 2}
	c, _, dir := newTestController(t, s, testOptions())
	editErr := errors.New("yaml did not validate")
	err := Run(context.Background(), c, func(context.Context) error { return editErr })
	if !errors.Is(err, editErr) {
		t.Fatalf("Run error = %v, want %v", err, editErr)
	}
	if s.replicas != 2 {
		t.Fatalf("replicas after failed edit = %d, want 2", s.replicas)
	}
	if markerExists(t, dir) {
		t.Fatal("marker left behind after a failed edit")
	}
}

// A cancelled edit context must not cancel the restore: Run gives the restore
// its own bounded context.
func TestRunRestoresAfterEditContextCancelled(t *testing.T) {
	s := &fakeScaler{replicas: 1}
	c, _, dir := newTestController(t, s, testOptions())
	ctx, cancel := context.WithCancel(context.Background())
	err := Run(ctx, c, func(context.Context) error {
		cancel()
		return ctx.Err()
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run error = %v, want context.Canceled", err)
	}
	if s.replicas != 1 {
		t.Fatalf("replicas = %d, want 1 after a cancelled edit", s.replicas)
	}
	if markerExists(t, dir) {
		t.Fatal("marker left behind")
	}
}

// Restore after a restart: the first process dies with the hive at 0 and its
// marker on the volume; the next start consumes the marker and scales back.
func TestRecoverAfterRestartRestoresPendingMarker(t *testing.T) {
	s := &fakeScaler{replicas: 4}
	opts := testOptions()
	dir := t.TempDir()
	store := NewFileStore(dir)
	first := NewController(store, s, opts)
	if _, err := first.Begin(context.Background()); err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if s.replicas != 0 {
		t.Fatalf("replicas after Begin = %d, want 0", s.replicas)
	}
	if !markerExists(t, dir) {
		t.Fatal("Begin did not leave a durable marker")
	}

	// Process restart: a new Controller over the same volume and cluster.
	second := NewController(NewFileStore(dir), s, opts)
	outcome, err := second.Recover(context.Background())
	if err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if outcome != OutcomeRestored {
		t.Fatalf("outcome = %s, want %s", outcome, OutcomeRestored)
	}
	if s.replicas != 4 {
		t.Fatalf("replicas after recover = %d, want 4", s.replicas)
	}
	if markerExists(t, dir) {
		t.Fatal("marker not consumed by Recover")
	}
}

// Idempotence: a second restore is a no-op and does not scale, and a marker
// for an already-running hive is only cleared.
func TestRestoreIsIdempotent(t *testing.T) {
	s := &fakeScaler{replicas: 2}
	c, _, dir := newTestController(t, s, testOptions())
	if _, err := c.Begin(context.Background()); err != nil {
		t.Fatalf("Begin: %v", err)
	}
	// Someone scaled the hive back up before the restore ran.
	s.replicas = 2
	callsBefore := len(s.scaleCalls)

	scaled, err := c.Restore(context.Background())
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if scaled {
		t.Fatal("Restore reported a scale for an already-running hive")
	}
	if len(s.scaleCalls) != callsBefore {
		t.Fatalf("Restore scaled an already-running hive: %v", s.scaleCalls)
	}
	if markerExists(t, dir) {
		t.Fatal("marker not cleared")
	}

	// Second call: no marker, no work.
	scaled, err = c.Restore(context.Background())
	if err != nil || scaled {
		t.Fatalf("second Restore = (%v, %v), want (false, nil)", scaled, err)
	}
}

// A second surgery must not begin while the marker is pending, or it would
// overwrite the first restore target.
func TestSecondSurgeryRefusedWhilePending(t *testing.T) {
	s := &fakeScaler{replicas: 2}
	c, _, _ := newTestController(t, s, testOptions())
	if _, err := c.Begin(context.Background()); err != nil {
		t.Fatalf("Begin: %v", err)
	}
	_, err := c.Begin(context.Background())
	if !errors.Is(err, ErrSurgeryPending) {
		t.Fatalf("second Begin error = %v, want ErrSurgeryPending", err)
	}
	if s.scaleCalls[0] != 0 {
		t.Fatalf("scale calls = %v, want the first drain only", s.scaleCalls)
	}
}

// Beginning a surgery on an already-drained hive must refuse: it has no prior
// count to restore, and recording 0 would restore to 0 (this bug).
func TestBeginRefusesAlreadyDrainedHive(t *testing.T) {
	s := &fakeScaler{replicas: 0}
	c, _, dir := newTestController(t, s, testOptions())
	_, err := c.Begin(context.Background())
	if err == nil {
		t.Fatal("Begin accepted a hive already at 0 replicas")
	}
	if !strings.Contains(err.Error(), "no prior count") {
		t.Fatalf("error = %v, want the no-prior-count refusal", err)
	}
	if markerExists(t, dir) {
		t.Fatal("a refused Begin wrote a marker")
	}
}

// A transient scale failure is retried, and the restore still lands.
func TestRestoreRetriesTransientFailures(t *testing.T) {
	s := &fakeScaler{replicas: 2}
	c, _, dir := newTestController(t, s, testOptions())
	if _, err := c.Begin(context.Background()); err != nil {
		t.Fatalf("Begin: %v", err)
	}
	// Two failed scale-ups, then success.
	s.scaleFailures = 2
	scaled, err := c.Restore(context.Background())
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if !scaled || s.replicas != 2 {
		t.Fatalf("restore = (%v, replicas %d), want (true, 2)", scaled, s.replicas)
	}
	if markerExists(t, dir) {
		t.Fatal("marker left after a restored hive")
	}
}

// When every retry fails the marker survives, and a later Recover completes
// the restore.
func TestRestoreKeepsMarkerOnFailureAndRecoverCompletes(t *testing.T) {
	s := &fakeScaler{replicas: 2}
	c, _, dir := newTestController(t, s, testOptions())
	if _, err := c.Begin(context.Background()); err != nil {
		t.Fatalf("Begin: %v", err)
	}
	s.scaleFailures = DefaultAttempts
	if _, err := c.Restore(context.Background()); err == nil {
		t.Fatal("Restore succeeded with every scale failing")
	}
	if !markerExists(t, dir) {
		t.Fatal("marker removed despite a failed restore")
	}
	// The next start recovers.
	outcome, err := c.Recover(context.Background())
	if err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if outcome != OutcomeRestored || s.replicas != 2 {
		t.Fatalf("Recover = (%s, replicas %d), want (%s, 2)", outcome, s.replicas, OutcomeRestored)
	}
	if markerExists(t, dir) {
		t.Fatal("marker not consumed")
	}
}

// A marker for another Deployment is left alone (a shared volume must not
// restore a neighbour).
func TestRestoreIgnoresMarkerForAnotherDeployment(t *testing.T) {
	s := &fakeScaler{replicas: 2}
	c, store, _ := newTestController(t, s, testOptions())
	if err := store.Save(&Marker{Version: MarkerVersion, ID: "x", Deployment: "other", Namespace: "ns", PriorReplicas: 5, Phase: PhaseEditing}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if _, err := c.Restore(context.Background()); err == nil {
		t.Fatal("Restore touched a marker for another deployment")
	}
	if _, err := store.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if s.replicas != 2 {
		t.Fatalf("replicas = %d, want 2", s.replicas)
	}
}

// The boot recovery clears a stale marker without scaling a running hive.
func TestRecoverClearsMarkerWhenAlreadyRunning(t *testing.T) {
	s := &fakeScaler{replicas: 1}
	c, store, dir := newTestController(t, s, testOptions())
	if err := store.Save(&Marker{Version: MarkerVersion, ID: "x", Deployment: DefaultDeployment, Namespace: "hive-hosted-test", PriorReplicas: 1, Phase: PhaseEditing}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	outcome, err := c.Recover(context.Background())
	if err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if outcome != OutcomeCleared {
		t.Fatalf("outcome = %s, want %s", outcome, OutcomeCleared)
	}
	if len(s.scaleCalls) != 0 {
		t.Fatalf("Recover scaled a running hive: %v", s.scaleCalls)
	}
	if markerExists(t, dir) {
		t.Fatal("marker not consumed")
	}
}

func TestStoreRefusesUnknownMarkerVersion(t *testing.T) {
	store := NewFileStore(t.TempDir())
	raw, _ := json.Marshal(map[string]any{"version": MarkerVersion + 1, "deployment": "hive"})
	if err := os.WriteFile(store.Path(), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(); err == nil {
		t.Fatal("Load accepted a future marker version")
	}
}

func TestStoreRoundTrip(t *testing.T) {
	store := NewFileStore(t.TempDir())
	m := &Marker{Version: MarkerVersion, ID: "abc", Deployment: "hive", Namespace: "ns", PriorReplicas: 2, Phase: PhaseEditing}
	if err := store.Save(m); err != nil {
		t.Fatalf("Save: %v", err)
	}
	got, err := store.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.ID != m.ID || got.PriorReplicas != m.PriorReplicas || got.Phase != m.Phase {
		t.Fatalf("round trip = %+v, want %+v", got, m)
	}
	if err := store.Remove(); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if err := store.Remove(); err != nil {
		t.Fatalf("second Remove: %v", err)
	}
	if got, err := store.Load(); err != nil || got != nil {
		t.Fatalf("Load after Remove = (%v, %v), want (nil, nil)", got, err)
	}
}

// K8sScaler talks to the scale subresource: GET reads spec.replicas, PATCH
// sends a merge-patch body.
func TestK8sScalerReadsAndScales(t *testing.T) {
	var gotMethod, gotPath, gotAuth, gotContentType string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		gotAuth, gotContentType = r.Header.Get("Authorization"), r.Header.Get("Content-Type")
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"kind":"Scale","spec":{"replicas":2}}`)
	}))
	defer srv.Close()

	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte("test-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &K8sScaler{
		Deployment: "hive",
		Namespace:  "hive-hosted-test",
		BaseURL:    srv.URL,
		TokenPath:  tokenPath,
		Client:     srv.Client(),
	}
	ctx := context.Background()
	got, err := s.Replicas(ctx)
	if err != nil {
		t.Fatalf("Replicas: %v", err)
	}
	if got != 2 {
		t.Fatalf("Replicas = %d, want 2", got)
	}
	if gotMethod != http.MethodGet {
		t.Fatalf("method = %s, want GET", gotMethod)
	}
	if want := "/apis/apps/v1/namespaces/hive-hosted-test/deployments/hive/scale"; gotPath != want {
		t.Fatalf("path = %s, want %s", gotPath, want)
	}
	if gotAuth != "Bearer test-token" {
		t.Fatalf("auth = %q, want the bearer token", gotAuth)
	}

	if err := s.Scale(ctx, 0); err != nil {
		t.Fatalf("Scale: %v", err)
	}
	if gotMethod != http.MethodPatch {
		t.Fatalf("method = %s, want PATCH", gotMethod)
	}
	if gotContentType != mergePatchContentType {
		t.Fatalf("content type = %q, want %q", gotContentType, mergePatchContentType)
	}
	if string(gotBody) != `{"spec":{"replicas":0}}` {
		t.Fatalf("body = %s", gotBody)
	}
}

func TestK8sScalerSurfacesAPIError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "forbidden: cannot patch deployments/scale", http.StatusForbidden)
	}))
	defer srv.Close()
	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &K8sScaler{Deployment: "hive", Namespace: "ns", BaseURL: srv.URL, TokenPath: tokenPath, Client: srv.Client()}
	if err := s.Scale(context.Background(), 1); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("Scale error = %v, want an HTTP 403 error", err)
	}
}

// A long error body is quoted only up to maxErrorBody bytes.
func TestK8sScalerTruncatesLongErrorBodies(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, strings.Repeat("x", maxErrorBody*2), http.StatusInternalServerError)
	}))
	defer srv.Close()
	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &K8sScaler{Deployment: "hive", Namespace: "ns", BaseURL: srv.URL, TokenPath: tokenPath, Client: srv.Client()}
	err := s.Scale(context.Background(), 1)
	if err == nil {
		t.Fatal("Scale succeeded against a 500")
	}
	if len(err.Error()) > maxErrorBody+200 {
		t.Fatalf("error was not truncated: %d bytes", len(err.Error()))
	}
}
