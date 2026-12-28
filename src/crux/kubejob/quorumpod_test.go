package kubejob

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/podlint"
)

// quorumSelfPod is hive's own pod as StartQuorumPod reads it: labelled (the
// ingress policy admits these labels), with a uid (the manager annotation)
// and the hive image by digest.
const quorumSelfPod = `{"metadata":{"labels":{"app":"hive"},"annotations":{},"uid":"self-uid-1"},"spec":{"containers":[{"name":"hive","image":"ghcr.io/hivecommons/hive:stable"}]},"status":{"containerStatuses":[{"name":"hive","imageID":"docker-pullable://` + testHiveDigest + `"}]}}`

// quorumKataSelfPod runs under a runtime class, so a Quorum pod that names
// none is refused.
const quorumKataSelfPod = `{"metadata":{"labels":{"app":"hive"},"annotations":{},"uid":"self-uid-1"},"spec":{"runtimeClassName":"kata","containers":[{"name":"hive","image":"ghcr.io/hivecommons/hive:stable"}]},"status":{"containerStatuses":[{"name":"hive","imageID":"docker-pullable://` + testHiveDigest + `"}]}}`

const (
	quorumTestJob   = "hive-quorum-hive-test"
	quorumTestIP    = "10.1.2.3"
	quorumJobActive = `{"status":{"active":1}}`
)

// quorumAPI is the slice of the API server StartQuorumPod talks to: hive's
// own pod, the manager pods liveness is checked against, a Job list for the
// takeover, per-Job GET bodies (a Job absent from the map answers 404, as a
// deleted Job does), the creates, and the pods list, which serves an IP only
// for a Job that exists.
type quorumAPI struct {
	mu          sync.Mutex
	selfPod     string            // GET hive's own pod; "" = 404
	managerPods map[string]string // manager pod name -> body; absent = 404
	jobList     string            // body for the jobs list
	jobs        map[string]string // job name -> GET body
	conflict    bool              // POST jobs answers 409
	postJob     int               // non-zero: POST jobs answers it (a 500, not a 409)
	onJobGet    func(name string) // called (under mu) on every GET job
	jobGets     int

	created []map[string]any // Job manifests POSTed, in order
	order   []string         // "job", "secret", "policy" in creation order
	secret  map[string]any
	policy  map[string]any
	patches []string
	deletes []string
	podIP   string

	// orphanPods is background propagation half-done: a Job gone from the
	// API whose pod is still listed. It maps job name -> polls the pod is
	// still served for.
	orphanPods map[string]int
	// podListPolls counts GETs of the pods list; createdAtPoll is its value
	// when the Job was POSTed (-1 before).
	podListPolls  int
	createdAtPoll int

	// The Quorum admission probes (#27251, slice 3). By default both
	// policies are live: the Jobs policy denies each probe Job by the rule
	// it breaks, the copy policy denies the probe Secret by its Secret
	// owner rule. A test that sets a probe's message replaces the denial
	// (an outdated policy answers with its name rule); Admitted means no
	// policy at all.
	jobProbeAdmitted    bool
	jobProbeStatus      int
	jobProbeMessage     string
	jobProbes           int
	jobProbeBody        string
	jobProbeBodies      []string
	secretProbeAdmitted bool
	secretProbeStatus   int
	secretProbeMessage  string
	secretProbes        int
	secretProbeBody     string
}

func newQuorumAPI() *quorumAPI {
	return &quorumAPI{
		managerPods:   map[string]string{},
		jobs:          map[string]string{},
		jobList:       `{"items":[]}`,
		podIP:         quorumTestIP,
		orphanPods:    map[string]int{},
		createdAtPoll: -1,
	}
}

// setJobBody replaces one Job's GET body (tests flip a Job to Failed).
func (f *quorumAPI) setJobBody(name, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.jobs[name] = body
}

