package kubejob

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
)

// The copy transport's admission check (hivecommons/hive#19971).
//
// The copy Role grants namespace-wide create on Secrets and NetworkPolicies
// and patch on Jobs; only the ValidatingAdmissionPolicy in
// deploy/k8s/sandbox-job-copy-admission.yaml narrows that to hive's own
// per-Job objects, and its binding matches only namespaces labelled
// hivecommons.dev/service-account. A missing policy, binding or label leaves
// the grants unconstrained, so before copy mode runs hive asks the API server
// to create, as a server-side dry run, a Secret the policy must deny. Copy
// mode runs only when the policy denies it; an admitted probe, or one that
// cannot run, refuses copy mode.

const (
	// CopyAdmissionPolicyName is the ValidatingAdmissionPolicy the probe
	// expects to deny it (sandbox-job-copy-admission.yaml).
	CopyAdmissionPolicyName = "hive-sandbox-copy-objects"
	// copyAdmissionProbeName is the probe Secret. It is not hive-kick-* and
	// carries neither hive's label nor an owner, so the policy's first rule
	// denies it.
	copyAdmissionProbeName = "hive-copy-admission-probe"
	// admissionRecheckInterval bounds how long a pass of either admission
	// check (copy_admission.go, job_admission.go) is trusted. A copy
	// kick after it probes again, so a policy, binding or namespace label
	// removed while hive runs refuses copy mode within this window instead of
	// at the next restart.
	admissionRecheckInterval = 5 * time.Minute
)

// copyAdmissionVerified maps "<api server>|<namespace>" keys whose probe the
// policy denied to the time of that pass. Only a pass is remembered, so a
// spoke whose operator installs the policy later needs no restart, and a pass
// older than admissionRecheckInterval is probed again, so one whose
// operator removes it is caught within that window.
var copyAdmissionVerified sync.Map

// VerifyCopyAdmission probes that the copy transport's admission policy is
// enforced in the namespace the Jobs run in and logs an ERROR when it is not. Hive calls it
// at boot when an agent uses workspace_transport: copy; every copy kick runs
// the same check before it creates anything.
func (l *Launcher) VerifyCopyAdmission(ctx context.Context) error {
	ns, err := l.namespace()
	if err != nil {
		err = fmt.Errorf("kubejob: workspace_transport: copy is refused: the admission policy check cannot run: %w", err)
		slog.Error("kubejob: refusing the copy workspace transport", "err", err)
		return err
	}
	return l.verifyCopyAdmission(ctx, ns)
}

// verifyCopyAdmission is VerifyCopyAdmission for a known namespace, with a
// pass cached per API server and namespace for admissionRecheckInterval.
func (l *Launcher) verifyCopyAdmission(ctx context.Context, ns string) error {
	key := l.APIServer + "|" + ns
	now := l.now()
	if admissionPassFresh(&copyAdmissionVerified, key, now) {
		return nil
	}
	if err := l.probeCopyAdmission(ctx, ns); err != nil {
		slog.Error("kubejob: refusing the copy workspace transport: its admission policy is not enforced", "namespace", ns, "policy", CopyAdmissionPolicyName, "err", err)
		return err
	}
	copyAdmissionVerified.Store(key, now)
	return nil
}

// admissionPassFresh reports whether cache holds a pass for key younger than
// admissionRecheckInterval, dropping one that expired or lies in the
// future.
func admissionPassFresh(cache *sync.Map, key string, now time.Time) bool {
	v, ok := cache.Load(key)
	if !ok {
		return false
	}
	if passed, ok := v.(time.Time); ok && now.Sub(passed) < admissionRecheckInterval && !now.Before(passed) {
		return true
	}
	cache.Delete(key)
	return false
}

// probeCopyAdmission sends the dry-run create and reads the answer: nil only
// when CopyAdmissionPolicyName denied it.
func (l *Launcher) probeCopyAdmission(ctx context.Context, ns string) error {
	probe, err := json.Marshal(map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"type":       "Opaque",
		"metadata":   map[string]any{"name": copyAdmissionProbeName, "namespace": ns},
	})
	if err != nil {
		return err
	}
	path := fmt.Sprintf("/api/v1/namespaces/%s/secrets?dryRun=All", ns)
	_, err = l.do(ctx, http.MethodPost, path, probe)
	fix := fmt.Sprintf("apply deploy/k8s/sandbox-job-copy-admission.yaml and run `kubectl label namespace %s hivecommons.dev/service-account=<hive's service account>`, or use workspace_transport: claim", ns)
	// As in job_admission.go: with the Jobs in a namespace of their own
	// (#27248), the missing piece is usually the annotation that names
	// hive's own namespace, without which the policy checks nobody.
	if own, err := l.hiveNamespace(); err == nil && own != ns {
		fix = fmt.Sprintf("apply deploy/k8s/sandbox-job-copy-admission.yaml, run `kubectl label namespace %s hivecommons.dev/service-account=<hive's service account>` and annotate it hivecommons.dev/sandbox-job-hive-namespace=%s (an empty or blank value counts as absent), or use workspace_transport: claim", ns, own)
	}
	if err == nil {
		return fmt.Errorf("kubejob: workspace_transport: copy is refused: a server-side dry run of a Secret the admission policy %s must deny was admitted in namespace %s, so the copy Role's create and patch grants are unconstrained; %s", CopyAdmissionPolicyName, ns, fix)
	}
	if deniedByCopyAdmission(err.Error()) {
		return nil
	}
	return fmt.Errorf("kubejob: workspace_transport: copy is refused: could not confirm the admission policy %s is enforced in namespace %s (the dry-run probe Secret was refused by something else: %v); %s", CopyAdmissionPolicyName, ns, err, fix)
}

// deniedByCopyAdmission reports whether an API error is the copy admission
// policy's denial.
func deniedByCopyAdmission(msg string) bool {
	return deniedByPolicy(msg, CopyAdmissionPolicyName)
}

// deniedByPolicy reports whether an API error is the named admission policy's
// denial, which the API server words as
// "ValidatingAdmissionPolicy '<policy>' with binding '<binding>' denied request: ...".
func deniedByPolicy(msg, policy string) bool {
	return strings.Contains(msg, "ValidatingAdmissionPolicy '"+policy+"'") && strings.Contains(msg, "denied request")
}
