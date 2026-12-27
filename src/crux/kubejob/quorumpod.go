package kubejob

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux/config"
)

// The Quorum pod (#27251, design record slice 4 in
// docs/rfc-27251-quorum-pod.md).
//
// Instead of a child process in the hive container, hive runs Quorum as its
// own long-lived Job and talks to it at the pod IP. The sequence is the copy
// transport's (#19971): a suspended Job, a per-Job Secret and an ingress-only
// NetworkPolicy that both carry an ownerReference to the Job, then a resume.
// The Secret holds a fresh bearer token and the credentials Quorum reads as
// files; the NetworkPolicy admits only hive's own pod on the Quorum port, and
// hive never writes an egress rule — the operator's egress policy for Quorum
// selects the pod by the reserved role label.
//
// The Job's name is the ownership claim. It is derived from the hive id, so
// it is the same for every manager of one spoke, and the API server admits
// only one Job per name: two hive processes cannot both create it. The
// manager annotation names the hive pod ("<name>/<uid>") that holds the
// claim, so a starting process can tell a live manager (during a surge
// rollout the old process is still serving, and deletes its Job on shutdown)
// from a stale Job a dead manager left, and waits for the one and replaces
// the other. No RBAC verb beyond the ones the kick launcher already holds:
// jobs create, get, list, delete and patch; pods get; secrets create;
// networkpolicies create.

const (
	// QuorumPodPort is the TCP port the Quorum pod serves on. It is the copy
	// bridge's port, so the shipped NetworkPolicy rule for it already exists
	// (#27251).
	QuorumPodPort = 8477

	// quorumJobPrefix names the Quorum Job: hive-quorum-<hive id>.
	quorumJobPrefix = "hive-quorum-"

	quorumContainerName = "quorum"
	quorumPortName      = "quorum"
	quorumSecretVolume  = "quorum-secrets"
	quorumSecretMount   = "/etc/quorum"
	quorumTmpVolume     = "quorum-tmp"
	// quorumTmpSizeLimit bounds the emptyDir at /tmp.
	quorumTmpSizeLimit = "1Gi"
	// quorumBundle is where the hive image installs the pinned Quorum
	// bundle (Dockerfile); it is the default meetings.quorum.binary.
	quorumBundle = "/usr/local/lib/quorum/quorum.mjs"

	// quorumRoleLabel, with the value below, marks the Quorum Job and its
	// pods. The operator's egress policy for Quorum selects pods by it.
	quorumRoleLabel = config.SandboxPodReservedLabelPrefix + "role"
	quorumRoleValue = "quorum"
	// quorumManagerAnnotation holds the hive pod that manages the Quorum
	// Job, as "<pod name>/<pod uid>": what another hive process checks
	// before taking a Job over.
	quorumManagerAnnotation = config.SandboxPodReservedLabelPrefix + "quorum-manager"

	// DefaultQuorumTakeoverTimeout bounds how long a starting hive waits
	// for a Quorum Job whose manager still looks live: the old process of a
	// surge rollout deletes its Job as it shuts down, well inside its
	// termination grace.
	DefaultQuorumTakeoverTimeout = 5 * time.Minute
	// DefaultQuorumStartTimeout bounds how long the Quorum pod may take to
	// get an IP: scheduling plus pulling the hive image, which is large.
	DefaultQuorumStartTimeout = 5 * time.Minute
	// DefaultQuorumPodGoneTimeout bounds how long hive waits for a deleted
	// Quorum Job's pods to go. Quorum holds a Discord gateway session, and
	// a second Quorum on the same bot token would receive the same
	// /hive join, so a replacement never starts before the old pod is gone.
	DefaultQuorumPodGoneTimeout = 2 * time.Minute
)

// quorumSecretEnvNames are QUORUM_* variables that carry a secret as a
// literal value, or that hive owns and sets itself. They never pass to the
// pod from hive's environment: a Job spec is readable by anyone who can read
// Jobs, so secrets reach the pod only as files in its Secret, and a
// QUORUM_*_FILE value names a file in the hive container that is not in the
// pod. The contract's tunables (QUORUM_* limits) do pass.
var quorumSecretEnvNames = map[string]bool{
	"QUORUM_TOKEN":            true,
	"QUORUM_VEXA_API_KEY":     true,
	"QUORUM_DISCORD_TOKEN":    true,
	"QUORUM_TRANSCRIBE_TOKEN": true,
	"QUORUM_TTS_TOKEN":        true,
	"QUORUM_LISTEN":           true,
}

