package config

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Sandbox runtimes. SandboxRuntimePodman is the default when nothing is set.
const (
	SandboxRuntimePodman    = "podman"
	SandboxRuntimeJob       = "job"
	SandboxRuntimeOpenShell = "openshell"
	SandboxRuntimeSubstrate = "substrate"
)

// ValidSandboxRuntimes is the closed set a config may name.
var ValidSandboxRuntimes = map[string]bool{SandboxRuntimePodman: true, SandboxRuntimeJob: true, SandboxRuntimeOpenShell: true, SandboxRuntimeSubstrate: true}

// SandboxJobConfig is everything the Job runtime needs beyond the image
// (#6311). The pod-template fields pass through to Kubernetes verbatim.
//
// The workspace is shared between hive and the Job by mounting the SAME
// PersistentVolumeClaim in both: WorkspaceClaim names it, and
// WorkspaceClaimMount is where hive sees it (default /data, where the
// standalone and hub-provisioned deployments mount hive-data). The sandbox
// workspace root must live under that mount. When the Job lands on a
// different node than hive, the claim has to be ReadWriteMany. With
// WorkspaceTransport "copy" the Job mounts no claim: its workspace is a
// pod-local emptyDir that hive fills and pulls back (docs/sandbox-isolation.md),
// and WorkspaceClaim is not needed.
//
// EnvFromSecrets is the ONLY credential path into the Job. Hive's brokered
// GitHub token never enters it; hive pushes and opens the PR from the
// workspace after the Job exits, exactly as it does for the Podman runtime.
type SandboxJobConfig struct {
	WorkspaceClaim      string                 `yaml:"workspace_claim,omitempty" json:"workspace_claim,omitempty"`
	WorkspaceClaimMount string                 `yaml:"workspace_claim_mount,omitempty" json:"workspace_claim_mount,omitempty"`
	NodeSelector        map[string]string      `yaml:"node_selector,omitempty" json:"node_selector,omitempty"`
	PodLabels           map[string]string      `yaml:"pod_labels,omitempty" json:"pod_labels,omitempty"`
	PodAnnotations      map[string]string      `yaml:"pod_annotations,omitempty" json:"pod_annotations,omitempty"`
	Affinity            *SandboxJobAffinity    `yaml:"affinity,omitempty" json:"affinity,omitempty"`
	Tolerations         []SandboxJobToleration `yaml:"tolerations,omitempty" json:"tolerations,omitempty"`
	Resources           SandboxJobResources    `yaml:"resources,omitempty" json:"resources,omitempty"`
	ServiceAccount      string                 `yaml:"service_account,omitempty" json:"service_account,omitempty"`
	// SchedulerName sets the pod's schedulerName. Accelerator clusters often
	// gate device-requesting pods behind a custom scheduler via an admission
	// webhook (e.g. `A pod must use "schedulerName: spyre-scheduler"`);
	// without this the Job create is denied before any pod exists.
	SchedulerName  string             `yaml:"scheduler_name,omitempty" json:"scheduler_name,omitempty"`
	EnvFromSecrets []string           `yaml:"env_from_secrets,omitempty" json:"env_from_secrets,omitempty"`
	Volumes        []SandboxJobVolume `yaml:"volumes,omitempty" json:"volumes,omitempty"`
	TTLSeconds     int                `yaml:"ttl_seconds,omitempty" json:"ttl_seconds,omitempty"`
	// ScheduleTimeoutS fails a kick whose pod stays Unschedulable this long
	// (reason waiting_for_node, #18811). Zero uses DefaultSandboxScheduleTimeoutS.
	ScheduleTimeoutS int `yaml:"schedule_timeout_s,omitempty" json:"schedule_timeout_s,omitempty"`
	// StartGraceS fails a kick whose pod is SCHEDULED but has not started its
	// sandbox or any container this long (reason job_never_started, #22253):
	// a hung container-runtime sandbox or a hung volume mount used to burn the
	// whole activeDeadlineSeconds. Zero uses DefaultSandboxJobStartGraceS;
	// SandboxJobStartGraceEnv overrides an unset value.
	StartGraceS int `yaml:"start_grace_s,omitempty" json:"start_grace_s,omitempty"`
	// RelayImage is the image of the init container that copies hive's
	// sandbox relays (hive-review) into the Job (#18512). Empty resolves the
	// small hive-relays image the running hive image was built with when it
	// is known (#22883), else the running hive image by digest from hive's
	// own pod; "hive" always takes the hive image; "none" skips the relays
	// entirely.
	RelayImage string `yaml:"relay_image,omitempty" json:"relay_image,omitempty"`
	// RelayRunAsUser pins the relay init container's uid. Unset leaves it to
	// the cluster on OpenShift (the SCC assigns one from the namespace range)
	// and uses 65534 elsewhere, since the hive image's default user is root.
	RelayRunAsUser   *int64   `yaml:"relay_run_as_user,omitempty" json:"relay_run_as_user,omitempty"`
	ImagePullSecrets []string `yaml:"image_pull_secrets,omitempty" json:"image_pull_secrets,omitempty"`
	// GitHubReadProxy (#18865) and InferenceProxy (#19619) are hive-wide Job
	// listeners, read from agent_sandbox.job only; a per-agent block cannot set them.
	GitHubReadProxy *SandboxGitHubReadProxy `yaml:"github_read_proxy,omitempty" json:"github_read_proxy,omitempty"`
	InferenceProxy  *SandboxInferenceProxy  `yaml:"inference_proxy,omitempty" json:"inference_proxy,omitempty"`
	// WorkspaceTransport is how the Job gets the workspace (#19621): empty
	// or "claim" mounts WorkspaceClaim at a subPath; "copy" copies the
	// workspace into a pod-local emptyDir and back, so WorkspaceClaim is not
	// needed and the Job never mounts hive's data volume.
	WorkspaceTransport string `yaml:"workspace_transport,omitempty" json:"workspace_transport,omitempty"`
	// WorkspaceSizeLimit is the sizeLimit of the copy transport's workspace
	// emptyDir, a Kubernetes quantity such as "20Gi" (default 10Gi). The node
	// counts emptyDir data as ephemeral storage; pair it with an
	// ephemeral-storage request and limit in resources.
	WorkspaceSizeLimit string `yaml:"workspace_size_limit,omitempty" json:"workspace_size_limit,omitempty"`
	// RuntimeClassName sets the Job pod's runtimeClassName, for example
	// "kata" on a spoke whose own pod runs in a Kata VM. Empty leaves the
	// cluster default, as before. SandboxJobRuntimeClassEnv overrides it.
	// The copy transport refuses to run when hive's own pod has a runtime
	// class and this is empty, so agent code never leaves the VM silently.
	RuntimeClassName string `yaml:"runtime_class_name,omitempty" json:"runtime_class_name,omitempty"`
	// AdmissionPolicy is what a kick does when the ValidatingAdmissionPolicy
	// that limits the Jobs hive may create (sandbox-job-admission.yaml) is not
	// enforced in hive's namespace (#27248): empty or "warn" logs a WARN and
	// runs it, "require" refuses it. The default is "warn" because nothing
	// installs the cluster-scoped policy for the operator, so requiring it
	// would refuse every Job kick of an existing hive after an upgrade.
	AdmissionPolicy string `yaml:"admission_policy,omitempty" json:"admission_policy,omitempty"`
	// Namespace is where kick Jobs run (#27248): their pods, the copy
	// transport's Secret and NetworkPolicy, the boot sweep and the admission
	// probes all land there, so it can hold only kick pods and enforce a
	// stricter Pod Security level than the spoke namespace. Empty runs them
	// in hive's own namespace, as before. Read from agent_sandbox.job only,
	// like the Job listeners: the Role, the admission-policy annotations and
	// the claims a Jobs namespace needs are cluster setup, not a per-agent
	// choice, so a per-agent block cannot set it.
	Namespace string `yaml:"namespace,omitempty" json:"namespace,omitempty"`
}

