package config

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// hivecommons/hive#18524.
//
// src/deploy/hive-oke/acme-dns/ runs an internet-facing authoritative DNS
// server that cert-manager writes the hub wildcard certificate's DNS-01
// challenges into. These manifests are applied by hand, so nothing in CI ever
// renders them; these tests pin the properties that keep the server safe to
// expose and the renewal working.

const (
	acmeDNSZone        = "acme.hive.hivecommons.dev"
	acmeDNSReservedIP  = "129.80.107.104"
	acmeDNSPort        = 53
	acmeDNSTSIGKeyName = "acme-dns-tsig"
	// The LKE cluster's own key, limited to its one challenge name.
	acmeDNSLKETSIGKeyName = "acme-dns-tsig-lke"
	// Longest negative-caching TTL (SOA minimum) that still lets a resolver
	// that cached NXDOMAIN before cert-manager wrote the TXT see it quickly.
	acmeDNSMaxNegativeTTL = 300
)

func acmeDNSDir() string {
	return filepath.Join("..", "..", "deploy", "hive-oke", "acme-dns")
}

func acmeDNSRead(t *testing.T, rel string) string {
	t.Helper()
	path := filepath.Join(acmeDNSDir(), rel)
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(body)
}

// acmeDNSDocs parses every YAML document in a file.
func acmeDNSDocs(t *testing.T, rel string) []map[string]any {
	t.Helper()
	dec := yaml.NewDecoder(strings.NewReader(acmeDNSRead(t, rel)))
	var docs []map[string]any
	for {
		var doc map[string]any
		if err := dec.Decode(&doc); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatalf("%s is not valid YAML: %v", rel, err)
		}
		if doc != nil {
			docs = append(docs, doc)
		}
	}
	return docs
}

func acmeDNSOne(t *testing.T, rel, kind string) map[string]any {
	t.Helper()
	for _, d := range acmeDNSDocs(t, rel) {
		if d["kind"] == kind {
			return d
		}
	}
	t.Fatalf("%s has no %s", rel, kind)
	return nil
}

// acmeDig walks nested maps by key; a missing key or a non-map yields nil.
func acmeDig(v any, keys ...string) any {
	for _, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

func acmeList(v any) []any {
	l, ok := v.([]any)
	if !ok {
		return nil
	}
	return l
}

func acmeStr(v any) string {
	s, ok := v.(string)
	if !ok {
		return ""
	}
	return s
}

func acmeInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case string:
		i, err := strconv.Atoi(n)
		if err != nil {
			return -1
		}
		return i
	}
	return -1
}

func TestAcmeDNSKustomizationListsServerResourcesAndNoSecret(t *testing.T) {
	k := acmeDNSDocs(t, "kustomization.yaml")[0]
	var got []string
	for _, r := range acmeList(k["resources"]) {
		got = append(got, acmeStr(r))
	}
	want := []string{"namespace.yaml", "configmap.yaml", "deployment.yaml", "service.yaml", "networkpolicy.yaml"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("kustomization resources = %v, want %v (the issuers and the test Certificate are applied separately, the Secrets never)", got, want)
	}
	for _, r := range got {
		for _, d := range acmeDNSDocs(t, r) {
			if d["kind"] == "Secret" {
				t.Errorf("%s holds a Secret: the TSIG key must be created by hand, never committed", r)
			}
		}
	}
}

