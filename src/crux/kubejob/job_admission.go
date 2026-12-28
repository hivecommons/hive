package kubejob

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
)

// The Job runtime's admission check (hivecommons/hive#27248).
//
// The sandbox Role grants namespace-wide create on Jobs, and in a namespace
// that enforces Pod Security "privileged" that is root on the node. Only the
// ValidatingAdmissionPolicy in deploy/k8s/sandbox-job-admission.yaml limits
// the Jobs hive's service account may create, so before a kick hive asks the
// API server to create, as a server-side dry run, a Job the policy must deny.
// An admitted probe, or one that cannot run, refuses the kick, unless
// Options.AdmissionWarnOnly is set (the config default, admission_policy: warn). Passes are cached as in copy_admission.go.

const (
	// JobAdmissionPolicyName is the ValidatingAdmissionPolicy the probe
	// expects to deny it (sandbox-job-admission.yaml).
	JobAdmissionPolicyName = "hive-sandbox-jobs"
	// jobAdmissionProbeName is the probe Job. It is not hive-kick-* and does
	// not carry hive's label, so the policy's first rule denies it.
	jobAdmissionProbeName = "hive-job-admission-probe"
)

// jobAdmissionVerified is copyAdmissionVerified for the Job policy.
var jobAdmissionVerified sync.Map

// VerifyJobAdmission probes that the Job admission policy is enforced in
// the namespace the Jobs run in. Hive calls it at boot when an agent uses the Job runtime;
// every kick runs the same check before it creates anything.
func (l *Launcher) VerifyJobAdmission(ctx context.Context) error {
	ns, err := l.namespace()
	if err != nil {
		return fmt.Errorf("kubejob: the Job admission policy check cannot run: %w", err)
	}
	return l.verifyJobAdmission(ctx, ns)
}

// verifyJobAdmission is VerifyJobAdmission for a known namespace, with a pass
// cached per API server and namespace.
func (l *Launcher) verifyJobAdmission(ctx context.Context, ns string) error {
	key := l.APIServer + "|" + ns
	now := l.now()
	if admissionPassFresh(&jobAdmissionVerified, key, now) {
		return nil
	}
	if err := l.probeJobAdmission(ctx, ns); err != nil {
		return err
	}
	jobAdmissionVerified.Store(key, now)
	return nil
}

// jobAdmissionProbe is a valid Job that only the hive policy should refuse:
// its pod meets the "restricted" Pod Security Standard, so another policy in
// the cluster is unlikely to deny it first and hide the answer.
func jobAdmissionProbe(ns string) map[string]any {
	return map[string]any{
		"apiVersion": "batch/v1",
		"kind":       "Job",
		"metadata":   map[string]any{"name": jobAdmissionProbeName, "namespace": ns},
		"spec": map[string]any{
			"backoffLimit": 0,
			"template": map[string]any{"spec": map[string]any{
				"restartPolicy":                restartNever,
				"automountServiceAccountToken": false,
				"securityContext": map[string]any{
					"runAsNonRoot":   true,
					"seccompProfile": map[string]string{"type": "RuntimeDefault"},
				},
				"containers": []map[string]any{{
					"name":  "probe",
					"image": jobAdmissionProbeName,
					"securityContext": map[string]any{
						"allowPrivilegeEscalation": false,
						"capabilities":             map[string]any{"drop": []string{"ALL"}},
					},
				}},
			}},
		},
	}
}

// probeJobAdmission sends the dry-run create and reads the answer: nil only
// when JobAdmissionPolicyName denied it.
func (l *Launcher) probeJobAdmission(ctx context.Context, ns string) error {
	probe, err := json.Marshal(jobAdmissionProbe(ns))
	if err != nil {
		return err
	}
	_, err = l.do(ctx, http.MethodPost, fmt.Sprintf("/apis/batch/v1/namespaces/%s/jobs?dryRun=All", ns), probe)
	fix := fmt.Sprintf("annotate namespace %s with what its Jobs may use, label it hivecommons.dev/service-account=<hive's service account> and apply deploy/k8s/sandbox-job-admission.yaml (its header has the commands)", ns)
	// When the Jobs run in a namespace of their own (#27248) the operator
	// has usually done all of that already: what the policies need there is
	// the annotation that names hive's own namespace (an empty or blank
	// value counts as absent, and the CEL treats it so), so say so instead
	// of repeating steps that are done.
	if own, err := l.hiveNamespace(); err == nil && own != ns {
		fix = fmt.Sprintf("annotate namespace %s with what its Jobs may use and with hivecommons.dev/sandbox-job-hive-namespace=%s (an empty or blank value counts as absent), label it hivecommons.dev/service-account=<hive's service account> and apply deploy/k8s/sandbox-job-admission.yaml (its header has the commands)", ns, own)
	}
	if err == nil {
		return fmt.Errorf("a server-side dry run of a Job the admission policy %s must deny was admitted in namespace %s, so nothing limits the pods hive's service account can start; %s", JobAdmissionPolicyName, ns, fix)
	}
	if deniedByPolicy(err.Error(), JobAdmissionPolicyName) {
		return nil
	}
	return fmt.Errorf("could not confirm the admission policy %s is enforced in namespace %s (the dry-run probe Job was refused by something else: %w); %s", JobAdmissionPolicyName, ns, err, fix)
}
