package kubejob

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// The Quorum pod's plan and manifests (#27251, design record slice 4 in
// docs/rfc-27251-quorum-pod.md): the resolved start (quorumPodPlan) and the
// suspended Job, per-Job Secret, container environment and ingress-only
// NetworkPolicy it renders. The lifecycle that takes the claim over, creates
// and resumes them, watches the Job and stops the pod is in quorumpod.go.

// quorumPodPlan is one resolved Quorum pod start.
type quorumPodPlan struct {
	name       string
	image      *relayPlan
	hiveLabels map[string]string
	manager    string // "<pod name>/<pod uid>" of this hive process
	token      string
	opts       QuorumPodOptions
}

// resolveQuorumPod builds the plan: the Job name from the hive id, hive's
// own image by digest, hive's own pod labels for the ingress policy, this
// process's manager identity and a fresh bearer token.
func (l *Launcher) resolveQuorumPod(ctx context.Context, ns string, opts QuorumPodOptions) (*quorumPodPlan, error) {
	id := sanitizeLabel(strings.TrimSpace(opts.ID))
	if id == "" {
		return nil, errors.New("kubejob: quorum pod needs an id (the hive id) to name its Job")
	}
	if room := jobNameMax - len(quorumJobPrefix); len(id) > room {
		id = strings.TrimRight(id[:room], "-")
	}
	// The Quorum pod runs the pinned bundle (quorumBundle) from the hive
	// image. A configured relay_image may be the small relay-only image,
	// which does not carry the bundle, so only hive's own image may supply
	// the pod; RelayImageNone is refused below, after the plan resolves.
	if custom := strings.TrimSpace(l.Options.RelayImage); custom != "" && custom != RelayImageHive && custom != RelayImageNone {
		return nil, fmt.Errorf("kubejob: quorum pod runs Quorum from the hive image, so relay_image cannot be the custom image %q; leave relay_image unset or set it to %q", custom, RelayImageHive)
	}
	image, err := l.resolveHiveImagePlan(ctx, ns)
	if err != nil {
		return nil, err
	}
	if image == nil {
		return nil, fmt.Errorf("kubejob: quorum pod runs Quorum from the hive image, so relay_image cannot be %q", RelayImageNone)
	}
	pod, err := l.selfPod(ctx, ns)
	if err != nil {
		return nil, fmt.Errorf("kubejob: quorum pod reads hive's own pod for its image, labels and identity: %w", err)
	}
	if len(pod.Metadata.Labels) == 0 {
		return nil, errors.New("kubejob: quorum pod needs hive's own pod to carry labels the NetworkPolicy can admit; it has none")
	}
	// The copy transport's rule (copy.go): a Quorum pod that names no
	// runtime class would run outside a sandboxed runtime hive's own pod is
	// under, with nothing saying so.
	if hiveClass := strings.TrimSpace(pod.Spec.RuntimeClassName); hiveClass != "" && strings.TrimSpace(opts.RuntimeClassName) == "" {
		return nil, fmt.Errorf("kubejob: quorum pod is refused because hive's own pod runs under runtimeClassName %q and runtime_class_name is empty; the Quorum pod would run outside that runtime. Set runtime_class_name, for example to %q", hiveClass, hiveClass)
	}
	name, err := l.podName()
	if err != nil {
		return nil, fmt.Errorf("kubejob: quorum pod cannot name its manager: %w", err)
	}
	raw := make([]byte, bridgeTokenLen)
	if _, err := rand.Read(raw); err != nil {
		return nil, fmt.Errorf("kubejob: generating the quorum pod token: %w", err)
	}
	return &quorumPodPlan{
		name:       quorumJobPrefix + id,
		image:      image,
		hiveLabels: pod.Metadata.Labels,
		manager:    name + "/" + pod.Metadata.UID,
		token:      hex.EncodeToString(raw),
		opts:       opts,
	}, nil
}

