package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func containerProfile() Profile {
	return Profile{Runtime: RuntimeContainer, Image: "example/image", Workspace: "/host/work", Network: NetworkEnabled}
}

func TestProfileValidate(t *testing.T) {
	valid := []struct {
		name string
		p    Profile
	}{
		{"process", Profile{Runtime: RuntimeProcess, Network: NetworkEnabled}},
		{"container", containerProfile()},
		{"k8s job", Profile{Runtime: RuntimeK8sJob, Image: "img", Workspace: "/w", Network: NetworkEnabled}},
		{"allowlist container", Profile{Runtime: RuntimeContainer, Image: "img", Workspace: "/w", Network: NetworkAllowlist, AllowHosts: []string{"example.test"}, NetworkName: "egress"}},
		{"mount and secret", func() Profile {
			p := containerProfile()
			p.WorkspaceMount = "/work"
			p.Mounts = []Mount{{Source: "/host/data", Target: "/data", ReadOnly: true}}
			p.Secrets = []SecretSource{{Name: "API_URL", FromEnv: "API_URL"}}
			p.Timeout = time.Second
			p.PidsLimit = 10
			return p
		}()},
	}
	for _, tt := range valid {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.p.Validate(); err != nil {
				t.Fatalf("Validate: %v", err)
			}
		})
	}

	tests := []struct {
		name string
		p    Profile
	}{
		{"unknown runtime", Profile{Runtime: "vm", Network: NetworkEnabled}},
		{"unknown network", Profile{Runtime: RuntimeContainer, Image: "i", Workspace: "/w", Network: "open"}},
		{"allowlist without hosts", Profile{Runtime: RuntimeContainer, Image: "i", Workspace: "/w", Network: NetworkAllowlist, NetworkName: "n"}},
		{"allowlist without network", Profile{Runtime: RuntimeContainer, Image: "i", Workspace: "/w", Network: NetworkAllowlist, AllowHosts: []string{"h"}}},
		{"hosts without allowlist", Profile{Runtime: RuntimeContainer, Image: "i", Workspace: "/w", Network: NetworkDisabled, AllowHosts: []string{"h"}}},
		{"process with image", Profile{Runtime: RuntimeProcess, Image: "i", Network: NetworkEnabled}},
		{"process with mount", Profile{Runtime: RuntimeProcess, Network: NetworkEnabled, WorkspaceMount: "/w"}},
		{"process with mounts", Profile{Runtime: RuntimeProcess, Network: NetworkEnabled, Mounts: []Mount{{Source: "/a", Target: "/b"}}}},
		{"process without network", Profile{Runtime: RuntimeProcess, Network: NetworkDisabled}},
		{"container without image", Profile{Runtime: RuntimeContainer, Workspace: "/w", Network: NetworkEnabled}},
		{"container without workspace", Profile{Runtime: RuntimeContainer, Image: "i", Network: NetworkEnabled}},
		{"k8s without image", Profile{Runtime: RuntimeK8sJob, Workspace: "/w", Network: NetworkEnabled}},
		{"relative workspace mount", func() Profile { p := containerProfile(); p.WorkspaceMount = "work"; return p }()},
		{"mount without source", func() Profile { p := containerProfile(); p.Mounts = []Mount{{Target: "/b"}}; return p }()},
		{"mount without target", func() Profile { p := containerProfile(); p.Mounts = []Mount{{Source: "/a"}}; return p }()},
		{"relative mount target", func() Profile { p := containerProfile(); p.Mounts = []Mount{{Source: "/a", Target: "b"}}; return p }()},
		{"duplicate mount target", func() Profile {
			p := containerProfile()
			p.Mounts = []Mount{{Source: "/a", Target: "/b"}, {Source: "/c", Target: "/b"}}
			return p
		}()},
		{"secret without name", func() Profile { p := containerProfile(); p.Secrets = []SecretSource{{FromEnv: "X"}}; return p }()},
		{"secret without source", func() Profile { p := containerProfile(); p.Secrets = []SecretSource{{Name: "X"}}; return p }()},
		{"secret with two sources", func() Profile {
			p := containerProfile()
			p.Secrets = []SecretSource{{Name: "X", FromEnv: "X", FromFile: "/x"}}
			return p
		}()},
		{"secret with relative file", func() Profile {
			p := containerProfile()
			p.Secrets = []SecretSource{{Name: "X", FromFile: "x"}}
			return p
		}()},
		{"duplicate secret", func() Profile {
			p := containerProfile()
			p.Secrets = []SecretSource{{Name: "X", FromEnv: "X"}, {Name: "X", FromEnv: "Y"}}
			return p
		}()},
		{"negative timeout", func() Profile { p := containerProfile(); p.Timeout = -time.Second; return p }()},
		{"negative pids", func() Profile { p := containerProfile(); p.PidsLimit = -1; return p }()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.p.Validate(); !errors.Is(err, ErrInvalidProfile) {
				t.Fatalf("Validate = %v", err)
			}
		})
	}
}

