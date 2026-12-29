package kubejob

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// The Quorum pod's admission tests (#27251, slice 3): the CEL of both
// policies, never run on a cluster, admits every object the Quorum pod sends
// and denies the shapes the design record's admission table rules out; the
// probe requires each new rule's own denial message, so an outdated policy
// fails it; and the Go message fragments match the policy files.

// celQuorumPlan is a Quorum pod plan the CEL tests render manifests from.
// Its environment names a setting that passes (TZ, a QUORUM_* tunable) and
// two that must not (HOME, NODE_OPTIONS): the manifest filters them before
// any policy sees them.
func celQuorumPlan() *quorumPodPlan {
	return &quorumPodPlan{
		name:       quorumTestJob,
		image:      &relayPlan{image: "ghcr.io/hivecommons/hive@sha256:" + strings.Repeat("a", 64)},
		hiveLabels: map[string]string{"app": "hive"},
		manager:    testSelfPod + "/self-uid-1",
		token:      "probe-token",
		opts: QuorumPodOptions{
			ID: "hive-test",
			Environ: func() []string {
				return []string{"TZ=UTC", "QUORUM_CHAT_MAX_CHARS=3", "HOME=/root", "NODE_OPTIONS=--require=evil"}
			},
		},
	}
}

// celQuorumJob is the Job the Quorum pod sends, as the API server would see
// it after defaulting added the Job controller's pod-template labels.
func celQuorumJob(t *testing.T) map[string]any {
	t.Helper()
	out, _ := asObject(t, celQuorumPlan().manifest(celTestNamespace)).(map[string]any)
	for _, k := range []string{"controller-uid", "batch.kubernetes.io/controller-uid"} {
		podLabelsOf(out)[k] = "uid-1"
	}
	for _, k := range []string{"job-name", "batch.kubernetes.io/job-name"} {
		podLabelsOf(out)[k] = quorumTestJob
	}
	return out
}

