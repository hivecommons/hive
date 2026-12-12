package main

import (
	"os"
	"testing"

	"gopkg.in/yaml.v3"
)

// readinessProbePath is the endpoint the kubelet's readinessProbe must target.
// It is a separate endpoint from /api/health so readiness reports "can serve
// real requests", not "the HTTP server is wired". Keep in sync with
// pkg/dashboard.ReadinessPath (asserted by the dashboard package's tests).
const readinessProbePath = "/api/readyz"

// TestK8sDeploymentReadinessProbeTargetsReadyz pins that the base Deployment
// does not drift back to probing /api/health for readiness: that early-200 is
// what retires the old pod before the new one can serve.
func TestK8sDeploymentReadinessProbeTargetsReadyz(t *testing.T) {
	raw, err := os.ReadFile(k8sDeploymentPath)
	if err != nil {
		t.Fatalf("read %s: %v", k8sDeploymentPath, err)
	}
	var d struct {
		Spec struct {
			Template struct {
				Spec struct {
					Containers []struct {
						Name           string `yaml:"name"`
						StartupProbe   probe  `yaml:"startupProbe"`
						ReadinessProbe probe  `yaml:"readinessProbe"`
						LivenessProbe  probe  `yaml:"livenessProbe"`
					} `yaml:"containers"`
				} `yaml:"spec"`
			} `yaml:"template"`
		} `yaml:"spec"`
	}
	if err := yaml.Unmarshal(raw, &d); err != nil {
		t.Fatalf("parse %s: %v", k8sDeploymentPath, err)
	}
	var hive *struct {
		Name           string `yaml:"name"`
		StartupProbe   probe  `yaml:"startupProbe"`
		ReadinessProbe probe  `yaml:"readinessProbe"`
		LivenessProbe  probe  `yaml:"livenessProbe"`
	}
	for i := range d.Spec.Template.Spec.Containers {
		if d.Spec.Template.Spec.Containers[i].Name == "hive" {
			hive = &d.Spec.Template.Spec.Containers[i]
			break
		}
	}
	if hive == nil {
		t.Fatalf("%s has no container named hive", k8sDeploymentPath)
	}
	if got := hive.ReadinessProbe.HTTPGet.Path; got != readinessProbePath {
		t.Errorf("readinessProbe path = %q, want %q", got, readinessProbePath)
	}
	// The startup probe must stay on /api/health: it has to pass DURING boot
	// to hold the liveness clock off, so it cannot gate on serving.
	if got := hive.StartupProbe.HTTPGet.Path; got != "/api/health" {
		t.Errorf("startupProbe path = %q, want /api/health", got)
	}
	if got := hive.LivenessProbe.HTTPGet.Path; got != "/api/livez" {
		t.Errorf("livenessProbe path = %q, want /api/livez", got)
	}
}

type probe struct {
	HTTPGet struct {
		Path string `yaml:"path"`
	} `yaml:"httpGet"`
}