// QuorumPodOptions is what hive passes to StartQuorumPod. The credentials
// and settings mirror quorumproc.Options: a credential left empty is left
// unset and Quorum answers platform_unavailable for it, as the child does.
type QuorumPodOptions struct {
	// ID identifies the hive across restarts (the hive id). It names the
	// Job hive-quorum-<id>, which is the ownership claim: two hive
	// processes cannot both create it. Required.
	ID string
	// Credentials, written as files into the per-Job Secret.
	VexaAPIKey      string
	DiscordToken    string
	TranscribeToken string
	TTSToken        string
	// Non-secret settings, passed as QUORUM_* env.
	VexaURL         string
	TranscribeURL   string
	TTSURL          string
	TTSVoice        string
	TranscribeModel string
	TTSModel        string
	// Resources, NodeSelector, Tolerations and RuntimeClassName are passed
	// to the pod verbatim; empty leaves the cluster defaults.
	Resources        Resources
	NodeSelector     map[string]string
	Tolerations      []Toleration
	RuntimeClassName string
	// TakeoverTimeout bounds the wait for a Quorum Job a live hive process
	// still owns; StartTimeout the wait for the pod's IP; PodGoneTimeout
	// the wait for a deleted Job's pods to go. Zero uses the defaults.
	TakeoverTimeout time.Duration
	StartTimeout    time.Duration
	PodGoneTimeout  time.Duration
	// PollInterval is how often the Job and pod status is polled. Zero
	// uses DefaultPollInterval.
	PollInterval time.Duration
	// Environ reads hive's environment for the QUORUM_* tunables that pass
	// to the pod (nil uses os.Environ).
	Environ func() []string
}

func (o QuorumPodOptions) validate() error {
	if strings.TrimSpace(o.ID) == "" {
		return errors.New("kubejob: quorum pod needs an id (the hive id) to name its Job")
	}
	if o.TakeoverTimeout < 0 || o.StartTimeout < 0 || o.PodGoneTimeout < 0 || o.PollInterval < 0 {
		return errors.New("kubejob: quorum pod timeouts must not be negative")
	}
	return nil
}

func (o QuorumPodOptions) takeoverTimeout() time.Duration {
	return quorumDurOr(o.TakeoverTimeout, DefaultQuorumTakeoverTimeout)
}

func (o QuorumPodOptions) startTimeout() time.Duration {
	return quorumDurOr(o.StartTimeout, DefaultQuorumStartTimeout)
}

func (o QuorumPodOptions) podGoneTimeout() time.Duration {
	return quorumDurOr(o.PodGoneTimeout, DefaultQuorumPodGoneTimeout)
}

func (o QuorumPodOptions) pollInterval() time.Duration {
	return quorumDurOr(o.PollInterval, DefaultPollInterval)
}

func quorumDurOr(v, def time.Duration) time.Duration {
	if v > 0 {
		return v
	}
	return def
}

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

// StartQuorumPod starts Quorum as its own pod (#27251): it replaces whatever
// Quorum Jobs it finds, creates the suspended Job hive-quorum-<id>, its
// Secret and NetworkPolicy, resumes it and waits for the pod's IP. The
// returned pod reports where Quorum answers, delivers on Exited when its Job
// ends, and stops by deleting the Job and waiting for its pod to go.
func (l *Launcher) StartQuorumPod(ctx context.Context, opts QuorumPodOptions) (*QuorumPod, error) {
	if err := opts.validate(); err != nil {
		return nil, err
	}
	ns, err := l.namespace()
	if err != nil {
		return nil, err
	}
	plan, err := l.resolveQuorumPod(ctx, ns, opts)
	if err != nil {
		return nil, err
	}
	if err := l.takeOverQuorum(ctx, ns, plan); err != nil {
		return nil, err
	}
	if err := l.createQuorumPod(ctx, ns, plan); err != nil {
		return nil, err
	}
	ip, err := l.waitQuorumPodIP(ctx, ns, plan)
	if err != nil {
		return nil, err
	}
	q := &QuorumPod{
		l:              l,
		ns:             ns,
		job:            plan.name,
		baseURL:        "http://" + net.JoinHostPort(ip, strconv.Itoa(QuorumPodPort)),
		token:          plan.token,
		interval:       opts.pollInterval(),
		podGoneTimeout: opts.podGoneTimeout(),
		exited:         make(chan error, 1),
	}
	q.startWatch(ctx)
	return q, nil
}