// Values of SandboxJobConfig.AdmissionPolicy.
const (
	SandboxJobAdmissionRequire = "require"
	SandboxJobAdmissionWarn    = "warn"
)

// RequiresAdmissionPolicy reports whether a kick is refused when the Job
// admission policy is not enforced: not when admission_policy is empty or
// "warn". A value validation would reject counts as "require".
func (j SandboxJobConfig) RequiresAdmissionPolicy() bool {
	switch strings.TrimSpace(j.AdmissionPolicy) {
	case "", SandboxJobAdmissionWarn:
		return false
	}
	return true
}

// SandboxJobRuntimeClassEnv, when set to a non-empty value, overrides
// job.runtime_class_name for every sandbox Job.
const SandboxJobRuntimeClassEnv = "HIVE_SANDBOX_JOB_RUNTIME_CLASS_NAME"

// SandboxJobStartGraceEnv overrides an unset job.start_grace_s (whole seconds)
// for every sandbox Job (hivecommons/hive#22253). An explicit config value,
// global or per agent, always wins.
const SandboxJobStartGraceEnv = "HIVE_SANDBOX_JOB_START_GRACE_S"

// EffectiveStartGraceS is StartGraceS when positive, else
// SandboxJobStartGraceEnv when getenv returns a positive integer, else
// DefaultSandboxJobStartGraceS. A malformed or non-positive override is
// ignored rather than failing every kick.
func (j SandboxJobConfig) EffectiveStartGraceS(getenv func(string) string) int {
	if j.StartGraceS > 0 {
		return j.StartGraceS
	}
	if getenv != nil {
		if v, err := strconv.Atoi(strings.TrimSpace(getenv(SandboxJobStartGraceEnv))); err == nil && v > 0 {
			return v
		}
	}
	return DefaultSandboxJobStartGraceS
}