// quorumJobProbeDenial is the live Jobs policy's answer to a probe: the
// denial of the rule the probe breaks. Each probe breaks exactly one rule,
// so what the body carries picks the message; the pinned-command rule is the
// default, as the replaced command is the last thing a probe restores.
func quorumJobProbeDenial(body []byte) string {
	command := quorumCommandRuleMessage + " node /usr/local/lib/quorum/quorum.mjs serve, in one container, with no init containers"
	var probe struct {
		Spec struct {
			Template struct {
				Spec struct {
					Containers []struct {
						Image string `json:"image"`
						Env   []struct {
							Name string `json:"name"`
						} `json:"env"`
						SecurityContext json.RawMessage `json:"securityContext"`
					} `json:"containers"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(body, &probe); err != nil || len(probe.Spec.Template.Spec.Containers) == 0 {
		return command
	}
	c := probe.Spec.Template.Spec.Containers[0]
	probeEnv := false
	for _, e := range c.Env {
		probeEnv = probeEnv || e.Name == quorumAdmissionProbeEnv
	}
	switch {
	case c.Image == quorumAdmissionProbeImage:
		return quorumImageRuleMessage + " (hive's own image: an exact reference, or <repository>@* for any digest of it)"
	case len(c.SecurityContext) == 0:
		return quorumSecurityContextRuleMessage + ": RuntimeDefault seccomp on the pod and every container, and containers that run non-root with a read-only root filesystem, every capability dropped and no privilege escalation"
	case probeEnv:
		return quorumEnvRuleMessage + " (quorumPodEnvNames and the ones hive sets itself), the proxy variables and TZ, as plain values"
	default:
		return command
	}
}

func (f *quorumAPI) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/jobs"):
			_, _ = w.Write([]byte(f.jobList))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/jobs") && r.URL.Query().Get("dryRun") != "":
			// A Quorum Job admission probe. By default the policy is live
			// and denies the probe by the rule it breaks.
			f.jobProbes++
			body, _ := io.ReadAll(r.Body)
			f.jobProbeBody = string(body)
			f.jobProbeBodies = append(f.jobProbeBodies, string(body))
			switch {
			case f.jobProbeAdmitted:
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write(body)
			case f.jobProbeMessage != "":
				w.WriteHeader(f.jobProbeStatus)
				_, _ = w.Write([]byte(`{"kind":"Status","message":` + fmt.Sprintf("%q", f.jobProbeMessage) + `}`))
			default:
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"kind":"Status","message":"jobs.batch ` + quorumAdmissionProbeName + ` is forbidden: ValidatingAdmissionPolicy '` + JobAdmissionPolicyName + `' with binding '` + JobAdmissionPolicyName + `' denied request: ` + quorumJobProbeDenial(body) + `"}`))
			}
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/secrets") && r.URL.Query().Get("dryRun") != "":
			// The Quorum copy admission probe. By default the policy is
			// live and denies the probe by its Secret owner rule.
			f.secretProbes++
			body, _ := io.ReadAll(r.Body)
			f.secretProbeBody = string(body)
			switch {
			case f.secretProbeAdmitted:
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write(body)
			case f.secretProbeMessage != "":
				w.WriteHeader(f.secretProbeStatus)
				_, _ = w.Write([]byte(`{"kind":"Status","message":` + fmt.Sprintf("%q", f.secretProbeMessage) + `}`))
			default:
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"kind":"Status","message":"secrets ` + quorumAdmissionProbeName + ` is forbidden: ValidatingAdmissionPolicy '` + CopyAdmissionPolicyName + `' with binding '` + CopyAdmissionPolicyName + `' denied request: a Secret from hive's service account must be Opaque and ` + quorumSecretOwnerRuleMessage + `"}`))
			}
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/jobs"):
			if f.postJob != 0 {
				w.WriteHeader(f.postJob)
				_, _ = w.Write([]byte(`{"kind":"Status","message":"internal error"}`))
				return
			}
			if f.conflict {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"kind":"Status","message":"jobs.batch ` + quorumTestJob + ` already exists"}`))
				return
			}
			body, _ := io.ReadAll(r.Body)
			var m map[string]any
			if err := json.Unmarshal(body, &m); err != nil {
				t.Errorf("quorum job manifest is not JSON: %v", err)
			}
			// Every Job any test sends must keep the pod-spec invariants
			// (hivecommons/hive#22928), whatever the test itself asserts.
			for _, v := range podlint.Check(m) {
				t.Errorf("created quorum Job breaks a pod-spec invariant: %s", v)
			}
			md, _ := m["metadata"].(map[string]any)
			name, _ := md["name"].(string)
			anno, _ := md["annotations"].(map[string]any)
			manager, _ := anno[quorumManagerAnnotation].(string)
			f.created = append(f.created, m)
			f.order = append(f.order, "job")
			f.createdAtPoll = f.podListPolls
			// The GET body carries the manager annotation, as the API server
			// returns the Job as it was created.
			f.jobs[name] = `{"metadata":{"annotations":{` + fmt.Sprintf("%q", quorumManagerAnnotation) + `:` + fmt.Sprintf("%q", manager) + `}},"status":{"active":1}}`
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"metadata":{"name":` + fmt.Sprintf("%q", name) + `,"uid":"quorum-uid-1"}}`))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/jobs/"):
			name := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			f.jobGets++
			if f.onJobGet != nil {
				f.onJobGet(name)
			}
			body, ok := f.jobs[name]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"kind":"Status","message":"jobs.batch ` + name + ` not found"}`))
				return
			}
			_, _ = w.Write([]byte(body))
		case r.Method == http.MethodPatch && strings.Contains(r.URL.Path, "/jobs/"):
			body, _ := io.ReadAll(r.Body)
			f.patches = append(f.patches, string(body))
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/jobs/"):
			f.deletes = append(f.deletes, r.URL.Path)
			name := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			delete(f.jobs, name)
			_, _ = w.Write([]byte(`{"kind":"Status","status":"Success"}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/secrets"):
			body, _ := io.ReadAll(r.Body)
			var m map[string]any
			if err := json.Unmarshal(body, &m); err != nil {
				t.Errorf("quorum Secret is not JSON: %v", err)
			}
			f.secret = m
			f.order = append(f.order, "secret")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write(body)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/networkpolicies"):
			body, _ := io.ReadAll(r.Body)
			var m map[string]any
			if err := json.Unmarshal(body, &m); err != nil {
				t.Errorf("quorum NetworkPolicy is not JSON: %v", err)
			}
			f.policy = m
			f.order = append(f.order, "policy")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write(body)
		case r.Method == http.MethodDelete:
			// Hive never deletes the Secret or the policy by name; they go
			// with the Job.
			t.Errorf("unexpected delete %s %s", r.Method, r.URL.Path)
			_, _ = w.Write([]byte(`{"kind":"Status","status":"Success"}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pods"):
			// The pods list answers for the Job the selector names: an IP
			// once it exists and has one, nothing before that or after its
			// delete — unless the Job is in orphanPods, gone from the API
			// while its pod is still terminating (background propagation).
			f.podListPolls++
			_, job, ok := strings.Cut(r.URL.Query().Get("labelSelector"), "=")
			if left := f.orphanPods[job]; left > 0 {
				f.orphanPods[job] = left - 1
				_, _ = w.Write([]byte(`{"items":[{"metadata":{"name":"quorum-orphan-1"},"status":{"podIP":"10.9.9.9"}}]}`))
				return
			}
			if ok && f.podIP != "" {
				if _, exists := f.jobs[job]; exists {
					_, _ = w.Write([]byte(`{"items":[{"metadata":{"name":"quorum-pod-1"},"status":{"podIP":"` + f.podIP + `"}}]}`))
					return
				}
			}
			_, _ = w.Write([]byte(`{"items":[]}`))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/pods/"):
			name := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			switch body, ok := f.managerPods[name]; {
			case name == testSelfPod:
				if f.selfPod == "" {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"kind":"Status","message":"not found"}`))
					return
				}
				_, _ = w.Write([]byte(f.selfPod))
			case ok:
				_, _ = w.Write([]byte(body))
			default:
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"kind":"Status","message":"pods ` + name + ` not found"}`))
			}
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