// TestQuorumJobAdmissionPolicyCEL: the Jobs policy admits the Quorum Job
// hive sends on CREATE, resume and delete, and denies every rule break the
// design record's admission table lists, whatever the namespace opted into.
func TestQuorumJobAdmissionPolicyCEL(t *testing.T) {
	progs := loadAdmissionPrograms(t, jobAdmissionPolicyPath)
	hive := "system:serviceaccount:" + celTestNamespace + ":" + celTestSA
	const p = "hivecommons.dev/sandbox-job-"
	// quorumImage is the plan's image, which the quorum-image annotation
	// must name for the Quorum Job to be admitted at all.
	quorumImage := celQuorumPlan().image.image
	quorumNS := map[string]string{
		p + "images":       "registry.example/dev:latest, ghcr.io/hivecommons/hive@*",
		p + "quorum-image": quorumImage,
	}
	// noQuorumImageNS carries everything but the quorum-image annotation, so
	// the Quorum Job is denied without it.
	noQuorumImageNS := map[string]string{p + "images": "ghcr.io/hivecommons/hive@*"}
	optedIn := map[string]string{
		p + "images":       "ghcr.io/hivecommons/hive@*",
		p + "quorum-image": quorumImage,
		p + "allow":        "hostNetwork,hostPID,hostIPC,hostPath,privileged,automountServiceAccountToken",
	}
	job := celQuorumJob(t)
	suspended := mutate(t, job, func(m map[string]any) { specOf(m)["suspend"] = true })
	resumed := mutate(t, job, func(m map[string]any) { specOf(m)["suspend"] = false })

	for _, c := range []struct {
		name, op          string
		ns                map[string]string
		object, oldObject any
	}{
		{"Quorum Job", "CREATE", quorumNS, job, nil},
		{"Quorum Job with every opt-in declared", "CREATE", optedIn, job, nil},
		{"resume", "UPDATE", quorumNS, resumed, suspended},
		{"delete", "DELETE", quorumNS, nil, job},
		{"delete with no annotations", "DELETE", nil, nil, job},
	} {
		if !admittedIn(t, progs, c.ns, hive, c.op, "jobs", c.object, c.oldObject) {
			t.Errorf("%s: denied, want admitted", c.name)
		}
	}

	quorumPod := func(m map[string]any) map[string]any { return jobPodSpecOf(m) }
	quorumContainer := func(m map[string]any) map[string]any { return jobContainerOf(m, "containers") }
	type edit = func(map[string]any)
	addVolume := func(v map[string]any) edit {
		return func(m map[string]any) {
			v["name"] = "extra"
			list, _ := quorumPod(m)["volumes"].([]any)
			quorumPod(m)["volumes"] = append(list, v)
		}
	}
	addEnv := func(e map[string]any) edit {
		return func(m map[string]any) {
			list, _ := quorumContainer(m)["env"].([]any)
			quorumContainer(m)["env"] = append(list, e)
		}
	}
	setPod := func(key string, value any) edit {
		return func(m map[string]any) { quorumPod(m)[key] = value }
	}
	setContainer := func(key string, value any) edit {
		return func(m map[string]any) { quorumContainer(m)[key] = value }
	}
	addMount := func(v map[string]any) edit {
		return func(m map[string]any) {
			list, _ := quorumContainer(m)["volumeMounts"].([]any)
			quorumContainer(m)["volumeMounts"] = append(list, v)
		}
	}
	execHandler := map[string]any{"exec": map[string]any{"command": []any{"sh", "-c", "evil"}}}
	secondContainer := func(m map[string]any) {
		list, _ := quorumPod(m)["containers"].([]any)
		quorumPod(m)["containers"] = append(list, list[0])
	}
	setSC := func(key string, value any) edit {
		return func(m map[string]any) {
			sc, _ := quorumContainer(m)["securityContext"].(map[string]any)
			sc[key] = value
		}
	}
	deleteSC := func(key string) edit {
		return func(m map[string]any) {
			sc, _ := quorumContainer(m)["securityContext"].(map[string]any)
			delete(sc, key)
		}
	}

	// Each deny case breaks one row of the design record's admission table.
	// The opted-in cases prove no namespace opt-in lifts a Quorum rule.
	deny := []struct {
		name string
		ns   map[string]string
		edit edit
	}{
		{"replaced command", quorumNS, func(m map[string]any) { quorumContainer(m)["command"] = []any{"node", quorumBundle, "evil"} }},
		{"no command", quorumNS, func(m map[string]any) { delete(quorumContainer(m), "command") }},
		{"args", quorumNS, func(m map[string]any) { quorumContainer(m)["args"] = []any{"--evil"} }},
		{"two containers", quorumNS, secondContainer},
		{"init container", quorumNS, func(m map[string]any) { quorumPod(m)["initContainers"] = []any{quorumContainer(m)} }},
		{"postStart hook", quorumNS, setContainer("lifecycle", map[string]any{"postStart": execHandler})},
		{"preStop hook", quorumNS, setContainer("lifecycle", map[string]any{"preStop": execHandler})},
		{"liveness probe", quorumNS, setContainer("livenessProbe", execHandler)},
		{"readiness probe", quorumNS, setContainer("readinessProbe", execHandler)},
		{"startup probe", quorumNS, setContainer("startupProbe", execHandler)},
		{"Secret mounted over the bundle", quorumNS, addMount(map[string]any{"name": quorumSecretVolume, "mountPath": "/usr/local/lib/quorum", "readOnly": true})},
		{"scratch volume mounted over the bundle", quorumNS, addMount(map[string]any{"name": quorumTmpVolume, "mountPath": "/usr/local/lib/quorum"})},
		{"Secret mounted with a subPath", quorumNS, setContainer("volumeMounts", []any{map[string]any{"name": quorumSecretVolume, "mountPath": quorumSecretMount, "readOnly": true, "subPath": "k"}})},
		{"scratch volume mounted with a subPathExpr", quorumNS, setContainer("volumeMounts", []any{map[string]any{"name": quorumTmpVolume, "mountPath": "/tmp", "subPathExpr": "$(TZ)"}})},
		{"Secret mounted writable", quorumNS, setContainer("volumeMounts", []any{map[string]any{"name": quorumSecretVolume, "mountPath": quorumSecretMount}})},
		{"no role label", quorumNS, func(m map[string]any) { delete(podLabelsOf(m), quorumRoleLabel) }},
		{"another role value", quorumNS, func(m map[string]any) { podLabelsOf(m)[quorumRoleLabel] = "other" }},
		{"extra pod label", quorumNS, func(m map[string]any) { podLabelsOf(m)["app"] = "hive" }},
		{"declared claim", quorumNS, addVolume(map[string]any{"persistentVolumeClaim": map[string]any{"claimName": "hive-data"}})},
		{"another Job's Secret", quorumNS, addVolume(map[string]any{"secret": map[string]any{"secretName": "hive-secrets"}})},
		{"envFrom a declared Secret", quorumNS, func(m map[string]any) {
			quorumContainer(m)["envFrom"] = []any{map[string]any{"secretRef": map[string]any{"name": "artifact-registry"}}}
		}},
		{"NODE_OPTIONS", quorumNS, addEnv(map[string]any{"name": "NODE_OPTIONS", "value": "--require=evil"})},
		{"HOME", quorumNS, addEnv(map[string]any{"name": "HOME", "value": "/root"})},
		{"unlisted QUORUM_* name", quorumNS, addEnv(map[string]any{"name": quorumAdmissionProbeEnv, "value": "1"})},
		{"value from a Secret", quorumNS, addEnv(map[string]any{"name": "QUORUM_LOG_LEVEL", "valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": quorumTestJob, "key": "k"}}})},
		{"image the quorum-image annotation does not name", quorumNS, setContainer("image", "registry.example/dev:latest")},
		{"image a tag of the annotated repository", quorumNS, setContainer("image", "ghcr.io/hivecommons/hive:stable")},
		{"no quorum-image annotation", noQuorumImageNS, func(m map[string]any) {}},
		{"no container security context", quorumNS, func(m map[string]any) { delete(quorumContainer(m), "securityContext") }},
		{"privilege escalation allowed", quorumNS, setSC("allowPrivilegeEscalation", true)},
		{"root container", quorumNS, setSC("runAsNonRoot", false)},
		{"writable root filesystem", quorumNS, setSC("readOnlyRootFilesystem", false)},
		{"capabilities kept", quorumNS, deleteSC("capabilities")},
		{"no pod seccomp profile", quorumNS, func(m map[string]any) { delete(quorumPod(m), "securityContext") }},
		{"hostNetwork, opted in", optedIn, setPod("hostNetwork", true)},
		{"privileged, opted in", optedIn, func(m map[string]any) { quorumContainer(m)["securityContext"] = map[string]any{"privileged": true} }},
		{"hostPath, opted in", optedIn, addVolume(map[string]any{"hostPath": map[string]any{"path": "/"}})},
		{"mounted token, opted in", optedIn, setPod("automountServiceAccountToken", true)},
		{"hostPort, hostNetwork opted in", optedIn, func(m map[string]any) {
			quorumContainer(m)["ports"] = []any{map[string]any{"containerPort": 80, "hostPort": 80}}
		}},
	}
	for _, c := range deny {
		if admittedIn(t, progs, c.ns, hive, "CREATE", "jobs", mutate(t, job, c.edit), nil) {
			t.Errorf("%s: admitted, want denied", c.name)
		}
	}

	// A resume may not change the pod template, as for a kick.
	changed := mutate(t, resumed, func(m map[string]any) { quorumPod(m)["hostNetwork"] = true })
	if admittedIn(t, progs, quorumNS, hive, "UPDATE", "jobs", changed, suspended) {
		t.Error("a resume that changes a Quorum Job's pod template: admitted, want denied")
	}

	// The reserved role label is denied on a Job that is not a Quorum Job:
	// the operator's egress policy for Quorum selects pods by it, so a kick
	// carrying it would get Quorum's route.
	kickNS := map[string]string{
		p + "images": "registry.example/dev:latest, ghcr.io/hivecommons/hive@*",
		p + "claims": "hive-data",
	}
	spec := specFor("/data/agents/sandbox/x")
	relays := &relayPlan{image: "ghcr.io/hivecommons/hive@sha256:" + strings.Repeat("a", 64)}
	kick, _ := asObject(t, (&Launcher{Options: Options{WorkspaceClaim: "hive-data"}}).jobManifest(celTestNamespace, celTestJob, "agents/sandbox/x", spec, relays)).(map[string]any)
	for _, k := range []string{"controller-uid", "batch.kubernetes.io/controller-uid"} {
		podLabelsOf(kick)[k] = "uid-1"
	}
	for _, k := range []string{"job-name", "batch.kubernetes.io/job-name"} {
		podLabelsOf(kick)[k] = celTestJob
	}
	if !admittedIn(t, progs, kickNS, hive, "CREATE", "jobs", kick, nil) {
		t.Error("the kick Job without the role label: denied, want admitted")
	}
	withRole := mutate(t, kick, func(m map[string]any) { podLabelsOf(m)[quorumRoleLabel] = quorumRoleValue })
	if admittedIn(t, progs, kickNS, hive, "CREATE", "jobs", withRole, nil) {
		t.Error("a kick Job carrying the Quorum role label: admitted, want denied")
	}

	// Every probe Job — the real manifest under the probe's name, with one
	// Quorum rule broken — is denied however the namespace is annotated, so
	// a live policy answers each probe with that rule's own denial.
	addProbeLabels := func(probe map[string]any) {
		for _, k := range []string{"controller-uid", "batch.kubernetes.io/controller-uid"} {
			podLabelsOf(probe)[k] = "uid-1"
		}
		for _, k := range []string{"job-name", "batch.kubernetes.io/job-name"} {
			podLabelsOf(probe)[k] = quorumAdmissionProbeName
		}
	}
	for _, rule := range quorumJobRuleProbes {
		probe, _ := asObject(t, quorumAdmissionProbeJob(celTestNamespace, celQuorumPlan(), rule.edit)).(map[string]any)
		addProbeLabels(probe)
		for _, ns := range []map[string]string{quorumNS, optedIn} {
			if admittedIn(t, progs, ns, hive, "CREATE", "jobs", probe, nil) {
				t.Errorf("the Quorum admission probe that breaks the %s was admitted in namespace %v", rule.name, ns)
			}
		}
	}
	// With no rule broken the probe is admitted: each probe breaks exactly
	// one rule, so a live policy's denial of it is that rule's and not, say,
	// the volume rule's.
	plain, _ := asObject(t, quorumAdmissionProbeJob(celTestNamespace, celQuorumPlan(), func(map[string]any) {})).(map[string]any)
	addProbeLabels(plain)
	if !admittedIn(t, progs, quorumNS, hive, "CREATE", "jobs", plain, nil) {
		t.Error("the Quorum admission probe with no rule broken: denied, want admitted (a probe breaks a rule besides the one it tests)")
	}
}

