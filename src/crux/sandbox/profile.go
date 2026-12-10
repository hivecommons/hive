package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Runtime selects how a profile runs a workload.
type Runtime string

// Isolation runtimes. The set is closed.
const (
	RuntimeProcess   Runtime = "process"
	RuntimeContainer Runtime = "container"
	RuntimeK8sJob    Runtime = "k8s-job"
)

// NetworkPolicy declares what the workload may reach.
type NetworkPolicy string

// Network policies. The set is closed.
const (
	// NetworkDisabled promises no outbound network.
	NetworkDisabled NetworkPolicy = "none"
	// NetworkEnabled leaves the runtime's normal network in place.
	NetworkEnabled NetworkPolicy = "default"
	// NetworkAllowlist asks the runtime to attach the workload to the
	// pre-created network named by Profile.NetworkName.
	NetworkAllowlist NetworkPolicy = "allowlist"
)

// Mount is one host path made visible in the workload.
type Mount struct {
	Source   string
	Target   string
	ReadOnly bool
}

// SecretSource names one value to read on the host and pass to the workload
// through the environment variable Name. Exactly one of FromEnv and FromFile
// is set. The sandbox environment sanitizer still filters credential-shaped
// names, so a name it refuses is not passed through.
type SecretSource struct {
	Name     string
	FromEnv  string
	FromFile string
}

// Profile is a declarative description of one isolated run. One call,
// Profile.Run, runs an untrusted agent under a profile; Validate reports
// whether the declarations can be honored.
//
// Process is the weakest runtime: it runs a command directly and cannot
// enforce a network policy. Container runs the command through the existing
// Podman launcher. K8sJob is declarative and runs only when the caller
// supplies a Runner for it, so this package adds no cluster dependency.
type Profile struct {
	Runtime        Runtime
	Image          string
	Workspace      string
	WorkspaceMount string
	Mounts         []Mount
	Network        NetworkPolicy
	AllowHosts     []string
	NetworkName    string
	Secrets        []SecretSource
	ReadOnly       bool
	PidsLimit      int
	Timeout        time.Duration
}

// Command is the workload to run under a profile.
type Command struct {
	Argv  []string
	Env   map[string]string
	Dir   string
	Stdin []byte
}

// Runner runs a Command under a Profile.
type Runner interface {
	Run(ctx context.Context, p Profile, cmd Command) (Result, error)
}

// Sentinel errors for profiles and runners.
var (
	// ErrInvalidProfile is a profile that cannot be honored.
	ErrInvalidProfile = errors.New("sandbox: invalid isolation profile")
	// ErrUnsupportedRuntime is a valid runtime with no runner configured.
	ErrUnsupportedRuntime = errors.New("sandbox: isolation runtime is not available")
	// ErrNoCommand is an empty command.
	ErrNoCommand = errors.New("sandbox: command is required")
)

