package kubejob

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/crux/podlint"
	"github.com/hivecommons/hive/crux/sandbox"
)

// fakeAPI is a minimal in-cluster API server: it records the Job manifest it
// was sent, serves a scripted sequence of Job statuses, one pod, its log and
// its terminated exit code, and records deletes.
type fakeAPI struct {
	mu                    sync.Mutex
	created               map[string]any
	statuses              []string // JSON bodies served to successive GET job calls
	getCalls              int
	deleted               bool
	podName               string
	exitCode              int
	noPod                 bool
	logBody               string
	podStatus             string         // "terminated" or "running"
	failCode              int            // when >0, every request fails with this status
	createErr             int            // when >0, POST fails with this status
	onJobGet              func()         // called (under mu) on every GET job, after it is counted
	onPodLogAfterComplete func()         // called (under mu) on pod log request after Job Complete
	jobCompleted          bool           // tracks whether job status shows Complete
	policy                map[string]any // the NetworkPolicy manifest, when one was created
	policyErr             int            // when >0, the NetworkPolicy POST fails with this status
	policyDeleted         bool
	secret                map[string]any // the bridge token Secret, when one was created
	secretDeleted         bool
	secretErr             int      // when >0, the Secret POST fails with this status
	patchErr              int      // when >0, the Job PATCH (resume) fails with this status
	patches               []string // Job PATCH bodies
	deletes               []string // every DELETE path
	order                 []string // "policy", "job" in creation order
	selfPod               string   // JSON body of hive's own pod (testSelfPod), "" = 404
	selfPodGets           int
	serviceAccounts       map[string]string // SA name -> JSON body; absent = 404
	saForbidden           bool              // SA reads answer 403
	probeAdmitted         bool              // the dry-run admission probe is admitted (no policy)
	probeStatus           int               // with probeMessage: the probe's refusal status
	probeMessage          string            // the probe's refusal message instead of the policy's denial
	probes                int               // dry-run admission probes received
	probeBody             string
	jobProbeAdmitted      bool // the dry-run Job admission probe is admitted (no policy)
	jobProbeStatus        int  // with jobProbeMessage: that probe's refusal status
	jobProbeMessage       string
	jobProbes             int // dry-run Job admission probes received
	jobProbeBody          string
	patchDenied           bool   // the SelfSubjectAccessReview for patch on jobs answers not allowed
	reviewErr             int    // when >0, the SelfSubjectAccessReview fails with this status
	reviews               int    // SelfSubjectAccessReviews received
	reviewBody            string // the last SelfSubjectAccessReview body

	// Scripted per-call behavior for the node preflight and scheduling tests
	// (#18811). Each slice is indexed by how many such calls came before and
	// its last entry repeats; empty keeps the single-value fields above.
	createdAll   []map[string]any // every Job manifest POSTed, in order
	exitCodes    []int            // terminated exit code per pod GET
	podNodes     []string         // spec.nodeName per pod GET ("" = none)
	logs         []string         // pod log per log GET
	podLists     []string         // body per pods-list GET (the schedule watch)
	podGets      int
	logGets      int
	podListGets  int
	jobCreations int
	// eventLists is the body per pod-events GET (the start grace's pull
	// progress, #22507); empty serves no events. eventsForbidden answers 403.
	eventLists      []string
	eventGets       int
	eventsForbidden bool
}

// pick returns the i-th entry of a script, repeating the last.
func pick[T any](script []T, i int, def T) T {
	if len(script) == 0 {
		return def
	}
	if i >= len(script) {
		i = len(script) - 1
	}
	return script[i]
}

func newFakeAPI() *fakeAPI {
	return &fakeAPI{podName: "hive-kick-deps-1-abcde", logBody: "compiled\n", podStatus: "terminated"}
}

