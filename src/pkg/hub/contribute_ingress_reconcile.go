package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// hive-contribute Ingress reconcile — closes the pre-#7457 auth-url drift.
//
// #7457 fixed the 401 on /api/contribute/me (#7453) in two halves: code on the
// hub and the spoke, and two nginx annotations on the hive-contribute Ingress
// in k8sManifestTemplate — auth-url, so nginx asks the hub who is calling, and
// auth-response-headers, so the answer (X-Hive-User / X-Hive-Role /
// X-Hive-Proxy-Auth) is copied onto the request. The code half rolled out with
// the next image; the Ingress half is `kubectl apply`ed ONLY by provisionHive,
// so every hosted spoke provisioned before it merged still serves
// /api/contribute through an Ingress with no auth-url. nginx never asks, the
// identity never arrives, and /api/contribute/me answers 401 to the hive's own
// owner — the exact symptom #7453 was filed on, now on a spoke whose
// served_sha is well past the fix (hivecommons/hive#7517).
//
// This sweep is the missing re-apply: for every hosted spoke on an nginx
// cluster it reads the live hive-contribute Ingress and merge-patches the two
// annotations on when they are absent or stale. It follows the NET_ADMIN and
// per-hive-env reconciles (netadmin_reconcile.go, perhive_env_reconcile.go),
// with two differences worth naming: an annotation patch does not roll the
// spoke's pod, so there is no per-cycle cap; and the expected values are
// derived from the same inputs the template renders from (hubPublicURL and
// the hive ID), with a test that pins them equal to the rendered Ingress so
// the sweep and the template cannot disagree about what "converged" means.
//
// More generally (from the issue): a change to k8sManifestTemplate that alters
// an existing object reaches only spokes provisioned after it, unless it has
// a reconcile path like this one. src/docs/security-model.md says so.

const (
	// contributeIngressName is the Ingress that routes /api/contribute on a
	// hosted spoke (k8sManifestTemplate, `name: hive-contribute`).
	contributeIngressName = "hive-contribute"

	// terminalIngressName is the Ingress that routes /terminal on a hosted
	// spoke (k8sManifestTemplate, `name: hive-terminal`). It is auth-gated
	// against the hub exactly like hive-contribute, and it drifted the same
	// way: spokes provisioned while the hub answered on its previous public
	// host still point auth-url at that host, which now 301s, and nginx turns
	// any non-2xx/401/403 auth_request answer into a 500 on /terminal.
	terminalIngressName = routeBaseTerminal

	// The two nginx annotations #7457 added to that Ingress. Named here so
	// the sweep's check and its patch can never disagree about the keys.
	ingressAuthURLAnnotation             = "nginx.ingress.kubernetes.io/auth-url"
	ingressAuthResponseHeadersAnnotation = "nginx.ingress.kubernetes.io/auth-response-headers"
	// ingressAuthSigninAnnotation is where nginx sends a browser whose
	// auth-url check answered 401 — the hub login page. Only the browser-facing
	// Ingresses (hive, hive-terminal) carry it; XHR-only ones must 401 instead.
	ingressAuthSigninAnnotation = "nginx.ingress.kubernetes.io/auth-signin"
	// ingressCustomHTTPErrorsAnnotation names the upstream statuses nginx
	// replaces with the error backend's document. An Ingress WITHOUT it
	// inherits the controller's global list, which on the hosted cluster
	// includes 403 and 404 — so a JSON 403 from /api/contribute/me came back
	// to the browser as the error backend's HTML, served as 200 (#12111).
	// hive-contribute pins it to the two "the hive is not there" statuses.
	ingressCustomHTTPErrorsAnnotation = "nginx.ingress.kubernetes.io/custom-http-errors"
	ingressDefaultBackendAnnotation   = "nginx.ingress.kubernetes.io/default-backend"

	// ingressAuthResponseHeaders is the header list every gated Ingress in the
	// template forwards; hive-contribute carries the same one.
	ingressAuthResponseHeaders = "X-Hive-User,X-Hive-Role,X-Hive-Proxy-Auth"

	// contributeIngressCustomHTTPErrors is what hive-contribute intercepts:
	// the same two statuses as the page Ingress, and nothing a handler on
	// that prefix answers on purpose.
	contributeIngressCustomHTTPErrors = "502,503"
	// contributeIngressDefaultBackend is the error backend those statuses
	// are routed to, the same one hive and hive-api-xhr name.
	contributeIngressDefaultBackend = "hive-error-pages"

	// contributeIngressReconcileInterval throttles the sweep. The drift is
	// static — an Ingress either carries the annotations or it does not, and
	// a correctly provisioned one never loses them — so this is remediation,
	// not a hot path. Same window as the NET_ADMIN sweep.
	contributeIngressReconcileInterval = 15 * time.Minute

	// contributeIngressKubectlTimeout bounds each per-hive get/patch so one
	// unreachable cluster cannot stall the whole sweep.
	contributeIngressKubectlTimeout = 15 * time.Second
)