// Validate reports whether p can be honored. It checks declarations only; it
// does not touch the host filesystem.
func (p Profile) Validate() error {
	switch p.Runtime {
	case RuntimeProcess, RuntimeContainer, RuntimeK8sJob:
	default:
		return fmt.Errorf("%w: unknown runtime %q", ErrInvalidProfile, p.Runtime)
	}
	switch p.Network {
	case NetworkDisabled, NetworkEnabled, NetworkAllowlist:
	default:
		return fmt.Errorf("%w: unknown network policy %q", ErrInvalidProfile, p.Network)
	}
	if p.Network == NetworkAllowlist {
		if len(p.AllowHosts) == 0 {
			return fmt.Errorf("%w: allowlist network requires at least one host", ErrInvalidProfile)
		}
		if p.Runtime == RuntimeContainer && strings.TrimSpace(p.NetworkName) == "" {
			return fmt.Errorf("%w: allowlist network requires a network name", ErrInvalidProfile)
		}
	} else if len(p.AllowHosts) > 0 {
		return fmt.Errorf("%w: hosts are meaningless for network policy %q", ErrInvalidProfile, p.Network)
	}
	if p.Runtime == RuntimeProcess {
		if p.Image != "" || p.WorkspaceMount != "" || len(p.Mounts) > 0 {
			return fmt.Errorf("%w: process runtime cannot honor an image or mounts", ErrInvalidProfile)
		}
		if p.Network != NetworkEnabled {
			return fmt.Errorf("%w: process runtime cannot enforce network policy %q", ErrInvalidProfile, p.Network)
		}
	}
	if p.Runtime == RuntimeContainer || p.Runtime == RuntimeK8sJob {
		if strings.TrimSpace(p.Image) == "" {
			return fmt.Errorf("%w: %s runtime requires an image", ErrInvalidProfile, p.Runtime)
		}
		if strings.TrimSpace(p.Workspace) == "" {
			return fmt.Errorf("%w: %s runtime requires a workspace", ErrInvalidProfile, p.Runtime)
		}
	}
	if p.WorkspaceMount != "" && !filepath.IsAbs(p.WorkspaceMount) {
		return fmt.Errorf("%w: workspace mount %q is not absolute", ErrInvalidProfile, p.WorkspaceMount)
	}
	seen := map[string]struct{}{}
	for _, m := range p.Mounts {
		if err := validateMount(m); err != nil {
			return err
		}
		if _, ok := seen[m.Target]; ok {
			return fmt.Errorf("%w: duplicate mount target %q", ErrInvalidProfile, m.Target)
		}
		seen[m.Target] = struct{}{}
	}
	secrets := map[string]struct{}{}
	for _, s := range p.Secrets {
		if strings.TrimSpace(s.Name) == "" {
			return fmt.Errorf("%w: secret requires a name", ErrInvalidProfile)
		}
		if (s.FromEnv == "") == (s.FromFile == "") {
			return fmt.Errorf("%w: secret %q requires exactly one source", ErrInvalidProfile, s.Name)
		}
		if s.FromFile != "" && !filepath.IsAbs(s.FromFile) {
			return fmt.Errorf("%w: secret %q file is not absolute", ErrInvalidProfile, s.Name)
		}
		if _, ok := secrets[s.Name]; ok {
			return fmt.Errorf("%w: duplicate secret %q", ErrInvalidProfile, s.Name)
		}
		secrets[s.Name] = struct{}{}
	}
	if p.Timeout < 0 {
		return fmt.Errorf("%w: timeout is negative", ErrInvalidProfile)
	}
	if p.PidsLimit < 0 {
		return fmt.Errorf("%w: pids limit is negative", ErrInvalidProfile)
	}
	return nil
}

func validateMount(m Mount) error {
	if strings.TrimSpace(m.Source) == "" || strings.TrimSpace(m.Target) == "" {
		return fmt.Errorf("%w: mount requires a source and a target", ErrInvalidProfile)
	}
	if !filepath.IsAbs(m.Target) {
		return fmt.Errorf("%w: mount target %q is not absolute", ErrInvalidProfile, m.Target)
	}
	return nil
}

// Runners maps each runtime to its adapter. A nil entry means the runtime is
// declarative only and cannot run.
type Runners struct {
	Process   Runner
	Container Runner
	K8sJob    Runner
}

// DefaultRunners runs process and container profiles. K8sJob has no adapter
// here, because a cluster runner belongs to the caller.
var DefaultRunners = Runners{Process: ProcessRunner{}, Container: ContainerRunner{}}

// For returns the runner for rt.
func (rs Runners) For(rt Runtime) (Runner, error) {
	var r Runner
	switch rt {
	case RuntimeProcess:
		r = rs.Process
		if r == nil {
			r = ProcessRunner{}
		}
	case RuntimeContainer:
		r = rs.Container
		if r == nil {
			r = ContainerRunner{}
		}
	case RuntimeK8sJob:
		r = rs.K8sJob
		if r == nil {
			return nil, fmt.Errorf("%w: %q", ErrUnsupportedRuntime, rt)
		}
	default:
		return nil, fmt.Errorf("%w: unknown runtime %q", ErrInvalidProfile, rt)
	}
	return r, nil
}

// Run validates p and runs cmd under the matching runner.
func (rs Runners) Run(ctx context.Context, p Profile, cmd Command) (Result, error) {
	r, err := rs.For(p.Runtime)
	if err != nil {
		return Result{}, err
	}
	return r.Run(ctx, p, cmd)
}

// Run validates p and runs cmd under DefaultRunners.
func Run(ctx context.Context, p Profile, cmd Command) (Result, error) {
	return DefaultRunners.Run(ctx, p, cmd)
}

// Run validates p and runs cmd under DefaultRunners.
func (p Profile) Run(ctx context.Context, cmd Command) (Result, error) {
	return Run(ctx, p, cmd)
}

// ProcessRunner runs the command directly. It cannot enforce a network policy
// or mounts, so Validate refuses those profiles.
type ProcessRunner struct{}