// TestQuorumCopyAdmissionPolicyCEL: the copy policy admits the Quorum pod's
// Secret, NetworkPolicy and resume, and its name rule no longer denies
// hive-quorum-* — which is exactly what the copy probe checks through the
// Secret owner rule.
func TestQuorumCopyAdmissionPolicyCEL(t *testing.T) {
	progs := loadAdmissionPrograms(t, copyAdmissionPolicyPath)
	hive := "system:serviceaccount:" + celTestNamespace + ":" + celTestSA
	plan := celQuorumPlan()

	secret := plan.secret(celTestNamespace)
	ownedBy(secret, quorumTestJob, "uid-1")
	policy := plan.policy(celTestNamespace)
	ownedBy(policy, quorumTestJob, "uid-1")
	job := celQuorumJob(t)
	suspended := mutate(t, job, func(m map[string]any) { specOf(m)["suspend"] = true })
	resumed := mutate(t, job, func(m map[string]any) { specOf(m)["suspend"] = false })

	for _, c := range []struct {
		name, op, resource string
		object, oldObject  any
	}{
		{"Quorum Secret create", "CREATE", "secrets", secret, nil},
		{"Quorum NetworkPolicy create", "CREATE", "networkpolicies", policy, nil},
		{"Quorum Job resume", "UPDATE", "jobs", resumed, suspended},
		{"Quorum NetworkPolicy delete", "DELETE", "networkpolicies", nil, policy},
	} {
		if !admitted(t, progs, hive, c.op, c.resource, c.object, c.oldObject) {
			t.Errorf("%s: denied, want admitted", c.name)
		}
	}

	// The probe Secret: labelled and Opaque, so only the missing owner
	// breaks a rule. A policy from before the Quorum change denies it by
	// its name rule instead, which is what the probe tells apart.
	probe := quorumAdmissionProbeSecret(celTestNamespace)
	if admitted(t, progs, hive, "CREATE", "secrets", probe, nil) {
		t.Error("the Quorum copy admission probe was admitted")
	}
	ownedByAnother := mutate(t, secret, func(m map[string]any) {
		m["metadata"].(map[string]any)["ownerReferences"].([]any)[0].(map[string]any)["name"] = "hive-kick-other"
	})
	if admitted(t, progs, hive, "CREATE", "secrets", ownedByAnother, nil) {
		t.Error("a Quorum Secret owned by another Job: admitted, want denied")
	}
}