// runtimeClassName is a Kubernetes object name (a DNS-1123 subdomain).
var runtimeClassName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`)

// maxRuntimeClassNameLen is the DNS-1123 subdomain length limit.
const maxRuntimeClassNameLen = 253

// namespaceName is a Kubernetes namespace name (a DNS-1123 label).
var namespaceName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// maxNamespaceNameLen is the DNS-1123 label length limit.
const maxNamespaceNameLen = 63

// ValidateSandboxJobNamespace rejects a job.namespace that is not a
// Kubernetes namespace name; empty is valid and means hive's own namespace.
func ValidateSandboxJobNamespace(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	if len(name) > maxNamespaceNameLen || !namespaceName.MatchString(name) {
		return fmt.Errorf("job.namespace must be a Kubernetes namespace name such as hive-jobs, got %q", name)
	}
	return nil
}

// EffectiveRuntimeClassName is SandboxJobRuntimeClassEnv when getenv returns
// a non-empty value for it, else RuntimeClassName; both trimmed.
func (j SandboxJobConfig) EffectiveRuntimeClassName(getenv func(string) string) string {
	if getenv != nil {
		if v := strings.TrimSpace(getenv(SandboxJobRuntimeClassEnv)); v != "" {
			return v
		}
	}
	return strings.TrimSpace(j.RuntimeClassName)
}

// ValidateRuntimeClassName rejects a runtime class that is not a Kubernetes
// object name; empty is valid and means the cluster default.
func ValidateRuntimeClassName(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	if len(name) > maxRuntimeClassNameLen || !runtimeClassName.MatchString(name) {
		return fmt.Errorf("job.runtime_class_name must be a Kubernetes object name such as kata, got %q", name)
	}
	return nil
}

// Job workspace transports, SandboxJobConfig.WorkspaceTransport.
const (
	SandboxJobWorkspaceClaim = "claim"
	SandboxJobWorkspaceCopy  = "copy"
)

var sizeQuantity = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?(Ki|Mi|Gi|Ti|Pi|Ei|k|M|G|T|P|E)?$`)

// ValidateSandboxJobTransport rejects a workspace_transport other than
// "claim" or "copy" (a typo such as "Copy" would otherwise read as the claim
// transport and fail only when a kick runs), a workspace_size_limit that is
// not a quantity, an admission_policy other than "require" or "warn", a
// runtime_class_name that is not an object name and a namespace that is not
// a namespace name.
func ValidateSandboxJobTransport(job *SandboxJobConfig) error {
	if job == nil {
		return nil
	}
	switch strings.TrimSpace(job.WorkspaceTransport) {
	case "", SandboxJobWorkspaceClaim, SandboxJobWorkspaceCopy:
	default:
		return fmt.Errorf("job.workspace_transport must be %q or %q, got %q", SandboxJobWorkspaceClaim, SandboxJobWorkspaceCopy, job.WorkspaceTransport)
	}
	if l := strings.TrimSpace(job.WorkspaceSizeLimit); l != "" && !sizeQuantity.MatchString(l) {
		return fmt.Errorf("job.workspace_size_limit must be a quantity such as 20Gi, got %q", job.WorkspaceSizeLimit)
	}
	switch strings.TrimSpace(job.AdmissionPolicy) {
	case "", SandboxJobAdmissionRequire, SandboxJobAdmissionWarn:
	default:
		return fmt.Errorf("job.admission_policy must be %q or %q, got %q", SandboxJobAdmissionRequire, SandboxJobAdmissionWarn, job.AdmissionPolicy)
	}
	if err := ValidateSandboxJobNamespace(job.Namespace); err != nil {
		return err
	}
	return ValidateRuntimeClassName(job.RuntimeClassName)
}