func (f *fakeAPI) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.failCode > 0 {
			w.WriteHeader(f.failCode)
			_, _ = w.Write([]byte(`{"kind":"Status","message":"jobs.batch is forbidden: User \"system:serviceaccount:hive:hive\" cannot create resource \"jobs\""}`))
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews":
			f.reviews++
			body, _ := io.ReadAll(r.Body)
			f.reviewBody = string(body)
			if f.reviewErr > 0 {
				w.WriteHeader(f.reviewErr)
				_, _ = w.Write([]byte(`{"kind":"Status","message":"review failed"}`))
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"kind":"SelfSubjectAccessReview","status":{"allowed":` + strconv.FormatBool(!f.patchDenied) + `}}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/networkpolicies"):
			if f.policyErr > 0 {
				w.WriteHeader(f.policyErr)
				_, _ = w.Write([]byte(`{"kind":"Status","message":"networkpolicies.networking.k8s.io is forbidden"}`))
				return
			}
			body, _ := io.ReadAll(r.Body)
			var m map[string]any
			if err := json.Unmarshal(body, &m); err != nil {
				t.Errorf("policy is not JSON: %v", err)
			}
			f.policy = m
			f.order = append(f.order, "policy")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write(body)
		case r.Method == http.MethodPatch && strings.Contains(r.URL.Path, "/jobs/"):
			body, _ := io.ReadAll(r.Body)
			if f.patchErr > 0 {
				w.WriteHeader(f.patchErr)
				_, _ = w.Write([]byte(`{"kind":"Status","message":"jobs.batch is forbidden: cannot patch resource \"jobs\""}`))
				return
			}
			f.patches = append(f.patches, string(body))
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/secrets") && r.URL.Query().Get("dryRun") != "":
			// The copy transport's admission probe (#19971). By default the
			// policy is live and denies it.
			f.probes++
			body, _ := io.ReadAll(r.Body)
			f.probeBody = string(body)
			switch {
			case f.probeAdmitted:
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write(body)
			case f.probeMessage != "":
				w.WriteHeader(f.probeStatus)
				_, _ = w.Write([]byte(`{"kind":"Status","message":` + strconv.Quote(f.probeMessage) + `}`))
			default:
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"kind":"Status","message":"secrets \"hive-copy-admission-probe\" is forbidden: ValidatingAdmissionPolicy 'hive-sandbox-copy-objects' with binding 'hive-sandbox-copy-objects' denied request: hive's service account may only touch objects named hive-kick-*"}`))
			}
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/secrets"):
			if f.secretErr > 0 {
				w.WriteHeader(f.secretErr)
				_, _ = w.Write([]byte(`{"kind":"Status","message":"secrets is forbidden: cannot create resource \"secrets\""}`))
				return
			}
			f.order = append(f.order, "secret")
			body, _ := io.ReadAll(r.Body)
			var m map[string]any
			if err := json.Unmarshal(body, &m); err != nil {
				t.Errorf("secret is not JSON: %v", err)
			}
			f.secret = m
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write(body)
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/secrets/"):
			f.deletes = append(f.deletes, r.URL.Path)
			f.secretDeleted = true
			_, _ = w.Write([]byte(`{"kind":"Status","status":"Success"}`))
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/networkpolicies/"):
			f.deletes = append(f.deletes, r.URL.Path)
			f.policyDeleted = true
			_, _ = w.Write([]byte(`{"kind":"Status","status":"Success"}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/jobs") && r.URL.Query().Get("dryRun") != "":
			// The Job admission probe (#27248). By default the policy is live
			// and denies it.
			f.jobProbes++
			body, _ := io.ReadAll(r.Body)
			f.jobProbeBody = string(body)
			switch {
			case f.jobProbeAdmitted:
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write(body)
			case f.jobProbeMessage != "":
				w.WriteHeader(f.jobProbeStatus)
				_, _ = w.Write([]byte(`{"kind":"Status","message":` + strconv.Quote(f.jobProbeMessage) + `}`))
			default:
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"kind":"Status","message":"jobs.batch \"hive-job-admission-probe\" is forbidden: ValidatingAdmissionPolicy 'hive-sandbox-jobs' with binding 'hive-sandbox-jobs' denied request: hive's service account may only touch Jobs named hive-kick-*"}`))
			}
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/jobs"):
			if f.createErr > 0 {
				w.WriteHeader(f.createErr)
				_, _ = w.Write([]byte("nope"))
				return
			}
			body, _ := io.ReadAll(r.Body)
			var m map[string]any
			if err := json.Unmarshal(body, &m); err != nil {
				t.Errorf("manifest is not JSON: %v", err)
			}
			// Every Job any test sends must keep the pod-spec invariants
			// (hivecommons/hive#22928), whatever the test itself asserts.
			for _, v := range podlint.Check(m) {
				t.Errorf("created Job breaks a pod-spec invariant: %s", v)
			}
			f.created = m
			f.createdAll = append(f.createdAll, m)
			f.jobCreations++
			f.order = append(f.order, "job")
			// The API server assigns the UID that owned objects name.
			if md, ok := m["metadata"].(map[string]any); ok {
				withUID := map[string]any{"metadata": map[string]any{"name": md["name"], "uid": "job-uid-1"}}
				body, _ = json.Marshal(withUID)
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write(body)
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/jobs/"):
			i := f.getCalls
			if i >= len(f.statuses) {
				i = len(f.statuses) - 1
			}
			f.getCalls++
			statusBody := f.statuses[i]
			if strings.Contains(statusBody, `"type":"Complete"`) {
				f.jobCompleted = true
			}
			if f.onJobGet != nil {
				f.onJobGet()
			}
			_, _ = w.Write([]byte(statusBody))
		case r.Method == http.MethodDelete:
			f.deletes = append(f.deletes, r.URL.Path)
			f.deleted = true
			_, _ = w.Write([]byte(`{"kind":"Status","status":"Success"}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pods"):
			if f.noPod {
				_, _ = w.Write([]byte(`{"items":[]}`))
				return
			}
			if len(f.podLists) > 0 {
				body := pick(f.podLists, f.podListGets, "")
				f.podListGets++
				_, _ = w.Write([]byte(body))
				return
			}
			_, _ = w.Write([]byte(`{"items":[{"metadata":{"name":"` + f.podName + `"}}]}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/log"):
			if f.jobCompleted && f.onPodLogAfterComplete != nil {
				f.onPodLogAfterComplete()
			}
			body := f.logBody
			if len(f.logs) > 0 {
				body = pick(f.logs, f.logGets, "")
				f.logGets++
			}
			_, _ = w.Write([]byte(body))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/events"):
			if f.eventsForbidden {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"kind":"Status","message":"events is forbidden"}`))
				return
			}
			body := pick(f.eventLists, f.eventGets, `{"items":[]}`)
			f.eventGets++
			_, _ = w.Write([]byte(body))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/serviceaccounts/"):
			if f.saForbidden {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"kind":"Status","message":"serviceaccounts is forbidden"}`))
				return
			}
			body, ok := f.serviceAccounts[r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"kind":"Status","message":"not found"}`))
				return
			}
			_, _ = w.Write([]byte(body))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pods/"+testSelfPod):
			f.selfPodGets++
			if f.selfPod == "" {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"kind":"Status","message":"pods \"` + testSelfPod + `\" not found"}`))
				return
			}
			_, _ = w.Write([]byte(f.selfPod))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/pods/"):
			code := pick(f.exitCodes, f.podGets, f.exitCode)
			node := pick(f.podNodes, f.podGets, "")
			f.podGets++
			state := `{"terminated":{"exitCode":` + itoa(code) + `}}`
			if f.podStatus != "terminated" {
				state = `{"running":{}}`
			}
			spec := ""
			if node != "" {
				spec = `"spec":{"nodeName":"` + node + `"},`
			}
			_, _ = w.Write([]byte(`{` + spec + `"status":{"containerStatuses":[{"name":"kick","state":` + state + `}]}}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func itoa(i int) string { return strconv.Itoa(i) }

const (
	statusPending  = `{"status":{"active":1}}`
	statusComplete = `{"status":{"conditions":[{"type":"Complete","status":"True"}]}}`
	statusFailed   = `{"status":{"conditions":[{"type":"Failed","status":"True","reason":"BackoffLimitExceeded","message":"Job has reached the specified backoff limit"}]}}`
)

func newLauncher(srv *httptest.Server, opts Options) *Launcher {
	if opts.WorkspaceClaim == "" {
		opts.WorkspaceClaim = "hive-data"
	}
	if opts.PollInterval == 0 {
		opts.PollInterval = 5 * time.Millisecond
	}
	// A closed test server's port can be reused by the next one, so a pass
	// cached for an earlier test must not answer a later test's probe.
	copyAdmissionVerified.Clear()
	jobAdmissionVerified.Clear()
	quorumAdmissionVerified.Clear()
	claimGrantChecked.Clear()
	claimGrantWarned.Clear()
	return &Launcher{
		Options:    opts,
		APIServer:  srv.URL,
		Namespace:  "hive",
		HTTPClient: srv.Client(),
		TokenPath:  filepath.Join("/nonexistent", "token"),
		Now:        func() time.Time { return time.Unix(1700000000, 0) },
		PodName:    testSelfPod,
		// Each test gets its own breaker: the process-wide one would carry
		// one test's job_never_started failures into the next.
		Breaker: NewNodeBreaker(),
	}
}

func specFor(workspace string) sandbox.LaunchSpec {
	return sandbox.LaunchSpec{
		Image:     "registry.example/dev:latest",
		Name:      "hive-deps-sandbox",
		Workspace: workspace,
		Command:   []string{"claude", "-p", "@.hive/kick-prompt.txt"},
		Env:       map[string]string{"ZED": "1", "ALPHA": "a", "GITHUB_TOKEN": "leak", "MY_SECRET": "leak"},
	}
}

func TestRunSuccessCollectsLogAndExitCodeAndDeletes(t *testing.T) {
	api := newFakeAPI()
	api.statuses = []string{statusPending, statusPending, statusComplete}
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	l := newLauncher(srv, Options{})

	res, err := l.Run(context.Background(), specFor("/data/agents/sandbox/deps-123"))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Stdout != "compiled\n" || res.ExitCode != 0 {
		t.Errorf("result = %+v, want the pod log and exit 0", res)
	}
	if !api.deleted {
		t.Error("a completed Job must be deleted")
	}
	if api.getCalls < 3 {
		t.Errorf("job status polled %d times, want the scripted 3", api.getCalls)
	}
}

