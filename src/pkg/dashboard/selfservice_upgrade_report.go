package dashboard

import (
	"os"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/hub/spoke"
)

// SelfServiceUpgradeHeartbeat reads the spoke's own upgrade records without
// probing the host, contacting the hub, or changing local deployment state.
func SelfServiceUpgradeHeartbeat(cfg *config.Config) *spoke.SelfServiceUpgradeReport {
	raw := firstNonEmpty(os.Getenv("HIVE_DEPLOYMENT_RUNTIME"), deploymentConfigValue(cfg, "runtime"))
	runtime := normalizeDeploymentRuntime(raw)
	switch raw {
	case "local":
		runtime = "local"
	case "":
		switch {
		case config.IsKubernetesPod():
			runtime = deploymentRuntimeKubernetes
		case os.Getenv("container") == "podman":
			runtime = "podman"
		case os.Getenv("container") == "" && !fileExists("/.dockerenv") && !fileExists("/run/.containerenv"):
			runtime = "local"
		}
	}
	return selfServiceUpgradeReport(runtime, readUpgradeOutcome(), readDashboardUpgradeState())
}

func selfServiceUpgradeReport(runtime string, landed *upgradeOutcome, manual *dashboardUpgradeState) *spoke.SelfServiceUpgradeReport {
	report := &spoke.SelfServiceUpgradeReport{}
	switch runtime {
	case "local":
		report.Runtime, report.Schedule = runtime, "manual"
	case deploymentRuntimeKubernetes, deploymentRuntimePodmanQuadlet, deploymentRuntimeDockerCompose, "podman":
		report.Runtime, report.Schedule = runtime, "external"
	}
	if landed != nil && !landed.CompletedAt.IsZero() {
		report.LastOutcome = &spoke.UpgradeAttempt{
			Target: landed.TargetSHA, From: landed.CurrentSHA, StartedAt: landed.RequestedAt,
			EndedAt: landed.CompletedAt, Outcome: spoke.UpgradeOutcomeDone,
		}
	}
	if manual != nil && !manual.UpdatedAt.IsZero() &&
		(report.LastOutcome == nil || manual.UpdatedAt.After(report.LastOutcome.EndedAt)) {
		var outcome string
		switch manual.State {
		case dashboardUpgradeStateDone:
			outcome = spoke.UpgradeOutcomeDone
		case dashboardUpgradeStateFailed:
			outcome = "failed"
		}
		if outcome != "" {
			report.LastOutcome = &spoke.UpgradeAttempt{
				Target: strings.TrimSpace(manual.Target), From: manual.StartedFrom, StartedAt: manual.StartedAt,
				EndedAt: manual.UpdatedAt, Outcome: outcome,
			}
		}
	}
	if *report == (spoke.SelfServiceUpgradeReport{}) {
		return nil
	}
	return report
}