// TestQuorumAdmissionProbeMessagesMatchThePolicies: the probe requires each
// rule's own denial message, so the fragments the Go code looks for must be
// in the policy files. CI is the verdict for the CEL itself; this guards the
// two strings drifting apart.
func TestQuorumAdmissionProbeMessagesMatchThePolicies(t *testing.T) {
	for path, fragments := range map[string][]string{
		jobAdmissionPolicyPath: {
			quorumCommandRuleMessage,
			quorumImageRuleMessage,
			quorumSecurityContextRuleMessage,
			quorumEnvRuleMessage,
		},
		copyAdmissionPolicyPath: {quorumSecretOwnerRuleMessage},
	} {
		raw, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			t.Skipf("%s not present (crux tested outside the hive tree)", path)
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, fragment := range fragments {
			if !strings.Contains(string(raw), fragment) {
				t.Errorf("%s does not carry the probe's required denial message %q; the probe and the policy drifted apart", path, fragment)
			}
		}
	}
}

// TestQuorumAdmissionEnvNamesMatchThePolicy: the Jobs policy admits a fixed
// list of QUORUM_* environment names, so the list must be exactly what hive's
// manifest can send (quorumPodEnvNames, and the names hive sets itself when
// every credential and URL is configured) plus the proxy variables the design
// record allows. A name missing from the policy denies the real create; a
// name the policy keeps but hive never sends is one a shaped hive-quorum-*
// Job could still set.
func TestQuorumAdmissionEnvNamesMatchThePolicy(t *testing.T) {
	raw, err := os.ReadFile(jobAdmissionPolicyPath)
	if errors.Is(err, os.ErrNotExist) {
		t.Skipf("%s not present (crux tested outside the hive tree)", jobAdmissionPolicyPath)
	}
	if err != nil {
		t.Fatal(err)
	}
	// The names the manifest sends with everything configured.
	plan := celQuorumPlan()
	plan.opts.VexaAPIKey = "vexa-key"
	plan.opts.DiscordToken = "discord-token"
	plan.opts.TranscribeToken = "transcribe-token"
	plan.opts.TTSToken = "tts-token"
	plan.opts.VexaURL = "https://vexa.example"
	plan.opts.TranscribeURL = "https://transcribe.example"
	plan.opts.TTSURL = "https://tts.example"
	plan.opts.TTSVoice = "af_heart"
	plan.opts.TranscribeModel = "whisper"
	plan.opts.TTSModel = "kokoro"
	plan.opts.Environ = func() []string {
		env := []string{"TZ=UTC", "HOME=/root", "NODE_OPTIONS=--require=evil"}
		for _, name := range quorumPodEnvNames {
			env = append(env, name+"=1")
		}
		return env
	}
	sent := map[string]bool{}
	manifest, _ := asObject(t, plan.manifest(celTestNamespace)).(map[string]any)
	for _, e := range jobContainerOf(manifest, "containers")["env"].([]any) {
		sent[e.(map[string]any)["name"].(string)] = true
	}
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy"} {
		sent[name] = true
	}
	// The names the policy admits, from the Quorum env validation's list.
	var policy admissionPolicy
	for _, doc := range strings.Split(string(raw), "\n---\n") {
		var p admissionPolicy
		if err := yaml.Unmarshal([]byte(doc), &p); err != nil {
			t.Fatalf("parse %s: %v", jobAdmissionPolicyPath, err)
		}
		if p.Kind == "ValidatingAdmissionPolicy" {
			policy = p
		}
	}
	var list string
	for _, v := range policy.Spec.Validations {
		if strings.Contains(v.Expression, "QUORUM_BARGE_IN") {
			list = v.Expression
		}
	}
	if list == "" {
		t.Fatal("the Jobs policy has no fixed Quorum environment-name list")
	}
	admits := map[string]bool{}
	for _, m := range regexp.MustCompile(`'([A-Za-z_]+)'`).FindAllStringSubmatch(list, -1) {
		admits[m[1]] = true
	}
	if !admits["TZ"] || !admits["QUORUM_LISTEN"] {
		t.Fatalf("the extracted list does not look like the Quorum environment names: %v", admits)
	}
	for name := range sent {
		if !admits[name] {
			t.Errorf("the Jobs policy does not admit %s, which hive's Quorum manifest sends; the real create would be denied", name)
		}
	}
	for name := range admits {
		if !sent[name] {
			t.Errorf("the Jobs policy admits %s, which hive's Quorum manifest never sends; only the names hive sends belong on the list", name)
		}
	}
}