type captureLauncher struct {
	spec     LaunchSpec
	res      Result
	err      error
	runs     int
	deadline bool
}

func (l *captureLauncher) Run(ctx context.Context, spec LaunchSpec) (Result, error) {
	l.spec = spec
	l.runs++
	_, l.deadline = ctx.Deadline()
	return l.res, l.err
}

func TestContainerRunnerBuildsLaunchSpec(t *testing.T) {
	dir := t.TempDir()
	secretFile := filepath.Join(dir, "secret")
	if err := os.WriteFile(secretFile, []byte("file-value\n"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	t.Setenv("PROFILE_TEST_ENV", "env-value")
	launcher := &captureLauncher{res: Result{Stdout: "ok", ExitCode: 0}}
	p := Profile{
		Runtime:     RuntimeContainer,
		Image:       "img",
		Workspace:   "/host/work",
		Mounts:      []Mount{{Source: "/host/data", Target: "/data"}},
		Network:     NetworkDisabled,
		Secrets:     []SecretSource{{Name: "FROM_ENV", FromEnv: "PROFILE_TEST_ENV"}, {Name: "FROM_FILE", FromFile: secretFile}},
		ReadOnly:    true,
		PidsLimit:   7,
		Timeout:     2 * time.Second,
		NetworkName: "",
	}
	cmd := Command{Argv: []string{"echo", "hi"}, Env: map[string]string{"PLAIN": "v"}, Dir: "/work"}
	res, err := (ContainerRunner{Launcher: launcher}).Run(context.Background(), p, cmd)
	if err != nil || res.Stdout != "ok" || launcher.runs != 1 {
		t.Fatalf("res=%+v err=%v runs=%d", res, err, launcher.runs)
	}
	spec := launcher.spec
	if spec.Image != "img" || spec.Workspace != "/host/work" || spec.WorkspaceMount != DefaultWorkspaceMount || spec.WorkDir != "/work" {
		t.Fatalf("spec = %+v", spec)
	}
	if !spec.NetworkNone || spec.NetworkMode != NetworkModeNone || !spec.ReadOnly || spec.PidsLimit != 7 {
		t.Fatalf("spec = %+v", spec)
	}
	if len(spec.Mounts) != 1 || spec.Mounts[0].Target != "/data" {
		t.Fatalf("mounts = %+v", spec.Mounts)
	}
	if spec.Env["PLAIN"] != "v" || spec.Env["FROM_ENV"] != "env-value" || spec.Env["FROM_FILE"] != "file-value" {
		t.Fatalf("env = %+v", spec.Env)
	}
	if strings.Join(spec.Command, " ") != "echo hi" {
		t.Fatalf("command = %+v", spec.Command)
	}
}

func TestContainerRunnerAllowlistNetwork(t *testing.T) {
	launcher := &captureLauncher{}
	p := Profile{Runtime: RuntimeContainer, Image: "img", Workspace: "/w", Network: NetworkAllowlist, AllowHosts: []string{"h"}, NetworkName: "egress", Timeout: time.Second}
	if _, err := (ContainerRunner{Launcher: launcher}).Run(context.Background(), p, Command{Argv: []string{"true"}}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if launcher.spec.NetworkMode != "egress" || launcher.spec.NetworkNone {
		t.Fatalf("spec = %+v", launcher.spec)
	}
	if !launcher.deadline {
		t.Fatal("container timeout was not applied")
	}
}

func TestContainerRunnerErrors(t *testing.T) {
	p := containerProfile()
	if _, err := (ContainerRunner{Launcher: &captureLauncher{}}).Run(context.Background(), p, Command{}); !errors.Is(err, ErrNoCommand) {
		t.Fatalf("empty command = %v", err)
	}
	bad := p
	bad.Runtime = "vm"
	if _, err := (ContainerRunner{Launcher: &captureLauncher{}}).Run(context.Background(), bad, Command{Argv: []string{"true"}}); !errors.Is(err, ErrInvalidProfile) {
		t.Fatalf("invalid profile = %v", err)
	}
	missingEnv := p
	missingEnv.Secrets = []SecretSource{{Name: "X", FromEnv: "PROFILE_TEST_UNSET"}}
	if _, err := (ContainerRunner{Launcher: &captureLauncher{}}).Run(context.Background(), missingEnv, Command{Argv: []string{"true"}}); err == nil {
		t.Fatal("unset env secret accepted")
	}
	missingFile := p
	missingFile.Secrets = []SecretSource{{Name: "X", FromFile: filepath.Join(t.TempDir(), "absent")}}
	if _, err := (ContainerRunner{Launcher: &captureLauncher{}}).Run(context.Background(), missingFile, Command{Argv: []string{"true"}}); err == nil {
		t.Fatal("missing secret file accepted")
	}
}

func TestProcessRunner(t *testing.T) {
	p := Profile{Runtime: RuntimeProcess, Network: NetworkEnabled}
	res, err := p.Run(context.Background(), Command{Argv: []string{"/bin/sh", "-c", "printf out; printf err >&2"}})
	if err != nil || res.Stdout != "out" || res.Stderr != "err" || res.ExitCode != 0 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	res, err = p.Run(context.Background(), Command{Argv: []string{"/bin/sh", "-c", "exit 3"}})
	if err == nil || res.ExitCode != 3 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	res, err = p.Run(context.Background(), Command{Argv: []string{"/bin/sh", "-c", "cat"}, Stdin: []byte("input")})
	if err != nil || res.Stdout != "input" {
		t.Fatalf("stdin res=%+v err=%v", res, err)
	}
}

func TestProcessRunnerFiltersCredentialsAndUsesWorkspace(t *testing.T) {
	p := Profile{Runtime: RuntimeProcess, Network: NetworkEnabled, Workspace: t.TempDir()}
	res, err := p.Run(context.Background(), Command{
		Argv: []string{"/bin/sh", "-c", "printf %s \"$VISIBLE\"; printf %s \"$SECRET_TOKEN\"; pwd"},
		Env:  map[string]string{"VISIBLE": "yes", "SECRET_TOKEN": "hidden"},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.HasPrefix(res.Stdout, "yes") || strings.Contains(res.Stdout, "hidden") {
		t.Fatalf("stdout = %q", res.Stdout)
	}
	if !strings.HasSuffix(strings.TrimSpace(res.Stdout), p.Workspace) {
		t.Fatalf("workspace not used: %q", res.Stdout)
	}
}

func TestProcessRunnerRefusesUnenforceableProfiles(t *testing.T) {
	for _, p := range []Profile{
		{Runtime: RuntimeProcess, Network: NetworkDisabled},
		{Runtime: RuntimeProcess, Network: NetworkAllowlist, AllowHosts: []string{"h"}},
	} {
		if _, err := (ProcessRunner{}).Run(context.Background(), p, Command{Argv: []string{"true"}}); !errors.Is(err, ErrInvalidProfile) {
			t.Fatalf("profile %+v = %v", p, err)
		}
	}
	if _, err := (ProcessRunner{}).Run(context.Background(), Profile{Runtime: RuntimeProcess, Network: NetworkEnabled}, Command{}); !errors.Is(err, ErrNoCommand) {
		t.Fatalf("empty command = %v", err)
	}
}

func TestProcessRunnerTimeout(t *testing.T) {
	p := Profile{Runtime: RuntimeProcess, Network: NetworkEnabled, Timeout: 20 * time.Millisecond}
	_, err := p.Run(context.Background(), Command{Argv: []string{"/bin/sh", "-c", "sleep 5"}})
	if err == nil || !strings.Contains(err.Error(), "process run ended") {
		t.Fatalf("timeout err = %v", err)
	}
}

type captureRunner struct {
	runs int
}

func (r *captureRunner) Run(context.Context, Profile, Command) (Result, error) {
	r.runs++
	return Result{}, nil
}

func TestRunnersSelection(t *testing.T) {
	process := &captureRunner{}
	container := &captureRunner{}
	k8s := &captureRunner{}
	rs := Runners{Process: process, Container: container, K8sJob: k8s}
	for _, rt := range []Runtime{RuntimeProcess, RuntimeContainer, RuntimeK8sJob} {
		if _, err := rs.For(rt); err != nil {
			t.Fatalf("For(%q) = %v", rt, err)
		}
	}
	if _, err := DefaultRunners.For(RuntimeProcess); err != nil {
		t.Fatalf("default process: %v", err)
	}
	if _, err := DefaultRunners.For(RuntimeContainer); err != nil {
		t.Fatalf("default container: %v", err)
	}
	if _, err := DefaultRunners.For(RuntimeK8sJob); !errors.Is(err, ErrUnsupportedRuntime) {
		t.Fatalf("default k8s = %v", err)
	}
	if _, err := (Runners{}).For(RuntimeProcess); err != nil {
		t.Fatalf("implicit process: %v", err)
	}
	if _, err := (Runners{}).For(RuntimeContainer); err != nil {
		t.Fatalf("implicit container: %v", err)
	}
	if _, err := (Runners{}).For("vm"); !errors.Is(err, ErrInvalidProfile) {
		t.Fatalf("unknown runtime = %v", err)
	}
	if _, err := rs.Run(context.Background(), Profile{Runtime: RuntimeK8sJob, Image: "i", Workspace: "/w", Network: NetworkEnabled}, Command{Argv: []string{"x"}}); err != nil {
		t.Fatalf("k8s runner: %v", err)
	}
	if k8s.runs != 1 {
		t.Fatalf("k8s runs = %d", k8s.runs)
	}
}

func TestContainerRunnerZeroValueUsesAdapter(t *testing.T) {
	launcher := &captureLauncher{}
	old := containerLauncher
	containerLauncher = launcher
	t.Cleanup(func() { containerLauncher = old })
	if _, err := (ContainerRunner{}).Run(context.Background(), containerProfile(), Command{Argv: []string{"true"}}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if launcher.runs != 1 {
		t.Fatalf("adapter runs = %d", launcher.runs)
	}
}

func TestRunnersRunSurfacesSelectionError(t *testing.T) {
	if _, err := (Runners{}).Run(context.Background(), Profile{Runtime: RuntimeK8sJob}, Command{Argv: []string{"x"}}); !errors.Is(err, ErrUnsupportedRuntime) {
		t.Fatalf("Run = %v", err)
	}
}

func TestPodmanArgsIncludesProfileMounts(t *testing.T) {
	spec := LaunchSpec{
		Image:     "img",
		Workspace: "/host/work",
		Mounts: []Mount{
			{Source: "/host/data", Target: "/data"},
			{Source: "/host/ro", Target: "/ro", ReadOnly: true},
		},
	}
	args, err := PodmanArgs(spec)
	if err != nil {
		t.Fatalf("PodmanArgs: %v", err)
	}
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "-v /host/data:/data:Z") || !strings.Contains(joined, "-v /host/ro:/ro:ro,Z") {
		t.Fatalf("args = %s", joined)
	}
	spec.Mounts = []Mount{{Source: "/host/data", Target: "relative"}}
	if _, err := PodmanArgs(spec); !errors.Is(err, ErrInvalidProfile) {
		t.Fatalf("relative mount = %v", err)
	}
}