// quorumForeignJobList is the Job list with one Job managed by another hive
// pod, the surge-rollout overlap.
func quorumForeignJobList(manager string) string {
	return `{"items":[{"metadata":{"name":"` + quorumTestJob + `","labels":{"` +
		managedByLabel + `":"` + managedByValue + `","` + jobLabel + `":"` + quorumTestJob + `","` +
		quorumRoleLabel + `":"` + quorumRoleValue + `"},"annotations":{"` +
		quorumManagerAnnotation + `":"` + manager + `"}}}]}`
}

// quorumCtx is a context cancelled at test end, so the pod's watcher stops
// with the test instead of polling a closed server forever.
func quorumCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return ctx
}

func quorumPodOptions() QuorumPodOptions {
	return QuorumPodOptions{
		ID:           "hive-test",
		PollInterval: 5 * time.Millisecond,
		Environ:      func() []string { return nil },
	}
}

// TestQuorumPodStartCreatesJobSecretPolicyAndResumes (#27251): a clean start
// creates the suspended Job, then its Secret and NetworkPolicy — both owned
// by the Job — then resumes it and dials the pod IP. No secret ever appears
// in the Job spec, and no kick-Job lifetime rule (deadline, TTL) is set on a
// Quorum that must run until hive stops it.
func TestQuorumPodStartCreatesJobSecretPolicyAndResumes(t *testing.T) {
	api := newQuorumAPI()
	api.selfPod = quorumSelfPod
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	l := newLauncher(srv, Options{})
	opts := quorumPodOptions()
	opts.DiscordToken = "discord-secret"
	opts.VexaAPIKey = "vexa-secret"
	opts.VexaURL = "https://vexa.example"
	opts.TTSToken = "tts-secret"
	opts.Environ = func() []string {
		return []string{
			"QUORUM_CHAT_MAX_CHARS=3",
			"QUORUM_TTS_TOKEN_FILE=/data/secret",
			"QUORUM_DISCORD_TOKEN=literal-secret",
			"QUORUM_LISTEN=127.0.0.1:9999",
			"QUORUM_JOIN_NOTICE=An inherited notice.",
			"TZ=UTC",
		}
	}
	pod, err := l.StartQuorumPod(quorumCtx(t), opts)
	if err != nil {
		t.Fatalf("StartQuorumPod: %v", err)
	}
	defer pod.Stop()
	if got := pod.BaseURL(); got != "http://"+quorumTestIP+":8477" {
		t.Errorf("BaseURL = %s, want the pod IP on the Quorum port", got)
	}
	if pod.Token() == "" {
		t.Error("Token is empty")
	}
	if got := pod.JobName(); got != quorumTestJob {
		t.Errorf("JobName = %s, want %s", got, quorumTestJob)
	}

	// All admission probes ran before anything was created (#27251, slice
	// 3): one Jobs probe per Quorum rule, each this manifest under the
	// probe's name with that rule broken, and the copy probe. No probe body
	// carries the token.
	if api.jobProbes != len(quorumJobRuleProbes) || api.secretProbes != 1 {
		t.Errorf("admission probes = %d Jobs, %d Secrets; want %d and 1 before the create", api.jobProbes, api.secretProbes, len(quorumJobRuleProbes))
	}
	for _, body := range api.jobProbeBodies {
		if !strings.Contains(body, `"name":"`+quorumAdmissionProbeName+`"`) {
			t.Error("a Job admission probe must be the Quorum Job under the probe's name")
		}
		if strings.Contains(body, pod.Token()) {
			t.Error("an admission probe body carries the Quorum pod's token")
		}
	}
	if strings.Contains(api.secretProbeBody, pod.Token()) {
		t.Error("an admission probe body carries the Quorum pod's token")
	}

	manifest := api.created[0]
	spec := manifest["spec"].(map[string]any)
	if suspend, _ := spec["suspend"].(bool); !suspend {
		t.Error("the Quorum Job must be created suspended, ahead of its Secret and NetworkPolicy")
	}
	if backoff, _ := spec["backoffLimit"].(float64); backoff != 0 {
		t.Errorf("backoffLimit = %v, want 0: hive's supervisor, not the Job controller, restarts Quorum", backoff)
	}
	if _, has := spec["activeDeadlineSeconds"]; has {
		t.Error("a Quorum Job must carry no activeDeadlineSeconds; it would end Quorum about an hour after it started")
	}
	if _, has := spec["ttlSecondsAfterFinished"]; has {
		t.Error("a Quorum Job must carry no ttlSecondsAfterFinished; hive replaces it itself")
	}
	md := manifest["metadata"].(map[string]any)
	if got := md["annotations"].(map[string]any)[quorumManagerAnnotation]; got != testSelfPod+"/self-uid-1" {
		t.Errorf("manager annotation = %v, want %s/self-uid-1", got, testSelfPod)
	}

	podSpec := podSpecOf(t, manifest)
	if auto, ok := podSpec["automountServiceAccountToken"].(bool); !ok || auto {
		t.Error("automountServiceAccountToken must be false; nothing in the Quorum pod calls the Kubernetes API")
	}
	tmplMeta := manifest["spec"].(map[string]any)["template"].(map[string]any)["metadata"].(map[string]any)
	if role := tmplMeta["labels"].(map[string]any)[quorumRoleLabel]; role != quorumRoleValue {
		t.Errorf("pod role label = %v, want %q: the operator's egress policy selects the pod by it", role, quorumRoleValue)
	}

	c := containerOf(t, manifest)
	if cmd := asJSON(c["command"]); cmd != `["node","/usr/local/lib/quorum/quorum.mjs","serve"]` {
		t.Errorf("command = %s, want node running the pinned bundle", cmd)
	}
	sc := asJSON(c["securityContext"])
	for _, want := range []string{`"runAsNonRoot":true`, `"readOnlyRootFilesystem":true`, `"allowPrivilegeEscalation":false`, `"runAsUser":65534`, `"capabilities":{"drop":["ALL"]}`, `"seccompProfile":{"type":"RuntimeDefault"}`} {
		if !strings.Contains(sc, want) {
			t.Errorf("container securityContext = %s, want it to contain %s", sc, want)
		}
	}
	if got := asJSON(podSpec["securityContext"]); got != `{"seccompProfile":{"type":"RuntimeDefault"}}` {
		t.Errorf("pod securityContext = %s, want the RuntimeDefault seccomp profile", got)
	}
	jobOwner := asJSON(md["ownerReferences"])
	if want := `[{"apiVersion":"v1","kind":"Pod","name":"` + testSelfPod + `","uid":"self-uid-1"}]`; jobOwner != want {
		t.Errorf("Job ownerReferences = %s, want hive's own pod %s: a scale to zero must remove the Job", jobOwner, want)
	}
	env := asJSON(c["env"])
	for _, want := range []string{
		`"name":"QUORUM_LISTEN","value":"0.0.0.0:8477"`,
		`"name":"QUORUM_TOKEN_FILE","value":"/etc/quorum/token"`,
		`"name":"QUORUM_DISCORD_TOKEN_FILE","value":"/etc/quorum/discord_token"`,
		`"name":"QUORUM_VEXA_URL","value":"https://vexa.example"`,
		`"name":"QUORUM_CHAT_MAX_CHARS","value":"3"`,
		`"name":"QUORUM_JOIN_NOTICE","value":"off"`,
		`"name":"TZ","value":"UTC"`,
	} {
		if !strings.Contains(env, want) {
			t.Errorf("container env = %s, want it to contain %s", env, want)
		}
	}
	for _, refused := range []string{"/data/secret", "literal-secret", "127.0.0.1:9999"} {
		if strings.Contains(env, refused) {
			t.Errorf("container env = %s, which passes %s: a *_FILE value names a file in the hive container and a literal secret belongs in the Secret, not the Job spec", env, refused)
		}
	}
	if whole := asJSON(manifest); strings.Contains(whole, "discord-secret") || strings.Contains(whole, "vexa-secret") || strings.Contains(whole, "tts-secret") {
		t.Errorf("the Job manifest carries a secret: %s", whole)
	}
	volumes := asJSON(podSpecOf(t, manifest)["volumes"])
	if !strings.Contains(volumes, `"secret":{"defaultMode":292,"secretName":"`+quorumTestJob+`"}`) {
		t.Errorf("volumes = %s, want the per-Job Secret mounted 0444", volumes)
	}
	if !strings.Contains(volumes, `"emptyDir":{"sizeLimit":"1Gi"}`) {
		t.Errorf("volumes = %s, want a bounded emptyDir for /tmp", volumes)
	}

	secret := asJSON(api.secret)
	for _, want := range []string{`"discord_token":"discord-secret"`, `"vexa_api_key":"vexa-secret"`, `"tts_token":"tts-secret"`, `"token":"` + pod.Token() + `"`} {
		if !strings.Contains(secret, want) {
			t.Errorf("Secret = %s, want it to contain %s", secret, want)
		}
	}
	if !strings.Contains(secret, `"type":"Opaque"`) {
		t.Errorf("Secret = %s, want Opaque", secret)
	}
	owner := api.secret["metadata"].(map[string]any)["ownerReferences"].([]any)[0].(map[string]any)
	if owner["name"] != quorumTestJob || owner["kind"] != "Job" {
		t.Errorf("Secret ownerReference = %v, want the Job of the same name", owner)
	}
	policyOwner := api.policy["metadata"].(map[string]any)["ownerReferences"].([]any)[0].(map[string]any)
	if policyOwner["name"] != quorumTestJob || policyOwner["kind"] != "Job" || policyOwner["uid"] != "quorum-uid-1" {
		t.Errorf("NetworkPolicy ownerReference = %v, want the Job of the same name", policyOwner)
	}

	policy := asJSON(api.policy)
	for _, want := range []string{`"policyTypes":["Ingress"]`, `"port":8477`, `"matchLabels":{"app":"hive"}`, `"podSelector":{"matchLabels":{"` + jobLabel + `":"` + quorumTestJob + `"}}`} {
		if !strings.Contains(policy, want) {
			t.Errorf("NetworkPolicy = %s, want it to contain %s", policy, want)
		}
	}
	if strings.Contains(policy, "egress") {
		t.Errorf("NetworkPolicy = %s, want no egress rule: the operator owns the Quorum pod's egress", policy)
	}

	if len(api.patches) != 1 || api.patches[0] != `{"spec":{"suspend":false}}` {
		t.Errorf("patches = %v, want one resume", api.patches)
	}
	if got := asJSON(api.order); got != `["job","secret","policy"]` {
		t.Errorf("creation order = %s, want the Job, then its owned Secret and policy", got)
	}
	if len(api.deletes) != 0 {
		t.Errorf("deletes = %v, want none on a clean start", api.deletes)
	}
}

