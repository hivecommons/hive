package kubejob

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
)

// The Quorum pod's admission check (#27251, design record slice 3 in
// docs/rfc-27251-quorum-pod.md).
//
// The Quorum pod is created through the same grants as a kick: the sandbox
// Role's jobs create and the copy Role's secrets, networkpolicies and jobs
// patch. Both ValidatingAdmissionPolicies had to change to admit objects
// named hive-quorum-* — and the Jobs policy gained rules that pin what a
// Quorum Job may be (one container running hive's pinned Quorum command, its
// own Secret, the reserved role label, no opt-in host access), because the
// operator's egress policy for Quorum trusts that role label. A copy of
// either policy from before the change denies hive-quorum-* objects outright.
//
// So before the Quorum pod creates anything, hive asks the API server for two
// server-side dry runs, and each must be denied by the rule the change added,
// not only by the policy's name: a probe built like the copy transport's
// (#19971) would pass against an outdated policy, which denies a rule-breaking
// hive-quorum-* object with the same name-rule message as a live one, and the
// failure would surface only at the real create. The Jobs probe is the real
// Quorum Job with the pinned command replaced, and must be denied by the
// pinned-command rule; the copy probe is a labelled hive-quorum-* Secret with
// no owner, and must be denied by the Secret owner rule. A pass therefore
// also proves the namespace admits the Job the real create sends. Unlike the
// kick check, there is no warn mode: the design record's rule is "never fall
// back", so a failed probe leaves meetings unavailable and the log says why.

const (
	// quorumAdmissionProbeName names the probe Job and Secret. It carries
	// the hive-quorum- prefix so the name rules admit it, and it is never a
	// claim name: claims are hive-quorum-<hive id>, and no hive is named
	// "admission-probe".
	quorumAdmissionProbeName = "hive-quorum-admission-probe"
	// quorumCommandRuleMessage is the fragment of the Jobs policy's
	// pinned-command denial (sandbox-job-admission.yaml) the probe requires,
	// so a pass proves that rule exists and not only the policy's name.
	quorumCommandRuleMessage = "a Quorum Job may run only the pinned command"
	// quorumSecretOwnerRuleMessage is the fragment of the copy policy's
	// Secret owner denial (sandbox-job-copy-admission.yaml) the probe
	// requires: an outdated copy of that policy denies a hive-quorum-*
	// Secret with its name rule instead.
	quorumSecretOwnerRuleMessage = "owned by the Job of the same name" // #nosec G101 -- denial-message fragment the probe matches on, not a credential
)

// quorumAdmissionVerified is copyAdmissionVerified for the Quorum pod,
// keyed per API server, namespace and image: the Jobs probe carries the
// image the real create sends, so a pass is only reused for the same one.
var quorumAdmissionVerified sync.Map

// verifyQuorumAdmission probes that both admission policies carry the
// Quorum rules and would admit the Job this plan sends, and refuses the
// Quorum pod otherwise. Passes are cached as in copy_admission.go.
func (l *Launcher) verifyQuorumAdmission(ctx context.Context, ns string, plan *quorumPodPlan) error {
	key := l.APIServer + "|" + ns + "|" + plan.image.image
	now := l.now()
	if admissionPassFresh(&quorumAdmissionVerified, key, now) {
		return nil
	}
	if err := l.probeQuorumJobAdmission(ctx, ns, plan); err != nil {
		slog.Error("kubejob: refusing the quorum pod: an admission policy is missing its Quorum rules", "namespace", ns, "err", err)
		return fmt.Errorf("kubejob: quorum pod is refused: %w", err)
	}
	if err := l.probeQuorumCopyAdmission(ctx, ns); err != nil {
		slog.Error("kubejob: refusing the quorum pod: an admission policy is missing its Quorum rules", "namespace", ns, "err", err)
		return fmt.Errorf("kubejob: quorum pod is refused: %w", err)
	}
	quorumAdmissionVerified.Store(key, now)
	return nil
}

