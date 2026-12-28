package hub

import (
	"bytes"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Paths of the copy-transport manifests (#19621, #19694), relative to this
// package.
const (
	copyAdmissionPath = "../../deploy/k8s/sandbox-job-copy-admission.yaml"
	copyRBACPath      = "../../deploy/k8s/sandbox-job-copy-rbac.yaml"
	// hiveSALabel is the namespace label whose value names hive's service
	// account; the admission policy matches by it instead of a fixed name.
	hiveSALabel = "hivecommons.dev/service-account"
)

// k8sDoc is the part of a manifest these tests read.
type k8sDoc struct {
	Kind     string `yaml:"kind"`
	Metadata struct {
		Name string `yaml:"name"`
	} `yaml:"metadata"`
	Rules []struct {
		APIGroups []string `yaml:"apiGroups"`
		Resources []string `yaml:"resources"`
		Verbs     []string `yaml:"verbs"`
	} `yaml:"rules"`
	Spec struct {
		PolicyName        string   `yaml:"policyName"`
		FailurePolicy     string   `yaml:"failurePolicy"`
		ValidationActions []string `yaml:"validationActions"`
		MatchResources    struct {
			NamespaceSelector struct {
				MatchLabels      map[string]string `yaml:"matchLabels"`
				MatchExpressions []struct {
					Key      string `yaml:"key"`
					Operator string `yaml:"operator"`
				} `yaml:"matchExpressions"`
			} `yaml:"namespaceSelector"`
		} `yaml:"matchResources"`
		MatchConstraints struct {
			ResourceRules []struct {
				Resources  []string `yaml:"resources"`
				Operations []string `yaml:"operations"`
			} `yaml:"resourceRules"`
		} `yaml:"matchConstraints"`
		MatchConditions []struct {
			Expression string `yaml:"expression"`
		} `yaml:"matchConditions"`
		Variables []struct {
			Name       string `yaml:"name"`
			Expression string `yaml:"expression"`
		} `yaml:"variables"`
		Validations []struct {
			Expression string `yaml:"expression"`
		} `yaml:"validations"`
	} `yaml:"spec"`
}

func parseDocs(t *testing.T, raw []byte, what string) []k8sDoc {
	t.Helper()
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	var docs []k8sDoc
	for {
		var d k8sDoc
		err := dec.Decode(&d)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("parse %s: %v", what, err)
		}
		docs = append(docs, d)
	}
	return docs
}

func readDocs(t *testing.T, path string) []k8sDoc {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return parseDocs(t, raw, path)
}

func docOfKind(t *testing.T, docs []k8sDoc, kind, name string) k8sDoc {
	t.Helper()
	for _, d := range docs {
		if d.Kind == kind && (name == "" || d.Metadata.Name == name) {
			return d
		}
	}
	t.Fatalf("no %s %q in manifest", kind, name)
	return k8sDoc{}
}

// TestCopyAdmissionPolicyEnforcesForAnyHiveServiceAccount (#19694 review): the
// admission policy that guards the copy Role is enforcing, and it matches the
// namespace's hive service account through a namespace label, not one
// hard-coded system:serviceaccount:hive:hive that other spokes never match.
func TestCopyAdmissionPolicyEnforcesForAnyHiveServiceAccount(t *testing.T) {
	raw, err := os.ReadFile(copyAdmissionPath)
	if err != nil {
		t.Fatalf("read %s: %v", copyAdmissionPath, err)
	}
	if strings.Contains(string(raw), "system:serviceaccount:hive:") {
		t.Error("the admission policy hard-codes a service account in the hive namespace; match it through the namespace label")
	}
	docs := parseDocs(t, raw, copyAdmissionPath)
	policy := docOfKind(t, docs, "ValidatingAdmissionPolicy", "")
	binding := docOfKind(t, docs, "ValidatingAdmissionPolicyBinding", "")

	if binding.Spec.PolicyName != policy.Metadata.Name {
		t.Errorf("binding policyName = %q, want %q", binding.Spec.PolicyName, policy.Metadata.Name)
	}
	if !slices.Equal(binding.Spec.ValidationActions, []string{"Deny"}) {
		t.Errorf("binding validationActions = %v, want [Deny]: Audit and Warn alone block nothing", binding.Spec.ValidationActions)
	}
	if policy.Spec.FailurePolicy != "Fail" {
		t.Errorf("failurePolicy = %q, want Fail", policy.Spec.FailurePolicy)
	}

	// The binding selects namespaces by the label, not by a fixed name.
	sel := binding.Spec.MatchResources.NamespaceSelector
	if _, byName := sel.MatchLabels["kubernetes.io/metadata.name"]; byName {
		t.Error("binding selects one namespace by name; select by the service-account label instead")
	}
	labelled := false
	for _, e := range sel.MatchExpressions {
		if e.Key == hiveSALabel && e.Operator == "Exists" {
			labelled = true
		}
	}
	if !labelled {
		t.Errorf("binding namespaceSelector = %+v, want %s Exists", sel, hiveSALabel)
	}

	// The service account is derived from the namespace hive runs in (the
	// annotated namespace when the kick Jobs run elsewhere, #27248, this
	// namespace otherwise) and the namespace label, and every validation
	// applies only to requests from it.
	var user, hiveNS string
	for _, v := range policy.Spec.Variables {
		switch v.Name {
		case "hiveUser":
			user = v.Expression
		case "hiveNamespace":
			hiveNS = v.Expression
		}
	}
	for _, want := range []string{"variables.hiveNamespace", "namespaceObject.metadata.labels['" + hiveSALabel + "']"} {
		if !strings.Contains(user, want) {
			t.Errorf("hiveUser = %q, want it built from %s", user, want)
		}
	}
	for _, want := range []string{"variables.annotatedHiveNamespace", "namespaceObject.metadata.name"} {
		if !strings.Contains(hiveNS, want) {
			t.Errorf("hiveNamespace = %q, want the annotated hive namespace with a fallback to %s", hiveNS, want)
		}
	}
	if len(policy.Spec.Validations) == 0 {
		t.Fatal("policy has no validations")
	}
	for i, v := range policy.Spec.Validations {
		if !strings.HasPrefix(strings.TrimSpace(v.Expression), "!variables.fromHive ||") {
			t.Errorf("validation %d = %q, want it scoped to hive's service account", i, v.Expression)
		}
	}

	// Secrets: CREATE and DELETE only, so the hive-secrets-writer patch of
	// hive-secrets (an UPDATE) is never matched; DELETE is matched to deny it.
	for _, r := range policy.Spec.MatchConstraints.ResourceRules {
		if slices.Contains(r.Resources, "secrets") {
			if !slices.Equal(r.Operations, []string{"CREATE", "DELETE"}) {
				t.Errorf("secrets operations = %v, want [CREATE DELETE]", r.Operations)
			}
		}
	}
	all := string(raw)
	for _, want := range []string{"object.metadata.ownerReferences", "p.port == 8477", "object.spec.template == oldObject.spec.template"} {
		if !strings.Contains(all, want) {
			t.Errorf("policy does not check %q", want)
		}
	}
}

// copyRoleVerbs returns resource -> verbs of the hive-sandbox-jobs-copy Role.
func copyRoleVerbs(t *testing.T, docs []k8sDoc) map[string][]string {
	t.Helper()
	role := docOfKind(t, docs, "Role", "hive-sandbox-jobs-copy")
	got := map[string][]string{}
	for _, r := range role.Rules {
		for _, res := range r.Resources {
			got[res] = append(got[res], r.Verbs...)
		}
	}
	return got
}

// wantCopyRoleVerbs is everything the copy transport needs and nothing else:
// the Secret and the policy are owned by the Job and garbage-collected with
// it, so there is no delete (or read) on either.
var wantCopyRoleVerbs = map[string][]string{
	"jobs":            {"patch"},
	"secrets":         {"create"},
	"networkpolicies": {"create"},
}

func assertCopyRoleVerbs(t *testing.T, what string, got map[string][]string) {
	t.Helper()
	if len(got) != len(wantCopyRoleVerbs) {
		t.Errorf("%s grants %v, want exactly %v", what, got, wantCopyRoleVerbs)
	}
	for res, want := range wantCopyRoleVerbs {
		if !slices.Equal(got[res], want) {
			t.Errorf("%s %s verbs = %v, want %v", what, res, got[res], want)
		}
	}
}

// TestCopyRoleGrantsOnlyWhatCopyModeUses (#19694 review): no namespace-wide
// delete on Secrets or NetworkPolicies, in the kustomize sample and in the
// Role the hub provisions.
func TestCopyRoleGrantsOnlyWhatCopyModeUses(t *testing.T) {
	assertCopyRoleVerbs(t, copyRBACPath, copyRoleVerbs(t, readDocs(t, copyRBACPath)))

	var hubRole string
	for _, doc := range strings.Split(k8sManifestTemplate, "\n---\n") {
		if strings.Contains(doc, "kind: Role\n") && strings.Contains(doc, "name: hive-sandbox-jobs-copy\n") {
			hubRole = doc
		}
	}
	if hubRole == "" {
		t.Fatal("the hub manifest template has no hive-sandbox-jobs-copy Role")
	}
	hubRole = strings.ReplaceAll(hubRole, "{{.Namespace}}", "ns")
	assertCopyRoleVerbs(t, "hub hive-sandbox-jobs-copy Role", copyRoleVerbs(t, parseDocs(t, []byte(hubRole), "hub template")))
}

// claimNetworkNoneRBACPath is the claim-only Role for network: none (#19971).
const claimNetworkNoneRBACPath = "../../deploy/k8s/sandbox-job-claim-netnone-rbac.yaml"

// wantClaimNetworkNoneRoleVerbs is everything claim plus network: none needs
// and nothing else: its deny-all policy is owned by the Job, so there is no
// delete on networkpolicies, and it creates no Secret.
var wantClaimNetworkNoneRoleVerbs = map[string][]string{
	"jobs":            {"patch"},
	"networkpolicies": {"create"},
}

// claimNetworkNoneRoleGroups is the API group of each resource the claim Role
// grants.
var claimNetworkNoneRoleGroups = map[string]string{
	"jobs":            "batch",
	"networkpolicies": "networking.k8s.io",
}

// TestClaimNetworkNoneRoleGrantsNoSecrets (#19971 review): claim plus
// network: none gets its own Role, narrower than the copy Role, so a claim
// spoke never binds the copy Role's namespace-wide Secret create without the
// copy admission policy that limits it.
func TestClaimNetworkNoneRoleGrantsNoSecrets(t *testing.T) {
	docs := readDocs(t, claimNetworkNoneRBACPath)
	assertClaimNetworkNoneRole(t, claimNetworkNoneRBACPath, docs)
	// docOfKind fails the test when the binding is missing.
	docOfKind(t, docs, "RoleBinding", "hive-sandbox-jobs-claim-netnone")

	var hubRole string
	for _, doc := range strings.Split(k8sManifestTemplate, "\n---\n") {
		// Top-level kind only: a RoleBinding's indented roleRef also reads
		// "kind: Role".
		if (strings.HasPrefix(doc, "kind: Role\n") || strings.Contains(doc, "\nkind: Role\n")) && strings.Contains(doc, "name: hive-sandbox-jobs-claim-netnone\n") {
			hubRole = doc
		}
	}
	if hubRole == "" {
		t.Fatal("the hub manifest template has no hive-sandbox-jobs-claim-netnone Role")
	}
	hubRole = strings.ReplaceAll(hubRole, "{{.Namespace}}", "ns")
	assertClaimNetworkNoneRole(t, "hub template", parseDocs(t, []byte(hubRole), "hub template"))
}

// TestClaimNetworkNoneRoleIsBoundOnEveryInstallPath (#19971 operator
// decision): no spoke binds the claim-only Role by hand. The kustomize base
// applies the manifest with its RoleBinding, and the hub template binds the
// Role to the same service account as hive-sandbox-jobs.
func TestClaimNetworkNoneRoleIsBoundOnEveryInstallPath(t *testing.T) {
	raw, err := os.ReadFile("../../deploy/k8s/kustomization.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var kust struct {
		Resources []string `yaml:"resources"`
	}
	if err := yaml.Unmarshal(raw, &kust); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(kust.Resources, "sandbox-job-claim-netnone-rbac.yaml") {
		t.Errorf("kustomization resources = %v, want sandbox-job-claim-netnone-rbac.yaml", kust.Resources)
	}
	if slices.Contains(kust.Resources, "sandbox-job-copy-rbac.yaml") {
		t.Error("the kustomize base applies the copy Role; it must stay opt-in behind its admission policy")
	}

	// The kustomize binding binds the claim Role to the same subjects as
	// hive-sandbox-jobs.
	type binding struct {
		Kind     string `yaml:"kind"`
		Metadata struct {
			Name string `yaml:"name"`
		} `yaml:"metadata"`
		RoleRef struct {
			Kind string `yaml:"kind"`
			Name string `yaml:"name"`
		} `yaml:"roleRef"`
		Subjects []struct {
			Kind      string `yaml:"kind"`
			Name      string `yaml:"name"`
			Namespace string `yaml:"namespace"`
		} `yaml:"subjects"`
	}
	readBindings := func(raw []byte, what string) map[string]binding {
		out := map[string]binding{}
		dec := yaml.NewDecoder(bytes.NewReader(raw))
		for {
			var b binding
			err := dec.Decode(&b)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("parse %s: %v", what, err)
			}
			if b.Kind == "RoleBinding" {
				out[b.Metadata.Name] = b
			}
		}
		return out
	}
	checkBindings := func(what string, got map[string]binding) {
		t.Helper()
		claim, ok := got["hive-sandbox-jobs-claim-netnone"]
		if !ok {
			t.Fatalf("%s does not bind hive-sandbox-jobs-claim-netnone", what)
		}
		if claim.RoleRef.Kind != "Role" || claim.RoleRef.Name != "hive-sandbox-jobs-claim-netnone" {
			t.Errorf("%s: claim binding roleRef = %+v, want Role hive-sandbox-jobs-claim-netnone", what, claim.RoleRef)
		}
		base, ok := got["hive-sandbox-jobs"]
		if !ok {
			t.Fatalf("%s does not bind hive-sandbox-jobs", what)
		}
		if len(claim.Subjects) == 0 || !slices.Equal(claim.Subjects, base.Subjects) {
			t.Errorf("%s: claim binding subjects %+v differ from hive-sandbox-jobs %+v", what, claim.Subjects, base.Subjects)
		}
		if _, ok := got["hive-sandbox-jobs-copy"]; ok {
			t.Errorf("%s binds the copy Role; it must stay opt-in behind its admission policy", what)
		}
	}
	var kustRaw []byte
	for _, f := range []string{"../../deploy/k8s/sandbox-job-rbac.yaml", claimNetworkNoneRBACPath} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		kustRaw = append(kustRaw, []byte("\n---\n")...)
		kustRaw = append(kustRaw, b...)
	}
	checkBindings("kustomize base", readBindings(kustRaw, "kustomize base"))

	hub := strings.NewReplacer("{{.Namespace}}", "ns", "{{- if .RequiresSCC}}\n", "", "  name: hive-sa\n{{- else}}\n", "", "{{- end}}\n", "").Replace(k8sManifestTemplate)
	var hubDocs []string
	for _, doc := range strings.Split(hub, "\n---\n") {
		if strings.Contains(doc, "kind: RoleBinding\n") && strings.Contains(doc, "hive-sandbox-jobs") {
			hubDocs = append(hubDocs, doc)
		}
	}
	checkBindings("hub template", readBindings([]byte(strings.Join(hubDocs, "\n---\n")), "hub template"))
}

