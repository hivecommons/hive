package kubejob

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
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
	quorumSecretMount   = "/etc/quorum" // #nosec G101 -- mount path of the Secret volume, not a credential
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

// quorumPodEnvNames are the QUORUM_* settings that pass to the pod from
// hive's environment: the ones the pinned Quorum (src/Dockerfile's
// QUORUM_VERSION) reads. It is a list of what may pass, because a Job spec is
// readable by anyone who can read Jobs: a secret, or a setting not yet
// reviewed, stays out. No *_FILE name belongs here (it names a file in the
// hive container), nor QUORUM_LISTEN or QUORUM_JOIN_NOTICE, which hive sets
// itself. QUORUM_EGRESS_PROXY stays out too: a proxy URL can carry
// credentials.
var quorumPodEnvNames = []string{
	"QUORUM_BARGE_IN", "QUORUM_CHAT_CONFIRM_POLL_MS", "QUORUM_CHAT_CONFIRM_TIMEOUT_MS", "QUORUM_CHAT_MAX_CHARS",
	"QUORUM_COMPANION_CONNECTED_MS", "QUORUM_COMPANION_EARLY_MS", "QUORUM_COMPANION_MAX_CHUNK_BYTES",
	"QUORUM_COMPANION_MAX_SEGMENT_S", "QUORUM_COMPANION_MIN_SPEECH_MS", "QUORUM_COMPANION_OUTBOX_MAX",
	"QUORUM_COMPANION_SILENCE_MS", "QUORUM_COMPANION_TEXT_SEGMENTS", "QUORUM_COMPANION_TONE_TTL_MS",
	"QUORUM_COMPANION_VAD_THRESHOLD", "QUORUM_DISCORD_AUDIO_WATCHDOG_S", "QUORUM_DISCORD_COMMANDS",
	"QUORUM_DISCORD_COMMAND_NAME", "QUORUM_DISCORD_GATEWAY_GRACE_S", "QUORUM_DISCORD_JOIN_TIMEOUT_S",
	"QUORUM_DISCORD_MAX_SEGMENT_S", "QUORUM_DISCORD_MIN_SEGMENT_MS", "QUORUM_DISCORD_REQUEST_TTL_S",
	"QUORUM_DISCORD_SILENCE_MS", "QUORUM_DISCORD_VAD_THRESHOLD", "QUORUM_ECHO_WINDOW_S",
	"QUORUM_LEAVE_DRAIN_TIMEOUT_MS", "QUORUM_LOBBY_TIMEOUT_S", "QUORUM_LOG_LEVEL", "QUORUM_MAX_BODY_BYTES",
	"QUORUM_MAX_MEETINGS", "QUORUM_MEETING_RETENTION_S", "QUORUM_METRICS_WATCH_S", "QUORUM_NOISE_FLOOR_RATIO",
	"QUORUM_NOISE_HANGOVER_MS", "QUORUM_NOISE_HIGHPASS_HZ", "QUORUM_NOISE_STATS_INTERVAL_S", "QUORUM_NOISE_SUPPRESSION",
	"QUORUM_NOISE_THRESHOLD", "QUORUM_SAY_CONFIRM_TIMEOUT_MS", "QUORUM_SAY_MAX_CHARS", "QUORUM_SAY_POLL_MS",
	"QUORUM_SAY_PREWARM_MAX_LINES", "QUORUM_SCHEDULE_MAX_PENDING", "QUORUM_SSE_HEARTBEAT_S",
	"QUORUM_TRANSCRIBE_BACKOFF_BASE_MS", "QUORUM_TRANSCRIBE_BACKOFF_MAX_MS", "QUORUM_TRANSCRIBE_HOTWORDS",
	"QUORUM_TRANSCRIBE_LANGUAGE", "QUORUM_TRANSCRIBE_MAX_ATTEMPTS", "QUORUM_TRANSCRIBE_MODEL",
	"QUORUM_TRANSCRIBE_TIMEOUT_MS", "QUORUM_TRANSCRIBE_URL", "QUORUM_TRANSCRIPT_BUFFER", "QUORUM_TTS_CACHE_MAX_BYTES",
	"QUORUM_TTS_MODEL", "QUORUM_TTS_TIMEOUT_MS", "QUORUM_TTS_URL", "QUORUM_TTS_VOICE", "QUORUM_VEXA_RESYNC_RETRY_MS",
	"QUORUM_VEXA_TIMEOUT_MS", "QUORUM_VEXA_URL", "QUORUM_VEXA_VOICE", "QUORUM_VEXA_WS_BACKOFF_MAX_MS",
	"QUORUM_VEXA_WS_BACKOFF_MIN_MS", "QUORUM_ZOOM_HOSTED_DOMAINS",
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
	// to the pod verbatim; empty leaves the cluster defaults, except that
	// empty Resources gets hive's (see quorumPodPlan.resources).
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
	// Before anything is created, both admission policies must carry the
	// Quorum rules and admit the Job this plan sends (#27251, slice 3); a
	// copy from before the change denies hive-quorum-* objects outright.
	if err := l.verifyQuorumAdmission(ctx, ns, plan); err != nil {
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
		// The Job is resumed by now, and no instance is returned, so nothing
		// would call Stop: a pod holding the Discord bot token would run
		// until a later start replaced it, which never happens if hive is
		// scaled down or the mode is turned off. Delete it on a fresh
		// context, as createQuorumPod's fail does; the next start's takeover
		// waits out its pod before creating a replacement.
		dctx, cancel := context.WithTimeout(context.Background(), plan.opts.podGoneTimeout()+requestTimeout)
		defer cancel()
		if derr := l.delete(dctx, quorumJobPath(ns, plan.name)); derr != nil && !isNotFound(derr) {
			slog.Warn("kubejob: could not delete the quorum job whose pod never got an IP; the next start replaces it", "job", plan.name, "err", derr)
		}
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
	gctx, cancel := context.WithTimeout(ctx, plan.opts.podGoneTimeout())
	defer cancel()
	for _, name := range removed {
		if err := l.waitQuorumPodsGone(gctx, ns, name, interval); err != nil {
			return err
		}
	}
	if !slices.Contains(removed, plan.name) {
		gone, err := l.quorumJobGone(ctx, ns, plan.name)
		if err != nil {
			return err
		}
		if gone {
			// No Job holds the name, but a delete propagates in the
			// background (kubejob.go), so a pod of a just-deleted Job may
			// still be terminating — one the list above never saw, because
			// its manager deleted it moments before, and the claim, the Job
			// name, is the same for every manager. Wait it out, so a
			// replacement never starts beside it and two Quorums never share
			// one Discord bot token.
			if err := l.waitQuorumPodsGone(gctx, ns, plan.name, interval); err != nil {
				return err
			}
		}
		// A Job that does hold the name owns its pod; the create defers to
		// its manager on the conflict (HTTP 409).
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
// manager annotation that names no pod, a pod that no longer exists, a pod
// whose uid differs (the name was reused) and a Failed or Succeeded pod (an
// evicted one stays listed but runs nothing) all mean gone; a terminating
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
		Status struct {
			Phase string `json:"phase"`
		} `json:"status"`
	}
	if json.Unmarshal(raw, &pod) != nil {
		return false
	}
	return pod.Metadata.UID != uid || pod.Status.Phase == "Failed" || pod.Status.Phase == "Succeeded"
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
		// A timeout, 429 or 500 from the create does not prove the name was
		// free: another manager may have taken it after takeOverQuorum
		// listed. Delete only a Job this process owns; a live owner's is left
		// to its manager, and a stale one goes at the next start's takeover.
		if !l.quorumJobOwnedByManager(dctx, ns, plan.name, plan.manager) {
			return err
		}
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

// quorumJobOwnedByManager reports whether the named Job exists and carries
// this manager's annotation. A Job that cannot be read is reported as not
// ours: the caller leaves it alone, and the next start's takeover replaces it
// if it is stale.
func (l *Launcher) quorumJobOwnedByManager(ctx context.Context, ns, name, manager string) bool {
	raw, err := l.do(ctx, http.MethodGet, quorumJobPath(ns, name), nil)
	if err != nil {
		return false
	}
	var job struct {
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	return json.Unmarshal(raw, &job) == nil && job.Metadata.Annotations[quorumManagerAnnotation] == manager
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
