package surgery

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"strings"
	"time"
)

// In-cluster API defaults. These are vars (not consts) so tests can point the
// scaler at an httptest server without touching the real service-account
// files; production never reassigns them.
var (
	inClusterAPIBaseURL = "https://kubernetes.default.svc"
	inClusterTokenPath  = "/var/run/secrets/kubernetes.io/serviceaccount/token" // #nosec G101 -- a service-account file path, not a credential
	inClusterCAPath     = "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"
	inClusterNSFilePath = "/var/run/secrets/kubernetes.io/serviceaccount/namespace"
)

const (
	// k8sRequestTimeout bounds one Deployment GET or PATCH. It matches the
	// self-upgrade path: admission webhooks can hold a PATCH for their own
	// 10s default, and a shorter deadline hides the real error.
	k8sRequestTimeout = 45 * time.Second

	// mergePatchContentType is what a scale PATCH uses. The scale subresource
	// takes a spec.replicas body; merge-patch is what the API server documents
	// for it and needs no prior object read.
	mergePatchContentType = "application/merge-patch+json"

	// maxErrorBody is how much of a failed response body is quoted back.
	maxErrorBody = 512

	// deploymentScalePath is the apps/v1 scale subresource for a Deployment.
	// The hive-self-upgrade Role grants get/patch on deployments/scale.
	deploymentScalePath = "/apis/apps/v1/namespaces/%s/deployments/%s/scale"
)

// K8sScaler reads and writes a Deployment's replica count through the
// in-cluster Kubernetes API. The hive pod and the temporary surgery pod both
// carry hive-sa, whose hive-self-upgrade Role already grants
// apps/deployments/scale get and patch, so no new RBAC is required.
type K8sScaler struct {
	// Deployment and Namespace name the target.
	Deployment string
	Namespace  string
	// BaseURL is the API server origin. Empty means the in-cluster service.
	BaseURL string
	// TokenPath, CAPath and NamespacePath default to the service-account
	// mount. NamespacePath is only read by NewInClusterScaler.
	TokenPath     string
	CAPath        string
	NamespacePath string
	// Client overrides the TLS client (tests). nil builds one from CAPath.
	Client *http.Client
	// Timeout bounds one request when Client is nil.
	Timeout time.Duration
}

// NewInClusterScaler builds a K8sScaler for deployment in this pod's
// namespace. It fails outside a cluster (no service-account token), which is
// the caller's signal to skip surgery support rather than attempt it.
func NewInClusterScaler(deployment string) (*K8sScaler, error) {
	if deployment == "" {
		deployment = DefaultDeployment
	}
	data, err := os.ReadFile(inClusterNSFilePath)
	if err != nil {
		return nil, fmt.Errorf("reading in-cluster namespace: %w", err)
	}
	ns := strings.TrimSpace(string(data))
	if ns == "" {
		return nil, fmt.Errorf("empty namespace in %s", inClusterNSFilePath)
	}
	return &K8sScaler{
		Deployment:    deployment,
		Namespace:     ns,
		BaseURL:       inClusterAPIBaseURL,
		TokenPath:     inClusterTokenPath,
		CAPath:        inClusterCAPath,
		NamespacePath: inClusterNSFilePath,
	}, nil
}

func (s *K8sScaler) scalePath() string {
	return fmt.Sprintf(deploymentScalePath, s.Namespace, s.Deployment)
}

func (s *K8sScaler) origin() string {
	if s.BaseURL != "" {
		return strings.TrimRight(s.BaseURL, "/")
	}
	return inClusterAPIBaseURL
}

func (s *K8sScaler) tokenPath() string {
	if s.TokenPath != "" {
		return s.TokenPath
	}
	return inClusterTokenPath
}

func (s *K8sScaler) caPath() string {
	if s.CAPath != "" {
		return s.CAPath
	}
	return inClusterCAPath
}

func (s *K8sScaler) client() (*http.Client, error) {
	if s.Client != nil {
		return s.Client, nil
	}
	caPEM, err := os.ReadFile(s.caPath())
	if err != nil {
		return nil, fmt.Errorf("reading k8s CA at %s, refusing to connect without TLS verification: %w", s.caPath(), err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("k8s CA at %s contained no PEM certificates", s.caPath())
	}
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = k8sRequestTimeout
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}},
	}, nil
}

func (s *K8sScaler) do(ctx context.Context, method, body string, contentType string) ([]byte, error) {
	token, err := os.ReadFile(s.tokenPath())
	if err != nil {
		return nil, fmt.Errorf("reading service account token: %w", err)
	}
	client, err := s.client()
	if err != nil {
		return nil, err
	}
	url := s.origin() + s.scalePath()
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader([]byte(body)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	req.Header.Set("Accept", "application/json")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("k8s API %s %s: %w", method, path.Clean(s.scalePath()), err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("reading k8s API response: %w", err)
	}
	if resp.StatusCode >= 300 {
		msg := string(respBody)
		if len(msg) > maxErrorBody {
			msg = msg[:maxErrorBody]
		}
		return nil, fmt.Errorf("k8s API %s %s: HTTP %d: %s", method, path.Clean(s.scalePath()), resp.StatusCode, strings.TrimSpace(msg))
	}
	return respBody, nil
}

// Replicas returns the Deployment's current desired replica count.
func (s *K8sScaler) Replicas(ctx context.Context) (int32, error) {
	body, err := s.do(ctx, http.MethodGet, "", "")
	if err != nil {
		return 0, err
	}
	var scale struct {
		Spec struct {
			Replicas *int32 `json:"replicas"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(body, &scale); err != nil {
		return 0, fmt.Errorf("parsing Deployment scale response: %w", err)
	}
	if scale.Spec.Replicas == nil {
		return 0, fmt.Errorf("Deployment %s/%s scale response has no spec.replicas", s.Namespace, s.Deployment)
	}
	return *scale.Spec.Replicas, nil
}

// Scale sets the Deployment's desired replica count.
func (s *K8sScaler) Scale(ctx context.Context, replicas int32) error {
	if replicas < 0 {
		return fmt.Errorf("refusing a negative replica count %d", replicas)
	}
	body := fmt.Sprintf(`{"spec":{"replicas":%d}}`, replicas)
	_, err := s.do(ctx, http.MethodPatch, body, mergePatchContentType)
	if err != nil {
		return err
	}
	return nil
}

// compile-time check.
var _ Scaler = (*K8sScaler)(nil)