// QuorumPod is one running Quorum pod.
type QuorumPod struct {
	l              *Launcher
	ns, job        string
	baseURL        string
	token          string
	interval       time.Duration
	podGoneTimeout time.Duration

	watchCtx    context.Context
	watchCancel context.CancelFunc
	exited      chan error
	stopOnce    sync.Once
}

// BaseURL is where this Quorum answers: its pod's IP.
func (p *QuorumPod) BaseURL() string { return p.baseURL }

// Token is this Quorum's bearer token. A secret; never log it.
func (p *QuorumPod) Token() string { return p.token }

// JobName is the pod's Job.
func (p *QuorumPod) JobName() string { return p.job }

// Exited delivers one value when the Quorum Job ends on its own: the pod
// failed or completed, or the Job is gone.
func (p *QuorumPod) Exited() <-chan error { return p.exited }

// Stop deletes the Job, which takes its Secret and NetworkPolicy with it,
// and waits for the pod to go, so a replacement on the same Discord bot
// token never runs beside it. Safe to call more than once.
func (p *QuorumPod) Stop() {
	p.stopOnce.Do(func() {
		if p.watchCancel != nil {
			p.watchCancel()
		}
		ctx, cancel := context.WithTimeout(context.Background(), p.podGoneTimeout+requestTimeout)
		defer cancel()
		if err := p.l.delete(ctx, quorumJobPath(p.ns, p.job)); err != nil && !isNotFound(err) {
			slog.Warn("kubejob: could not delete the quorum job; the next start replaces it", "job", p.job, "err", err)
		}
		if err := p.l.waitQuorumPodsGone(ctx, p.ns, p.job, p.interval); err != nil {
			slog.Warn("kubejob: the quorum pod may still be running after its job was deleted; the next start waits for it before creating a replacement", "job", p.job, "err", err)
		}
	})
}

// startWatch polls the Job until it ends, so a pod that dies without hive's
// health checks noticing (the container exits, the Job goes Failed, someone
// deletes the Job) still reaches the supervisor.
func (p *QuorumPod) startWatch(ctx context.Context) {
	p.watchCtx, p.watchCancel = context.WithCancel(ctx)
	go func() {
		defer p.watchCancel()
		tick := time.NewTicker(p.interval)
		defer tick.Stop()
		for {
			raw, err := p.l.do(p.watchCtx, http.MethodGet, quorumJobPath(p.ns, p.job), nil)
			switch {
			case err != nil && isNotFound(err):
				p.exit(fmt.Errorf("the quorum job %s is gone", p.job))
				return
			case err != nil:
				// A transient API error does not end the pod; keep
				// watching. The health checks report an unreachable one.
			default:
				if out, ok := parseJobStatus(raw); ok {
					if out.succeeded {
						p.exit(errors.New("the quorum pod exited"))
					} else {
						p.exit(fmt.Errorf("the quorum pod failed: %s", out.reason))
					}
					return
				}
			}
			select {
			case <-p.watchCtx.Done():
				return
			case <-tick.C:
			}
		}
	}()
}

func (p *QuorumPod) exit(err error) {
	select {
	case p.exited <- err:
	default:
	}
}

// quorumJob is one Job the takeover found.
type quorumJob struct {
	name    string
	manager string
}