func TestRunFailedJobIsLeftForInspection(t *testing.T) {
	api := newFakeAPI()
	api.statuses = []string{statusFailed}
	api.exitCode = 3
	api.logBody = "error: no device\n"
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	l := newLauncher(srv, Options{})

	res, err := l.Run(context.Background(), specFor("/data/agents/sandbox/deps-123"))
	if err == nil || !strings.Contains(err.Error(), "BackoffLimitExceeded") {
		t.Fatalf("Run error = %v, want the Job's failure reason", err)
	}
	if res.ExitCode != 3 || res.Stdout != "error: no device\n" {
		t.Errorf("failed result = %+v, want exit 3 and the log", res)
	}
	if !strings.Contains(res.Stderr, "backoff limit") {
		t.Errorf("Stderr = %q, want the condition message", res.Stderr)
	}
	if api.deleted {
		t.Error("a failed Job must be left in place until its TTL")
	}
}

func TestRunContextTimeoutDeletesTheJob(t *testing.T) {
	api := newFakeAPI()
	api.statuses = []string{statusPending}
	api.podStatus = "running"
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	l := newLauncher(srv, Options{})

	// End the context only once Run is polling the created Job, so a slow
	// runner cannot expire it before the Job exists.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	api.onJobGet = cancel
	res, err := l.Run(ctx, specFor("/data/agents/sandbox/deps-123"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run error = %v, want the ended context", err)
	}
	if !api.deleted {
		t.Error("a timed-out Job must be deleted so the workload stops")
	}
	if res.ExitCode != exitCodeUnknown {
		t.Errorf("ExitCode = %d, want unknown for a still-running pod", res.ExitCode)
	}
	if res.Stdout != "compiled\n" {
		t.Errorf("partial log must still be collected, got %q", res.Stdout)
	}
}

func TestRunCompleteWithNoPodKeepsExitCodeUnknown(t *testing.T) {
	api := newFakeAPI()
	api.statuses = []string{statusComplete}
	api.noPod = true
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	l := newLauncher(srv, Options{})
	res, err := l.Run(context.Background(), specFor("/data/agents/sandbox/deps-123"))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.ExitCode != exitCodeUnknown || res.Stdout != "" {
		t.Errorf("result = %+v, want unknown exit code (Complete, pod unreadable) and no log", res)
	}
}

func TestRunSuccessDeletesJobEvenIfContextExpiresDuringLogCollection(t *testing.T) {
	api := newFakeAPI()
	api.statuses = []string{statusPending, statusComplete}
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	l := newLauncher(srv, Options{})

	// Cancel context during pod log collection, after Job is Complete.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	api.onPodLogAfterComplete = cancel

	res, err := l.Run(ctx, specFor("/data/agents/sandbox/deps-123"))
	// Run should succeed: context expires during collection but cleanup uses a fresh context.
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.ExitCode != 0 {
		t.Errorf("ExitCode = %d, want 0", res.ExitCode)
	}
	if !api.deleted {
		t.Error("Job must be deleted even if context expires during log collection")
	}
}

func TestRunCreateFailureCarriesAPIMessage(t *testing.T) {
	api := newFakeAPI()
	api.failCode = http.StatusForbidden
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	l := newLauncher(srv, Options{})
	_, err := l.Run(context.Background(), specFor("/data/agents/sandbox/deps-123"))
	if err == nil || !strings.Contains(err.Error(), "HTTP 403") || !strings.Contains(err.Error(), "cannot create resource") {
		t.Fatalf("Run error = %v, want HTTP 403 with the API's message", err)
	}
}

func TestRunCreateFailureNonStatusBody(t *testing.T) {
	api := newFakeAPI()
	api.createErr = http.StatusInternalServerError
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	l := newLauncher(srv, Options{})
	_, err := l.Run(context.Background(), specFor("/data/agents/sandbox/deps-123"))
	if err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("Run error = %v, want the raw body", err)
	}
}

