package config

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// #12973: all runner probes passed, but one jobs API 502 made the watchdog
// report an unhealthy pool. Check the action inputs that enable its built-in
// request retries; removing them must restore the failing zero-retry policy.
func TestCIRunnerCanaryRetriesTransientAPIFailures(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("..", "..", "..", ".github", "workflows", "ci-runner-canary.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Jobs map[string]struct {
			Steps []struct {
				Uses string `yaml:"uses"`
				With struct {
					Retries     int    `yaml:"retries"`
					ExemptCodes string `yaml:"retry-exempt-status-codes"`
				} `yaml:"with"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(body, &wf); err != nil {
		t.Fatal(err)
	}
	for _, step := range wf.Jobs["watchdog"].Steps {
		if !strings.HasPrefix(step.Uses, "actions/github-script@") {
			continue
		}
		if step.With.Retries < 1 || step.With.Retries > 3 {
			t.Fatalf("watchdog retries = %d; need a bounded retry budget of 1–3", step.With.Retries)
		}
		exempt := make(map[string]bool)
		for _, code := range strings.Split(step.With.ExemptCodes, ",") {
			exempt[strings.TrimSpace(code)] = true
		}
		for _, code := range []string{"500", "502", "503", "504"} {
			if exempt[code] {
				t.Errorf("transient HTTP %s must be eligible for retry", code)
			}
		}
		for _, code := range []string{"400", "401", "403", "404", "422"} {
			if !exempt[code] {
				t.Errorf("non-retryable HTTP %s must remain exempt", code)
			}
		}
		return
	}
	t.Fatal("watchdog GitHub API step missing")
}

type canaryStep struct {
	Name string `yaml:"name"`
	If   string `yaml:"if"`
	Run  string `yaml:"run"`
}

func canaryIntegrityStep(t *testing.T) canaryStep {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "..", "..", ".github", "workflows", "ci-runner-canary.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Jobs map[string]struct {
			Steps []canaryStep `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(body, &wf); err != nil {
		t.Fatal(err)
	}
	for _, step := range wf.Jobs["canary"].Steps {
		if step.Name == "Tool cache integrity" {
			return step
		}
	}
	t.Fatal("Tool cache integrity step missing")
	return canaryStep{}
}

// writeToolCacheEntry lays out <cache>/<tool>/<version>/x64/bin/<bins...>
// plus the x64.complete marker setup-* writes, and returns the marker path.
func writeToolCacheEntry(t *testing.T, cache, tool, version string, bins ...string) string {
	t.Helper()
	dir := filepath.Join(cache, tool, version, "x64")
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, b := range bins {
		if err := os.WriteFile(filepath.Join(dir, "bin", b), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	marker := dir + ".complete"
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return marker
}

func runIntegrityStep(step canaryStep, cache string) ([]byte, error) {
	cmd := exec.Command("bash", "-e", "-c", step.Run)
	cmd.Env = append(os.Environ(), "RUNNER_TOOL_CACHE="+cache)
	return cmd.CombinedOutput()
}

// #10518: a missing npm fails the PATH probe before the integrity step.
// GitHub implicitly applies success() unless a status function is present,
// so the repair must explicitly run even after an earlier step fails.
func TestCIRunnerCanaryRepairsCacheAfterFailure(t *testing.T) {
	step := canaryIntegrityStep(t)
	if step.If != "${{ always() }}" {
		t.Fatalf("integrity step condition = %q; must run after failed setup/PATH checks", step.If)
	}
	cache := t.TempDir()
	// Reproduce the live cache: node exists, but npm/npx are missing.
	marker := writeToolCacheEntry(t, cache, "node", "22.23.3", "node")
	if output, err := runIntegrityStep(step, cache); err == nil {
		t.Fatalf("broken cache must keep the canary red: %s", output)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("broken cache marker was not invalidated: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cache, "node", "22.23.3", "x64", "bin", "node")); err != nil {
		t.Fatalf("repair must not delete files used by other jobs: %v", err)
	}
}

// #24027: setup-python (v7-sync on the self-hosted pool) installs
// Python/<v>/x64/bin/python3, but the integrity step looked for bin/Python,
// turned the pool red on a healthy entry and deleted its marker every run.
func TestCIRunnerCanaryAcceptsSetupPythonLayout(t *testing.T) {
	step := canaryIntegrityStep(t)

	healthy := t.TempDir()
	marker := writeToolCacheEntry(t, healthy, "Python", "3.12.16", "python3", "python")
	if output, err := runIntegrityStep(step, healthy); err != nil {
		t.Fatalf("healthy setup-python entry must keep the canary green: %v: %s", err, output)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("healthy setup-python marker must be kept: %v", err)
	}

	broken := t.TempDir()
	marker = writeToolCacheEntry(t, broken, "Python", "3.12.16", "python")
	if output, err := runIntegrityStep(step, broken); err == nil {
		t.Fatalf("setup-python entry without bin/python3 must keep the canary red: %s", output)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("broken setup-python marker was not invalidated: %v", err)
	}
}

// 2026-12-25: both self-hosted pools died. The watchdog failed after 10
// minutes, but `report` also needed the canary jobs, which stayed queued with
// no runner, so it never started and no issue was opened.
func TestCIRunnerCanaryReportDoesNotWaitForQueuedCanaries(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("..", "..", "..", ".github", "workflows", "ci-runner-canary.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Jobs map[string]struct {
			Needs   any               `yaml:"needs"`
			Outputs map[string]string `yaml:"outputs"`
			Steps   []struct {
				Env map[string]string `yaml:"env"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(body, &wf); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(wf.Jobs["report"].Needs); got != "[watchdog]" {
		t.Fatalf("report needs %s, want [watchdog]: a canary job no runner picks up stays queued and blocks the report", got)
	}
	if got := wf.Jobs["watchdog"].Outputs["canary_result"]; got != "${{ steps.watch.outputs.canary_result }}" {
		t.Fatalf("watchdog output canary_result = %q", got)
	}
	if steps := wf.Jobs["report"].Steps; len(steps) == 0 || steps[0].Env["CANARY_RESULT"] != "${{ needs.watchdog.outputs.canary_result }}" {
		t.Fatalf("report does not read the canary result from the watchdog: %+v", steps)
	}
}