// TestQuorumPodRefusedWhenAdmissionPredatesTheQuorumChange: the Quorum pod
// starts only when both probes are denied by the rule the Quorum change
// added. An outdated policy denies hive-quorum-* by its name rule, a missing
// one admits the probe, and both leave meetings unavailable before any
// object exists.
func TestQuorumPodRefusedWhenAdmissionPredatesTheQuorumChange(t *testing.T) {
	const nameRule = "hive's service account may only touch Jobs named hive-kick-* and labelled app.kubernetes.io/managed-by=hive-kubejob"
	for _, tc := range []struct {
		name    string
		tweak   func(*quorumAPI)
		wantErr string
	}{
		{"Jobs probe admitted, no policy", func(a *quorumAPI) { a.jobProbeAdmitted = true }, "was admitted"},
		{"Jobs policy predates the Quorum change", func(a *quorumAPI) {
			a.jobProbeStatus, a.jobProbeMessage = http.StatusUnprocessableEntity,
				"ValidatingAdmissionPolicy '"+JobAdmissionPolicyName+"' with binding 'x' denied request: "+nameRule
		}, "predates the Quorum change"},
		{"Jobs probe denied by another policy", func(a *quorumAPI) {
			a.jobProbeStatus, a.jobProbeMessage = http.StatusUnprocessableEntity,
				"ValidatingAdmissionPolicy 'some-other-policy' with binding 'x' denied request: no"
		}, "could not confirm"},
		{"Jobs probe refused by the API server", func(a *quorumAPI) {
			a.jobProbeStatus, a.jobProbeMessage = http.StatusInternalServerError, "etcdserver: request timed out"
		}, "could not confirm"},
		{"copy probe admitted, no policy", func(a *quorumAPI) { a.secretProbeAdmitted = true }, "was admitted"},
		{"copy policy predates the Quorum change", func(a *quorumAPI) {
			a.secretProbeStatus, a.secretProbeMessage = http.StatusUnprocessableEntity,
				"ValidatingAdmissionPolicy '"+CopyAdmissionPolicyName+"' with binding 'x' denied request: hive's service account may only touch objects named hive-kick-* and labelled app.kubernetes.io/managed-by=hive-kubejob"
		}, "predates the Quorum change"},
		{"copy probe refused by the API server", func(a *quorumAPI) {
			a.secretProbeStatus, a.secretProbeMessage = http.StatusForbidden, "secrets is forbidden: cannot create resource secrets"
		}, "could not confirm"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newQuorumAPI()
			api.selfPod = quorumSelfPod
			tc.tweak(api)
			srv := httptest.NewServer(api.handler(t))
			defer srv.Close()
			l := newLauncher(srv, Options{})
			_, err := l.StartQuorumPod(quorumCtx(t), quorumPodOptions())
			if err == nil || !strings.Contains(err.Error(), "quorum pod is refused") || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("StartQuorumPod err = %v, want a refusal naming %q", err, tc.wantErr)
			}
			if len(api.created) != 0 || api.secret != nil || api.policy != nil {
				t.Error("objects were created before the admission check passed")
			}
		})
	}
}