// quorumAdmissionProbeJob is the Job the Jobs-policy probe sends: the
// manifest this plan would create, under the probe's name, with the pinned
// command replaced (its Secret volume follows the rename, as the real Job's
// names the real Job). Everything else is what the real create sends, so a
// denial by any rule other than the pinned-command one names a setting the
// real create would fail on too.
func quorumAdmissionProbeJob(ns string, plan *quorumPodPlan) map[string]any {
	probe := plan.manifest(ns)
	md := probe["metadata"].(map[string]any)
	md["name"] = quorumAdmissionProbeName
	// One labels map is shared by the Job and its pod template, so the job
	// label follows the rename in both.
	labels := md["labels"].(map[string]string)
	labels[jobLabel] = quorumAdmissionProbeName
	spec := probe["spec"].(map[string]any)
	template := spec["template"].(map[string]any)
	podSpec := template["spec"].(map[string]any)
	// The Secret volume names the Job's own Secret, so it follows the rename
	// too: left on the real Job's name it would break the volume rule, and
	// a live policy would deny the probe by that rule, not the command one.
	for _, v := range podSpec["volumes"].([]map[string]any) {
		if secret, ok := v["secret"].(map[string]any); ok {
			secret["secretName"] = quorumAdmissionProbeName
		}
	}
	containers := podSpec["containers"].([]map[string]any)
	containers[0]["command"] = []string{"node", quorumBundle, "admission-probe"}
	return probe
}

// probeQuorumJobAdmission sends the dry-run create and reads the answer: nil
// only when the Jobs policy denied the probe by its pinned-command rule.
func (l *Launcher) probeQuorumJobAdmission(ctx context.Context, ns string, plan *quorumPodPlan) error {
	probe, err := json.Marshal(quorumAdmissionProbeJob(ns, plan))
	if err != nil {
		return err
	}
	_, err = l.do(ctx, http.MethodPost, fmt.Sprintf("/apis/batch/v1/namespaces/%s/jobs?dryRun=All", ns), probe)
	fix := fmt.Sprintf("annotate namespace %s with what its Jobs may use and apply deploy/k8s/sandbox-job-admission.yaml (its header has the commands)", ns)
	if err == nil {
		return fmt.Errorf("a server-side dry run of a hive-quorum-* Job that breaks the pinned-command rule was admitted in namespace %s, so nothing limits the pods hive's service account can start; %s", ns, fix)
	}
	if !deniedByPolicy(err.Error(), JobAdmissionPolicyName) {
		return fmt.Errorf("could not confirm the admission policy %s enforces the Quorum rules in namespace %s (the dry-run probe Job was refused by something else: %v); %s", JobAdmissionPolicyName, ns, err, fix)
	}
	if !strings.Contains(err.Error(), quorumCommandRuleMessage) {
		return fmt.Errorf("the admission policy %s denied the probe Job by a different rule than the pinned-command one, so it predates the Quorum change or the namespace refuses the Job the Quorum pod sends (%v); apply the updated deploy/k8s/sandbox-job-admission.yaml and check the namespace annotations", JobAdmissionPolicyName, err)
	}
	return nil
}

// quorumAdmissionProbeSecret is the Secret the copy-policy probe sends:
// labelled and Opaque, so only its missing ownerReference breaks a rule. A
// policy from before the Quorum change denies it by its name rule instead.
func quorumAdmissionProbeSecret(ns string) map[string]any {
	return map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"type":       "Opaque",
		"metadata": map[string]any{
			"name":      quorumAdmissionProbeName,
			"namespace": ns,
			"labels":    map[string]string{managedByLabel: managedByValue},
		},
	}
}

// probeQuorumCopyAdmission sends the dry-run create and reads the answer: nil
// only when the copy policy denied the probe by its Secret owner rule, which
// proves its name rule admits hive-quorum-*.
func (l *Launcher) probeQuorumCopyAdmission(ctx context.Context, ns string) error {
	probe, err := json.Marshal(quorumAdmissionProbeSecret(ns))
	if err != nil {
		return err
	}
	_, err = l.do(ctx, http.MethodPost, fmt.Sprintf("/api/v1/namespaces/%s/secrets?dryRun=All", ns), probe)
	fix := fmt.Sprintf("apply deploy/k8s/sandbox-job-copy-admission.yaml, bind the %s Role from %s and label the namespace hivecommons.dev/service-account=<hive's service account>", copyRoleName, copyRoleFile)
	if err == nil {
		return fmt.Errorf("a server-side dry run of a hive-quorum-* Secret was admitted in namespace %s, so the copy Role's create grants are unconstrained; %s", ns, fix)
	}
	if !deniedByPolicy(err.Error(), CopyAdmissionPolicyName) {
		return fmt.Errorf("could not confirm the admission policy %s enforces the Quorum rules in namespace %s (the dry-run probe Secret was refused by something else: %v); %s", CopyAdmissionPolicyName, ns, err, fix)
	}
	if !strings.Contains(err.Error(), quorumSecretOwnerRuleMessage) {
		return fmt.Errorf("the admission policy %s denied the probe Secret by a different rule than its Secret owner rule, so it predates the Quorum change (%v); apply the updated deploy/k8s/sandbox-job-copy-admission.yaml", CopyAdmissionPolicyName, err)
	}
	return nil
}
