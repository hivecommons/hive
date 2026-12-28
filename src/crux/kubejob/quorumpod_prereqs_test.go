package kubejob

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRemoveLeftoverQuorumJobs(t *testing.T) {
	item := func(name, manager string) string {
		return `{"metadata":{"name":"` + name + `","labels":{"` + managedByLabel + `":"` + managedByValue +
			`"},"annotations":{"` + quorumManagerAnnotation + `":"` + manager + `"}}}`
	}
	api := newQuorumAPI()
	api.selfPod = quorumSelfPod
	api.managerPods["hive-live"] = `{"metadata":{"uid":"live-uid"},"status":{"phase":"Running"}}`
	api.managerPods["hive-evicted"] = `{"metadata":{"uid":"evicted-uid"},"status":{"phase":"Failed"}}`
	api.jobList = `{"items":[` + strings.Join([]string{
		item("hive-quorum-own", testSelfPod+"/self-uid-1"),
		item("hive-quorum-live", "hive-live/live-uid"),
		item("hive-quorum-gone", "hive-gone/gone-uid"),
		item("hive-quorum-evicted", "hive-evicted/evicted-uid"),
		item("hive-kick-scanner", "hive-gone/gone-uid"),
	}, ",") + `]}`
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()

	removed, err := newLauncher(srv, Options{}).RemoveLeftoverQuorumJobs(context.Background())
	if err != nil {
		t.Fatalf("RemoveLeftoverQuorumJobs: %v", err)
	}
	want := []string{"hive-quorum-own", "hive-quorum-gone", "hive-quorum-evicted"}
	if !slices.Equal(removed, want) || len(api.deletes) != len(want) {
		t.Errorf("removed = %v (deletes %v), want %v: a live other manager keeps its Job", removed, api.deletes, want)
	}
}

func TestRemoveLeftoverQuorumJobsNothingToDo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"kind":"Status","message":"jobs.batch is forbidden"}`))
	}))
	defer srv.Close()

	l := newLauncher(srv, Options{})
	if removed, err := l.RemoveLeftoverQuorumJobs(context.Background()); err != nil || len(removed) != 0 {
		t.Errorf("without the jobs list verb: removed = %v, err = %v, want neither", removed, err)
	}
	l.Namespace, l.NamespacePath = "", filepath.Join(t.TempDir(), "namespace")
	if removed, err := l.RemoveLeftoverQuorumJobs(context.Background()); err != nil || len(removed) != 0 {
		t.Errorf("outside a cluster: removed = %v, err = %v, want neither", removed, err)
	}
}

func TestQuorumPodEnvPassesOnlyListedSettings(t *testing.T) {
	opts := quorumPodOptions()
	opts.Environ = func() []string {
		return []string{
			"QUORUM_CHAT_MAX_CHARS=1500",
			"QUORUM_ZOOM_HOSTED_DOMAINS=",
			"QUORUM_NOISE_SUPPRESSION=",
			"QUORUM_SOMETHING_NEW=unreviewed",
			"QUORUM_MAX_MEETINGS=3",
			"QUORUM_EGRESS_PROXY=http://user:secret@proxy.example:3128",
			"QUORUM_VEXA_API_KEY=literal-secret",
			"QUORUM_TTS_TOKEN_FILE=/data/secret",
			"HTTP_PROXY=http://127.0.0.1:3128",
		}
	}
	got := asJSON((&quorumPodPlan{opts: opts}).env())
	want := `[{"name":"QUORUM_CHAT_MAX_CHARS","value":"1500"},` +
		`{"name":"QUORUM_JOIN_NOTICE","value":"off"},` +
		`{"name":"QUORUM_LISTEN","value":"0.0.0.0:8477"},` +
		`{"name":"QUORUM_MAX_MEETINGS","value":"3"},` +
		`{"name":"QUORUM_TOKEN_FILE","value":"/etc/quorum/token"},` +
		`{"name":"QUORUM_ZOOM_HOSTED_DOMAINS","value":""}]`
	if got != want {
		t.Errorf("env = %s, want %s", got, want)
	}
}

func TestQuorumPodResources(t *testing.T) {
	plan := &quorumPodPlan{image: &relayPlan{image: testHiveDigest}, opts: quorumPodOptions()}
	got := asJSON(plan.manifest("hive"))
	if want := `"resources":{"limits":{"cpu":"2","memory":"1Gi"},"requests":{"cpu":"500m","memory":"512Mi"}}`; !strings.Contains(got, want) {
		t.Errorf("manifest = %s, want the default %s", got, want)
	}
	plan.opts.Resources = Resources{Requests: map[string]string{"memory": "3Gi"}}
	got = asJSON(plan.manifest("hive"))
	if want := `"resources":{"requests":{"memory":"3Gi"}}`; !strings.Contains(got, want) {
		t.Errorf("manifest = %s, want only the operator's %s: a default limit could fall below their request", got, want)
	}
}

func TestQuorumPodImageMustBeByDigest(t *testing.T) {
	// The runtime reports a bare image ID, so nothing but the spec can pin.
	self := func(image string) string {
		return `{"metadata":{"labels":{"app":"hive"},"uid":"self-uid-1"},"spec":{"containers":[{"name":"hive","image":"` + image +
			`"}]},"status":{"containerStatuses":[{"name":"hive","image":"ghcr.io/hivecommons/hive:stable","imageID":"sha256:abc"}]}}`
	}
	api := newQuorumAPI()
	api.selfPod = self("ghcr.io/hivecommons/hive:stable")
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	l := newLauncher(srv, Options{})

	if _, err := l.StartQuorumPod(quorumCtx(t), quorumPodOptions()); err == nil || !strings.Contains(err.Error(), "by digest") {
		t.Errorf("tag-only image: err = %v, want a refusal naming the digest", err)
	}
	if len(api.created) != 0 {
		t.Errorf("tag-only image: created %d Jobs, want none", len(api.created))
	}

	api.selfPod = self(testHiveDigest)
	plan, err := l.resolveQuorumPod(context.Background(), "hive", quorumPodOptions())
	if err != nil {
		t.Fatalf("digest in the spec: %v", err)
	}
	if plan.image.image != testHiveDigest {
		t.Errorf("image = %s, want the spec's %s", plan.image.image, testHiveDigest)
	}
}