func TestRunTransientPollErrorKeepsWaiting(t *testing.T) {
	// First GET job returns garbage (parse failure), then Complete.
	api := newFakeAPI()
	api.statuses = []string{"{not json", statusComplete}
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	l := newLauncher(srv, Options{})
	if _, err := l.Run(context.Background(), specFor("/data/agents/sandbox/deps-123")); err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestRunValidation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("no request expected for an invalid launch, got %s %s", r.Method, r.URL)
	}))
	defer srv.Close()
	cases := []struct {
		name string
		opts Options
		spec sandbox.LaunchSpec
		want string
	}{
		{"no claim", Options{WorkspaceClaim: " "}, specFor("/data/x"), "workspace_claim"},
		{"negative ttl", Options{WorkspaceClaim: "c", TTLSeconds: -1}, specFor("/data/x"), "ttl_seconds"},
		{"bad volume", Options{WorkspaceClaim: "c", ExtraVolumes: []VolumeMount{{Claim: "x"}}}, specFor("/data/x"), "volumes[0]"},
		{"bad network", Options{WorkspaceClaim: "c", Network: "bridge"}, specFor("/data/x"), "network must be"},
		{"no image", Options{WorkspaceClaim: "c"}, sandbox.LaunchSpec{Workspace: "/data/x"}, "image"},
		{"no workspace", Options{WorkspaceClaim: "c"}, sandbox.LaunchSpec{Image: "i"}, "workspace is required"},
		{"workspace outside claim", Options{WorkspaceClaim: "c"}, specFor("/tmp/elsewhere"), "not under the workspace claim mount"},
		{"workspace is the mount itself", Options{WorkspaceClaim: "c"}, specFor("/data"), "not under the workspace claim mount"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := &Launcher{Options: tc.opts, APIServer: srv.URL, Namespace: "hive", HTTPClient: srv.Client()}
			_, err := l.Run(context.Background(), tc.spec)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Run error = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

func TestManifestShape(t *testing.T) {
	api := newFakeAPI()
	api.statuses = []string{statusComplete}
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	l := newLauncher(srv, Options{
		WorkspaceClaim:      "hive-data",
		WorkspaceClaimMount: "/data",
		NodeSelector:        map[string]string{"accelerator": "spyre"},
		Tolerations:         []Toleration{{Key: "spyre", Operator: "Exists", Effect: "NoSchedule"}},
		Resources:           Resources{Limits: map[string]string{"ibm.com/spyre_pf": "2"}},
		ServiceAccount:      "hive",
		SchedulerName:       "spyre-scheduler",
		EnvFromSecrets:      []string{"artifact-registry"},
		ExtraVolumes:        []VolumeMount{{Claim: "compile-cache", MountPath: "/cache", ReadOnly: true}},
	})
	if _, err := l.Run(context.Background(), specFor("/data/agents/sandbox/deps-123")); err != nil {
		t.Fatalf("Run: %v", err)
	}
	raw, _ := json.Marshal(api.created)
	m := string(raw)
	for _, want := range []string{
		`"name":"hive-kick-hive-deps-1700000000"`,
		`"backoffLimit":0`,
		`"ttlSecondsAfterFinished":3600`,
		`"restartPolicy":"Never"`,
		`"nodeSelector":{"accelerator":"spyre"}`,
		`"schedulerName":"spyre-scheduler"`,
		// The fake decodes the manifest into a map before we re-marshal it
		// here, so keys come back alphabetical regardless of struct order.
		`"tolerations":[{"effect":"NoSchedule","key":"spyre","operator":"Exists"}]`,
		`"limits":{"ibm.com/spyre_pf":"2"}`,
		`"serviceAccountName":"hive"`,
		`"automountServiceAccountToken":false`,
		`"allowPrivilegeEscalation":false`,
		`"capabilities":{"drop":["ALL"]}`,
		`"seccompProfile":{"type":"RuntimeDefault"}`,
		`"envFrom":[{"secretRef":{"name":"artifact-registry"}}]`,
		`"claimName":"hive-data"`,
		`"subPath":"agents/sandbox/deps-123"`,
		`"mountPath":"/workspace"`,
		`"workingDir":"/workspace"`,
		`"command":["claude","-p","@.hive/kick-prompt.txt"]`,
		`"claimName":"compile-cache","readOnly":true`,
		`"mountPath":"/cache","name":"extra-0","readOnly":true`,
		`"env":[{"name":"ALPHA","value":"a"},{"name":"ZED","value":"1"}]`,
		`"hive.kubestellar.io/agent":"hive-deps-sandbox"`,
		`"app.kubernetes.io/managed-by":"hive-kubejob"`,
	} {
		if !strings.Contains(m, want) {
			t.Errorf("manifest missing %s\n%s", want, m)
		}
	}
	for _, leak := range []string{"GITHUB_TOKEN", "MY_SECRET", "leak"} {
		if strings.Contains(m, leak) {
			t.Errorf("credential-shaped env %q reached the Job manifest:\n%s", leak, m)
		}
	}
}

func TestManifestMountsEachClaimOnce(t *testing.T) {
	api := newFakeAPI()
	api.statuses = []string{statusComplete}
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	l := newLauncher(srv, Options{
		WorkspaceClaim: "hive-data",
		ExtraVolumes: []VolumeMount{
			// The venv-cache shape: the workspace claim again, at its own
			// subPath (#21499). It must ride the workspace volume, not add a
			// second volume for the same claim.
			{Name: "hive-venv-cache", Claim: "hive-data", MountPath: "/data/cache/sandbox-venvs", SubPath: "cache/sandbox-venvs"},
			{Name: "compile-cache", Claim: "compile-cache", MountPath: "/cache", ReadOnly: true},
			{Claim: "compile-cache", MountPath: "/also-cache"},
		},
	})
	if _, err := l.Run(context.Background(), specFor("/data/agents/sandbox/deps-123")); err != nil {
		t.Fatalf("Run: %v", err)
	}
	raw, _ := json.Marshal(api.created)
	m := string(raw)
	if got := strings.Count(m, `"claimName":"hive-data"`); got != 1 {
		t.Fatalf("workspace claim appears as %d volume entries, want 1:\n%s", got, m)
	}
	if got := strings.Count(m, `"claimName":"compile-cache"`); got != 1 {
		t.Fatalf("compile-cache claim appears as %d volume entries, want 1:\n%s", got, m)
	}
	for _, want := range []string{
		`"mountPath":"/data/cache/sandbox-venvs","name":"workspace","readOnly":false,"subPath":"cache/sandbox-venvs"`,
		`"mountPath":"/cache","name":"compile-cache","readOnly":true`,
		`"mountPath":"/also-cache","name":"compile-cache","readOnly":false`,
	} {
		if !strings.Contains(m, want) {
			t.Errorf("manifest missing %s\n%s", want, m)
		}
	}
}

func TestManifestAffinity(t *testing.T) {
	const affinityJSON = `{"nodeAffinity":{"requiredDuringSchedulingIgnoredDuringExecution":{"nodeSelectorTerms":[{"matchExpressions":[{"key":"accelerator","operator":"In","values":["spyre","gpu"]}]}]},"preferredDuringSchedulingIgnoredDuringExecution":[{"weight":50,"preference":{"matchExpressions":[{"key":"zone","operator":"In","values":["east"]}]}}]}}`
	var affinity config.SandboxJobAffinity
	if err := json.Unmarshal([]byte(affinityJSON), &affinity); err != nil {
		t.Fatal(err)
	}
	var want any
	if err := json.Unmarshal([]byte(affinityJSON), &want); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		selector map[string]string
	}{
		{name: "affinity alone"},
		{name: "affinity and node selector", selector: map[string]string{"accelerator": "spyre"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newFakeAPI()
			api.statuses = []string{statusComplete}
			srv := httptest.NewServer(api.handler(t))
			defer srv.Close()
			l := newLauncher(srv, Options{WorkspaceClaim: "hive-data", Affinity: &affinity, NodeSelector: tc.selector})
			if _, err := l.Run(context.Background(), specFor("/data/agents/sandbox/deps-123")); err != nil {
				t.Fatalf("Run: %v", err)
			}
			spec := api.created["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
			if !reflect.DeepEqual(spec["affinity"], want) {
				t.Errorf("serialized affinity = %#v, want %#v", spec["affinity"], want)
			}
			if tc.selector == nil {
				if _, ok := spec["nodeSelector"]; ok {
					t.Errorf("unexpected nodeSelector: %#v", spec["nodeSelector"])
				}
			} else if !reflect.DeepEqual(spec["nodeSelector"], map[string]any{"accelerator": "spyre"}) {
				t.Errorf("serialized nodeSelector = %#v", spec["nodeSelector"])
			}
		})
	}
}

func TestManifestDefaultsAndCustomTTLAndMount(t *testing.T) {
	l := &Launcher{Options: Options{WorkspaceClaim: "c", TTLSeconds: 60}}
	m := l.manifest("ns", "job", "sub", sandbox.LaunchSpec{Image: "i", WorkspaceMount: "/w", WorkDir: "/w/sub"})
	raw, _ := json.Marshal(m)
	s := string(raw)
	for _, want := range []string{`"ttlSecondsAfterFinished":60`, `"mountPath":"/w"`, `"workingDir":"/w/sub"`} {
		if !strings.Contains(s, want) {
			t.Errorf("manifest missing %s\n%s", want, s)
		}
	}
	for _, absent := range []string{"nodeSelector", `"affinity"`, "tolerations", "serviceAccountName", `"resources"`, `"command"`} {
		if strings.Contains(s, absent) {
			t.Errorf("manifest must omit %s when unset\n%s", absent, s)
		}
	}
}

func TestWorkspaceSubPath(t *testing.T) {
	cases := []struct {
		ws, mount, want string
		wantErr         bool
	}{
		{"/data/agents/sandbox/x", "", "agents/sandbox/x", false},
		{"/data/agents/sandbox/x/", "/data", "agents/sandbox/x", false},
		{"/mnt/hive/ws/x", "/mnt/hive", "ws/x", false},
		{"/data", "/data", "", true},
		{"/other/x", "/data", "", true},
		{"/data/../etc/x", "/data", "", true},
	}
	for _, tc := range cases {
		got, err := workspaceSubPath(tc.ws, tc.mount)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("workspaceSubPath(%q,%q) = %q,%v; want %q,err=%v", tc.ws, tc.mount, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestJobName(t *testing.T) {
	now := time.Unix(1700000000, 0)
	if got := jobName("hive-deps-sandbox", now); got != "hive-kick-hive-deps-1700000000" {
		t.Errorf("jobName = %q", got)
	}
	if got := jobName("", now); got != "hive-kick-agent-1700000000" {
		t.Errorf("jobName(empty) = %q", got)
	}
	if got := jobName("Weird Name_With.Chars", now); got != "hive-kick-weird-name-with-chars-1700000000" {
		t.Errorf("jobName(weird) = %q", got)
	}
	long := jobName(strings.Repeat("a", 100)+"-b", now)
	if len(long) > jobNameMax {
		t.Errorf("jobName too long: %d %q", len(long), long)
	}
	if strings.Contains(long, "--") || strings.HasSuffix(strings.TrimSuffix(long, "-1700000000"), "-") {
		t.Errorf("truncated name must not end in a dash before the suffix: %q", long)
	}
}

func TestParseJobStatus(t *testing.T) {
	if _, done := parseJobStatus([]byte("garbage")); done {
		t.Error("garbage must not read as finished")
	}
	if _, done := parseJobStatus([]byte(`{"status":{"conditions":[{"type":"Complete","status":"False"}]}}`)); done {
		t.Error("a False condition must not read as finished")
	}
	out, done := parseJobStatus([]byte(`{"status":{"conditions":[{"type":"Failed","status":"True","message":"boom"}]}}`))
	if !done || out.succeeded || out.reason != "boom" {
		t.Errorf("failed-with-message parse = %+v,%v", out, done)
	}
}

func TestPodHelpersDegradeToUnknown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/log"):
			w.WriteHeader(http.StatusForbidden)
		case strings.HasSuffix(r.URL.Path, "/pods"):
			_, _ = w.Write([]byte("{bad"))
		default:
			_, _ = w.Write([]byte("{bad"))
		}
	}))
	defer srv.Close()
	l := newLauncher(srv, Options{})
	if got := l.podLog(context.Background(), "hive", "p"); got != "" {
		t.Errorf("podLog on 403 = %q, want empty", got)
	}
	if got := l.podExitCode(context.Background(), "hive", "p"); got != exitCodeUnknown {
		t.Errorf("podExitCode on bad JSON = %d, want unknown", got)
	}
	if _, err := l.findPod(context.Background(), "hive", "j"); err == nil {
		t.Error("findPod on bad JSON must error")
	}
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":{"containerStatuses":[{"name":"other","state":{"terminated":{"exitCode":9}}},{"name":"kick","state":{"waiting":{}}}]}}`))
	}))
	defer srv2.Close()
	l2 := newLauncher(srv2, Options{})
	if got := l2.podExitCode(context.Background(), "hive", "p"); got != exitCodeUnknown {
		t.Errorf("podExitCode for a non-terminated kick container = %d, want unknown", got)
	}
	srvDown := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	srvDown.Close()
	l3 := newLauncher(srvDown, Options{})
	if got := l3.podExitCode(context.Background(), "hive", "p"); got != exitCodeUnknown {
		t.Errorf("podExitCode with the API down = %d, want unknown", got)
	}
	if _, err := l3.findPod(context.Background(), "hive", "j"); err == nil {
		t.Error("findPod with the API down must error")
	}
}

func TestNamespaceFromFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "namespace")
	if err := os.WriteFile(path, []byte(" hive-hosted \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l := &Launcher{NamespacePath: path}
	if ns, err := l.namespace(); err != nil || ns != "hive-hosted" {
		t.Errorf("namespace = %q,%v", ns, err)
	}
	if err := os.WriteFile(path, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := l.namespace(); err == nil || !strings.Contains(err.Error(), "empty namespace") {
		t.Errorf("empty file error = %v", err)
	}
	l = &Launcher{NamespacePath: filepath.Join(dir, "missing")}
	if _, err := l.namespace(); err == nil {
		t.Error("missing namespace file must error")
	}
	// Run surfaces a namespace failure before touching the API.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s", r.URL)
	}))
	defer srv.Close()
	l = &Launcher{Options: Options{WorkspaceClaim: "c"}, APIServer: srv.URL, HTTPClient: srv.Client(), NamespacePath: filepath.Join(dir, "missing")}
	if _, err := l.Run(context.Background(), specFor("/data/x")); err == nil || !strings.Contains(err.Error(), "namespace") {
		t.Errorf("Run without a namespace = %v", err)
	}
}

func TestTokenHeaderAndInClusterTLS(t *testing.T) {
	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenPath, []byte("sa-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	api := newFakeAPI()
	api.statuses = []string{statusComplete}
	var seenAuth string
	var mu sync.Mutex
	inner := api.handler(t)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenAuth = r.Header.Get("Authorization")
		mu.Unlock()
		inner(w, r)
	}))
	defer srv.Close()
	caPath := filepath.Join(dir, "ca.crt")
	if err := os.WriteFile(caPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	l := &Launcher{
		Options:   Options{WorkspaceClaim: "hive-data", PollInterval: time.Millisecond},
		APIServer: srv.URL, Namespace: "hive", TokenPath: tokenPath, CAPath: caPath,
	}
	if _, err := l.Run(context.Background(), specFor("/data/agents/sandbox/x")); err != nil {
		t.Fatalf("Run over in-cluster TLS: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if seenAuth != "Bearer sa-token" {
		t.Errorf("Authorization = %q, want the SA token", seenAuth)
	}
	tr, _ := l.HTTPClient.Transport.(*http.Transport)
	if tr == nil || tr.TLSClientConfig.MinVersion != tls.VersionTLS12 {
		t.Error("in-cluster client must pin TLS 1.2 minimum")
	}
}

func TestClientCAFailures(t *testing.T) {
	dir := t.TempDir()
	l := &Launcher{CAPath: filepath.Join(dir, "missing")}
	if _, err := l.client(); err == nil || !strings.Contains(err.Error(), "reading in-cluster CA") {
		t.Errorf("missing CA = %v", err)
	}
	bad := filepath.Join(dir, "bad.crt")
	if err := os.WriteFile(bad, []byte("not a cert"), 0o600); err != nil {
		t.Fatal(err)
	}
	l = &Launcher{CAPath: bad}
	if _, err := l.client(); err == nil || !strings.Contains(err.Error(), "no certificates") {
		t.Errorf("bad CA = %v", err)
	}
	// And Run reports it rather than panicking on a nil client.
	l = &Launcher{Options: Options{WorkspaceClaim: "c"}, Namespace: "hive", CAPath: bad}
	if _, err := l.Run(context.Background(), specFor("/data/x")); err == nil {
		t.Error("Run with an unusable CA must error")
	}
}

func TestDoUnreachableServer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	srv.Close()
	l := newLauncher(srv, Options{})
	if _, err := l.do(context.Background(), http.MethodGet, "/x", nil); err == nil {
		t.Error("do against a closed server must error")
	}
	if err := l.delete(context.Background(), "/x"); err == nil {
		t.Error("delete against a closed server must error")
	}
}

func TestDoRejectsBadMethodAndDefaultsServer(t *testing.T) {
	l := &Launcher{HTTPClient: &http.Client{}}
	if _, err := l.do(context.Background(), "BAD METHOD", "/x", nil); err == nil {
		t.Error("invalid method must error at request build")
	}
	if l.APIServer != "" {
		t.Error("APIServer must stay unset so the default applies")
	}
}

func TestAPIMessage(t *testing.T) {
	if got := apiMessage([]byte(`{"message":"m"}`)); got != "m" {
		t.Errorf("apiMessage = %q", got)
	}
	long := strings.Repeat("x", 300)
	if got := apiMessage([]byte(long)); len(got) != 200 {
		t.Errorf("apiMessage long body len = %d, want 200", len(got))
	}
}

