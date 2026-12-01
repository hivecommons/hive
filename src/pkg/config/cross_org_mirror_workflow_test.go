package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The cross-org GHCR mirror (kubestellar <-> hivecommons dual-publish) is
// best-effort (#20886). A denied, expired or missing cross-org PAT once made
// every docker.yml merge job red: cosign signing of the native images was
// skipped, and tagged-release.yml (workflow_run on a GREEN docker.yml only)
// never cut a release. These tests pin the invariants that prevent that.

type wfStep struct {
	ID              string            `yaml:"id"`
	Name            string            `yaml:"name"`
	If              string            `yaml:"if"`
	ContinueOnError bool              `yaml:"continue-on-error"`
	Env             map[string]string `yaml:"env"`
	Run             string            `yaml:"run"`
	Uses            string            `yaml:"uses"`
	With            map[string]string `yaml:"with"`
}

type wfJob struct {
	Steps []wfStep `yaml:"steps"`
}

type workflowFile struct {
	Jobs map[string]wfJob `yaml:"jobs"`
}

const (
	crossLoginStepName = "Log in to GHCR as the cross-org publisher"
	crossCheckStepName = "Check cross-registry credential"
	mirrorReportName   = "Report cross-org mirror outcome"
)

// dockerMergeJobs are the docker.yml jobs that publish native tags, mirror
// them into the cross org, and sign them.
var dockerMergeJobs = []string{"merge", "merge-contributor", "merge-hub", "merge-mx"}

func loadWorkflow(t *testing.T, name string) workflowFile {
	t.Helper()
	var wf workflowFile
	if err := yaml.Unmarshal([]byte(readRepoFile(t, ".github", "workflows", name)), &wf); err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	return wf
}

// stepIndex returns the index of the step whose name matches exactly, or
// whose name starts with prefix when exact is false.
func stepIndex(steps []wfStep, name string, exact bool) int {
	for i, s := range steps {
		if (exact && s.Name == name) || (!exact && strings.HasPrefix(s.Name, name)) {
			return i
		}
	}
	return -1
}

func mustStep(t *testing.T, job string, steps []wfStep, name string, exact bool) (int, wfStep) {
	t.Helper()
	i := stepIndex(steps, name, exact)
	if i < 0 {
		t.Fatalf("job %s: no step named %q", job, name)
	}
	return i, steps[i]
}

// assertBestEffortMirror checks the shared mirror invariants for one job and
// returns the index of the report step.
func assertBestEffortMirror(t *testing.T, job string, steps []wfStep, mirrorPrefix string) int {
	t.Helper()

	checkIdx, check := mustStep(t, job, steps, crossCheckStepName, false)
	if check.ID != "crosspat" {
		t.Errorf("job %s: credential check must keep id crosspat, got %q", job, check.ID)
	}
	if strings.Contains(check.Run, "exit 1") || strings.Contains(check.Run, "::error::") {
		t.Errorf("job %s: a missing cross-org secret must warn, never fail the job:\n%s", job, check.Run)
	}
	for _, want := range []string{"::warning", "GITHUB_STEP_SUMMARY", "${CROSS_SECRET_NAME}"} {
		if !strings.Contains(check.Run, want) {
			t.Errorf("job %s: missing-secret path must emit %q", job, want)
		}
	}

	loginIdx, login := mustStep(t, job, steps, crossLoginStepName, true)
	if login.ID != "crosslogin" || !login.ContinueOnError {
		t.Errorf("job %s: cross-org login must have id crosslogin and continue-on-error: true (got id=%q coe=%v)", job, login.ID, login.ContinueOnError)
	}

	mirrorIdx, mirror := mustStep(t, job, steps, mirrorPrefix, false)
	if mirror.ID != "mirror" || !mirror.ContinueOnError {
		t.Errorf("job %s: mirror must have id mirror and continue-on-error: true (got id=%q coe=%v)", job, mirror.ID, mirror.ContinueOnError)
	}
	if !strings.Contains(mirror.If, "steps.crosslogin.outcome == 'success'") {
		t.Errorf("job %s: mirror must run only after a successful cross login, if=%q", job, mirror.If)
	}

	reportIdx, report := mustStep(t, job, steps, mirrorReportName, true)
	if !(checkIdx < loginIdx && loginIdx < mirrorIdx && mirrorIdx < reportIdx) {
		t.Errorf("job %s: expected check < login < mirror < report, got %d %d %d %d", job, checkIdx, loginIdx, mirrorIdx, reportIdx)
	}
	for _, want := range []string{"!cancelled()", "steps.crosslogin.outcome == 'failure'", "steps.mirror.outcome == 'failure'"} {
		if !strings.Contains(report.If, want) {
			t.Errorf("job %s: report step if must contain %q, got %q", job, want, report.If)
		}
	}
	for _, want := range []string{"::warning", "GITHUB_STEP_SUMMARY", "${CROSS_SECRET_NAME}"} {
		if !strings.Contains(report.Run, want) {
			t.Errorf("job %s: report step must emit %q", job, want)
		}
	}
	// Name the secret, never expose its value.
	for k, v := range report.Env {
		if strings.Contains(v, "secrets[") || strings.Contains(v, "secrets.") {
			t.Errorf("job %s: report step env %s must not carry a secret value: %q", job, k, v)
		}
	}
	if report.ContinueOnError {
		t.Errorf("job %s: report step must not need continue-on-error", job)
	}
	return reportIdx
}

