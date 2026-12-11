package kubejob

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux/sandbox"
)

// retryJobSuffix names the re-created Job after a node_unhealthy or
// job_never_started kick.
const retryJobSuffix = "-r"

// runWithRetry runs the kick as a Job and, when its node preflight or a setup
// health command fails, or its pod never starts on the node it was placed on,
// runs it once more on a different node (#18811, #19574, #22507). Every
// attempt also avoids the nodes the per-node breaker has tripped, and a
// job_never_started counts against its node there. Only an agent kick (Relays set) gets a preflight or a setup step:
// the publish.verify launches share this launcher and must not be gated on
// the agent's node health or re-run its install.
func (l *Launcher) runWithRetry(ctx context.Context, spec sandbox.LaunchSpec, ns, subPath string, relays *relayPlan) (sandbox.Result, error) {
	if !spec.Relays && (len(l.Options.Preflight) > 0 || l.Options.setupEnabled()) {
		cp := *l
		cp.Options.Preflight = nil
		cp.Options.Setup, cp.Options.SetupHealth = nil, nil
		l = &cp
	}
	first := jobName(spec.Name, l.now())
	breaker := l.breaker()
	avoid := breaker.Avoided(l.now())
	for _, node := range avoid {
		slog.Warn("kubejob: avoiding a node whose kick pods keep failing to start (job_never_started); the breaker restores it after its cooldown", "node", node, "job", first, "cooldown", nodeBreakerCooldown)
		l.emit(Event{Kind: EventNodeAvoided, Node: node})
	}
	var earlier strings.Builder
	for attempt := 0; ; attempt++ {
		name := first
		if attempt > 0 {
			name = retryJobName(first, attempt)
		}
		res, err := l.runAttempt(ctx, spec, ns, subPath, name, relays, avoid)
		if res.FailReason == sandbox.FailReasonJobNeverStarted && breaker.RecordNeverStarted(res.Node, l.now()) {
			slog.Warn("kubejob: node tripped the job_never_started breaker; kicks avoid it until its cooldown ends", "node", res.Node, "failures", nodeBreakerThreshold, "window", nodeBreakerWindow, "cooldown", nodeBreakerCooldown)
		}
		retryable := res.FailReason == sandbox.FailReasonNodeUnhealthy || res.FailReason == sandbox.FailReasonJobNeverStarted
		if !retryable || attempt >= maxPreflightRetries || res.Node == "" || ctx.Err() != nil {
			if earlier.Len() > 0 {
				res.Stdout = earlier.String() + res.Stdout
			}
			return res, err
		}
		detail := ""
		var fe *sandbox.FailError
		if errors.As(err, &fe) {
			detail = fe.Message
		}
		why := "failed the node preflight or a setup health check"
		if res.FailReason == sandbox.FailReasonJobNeverStarted {
			why = "never started its pod (job_never_started)"
		}
		fmt.Fprintf(&earlier, "hive: attempt %d on node %s %s; retrying on another node\n%s\n", attempt+1, res.Node, why, res.Stdout)
		if res.FailReason == sandbox.FailReasonJobNeverStarted && res.Stderr != "" {
			// The hung pod's start diagnostics (node, volumes, events) live
			// in this attempt's Stderr, and only the last attempt's Result is
			// returned: keep them with the retry note so the archived kick log
			// still shows the pod that never started (#22929).
			fmt.Fprintf(&earlier, "%s\n", res.Stderr)
		}
		earlier.WriteString("\n")
		l.emit(Event{Kind: EventNodeRetry, Node: res.Node, Detail: detail})
		if res.FailReason == sandbox.FailReasonJobNeverStarted {
			// The retry may succeed and its Result name the healthy node, so
			// the sick one is reported here, under the same pod-start detail
			// its own final failure would carry.
			l.emit(Event{Kind: EventNeverStartedRetry, Node: res.Node, Detail: res.FailDetail, Message: detail})
		}
		avoid = append(avoid, res.Node)
		// The retry delay is a preflight knob (#18811): it paces a
		// node_unhealthy retry. A job_never_started kick has already waited
		// out its whole start grace in silence, and its retry excludes the
		// hung node, so waiting the delay here would only stall the kick
		// further (#22510).
		if d := l.Options.PreflightRetryDelay; d > 0 && res.FailReason != sandbox.FailReasonJobNeverStarted {
			select {
			case <-ctx.Done():
				res.Stdout = earlier.String()
				return res, fmt.Errorf("kubejob: %w", ctx.Err())
			case <-time.After(d):
			}
		}
	}
}