// TestQuorumPodReplacesItsOwnJobAfterFailure (#27251): a restart after the
// pod failed finds this process's own earlier Job. Hive cannot read its
// Secret back, so the Job is replaced, not adopted, and its pods are waited
// out before the new one may share the Discord bot token.
func TestQuorumPodReplacesItsOwnJobAfterFailure(t *testing.T) {
	api := newQuorumAPI()
	api.selfPod = quorumSelfPod
	api.jobList = quorumForeignJobList(testSelfPod + "/self-uid-1")
	api.jobs[quorumTestJob] = quorumJobActive
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	pod, err := newLauncher(srv, Options{}).StartQuorumPod(quorumCtx(t), quorumPodOptions())
	if err != nil {
		t.Fatalf("StartQuorumPod: %v", err)
	}
	defer pod.Stop()
	if got := fmt.Sprint(api.deletes); !strings.Contains(got, "/jobs/"+quorumTestJob) {
		t.Errorf("deletes = %s, want the process's own earlier Job deleted", got)
	}
	if len(api.created) != 1 {
		t.Fatalf("created %d Jobs, want 1", len(api.created))
	}
}

// TestQuorumPodReplacesStaleJobOfDeadManager (#27251): a Job whose manager
// pod no longer exists is stale — hive cannot read its Secret back, so it is
// deleted, its pods are waited out, and a new Job takes its place under the
// same name.
func TestQuorumPodReplacesStaleJobOfDeadManager(t *testing.T) {
	api := newQuorumAPI()
	api.selfPod = quorumSelfPod
	api.jobList = quorumForeignJobList("hive-old-pod/dead-uid")
	api.jobs[quorumTestJob] = quorumJobActive
	// No manager pod hive-old-pod: the liveness check answers 404.
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	pod, err := newLauncher(srv, Options{}).StartQuorumPod(quorumCtx(t), quorumPodOptions())
	if err != nil {
		t.Fatalf("StartQuorumPod: %v", err)
	}
	defer pod.Stop()
	if got := fmt.Sprint(api.deletes); !strings.Contains(got, "/jobs/"+quorumTestJob) {
		t.Errorf("deletes = %s, want the stale Job deleted", got)
	}
	if len(api.created) != 1 {
		t.Fatalf("created %d Jobs, want 1", len(api.created))
	}
	if got := pod.BaseURL(); got != "http://"+quorumTestIP+":8477" {
		t.Errorf("BaseURL = %s, want the new pod's IP", got)
	}
}