// manifest renders the suspended Quorum Job. It is built apart from
// jobManifest on purpose: a kick Job always carries a deadline and a TTL,
// either of which would end a Quorum that must run until hive stops it
// (#27251, "The Quorum Job").
func (p *quorumPodPlan) manifest(ns string) map[string]any {
	labels := map[string]string{
		managedByLabel:  managedByValue,
		jobLabel:        p.name,
		quorumRoleLabel: quorumRoleValue,
	}
	container := map[string]any{
		"name":            quorumContainerName,
		"image":           p.image.image,
		"imagePullPolicy": pullIfNotPresent,
		"command":         []string{"node", quorumBundle, "serve"},
		"workingDir":      "/tmp",
		"env":             p.env(),
		"ports":           []map[string]any{{"name": quorumPortName, "containerPort": QuorumPodPort, "protocol": "TCP"}},
		"volumeMounts": []map[string]any{
			{"name": quorumSecretVolume, "mountPath": quorumSecretMount, "readOnly": true},
			{"name": quorumTmpVolume, "mountPath": "/tmp"},
		},
		// The relay init container's security context: non-root, read-only
		// root filesystem, every capability dropped, no privilege
		// escalation, RuntimeDefault seccomp. The uid is set except where
		// the platform assigns one (OpenShift).
		"securityContext": p.containerSecurityContext(),
	}
	if len(p.opts.Resources.Limits) > 0 || len(p.opts.Resources.Requests) > 0 {
		container["resources"] = p.opts.Resources
	}
	podSpec := map[string]any{
		// Hive's supervisor is the only thing that restarts Quorum.
		"restartPolicy": restartNever,
		"containers":    []map[string]any{container},
		"volumes": []map[string]any{
			{"name": quorumSecretVolume, "secret": map[string]any{"secretName": p.name, "defaultMode": 0o444}},
			{"name": quorumTmpVolume, "emptyDir": map[string]any{"sizeLimit": quorumTmpSizeLimit}},
		},
		// Nothing in the Quorum pod calls the Kubernetes API.
		"automountServiceAccountToken": false,
		"securityContext":              map[string]any{"seccompProfile": map[string]string{"type": "RuntimeDefault"}},
	}
	if len(p.image.pullSecrets) > 0 {
		podSpec["imagePullSecrets"] = p.image.pullSecrets
	}
	if len(p.opts.NodeSelector) > 0 {
		podSpec["nodeSelector"] = p.opts.NodeSelector
	}
	if len(p.opts.Tolerations) > 0 {
		podSpec["tolerations"] = p.opts.Tolerations
	}
	if rc := strings.TrimSpace(p.opts.RuntimeClassName); rc != "" {
		podSpec["runtimeClassName"] = rc
	}
	return map[string]any{
		"apiVersion": "batch/v1",
		"kind":       "Job",
		"metadata": map[string]any{
			"name":        p.name,
			"namespace":   ns,
			"labels":      labels,
			"annotations": map[string]string{quorumManagerAnnotation: p.manager},
		},
		"spec": map[string]any{
			// One attempt: the supervisor, not the Job controller, restarts
			// Quorum, with its own backoff.
			"backoffLimit": 0,
			// Created suspended: the Secret and NetworkPolicy carry an
			// ownerReference to this Job, which needs its UID. No pod runs
			// before the policy does. Resumed once they exist.
			"suspend": true,
			// No activeDeadlineSeconds (it would end Quorum about an hour
			// after it started) and no ttlSecondsAfterFinished (hive
			// replaces the Job itself, on failure and at boot).
			"template": map[string]any{
				"metadata": map[string]any{"labels": labels},
				"spec":     podSpec,
			},
		},
	}
}

// containerSecurityContext is the relay init container's, which passes
// OpenShift's restricted SCC and the "restricted" Pod Security Standard.
func (p *quorumPodPlan) containerSecurityContext() map[string]any {
	sc := map[string]any{
		"allowPrivilegeEscalation": false,
		"capabilities":             map[string]any{"drop": []string{"ALL"}},
		"seccompProfile":           map[string]string{"type": "RuntimeDefault"},
		"runAsNonRoot":             true,
		"readOnlyRootFilesystem":   true,
	}
	if p.image.runAsUser != nil {
		sc["runAsUser"] = *p.image.runAsUser
	}
	return sc
}