// takeOverQuorum makes this hive process the only manager of the Quorum pod:
// it removes every Quorum Job it finds — its own earlier one, whose Secret
// token it cannot read back, and any a dead manager left, which includes a
// Job left suspended by a crash between create and resume — and waits for
// their pods to go before a new Job may share the Discord bot token. A Job
// whose manager still looks live is waited for, not deleted: during a surge
// rollout the old hive process is still serving, and it deletes its Job on
// shutdown. If it has not gone by TakeoverTimeout the start defers with an
// error and the supervisor retries (#27251).
func (l *Launcher) takeOverQuorum(ctx context.Context, ns string, plan *quorumPodPlan) error {
	jobs, err := l.listQuorumJobs(ctx, ns)
	if err != nil {
		return err
	}
	interval := plan.opts.pollInterval()
	var removed []string
	remove := func(name string) error {
		if err := l.delete(ctx, quorumJobPath(ns, name)); err != nil && !isNotFound(err) {
			return fmt.Errorf("kubejob: deleting the stale quorum job %s: %w", name, err)
		}
		removed = append(removed, name)
		return nil
	}
	for _, job := range jobs {
		switch {
		case job.manager == plan.manager:
			// Ours from an earlier start of this process: the token went
			// with the old Secret, so it is replaced, not adopted.
			if err := remove(job.name); err != nil {
				return err
			}
		case l.quorumManagerGone(ctx, ns, job.manager):
			if err := remove(job.name); err != nil {
				return err
			}
		default:
			// A live manager owns it. Wait for the Job to go, bounded by
			// TakeoverTimeout; the poll runs on the caller's ctx so a
			// shutdown ends it at once.
			tctx, cancel := context.WithTimeout(ctx, plan.opts.takeoverTimeout())
			var gone bool
			err := pollEvery(tctx, interval, func() (bool, error) {
				var err error
				gone, err = l.quorumJobGone(ctx, ns, job.name)
				return gone, err
			})
			cancel()
			switch {
			case gone:
				// The old manager deleted its Job as it shut down.
			case errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil:
				// Still there. Its manager may have died since the check;
				// only a Job nobody live owns is taken by force.
				if l.quorumManagerGone(ctx, ns, job.manager) {
					if err := remove(job.name); err != nil {
						return err
					}
				} else {
					return fmt.Errorf("kubejob: another hive process (%s) still owns the quorum job %s; deferring", job.manager, job.name)
				}
			case ctx.Err() != nil:
				return ctx.Err()
			default:
				return err
			}
		}
	}
	for _, name := range removed {
		if err := l.waitQuorumPodsGone(ctx, ns, name, interval); err != nil {
			return err
		}
	}
	return nil
}

// listQuorumJobs lists hive-managed Jobs that belong to the Quorum pod:
// every Job named hive-quorum-* — the name is the claim, so any manager's
// Job matches — or carrying the quorum role label.
func (l *Launcher) listQuorumJobs(ctx context.Context, ns string) ([]quorumJob, error) {
	selector := url.QueryEscape(fmt.Sprintf(labelSelectorFmt, managedByLabel, managedByValue))
	raw, err := l.do(ctx, http.MethodGet, fmt.Sprintf("/apis/batch/v1/namespaces/%s/jobs?labelSelector=%s", ns, selector), nil)
	if err != nil {
		return nil, fmt.Errorf("kubejob: listing quorum jobs: %w", err)
	}
	var list jobList
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("kubejob: decoding the quorum job list: %w", err)
	}
	var out []quorumJob
	for _, item := range list.Items {
		// The selector already asked for this; check again so a server that
		// ignored it can never get a foreign Job deleted.
		if item.Metadata.Name == "" || item.Metadata.Labels[managedByLabel] != managedByValue {
			continue
		}
		if !strings.HasPrefix(item.Metadata.Name, quorumJobPrefix) && item.Metadata.Labels[quorumRoleLabel] != quorumRoleValue {
			continue
		}
		out = append(out, quorumJob{name: item.Metadata.Name, manager: item.Metadata.Annotations[quorumManagerAnnotation]})
	}
	return out, nil
}

// quorumJobGone reports whether the Job no longer exists.
func (l *Launcher) quorumJobGone(ctx context.Context, ns, name string) (bool, error) {
	if _, err := l.do(ctx, http.MethodGet, quorumJobPath(ns, name), nil); err != nil {
		if isNotFound(err) {
			return true, nil
		}
		return false, err
	}
	return false, nil
}

