package kubejob

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/sandbox"
)

// jobAdmissionPolicyPath is the Job admission policy, relative to this
// package (#27248).
const jobAdmissionPolicyPath = "../../deploy/k8s/sandbox-job-admission.yaml"

// TestJobRuntimeRefusedWhenTheAdmissionPolicyIsNotEnforced (#27248): a kick
// runs only when the dry-run probe Job is denied by the Job admission policy;
// anything else fails it closed before any object exists, and the refusal is
// not cached.
func TestJobRuntimeRefusedWhenTheAdmissionPolicyIsNotEnforced(t *testing.T) {
	for _, tc := range []struct {
		name    string
		tweak   func(*fakeAPI)
		wantErr string
	}{
		{"probe admitted", func(a *fakeAPI) { a.jobProbeAdmitted = true }, "was admitted"},
		{"probe denied by another policy", func(a *fakeAPI) {
			a.jobProbeStatus, a.jobProbeMessage = http.StatusUnprocessableEntity, `ValidatingAdmissionPolicy 'some-other-policy' with binding 'x' denied request: no`
		}, "could not confirm"},
		{"api server error", func(a *fakeAPI) {
			a.jobProbeStatus, a.jobProbeMessage = http.StatusInternalServerError, "etcdserver: request timed out"
		}, "could not confirm"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newFakeAPI()
			api.statuses = []string{statusComplete}
			tc.tweak(api)
			srv := httptest.NewServer(api.handler(t))
			defer srv.Close()
			l := newLauncher(srv, Options{})
			_, err := l.Run(context.Background(), specFor("/data/agents/sandbox/x"))
			if err == nil || !strings.Contains(err.Error(), "sandbox.runtime: job is refused") || !strings.Contains(err.Error(), tc.wantErr) || !strings.Contains(err.Error(), JobAdmissionPolicyName) {
				t.Fatalf("Run err = %v, want a refusal naming %s and %q", err, JobAdmissionPolicyName, tc.wantErr)
			}
			if api.created != nil || api.policy != nil {
				t.Error("objects were created before the admission check passed")
			}
			_, _ = l.Run(context.Background(), specFor("/data/agents/sandbox/x"))
			if api.jobProbes != 2 {
				t.Errorf("probes after two refused kicks = %d, want 2 (a refusal is not cached)", api.jobProbes)
			}
		})
	}
}

// TestJobAdmissionWarnOnlyRunsTheKick: admission_policy: warn runs the kick
// although nothing enforces the policy.
func TestJobAdmissionWarnOnlyRunsTheKick(t *testing.T) {
	api := newFakeAPI()
	api.jobProbeAdmitted = true
	api.statuses = []string{statusComplete}
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	if _, err := newLauncher(srv, Options{AdmissionWarnOnly: true}).Run(context.Background(), specFor("/data/agents/sandbox/x")); err != nil {
		t.Fatalf("Run with AdmissionWarnOnly: %v", err)
	}
	if api.jobProbes != 1 || api.created == nil {
		t.Errorf("probes = %d, job created = %v; want one probe and the kick's Job", api.jobProbes, api.created != nil)
	}
}

