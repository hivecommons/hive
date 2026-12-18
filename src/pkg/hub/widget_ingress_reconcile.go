package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
)

const widgetIngressName = "hive-widget"

// widgetIngressPath is one route the hive-widget Ingress serves: the spoke's
// closed widget read set, exactly as the dashboard's widgetReadPaths admits
// it (widget_token.go) and the hub's publicExactPaths waves it through
// (saas_auth.go). Exact for the panels, Prefix for the per-widget self-update
// source tree. The list must stay in lockstep with the hive-widget Ingress in
// k8sManifestTemplate; TestWidgetIngressIsNotHubGated enforces that, and a
// path that drifts silently re-falls onto the gated /api Prefix, where a
// hub rollout window 500s the polling widgets again.
type widgetIngressPath struct {
	Path     string
	PathType string
}

// widgetIngressPaths is the single source the reconcile builds from. The
// exact-path entries reuse the saas_auth.go constants so the hub cannot
// disagree with itself about what a widget path is.
var widgetIngressPaths = func() []widgetIngressPath {
	exact := []string{
		spokeWidgetSummaryPath,
		spokeWidgetSkinPath,
		spokeWidgetPanelActivity,
		spokeWidgetPanelCost,
		spokeWidgetPanelGovernor,
		spokeWidgetPanelContributors,
		spokeWidgetPanelCustomers,
		spokeWidgetPanelActivityDetail,
	}
	out := make([]widgetIngressPath, 0, len(exact)+1)
	for _, p := range exact {
		out = append(out, widgetIngressPath{Path: p, PathType: "Exact"})
	}
	out = append(out, widgetIngressPath{Path: spokeWidgetSourcePath, PathType: "Prefix"})
	return out
}()

// ensureWidgetIngress backfills the ungated widget Ingress on spokes
// provisioned before it existed, the same shape as ensureAPIXHRIngress
// (#7405). Without it, the widget read paths stay on the gated hive-api-xhr
// /api Prefix: during a hub rollout (Recreate, one replica) the auth-check
// answers 503 and nginx fails the client's poll with a bare 500 HTML page,
// silently degrading every desktop widget until the hub is ready again.
// Only an explicit absence permits creation.
func (s *HubServer) ensureWidgetIngress(cluster *ClusterConfig, ns, hiveID string) error {
	ctx, cancel := context.WithTimeout(context.Background(), contributeIngressKubectlTimeout)
	defer cancel()
	existing, err := kubectlForClusterContext(ctx, cluster, "get", "ingress", widgetIngressName,
		"-n", ns, "--ignore-not-found", "-o", "name").Output()
	if err != nil {
		return fmt.Errorf("checking for %s: %w", widgetIngressName, err)
	}
	if len(bytes.TrimSpace(existing)) != 0 {
		return nil
	}

	page, err := kubectlForClusterContext(ctx, cluster, "get", "ingress", "hive", "-n", ns, "-o", "json").Output()
	if err != nil {
		return fmt.Errorf("reading page ingress: %w", err)
	}
	manifest, err := widgetIngressFromPage(page)
	if err != nil {
		return err
	}
	// Create instead of apply so a concurrent provisioner or reconcile that
	// already installed the Ingress keeps its object.
	cmd := kubectlForClusterContext(ctx, cluster, "create", "-n", ns, "-f", "-")
	cmd.Stdin = bytes.NewReader(manifest)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("creating %s: %w: %s", widgetIngressName, err, bytes.TrimSpace(out))
	}
	s.logger.Info("created widget ingress", "hive_id", hiveID, "namespace", ns, "ingress", widgetIngressName)
	return nil
}

// widgetIngressRoute is one host rule of the page Ingress as `kubectl get
// ingress -o json` prints it, with the paths replaced by the widget set.
type widgetIngressRoute struct {
	Host string               `json:"host"`
	HTTP widgetIngressRouting `json:"http"`
}

type widgetIngressRouting struct {
	Paths []widgetIngressRoutePath `json:"paths"`
}

type widgetIngressRoutePath struct {
	Path     string          `json:"path"`
	PathType string          `json:"pathType"`
	Backend  json.RawMessage `json:"backend"`
}

// widgetIngressFromPage uses the live page routing and TLS so the repair
// covers vanity hosts and both certificate modes. It carries NO auth
// annotations at all: every path it serves is authenticated by the spoke
// itself with the widget token, and the auth-url is precisely what turned a
// hub rollout window into client-facing 500s for the polling widgets.
func widgetIngressFromPage(page []byte) ([]byte, error) {
	var ingress struct {
		APIVersion string `json:"apiVersion"`
		Kind       string `json:"kind"`
		Metadata   struct {
			Name        string            `json:"name"`
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
		Spec struct {
			IngressClassName string          `json:"ingressClassName,omitempty"`
			TLS              json.RawMessage `json:"tls,omitempty"`
			Rules            []struct {
				Host string `json:"host"`
				HTTP struct {
					Paths []struct {
						Path     string          `json:"path"`
						PathType string          `json:"pathType"`
						Backend  json.RawMessage `json:"backend"`
					} `json:"paths"`
				} `json:"http"`
			} `json:"rules"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(page, &ingress); err != nil {
		return nil, fmt.Errorf("parsing page ingress: %w", err)
	}
	if len(ingress.Spec.Rules) == 0 {
		return nil, fmt.Errorf("page ingress has no host rules")
	}
	out := struct {
		APIVersion string `json:"apiVersion"`
		Kind       string `json:"kind"`
		Metadata   struct {
			Name        string            `json:"name"`
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
		Spec struct {
			IngressClassName string               `json:"ingressClassName,omitempty"`
			TLS              json.RawMessage      `json:"tls,omitempty"`
			Rules            []widgetIngressRoute `json:"rules"`
		} `json:"spec"`
	}{APIVersion: ingress.APIVersion, Kind: ingress.Kind}
	out.Spec.IngressClassName = ingress.Spec.IngressClassName
	out.Spec.TLS = ingress.Spec.TLS
	for i := range ingress.Spec.Rules {
		rule := &ingress.Spec.Rules[i]
		paths := rule.HTTP.Paths
		if rule.Host == "" || len(paths) != 1 || paths[0].Path != "/" || paths[0].PathType != "Prefix" {
			return nil, fmt.Errorf("unexpected page ingress rule for host %q", rule.Host)
		}
		route := widgetIngressRoute{Host: rule.Host}
		route.HTTP.Paths = make([]widgetIngressRoutePath, 0, len(widgetIngressPaths))
		for _, wp := range widgetIngressPaths {
			route.HTTP.Paths = append(route.HTTP.Paths, widgetIngressRoutePath{
				Path: wp.Path, PathType: wp.PathType, Backend: paths[0].Backend,
			})
		}
		out.Spec.Rules = append(out.Spec.Rules, route)
	}

	// Like hive-contribute: only the "hive is not there" statuses are
	// intercepted, and the cert issuer / ingress class follow the live page
	// Ingress so vanity hosts and both TLS modes keep working.
	annotations := map[string]string{
		ingressCustomHTTPErrorsAnnotation: "502,503",
		ingressDefaultBackendAnnotation:   "hive-error-pages",
	}
	for _, key := range []string{"cert-manager.io/cluster-issuer", "kubernetes.io/ingress.class"} {
		if value := ingress.Metadata.Annotations[key]; value != "" {
			annotations[key] = value
		}
	}
	out.Metadata.Annotations = annotations
	out.Metadata.Name = widgetIngressName
	return json.Marshal(out)
}