// env builds the Quorum container's environment: the QUORUM_* tunables an
// operator set on hive, then hive's own settings, which win. Values that
// name files in the hive container or carry a secret as a literal never
// pass (see quorumSecretEnvNames).
func (p *quorumPodPlan) env() []map[string]string {
	env := map[string]string{}
	environ := os.Environ
	if p.opts.Environ != nil {
		environ = p.opts.Environ
	}
	for _, kv := range environ() {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || v == "" {
			continue
		}
		if k == "TZ" {
			env[k] = v
			continue
		}
		if strings.HasPrefix(k, "QUORUM_") && !strings.HasSuffix(k, "_FILE") && !quorumSecretEnvNames[k] {
			env[k] = v
		}
	}
	// CA paths and HOME name files that are not in the pod, and a proxy on
	// hive's loopback is unreachable from it, so none of those pass; the
	// operator sets Quorum's proxy explicitly (#27251, "Environment").
	env["QUORUM_LISTEN"] = "0.0.0.0:" + strconv.Itoa(QuorumPodPort)
	env["QUORUM_TOKEN_FILE"] = quorumSecretMount + "/" + bridgeTokenKey
	// Hive posts its own notice (meetings.consent_text), so Quorum's default
	// join notice (v0.8.0 and later) stays off whatever hive's environment
	// says: one notice, configured in one place (#27499).
	env["QUORUM_JOIN_NOTICE"] = "off"
	set := func(k, v string) {
		if v != "" {
			env[k] = v
		}
	}
	if p.opts.VexaAPIKey != "" {
		env["QUORUM_VEXA_API_KEY_FILE"] = quorumSecretMount + "/vexa_api_key"
	}
	if p.opts.DiscordToken != "" {
		env["QUORUM_DISCORD_TOKEN_FILE"] = quorumSecretMount + "/discord_token"
	}
	if p.opts.TranscribeToken != "" {
		env["QUORUM_TRANSCRIBE_TOKEN_FILE"] = quorumSecretMount + "/transcribe_token"
	}
	if p.opts.TTSToken != "" {
		env["QUORUM_TTS_TOKEN_FILE"] = quorumSecretMount + "/tts_token"
	}
	set("QUORUM_VEXA_URL", p.opts.VexaURL)
	set("QUORUM_TRANSCRIBE_URL", p.opts.TranscribeURL)
	set("QUORUM_TTS_URL", p.opts.TTSURL)
	set("QUORUM_TTS_VOICE", p.opts.TTSVoice)
	set("QUORUM_TRANSCRIBE_MODEL", p.opts.TranscribeModel)
	set("QUORUM_TTS_MODEL", p.opts.TTSModel)
	out := make([]map[string]string, 0, len(env))
	for _, k := range sortedKeys(env) {
		out = append(out, map[string]string{"name": k, "value": env[k]})
	}
	return out
}

// secret is the per-Job Secret: the bearer token and the credentials Quorum
// reads as files. Owned by the Job, so it goes with it and hive never needs
// a delete verb on Secrets.
func (p *quorumPodPlan) secret(ns string) map[string]any {
	data := map[string]string{bridgeTokenKey: p.token}
	if p.opts.VexaAPIKey != "" {
		data["vexa_api_key"] = p.opts.VexaAPIKey
	}
	if p.opts.DiscordToken != "" {
		data["discord_token"] = p.opts.DiscordToken
	}
	if p.opts.TranscribeToken != "" {
		data["transcribe_token"] = p.opts.TranscribeToken
	}
	if p.opts.TTSToken != "" {
		data["tts_token"] = p.opts.TTSToken
	}
	return map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"type":       "Opaque",
		"metadata": map[string]any{
			"name":      p.name,
			"namespace": ns,
			"labels":    map[string]string{managedByLabel: managedByValue, jobLabel: p.name},
		},
		"stringData": data,
	}
}

// policy is the ingress-only NetworkPolicy: only hive's own pod may reach
// the Quorum port. Hive never writes an egress rule for the Quorum pod; the
// operator's egress policy selects it by the role label (#27251).
func (p *quorumPodPlan) policy(ns string) map[string]any {
	return map[string]any{
		"apiVersion": "networking.k8s.io/v1",
		"kind":       "NetworkPolicy",
		"metadata": map[string]any{
			"name":      p.name,
			"namespace": ns,
			"labels":    map[string]string{managedByLabel: managedByValue, jobLabel: p.name},
		},
		"spec": map[string]any{
			"podSelector": map[string]any{"matchLabels": map[string]string{jobLabel: p.name}},
			"policyTypes": []string{"Ingress"},
			"ingress": []map[string]any{{
				"from":  []map[string]any{{"podSelector": map[string]any{"matchLabels": p.hiveLabels}}},
				"ports": []map[string]any{{"protocol": "TCP", "port": QuorumPodPort}},
			}},
		},
	}
}