// TestJobAdmissionPassIsCachedAndExpires: a pass is trusted only for
// admissionRecheckInterval, so removing the policy refuses kicks without
// a restart.
func TestJobAdmissionPassIsCachedAndExpires(t *testing.T) {
	api := newFakeAPI()
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	l := newLauncher(srv, Options{})
	now := time.Unix(1700000000, 0)
	l.Now = func() time.Time { return now }
	for i := 0; i < 2; i++ {
		if err := l.VerifyJobAdmission(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if api.jobProbes != 1 {
		t.Fatalf("probes inside the recheck window = %d, want 1", api.jobProbes)
	}
	api.jobProbeAdmitted = true
	now = now.Add(admissionRecheckInterval + time.Second)
	if err := l.VerifyJobAdmission(context.Background()); err == nil || !strings.Contains(err.Error(), "was admitted") {
		t.Fatalf("check after the recheck window with the policy gone = %v, want a refusal", err)
	}
	if err := (&Launcher{NamespacePath: "/nonexistent/namespace"}).VerifyJobAdmission(context.Background()); err == nil {
		t.Error("a check that cannot read the namespace must fail")
	}
}

// jobPodSpecOf, jobContainerOf and podLabelsOf reach into a Job manifest.
// They are not the podSpecOf/containerOf from relays_test.go and copy_test.go:
// those take a *testing.T and unwrap JSON, these index the decoded manifest.
func jobPodSpecOf(m map[string]any) map[string]any {
	tmpl, _ := specOf(m)["template"].(map[string]any)
	pod, _ := tmpl["spec"].(map[string]any)
	return pod
}

func jobContainerOf(m map[string]any, field string) map[string]any {
	list, _ := jobPodSpecOf(m)[field].([]any)
	c, _ := list[0].(map[string]any)
	return c
}

func podLabelsOf(m map[string]any) map[string]any {
	tmpl, _ := specOf(m)["template"].(map[string]any)
	md, _ := tmpl["metadata"].(map[string]any)
	labels, _ := md["labels"].(map[string]any)
	return labels
}

// TestJobAdmissionPolicyCEL (#27248): the policy's CEL admits every Job hive
// sends, on both transports and with each option an operator can declare on
// the namespace, and denies the pods a compromised spoke would ask for.
func TestJobAdmissionPolicyCEL(t *testing.T) {
	progs := loadAdmissionPrograms(t, jobAdmissionPolicyPath)
	hive := "system:serviceaccount:" + celTestNamespace + ":" + celTestSA
	const p = "hivecommons.dev/sandbox-job-"
	base := map[string]string{
		p + "images": "registry.example/dev:latest, ghcr.io/hivecommons/hive@*",
		p + "claims": "hive-data",
	}
	with := func(extra map[string]string) map[string]string {
		out := map[string]string{}
		for k, v := range base {
			out[k] = v
		}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	hiveImage := "ghcr.io/hivecommons/hive@sha256:" + strings.Repeat("a", 64)
	relays := &relayPlan{image: hiveImage}
	spec := specFor("/data/agents/sandbox/x")
	build := func(opts Options) map[string]any {
		opts.WorkspaceClaim = "hive-data"
		m := (&Launcher{Options: opts}).jobManifest(celTestNamespace, celTestJob, "agents/sandbox/x", spec, relays)
		out, _ := asObject(t, m).(map[string]any)
		// The API server adds the Job controller's labels before validating
		// admission runs.
		for _, k := range []string{"controller-uid", "batch.kubernetes.io/controller-uid"} {
			podLabelsOf(out)[k] = "uid-1"
		}
		for _, k := range []string{"job-name", "batch.kubernetes.io/job-name"} {
			podLabelsOf(out)[k] = celTestJob
		}
		return out
	}
	claimJob := build(Options{})

	copySpec := (&Launcher{Options: Options{WorkspaceTransport: "copy"}}).manifest(celTestNamespace, celTestJob, "", sandbox.LaunchSpec{Image: spec.Image, Name: spec.Name, Command: spec.Command})
	plan := &copyPlan{image: relays, token: "t", hiveLabels: map[string]string{"app": "hive"}, workspaceSizeLimit: DefaultWorkspaceSizeLimit}
	if err := plan.apply(copySpec, celTestJob); err != nil {
		t.Fatal(err)
	}

	secretEnv := map[string]string{p + "secrets": "artifact-registry"}
	full := build(Options{
		EnvFromSecrets: []string{"artifact-registry"},
		ExtraVolumes:   []VolumeMount{{Name: "cache", Claim: "compile-cache", MountPath: "/cache"}},
		ServiceAccount: "kick",
		PodLabels:      map[string]string{"team": "a"},
		Resources:      Resources{Limits: map[string]string{"vendor.com/device": "2"}},
	})
	fullNS := with(map[string]string{
		p + "secrets":         "artifact-registry",
		p + "claims":          "hive-data,compile-cache",
		p + "service-account": "kick",
		p + "pod-labels":      "team=a",
	})
	suspended := mutate(t, claimJob, func(m map[string]any) { specOf(m)["suspend"] = true })
	resumed := mutate(t, claimJob, func(m map[string]any) { specOf(m)["suspend"] = false })
	hostNet := build(Options{Network: NetworkHost})

	for _, c := range []struct {
		name, op          string
		ns                map[string]string
		object, oldObject any
	}{
		{"claim Job", "CREATE", base, claimJob, nil},
		{"copy Job", "CREATE", base, copySpec, nil},
		{"Job with every declared option", "CREATE", fullNS, full, nil},
		{"hostNetwork opted in", "CREATE", with(map[string]string{p + "allow": "hostNetwork"}), hostNet, nil},
		{"resume", "UPDATE", base, resumed, suspended},
		{"delete", "DELETE", base, nil, claimJob},
		{"delete with no annotations", "DELETE", nil, nil, claimJob},
	} {
		if !admittedIn(t, progs, c.ns, hive, c.op, "jobs", c.object, c.oldObject) {
			t.Errorf("%s: denied, want admitted", c.name)
		}
	}

	type edit = func(map[string]any)
	setPod := func(key string, value any) func(map[string]any) {
		return func(m map[string]any) { jobPodSpecOf(m)[key] = value }
	}
	addVolume := func(v map[string]any) func(map[string]any) {
		return func(m map[string]any) {
			v["name"] = "extra"
			list, _ := jobPodSpecOf(m)["volumes"].([]any)
			jobPodSpecOf(m)["volumes"] = append(list, v)
		}
	}
	setContainer := func(field, key string, value any) func(map[string]any) {
		return func(m map[string]any) { jobContainerOf(m, field)[key] = value }
	}
	hostPath := addVolume(map[string]any{"hostPath": map[string]any{"path": "/"}})
	privileged := setContainer("containers", "securityContext", map[string]any{"privileged": true})
	seLinux := func(key, value string) map[string]any {
		return map[string]any{"seLinuxOptions": map[string]any{key: value}}
	}
	sysctls := map[string]any{"sysctls": []any{map[string]any{"name": "kernel.msgmax", "value": "65536"}}}
	appArmor := func(profile string) edit {
		return func(m map[string]any) {
			tmpl, _ := specOf(m)["template"].(map[string]any)
			tmpl["metadata"].(map[string]any)["annotations"] = map[string]any{"container.apparmor.security.beta.kubernetes.io/kick": profile}
		}
	}
	// handler is a probe or a lifecycle hook that connects to host.
	handler := func(action, host string) map[string]any {
		return map[string]any{action: map[string]any{"host": host, "port": 80}}
	}
	automount := setPod("automountServiceAccountToken", true)

	creates := map[string]edit{
		"another name":             func(m map[string]any) { m["metadata"].(map[string]any)["name"] = "miner" },
		"no managed-by label":      func(m map[string]any) { delete(m["metadata"].(map[string]any), "labels") },
		"hostNetwork":              setPod("hostNetwork", true),
		"hostPID":                  setPod("hostPID", true),
		"hostIPC":                  setPod("hostIPC", true),
		"hostPath":                 hostPath,
		"privileged":               privileged,
		"privileged init":          setContainer("initContainers", "securityContext", map[string]any{"privileged": true}),
		"added capability":         setContainer("containers", "securityContext", map[string]any{"capabilities": map[string]any{"add": []any{"SYS_ADMIN"}}}),
		"unmasked proc":            setContainer("containers", "securityContext", map[string]any{"procMount": "Unmasked"}),
		"unconfined seccomp":       setContainer("containers", "securityContext", map[string]any{"seccompProfile": map[string]any{"type": "Unconfined"}}),
		"unconfined pod seccomp":   setPod("securityContext", map[string]any{"seccompProfile": map[string]any{"type": "Unconfined"}}),
		"unconfined pod AppArmor":  setPod("securityContext", map[string]any{"appArmorProfile": map[string]any{"type": "Unconfined"}}),
		"HostProcess":              setPod("securityContext", map[string]any{"windowsOptions": map[string]any{"hostProcess": true}}),
		"hostPort":                 setContainer("containers", "ports", []any{map[string]any{"containerPort": 80, "hostPort": 80}}),
		"secret volume":            addVolume(map[string]any{"secret": map[string]any{"secretName": "hive-secrets"}}),
		"projected token volume":   addVolume(map[string]any{"projected": map[string]any{"sources": []any{map[string]any{"serviceAccountToken": map[string]any{"path": "t"}}}}}),
		"undeclared claim":         addVolume(map[string]any{"persistentVolumeClaim": map[string]any{"claimName": "other"}}),
		"another service account":  setPod("serviceAccountName", "admin"),
		"mounted token":            automount,
		"token left to default":    func(m map[string]any) { delete(jobPodSpecOf(m), "automountServiceAccountToken") },
		"envFrom undeclared":       setContainer("containers", "envFrom", []any{map[string]any{"secretRef": map[string]any{"name": "hive-secrets"}}}),
		"envFrom undeclared, init": setContainer("initContainers", "envFrom", []any{map[string]any{"secretRef": map[string]any{"name": "hive-secrets"}}}),
		"envFrom ConfigMap":        setContainer("containers", "envFrom", []any{map[string]any{"configMapRef": map[string]any{"name": "hive-config"}}}),
		"secretKeyRef undeclared":  setContainer("containers", "env", []any{map[string]any{"name": "X", "valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": "hive-secrets", "key": "k"}}}}),
		"configMapKeyRef":          setContainer("containers", "env", []any{map[string]any{"name": "X", "valueFrom": map[string]any{"configMapKeyRef": map[string]any{"name": "hive-config", "key": "k"}}}}),
		"another image":            setContainer("containers", "image", "docker.io/library/alpine:latest"),
		"another init image":       setContainer("initContainers", "image", "docker.io/library/alpine:latest"),
		"hive image by tag":        setContainer("initContainers", "image", "ghcr.io/hivecommons/hive:v6"),
		"sibling repository":       setContainer("initContainers", "image", "ghcr.io/hivecommons/hive-evil@sha256:"+strings.Repeat("a", 64)),
		"extra pod label":          func(m map[string]any) { podLabelsOf(m)["app"] = "hive" },
		"another Job's pod label":  func(m map[string]any) { podLabelsOf(m)[jobLabel] = "hive-kick-other" },
		"SELinux type":             setContainer("containers", "securityContext", seLinux("type", "spc_t")),
		"SELinux type, init":       setContainer("initContainers", "securityContext", seLinux("type", "spc_t")),
		"SELinux type, pod":        setPod("securityContext", seLinux("type", "spc_t")),
		"SELinux user":             setPod("securityContext", seLinux("user", "system_u")),
		"SELinux role":             setPod("securityContext", seLinux("role", "system_r")),
		"unconfined by annotation": appArmor("unconfined"),
		"sysctl":                   setPod("securityContext", sysctls),
		"liveness httpGet host":    setContainer("containers", "livenessProbe", handler("httpGet", "10.0.0.1")),
		"readiness tcpSocket host": setContainer("containers", "readinessProbe", handler("tcpSocket", "10.0.0.1")),
		"startup host, init":       setContainer("initContainers", "startupProbe", handler("httpGet", "10.0.0.1")),
		"postStart host":           setContainer("containers", "lifecycle", map[string]any{"postStart": handler("httpGet", "10.0.0.1")}),
		"preStop host":             setContainer("containers", "lifecycle", map[string]any{"preStop": handler("tcpSocket", "10.0.0.1")}),
		"manual selector":          func(m map[string]any) { specOf(m)["manualSelector"] = true },
	}
	for name, edit := range creates {
		if admittedIn(t, progs, base, hive, "CREATE", "jobs", mutate(t, claimJob, edit), nil) {
			t.Errorf("%s: admitted, want denied", name)
		}
	}

	// What Pod Security Baseline allows next to those stays allowed, and the
	// privileged opt-in lifts the confinement rules but not the probe one.
	optedIn := with(map[string]string{p + "allow": "privileged"})
	for name, c := range map[string]struct {
		ns   map[string]string
		edit edit
		want bool
	}{
		"container SELinux type":          {base, setPod("securityContext", seLinux("type", "container_t")), true},
		"SELinux level":                   {base, setPod("securityContext", seLinux("level", "s0:c1,c2")), true},
		"default AppArmor annotation":     {base, appArmor("runtime/default"), true},
		"localhost AppArmor profile":      {base, appArmor("localhost/kick"), true},
		"probe without a host":            {base, setContainer("containers", "livenessProbe", handler("httpGet", "")), true},
		"exec hook":                       {base, setContainer("containers", "lifecycle", map[string]any{"preStop": map[string]any{"exec": map[string]any{}}}), true},
		"SELinux type, privileged":        {optedIn, setPod("securityContext", seLinux("type", "spc_t")), true},
		"unconfined AppArmor, privileged": {optedIn, appArmor("unconfined"), true},
		"sysctl, privileged":              {optedIn, setPod("securityContext", sysctls), true},
		"probe host, privileged":          {optedIn, setContainer("containers", "livenessProbe", handler("httpGet", "10.0.0.1")), false},
	} {
		if got := admittedIn(t, progs, c.ns, hive, "CREATE", "jobs", mutate(t, claimJob, c.edit), nil); got != c.want {
			t.Errorf("%s: admitted = %v, want %v", name, got, c.want)
		}
	}

	// Each opt-in lifts its own rule and no other.
	optIns := map[string]edit{
		"hostNetwork": setPod("hostNetwork", true), "hostPID": setPod("hostPID", true), "hostIPC": setPod("hostIPC", true),
		"hostPath": hostPath, "privileged": privileged, "automountServiceAccountToken": automount,
	}
	for allowed := range optIns {
		ns := with(map[string]string{p + "allow": "other, " + allowed})
		for name, edit := range optIns {
			if got := admittedIn(t, progs, ns, hive, "CREATE", "jobs", mutate(t, claimJob, edit), nil); got != (name == allowed) {
				t.Errorf("%s with opt-in %s: admitted = %v", name, allowed, got)
			}
		}
	}

	// Nothing declared on the namespace means nothing is allowed.
	for name, c := range map[string]struct {
		ns  map[string]string
		job any
	}{
		"no annotations":              {nil, claimJob},
		"empty images":                {with(map[string]string{p + "images": ""}), claimJob},
		"no claims":                   {map[string]string{p + "images": base[p+"images"]}, claimJob},
		"options without annotations": {base, full},
		"secrets only":                {with(secretEnv), full},
		"label with another value":    {func() map[string]string { n := with(fullNS); n[p+"pod-labels"] = "team=b"; return n }(), full},
	} {
		if admittedIn(t, progs, c.ns, hive, "CREATE", "jobs", c.job, nil) {
			t.Errorf("%s: admitted, want denied", name)
		}
	}

	foreign := mutate(t, claimJob, func(m map[string]any) { m["metadata"].(map[string]any)["name"] = "backup" })
	unlabelled := mutate(t, suspended, func(m map[string]any) { delete(m["metadata"].(map[string]any), "labels") })
	relabelled := mutate(t, suspended, func(m map[string]any) { podLabelsOf(m)["app"] = "hive" })
	if admittedIn(t, progs, base, hive, "DELETE", "jobs", nil, foreign) {
		t.Error("delete of a Job that is not hive's: admitted, want denied")
	}
	if admittedIn(t, progs, base, hive, "UPDATE", "jobs", resumed, unlabelled) {
		t.Error("an update that adopts a Job without hive's label: admitted, want denied")
	}
	if admittedIn(t, progs, base, hive, "UPDATE", "jobs", relabelled, suspended) {
		t.Error("an update that adds a pod label to a suspended Job: admitted, want denied")
	}

	// The boot and pre-kick probe must be denied however the namespace is
	// annotated, and other accounts are not checked.
	raw, err := json.Marshal(jobAdmissionProbe(celTestNamespace))
	if err != nil {
		t.Fatal(err)
	}
	var probe map[string]any
	if err := json.Unmarshal(raw, &probe); err != nil {
		t.Fatal(err)
	}
	probeNS := with(map[string]string{p + "images": jobAdmissionProbeName, p + "allow": "hostNetwork,hostPID,hostIPC,hostPath,privileged,automountServiceAccountToken"})
	if admittedIn(t, progs, probeNS, hive, "CREATE", "jobs", probe, nil) {
		t.Error("the admission probe was admitted")
	}
	for _, user := range []string{"system:serviceaccount:argocd:argocd-application-controller", "system:serviceaccount:other:" + celTestSA} {
		if !admittedIn(t, progs, nil, user, "CREATE", "jobs", foreign, nil) {
			t.Errorf("request from %s denied; the policy must apply only to hive's service account", user)
		}
	}

	// A Jobs namespace of its own (#27248): the annotation names hive's
	// namespace, so hive's requests from there are checked (the probe is
	// denied, a foreign Job is refused) and a same-named service account in
	// the Jobs namespace is not hive's.
	jobsNS := with(map[string]string{p + "hive-namespace": "hive"})
	hiveElsewhere := "system:serviceaccount:hive:" + celTestSA
	if !admittedIn(t, progs, jobsNS, hiveElsewhere, "CREATE", "jobs", claimJob, nil) {
		t.Error("a Job from hive's annotated namespace: denied, want admitted")
	}
	if admittedIn(t, progs, jobsNS, hiveElsewhere, "CREATE", "jobs", foreign, nil) {
		t.Error("a foreign Job from hive's annotated namespace: admitted, want denied")
	}
	if admittedIn(t, progs, jobsNS, hiveElsewhere, "CREATE", "jobs", probe, nil) {
		t.Error("the admission probe from hive's annotated namespace was admitted")
	}
	if !admittedIn(t, progs, jobsNS, hive, "CREATE", "jobs", foreign, nil) {
		t.Error("a request from the Jobs namespace's same-named service account must not be checked")
	}

	// An empty or blank annotation is treated as absent (#27641 review):
	// hive is who it always was — this namespace's labelled service
	// account — never system:serviceaccount::<sa>, which matches nothing
	// while the namespace looks covered.
	for name, value := range map[string]string{"empty": "", "blank": "  "} {
		blankNS := with(map[string]string{p + "hive-namespace": value})
		if !admittedIn(t, progs, blankNS, hive, "CREATE", "jobs", claimJob, nil) {
			t.Errorf("a Job from hive with a %s hive-namespace annotation: denied, want admitted", name)
		}
		if admittedIn(t, progs, blankNS, hive, "CREATE", "jobs", foreign, nil) {
			t.Errorf("a foreign Job from hive with a %s hive-namespace annotation: admitted, want denied", name)
		}
		if !admittedIn(t, progs, blankNS, hiveElsewhere, "CREATE", "jobs", foreign, nil) {
			t.Errorf("with a %s hive-namespace annotation a request from another namespace's service account must not be checked", name)
		}
	}
}
