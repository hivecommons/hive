package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux"
	cruxconfig "github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/crux/kubejob"
	"github.com/hivecommons/hive/crux/sandbox"
	"github.com/hivecommons/hive/pkg/config"
)

// sandboxJobSweepTimeout bounds the boot sweep's API calls as a whole.
const sandboxJobSweepTimeout = 2 * time.Minute

// sandboxJobSweepAuditAction is the audit-log action of one reaped Job.
const sandboxJobSweepAuditAction = "sandbox_job_reaped"

// sandboxJobSweepAuditUser is who the audit log names for a reap: hive
// itself, at boot, not an operator.
const sandboxJobSweepAuditUser = "hive"

// sandboxJobSweeper is the part of kubejob.Launcher the boot sweep uses.
type sandboxJobSweeper interface {
	SweepOrphans(ctx context.Context, opts kubejob.SweepOptions) ([]kubejob.SweptJob, error)
}

// newSandboxJobSweeper builds the boot sweep's sweeper: the in-cluster Job
// launcher, pointed at the namespace kick Jobs run in. Tests replace it so a
// test run on a cluster-hosted CI runner can never list or delete real Jobs.
var newSandboxJobSweeper = func(ns string) sandboxJobSweeper {
	return &kubejob.Launcher{Options: kubejob.Options{Namespace: ns}}
}

// sandboxJobNamespace is the namespace kick Jobs run in (#27248): the
// operator's agent_sandbox.job.namespace, empty when Jobs run in hive's own.
func sandboxJobNamespace(cfg *config.Config) string {
	if cfg == nil || cfg.AgentSandbox.Job == nil {
		return ""
	}
	return strings.TrimSpace(cfg.AgentSandbox.Job.Namespace)
}

// sandboxJobRuntimeConfigured reports whether any agent (or the global
// default) selects the Job sandbox runtime, enabled or not: a Job orphaned
// before an agent was switched off still needs reaping.
func sandboxJobRuntimeConfigured(cfg *config.Config) bool {
	if strings.TrimSpace(cfg.AgentSandbox.Runtime) == cruxconfig.SandboxRuntimeJob {
		return true
	}
	for _, a := range cfg.Agents {
		if a.SandboxRuntime(cfg.AgentSandbox) == cruxconfig.SandboxRuntimeJob {
			return true
		}
	}
	return false
}

// sandboxJobSweepMaxAge is the longest kick timeout any Job-runtime agent
// has: a Job younger than that may still be a kick that has not timed out.
func sandboxJobSweepMaxAge(cfg *config.Config) time.Duration {
	maxAge := kubejob.DefaultKickTimeout
	for _, a := range cfg.Agents {
		if a.SandboxRuntime(cfg.AgentSandbox) != cruxconfig.SandboxRuntimeJob {
			continue
		}
		if t := time.Duration(a.EffectiveSandboxTimeoutS(cfg.AgentSandbox)) * time.Second; t > maxAge {
			maxAge = t
		}
	}
	return maxAge
}

// sandboxJobLive reports whether a Job's agent label belongs to an agent the
// runtime says is mid-kick. It errs towards live: the label of every Job of
// a running agent's slug counts, whichever launch (kick or verify) made it.
func sandboxJobLive(agentNames []string, agentMgr crux.Runtime) func(string) bool {
	return func(label string) bool {
		if agentMgr == nil {
			return false
		}
		for _, name := range agentNames {
			if !strings.HasPrefix(label, "hive-"+sandbox.AgentSlug(name)+"-") {
				continue
			}
			if p, err := agentMgr.GetStatusFast(name); err == nil && p != nil && p.State == crux.StateRunning {
				return true
			}
		}
		return false
	}
}

// startSandboxJobBootSweep runs the boot sweep in the background when any
// agent selects the Job runtime. The config is read here, synchronously, so
// the goroutine never touches the live config a reload may be rewriting.
func startSandboxJobBootSweep(ctx context.Context, cfg *config.Config, agentMgr crux.Runtime, audit func(user, action, detail, agent string), logger *slog.Logger) bool {
	if cfg == nil || !sandboxJobRuntimeConfigured(cfg) {
		return false
	}
	maxAge := sandboxJobSweepMaxAge(cfg)
	names := make([]string, 0, len(cfg.Agents))
	for name := range cfg.Agents {
		names = append(names, name)
	}
	go runSandboxJobBootSweep(ctx, maxAge, names, agentMgr, newSandboxJobSweeper(sandboxJobNamespace(cfg)), audit, logger)
	return true
}

