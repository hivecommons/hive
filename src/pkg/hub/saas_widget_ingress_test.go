package hub

import (
	"encoding/json"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// These tests pin the ungated widget Ingress.
//
// Every desktop and phone widget polls the spoke's read-only panel endpoints
// with the owner-minted widget token — a credential the SPOKE verifies on its
// closed widgetReadPaths set, with no hub session involved. Those paths used
// to ride the gated Ingresses anyway, waved through by the hub's
// auth-check. But the hub Deployment is Recreate with one replica (colony.db
// has a single writer, #20103), so every hub rollout has a window with no
// ready hub pod; the auth-check subrequest then answers 503 and nginx's
// auth_request module fails the client's poll with a bare 500 HTML page. The
// governor panel — the fastest poller — visibly degraded on every rollout
// while the spoke's own logs showed every request it received as a 200.
//
// The fix is this dedicated, UNGATED Ingress for the closed widget read set:
// the spoke still 401s anything without the token, and a hub rollout can no
// longer take the widgets down with it.

// widgetIngress returns the parsed hive-widget Ingress from the rendered
// manifest, in whichever TLS mode is asked for.
func widgetIngress(t *testing.T, useWildcard bool) (raw string, annotations map[string]string, paths []string) {
	t.Helper()
	blocks := ingressBlocks(t, renderManifestWildcard(t, useWildcard))
	raw, ok := blocks["hive-widget"]
	if !ok {
		t.Fatalf("the manifest has no hive-widget Ingress; the widget read paths fall back to the "+
			"auth-gated /api Prefix and every hub rollout window 500s the polling widgets. "+
			"Ingresses found: %v", ingressNamesOf(blocks))
	}
	var doc struct {
		Metadata struct {
			Annotations map[string]string `yaml:"annotations"`
		} `yaml:"metadata"`
		Spec struct {
			Rules []struct {
				HTTP struct {
					Paths []struct {
						Path     string `yaml:"path"`
						PathType string `yaml:"pathType"`
					} `yaml:"paths"`
				} `yaml:"http"`
			} `yaml:"rules"`
		} `yaml:"spec"`
	}
	if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatalf("hive-widget does not parse: %v\n%s", err, raw)
	}
	for _, r := range doc.Spec.Rules {
		for _, p := range r.HTTP.Paths {
			paths = append(paths, p.PathType+" "+p.Path)
		}
	}
	return raw, doc.Metadata.Annotations, paths
}

// TestWidgetIngressIsNotHubGated is the core assertion: the widget read paths
// are served with no auth-url at all, so an auth-check outage (a hub rollout
// window) cannot turn a widget poll into a client-facing 500.
func TestWidgetIngressIsNotHubGated(t *testing.T) {
	for _, useWildcard := range []bool{false, true} {
		_, ann, paths := widgetIngress(t, useWildcard)

		for _, forbidden := range []string{
			"nginx.ingress.kubernetes.io/auth-url",
			"nginx.ingress.kubernetes.io/auth-signin",
			"nginx.ingress.kubernetes.io/auth-response-headers",
		} {
			if _, has := ann[forbidden]; has {
				t.Errorf("useWildcard=%v: hive-widget carries %s, so a hub rollout window (auth-check 503) still fails widget polls with a bare 500 HTML page", useWildcard, forbidden)
			}
		}

		// Only the "hive is not there" statuses are intercepted. 401 must
		// NOT be: the spoke answers an invalid widget token with a JSON 401
		// the widgets read by status.
		if got := ann["nginx.ingress.kubernetes.io/custom-http-errors"]; got != "502,503" {
			t.Errorf("useWildcard=%v: hive-widget custom-http-errors = %q, want \"502,503\" (never 401: that is the spoke's own JSON answer to a bad token)", useWildcard, got)
		}
		if ann["nginx.ingress.kubernetes.io/default-backend"] != "hive-error-pages" {
			t.Errorf("useWildcard=%v: hive-widget intercepts errors without pointing at hive-error-pages", useWildcard)
		}

		// The path set must be exactly widgetIngressPaths: one path more
		// would ungate something the spoke does not token-check; one path
		// less silently re-gates a widget panel.
		want := make([]string, 0, len(widgetIngressPaths))
		for _, wp := range widgetIngressPaths {
			want = append(want, wp.PathType+" "+wp.Path)
		}
		if strings.Join(paths, "|") != strings.Join(want, "|") {
			t.Errorf("useWildcard=%v: hive-widget routes %v, want exactly %v (the spoke's closed widgetReadPaths set)", useWildcard, paths, want)
		}
	}
}

// TestWidgetIngressPathsCoverTheSpokeWidgetReadSet pins the reconcile's
// source list itself: the eight token-authenticated panels plus the
// per-widget source tree, and nothing else. /api/widget/export and
// /api/widget/keys are session-authenticated at the spoke and must stay on
// the gated /api Prefix.
func TestWidgetIngressPathsCoverTheSpokeWidgetReadSet(t *testing.T) {
	got := map[string]string{}
	for _, wp := range widgetIngressPaths {
		got[wp.Path] = wp.PathType
	}
	for _, p := range []string{
		spokeWidgetSummaryPath,
		spokeWidgetSkinPath,
		spokeWidgetPanelActivity,
		spokeWidgetPanelCost,
		spokeWidgetPanelGovernor,
		spokeWidgetPanelContributors,
		spokeWidgetPanelCustomers,
		spokeWidgetPanelActivityDetail,
	} {
		if got[p] != "Exact" {
			t.Errorf("widget path %s = %q, want an Exact route", p, got[p])
		}
	}
	if got[spokeWidgetSourcePath] != "Prefix" {
		t.Errorf("widget source tree %s = %q, want a Prefix route", spokeWidgetSourcePath, got[spokeWidgetSourcePath])
	}
	for _, gated := range []string{"/api/widget/export", "/api/widget/keys"} {
		if _, has := got[gated]; has {
			t.Errorf("%s must NOT be ungated: it is session-authenticated at the spoke, not widget-token-authenticated", gated)
		}
	}
}

