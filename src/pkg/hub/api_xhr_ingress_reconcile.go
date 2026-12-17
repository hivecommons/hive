package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
)

const apiXHRIngressName = "hive-api-xhr"

// ensureAPIXHRIngress backfills the /api Ingress on spokes provisioned before
// #7405. Without it, requests such as /api/status hit the page Ingress and
// follow its login redirect. Only an explicit absence permits creation.
func (s *HubServer) ensureAPIXHRIngress(cluster *ClusterConfig, ns, hubURL, hiveID string) error {
	ctx, cancel := context.WithTimeout(context.Background(), contributeIngressKubectlTimeout)
	defer cancel()
	existing, err := kubectlForClusterContext(ctx, cluster, "get", "ingress", apiXHRIngressName,
		"-n", ns, "--ignore-not-found", "-o", "name").Output()
	if err != nil {
		return fmt.Errorf("checking for %s: %w", apiXHRIngressName, err)
	}
	if len(bytes.TrimSpace(existing)) != 0 {
		return nil
	}

	page, err := kubectlForClusterContext(ctx, cluster, "get", "ingress", "hive", "-n", ns, "-o", "json").Output()
	if err != nil {
		return fmt.Errorf("reading page ingress: %w", err)
	}
	manifest, err := apiXHRIngressFromPage(page, hubURL, hiveID)
	if err != nil {
		return err
	}
	// Create instead of apply so a concurrent provisioner or reconcile that
	// already installed the Ingress keeps its object.
	cmd := kubectlForClusterContext(ctx, cluster, "create", "-n", ns, "-f", "-")
	cmd.Stdin = bytes.NewReader(manifest)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("creating %s: %w: %s", apiXHRIngressName, err, bytes.TrimSpace(out))
	}
	s.logger.Info("created API ingress", "hive_id", hiveID, "namespace", ns, "ingress", apiXHRIngressName)
	return nil
}

// apiXHRIngressFromPage uses the live page routing and TLS so the repair
// covers vanity hosts and both certificate modes. Build the annotations
// explicitly so the API never inherits the page's login redirect.
func apiXHRIngressFromPage(page []byte, hubURL, hiveID string) ([]byte, error) {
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
	for i := range ingress.Spec.Rules {
		rule := &ingress.Spec.Rules[i]
		paths := rule.HTTP.Paths
		if rule.Host == "" || len(paths) != 1 || paths[0].Path != "/" || paths[0].PathType != "Prefix" {
			return nil, fmt.Errorf("unexpected page ingress rule for host %q", rule.Host)
		}
		paths[0].Path = "/api"
	}

	annotations := contributeIngressAuthAnnotations(hubURL, hiveID)
	annotations[ingressCustomHTTPErrorsAnnotation] = "401,502,503"
	for _, key := range []string{"cert-manager.io/cluster-issuer", "kubernetes.io/ingress.class"} {
		if value := ingress.Metadata.Annotations[key]; value != "" {
			annotations[key] = value
		}
	}
	ingress.Metadata.Annotations = annotations
	ingress.Metadata.Name = apiXHRIngressName
	return json.Marshal(ingress)
}