// retryJobName is the Job name for the n-th re-creation, kept within jobNameMax.
func retryJobName(first string, n int) string {
	suffix := fmt.Sprintf("%s%d", retryJobSuffix, n)
	if room := jobNameMax - len(suffix); len(first) > room {
		first = strings.TrimRight(first[:room], "-")
	}
	return first + suffix
}

// runAttempt creates one Job, waits for it, collects the pod's log and exit
// code, and deletes the Job on success. A Job that failed is left in place
// until its TTL so the operator can inspect it; one that never got a node is
// deleted. avoid lists nodes the pod must not run on (a failed preflight's).
func (l *Launcher) runAttempt(ctx context.Context, spec sandbox.LaunchSpec, ns, subPath, name string, relays *relayPlan, avoid []string) (sandbox.Result, error) {
	var res sandbox.Result
	manifest := l.jobManifest(ns, name, subPath, spec, relays)
	pullFrom := relays
	if l.copyPlan != nil {
		if err := l.copyPlan.apply(manifest, name); err != nil {
			return res, err
		}
		pullFrom = l.copyPlan.image
	}
	setPullSecrets(manifest, l.resolvePullSecrets(ctx, ns, pullFrom))
	if jobSpec, ok := manifest["spec"].(map[string]any); ok {
		jobSpec["activeDeadlineSeconds"] = l.activeDeadline(ctx)
	}
	avoidNodes(manifest, l.Options.Affinity, avoid)
	// owned: the per-Job objects carry an ownerReference to a suspended Job.
	// A claim + network: none kick on a spoke that cannot patch Jobs (an older
	// manifest without the claim-only Role) takes the earlier path instead:
	// an unowned policy created before the Job and deleted by name.
	owned := l.copyPlan != nil
	var unownedPolicy bool
	if l.copyPlan == nil && l.Options.network() == NetworkNone {
		owned = l.claimOwnsPolicy(ctx, ns)
		unownedPolicy = !owned
	}
	if owned {
		// No pod may start before its NetworkPolicy exists, and the policy
		// names the Job's UID as its owner, so the Job starts suspended. A
		// manifest that cannot be suspended is refused, never created
		// running ahead of its policy.
		if err := suspendJob(manifest); err != nil {
			return res, err
		}
	}
	body, err := json.Marshal(manifest)
	if err != nil {
		return res, err
	}
	jobsPath := fmt.Sprintf("/apis/batch/v1/namespaces/%s/jobs", ns)
	jobPath := jobsPath + "/" + name
	// policyPath is set only on the unowned fallback: the one per-Job object
	// hive then deletes by name, at every exit below.
	var policyPath string
	cleanup := func(c context.Context) {
		l.deletePolicyOrWarn(c, policyPath)
	}
	switch {
	case owned:
		// The Job is created suspended, then its per-Job objects (the copy
		// transport's Secret, and the NetworkPolicy of either transport),
		// which carry an ownerReference to it, then it is resumed. They go
		// with the Job, so hive deletes nothing by name and needs no delete
		// verb on Secrets or NetworkPolicies (#19971).
		if err := l.createPerJobObjects(ctx, ns, name, jobsPath, body); err != nil {
			return res, err
		}
	case unownedPolicy:
		// The policy exists before the Job, so no pod can start without it.
		policiesPath := fmt.Sprintf("/apis/networking.k8s.io/v1/namespaces/%s/networkpolicies", ns)
		policy, err := json.Marshal(denyAllPolicy(ns, name))
		if err != nil {
			return res, err
		}
		if _, err := l.do(ctx, http.MethodPost, policiesPath, policy); err != nil {
			return res, fmt.Errorf("kubejob: creating the NetworkPolicy for %s: %w", name, err)
		}
		policyPath = policiesPath + "/" + name
		if _, err := l.do(ctx, http.MethodPost, jobsPath, body); err != nil {
			cleanup(ctx)
			return res, fmt.Errorf("kubejob: creating job %s: %w", name, err)
		}
	default:
		if _, err := l.do(ctx, http.MethodPost, jobsPath, body); err != nil {
			return res, fmt.Errorf("kubejob: creating job %s: %w", name, err)
		}
	}

	if spec.OnStarted != nil {
		spec.OnStarted()
	}
	waitCtx, abortWait := context.WithCancel(ctx)
	defer abortWait()
	var copying *copyRun
	if l.copyPlan != nil {
		copying = l.startCopy(ctx, abortWait, ns, name, spec.Workspace)
	}
	done, waitErr := l.waitJob(waitCtx, ns, name, jobPath)
	copyErr := copying.finish()
	if waitErr != nil && ctx.Err() == nil && copyErr != nil {
		// The copy failed and stopped the wait: that is the error.
		waitErr = copyErr
	}
	var kept *pullError
	if waitErr != nil && ctx.Err() != nil && copying != nil {
		// Kick timeout or cancel: the agent's work is in the Job's emptyDir
		// and ctx is dead. Stop the command and pull on a fresh context
		// before the Job is deleted below.
		if err := l.rescueWorkspace(copying, name, spec.Workspace); err != nil {
			slog.Warn("kubejob: could not pull the workspace after the kick ended; it is lost with the Job", "job", name, "err", err)
		}
	}
	// Collect whatever the pod produced BEFORE deciding anything: a timed-out
	// or failed kick with no transcript is the worst outcome for an operator.
	// The caller's ctx may be dead already (kick timeout) or die between any
	// two of these requests (cancel during log collection), so every step
	// re-checks it and falls back to a fresh, request-bounded context.
	// Otherwise a readable, Complete pod would report exitCodeUnknown merely
	// because ctx was cancelled after the log was read.
	var cancels []context.CancelFunc
	defer func() {
		for _, c := range cancels {
			c()
		}
	}()
	live := func() context.Context {
		if ctx.Err() == nil {
			return ctx
		}
		fresh, cancel := context.WithTimeout(context.Background(), requestTimeout)
		cancels = append(cancels, cancel)
		return fresh
	}
	if waitErr == nil && done.failReason == sandbox.FailReasonWaitingForNode {
		// No node took the pod in time. Whatever log exists (nothing at all
		// when no pod was ever placed; the read cannot fail the bookkeeping)
		// is read before the Job goes and the agent's slot is released.
		res.Stdout = l.podLogTail(live(), ns, name)
		_ = l.delete(live(), jobPath)
		cleanup(live())
		res.ExitCode = exitCodeUnknown
		res.FailReason = done.failReason
		res.Stderr = done.reason
		msg := fmt.Sprintf("no node took the pod within %s: %s", l.Options.scheduleTimeout(), done.reason)
		return res, &sandbox.FailError{Reason: done.failReason, Message: msg}
	}
	if waitErr == nil && (done.failReason == sandbox.FailReasonJobNeverStarted || done.failReason == sandbox.FailReasonJobStartStalled) {
		// The pod was placed but its sandbox never started: a hung container
		// runtime or volume mount (#22253), or image pulls that ran past the
		// extended grace (#22507), not anything the agent did. The container
		// log's bounded tail (a pull message at most; nothing when no
		// container ever ran, which must not fail the bookkeeping) is read
		// before the delete so the kick archive keeps it (#22528). Then the
		// Job goes, as a kick timeout would, so the agent's slot is free for
		// the next governor pass.
		res.Stdout = l.podLogTail(live(), ns, name)
		// The pod's node, volumes and events go with it when the Job is
		// deleted, and they are what tells "the kubelet never touched it"
		// from "pulling for 31m" or a volume-shape regression; keep them in
		// the archived log and the failure message (#22929). FailDetail
		// stays the stable phase/waiting detail the self-report keys on.
		diag := l.startDiagnostics(live(), ns, name)
		_ = l.delete(live(), jobPath)
		cleanup(live())
		res.ExitCode = exitCodeUnknown
		res.FailReason = done.failReason
		res.FailDetail = done.reason
		res.Stderr = done.reason + "\n" + diag.Render()
		where := ""
		if done.node != "" {
			res.Node = done.node
			where = " on node " + done.node
		}
		// The message says whether the images were pulled (and for how
		// long) or already present, so a slow pull is not read as a sick
		// node and a sick node is not blamed on the pull (#22915).
		msg := fmt.Sprintf("the kick pod%s did not start its sandbox within %s and showed no image pull: %s", where, l.Options.startGrace(), done.reason)
		if done.imagesCached {
			msg = fmt.Sprintf("the kick pod%s did not start its sandbox within %s with its images already present on the node (no image pull, so the node's container runtime or volume mounts are the suspect): %s", where, l.Options.startGrace(), done.reason)
		}
		if done.pulledFor > 0 {
			pulling := ""
			if done.pullingFor > 0 {
				pulling = fmt.Sprintf(", %s of it pulling", done.pullingFor.Round(time.Second))
			}
			msg = fmt.Sprintf("the kick pod%s pulled its images but did not start its sandbox within %s of the last pull (%s in all%s): %s", where, l.Options.startGrace(), done.pulledFor.Round(time.Second), pulling, done.reason)
		}
		if done.failReason == sandbox.FailReasonJobStartStalled {
			pulling := ""
			if done.pullingFor > 0 {
				pulling = fmt.Sprintf(" (pulling for %s, not already present on the node: pin the image by digest and pre-pull it on the sandbox nodes, see docs/sandbox-isolation.md)", done.pullingFor.Round(time.Second))
			}
			msg = fmt.Sprintf("the kick pod%s was still pulling its images%s and had not started its sandbox within %s (%dx the start grace): %s", where, pulling, l.Options.startGraceCap(), startGraceCapFactor, done.reason)
		}
		msg += " [pod " + diag.Summary() + "]"
		return res, &sandbox.FailError{Reason: done.failReason, Node: done.node, Message: msg}
	}
	pod, podErr := l.findPod(live(), ns, name)
	if podErr == nil && pod != "" {
		res.Stdout = l.podLog(live(), ns, pod)
		info := l.podDetails(live(), ns, pod)
		res.ExitCode, res.Node = info.exitCode, info.node
	} else {
		res.ExitCode = exitCodeUnknown
	}
	if res.Node == "" {
		res.Node = done.node
	}
	if waitErr != nil {
		if errors.As(waitErr, &kept) {
			// The workspace could not be pulled: it exists only in the Job,
			// so the Job stays, as a failed kick's does. Its Secret and
			// NetworkPolicy are owned by it and go with it.
			return res, waitErr
		}
		// Context ended (kick timeout or cancel). The Job would otherwise
		// keep running the workload on the accelerator node; stop it.
		_ = l.delete(live(), jobPath)
		cleanup(live())
		return res, waitErr
	}
	if !done.succeeded {
		// The Job stays for inspection; its pods are finished, and its
		// per-Job objects are owned by it and go with it at its TTL. An
		// unowned fallback policy has nothing left to isolate and goes.
		cleanup(live())
		res.Stderr = done.reason
		if msg, bad := l.Options.preflightFailure(res); bad {
			res.FailReason = sandbox.FailReasonNodeUnhealthy
			return res, &sandbox.FailError{Reason: res.FailReason, Node: res.Node, Message: msg}
		}
		if msg, bad := l.Options.setupFailure(res); bad {
			// Not the node's fault: no retry elsewhere (#19574).
			res.FailReason = sandbox.FailReasonSetupFailed
			return res, &sandbox.FailError{Reason: res.FailReason, Node: res.Node, Message: msg}
		}
		return res, fmt.Errorf("kubejob: job %s failed: %s", name, done.reason)
	}
	if copyErr != nil {
		// The kick finished but its workspace never came back. If it was in
		// the Job, the Job stays (its Secret and NetworkPolicy are owned by
		// it); otherwise nothing ran, and it goes.
		if !errors.As(copyErr, &kept) {
			_ = l.delete(live(), jobPath)
		}
		return res, copyErr
	}
	// When the Job reports Complete but the pod could not be read back
	// (already GC'd, or RBAC on pods missing), res.ExitCode stays
	// exitCodeUnknown rather than a guessed 0; callers treat a nil error with
	// an unknown code as completed-without-code.
	//
	// Collection may have expired the context even on success; the fresh
	// context ensures the finished Job is still removed immediately.
	_ = l.delete(live(), jobPath)
	cleanup(live())
	return res, nil
}