// TestWidgetIngressFromPageBuildsUngatedRoutes pins the backfill path for
// spokes provisioned before the Ingress existed: it derives hosts, TLS and
// the ingress class from the live page Ingress, replaces the paths with the
// widget set, and carries no auth annotations.
func TestWidgetIngressFromPageBuildsUngatedRoutes(t *testing.T) {
	page := `{
	  "apiVersion": "networking.k8s.io/v1",
	  "kind": "Ingress",
	  "metadata": {
	    "name": "hive",
	    "annotations": {
	      "cert-manager.io/cluster-issuer": "letsencrypt-prod",
	      "nginx.ingress.kubernetes.io/auth-url": "https://hive.hivecommons.dev/api/saas/auth-check?hive=x&uri=$request_uri",
	      "nginx.ingress.kubernetes.io/auth-signin": "https://hive.hivecommons.dev/login"
	    }
	  },
	  "spec": {
	    "ingressClassName": "nginx",
	    "tls": [{"hosts": ["hosted-x.hive.hivecommons.dev"], "secretName": "hive-tls-hc"}],
	    "rules": [
	      {"host": "hosted-x.hive.hivecommons.dev", "http": {"paths": [
	        {"path": "/", "pathType": "Prefix", "backend": {"service": {"name": "hive", "port": {"number": 3002}}}}
	      ]}},
	      {"host": "vanity.example.com", "http": {"paths": [
	        {"path": "/", "pathType": "Prefix", "backend": {"service": {"name": "hive", "port": {"number": 3002}}}}
	      ]}}
	    ]
	  }
	}`
	manifest, err := widgetIngressFromPage([]byte(page))
	if err != nil {
		t.Fatalf("widgetIngressFromPage: %v", err)
	}
	var doc struct {
		Metadata struct {
			Name        string            `json:"name"`
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
		Spec struct {
			IngressClassName string `json:"ingressClassName"`
			TLS              []struct {
				Hosts []string `json:"hosts"`
			} `json:"tls"`
			Rules []struct {
				Host string `json:"host"`
				HTTP struct {
					Paths []struct {
						Path     string `json:"path"`
						PathType string `json:"pathType"`
					} `json:"paths"`
				} `json:"http"`
			} `json:"rules"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(manifest, &doc); err != nil {
		t.Fatalf("built manifest does not parse: %v\n%s", err, manifest)
	}
	if doc.Metadata.Name != widgetIngressName {
		t.Errorf("built ingress name = %q, want %q", doc.Metadata.Name, widgetIngressName)
	}
	for _, forbidden := range []string{
		"nginx.ingress.kubernetes.io/auth-url",
		"nginx.ingress.kubernetes.io/auth-signin",
		"nginx.ingress.kubernetes.io/auth-response-headers",
	} {
		if _, has := doc.Metadata.Annotations[forbidden]; has {
			t.Errorf("built ingress carries %s; the auth gate is what a hub rollout window turns into widget 500s", forbidden)
		}
	}
	if doc.Metadata.Annotations["cert-manager.io/cluster-issuer"] != "letsencrypt-prod" {
		t.Errorf("built ingress lost the page Ingress's cert issuer: %v", doc.Metadata.Annotations)
	}
	if doc.Spec.IngressClassName != "nginx" {
		t.Errorf("built ingress class = %q, want the page Ingress's nginx", doc.Spec.IngressClassName)
	}
	if len(doc.Spec.TLS) != 1 || len(doc.Spec.TLS[0].Hosts) != 1 || doc.Spec.TLS[0].Hosts[0] != "hosted-x.hive.hivecommons.dev" {
		t.Errorf("built ingress did not keep the page Ingress's TLS: %+v", doc.Spec.TLS)
	}
	if len(doc.Spec.Rules) != 2 || doc.Spec.Rules[0].Host != "hosted-x.hive.hivecommons.dev" || doc.Spec.Rules[1].Host != "vanity.example.com" {
		t.Errorf("built ingress did not keep both page hosts (vanity included): %+v", doc.Spec.Rules)
	}
	for _, rule := range doc.Spec.Rules {
		if len(rule.HTTP.Paths) != len(widgetIngressPaths) {
			t.Errorf("host %s routes %d paths, want the %d widget paths", rule.Host, len(rule.HTTP.Paths), len(widgetIngressPaths))
		}
		for _, p := range rule.HTTP.Paths {
			if p.Path == "/" {
				t.Errorf("host %s still routes the page's / Prefix; only the widget paths belong here", rule.Host)
			}
		}
	}
	// The governor panel is the canary: it must be an Exact route ahead of
	// the gated /api Prefix.
	found := false
	for _, p := range doc.Spec.Rules[0].HTTP.Paths {
		if p.Path == spokeWidgetPanelGovernor {
			found = true
			if p.PathType != "Exact" {
				t.Errorf("governor panel pathType = %q, want Exact", p.PathType)
			}
		}
	}
	if !found {
		t.Errorf("built ingress does not route %s", spokeWidgetPanelGovernor)
	}
}