// contributeIngressAuthAnnotations is what the hive-contribute Ingress of
// hive `hiveID` must carry for /api/contribute/me to learn who is calling:
// the per-hive auth-url and the identity headers nginx copies back. These are
// the values k8sManifestTemplate renders from the same two inputs
// (TestContributeIngressReconcileMatchesTheTemplate pins that), so a spoke the
// sweep converges is indistinguishable from one provisioned after #7457.
func contributeIngressAuthAnnotations(hubURL, hiveID string) map[string]string {
	return map[string]string{
		ingressAuthURLAnnotation:             hubURL + "/api/saas/auth-check?hive=" + hiveID + "&uri=$request_uri",
		ingressAuthResponseHeadersAnnotation: ingressAuthResponseHeaders,
		ingressCustomHTTPErrorsAnnotation:    contributeIngressCustomHTTPErrors,
		ingressDefaultBackendAnnotation:      contributeIngressDefaultBackend,
	}
}

// terminalIngressAuthAnnotations is what the hive-terminal Ingress of hive
// `hiveID` must carry: the same per-hive auth-url and identity headers as
// hive-contribute, plus the auth-signin that bounces a signed-out browser to
// the hub login page. Pinned equal to the template by
// TestTerminalIngressReconcileMatchesTheTemplate.
func terminalIngressAuthAnnotations(hubURL, hiveID string) map[string]string {
	want := contributeIngressAuthAnnotations(hubURL, hiveID)
	want[ingressAuthSigninAnnotation] = hubURL + "/login?redirect=$scheme://$http_host$request_uri"
	// The error-interception pair is hive-contribute's (#12111); hive-terminal
	// does not carry it in the template, and the sweep must not add it.
	delete(want, ingressCustomHTTPErrorsAnnotation)
	delete(want, ingressDefaultBackendAnnotation)
	return want
}

// gatedIngressTarget names one hub-gated Ingress the sweep converges and the
// annotations it must carry for a given hub URL and hive.
type gatedIngressTarget struct {
	name string
	want func(hubURL, hiveID string) map[string]string
}

// gatedIngressTargets lists every Ingress the sweep reconciles, in sweep
// order. Adding a gated Ingress to k8sManifestTemplate means adding it here,
// or spokes provisioned before the change never converge.
func gatedIngressTargets() []gatedIngressTarget {
	return []gatedIngressTarget{
		{name: contributeIngressName, want: contributeIngressAuthAnnotations},
		{name: terminalIngressName, want: terminalIngressAuthAnnotations},
	}
}

// contributeIngressAnnotationPatch is the PURE reconcile decision: given the
// live Ingress as `kubectl get ingress -o json` prints it and the annotations
// it must carry, return the strategic-merge patch body that installs the
// missing or stale ones — or "" when the Ingress already carries every one,
// so a converged spoke is never patched. Only the annotations that differ are
// in the patch; a merge patch on metadata.annotations leaves every other key
// (cert-manager's issuer, the proxy timeouts, a vanity-host mirror's marks)
// untouched.
//
// An Ingress that does not parse is an error rather than a patch: patching
// blind onto an object the sweep could not read is how a typo becomes a
// fleet-wide outage.
func contributeIngressAnnotationPatch(raw []byte, want map[string]string) (string, error) {
	var obj struct {
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return "", fmt.Errorf("parsing ingress: %w", err)
	}
	drift := map[string]string{}
	for key, value := range want {
		if obj.Metadata.Annotations[key] != value {
			drift[key] = value
		}
	}
	if len(drift) == 0 {
		return "", nil
	}
	body, err := json.Marshal(map[string]any{
		"metadata": map[string]any{"annotations": drift},
	})
	if err != nil {
		return "", fmt.Errorf("encoding patch: %w", err)
	}
	return string(body), nil
}