// podLogTail reads the kick pod's container log tail for a Job about to be
// deleted, bounded by maxLogBytes as podLog is. A pod that was never placed,
// never started a container, or already exited with no log kept has nothing to
// read: every such case returns "" rather than failing the kick's
// bookkeeping (hivecommons/hive#22528).
func (l *Launcher) podLogTail(ctx context.Context, ns, job string) string {
	pod, err := l.findPod(ctx, ns, job)
	if err != nil || pod == "" {
		return ""
	}
	return l.podLog(ctx, ns, pod)
}

// suspendJob sets spec.suspend on a Job manifest, and fails when the
// manifest has no spec map to set it on.
func suspendJob(manifest map[string]any) error {
	jobSpec, ok := manifest["spec"].(map[string]any)
	if !ok {
		return errors.New("kubejob: the job manifest has no spec, so it cannot be created suspended ahead of its per-Job objects")
	}
	jobSpec["suspend"] = true
	return nil
}

// deletePolicyOrWarn deletes the unowned fallback NetworkPolicy of a claim +
// network: none kick and logs a failure other than not-found: a failed delete
// leaves the policy behind, and the log says so instead of hiding it.
func (l *Launcher) deletePolicyOrWarn(ctx context.Context, policyPath string) {
	if policyPath == "" {
		return
	}
	if err := l.delete(ctx, policyPath); err != nil && !strings.Contains(err.Error(), "HTTP 404") {
		slog.Warn("kubejob: could not delete the per-Job NetworkPolicy; it stays until removed by hand (apply the "+claimNetworkNoneRoleName+" Role and RoleBinding so the policy is owned by its Job, or grant delete on networkpolicies)", "policy", policyPath, "err", err)
	}
}

