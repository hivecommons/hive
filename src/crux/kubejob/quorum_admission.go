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
// operator's egress policy for Quorum trusts that role label. The follow-ups
// the review of the admission slice recorded before the mode is enabled
// anywhere pin it further: the image the namespace annotation names (hive's
// own, so the pinned command cannot run another image's bundle), the
// hardened security context, and the fixed QUORUM_* environment names. A
// copy of either policy from before a rule denies hive-quorum-* objects
// outright, or by another rule's message.
//
// So before the Quorum pod creates anything, hive asks the API server for a
// server-side dry run per rule, and each must be denied by the rule it
// breaks, not only by the policy's name: a probe built like the copy
// transport's (#19971) would pass against an outdated policy, which denies a
// rule-breaking hive-quorum-* object with the same name-rule message as a
// live one, and the failure would surface only at the real create — or never,
// for a rule the real create satisfies, which is why every rule has its own
// probe. The Jobs probes are the real Quorum Job with one rule broken at a
// time; the copy probe is a labelled hive-quorum-* Secret with no owner, and
// must be denied by the Secret owner rule. A pass on the command probe
// therefore also proves the namespace admits the Job the real create sends.
// Unlike the kick check, there is no warn mode: the design record's rule is
// "never fall back", so a failed probe leaves meetings unavailable and the
// log says why.

const (
	// quorumAdmissionProbeName names the probe Jobs and Secret. It carries
	// the hive-quorum- prefix so the name rules admit it, and it is never a
	// claim name: claims are hive-quorum-<hive id>, and no hive is named
	// "admission-probe".
	quorumAdmissionProbeName = "hive-quorum-admission-probe"
	// quorumAdmissionProbeImage is the image the image-rule probe runs: no
	// operator lists it, so a policy without the rule refuses it by the
	// general images rule instead of the Quorum one.
	quorumAdmissionProbeImage = "hive-quorum-admission-probe-image"
	// quorumAdmissionProbeEnv is the environment name the env-rule probe
	// sets: it is no Quorum setting, so only the fixed-name list refuses it.
	quorumAdmissionProbeEnv = "QUORUM_ADMISSION_PROBE"
	// quorumCommandRuleMessage is the fragment of the Jobs policy's
	// pinned-command denial (sandbox-job-admission.yaml) the probe requires,
	// so a pass proves that rule exists and not only the policy's name.
	quorumCommandRuleMessage = "a Quorum Job may run only the pinned command"
	// quorumImageRuleMessage is the fragment of the Jobs policy's pinned
	// image denial the image probe requires in the same way.
	quorumImageRuleMessage = "a Quorum Job may run only the images in the namespace annotation hivecommons.dev/sandbox-job-quorum-image"
	// quorumSecurityContextRuleMessage is the fragment of the Jobs policy's
	// hardened-security-context denial the context probe requires.
	quorumSecurityContextRuleMessage = "a Quorum Job must carry the hardened security context"
	// quorumEnvRuleMessage is the fragment of the Jobs policy's fixed
	// environment-names denial the env probe requires.
	quorumEnvRuleMessage = "a Quorum Job may set only the QUORUM_* names hive passes"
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

// quorumJobRuleProbes are the Jobs-policy probes: each is the manifest this
// plan would create — under the probe's name, with its Secret volume renamed
// with it — with one Quorum rule broken, and each must be denied by that
// rule's own message, so a pass proves every rule exists and not only the
// policy's name. A policy from before a rule denies its probe by another
// rule's message or admits it, and the Quorum pod is refused.
var quorumJobRuleProbes = []struct {
	name     string
	edit     func(container map[string]any) // breaks the rule on the one container
	required string                         // denial fragment that proves the rule
}{
	{"pinned-command rule", func(c map[string]any) {
		c["command"] = []string{"node", quorumBundle, "admission-probe"}
	}, quorumCommandRuleMessage},
	{"pinned-image rule", func(c map[string]any) {
		c["image"] = quorumAdmissionProbeImage
	}, quorumImageRuleMessage},
	{"hardened-security-context rule", func(c map[string]any) {
		delete(c, "securityContext")
	}, quorumSecurityContextRuleMessage},
	{"fixed-environment-names rule", func(c map[string]any) {
		c["env"] = append(c["env"].([]map[string]string), map[string]string{"name": quorumAdmissionProbeEnv, "value": "1"})
	}, quorumEnvRuleMessage},
}

// quorumAdmissionProbeJob is the Job a Jobs-policy probe sends: the manifest
// this plan would create, under the probe's name, with the probe's edit
// applied to its one container (its Secret volume follows the rename, as the
// real Job's names the real Job). Everything else is what the real create
// sends, so a denial by any rule other than the one the probe breaks names a
// setting the real create would fail on too.
func quorumAdmissionProbeJob(ns string, plan *quorumPodPlan, edit func(container map[string]any)) map[string]any {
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
	// a live policy would deny the probe by that rule, not the broken one.
	for _, v := range podSpec["volumes"].([]map[string]any) {
		if secret, ok := v["secret"].(map[string]any); ok {
			secret["secretName"] = quorumAdmissionProbeName
		}
	}
	containers := podSpec["containers"].([]map[string]any)
	edit(containers[0])
	return probe
}

// probeQuorumJobAdmission sends one dry-run create per Quorum rule and reads
// the answers: nil only when the Jobs policy denied each probe by the rule it
// breaks.
func (l *Launcher) probeQuorumJobAdmission(ctx context.Context, ns string, plan *quorumPodPlan) error {
	fix := fmt.Sprintf("annotate namespace %s with what its Jobs may use and apply deploy/k8s/sandbox-job-admission.yaml (its header has the commands)", ns)
	for _, rule := range quorumJobRuleProbes {
		probe, err := json.Marshal(quorumAdmissionProbeJob(ns, plan, rule.edit))
		if err != nil {
			return err
		}
		_, err = l.do(ctx, http.MethodPost, fmt.Sprintf("/apis/batch/v1/namespaces/%s/jobs?dryRun=All", ns), probe)
		if err == nil {
			return fmt.Errorf("a server-side dry run of a hive-quorum-* Job that breaks the %s was admitted in namespace %s, so nothing limits the pods hive's service account can start; %s", rule.name, ns, fix)
		}
		if !deniedByPolicy(err.Error(), JobAdmissionPolicyName) {
			return fmt.Errorf("could not confirm the admission policy %s enforces the Quorum rules in namespace %s (the dry-run probe Job was refused by something else: %v); %s", JobAdmissionPolicyName, ns, err, fix)
		}
		if !strings.Contains(err.Error(), rule.required) {
			return fmt.Errorf("the admission policy %s denied the probe Job by a different rule than the %s, so it predates the Quorum change or the namespace refuses the Job the Quorum pod sends (%v); apply the updated deploy/k8s/sandbox-job-admission.yaml and check the namespace annotations", JobAdmissionPolicyName, rule.name, err)
		}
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
