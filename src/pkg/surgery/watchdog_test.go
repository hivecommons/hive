package surgery

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// fakeMetaScaler is a Scaler that also carries Deployment annotations, so the
// watchdog can be driven without a cluster.
type fakeMetaScaler struct {
	fakeScaler
	anns       map[string]string
	patchedSet map[string]string
	removed    []string
	patchErr   error
	patchCalls int
}

func (f *fakeMetaScaler) Annotations(context.Context) (map[string]string, error) {
	if f.anns == nil {
		return map[string]string{}, nil
	}
	out := make(map[string]string, len(f.anns))
	for k, v := range f.anns {
		out[k] = v
	}
	return out, nil
}

func (f *fakeMetaScaler) PatchAnnotations(_ context.Context, set map[string]string, remove []string) error {
	f.patchCalls++
	if f.patchErr != nil {
		return f.patchErr
	}
	if f.anns == nil {
		f.anns = map[string]string{}
	}
	for k, v := range set {
		f.anns[k] = v
	}
	for _, k := range remove {
		delete(f.anns, k)
	}
	f.patchedSet = set
	f.removed = remove
	return nil
}

func surgeryAnns(prior string, windowEnd time.Time, id string) map[string]string {
	return map[string]string{
		AnnotationPriorReplicas: prior,
		AnnotationWindowEnd:     windowEnd.UTC().Format(time.RFC3339),
		AnnotationSurgeryID:     id,
	}
}

func watchdogOptions(now time.Time) Options {
	o := testOptions()
	o.Now = func() time.Time { return now }
	return o
}

func TestWatchdogRunningHiveIsLeftAlone(t *testing.T) {
	s := &fakeMetaScaler{fakeScaler: fakeScaler{replicas: 1}}
	wd := NewWatchdog(s, nil, watchdogOptions(time.Now()))
	obs, err := wd.Check(context.Background())
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if obs.Action != WatchRunning {
		t.Fatalf("action = %q, want running", obs.Action)
	}
	if len(s.scaleCalls) != 0 {
		t.Fatalf("scale calls = %v, want none", s.scaleCalls)
	}
}

func TestWatchdogWaitsInsideTheWindow(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	s := &fakeMetaScaler{fakeScaler: fakeScaler{replicas: 0}, anns: surgeryAnns("2", now.Add(10*time.Minute), "abc")}
	wd := NewWatchdog(s, nil, watchdogOptions(now))
	obs, err := wd.Check(context.Background())
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if obs.Action != WatchWaiting {
		t.Fatalf("action = %q, want waiting", obs.Action)
	}
	if len(s.scaleCalls) != 0 {
		t.Fatalf("scale calls = %v, want none inside the window", s.scaleCalls)
	}
	if len(s.removed) != 0 {
		t.Fatalf("removed annotations = %v, want none", s.removed)
	}
}

func TestWatchdogRestoresAfterTheWindow(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	s := &fakeMetaScaler{fakeScaler: fakeScaler{replicas: 0}, anns: surgeryAnns("2", now.Add(-time.Minute), "abc")}
	dir := t.TempDir()
	store := NewFileStore(dir)
	marker := &Marker{
		Version: MarkerVersion, ID: "abc", Deployment: DefaultDeployment,
		Namespace: "hive-hosted-test", PriorReplicas: 2,
		WindowEnd: now.Add(-time.Minute), Phase: PhaseEditing,
	}
	if err := store.Save(marker); err != nil {
		t.Fatal(err)
	}
	wd := NewWatchdog(s, store, watchdogOptions(now))
	obs, err := wd.Check(context.Background())
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if obs.Action != WatchRestored {
		t.Fatalf("action = %q, want restored", obs.Action)
	}
	if len(s.scaleCalls) != 1 || s.scaleCalls[0] != 2 {
		t.Fatalf("scale calls = %v, want [2]", s.scaleCalls)
	}
	if markerExists(t, dir) {
		t.Fatal("marker left after the watchdog restored the hive")
	}
	if _, ok := s.anns[AnnotationPriorReplicas]; ok {
		t.Fatalf("restore-target annotation left behind: %v", s.anns)
	}
}

func TestWatchdogRestoresFromAnnotationsWithoutStore(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	s := &fakeMetaScaler{fakeScaler: fakeScaler{replicas: 0}, anns: surgeryAnns("3", now.Add(-time.Minute), "abc")}
	wd := NewWatchdog(s, nil, watchdogOptions(now))
	obs, err := wd.Check(context.Background())
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if obs.Action != WatchRestored || obs.PriorReplicas != 3 {
		t.Fatalf("observation = %+v, want restored to 3", obs)
	}
}