// TestQuorumPodWaitsForLiveManagerThenStarts (#27251): a Job whose manager
// pod still lives is the surge-rollout overlap — the old process is still
// serving and deletes its Job on shutdown. The starting process waits for
// the Job to go and never deletes it itself.
func TestQuorumPodWaitsForLiveManagerThenStarts(t *testing.T) {
	api := newQuorumAPI()
	api.selfPod = quorumSelfPod
	api.jobList = quorumForeignJobList("hive-old-pod/live-uid")
	api.jobs[quorumTestJob] = quorumJobActive
	api.managerPods["hive-old-pod"] = `{"metadata":{"uid":"live-uid"}}`
	// The old manager shuts down a few polls in and deletes its Job.
	api.onJobGet = func(name string) {
		if len(api.created) == 0 && api.jobGets > 3 {
			delete(api.jobs, name)
			api.jobList = `{"items":[]}`
		}
	}
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	opts := quorumPodOptions()
	opts.TakeoverTimeout = 10 * time.Second
	pod, err := newLauncher(srv, Options{}).StartQuorumPod(quorumCtx(t), opts)
	if err != nil {
		t.Fatalf("StartQuorumPod: %v", err)
	}
	defer pod.Stop()
	if len(api.deletes) != 0 {
		t.Errorf("deletes = %s, want none: a live manager's Job is waited for, never deleted", fmt.Sprint(api.deletes))
	}
	if len(api.created) != 1 {
		t.Errorf("created %d Jobs, want 1 after the old manager's Job went", len(api.created))
	}
}