// quorumManagerGone reports whether the hive pod named by a Quorum Job's
// manager annotation is gone, so its Job is stale and can be replaced. A
// manager annotation that names no pod, a pod that no longer exists, and a
// pod whose uid differs (the name was reused) all mean gone; a terminating
// pod does not — it deletes its Job as it shuts down. An answer that cannot
// be read counts as live: the caller waits rather than deleting a Job a
// live process may still manage.
func (l *Launcher) quorumManagerGone(ctx context.Context, ns, manager string) bool {
	name, uid, ok := strings.Cut(manager, "/")
	if !ok || name == "" || uid == "" {
		return true // a Job from an older hive: nothing to ask
	}
	raw, err := l.do(ctx, http.MethodGet, fmt.Sprintf("/api/v1/namespaces/%s/pods/%s", ns, name), nil)
	if err != nil {
		return isNotFound(err)
	}
	var pod struct {
		Metadata struct {
			UID string `json:"uid"`
		} `json:"metadata"`
	}
	if json.Unmarshal(raw, &pod) != nil {
		return false
	}
	return pod.Metadata.UID != uid
}

// createQuorumPod creates the suspended Job, then its Secret and
// NetworkPolicy, each owned by the Job so the garbage collector removes them
// with it even after a hive restart or crash, then resumes it: the copy
// transport's sequence (#19971). A failure deletes the Job on a fresh
// context, taking whatever was already created with it. A create that finds
// the Job already there defers: the name is the claim, and another hive
// process won it.
func (l *Launcher) createQuorumPod(ctx context.Context, ns string, plan *quorumPodPlan) error {
	body, err := json.Marshal(plan.manifest(ns))
	if err != nil {
		return err
	}
	jobsPath := fmt.Sprintf("/apis/batch/v1/namespaces/%s/jobs", ns)
	fail := func(err error) error {
		dctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
		defer cancel()
		if derr := l.delete(dctx, quorumJobPath(ns, plan.name)); derr != nil && !isNotFound(derr) {
			slog.Warn("kubejob: could not delete the suspended quorum job after a failed create; the next start replaces it", "job", plan.name, "err", derr)
		}
		return err
	}
	created, err := l.do(ctx, http.MethodPost, jobsPath, body)
	if err != nil {
		if strings.Contains(err.Error(), "HTTP 409") {
			return l.deferToQuorumOwner(ctx, ns, plan)
		}
		return fail(fmt.Errorf("kubejob: creating the quorum job %s: %w", plan.name, err))
	}
	uid := jobUID(created)
	if uid == "" {
		return fail(fmt.Errorf("kubejob: quorum job %s: the API server returned no uid, so its Secret and NetworkPolicy cannot be owned by it", plan.name))
	}
	secretBody := plan.secret(ns)
	ownedBy(secretBody, plan.name, uid)
	secret, err := json.Marshal(secretBody)
	if err != nil {
		return fail(err)
	}
	secretsPath := fmt.Sprintf("/api/v1/namespaces/%s/secrets", ns)
	if _, err := l.do(ctx, http.MethodPost, secretsPath, secret); err != nil {
		return fail(fmt.Errorf("kubejob: creating the Secret for the quorum job %s (bind the %s Role from %s): %w", plan.name, copyRoleName, copyRoleFile, err))
	}
	policyBody := plan.policy(ns)
	ownedBy(policyBody, plan.name, uid)
	policy, err := json.Marshal(policyBody)
	if err != nil {
		return fail(err)
	}
	policiesPath := fmt.Sprintf("/apis/networking.k8s.io/v1/namespaces/%s/networkpolicies", ns)
	if _, err := l.do(ctx, http.MethodPost, policiesPath, policy); err != nil {
		return fail(fmt.Errorf("kubejob: creating the NetworkPolicy for the quorum job %s: %w", plan.name, err))
	}
	resume, _ := json.Marshal(map[string]any{"spec": map[string]any{"suspend": false}})
	if err := l.patch(ctx, quorumJobPath(ns, plan.name), resume); err != nil {
		return fail(fmt.Errorf("kubejob: resuming the quorum job %s (needs the patch verb on jobs; bind the %s Role from %s): %w", plan.name, copyRoleName, copyRoleFile, err))
	}
	return nil
}