// Run runs cmd as a host process.
func (ProcessRunner) Run(ctx context.Context, p Profile, cmd Command) (Result, error) {
	if err := p.Validate(); err != nil {
		return Result{}, err
	}
	if len(cmd.Argv) == 0 {
		return Result{}, ErrNoCommand
	}
	runCtx := ctx
	var cancel context.CancelFunc
	if p.Timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, p.Timeout)
		defer cancel()
	}
	c := exec.CommandContext(runCtx, cmd.Argv[0], cmd.Argv[1:]...)
	c.Env = processEnv(cmd.Env)
	c.Dir = cmd.Dir
	if c.Dir == "" {
		c.Dir = p.Workspace
	}
	if len(cmd.Stdin) > 0 {
		c.Stdin = bytes.NewReader(cmd.Stdin)
	}
	var stdout, stderr bytes.Buffer
	c.Stdout = &stdout
	c.Stderr = &stderr
	err := c.Run()
	res := Result{Stdout: stdout.String(), Stderr: stderr.String()}
	if c.ProcessState != nil {
		res.ExitCode = c.ProcessState.ExitCode()
	}
	if err != nil && runCtx.Err() != nil {
		return res, fmt.Errorf("sandbox: process run ended: %w", runCtx.Err())
	}
	return res, err
}

// processEnv keeps the caller's environment except credential-shaped names,
// then adds cmd's explicit values under the same rule.
func processEnv(explicit map[string]string) []string {
	out := make([]string, 0, len(os.Environ())+len(explicit))
	for _, entry := range os.Environ() {
		name, _, ok := strings.Cut(entry, "=")
		if !ok || isCredentialName(name) {
			continue
		}
		out = append(out, entry)
	}
	for name := range explicit {
		if isCredentialName(name) {
			continue
		}
		out = append(out, name+"="+explicit[name])
	}
	return out
}

// containerLauncher is the adapter the zero ContainerRunner uses. It is a
// variable so a test can replace the external runtime.
var containerLauncher Launcher = PodmanLauncher{}

// ContainerRunner runs the command through a Launcher. The zero value uses
// PodmanLauncher. Command.Stdin is not forwarded to the container.
type ContainerRunner struct {
	Launcher Launcher
}

// Run builds a container launch from p and runs it.
func (r ContainerRunner) Run(ctx context.Context, p Profile, cmd Command) (Result, error) {
	if len(cmd.Argv) == 0 {
		return Result{}, ErrNoCommand
	}
	env, err := profileEnv(p, cmd.Env)
	if err != nil {
		return Result{}, err
	}
	spec, err := p.launchSpec(cmd, env)
	if err != nil {
		return Result{}, err
	}
	launcher := r.Launcher
	if launcher == nil {
		launcher = containerLauncher
	}
	if p.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, p.Timeout)
		defer cancel()
	}
	return launcher.Run(ctx, spec)
}

func (p Profile) launchSpec(cmd Command, env map[string]string) (LaunchSpec, error) {
	if err := p.Validate(); err != nil {
		return LaunchSpec{}, err
	}
	mount := p.WorkspaceMount
	if mount == "" {
		mount = DefaultWorkspaceMount
	}
	workdir := cmd.Dir
	if workdir == "" {
		workdir = mount
	}
	networkMode := ""
	switch p.Network {
	case NetworkDisabled:
		networkMode = NetworkModeNone
	case NetworkAllowlist:
		networkMode = p.NetworkName
	}
	return LaunchSpec{
		Image:          p.Image,
		Workspace:      p.Workspace,
		WorkspaceMount: mount,
		WorkDir:        workdir,
		Command:        cmd.Argv,
		Env:            env,
		NetworkMode:    networkMode,
		NetworkNone:    p.Network == NetworkDisabled,
		ReadOnly:       p.ReadOnly,
		PidsLimit:      p.PidsLimit,
		Mounts:         p.Mounts,
	}, nil
}

// profileEnv combines cmd's values with the profile's secret sources. A secret
// is read from the host at run time and is never written to a log here.
func profileEnv(p Profile, explicit map[string]string) (map[string]string, error) {
	out := make(map[string]string, len(explicit)+len(p.Secrets))
	for k, v := range explicit {
		out[k] = v
	}
	for _, s := range p.Secrets {
		var value string
		switch {
		case s.FromEnv != "":
			value = os.Getenv(s.FromEnv)
			if value == "" {
				return nil, fmt.Errorf("sandbox: secret %q is not set in %s", s.Name, s.FromEnv)
			}
		default:
			data, err := os.ReadFile(s.FromFile)
			if err != nil {
				return nil, fmt.Errorf("sandbox: read secret %q: %w", s.Name, err)
			}
			value = strings.TrimRight(string(data), "\r\n")
		}
		out[s.Name] = value
	}
	return out, nil
}