func assertClaimNetworkNoneRole(t *testing.T, what string, docs []k8sDoc) {
	t.Helper()
	role := docOfKind(t, docs, "Role", "hive-sandbox-jobs-claim-netnone")
	got := map[string][]string{}
	for _, r := range role.Rules {
		for _, res := range r.Resources {
			got[res] = append(got[res], r.Verbs...)
			if want := claimNetworkNoneRoleGroups[res]; !slices.Equal(r.APIGroups, []string{want}) {
				t.Errorf("%s: claim network-none Role rule on %s has apiGroups %v, want [%q]", what, res, r.APIGroups, want)
			}
		}
	}
	if len(got) != len(wantClaimNetworkNoneRoleVerbs) {
		t.Errorf("%s: claim network-none Role grants %v, want exactly %v", what, got, wantClaimNetworkNoneRoleVerbs)
	}
	for res, want := range wantClaimNetworkNoneRoleVerbs {
		if !slices.Equal(got[res], want) {
			t.Errorf("%s: claim network-none Role %s verbs = %v, want %v", what, res, got[res], want)
		}
	}
	if _, ok := got["secrets"]; ok {
		t.Errorf("%s: claim network-none Role grants %v on secrets; claim mode creates no Secret", what, got["secrets"])
	}
}

// TestJobAdmissionPolicyIsEnforcing (#27248): the policy that limits the Jobs
// hive may create denies, fails closed, binds by the service-account namespace
// label like the copy policy, and checks only hive's service account.
func TestJobAdmissionPolicyIsEnforcing(t *testing.T) {
	docs := readDocs(t, "../../deploy/k8s/sandbox-job-admission.yaml")
	policy := docOfKind(t, docs, "ValidatingAdmissionPolicy", "hive-sandbox-jobs")
	binding := docOfKind(t, docs, "ValidatingAdmissionPolicyBinding", "")
	if binding.Spec.PolicyName != policy.Metadata.Name || !slices.Equal(binding.Spec.ValidationActions, []string{"Deny"}) || policy.Spec.FailurePolicy != "Fail" {
		t.Errorf("binding = %q %v, failurePolicy = %q; want %q [Deny] and Fail", binding.Spec.PolicyName, binding.Spec.ValidationActions, policy.Spec.FailurePolicy, policy.Metadata.Name)
	}
	sel := binding.Spec.MatchResources.NamespaceSelector.MatchExpressions
	if len(sel) != 1 || sel[0].Key != hiveSALabel || sel[0].Operator != "Exists" {
		t.Errorf("binding namespaceSelector = %+v, want %s Exists", sel, hiveSALabel)
	}
	rules := policy.Spec.MatchConstraints.ResourceRules
	if len(rules) != 1 || !slices.Equal(rules[0].Resources, []string{"jobs"}) || !slices.Equal(rules[0].Operations, []string{"CREATE", "UPDATE", "DELETE"}) {
		t.Errorf("resourceRules = %+v, want CREATE, UPDATE and DELETE of jobs", rules)
	}
	if len(policy.Spec.Validations) == 0 {
		t.Fatal("policy has no validations")
	}
	for i, v := range policy.Spec.Validations {
		if !strings.HasPrefix(strings.TrimSpace(v.Expression), "!variables.fromHive ||") {
			t.Errorf("validation %d = %q, want it scoped to hive's service account", i, v.Expression)
		}
	}
}