func TestSortedKeysAndSanitize(t *testing.T) {
	got := sortedKeys(map[string]string{"b": "", "a": "", "c": ""})
	if strings.Join(got, ",") != "a,b,c" {
		t.Errorf("sortedKeys = %v", got)
	}
	if got := sanitizeLabel("--Hello World--"); got != "hello-world" {
		t.Errorf("sanitizeLabel = %q", got)
	}
	if l := (&Launcher{}); l.now().IsZero() {
		t.Error("now() must default to wall clock")
	}
}

func TestOptionsValidateAcceptsMinimal(t *testing.T) {
	if err := (Options{WorkspaceClaim: "hive-data", ExtraVolumes: []VolumeMount{{Claim: "c", MountPath: "/m"}}}).Validate(); err != nil {
		t.Errorf("Validate = %v", err)
	}
}

func TestManifestCopiesAllowlistedEnv(t *testing.T) {
	t.Setenv("HIVE_TEST_FOO", "bar")
	t.Setenv("HIVE_TEST_OVERRIDE", "from-process")
	t.Setenv("HIVE_TEST_UNLISTED", "nope")
	t.Setenv("HIVE_TEST_API_TOKEN", "leak")
	api := newFakeAPI()
	api.statuses = []string{statusComplete}
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	l := newLauncher(srv, Options{})
	spec := specFor("/data/agents/sandbox/deps-123")
	spec.Env = map[string]string{"HIVE_TEST_OVERRIDE": "explicit", "GITHUB_TOKEN": "leak"}
	spec.EnvAllowlist = []string{"HIVE_TEST_FOO", "HIVE_TEST_OVERRIDE", "HIVE_TEST_API_TOKEN"}
	if _, err := l.Run(context.Background(), spec); err != nil {
		t.Fatalf("Run: %v", err)
	}
	raw, _ := json.Marshal(api.created)
	m := string(raw)
	want := `"env":[{"name":"HIVE_TEST_FOO","value":"bar"},{"name":"HIVE_TEST_OVERRIDE","value":"explicit"}]`
	if !strings.Contains(m, want) {
		t.Errorf("manifest missing %s\n%s", want, m)
	}
	for _, leak := range []string{"HIVE_TEST_UNLISTED", "HIVE_TEST_API_TOKEN", "GITHUB_TOKEN", "leak", "from-process"} {
		if strings.Contains(m, leak) {
			t.Errorf("%q reached the Job manifest:\n%s", leak, m)
		}
	}
}

// TestManifestPropagatesRequireHardened checks strict containment mode reaches
// the Job pod (#19479), so the relay preflight there fails the kick on a gap
// instead of only warning, and that the pod gets nothing when hive is not strict.
func TestManifestPropagatesRequireHardened(t *testing.T) {
	const want = `{"name":"HIVE_REQUIRE_HARDENED","value":"1"}`
	for _, tc := range []struct {
		env    string
		strict bool
	}{{"1", true}, {"true", true}, {"", false}, {"0", false}} {
		t.Setenv("HIVE_REQUIRE_HARDENED", tc.env)
		api := newFakeAPI()
		api.statuses = []string{statusComplete}
		srv := httptest.NewServer(api.handler(t))
		l := newLauncher(srv, Options{})
		if _, err := l.Run(context.Background(), specFor("/data/agents/sandbox/deps-123")); err != nil {
			srv.Close()
			t.Fatalf("HIVE_REQUIRE_HARDENED=%q: Run: %v", tc.env, err)
		}
		srv.Close()
		raw, _ := json.Marshal(api.created)
		if got := strings.Contains(string(raw), want); got != tc.strict {
			t.Errorf("HIVE_REQUIRE_HARDENED=%q: manifest has %s = %v, want %v\n%s", tc.env, want, got, tc.strict, raw)
		}
	}
}

func TestNetworkNoneWrapsTheJobInADenyAllPolicy(t *testing.T) {
	api := newFakeAPI()
	api.statuses = []string{statusPending, statusComplete}
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	l := newLauncher(srv, Options{Network: NetworkNone})
	if _, err := l.Run(context.Background(), specFor("/data/agents/sandbox/deps-123")); err != nil {
		t.Fatalf("Run: %v", err)
	}
	// #19971: the Job is created suspended, its policy names it as owner,
	// and only then is it resumed, so no pod runs before the policy exists.
	if strings.Join(api.order, ",") != "job,policy" {
		t.Fatalf("creation order = %v, want the suspended job, then its policy", api.order)
	}
	if api.created["spec"].(map[string]any)["suspend"] != true {
		t.Fatalf("the Job must be created suspended: %s", asJSON(api.created["spec"]))
	}
	if len(api.patches) != 1 || !strings.Contains(api.patches[0], `"suspend":false`) {
		t.Fatalf("Job patches = %v, want one resume after the policy", api.patches)
	}
	// The policy goes with the Job through garbage collection: hive deletes
	// it by name never, so it needs no delete verb on networkpolicies.
	if !api.deleted || api.policyDeleted {
		t.Fatalf("after success job deleted=%v policy deleted by name=%v, want only the job deleted", api.deleted, api.policyDeleted)
	}
	name := api.created["metadata"].(map[string]any)["name"].(string)
	meta := api.policy["metadata"].(map[string]any)
	wantOwner := `[{"apiVersion":"batch/v1","kind":"Job","name":"` + name + `","uid":"job-uid-1"}]`
	if got := asJSON(meta["ownerReferences"]); got != wantOwner {
		t.Fatalf("policy ownerReferences = %s, want %s", got, wantOwner)
	}
	spec := api.policy["spec"].(map[string]any)
	if api.policy["kind"] != "NetworkPolicy" || meta["name"] != name || meta["namespace"] != "hive" {
		t.Fatalf("policy = %+v", api.policy)
	}
	selector := spec["podSelector"].(map[string]any)["matchLabels"].(map[string]any)
	if selector[jobLabel] != name {
		t.Fatalf("podSelector = %+v, want %s=%s", selector, jobLabel, name)
	}
	types := spec["policyTypes"].([]any)
	if len(types) != 2 || types[0] != "Ingress" || types[1] != "Egress" || spec["ingress"] != nil || spec["egress"] != nil {
		t.Fatalf("policy spec = %+v, want deny-all ingress and egress", spec)
	}
	template := api.created["spec"].(map[string]any)["template"].(map[string]any)
	labels := template["metadata"].(map[string]any)["labels"].(map[string]any)
	if labels[jobLabel] != name {
		t.Fatalf("pod labels = %+v lack %s", labels, jobLabel)
	}
	if podSpec := template["spec"].(map[string]any); podSpec["hostNetwork"] != nil {
		t.Fatalf("network none set hostNetwork: %+v", podSpec)
	}
}