// CopiesWorkspace reports whether the Job uses the copy transport, which
// needs no workspace_claim.
func (j SandboxJobConfig) CopiesWorkspace() bool {
	return strings.TrimSpace(j.WorkspaceTransport) == SandboxJobWorkspaceCopy
}

// SandboxRuntime returns the per-agent runtime override, then the global
// runtime, then SandboxRuntimePodman. The value is returned as written; the
// manager rejects one outside ValidSandboxRuntimes at kick time.
func (a *AgentConfig) SandboxRuntime(global AgentSandboxConfig) string {
	if a != nil && a.Sandbox != nil && strings.TrimSpace(a.Sandbox.Runtime) != "" {
		return strings.TrimSpace(a.Sandbox.Runtime)
	}
	if strings.TrimSpace(global.Runtime) != "" {
		return strings.TrimSpace(global.Runtime)
	}
	return SandboxRuntimePodman
}

// SandboxJob returns the effective Job runtime settings. A per-agent job
// block replaces the global one wholesale for the pod-template fields (node
// selector, affinity, tolerations, resources, secrets, volumes, service
// account) — an agent that needs an accelerator names its own scheduling. The
// claim fields and the TTL are cluster facts, not per-agent choices, so they
// fall back to the global block when the per-agent one leaves them empty.
// Pod labels and annotations instead inherit per key, with agent values winning.
func (a *AgentConfig) SandboxJob(global AgentSandboxConfig) SandboxJobConfig {
	var g SandboxJobConfig
	if global.Job != nil {
		g = *global.Job
	}
	if a == nil || a.Sandbox == nil || a.Sandbox.Job == nil {
		return g
	}
	out := *a.Sandbox.Job
	out.PodLabels = mergeSandboxPodMetadata(g.PodLabels, out.PodLabels)
	out.PodAnnotations = mergeSandboxPodMetadata(g.PodAnnotations, out.PodAnnotations)
	// The Job listeners are hive-wide: a per-agent block cannot enable them.
	out.GitHubReadProxy, out.InferenceProxy = g.GitHubReadProxy, g.InferenceProxy
	// So is the Jobs' namespace (#27248): the Role, the admission-policy
	// annotations and the claims a namespace needs are cluster setup, not a
	// per-agent choice.
	out.Namespace = g.Namespace
	if strings.TrimSpace(out.WorkspaceClaim) == "" {
		out.WorkspaceClaim = g.WorkspaceClaim
	}
	if strings.TrimSpace(out.WorkspaceClaimMount) == "" {
		out.WorkspaceClaimMount = g.WorkspaceClaimMount
	}
	if strings.TrimSpace(out.WorkspaceTransport) == "" {
		out.WorkspaceTransport = g.WorkspaceTransport
	}
	if strings.TrimSpace(out.WorkspaceSizeLimit) == "" {
		out.WorkspaceSizeLimit = g.WorkspaceSizeLimit
	}
	// The runtime class is the spoke's containment, not an agent's choice:
	// a per-agent block that leaves it empty must not drop it.
	if strings.TrimSpace(out.RuntimeClassName) == "" {
		out.RuntimeClassName = g.RuntimeClassName
	}
	if strings.TrimSpace(out.AdmissionPolicy) == "" {
		out.AdmissionPolicy = g.AdmissionPolicy
	}
	if out.TTLSeconds == 0 {
		out.TTLSeconds = g.TTLSeconds
	}
	if out.ScheduleTimeoutS == 0 {
		out.ScheduleTimeoutS = g.ScheduleTimeoutS
	}
	if out.StartGraceS == 0 {
		out.StartGraceS = g.StartGraceS
	}
	return inheritPullSecrets(out, g)
}
