package config

import (
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/ioscan"
)

// IoscanClassifierResolution describes the configured route and whether it can
// be constructed. Readiness does not probe the endpoint or CLI credentials.
type IoscanClassifierResolution struct {
	Enabled, FailClosed                              bool
	Backend, Endpoint, APIKey, Model, EndpointSource string
	Fallback                                         bool
	Problem                                          IoscanClassifierProblem
}

type IoscanClassifierProblem int

const (
	IoscanClassifierReady IoscanClassifierProblem = iota
	IoscanClassifierNoEndpoint
	IoscanClassifierUnsupportedBackend
	IoscanClassifierModelRequired
)

// ResolveIoscanClassifier selects the same route for boot and pack preflight.
// Boot supplies its agent CLI fallback; preflight passes an empty string because
// it cannot establish whether that CLI is signed in before it is tried.
func ResolveIoscanClassifier(cfg *Config, level int, fallbackBackend string) IoscanClassifierResolution {
	r := IoscanClassifierResolution{
		Enabled:    cfg.Ioscan.ClassifierEnabledAtLevel(level),
		FailClosed: cfg.Ioscan.ClassifierFailClosedAtLevel(level),
	}
	if !r.Enabled {
		return r
	}
	cl := cfg.Ioscan.Classifier
	r.Backend = cl.CLIBackend()
	r.Endpoint, r.APIKey, r.Model = cfg.Governor.ResolveReviewer()
	r.EndpointSource = "governor.trajectory / governor.litellm"
	if r.Backend == "" && r.Endpoint == "" {
		if gw := IoscanClassifierGateway(cfg); gw != nil {
			r.Endpoint = strings.TrimRight(strings.TrimSpace(gw.Endpoint), "/")
			r.APIKey = gw.ResolveAPIKey()
			r.Model = strings.TrimSpace(gw.DefaultModel)
			r.EndpointSource = fmt.Sprintf("model gateway %q (Settings → Model Gateways)", gw.Name)
		}
	}
	if r.Backend == "" && r.Endpoint == "" && fallbackBackend != "" {
		r.Backend, r.Fallback = fallbackBackend, true
	}
	if r.Backend != "" {
		switch {
		case !ioscan.SupportsToolless(r.Backend):
			r.Problem = IoscanClassifierUnsupportedBackend
		case ioscan.RequiresModel(r.Backend) && strings.TrimSpace(cl.Model) == "" && !agentOnBackendHasModel(cfg, r.Backend):
			r.Problem = IoscanClassifierModelRequired
		}
	} else if r.Endpoint == "" {
		r.Problem = IoscanClassifierNoEndpoint
	}
	return r
}