// createPerJobObjects creates the Job suspended, then its per-Job objects
// (the copy transport's token Secret, and the NetworkPolicy), each with an
// ownerReference to the Job so the garbage collector removes them with it
// even after a hive restart or crash, then resumes the Job. A failure deletes
// the Job, which takes whatever was already created with it; a Job left
// suspended by a crash is an unfinished Job the boot sweep deletes once it is
// old enough. Hive never deletes the Secret or the policy by name, so it
// needs only create on them (and patch on jobs, for the resume).
func (l *Launcher) createPerJobObjects(ctx context.Context, ns, name, jobsPath string, jobBody []byte) error {
	created, err := l.do(ctx, http.MethodPost, jobsPath, jobBody)
	if err != nil {
		return fmt.Errorf("kubejob: creating job %s: %w", name, err)
	}
	jobPath := jobsPath + "/" + name
	// The cleanup delete runs on a fresh context: a kick timeout or cancel
	// that ended a create would otherwise fail it too, and a suspended Job
	// never finishes, so neither its TTL nor its deadline would remove it
	// (or the Secret and policy it owns) before the next boot sweep.
	fail := func(err error) error {
		dctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
		defer cancel()
		if derr := l.delete(dctx, jobPath); derr != nil {
			slog.Warn("kubejob: could not delete the suspended job after a failed create; the boot sweep removes it", "job", name, "err", derr)
		}
		return err
	}
	uid := jobUID(created)
	if uid == "" {
		return fail(fmt.Errorf("kubejob: job %s: the API server returned no uid, so its per-Job objects cannot be owned by it", name))
	}
	if l.copyPlan != nil {
		secretBody := l.copyPlan.tokenSecret(ns, name)
		ownedBy(secretBody, name, uid)
		secret, err := json.Marshal(secretBody)
		if err != nil {
			return fail(err)
		}
		secretsPath := fmt.Sprintf("/api/v1/namespaces/%s/secrets", ns)
		if _, err := l.do(ctx, http.MethodPost, secretsPath, secret); err != nil {
			return fail(fmt.Errorf("kubejob: creating the bridge token Secret for %s: %w", name, err))
		}
	}

	var policyBody map[string]any
	switch {
	case l.Options.network() == NetworkNone:
		policyBody = denyAllPolicy(ns, name)
		if l.copyPlan != nil {
			l.copyPlan.allowBridgeIngress(policyBody)
		}
	case l.copyPlan != nil:
		policyBody = l.copyPlan.ingressOnlyPolicy(ns, name)
	default:
		return fail(fmt.Errorf("kubejob: job %s: no per-Job NetworkPolicy for this transport and network", name))
	}
	ownedBy(policyBody, name, uid)
	policy, err := json.Marshal(policyBody)
	if err != nil {
		return fail(err)
	}
	policiesPath := fmt.Sprintf("/apis/networking.k8s.io/v1/namespaces/%s/networkpolicies", ns)
	if _, err := l.do(ctx, http.MethodPost, policiesPath, policy); err != nil {
		return fail(fmt.Errorf("kubejob: creating the NetworkPolicy for %s: %w", name, err))
	}

	resume, _ := json.Marshal(map[string]any{"spec": map[string]any{"suspend": false}})
	if err := l.patch(ctx, jobPath, resume); err != nil {
		return fail(fmt.Errorf("kubejob: resuming job %s (needs the patch verb on jobs; %s): %w", name, l.resumeGrantHint(), err))
	}
	return nil
}

// The Roles that grant the patch on jobs a resume needs (#19971).
const (
	copyRoleName             = "hive-sandbox-jobs-copy"
	copyRoleFile             = "deploy/k8s/sandbox-job-copy-rbac.yaml"
	claimNetworkNoneRoleName = "hive-sandbox-jobs-claim-netnone"
	claimNetworkNoneRoleFile = "deploy/k8s/sandbox-job-claim-netnone-rbac.yaml"
)

// resumeGrantHint names the Role that grants the resume's patch for this
// transport, so a spoke upgraded without it sees which one to bind: the
// claim transport with network: none has its own narrower Role, and must not
// be pointed at the copy Role.
func (l *Launcher) resumeGrantHint() string {
	if l.copyPlan != nil {
		return fmt.Sprintf("bind the %s Role from %s", copyRoleName, copyRoleFile)
	}
	return fmt.Sprintf("bind the %s Role from %s", claimNetworkNoneRoleName, claimNetworkNoneRoleFile)
}