// TestQuorumPodDefersToLiveManager (#27251): a Job whose manager still lives
// past the takeover timeout is not taken by force; the start defers with an
// error naming the manager, and the supervisor retries.
func TestQuorumPodDefersToLiveManager(t *testing.T) {
	api := newQuorumAPI()
	api.selfPod = quorumSelfPod
	api.jobList = quorumForeignJobList("hive-old-pod/live-uid")
	api.jobs[quorumTestJob] = quorumJobActive
	api.managerPods["hive-old-pod"] = `{"metadata":{"uid":"live-uid"}}`
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	opts := quorumPodOptions()
	opts.TakeoverTimeout = 30 * time.Millisecond
	_, err := newLauncher(srv, Options{}).StartQuorumPod(quorumCtx(t), opts)
	if err == nil || !strings.Contains(err.Error(), "hive-old-pod/live-uid") || !strings.Contains(err.Error(), "still owns") {
		t.Fatalf("err = %v, want a deferral naming the live manager", err)
	}
	if len(api.created) != 0 {
		t.Errorf("created %d Jobs, want none while another manager owns the Quorum", len(api.created))
	}
	if len(api.deletes) != 0 {
		t.Errorf("deletes = %s, want none", fmt.Sprint(api.deletes))
	}
}

// TestQuorumPodCreateConflictDefers (#27251): the Job name is the claim. A
// create that finds the Job already there — another process won the
// delete-and-create race — defers naming the owner, and never deletes the
// winner's Job.
func TestQuorumPodCreateConflictDefers(t *testing.T) {
	api := newQuorumAPI()
	api.selfPod = quorumSelfPod
	api.conflict = true
	api.jobs[quorumTestJob] = `{"metadata":{"annotations":{` + fmt.Sprintf("%q", quorumManagerAnnotation) + `:"hive-other/other-uid"}},"status":{"active":1}}`
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	_, err := newLauncher(srv, Options{}).StartQuorumPod(quorumCtx(t), quorumPodOptions())
	if err == nil || !strings.Contains(err.Error(), "already owned by hive-other/other-uid") {
		t.Fatalf("err = %v, want a deferral naming the owner", err)
	}
	if len(api.deletes) != 0 {
		t.Errorf("deletes = %s, want none: the winner's Job is never deleted", fmt.Sprint(api.deletes))
	}
}