func TestWatchdogAlertsOnZeroWithoutATarget(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	s := &fakeMetaScaler{fakeScaler: fakeScaler{replicas: 0}}
	wd := NewWatchdog(s, nil, watchdogOptions(now))
	obs, err := wd.Check(context.Background())
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if obs.Action != WatchAlert {
		t.Fatalf("action = %q, want alert", obs.Action)
	}
	if len(s.scaleCalls) != 0 {
		t.Fatalf("scale calls = %v; a hive with no target must never be scaled blindly", s.scaleCalls)
	}
}

func TestWatchdogAlertsOnMalformedPriorAnnotation(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	s := &fakeMetaScaler{fakeScaler: fakeScaler{replicas: 0}, anns: map[string]string{
		AnnotationPriorReplicas: "not-a-number",
		AnnotationWindowEnd:     now.Add(-time.Minute).Format(time.RFC3339),
	}}
	wd := NewWatchdog(s, nil, watchdogOptions(now))
	obs, err := wd.Check(context.Background())
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if obs.Action != WatchAlert || len(s.scaleCalls) != 0 {
		t.Fatalf("observation = %+v scale calls = %v, want an alert and no scale", obs, s.scaleCalls)
	}
}

func TestWatchdogClearsStaleRecordOnRunningHive(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	s := &fakeMetaScaler{fakeScaler: fakeScaler{replicas: 1}, anns: surgeryAnns("2", now.Add(time.Hour), "abc")}
	store := NewFileStore(t.TempDir())
	if err := store.Save(&Marker{Version: MarkerVersion, ID: "abc", Deployment: DefaultDeployment, PriorReplicas: 2, Phase: PhaseEditing}); err != nil {
		t.Fatal(err)
	}
	wd := NewWatchdog(s, store, watchdogOptions(now))
	obs, err := wd.Check(context.Background())
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if obs.Action != WatchCleared {
		t.Fatalf("action = %q, want cleared", obs.Action)
	}
	if len(s.scaleCalls) != 0 {
		t.Fatalf("scale calls = %v; a running hive must never be scaled", s.scaleCalls)
	}
	if m, _ := store.Load(); m != nil {
		t.Fatalf("marker not cleared: %+v", m)
	}
}

func TestWatchdogKeepsTargetWhenRestoreFails(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	s := &fakeMetaScaler{
		fakeScaler: fakeScaler{replicas: 0, scaleFailures: DefaultAttempts},
		anns:       surgeryAnns("2", now.Add(-time.Minute), "abc"),
	}
	wd := NewWatchdog(s, nil, watchdogOptions(now))
	if _, err := wd.Check(context.Background()); err == nil {
		t.Fatal("Check succeeded with every scale failing")
	}
	if _, ok := s.anns[AnnotationPriorReplicas]; !ok {
		t.Fatal("restore target removed despite a failed restore")
	}
}

func TestWatchdogMarkerWinsOverAnnotation(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	s := &fakeMetaScaler{fakeScaler: fakeScaler{replicas: 0}, anns: surgeryAnns("5", now.Add(-time.Minute), "abc")}
	store := NewFileStore(t.TempDir())
	if err := store.Save(&Marker{
		Version: MarkerVersion, ID: "abc", Deployment: DefaultDeployment,
		PriorReplicas: 4, WindowEnd: now.Add(-time.Minute), Phase: PhaseEditing,
	}); err != nil {
		t.Fatal(err)
	}
	wd := NewWatchdog(s, store, watchdogOptions(now))
	obs, err := wd.Check(context.Background())
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if obs.Action != WatchRestored || obs.PriorReplicas != 4 {
		t.Fatalf("observation = %+v, want restored to 4", obs)
	}
	if len(s.scaleCalls) != 1 || s.scaleCalls[0] != 4 {
		t.Fatalf("scale calls = %v, want [4] (the marker is authoritative)", s.scaleCalls)
	}
}

func TestWatchdogIgnoresAnotherDeploymentsMarker(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	s := &fakeMetaScaler{fakeScaler: fakeScaler{replicas: 0}}
	store := NewFileStore(t.TempDir())
	if err := store.Save(&Marker{
		Version: MarkerVersion, ID: "other", Deployment: "some-other-deployment",
		PriorReplicas: 2, WindowEnd: now.Add(-time.Minute), Phase: PhaseEditing,
	}); err != nil {
		t.Fatal(err)
	}
	wd := NewWatchdog(s, store, watchdogOptions(now))
	obs, err := wd.Check(context.Background())
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if obs.Action != WatchAlert || len(s.scaleCalls) != 0 {
		t.Fatalf("observation = %+v, want an alert and no scale from another deployment's marker", obs)
	}
}

func TestWatchdogReportsAPICallErrors(t *testing.T) {
	s := &fakeMetaScaler{fakeScaler: fakeScaler{replicas: 0, readErr: errors.New("api down")}}
	wd := NewWatchdog(s, nil, watchdogOptions(time.Now()))
	if _, err := wd.Check(context.Background()); err == nil {
		t.Fatal("Check hid an unreadable replica count")
	}
}