// copyAdmissionVerifier is the part of kubejob.Launcher the boot admission
// check uses.
type copyAdmissionVerifier interface {
	VerifyCopyAdmission(ctx context.Context) error
}

// newCopyAdmissionVerifier builds the boot admission check's verifier: the
// in-cluster Job launcher, probing the namespace kick Jobs run in. Tests
// replace it so a test run on a cluster-hosted CI runner never sends a probe
// to a real API server.
var newCopyAdmissionVerifier = func(ns string) copyAdmissionVerifier {
	return &kubejob.Launcher{Options: kubejob.Options{Namespace: ns}}
}

// sandboxJobCopyConfigured reports whether any Job-runtime agent uses
// workspace_transport: copy.
func sandboxJobCopyConfigured(cfg *config.Config) bool {
	for _, a := range cfg.Agents {
		if a.SandboxRuntime(cfg.AgentSandbox) == cruxconfig.SandboxRuntimeJob && a.SandboxJob(cfg.AgentSandbox).CopiesWorkspace() {
			return true
		}
	}
	return false
}

// startSandboxCopyAdmissionCheck probes, in the background, that the copy
// transport's admission policy is enforced in hive's namespace when any agent
// uses workspace_transport: copy (hivecommons/hive#19971), and logs an ERROR
// when it is not. Every copy kick runs the same check and is refused while it
// fails, so this only surfaces the problem at boot instead of at the first
// kick.
func startSandboxCopyAdmissionCheck(ctx context.Context, cfg *config.Config, logger *slog.Logger) bool {
	if cfg == nil || !sandboxJobCopyConfigured(cfg) {
		return false
	}
	verifier := newCopyAdmissionVerifier(sandboxJobNamespace(cfg))
	go func() {
		ctx, cancel := context.WithTimeout(ctx, sandboxJobSweepTimeout)
		defer cancel()
		if err := verifier.VerifyCopyAdmission(ctx); err != nil {
			logger.Error("sandbox copy transport refused: its admission policy is not enforced; copy-transport kicks fail until it is", "error", err)
			return
		}
		logger.Info("sandbox copy transport admission policy is enforced", "policy", kubejob.CopyAdmissionPolicyName)
	}()
	return true
}

// jobAdmissionVerifier is the part of kubejob.Launcher the boot check of the
// Job admission policy uses.
type jobAdmissionVerifier interface {
	VerifyJobAdmission(ctx context.Context) error
}

// newJobAdmissionVerifier builds that check's verifier, probing the namespace
// kick Jobs run in; tests replace it, as they do newCopyAdmissionVerifier.
var newJobAdmissionVerifier = func(ns string) jobAdmissionVerifier {
	return &kubejob.Launcher{Options: kubejob.Options{Namespace: ns}}
}

// sandboxJobAdmissionAlertID is the dashboard alert for a hive whose Job
// admission policy is not enforced.
const sandboxJobAdmissionAlertID = "sandbox-job-admission-policy"

// sandboxJobAdmissionRecheck is how often the boot check looks again while the
// policy is missing, so its alert clears without a restart.
var sandboxJobAdmissionRecheck = 5 * time.Minute

// sandboxJobAdmissionAlerts is the part of the dashboard server that check
// uses.
type sandboxJobAdmissionAlerts interface {
	AddSystemAlert(id, severity, message string)
	ClearSystemAlert(id string)
}

// sandboxJobAdmissionRequired reports whether any Job-runtime agent refuses
// its kicks when the Job admission policy is not enforced, that is, sets
// job.admission_policy: require. With no Job-runtime agent the global setting
// answers, because an agent added later inherits it.
func sandboxJobAdmissionRequired(cfg *config.Config) bool {
	jobAgents := false
	for _, a := range cfg.Agents {
		if a.SandboxRuntime(cfg.AgentSandbox) != cruxconfig.SandboxRuntimeJob {
			continue
		}
		if a.SandboxJob(cfg.AgentSandbox).RequiresAdmissionPolicy() {
			return true
		}
		jobAgents = true
	}
	if jobAgents {
		return false
	}
	return cfg.AgentSandbox.Job != nil && cfg.AgentSandbox.Job.RequiresAdmissionPolicy()
}

