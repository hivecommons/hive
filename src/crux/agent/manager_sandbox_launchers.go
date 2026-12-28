package agent

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/crux/kubejob"
	"github.com/hivecommons/hive/crux/sandbox"
)

func (m *Manager) setSandboxJobLauncherFactoryForTest(f func(config.SandboxJobConfig) sandbox.Launcher) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sandboxJobLauncherFactory = f
}

// jobLauncherLocked returns the launcher for a sandbox.runtime: job kick:
// the injected factory's, or a real in-cluster kubejob.Launcher.
func (m *Manager) jobLauncherLocked(job config.SandboxJobConfig, kickTimeout time.Duration, venvCacheDir string) sandbox.Launcher {
	if m.sandboxJobLauncherFactory != nil {
		return m.sandboxJobLauncherFactory(job)
	}
	return &kubejob.Launcher{Options: jobOptionsForKick(job, kickTimeout, venvCacheDir)}
}

// jobOptionsForKick is JobOptionsFromConfig plus the Job's
// activeDeadlineSeconds, derived from the kick timeout, so a Job that sits
// Pending or Unschedulable after hive lost track of it fails on its own
// instead of waiting forever (hivecommons/hive#18525).
func jobOptionsForKick(job config.SandboxJobConfig, kickTimeout time.Duration, venvCacheDir string) kubejob.Options {
	opts := JobOptionsFromConfig(job)
	opts.ActiveDeadlineSeconds = kubejob.ActiveDeadlineSeconds(kickTimeout)
	if v, ok := venvCacheVolume(job, venvCacheDir); ok {
		// A template for the cache root: kubejob narrows it to the kick's
		// own entry (LaunchSpec.VenvEntryDir) when it builds the manifest.
		opts.VenvCache = &v
	}
	return opts
}

// venvCacheVolume describes the shared venv cache root at the same absolute
// path inside the Job, as a subtree of the workspace claim, so a workspace's .venv
// symlink resolves without exposing the rest of /data (#21499). kubejob
// mounts it as a second mount of the workspace volume, not a second volume:
// one claim as two volume entries hangs kubelet volume setup on some
// clusters. The root is only a template: the launcher mounts just the kick's
// own entry, CACHE_ROOT/KEY, under it (#23309).
func venvCacheVolume(job config.SandboxJobConfig, cacheDir string) (kubejob.VolumeMount, bool) {
	if strings.TrimSpace(cacheDir) == "" || job.CopiesWorkspace() || strings.TrimSpace(job.WorkspaceClaim) == "" {
		return kubejob.VolumeMount{}, false
	}
	claimMount := strings.TrimSpace(job.WorkspaceClaimMount)
	if claimMount == "" {
		claimMount = kubejob.DefaultWorkspaceClaimMount
	}
	rel, err := filepath.Rel(filepath.Clean(claimMount), filepath.Clean(cacheDir))
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		// The cache is not on the workspace claim; the Job cannot see it. The
		// caller still links .venv only when the cache is mountable, so this
		// is a config error surfaced as a warning, not a broken link.
		return kubejob.VolumeMount{}, false
	}
	return kubejob.VolumeMount{
		Name:      "hive-venv-cache",
		Claim:     job.WorkspaceClaim,
		MountPath: filepath.Clean(cacheDir),
		SubPath:   filepath.ToSlash(rel),
	}, true
}

func (m *Manager) setSandboxOpenShellLauncherFactoryForTest(f func(config.SandboxOpenShellConfig) sandbox.Launcher) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sandboxOpenShellLauncherFactory = f
}

// openshellLauncherLocked returns the launcher for a sandbox.runtime:
// openshell kick: the injected factory's, or a real gateway-backed
// sandbox.OpenShellLauncher (ADR-0026).
func (m *Manager) openshellLauncherLocked(cfg config.SandboxOpenShellConfig) sandbox.Launcher {
	if m.sandboxOpenShellLauncherFactory != nil {
		return m.sandboxOpenShellLauncherFactory(cfg)
	}
	return &sandbox.OpenShellLauncher{Options: OpenShellOptionsFromConfig(cfg)}
}