func TestAcmeDNSNoKeyMaterialCommitted(t *testing.T) {
	// A real HMAC-SHA256 TSIG secret is 44 base64 characters; the template
	// carries a placeholder only.
	keyLike := regexp.MustCompile(`secret:\s*"?[A-Za-z0-9+/]{40,}={0,2}"?\s*$`)
	err := filepath.Walk(acmeDNSDir(), func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		body, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		for i, line := range strings.Split(string(body), "\n") {
			if keyLike.MatchString(line) {
				t.Errorf("%s:%d looks like a committed TSIG secret", path, i+1)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	tmpl := acmeDNSRead(t, "secret.example.yaml")
	if strings.Count(tmpl, "REPLACE_WITH_BASE64_KEY") != 2 {
		t.Error("secret.example.yaml must carry the placeholder in both Secrets")
	}
}

func TestAcmeDNSDeploymentHardenedAndPinnedMultiArch(t *testing.T) {
	d := acmeDNSOne(t, "deployment.yaml", "Deployment")
	if r := acmeInt(acmeDig(d, "spec", "replicas")); r != 1 {
		t.Errorf("replicas = %d, want 1 (in-memory zone, one pod behind the reserved IP)", r)
	}
	pod := acmeDig(d, "spec", "template", "spec")
	if acmeDig(pod, "automountServiceAccountToken") != false {
		t.Error("automountServiceAccountToken must be false")
	}
	psc := acmeDig(pod, "securityContext")
	if acmeDig(psc, "runAsNonRoot") != true {
		t.Error("pod must set runAsNonRoot: true")
	}
	if uid := acmeInt(acmeDig(psc, "runAsUser")); uid <= 0 {
		t.Errorf("pod runAsUser = %d, want a non-root uid", uid)
	}
	if acmeStr(acmeDig(psc, "seccompProfile", "type")) != "RuntimeDefault" {
		t.Error("pod must use the RuntimeDefault seccomp profile")
	}
	for _, s := range acmeList(acmeDig(psc, "sysctls")) {
		if name := acmeStr(acmeDig(s, "name")); name != "net.ipv4.ip_unprivileged_port_start" {
			t.Errorf("unexpected sysctl %q (only the safe unprivileged-port sysctl is needed)", name)
		}
		if p := acmeInt(acmeDig(s, "value")); p < 0 || p > acmeDNSPort {
			t.Errorf("ip_unprivileged_port_start = %d, must be <= %d so knotd can bind it", p, acmeDNSPort)
		}
	}

	digestRef := regexp.MustCompile(`^[a-z0-9./-]+:[A-Za-z0-9._-]+@sha256:[a-f0-9]{64}$`)
	var images []string
	containers := append(acmeList(acmeDig(pod, "initContainers")), acmeList(acmeDig(pod, "containers"))...)
	if len(containers) == 0 {
		t.Fatal("deployment has no containers")
	}
	for _, c := range containers {
		name := acmeStr(acmeDig(c, "name"))
		img := acmeStr(acmeDig(c, "image"))
		images = append(images, img)
		if !digestRef.MatchString(img) {
			t.Errorf("container %s image %q must be pinned by tag@sha256 digest", name, img)
		}
		sc := acmeDig(c, "securityContext")
		if acmeDig(sc, "allowPrivilegeEscalation") != false {
			t.Errorf("container %s must set allowPrivilegeEscalation: false", name)
		}
		if acmeDig(sc, "readOnlyRootFilesystem") != true {
			t.Errorf("container %s must set readOnlyRootFilesystem: true", name)
		}
		if drop := acmeList(acmeDig(sc, "capabilities", "drop")); len(drop) != 1 || acmeStr(drop[0]) != "ALL" {
			t.Errorf("container %s must drop ALL capabilities, got %v", name, drop)
		}
		if add := acmeList(acmeDig(sc, "capabilities", "add")); len(add) != 0 {
			t.Errorf("container %s adds capabilities %v; none are needed", name, add)
		}
		for _, kind := range []string{"requests", "limits"} {
			for _, res := range []string{"cpu", "memory"} {
				if acmeDig(c, "resources", kind, res) == nil {
					t.Errorf("container %s must set resources.%s.%s", name, kind, res)
				}
			}
		}
	}
	for _, img := range images[1:] {
		if img != images[0] {
			t.Errorf("all containers must use one image reference, got %v", images)
		}
	}
	// The pin must be the multi-arch INDEX digest (the hub runs ARM nodes);
	// the deployment comment records how to check it, and this keeps the
	// comment and the pin about the same reference.
	if !strings.Contains(acmeDNSRead(t, "deployment.yaml"), "linux/arm64") {
		t.Error("deployment.yaml must document that the pinned digest is the multi-arch index including linux/arm64")
	}
}

func TestAcmeDNSServiceIsPublicNLBOnReservedIPPort53(t *testing.T) {
	s := acmeDNSOne(t, "service.yaml", "Service")
	if acmeStr(acmeDig(s, "spec", "type")) != "LoadBalancer" {
		t.Fatal("Service must be type LoadBalancer")
	}
	if ip := acmeStr(acmeDig(s, "spec", "loadBalancerIP")); ip != acmeDNSReservedIP {
		t.Errorf("loadBalancerIP = %q, want the reserved %s", ip, acmeDNSReservedIP)
	}
	if acmeStr(acmeDig(s, "spec", "externalTrafficPolicy")) != "Local" {
		t.Error("externalTrafficPolicy must be Local (only the node running the pod may pass the health check)")
	}
	ann := acmeDig(s, "metadata", "annotations")
	wantAnn := map[string]string{
		"oci.oraclecloud.com/load-balancer-type":                                  "nlb",
		"oci-network-load-balancer.oraclecloud.com/security-list-management-mode": "None",
		"oci-network-load-balancer.oraclecloud.com/is-preserve-source":            "false",
	}
	for k, v := range wantAnn {
		if got := acmeStr(acmeDig(ann, k)); got != v {
			t.Errorf("annotation %s = %q, want %q", k, got, v)
		}
	}
	protos := map[string]bool{}
	for _, p := range acmeList(acmeDig(s, "spec", "ports")) {
		if acmeInt(acmeDig(p, "port")) != acmeDNSPort || acmeInt(acmeDig(p, "targetPort")) != acmeDNSPort {
			t.Errorf("Service exposes a port other than %d: %v", acmeDNSPort, p)
		}
		protos[acmeStr(acmeDig(p, "protocol"))] = true
	}
	if !protos["UDP"] || !protos["TCP"] || len(protos) != 2 {
		t.Errorf("Service must expose 53 on exactly UDP and TCP, got %v", protos)
	}
}

func TestAcmeDNSNetworkPolicyAllowsOnlyDNSInAndNothingOut(t *testing.T) {
	np := acmeDNSOne(t, "networkpolicy.yaml", "NetworkPolicy")
	if acmeStr(acmeDig(np, "spec", "podSelector", "matchLabels", "app")) != "acme-dns" {
		t.Error("NetworkPolicy must select app=acme-dns")
	}
	types := map[string]bool{}
	for _, pt := range acmeList(acmeDig(np, "spec", "policyTypes")) {
		types[acmeStr(pt)] = true
	}
	if !types["Ingress"] || !types["Egress"] {
		t.Errorf("policyTypes must include Ingress and Egress, got %v", types)
	}
	if e := acmeList(acmeDig(np, "spec", "egress")); len(e) != 0 {
		t.Errorf("egress must be empty (Knot needs no egress), got %v", e)
	}
	rules := acmeList(acmeDig(np, "spec", "ingress"))
	if len(rules) == 0 {
		t.Fatal("ingress must allow DNS")
	}
	protos := map[string]bool{}
	for _, r := range rules {
		ports := acmeList(acmeDig(r, "ports"))
		if len(ports) == 0 {
			t.Error("an ingress rule without ports allows every port")
		}
		for _, p := range ports {
			if acmeInt(acmeDig(p, "port")) != acmeDNSPort {
				t.Errorf("ingress allows port %v, only %d is permitted", acmeDig(p, "port"), acmeDNSPort)
			}
			protos[acmeStr(acmeDig(p, "protocol"))] = true
		}
	}
	if !protos["UDP"] || !protos["TCP"] {
		t.Errorf("ingress must allow 53 on UDP and TCP, got %v", protos)
	}
}

// acmeKnotConfig returns the parsed knot.conf and the zone file from the ConfigMap.
func acmeKnotConfig(t *testing.T) (map[string]any, string) {
	t.Helper()
	cm := acmeDNSOne(t, "configmap.yaml", "ConfigMap")
	raw := acmeStr(acmeDig(cm, "data", "knot.conf"))
	var conf map[string]any
	if err := yaml.Unmarshal([]byte(raw), &conf); err != nil {
		t.Fatalf("knot.conf must parse (Knot's config is YAML): %v", err)
	}
	return conf, acmeStr(acmeDig(cm, "data", acmeDNSZone+".zone"))
}

func TestAcmeDNSKnotServesOnlyTheZoneWithScopedTSIGUpdates(t *testing.T) {
	conf, zone := acmeKnotConfig(t)

	zones := acmeList(conf["zone"])
	if len(zones) != 1 || acmeStr(acmeDig(zones[0], "domain")) != acmeDNSZone {
		t.Fatalf("Knot must serve exactly %s, got %v", acmeDNSZone, zones)
	}
	if got := acmeDig(zones[0], "acl"); !reflect.DeepEqual(got, []any{"acme-update", "acme-update-lke"}) {
		t.Errorf("zone acl = %v, want the two update ACLs only (no transfer ACL)", got)
	}
	acls := acmeList(conf["acl"])
	if len(acls) != 2 {
		t.Fatalf("want exactly two ACLs, got %v", acls)
	}
	// The LKE cluster's key may write TXT on its own challenge name only.
	wantLKE := map[string]any{
		"id": "acme-update-lke", "key": acmeDNSLKETSIGKeyName, "action": "update",
		"update-type": []any{"TXT"}, "update-owner": "name", "update-owner-match": "equal",
		"update-owner-name": []any{"lke-hive"},
	}
	if !reflect.DeepEqual(acls[1], any(wantLKE)) {
		t.Errorf("LKE ACL = %v, want %v", acls[1], wantLKE)
	}
	acl := acls[0]
	if acmeStr(acmeDig(acl, "key")) != acmeDNSTSIGKeyName {
		t.Errorf("update ACL key = %v, want %s", acmeDig(acl, "key"), acmeDNSTSIGKeyName)
	}
	if acmeStr(acmeDig(acl, "action")) != "update" {
		t.Errorf("ACL action = %v, want update only", acmeDig(acl, "action"))
	}
	if ut := acmeList(acmeDig(acl, "update-type")); len(ut) != 1 || acmeStr(ut[0]) != "TXT" {
		t.Errorf("update-type = %v, want [TXT]", ut)
	}
	if acmeStr(acmeDig(acl, "update-owner")) != "name" || acmeStr(acmeDig(acl, "update-owner-match")) != "equal" {
		t.Error("ACL must restrict owners with update-owner: name and update-owner-match: equal")
	}
	var owners []string
	for _, o := range acmeList(acmeDig(acl, "update-owner-name")) {
		owners = append(owners, acmeStr(o))
	}
	sort.Strings(owners)
	if want := acmeDNSCNAMETargets(t); !reflect.DeepEqual(owners, want) {
		t.Errorf("update-owner-name = %v, want exactly the README CNAME targets %v", owners, want)
	}
	if !strings.Contains(acmeStr(conf["include"]), "/secret/") {
		t.Error("the TSIG key must come from the mounted Secret, not the ConfigMap")
	}
	if _, inline := conf["key"]; inline {
		t.Error("knot.conf must not define the TSIG key inline")
	}

	soa := regexp.MustCompile(`IN SOA ns-acme\.hive\.hivecommons\.dev\. \S+ \( (\d+) (\d+) (\d+) (\d+) (\d+) \)`).FindStringSubmatch(zone)
	if soa == nil {
		t.Fatalf("zone file must have an SOA with MNAME ns-acme.hive.hivecommons.dev., got:\n%s", zone)
	}
	if neg, _ := strconv.Atoi(soa[5]); neg > acmeDNSMaxNegativeTTL {
		t.Errorf("negative TTL (SOA minimum) = %d, want <= %d", neg, acmeDNSMaxNegativeTTL)
	}
	if !regexp.MustCompile(`(?m)^@\s+IN NS\s+ns-acme\.hive\.hivecommons\.dev\.$`).MatchString(zone) {
		t.Error("zone file must have NS ns-acme.hive.hivecommons.dev.")
	}
}

// acmeDNSCNAMETargets returns the zone-relative CNAME targets from the
// README's record table (the records the parent zone holds), sorted.
func acmeDNSCNAMETargets(t *testing.T) []string {
	t.Helper()
	row := regexp.MustCompile("(?m)^\\|\\s*CNAME\\s*\\|\\s*`_acme-challenge\\.[a-z0-9.-]+`\\s*\\|\\s*`([a-z0-9-]+)\\." + regexp.QuoteMeta(acmeDNSZone) + "`\\s*\\|")
	var out []string
	for _, m := range row.FindAllStringSubmatch(acmeDNSRead(t, "README.md"), -1) {
		out = append(out, m[1])
	}
	if len(out) == 0 {
		t.Fatal("README.md has no CNAME rows into the delegated zone")
	}
	sort.Strings(out)
	return out
}

func TestAcmeDNSClusterIssuersShareTheRFC2136Solver(t *testing.T) {
	t.Run("hub", func(t *testing.T) { checkAcmeDNSIssuers(t, "cert-manager", acmeDNSTSIGKeyName) })
	t.Run("lke", func(t *testing.T) { checkAcmeDNSIssuers(t, "lke", acmeDNSLKETSIGKeyName) })
}

// checkAcmeDNSIssuers checks one cluster's production and staging issuers.
func checkAcmeDNSIssuers(t *testing.T, dir, keyName string) {
	t.Helper()
	cases := map[string]struct {
		file, server string
	}{
		"letsencrypt-rfc2136":         {dir + "/clusterissuer-letsencrypt-rfc2136.yaml", "https://acme-v02.api.letsencrypt.org/directory"},
		"letsencrypt-rfc2136-staging": {dir + "/clusterissuer-letsencrypt-rfc2136-staging.yaml", "https://acme-staging-v02.api.letsencrypt.org/directory"},
	}
	var solvers []any
	for name, c := range cases {
		ci := acmeDNSOne(t, c.file, "ClusterIssuer")
		if got := acmeStr(acmeDig(ci, "metadata", "name")); got != name {
			t.Errorf("%s: name = %q, want %q", c.file, got, name)
		}
		if got := acmeStr(acmeDig(ci, "spec", "acme", "server")); got != c.server {
			t.Errorf("%s: ACME server = %q, want %q", name, got, c.server)
		}
		s := acmeList(acmeDig(ci, "spec", "acme", "solvers"))
		if len(s) != 1 {
			t.Fatalf("%s: want exactly one solver, got %d", name, len(s))
		}
		sol := s[0]
		if acmeStr(acmeDig(sol, "dns01", "cnameStrategy")) != "Follow" {
			t.Errorf("%s: dns01.cnameStrategy must be Follow", name)
		}
		r := acmeDig(sol, "dns01", "rfc2136")
		if got := acmeStr(acmeDig(r, "nameserver")); got != acmeDNSReservedIP+":"+strconv.Itoa(acmeDNSPort) {
			t.Errorf("%s: nameserver = %q", name, got)
		}
		if acmeStr(acmeDig(r, "tsigKeyName")) != keyName || acmeStr(acmeDig(r, "tsigAlgorithm")) != "HMACSHA256" {
			t.Errorf("%s: TSIG key name/algorithm must be %s/HMACSHA256", name, keyName)
		}
		if acmeStr(acmeDig(r, "tsigSecretSecretRef", "name")) != keyName || acmeStr(acmeDig(r, "tsigSecretSecretRef", "key")) != "tsig-secret" {
			t.Errorf("%s: tsigSecretSecretRef must be %s/tsig-secret", name, keyName)
		}
		if acmeDig(sol, "selector", "dnsZones") != nil {
			t.Errorf("%s: selector.dnsZones matches every name under a zone, including ones with no CNAME; use dnsNames", name)
		}
		names := acmeList(acmeDig(sol, "selector", "dnsNames"))
		if len(names) == 0 {
			t.Errorf("%s: solver must be limited by selector.dnsNames to the delegated names", name)
		}
		readme := acmeDNSRead(t, "README.md")
		for _, n := range names {
			host := strings.TrimPrefix(acmeStr(n), "*.")
			if !strings.Contains(readme, "`_acme-challenge."+host+"`") {
				t.Errorf("%s: selector name %v validates at _acme-challenge.%s, which has no CNAME into the delegated zone", name, n, host)
			}
		}
		solvers = append(solvers, sol)
	}
	if !reflect.DeepEqual(solvers[0], solvers[1]) {
		t.Error("production and staging issuers must carry an identical solver, so the staging test proves the production path")
	}
}

func TestAcmeDNSStagingTestCertificateUsesOnlyDelegatedChallengeNames(t *testing.T) {
	c := acmeDNSOne(t, "test/certificate-staging.yaml", "Certificate")
	if acmeStr(acmeDig(c, "spec", "issuerRef", "name")) != "letsencrypt-rfc2136-staging" {
		t.Error("the test Certificate must use the STAGING issuer")
	}
	if ns := acmeStr(acmeDig(c, "metadata", "namespace")); ns == "hive-hub" {
		t.Error("the test Certificate must not live in hive-hub next to the production Secret")
	}
	// The parent label of each name is where its challenge lives; each must
	// have a README CNAME row.
	readme := acmeDNSRead(t, "README.md")
	for _, n := range acmeList(acmeDig(c, "spec", "dnsNames")) {
		challengeHost := strings.TrimPrefix(acmeStr(n), "*.")
		if !strings.Contains(readme, "`_acme-challenge."+challengeHost+"`") {
			t.Errorf("dnsName %v validates at _acme-challenge.%s, which has no CNAME into the delegated zone", n, challengeHost)
		}
	}
}