// startSandboxJobAdmissionCheck probes, in the background, that the policy
// limiting the Jobs hive's service account may create is enforced when any
// agent selects the Job runtime (hivecommons/hive#27248). Every kick runs the
// same check, so this surfaces the problem at boot, in the log and as a
// dashboard alert: at ERROR when an agent sets admission_policy: require and
// its kicks will be refused, else at WARN. While the policy is missing it
// looks again every sandboxJobAdmissionRecheck and clears the alert once the
// policy is enforced.
func startSandboxJobAdmissionCheck(ctx context.Context, cfg *config.Config, alerts sandboxJobAdmissionAlerts, logger *slog.Logger) bool {
	if cfg == nil || !sandboxJobRuntimeConfigured(cfg) {
		return false
	}
	required := sandboxJobAdmissionRequired(cfg)
	verifier := newJobAdmissionVerifier(sandboxJobNamespace(cfg))
	recheck := sandboxJobAdmissionRecheck
	verify := func() error {
		ctx, cancel := context.WithTimeout(ctx, sandboxJobSweepTimeout)
		defer cancel()
		return verifier.VerifyJobAdmission(ctx)
	}
	go func() {
		err := verify()
		if err != nil {
			const fix = "A cluster administrator has to annotate and label the namespace the Jobs run in and apply deploy/k8s/sandbox-job-admission.yaml (see \"The Job admission policy\" in sandbox-isolation.md)."
			if required {
				logger.Error("sandbox job admission policy is not enforced; kicks of Job agents with job.admission_policy: require are refused until it is", "error", err)
				alerts.AddSystemAlert(sandboxJobAdmissionAlertID, "error", "Sandbox Job kicks are refused for agents with job.admission_policy: require, because the admission policy "+kubejob.JobAdmissionPolicyName+" is not enforced. "+fix)
			} else {
				logger.Warn("sandbox job admission policy is not enforced; Job kicks run anyway (job.admission_policy: warn)", "error", err)
				alerts.AddSystemAlert(sandboxJobAdmissionAlertID, "warning", "Sandbox Job kicks run, but nothing limits the Jobs hive's service account may create, because the admission policy "+kubejob.JobAdmissionPolicyName+" is not enforced. "+fix)
			}
			ticker := time.NewTicker(recheck)
			defer ticker.Stop()
			for err != nil {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					err = verify()
				}
			}
			alerts.ClearSystemAlert(sandboxJobAdmissionAlertID)
		}
		logger.Info("sandbox job admission policy is enforced", "policy", kubejob.JobAdmissionPolicyName)
	}()
	return true
}

// runSandboxJobBootSweep reaps sandbox Jobs the previous hive process lost
// track of (hivecommons/hive#18525). A kick's timeout lives in memory, so a
// restart mid-kick leaves its Job with no owner; one sat Pending for 11
// days. Each reaped Job is logged and audited. Jobs without the
// app.kubernetes.io/managed-by=hive-kubejob label are never touched.
func runSandboxJobBootSweep(ctx context.Context, maxAge time.Duration, agentNames []string, agentMgr crux.Runtime, sweeper sandboxJobSweeper, audit func(user, action, detail, agent string), logger *slog.Logger) int {
	if sweeper == nil {
		sweeper = newSandboxJobSweeper("")
	}
	ctx, cancel := context.WithTimeout(ctx, sandboxJobSweepTimeout)
	defer cancel()
	swept, err := sweeper.SweepOrphans(ctx, kubejob.SweepOptions{MaxAge: maxAge, Live: sandboxJobLive(agentNames, agentMgr)})
	for _, j := range swept {
		logger.Warn("audit: reaped orphaned sandbox job",
			"job", j.Name, "agent_label", j.Agent, "age", j.Age.Round(time.Second).String(), "reason", j.Reason)
		if audit != nil {
			audit(sandboxJobSweepAuditUser, sandboxJobSweepAuditAction,
				fmt.Sprintf("job=%s age=%s reason=%s", j.Name, j.Age.Round(time.Second), j.Reason), j.Agent)
		}
	}
	if err != nil {
		logger.Warn("sandbox job boot sweep incomplete", "error", err, "reaped", len(swept))
	} else {
		logger.Info("sandbox job boot sweep done", "reaped", len(swept), "max_age", maxAge.String())
	}
	return len(swept)
}