func TestNetworkNoneRefusesToRunWithoutItsPolicy(t *testing.T) {
	api := newFakeAPI()
	api.policyErr = http.StatusForbidden
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	l := newLauncher(srv, Options{Network: NetworkNone})
	_, err := l.Run(context.Background(), specFor("/data/agents/sandbox/deps-123"))
	if err == nil || !strings.Contains(err.Error(), "creating the NetworkPolicy") || !strings.Contains(err.Error(), "forbidden") {
		t.Fatalf("Run = %v, want the policy refusal", err)
	}
	// The Job existed only suspended: it is never resumed, and it is deleted
	// so it cannot run later without its policy.
	if api.created == nil || api.created["spec"].(map[string]any)["suspend"] != true {
		t.Fatalf("the Job must be created suspended before its policy: %v", api.created)
	}
	if len(api.patches) != 0 {
		t.Fatalf("the Job was resumed (%v) without its policy", api.patches)
	}
	if !api.deleted {
		t.Fatal("the suspended Job must be deleted after its policy was refused")
	}
}

// TestNetworkNoneNeverDeletesItsPolicyByName (#19971): whether the Job
// cannot be resumed, fails, or is cancelled, the claim transport's policy is
// owned by the Job and goes with it, so hive sends no NetworkPolicy delete
// and needs no delete verb on networkpolicies.
func TestNetworkNoneNeverDeletesItsPolicyByName(t *testing.T) {
	tests := []struct {
		name       string
		tweak      func(*fakeAPI)
		wantJobDel bool
	}{
		{"resume refused", func(a *fakeAPI) { a.patchErr = http.StatusForbidden }, true},
		{"job failed", func(a *fakeAPI) { a.statuses = []string{statusFailed} }, false},
		{"job succeeded", func(a *fakeAPI) { a.statuses = []string{statusComplete} }, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			api := newFakeAPI()
			tc.tweak(api)
			srv := httptest.NewServer(api.handler(t))
			defer srv.Close()
			l := newLauncher(srv, Options{Network: NetworkNone})
			_, _ = l.Run(context.Background(), specFor("/data/agents/sandbox/deps-123"))
			if api.policy == nil {
				t.Fatal("no policy was created")
			}
			for _, d := range api.deletes {
				if !strings.Contains(d, "/jobs/") {
					t.Errorf("delete %s: the claim transport must never delete its policy by name", d)
				}
			}
			if api.deleted != tc.wantJobDel {
				t.Errorf("job deleted = %v, want %v", api.deleted, tc.wantJobDel)
			}
			if api.probes != 0 {
				t.Errorf("the claim transport ran %d copy admission probes, want none", api.probes)
			}
		})
	}
}

// TestNetworkNoneCancelledRunLeavesItsPolicyToGC (#19971 review): a claim
// kick with network: none whose context ends while the resumed Job runs
// deletes the Job and never deletes its policy by name; the policy goes with
// the Job through its ownerReference.
func TestNetworkNoneCancelledRunLeavesItsPolicyToGC(t *testing.T) {
	api := newFakeAPI()
	api.statuses = []string{statusPending}
	api.podStatus = "running"
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	l := newLauncher(srv, Options{Network: NetworkNone})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	api.onJobGet = cancel
	if _, err := l.Run(ctx, specFor("/data/agents/sandbox/deps-123")); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run error = %v, want the ended context", err)
	}
	if api.policy == nil || len(api.patches) == 0 {
		t.Fatalf("the Job was not resumed behind its policy (policy=%v patches=%v)", api.policy != nil, api.patches)
	}
	if !api.deleted {
		t.Error("a cancelled Job must be deleted so the workload stops")
	}
	for _, d := range api.deletes {
		if !strings.Contains(d, "/jobs/") {
			t.Errorf("delete %s: the claim transport must never delete its policy by name", d)
		}
	}
	if api.policyDeleted {
		t.Error("the policy was deleted by name instead of left to garbage collection")
	}
}

// TestNetworkNoneFallsBackWithoutThePatchGrant (#19971): a spoke on an older
// manifest cannot patch Jobs. A claim + network: none kick then takes the
// earlier path instead of failing at the resume: the unowned deny-all policy
// is created before a Job that is not suspended, nothing is patched, and the
// policy is deleted by name when the run ends.
func TestNetworkNoneFallsBackWithoutThePatchGrant(t *testing.T) {
	tests := []struct {
		name       string
		tweak      func(*fakeAPI)
		wantJobDel bool
	}{
		{"job succeeded", func(a *fakeAPI) { a.statuses = []string{statusComplete} }, true},
		{"job failed", func(a *fakeAPI) { a.statuses = []string{statusFailed} }, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			api := newFakeAPI()
			api.patchDenied = true
			tc.tweak(api)
			srv := httptest.NewServer(api.handler(t))
			defer srv.Close()
			l := newLauncher(srv, Options{Network: NetworkNone})
			_, _ = l.Run(context.Background(), specFor("/data/agents/sandbox/deps-123"))
			if api.reviews != 1 {
				t.Fatalf("SelfSubjectAccessReviews = %d, want 1", api.reviews)
			}
			for _, want := range []string{`"verb":"patch"`, `"resource":"jobs"`, `"group":"batch"`, `"namespace":"hive"`} {
				if !strings.Contains(api.reviewBody, want) {
					t.Errorf("review body %s lacks %s", api.reviewBody, want)
				}
			}
			if len(api.order) < 2 || api.order[0] != "policy" || api.order[1] != "job" {
				t.Fatalf("creation order = %v, want the policy before the job", api.order)
			}
			if md, _ := api.policy["metadata"].(map[string]any); md["ownerReferences"] != nil {
				t.Errorf("fallback policy carries an owner: %v", md["ownerReferences"])
			}
			if spec, _ := api.created["spec"].(map[string]any); spec["suspend"] == true {
				t.Error("fallback Job was created suspended with no way to resume it")
			}
			if len(api.patches) != 0 {
				t.Errorf("fallback patched the Job: %v", api.patches)
			}
			if !api.policyDeleted {
				t.Error("fallback policy was not deleted by name when the run ended")
			}
			if api.deleted != tc.wantJobDel {
				t.Errorf("job deleted = %v, want %v", api.deleted, tc.wantJobDel)
			}
		})
	}
}

// TestNetworkNoneFallbackNeverRunsWithoutItsPolicy: on the fallback path a
// refused policy create creates no Job, and a refused Job create removes the
// policy it no longer needs.
func TestNetworkNoneFallbackNeverRunsWithoutItsPolicy(t *testing.T) {
	t.Run("policy refused", func(t *testing.T) {
		api := newFakeAPI()
		api.patchDenied = true
		api.policyErr = http.StatusForbidden
		srv := httptest.NewServer(api.handler(t))
		defer srv.Close()
		_, err := newLauncher(srv, Options{Network: NetworkNone}).Run(context.Background(), specFor("/data/agents/sandbox/deps-123"))
		if err == nil || !strings.Contains(err.Error(), "creating the NetworkPolicy") {
			t.Fatalf("Run err = %v, want the policy refusal", err)
		}
		if api.created != nil {
			t.Error("a Job was created although its policy was refused")
		}
	})
	t.Run("job refused", func(t *testing.T) {
		api := newFakeAPI()
		api.patchDenied = true
		api.createErr = http.StatusForbidden
		srv := httptest.NewServer(api.handler(t))
		defer srv.Close()
		_, err := newLauncher(srv, Options{Network: NetworkNone}).Run(context.Background(), specFor("/data/agents/sandbox/deps-123"))
		if err == nil || !strings.Contains(err.Error(), "creating job") {
			t.Fatalf("Run err = %v, want the job refusal", err)
		}
		if api.policy == nil || !api.policyDeleted {
			t.Errorf("policy created = %v, deleted = %v; want it created first and deleted after the refused Job", api.policy != nil, api.policyDeleted)
		}
	})
}