// contributeIngressSweepEligible reports whether a hive should be examined.
// The only status excluded is "provisioning": its Ingress is being applied
// from the template right now and is born with the annotations. Every other
// status — including the unwritten "" most steady-state hives carry, and
// "available" placeholders, which must be right BEFORE they are claimed — is
// swept. See netAdminSweepEligible for why this is not a "running" check.
func contributeIngressSweepEligible(status string) bool {
	return strings.TrimSpace(status) != "provisioning"
}

// reconcileContributeIngressIfDue runs the sweep only if
// contributeIngressReconcileInterval has elapsed. Safe to call from the
// poller loop every tick; same shape and same guarding mutex as
// reconcileNetAdminIfDue — poller-loop-only state.
func (s *HubServer) reconcileContributeIngressIfDue() {
	s.clusterUnreachableMu.Lock()
	due := s.lastContributeIngressReconcile.IsZero() ||
		time.Since(s.lastContributeIngressReconcile) >= contributeIngressReconcileInterval
	if due {
		s.lastContributeIngressReconcile = time.Now()
	}
	s.clusterUnreachableMu.Unlock()
	if !due {
		return
	}
	s.reconcileContributeIngress()
}

// reconcileContributeIngress sweeps every hub-managed hosted hive on an nginx
// cluster and, for any whose live hive-contribute Ingress is missing the
// auth-url or auth-response-headers annotation (or carries a stale value),
// merge-patches the template's values on. Idempotent — a converged Ingress is
// a Debug-level no-op — and non-fatal on kubectl errors, which are retried
// on the next sweep. An annotation patch does not restart anything: nginx
// re-reads the Ingress and starts asking the hub on the next request.
func (s *HubServer) reconcileContributeIngress() {
	hives := listSaaSHives()
	hubURL := hubPublicURL()

	// Sweep accounting, so "the filter selected nobody" and "the fleet is
	// converged" are different, readable outcomes (the NET_ADMIN sweep
	// shipped with a filter that selected nothing and nobody could tell).
	considered := 0
	skippedByStatus := 0
	skippedNoIngress := 0
	converged := 0
	patched := 0
	failures := 0

	for _, h := range hives {
		if !contributeIngressSweepEligible(h.Status) {
			skippedByStatus++
			continue
		}
		cluster := s.clusterForHive(&h)
		if cluster == nil {
			continue
		}
		// An OpenShift-Route cluster has no nginx Ingress to annotate: the
		// template renders Routes there and /api/contribute has no auth-proxy
		// at all (see the IsNginxIngress conditional in k8sManifestTemplate).
		if cluster.IngressType == ingressTypeOpenShiftRoute {
			skippedNoIngress++
			continue
		}
		// A push-reported cluster is reached only by answering its outbound
		// heartbeat; the hub has no kubectl path into it.
		if !cluster.KubectlReachable() {
			skippedNoIngress++
			continue
		}
		// Skip clusters the hub just failed to dial — the same suppression the
		// upgrade and NET_ADMIN paths use, so one down cluster does not cost a
		// timeout per hive every sweep. Recovers on the next sweep after TTL.
		if s.clusterRecentlyUnreachable(cluster.ID) {
			continue
		}
		considered++

		ns := hostedNamespaceForHive(&h)
		if ns == "" {
			continue
		}

		for _, target := range gatedIngressTargets() {
			switch s.reconcileGatedIngress(&h, cluster, ns, target, hubURL) {
			case gatedIngressConverged:
				converged++
			case gatedIngressPatched:
				patched++
			case gatedIngressFailed:
				failures++
			}
		}
		if err := s.ensureAPIXHRIngress(cluster, ns, hubURL, h.ID); err != nil {
			failures++
			s.logger.Warn("API ingress reconcile failed", "hive_id", h.ID, "cluster", cluster.ID, "error", err)
		}
		// The ungated widget Ingress (widget_ingress_reconcile.go): without
		// it the widget read paths stay behind the auth-url gate and every
		// hub rollout window 500s the polling desktop widgets.
		if err := s.ensureWidgetIngress(cluster, ns, h.ID); err != nil {
			failures++
			s.logger.Warn("widget ingress reconcile failed", "hive_id", h.ID, "cluster", cluster.ID, "error", err)
		}
	}

	// A sweep that admitted no hives at all on a hub that hosts spokes is a
	// bug signal, not a quiet no-op — the condition that made the NET_ADMIN
	// lane dead code for its whole production life.
	if considered == 0 && len(hives) > 0 {
		s.logger.Warn("contribute ingress reconcile: selected NO hives — sweep is a no-op, /api/contribute/me stays 401 on drifted spokes",
			"hives_in_registry", len(hives), "skipped_by_status", skippedByStatus,
			"skipped_no_nginx_ingress", skippedNoIngress)
		return
	}
	// The per-sweep summary is Info only when the sweep changed or failed
	// something, so a converged fleet stays quiet.
	if patched > 0 || failures > 0 {
		s.logger.Info("contribute ingress reconcile sweep complete",
			"considered", considered, "converged", converged, "patched", patched,
			"failures", failures, "skipped_by_status", skippedByStatus,
			"skipped_no_nginx_ingress", skippedNoIngress)
	}
}