// deferToQuorumOwner explains a create that found the Job already there.
// This process defers — its supervisor retries, and the next start waits for
// the owner — so two managers never delete-and-create against each other.
func (l *Launcher) deferToQuorumOwner(ctx context.Context, ns string, plan *quorumPodPlan) error {
	owner := ""
	if raw, err := l.do(ctx, http.MethodGet, quorumJobPath(ns, plan.name), nil); err == nil {
		var job struct {
			Metadata struct {
				Annotations map[string]string `json:"annotations"`
			} `json:"metadata"`
		}
		if json.Unmarshal(raw, &job) == nil {
			owner = job.Metadata.Annotations[quorumManagerAnnotation]
		}
	}
	if owner == "" {
		owner = "an unknown hive process"
	}
	return fmt.Errorf("kubejob: the quorum job %s is already owned by %s; deferring", plan.name, owner)
}

// waitQuorumPodIP waits for the pod's IP, bounded by StartTimeout.
func (l *Launcher) waitQuorumPodIP(ctx context.Context, ns string, plan *quorumPodPlan) (string, error) {
	tctx, cancel := context.WithTimeout(ctx, plan.opts.startTimeout())
	defer cancel()
	var ip string
	var lastErr error
	err := pollEvery(tctx, plan.opts.pollInterval(), func() (bool, error) {
		got, err := l.podIP(ctx, ns, plan.name)
		if err != nil {
			// A transient read does not end the wait; the deadline does.
			lastErr = err
			return false, nil
		}
		ip = got
		return got != "", nil
	})
	if err != nil {
		if lastErr != nil {
			return "", fmt.Errorf("kubejob: the quorum pod %s did not get an IP within %s: %w (last error: %v)", plan.name, plan.opts.startTimeout(), err, lastErr)
		}
		return "", fmt.Errorf("kubejob: the quorum pod %s did not get an IP within %s: %w", plan.name, plan.opts.startTimeout(), err)
	}
	return ip, nil
}

// waitQuorumPodsGone waits until no pod of the Job remains, bounded by ctx.
// Quorum holds a Discord gateway session, and a second Quorum on the same
// bot token would receive the same /hive join, so a replacement never starts
// before the old pod is gone (#27251).
func (l *Launcher) waitQuorumPodsGone(ctx context.Context, ns, job string, interval time.Duration) error {
	err := pollEvery(ctx, interval, func() (bool, error) {
		raw, err := l.do(ctx, http.MethodGet, fmt.Sprintf("/api/v1/namespaces/%s/pods?labelSelector=%s", ns, fmt.Sprintf(labelSelectorFmt, jobLabelKey, job)), nil)
		if err != nil {
			return false, err
		}
		var list struct {
			Items []struct {
				Metadata struct {
					Name string `json:"name"`
				} `json:"metadata"`
			} `json:"items"`
		}
		if err := json.Unmarshal(raw, &list); err != nil {
			return false, err
		}
		return len(list.Items) == 0, nil
	})
	if err != nil {
		return fmt.Errorf("kubejob: waiting for the pods of the quorum job %s to go: %w", job, err)
	}
	return nil
}

// isNotFound reports whether err is an API 404.
func isNotFound(err error) bool {
	return err != nil && strings.Contains(err.Error(), "HTTP 404")
}

// quorumJobPath is the API path of one Job.
func quorumJobPath(ns, name string) string {
	return fmt.Sprintf("/apis/batch/v1/namespaces/%s/jobs/%s", ns, name)
}

// pollEvery calls step every interval until it reports done, fails, or ctx
// ends; a step error is returned at once, an ended ctx as ctx.Err().
func pollEvery(ctx context.Context, interval time.Duration, step func() (bool, error)) error {
	if interval <= 0 {
		interval = time.Second
	}
	for {
		done, err := step()
		if err != nil {
			return err
		}
		if done {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}