// TestNetworkNonePatchGrantAnswerIsCachedAndRechecked: the review answer is
// reused for claimGrantRecheckInterval, then asked again, so binding the Role
// while hive runs moves kicks back to the owned path without a restart.
func TestNetworkNonePatchGrantAnswerIsCachedAndRechecked(t *testing.T) {
	api := newFakeAPI()
	api.patchDenied = true
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	l := newLauncher(srv, Options{Network: NetworkNone})
	now := time.Unix(1700000000, 0)
	l.Now = func() time.Time { return now }
	if l.claimOwnsPolicy(context.Background(), "hive") {
		t.Fatal("owned path chosen without the patch grant")
	}
	if l.claimOwnsPolicy(context.Background(), "hive") || api.reviews != 1 {
		t.Fatalf("second check inside the window: reviews = %d, want 1 (cached)", api.reviews)
	}
	api.patchDenied = false
	now = now.Add(claimGrantRecheckInterval)
	if !l.claimOwnsPolicy(context.Background(), "hive") || api.reviews != 2 {
		t.Fatalf("after the window with the grant bound: reviews = %d, want the owned path after a second review", api.reviews)
	}
}

// TestNetworkNoneUnreadableReviewKeepsTheOwnedPath: a review that cannot be
// read is not taken as a missing grant; the owned path runs, and a real 403
// at the resume still names the Role.
func TestNetworkNoneUnreadableReviewKeepsTheOwnedPath(t *testing.T) {
	api := newFakeAPI()
	api.reviewErr = http.StatusInternalServerError
	api.statuses = []string{statusComplete}
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	l := newLauncher(srv, Options{Network: NetworkNone})
	if _, err := l.Run(context.Background(), specFor("/data/agents/sandbox/deps-123")); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(api.order) < 2 || api.order[0] != "job" || api.order[1] != "policy" || len(api.patches) != 1 {
		t.Fatalf("order = %v patches = %v, want the owned path (suspended job, policy, resume)", api.order, api.patches)
	}
	if api.policyDeleted {
		t.Error("an owned policy was deleted by name")
	}
}

// TestCopyTransportSkipsThePatchGrantReview: only claim + network: none asks;
// the copy transport always needs its Role and has its own admission check.
func TestCopyTransportSkipsThePatchGrantReview(t *testing.T) {
	api := newFakeAPI()
	api.selfPod = labelledSelfPod
	api.probeAdmitted = true // refused at the admission check, before any object
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	l := newLauncher(srv, copyOptions())
	_, _ = l.Run(context.Background(), specFor(t.TempDir()))
	if api.reviews != 0 {
		t.Errorf("copy transport sent %d SelfSubjectAccessReviews, want 0", api.reviews)
	}
	api2 := newFakeAPI()
	api2.statuses = []string{statusComplete}
	srv2 := httptest.NewServer(api2.handler(t))
	defer srv2.Close()
	_, _ = newLauncher(srv2, Options{}).Run(context.Background(), specFor("/data/agents/sandbox/deps-123"))
	if api2.reviews != 0 {
		t.Errorf("claim on the default network sent %d SelfSubjectAccessReviews, want 0", api2.reviews)
	}
}

// TestNetworkNoneResumeRefusalNamesTheClaimRole (#19971 review): a claim
// spoke upgraded without the patch grant fails at the resume, and the error
// names the claim-only Role to bind, never the copy Role.
func TestNetworkNoneResumeRefusalNamesTheClaimRole(t *testing.T) {
	api := newFakeAPI()
	api.patchErr = http.StatusForbidden
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	l := newLauncher(srv, Options{Network: NetworkNone})
	_, err := l.Run(context.Background(), specFor("/data/agents/sandbox/deps-123"))
	if err == nil {
		t.Fatal("Run succeeded with the resume forbidden")
	}
	msg := err.Error()
	for _, want := range []string{"needs the patch verb on jobs", claimNetworkNoneRoleName, claimNetworkNoneRoleFile} {
		if !strings.Contains(msg, want) {
			t.Errorf("err = %q, want it to contain %q", msg, want)
		}
	}
	if strings.Contains(msg, copyRoleName) {
		t.Errorf("err = %q points a claim spoke at the copy Role", msg)
	}
}

// TestSuspendJobFailsClosedWithoutASpec (#19971 review): a manifest that
// cannot be suspended is refused instead of created running before its
// NetworkPolicy exists.
func TestSuspendJobFailsClosedWithoutASpec(t *testing.T) {
	if err := suspendJob(map[string]any{"kind": "Job"}); err == nil {
		t.Fatal("suspendJob accepted a manifest with no spec")
	}
	m := map[string]any{"spec": map[string]any{}}
	if err := suspendJob(m); err != nil {
		t.Fatalf("suspendJob: %v", err)
	}
	if m["spec"].(map[string]any)["suspend"] != true {
		t.Fatalf("spec = %v, want suspend: true", m["spec"])
	}
}

func TestNetworkHostAndDefaultManifests(t *testing.T) {
	for _, network := range []string{NetworkHost, NetworkDefault, ""} {
		api := newFakeAPI()
		api.statuses = []string{statusComplete}
		srv := httptest.NewServer(api.handler(t))
		l := newLauncher(srv, Options{Network: network})
		_, err := l.Run(context.Background(), specFor("/data/agents/sandbox/deps-123"))
		srv.Close()
		if err != nil {
			t.Fatalf("network %q: %v", network, err)
		}
		if api.policy != nil {
			t.Fatalf("network %q created a policy", network)
		}
		podSpec := api.created["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
		if host := network == NetworkHost; (podSpec["hostNetwork"] == true) != host || (podSpec["dnsPolicy"] == "ClusterFirstWithHostNet") != host {
			t.Fatalf("network %q: hostNetwork=%v dnsPolicy=%v", network, podSpec["hostNetwork"], podSpec["dnsPolicy"])
		}
	}
}

func TestManifestMountsOnlyTheVenvCacheEntry(t *testing.T) {
	api := newFakeAPI()
	api.statuses = []string{statusComplete}
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	l := newLauncher(srv, Options{
		WorkspaceClaim: "hive-data",
		VenvCache:      &VolumeMount{Name: "hive-venv-cache", Claim: "hive-data", MountPath: "/data/cache/sandbox-venvs", SubPath: "cache/sandbox-venvs"},
	})
	spec := specFor("/data/agents/sandbox/deps-123")
	spec.VenvEntryDir = "/data/cache/sandbox-venvs/abc123"
	if _, err := l.Run(context.Background(), spec); err != nil {
		t.Fatalf("Run: %v", err)
	}
	raw, _ := json.Marshal(api.created)
	m := string(raw)
	if want := `"mountPath":"/data/cache/sandbox-venvs/abc123","name":"workspace","readOnly":false,"subPath":"cache/sandbox-venvs/abc123"`; !strings.Contains(m, want) {
		t.Errorf("manifest missing %s\n%s", want, m)
	}
	if strings.Contains(m, `"mountPath":"/data/cache/sandbox-venvs"`) {
		t.Errorf("cache root mounted:\n%s", m)
	}
}