// OpenShellOptionsFromConfig converts the operator's openshell block into
// the launcher's options. The gateway token is read from the environment
// variable the block names, so the token itself never sits in hive.yaml.
func OpenShellOptionsFromConfig(cfg config.SandboxOpenShellConfig) sandbox.OpenShellOptions {
	opts := sandbox.OpenShellOptions{
		GatewayURL:          cfg.GatewayURL,
		Workspace:           cfg.Namespace,
		PolicyProfile:       cfg.PolicyProfile,
		InsecureTLS:         cfg.InsecureTLS,
		Timeout:             time.Duration(cfg.TimeoutS) * time.Second,
		WorkspaceClaim:      cfg.WorkspaceClaim,
		WorkspaceClaimMount: cfg.WorkspaceClaimMount,
		AllowHosts:          append([]string(nil), cfg.AllowHosts...),
		Binaries:            append([]string(nil), cfg.Binaries...),
		RuntimeClassName:    cfg.RuntimeClassName,
		NodeSelector:        cfg.NodeSelector,
	}
	if env := strings.TrimSpace(cfg.TokenEnv); env != "" {
		opts.Token = os.Getenv(env)
	}
	for _, t := range cfg.Tolerations {
		opts.Tolerations = append(opts.Tolerations, sandbox.OpenShellToleration{Key: t.Key, Operator: t.Operator, Value: t.Value, Effect: t.Effect})
	}
	return opts
}

// JobOptionsFromConfig converts the operator's job block into the launcher's
// options. The config package deliberately owns its own types so it does not
// import the launcher; this is the one place the two shapes meet.
func JobOptionsFromConfig(job config.SandboxJobConfig) kubejob.Options {
	opts := kubejob.Options{
		WorkspaceClaim:      job.WorkspaceClaim,
		WorkspaceClaimMount: job.WorkspaceClaimMount,
		WorkspaceTransport:  job.WorkspaceTransport,
		WorkspaceSizeLimit:  job.WorkspaceSizeLimit,
		Namespace:           job.Namespace,
		NodeSelector:        job.NodeSelector,
		Affinity:            job.Affinity,
		ServiceAccount:      job.ServiceAccount,
		SchedulerName:       job.SchedulerName,
		RuntimeClassName:    job.EffectiveRuntimeClassName(os.Getenv),
		PodLabels:           job.PodLabels,
		PodAnnotations:      job.PodAnnotations,
		EnvFromSecrets:      append([]string(nil), job.EnvFromSecrets...),
		ImagePullSecrets:    append([]string(nil), job.ImagePullSecrets...),
		TTLSeconds:          job.TTLSeconds,
		ScheduleTimeout:     time.Duration(job.ScheduleTimeoutS) * time.Second,
		StartGrace:          time.Duration(job.EffectiveStartGraceS(os.Getenv)) * time.Second,
		RelayImage:          job.RelayImage,
		RelayRunAsUser:      job.RelayRunAsUser,
		AdmissionWarnOnly:   !job.RequiresAdmissionPolicy(),
		Resources: kubejob.Resources{
			Limits:   job.Resources.Limits,
			Requests: job.Resources.Requests,
		},
	}
	for _, t := range job.Tolerations {
		opts.Tolerations = append(opts.Tolerations, kubejob.Toleration{Key: t.Key, Operator: t.Operator, Value: t.Value, Effect: t.Effect})
	}
	for _, v := range job.Volumes {
		opts.ExtraVolumes = append(opts.ExtraVolumes, kubejob.VolumeMount{Name: v.Name, Claim: v.Claim, MountPath: v.MountPath, ReadOnly: v.ReadOnly})
	}
	return opts
}