// TestK8sScalerAnnotations covers the Deployment GET and the merge patch that
// mirrors the restore target.
func TestK8sScalerAnnotations(t *testing.T) {
	var patchedBody string
	var patchedPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			if r.URL.Path != "/apis/apps/v1/namespaces/ns/deployments/hive" {
				t.Errorf("GET path = %q", r.URL.Path)
			}
			_, _ = w.Write([]byte(`{"metadata":{"annotations":{"keep":"me"}}}`))
		case http.MethodPatch:
			patchedPath = r.URL.Path
			b, _ := io.ReadAll(r.Body)
			patchedBody = string(b)
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	s := &K8sScaler{Deployment: "hive", Namespace: "ns", BaseURL: srv.URL, TokenPath: writeTempFile(t, "token", "tok"), Client: srv.Client()}
	anns, err := s.Annotations(context.Background())
	if err != nil {
		t.Fatalf("Annotations: %v", err)
	}
	if anns["keep"] != "me" {
		t.Fatalf("annotations = %v", anns)
	}

	err = s.PatchAnnotations(context.Background(), map[string]string{AnnotationPriorReplicas: "2"}, []string{AnnotationWindowEnd})
	if err != nil {
		t.Fatalf("PatchAnnotations: %v", err)
	}
	if patchedPath != "/apis/apps/v1/namespaces/ns/deployments/hive" {
		t.Fatalf("patch path = %q", patchedPath)
	}
	var body struct {
		Metadata struct {
			Annotations map[string]*string `json:"annotations"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal([]byte(patchedBody), &body); err != nil {
		t.Fatalf("patch body %q: %v", patchedBody, err)
	}
	if v := body.Metadata.Annotations[AnnotationPriorReplicas]; v == nil || *v != "2" {
		t.Fatalf("patched prior replicas = %v", v)
	}
	if v, ok := body.Metadata.Annotations[AnnotationWindowEnd]; !ok || v != nil {
		t.Fatalf("window-end delete = %v (present %v), want an explicit null", v, ok)
	}
}

func TestK8sScalerAnnotationsEmptyAndNoOpPatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"metadata":{}}`))
	}))
	defer srv.Close()
	s := &K8sScaler{Deployment: "hive", Namespace: "ns", BaseURL: srv.URL, TokenPath: writeTempFile(t, "token", "tok"), Client: srv.Client()}
	anns, err := s.Annotations(context.Background())
	if err != nil {
		t.Fatalf("Annotations: %v", err)
	}
	if anns == nil || len(anns) != 0 {
		t.Fatalf("annotations = %v, want an empty non-nil map", anns)
	}
	if err := s.PatchAnnotations(context.Background(), nil, nil); err != nil {
		t.Fatalf("empty PatchAnnotations: %v", err)
	}
}

func TestK8sScalerAnnotationsSurfacesBadJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`not json`))
	}))
	defer srv.Close()
	s := &K8sScaler{Deployment: "hive", Namespace: "ns", BaseURL: srv.URL, TokenPath: writeTempFile(t, "token", "tok"), Client: srv.Client()}
	if _, err := s.Annotations(context.Background()); err == nil || !strings.Contains(err.Error(), "parsing") {
		t.Fatalf("error = %v, want a parse error", err)
	}
}

func TestRestoreFromAnnotationsWithoutMarker(t *testing.T) {
	now := time.Now().UTC()
	s := &fakeMetaScaler{fakeScaler: fakeScaler{replicas: 0}, anns: surgeryAnns("2", now.Add(time.Minute), "abc")}
	store := NewFileStore(t.TempDir()) // no marker file: the volume is unavailable
	c := NewController(store, s, testOptions())
	scaled, err := c.Restore(context.Background())
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if !scaled || s.replicas != 2 {
		t.Fatalf("scaled = %v replicas = %d, want true and 2", scaled, s.replicas)
	}
	if _, ok := s.anns[AnnotationPriorReplicas]; ok {
		t.Fatalf("restore-target annotation left behind: %v", s.anns)
	}
}

func TestBeginRefusesToDrainWhenTheTargetCannotBeMirrored(t *testing.T) {
	s := &fakeMetaScaler{
		fakeScaler: fakeScaler{replicas: 2},
		patchErr:   errors.New("forbidden: cannot patch deployments"),
	}
	store := NewFileStore(t.TempDir())
	c := NewController(store, s, testOptions())
	if _, err := c.Begin(context.Background()); err == nil {
		t.Fatal("Begin drained a hive it could not record a watchdog target for")
	}
	if s.replicas != 2 || len(s.scaleCalls) != 0 {
		t.Fatalf("replicas = %d scale calls = %v; the drain must not run", s.replicas, s.scaleCalls)
	}
	if m, _ := store.Load(); m != nil {
		t.Fatalf("marker left after the refused drain: %+v", m)
	}
}