func TestDockerWorkflowCrossOrgMirrorIsBestEffortAndNeverSkipsSigning(t *testing.T) {
	wf := loadWorkflow(t, "docker.yml")
	for _, name := range dockerMergeJobs {
		job, ok := wf.Jobs[name]
		if !ok {
			t.Fatalf("docker.yml: job %s missing", name)
		}
		steps := job.Steps

		publishIdx := -1
		for i, s := range steps {
			if s.ID == "publish" {
				publishIdx = i
			}
		}
		if publishIdx < 0 || !strings.HasSuffix(steps[publishIdx].Name, "manifest list and push") {
			t.Fatalf("job %s: the native manifest publish step must carry id publish", name)
		}

		reportIdx := assertBestEffortMirror(t, name, steps, "Mirror published tags into the cross-org registry")
		if publishIdx > reportIdx {
			t.Errorf("job %s: native publish must precede the mirror", name)
		}

		// Signing is gated on the NATIVE publish only, so a mirror failure
		// (or a missing cross secret) can never skip it.
		for _, sn := range []string{"Install cosign", "Log in to GHCR (native org, for signing)", "Sign published tags with cosign"} {
			_, s := mustStep(t, name, steps, sn, true)
			if !strings.Contains(s.If, "!cancelled()") || !strings.Contains(s.If, "steps.publish.outcome == 'success'") {
				t.Errorf("job %s: step %q must run whenever the native publish succeeded, if=%q", name, sn, s.If)
			}
			for _, forbidden := range []string{"crosspat", "crosslogin", "steps.mirror"} {
				if strings.Contains(s.If, forbidden) {
					t.Errorf("job %s: step %q must not depend on the mirror (%s), if=%q", name, sn, forbidden, s.If)
				}
			}
		}
		_, relogin := mustStep(t, name, steps, "Log in to GHCR (native org, for signing)", true)
		if relogin.With["password"] != "${{ secrets.GITHUB_TOKEN }}" {
			t.Errorf("job %s: signing must re-login with the native GITHUB_TOKEN, got %q", name, relogin.With["password"])
		}
	}
}

func TestTaggedReleaseCrossOrgMirrorIsBestEffort(t *testing.T) {
	wf := loadWorkflow(t, "tagged-release.yml")
	job, ok := wf.Jobs["release"]
	if !ok {
		t.Fatal("tagged-release.yml: job release missing")
	}
	steps := job.Steps
	reportIdx := assertBestEffortMirror(t, "release", steps, "Mirror immutable version tags into the cross-org registry")

	// The release itself must come after the best-effort mirror and must
	// not be gated on it.
	createIdx, create := mustStep(t, "release", steps, "Create GitHub Release", true)
	if createIdx < reportIdx {
		t.Error("release: Create GitHub Release must run after the mirror report")
	}
	for _, forbidden := range []string{"crosspat", "crosslogin", "steps.mirror"} {
		if strings.Contains(create.If, forbidden) {
			t.Errorf("release: Create GitHub Release must not depend on the mirror, if=%q", create.If)
		}
	}

	// Signing re-logs in natively after the cross login replaced the
	// credential for ghcr.io.
	reloginIdx, relogin := mustStep(t, "release", steps, "Log in to GHCR (native org, for signing)", true)
	signIdx, _ := mustStep(t, "release", steps, "Sign release images with cosign", true)
	if !(reportIdx < reloginIdx && reloginIdx < signIdx) {
		t.Errorf("release: expected report < native re-login < sign, got %d %d %d", reportIdx, reloginIdx, signIdx)
	}
	if relogin.With["password"] != "${{ secrets.GITHUB_TOKEN }}" {
		t.Errorf("release: signing must re-login with the native GITHUB_TOKEN, got %q", relogin.With["password"])
	}
}