// TestQuorumPodWatchReportsFailureAndStopDeletes (#27251): the watcher
// delivers when the Job ends, and Stop deletes the Job and waits for its
// pods to go, so a replacement never shares the Discord bot token with it.
func TestQuorumPodWatchReportsFailureAndStopDeletes(t *testing.T) {
	api := newQuorumAPI()
	api.selfPod = quorumSelfPod
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	pod, err := newLauncher(srv, Options{}).StartQuorumPod(quorumCtx(t), quorumPodOptions())
	if err != nil {
		t.Fatalf("StartQuorumPod: %v", err)
	}
	api.setJobBody(quorumTestJob, statusFailed)
	select {
	case err := <-pod.Exited():
		if !strings.Contains(err.Error(), "failed") {
			t.Errorf("Exited = %v, want the Job's failure", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the watcher did not report the failed Job")
	}
	done := make(chan struct{})
	go func() {
		pod.Stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Stop did not return after the pod went")
	}
	if got := fmt.Sprint(api.deletes); !strings.Contains(got, "/jobs/"+quorumTestJob) {
		t.Errorf("deletes = %s, want the Job deleted on stop", got)
	}
	// Stopping twice must not delete or wait again.
	before := len(api.deletes)
	pod.Stop()
	if len(api.deletes) != before {
		t.Errorf("Stop deleted again: %s", fmt.Sprint(api.deletes))
	}
}

// TestQuorumPodRefusesOutsideRuntimeClass: a Quorum pod that names no
// runtime class would run outside a sandboxed runtime hive's own pod is
// under; the start is refused, as the copy transport's is.
func TestQuorumPodRefusesOutsideRuntimeClass(t *testing.T) {
	api := newQuorumAPI()
	api.selfPod = quorumKataSelfPod
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	_, err := newLauncher(srv, Options{}).StartQuorumPod(quorumCtx(t), quorumPodOptions())
	if err == nil || !strings.Contains(err.Error(), "runtimeClassName") {
		t.Fatalf("err = %v, want a refusal naming the runtime class", err)
	}
	opts := quorumPodOptions()
	opts.RuntimeClassName = "kata"
	pod, err := newLauncher(srv, Options{}).StartQuorumPod(quorumCtx(t), opts)
	if err != nil {
		t.Fatalf("StartQuorumPod with the runtime class named: %v", err)
	}
	defer pod.Stop()
}

// TestQuorumPodValidatesOptions: the id names the Job (the claim), and the
// timeouts must not be negative. Both refusals happen before any object is
// created.
func TestQuorumPodValidatesOptions(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	l := newLauncher(srv, Options{})
	if _, err := l.StartQuorumPod(quorumCtx(t), QuorumPodOptions{}); err == nil || !strings.Contains(err.Error(), "id") {
		t.Fatalf("err = %v, want a missing-id refusal", err)
	}
	opts := quorumPodOptions()
	opts.StartTimeout = -time.Second
	if _, err := l.StartQuorumPod(quorumCtx(t), opts); err == nil || !strings.Contains(err.Error(), "negative") {
		t.Fatalf("err = %v, want a negative-timeout refusal", err)
	}
}

// TestQuorumPodWaitsForOrphanedPodOfGoneJob (#27251): a delete propagates in
// the background, so a Job can be gone from the API while its pod is still
// terminating — here the old manager deleted its Job just before the takeover
// listed, so the list names nothing. The start still waits that pod out before
// creating the replacement, so two Quorums never share one Discord bot token.
func TestQuorumPodWaitsForOrphanedPodOfGoneJob(t *testing.T) {
	api := newQuorumAPI()
	api.selfPod = quorumSelfPod
	api.jobList = `{"items":[]}`
	api.orphanPods[quorumTestJob] = 3
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	pod, err := newLauncher(srv, Options{}).StartQuorumPod(quorumCtx(t), quorumPodOptions())
	if err != nil {
		t.Fatalf("StartQuorumPod: %v", err)
	}
	defer pod.Stop()
	if api.createdAtPoll < 3 {
		t.Errorf("the Job was created after %d pods-list polls, want at least 3: the orphaned pod of the deleted Job is waited out first", api.createdAtPoll)
	}
	if got := pod.BaseURL(); got != "http://"+quorumTestIP+":8477" {
		t.Errorf("BaseURL = %s, want the new pod's IP, not the orphan's", got)
	}
}

// TestQuorumPodStartTimeoutDeletesJob (#27251): a start whose pod never gets
// an IP returns no instance, so nothing would call Stop — and the Job is
// resumed by then. The start deletes it itself, so a pod holding the Discord
// bot token does not run on after the start gave up.
func TestQuorumPodStartTimeoutDeletesJob(t *testing.T) {
	api := newQuorumAPI()
	api.selfPod = quorumSelfPod
	api.podIP = ""
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	opts := quorumPodOptions()
	opts.StartTimeout = 30 * time.Millisecond
	_, err := newLauncher(srv, Options{}).StartQuorumPod(quorumCtx(t), opts)
	if err == nil || !strings.Contains(err.Error(), "did not get an IP") {
		t.Fatalf("err = %v, want a start timeout", err)
	}
	if got := fmt.Sprint(api.deletes); !strings.Contains(got, "/jobs/"+quorumTestJob) {
		t.Errorf("deletes = %s, want the resumed Job deleted after the start gave up", got)
	}
}

// TestQuorumPodFailedCreateDeletesOnlyItsOwnJob (#27251): a 500 from the
// create does not prove the name was free — another manager may have taken the
// claim after the takeover listed. The failed start deletes only a Job this
// process owns, never the live owner's.
func TestQuorumPodFailedCreateDeletesOnlyItsOwnJob(t *testing.T) {
	for _, tt := range []struct {
		name    string
		manager string
		wantDel bool
	}{
		{name: "another manager's job is spared", manager: "hive-other/other-uid"},
		{name: "this process's own job is deleted", manager: testSelfPod + "/self-uid-1", wantDel: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			api := newQuorumAPI()
			api.selfPod = quorumSelfPod
			api.postJob = http.StatusInternalServerError
			api.jobs[quorumTestJob] = `{"metadata":{"annotations":{` + fmt.Sprintf("%q", quorumManagerAnnotation) + `:"` + tt.manager + `"}},"status":{"active":1}}`
			srv := httptest.NewServer(api.handler(t))
			defer srv.Close()
			_, err := newLauncher(srv, Options{}).StartQuorumPod(quorumCtx(t), quorumPodOptions())
			if err == nil || !strings.Contains(err.Error(), "creating the quorum job") {
				t.Fatalf("err = %v, want a create failure", err)
			}
			got := fmt.Sprint(api.deletes)
			if tt.wantDel && !strings.Contains(got, "/jobs/"+quorumTestJob) {
				t.Errorf("deletes = %s, want this process's own Job deleted", got)
			}
			if !tt.wantDel && got != "[]" {
				t.Errorf("deletes = %s, want none: the Job belongs to another manager", got)
			}
		})
	}
}

// TestQuorumPodRefusesCustomRelayImage: the Quorum pod runs the pinned bundle
// from the hive image, and a configured relay_image may be the small
// relay-only image, which does not carry it. The start is refused before any
// object is created.
func TestQuorumPodRefusesCustomRelayImage(t *testing.T) {
	api := newQuorumAPI()
	api.selfPod = quorumSelfPod
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	_, err := newLauncher(srv, Options{RelayImage: "registry.example/relay-only:latest"}).StartQuorumPod(quorumCtx(t), quorumPodOptions())
	if err == nil || !strings.Contains(err.Error(), "relay_image") {
		t.Fatalf("err = %v, want a refusal naming relay_image", err)
	}
	if len(api.created) != 0 {
		t.Errorf("created %d Jobs, want none", len(api.created))
	}
}