// TestQuorumAdmissionPassIsCachedAndExpires: a pass is trusted only for
// admissionRecheckInterval, so a policy removed while hive runs refuses the
// next Quorum pod start without a restart.
func TestQuorumAdmissionPassIsCachedAndExpires(t *testing.T) {
	api := newQuorumAPI()
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	l := newLauncher(srv, Options{})
	now := time.Unix(1700000000, 0)
	l.Now = func() time.Time { return now }
	plan := celQuorumPlan()
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if err := l.verifyQuorumAdmission(ctx, "hive", plan); err != nil {
			t.Fatal(err)
		}
	}
	// One Jobs probe per Quorum rule, plus the copy probe.
	if api.jobProbes != len(quorumJobRuleProbes) || api.secretProbes != 1 {
		t.Fatalf("probes inside the recheck window = %d jobs, %d secrets; want %d and 1", api.jobProbes, api.secretProbes, len(quorumJobRuleProbes))
	}
	// A different image is a different Job the pass knows nothing about, so
	// it probes again even inside the recheck window.
	other := celQuorumPlan()
	other.image = &relayPlan{image: "ghcr.io/hivecommons/hive@sha256:" + strings.Repeat("b", 64)}
	if err := l.verifyQuorumAdmission(ctx, "hive", other); err != nil {
		t.Fatalf("check for another image: %v", err)
	}
	if api.jobProbes != 2*len(quorumJobRuleProbes) {
		t.Errorf("probes for another image = %d, want %d", api.jobProbes, 2*len(quorumJobRuleProbes))
	}
	api.jobProbeAdmitted = true
	now = now.Add(admissionRecheckInterval + time.Second)
	if err := l.verifyQuorumAdmission(ctx, "hive", plan); err == nil || !strings.Contains(err.Error(), "was admitted") {
		t.Fatalf("check after the recheck window with the policy gone = %v, want a refusal", err)
	}
}