// gatedIngressOutcome is what reconcileGatedIngress did with one Ingress.
type gatedIngressOutcome int

const (
	// gatedIngressSkipped: the Ingress could not be read (missing, teardown,
	// transient kubectl error) — not counted, retried next sweep.
	gatedIngressSkipped gatedIngressOutcome = iota
	gatedIngressConverged
	gatedIngressPatched
	gatedIngressFailed
)

// reconcileGatedIngress reads one hub-gated Ingress of hive `h` in namespace
// `ns` and merge-patches on any annotation from target.want that is missing
// or stale. Non-fatal on kubectl errors; a patch failure arms the cluster's
// unreachable breaker so the rest of the sweep does not pay a timeout per hive.
func (s *HubServer) reconcileGatedIngress(h *SaaSHive, cluster *ClusterConfig, ns string, target gatedIngressTarget, hubURL string) gatedIngressOutcome {
	ctx, cancel := context.WithTimeout(context.Background(), contributeIngressKubectlTimeout)
	raw, err := kubectlForClusterContext(ctx, cluster, "get", "ingress", target.name,
		"-n", ns, "-o", "json").Output()
	cancel()
	if err != nil {
		// Ingress missing (a spoke that predates it entirely, or one
		// mid-teardown), cluster unreachable, or a transient kubectl error —
		// all non-fatal. Debug, and the next sweep retries.
		s.logger.Debug("gated ingress reconcile: could not read ingress",
			"hive_id", h.ID, "cluster", cluster.ID, "namespace", ns, "ingress", target.name, "error", err)
		return gatedIngressSkipped
	}
	s.markClusterReachable(cluster.ID)

	patch, perr := contributeIngressAnnotationPatch(raw, target.want(hubURL, h.ID))
	if perr != nil {
		s.logger.Warn("gated ingress reconcile: could not parse ingress — not patching blind",
			"hive_id", h.ID, "cluster", cluster.ID, "namespace", ns, "ingress", target.name, "error", perr)
		return gatedIngressFailed
	}
	if patch == "" {
		s.logger.Debug("gated ingress reconcile: ingress already carries the auth annotations",
			"hive_id", h.ID, "cluster", cluster.ID, "ingress", target.name)
		return gatedIngressConverged
	}

	pctx, pcancel := context.WithTimeout(context.Background(), contributeIngressKubectlTimeout)
	pout, perr := kubectlForClusterContext(pctx, cluster, "patch", "ingress", target.name,
		"-n", ns, "--type", "merge", "-p", patch).CombinedOutput()
	pcancel()
	if perr != nil {
		s.markClusterUnreachable(cluster.ID)
		s.logger.Warn("gated ingress reconcile: patch failed — will retry next sweep",
			"hive_id", h.ID, "cluster", cluster.ID, "namespace", ns, "ingress", target.name,
			"output", strings.TrimSpace(string(pout)), "error", perr)
		return gatedIngressFailed
	}
	s.markClusterReachable(cluster.ID)
	s.logger.Info("reconciled auth annotations onto gated ingress (#7517)",
		"hive_id", h.ID, "cluster", cluster.ID, "namespace", ns, "ingress", target.name)
	return gatedIngressPatched
}
