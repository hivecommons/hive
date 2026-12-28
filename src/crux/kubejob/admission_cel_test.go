package kubejob

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"strings"
	"testing"

	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/ext"
	"gopkg.in/yaml.v3"

	"github.com/hivecommons/hive/crux/sandbox/substratebridge"
)

// copyAdmissionPolicyPath is the copy transport's admission policy, relative
// to this package (#19694).
const copyAdmissionPolicyPath = "../../deploy/k8s/sandbox-job-copy-admission.yaml"

const (
	celTestNamespace = "spoke"
	celTestSA        = "hive-sa"
	celTestJob       = "hive-kick-hive-deps-sandbox-1"
)

// admissionPolicy is the part of the ValidatingAdmissionPolicy the CEL test
// evaluates.
type admissionPolicy struct {
	Kind string `yaml:"kind"`
	Spec struct {
		Variables []struct {
			Name       string `yaml:"name"`
			Expression string `yaml:"expression"`
		} `yaml:"variables"`
		Validations []struct {
			Expression string `yaml:"expression"`
		} `yaml:"validations"`
	} `yaml:"spec"`
}

// loadAdmissionPrograms compiles every validation of the policy, with its
// variables inlined, against object, oldObject, request and namespaceObject.
// No variable name may be a prefix of another: they are inlined as text.
func loadAdmissionPrograms(t *testing.T, path string) []cel.Program {
	t.Helper()
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		t.Skipf("%s not present (crux tested outside the hive tree)", path)
	}
	if err != nil {
		t.Fatal(err)
	}
	var policy admissionPolicy
	for _, doc := range strings.Split(string(raw), "\n---\n") {
		var p admissionPolicy
		if err := yaml.Unmarshal([]byte(doc), &p); err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		if p.Kind == "ValidatingAdmissionPolicy" {
			policy = p
		}
	}
	if len(policy.Spec.Validations) == 0 {
		t.Fatal("no validations in the admission policy")
	}
	env, err := cel.NewEnv(
		cel.Variable("object", cel.DynType),
		cel.Variable("oldObject", cel.DynType),
		cel.Variable("request", cel.DynType),
		cel.Variable("namespaceObject", cel.DynType),
		// split, trim and substring, which Kubernetes offers to policies too.
		ext.Strings(),
	)
	if err != nil {
		t.Fatal(err)
	}
	inline := func(expr string) string {
		// Variables may name earlier ones; substitute until none is left.
		for i := 0; i < len(policy.Spec.Variables)+1 && strings.Contains(expr, "variables."); i++ {
			for _, v := range policy.Spec.Variables {
				expr = strings.ReplaceAll(expr, "variables."+v.Name, "("+v.Expression+")")
			}
		}
		return expr
	}
	var progs []cel.Program
	for i, v := range policy.Spec.Validations {
		expr := inline(v.Expression)
		if strings.Contains(expr, "variables.") {
			t.Fatalf("validation %d names an undefined variable: %s", i, v.Expression)
		}
		ast, iss := env.Compile(expr)
		if iss.Err() != nil {
			t.Fatalf("validation %d does not compile: %v\n%s", i, iss.Err(), v.Expression)
		}
		prg, err := env.Program(ast)
		if err != nil {
			t.Fatalf("validation %d: %v", i, err)
		}
		progs = append(progs, prg)
	}
	return progs
}

// asObject round-trips v through JSON, as the API server would see it, with
// integral numbers as ints.
func asObject(t *testing.T, v any) any {
	t.Helper()
	if v == nil {
		return nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return integral(out)
}

func integral(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			x[k] = integral(e)
		}
	case []any:
		for i, e := range x {
			x[i] = integral(e)
		}
	case float64:
		if x == math.Trunc(x) {
			return int64(x)
		}
	}
	return v
}

// admitted evaluates every validation; an evaluation error denies, as
// failurePolicy: Fail does.
func admitted(t *testing.T, progs []cel.Program, user, op, resource string, object, oldObject any) bool {
	t.Helper()
	return admittedIn(t, progs, nil, user, op, resource, object, oldObject)
}

// admittedIn is admitted in a namespace that carries annotations.
func admittedIn(t *testing.T, progs []cel.Program, annotations map[string]string, user, op, resource string, object, oldObject any) bool {
	t.Helper()
	nsMeta := map[string]any{
		"name":   celTestNamespace,
		"labels": map[string]any{"hivecommons.dev/service-account": celTestSA},
	}
	if annotations != nil {
		nsMeta["annotations"] = annotations
	}
	vars := map[string]any{
		"object":    asObject(t, object),
		"oldObject": asObject(t, oldObject),
		"request": map[string]any{
			"userInfo":  map[string]any{"username": user},
			"operation": op,
			"namespace": celTestNamespace,
			"resource":  map[string]any{"resource": resource},
		},
		"namespaceObject": map[string]any{"metadata": nsMeta},
	}
	for _, prg := range progs {
		out, _, err := prg.Eval(vars)
		if err != nil {
			return false
		}
		if ok, isBool := out.Value().(bool); !isBool || !ok {
			return false
		}
	}
	return true
}

// mutate returns a JSON copy of v after edit.
func mutate(t *testing.T, v any, edit func(m map[string]any)) map[string]any {
	t.Helper()
	m, _ := asObject(t, v).(map[string]any)
	edit(m)
	return m
}

func specOf(m map[string]any) map[string]any {
	s, _ := m["spec"].(map[string]any)
	return s
}

// TestCopyAdmissionPolicyCEL (#19694 review): the policy's CEL, never run on
// a cluster, admits every object hive actually sends on both transports and
// denies the abuses it claims to block.
func TestCopyAdmissionPolicyCEL(t *testing.T) {
	progs := loadAdmissionPrograms(t, copyAdmissionPolicyPath)
	hive := "system:serviceaccount:" + celTestNamespace + ":" + celTestSA
	plan := &copyPlan{token: "t", hiveLabels: map[string]string{"app": "hive"}}

	secret := plan.tokenSecret(celTestNamespace, celTestJob)
	ownedBy(secret, celTestJob, "uid-1")
	denyAll := denyAllPolicy(celTestNamespace, celTestJob)
	copyNone := denyAllPolicy(celTestNamespace, celTestJob)
	plan.allowBridgeIngress(copyNone)
	ingressOnly := plan.ingressOnlyPolicy(celTestNamespace, celTestJob)
	for _, p := range []map[string]any{copyNone, ingressOnly} {
		ownedBy(p, celTestJob, "uid-1")
	}
	job := (&Launcher{Options: Options{WorkspaceClaim: "hive-data"}}).manifest(celTestNamespace, celTestJob, "agents/sandbox/x", specFor("/data/agents/sandbox/x"))
	suspended := mutate(t, job, func(m map[string]any) { specOf(m)["suspend"] = true })
	resumed := mutate(t, job, func(m map[string]any) { specOf(m)["suspend"] = false })

	allow := []struct {
		name, op, resource string
		object, oldObject  any
	}{
		{"token Secret create", "CREATE", "secrets", secret, nil},
		{"claim deny-all policy create", "CREATE", "networkpolicies", denyAll, nil},
		{"copy network-none policy create", "CREATE", "networkpolicies", copyNone, nil},
		{"copy ingress-only policy create", "CREATE", "networkpolicies", ingressOnly, nil},
		{"claim policy delete", "DELETE", "networkpolicies", nil, denyAll},
		{"job resume", "UPDATE", "jobs", resumed, suspended},
	}
	for _, c := range allow {
		if !admitted(t, progs, hive, c.op, c.resource, c.object, c.oldObject) {
			t.Errorf("%s: denied, want admitted", c.name)
		}
	}

	deny := []struct {
		name, op, resource string
		object, oldObject  any
	}{
		{"Secret delete", "DELETE", "secrets", nil, secret},
		{"Secret without owner", "CREATE", "secrets", mutate(t, secret, func(m map[string]any) {
			delete(m["metadata"].(map[string]any), "ownerReferences")
		}), nil},
		{"service-account-token Secret", "CREATE", "secrets", mutate(t, secret, func(m map[string]any) { m["type"] = "kubernetes.io/service-account-token" }), nil},
		{"Secret not named hive-kick-*", "CREATE", "secrets", mutate(t, secret, func(m map[string]any) { m["metadata"].(map[string]any)["name"] = "hive-secrets" }), nil},
		{"Secret without hive's label", "CREATE", "secrets", mutate(t, secret, func(m map[string]any) { delete(m["metadata"].(map[string]any), "labels") }), nil},
		{"allow-all podSelector", "CREATE", "networkpolicies", mutate(t, ingressOnly, func(m map[string]any) { specOf(m)["podSelector"] = map[string]any{} }), nil},
		{"selector of another Job", "CREATE", "networkpolicies", mutate(t, ingressOnly, func(m map[string]any) {
			specOf(m)["podSelector"] = map[string]any{"matchLabels": map[string]any{jobLabel: "hive-kick-other"}}
		}), nil},
		{"egress rule", "CREATE", "networkpolicies", mutate(t, copyNone, func(m map[string]any) { specOf(m)["egress"] = []any{map[string]any{}} }), nil},
		{"egress-only policy", "CREATE", "networkpolicies", mutate(t, ingressOnly, func(m map[string]any) { specOf(m)["policyTypes"] = []any{"Egress"} }), nil},
		{"ingress from any pod", "CREATE", "networkpolicies", mutate(t, ingressOnly, func(m map[string]any) {
			specOf(m)["ingress"] = []any{map[string]any{"from": []any{map[string]any{"podSelector": map[string]any{}}}, "ports": []any{map[string]any{"port": substratebridge.DefaultPort}}}}
		}), nil},
		{"ingress from an ipBlock", "CREATE", "networkpolicies", mutate(t, ingressOnly, func(m map[string]any) {
			specOf(m)["ingress"] = []any{map[string]any{"from": []any{map[string]any{"ipBlock": map[string]any{"cidr": "0.0.0.0/0"}}}, "ports": []any{map[string]any{"port": substratebridge.DefaultPort}}}}
		}), nil},
		{"ingress with no ports", "CREATE", "networkpolicies", mutate(t, ingressOnly, func(m map[string]any) {
			specOf(m)["ingress"] = []any{map[string]any{"from": []any{map[string]any{"podSelector": map[string]any{"matchLabels": map[string]any{"app": "hive"}}}}}}
		}), nil},
		{"port range", "CREATE", "networkpolicies", mutate(t, ingressOnly, func(m map[string]any) {
			specOf(m)["ingress"].([]any)[0].(map[string]any)["ports"] = []any{map[string]any{"port": substratebridge.DefaultPort, "endPort": 65535}}
		}), nil},
		{"UDP port", "CREATE", "networkpolicies", mutate(t, ingressOnly, func(m map[string]any) {
			specOf(m)["ingress"].([]any)[0].(map[string]any)["ports"] = []any{map[string]any{"port": substratebridge.DefaultPort, "protocol": "UDP"}}
		}), nil},
		{"policy update", "UPDATE", "networkpolicies", ingressOnly, ingressOnly},
		{"policy delete not hive's", "DELETE", "networkpolicies", nil, mutate(t, denyAll, func(m map[string]any) { m["metadata"].(map[string]any)["name"] = "default-deny" })},
		{"job template change", "UPDATE", "jobs", mutate(t, resumed, func(m map[string]any) {
			specOf(m)["template"].(map[string]any)["spec"].(map[string]any)["hostNetwork"] = true
		}), suspended},
		{"job that was not suspended", "UPDATE", "jobs", resumed, resumed},
		{"job suspended by hive", "UPDATE", "jobs", suspended, resumed},
	}
	for _, c := range deny {
		if admitted(t, progs, hive, c.op, c.resource, c.object, c.oldObject) {
			t.Errorf("%s: admitted, want denied", c.name)
		}
	}

	// A Jobs namespace of its own (#27248): the annotation names hive's
	// namespace, hive's requests from there are the ones checked, and the
	// bridge rule may name that namespace in a namespaceSelector - nothing
	// else may carry one.
	cross := &copyPlan{token: "t", hiveLabels: map[string]string{"app": "hive"}, hiveNS: "hive", jobNS: celTestNamespace}
	crossPolicy := cross.ingressOnlyPolicy(celTestNamespace, celTestJob)
	ownedBy(crossPolicy, celTestJob, "uid-1")
	hiveElsewhere := "system:serviceaccount:hive:" + celTestSA
	nsAnn := map[string]string{"hivecommons.dev/sandbox-job-hive-namespace": "hive"}
	if !admittedIn(t, progs, nsAnn, hiveElsewhere, "CREATE", "networkpolicies", crossPolicy, nil) {
		t.Error("cross-namespace bridge policy: denied, want admitted")
	}
	if admittedIn(t, progs, nil, hive, "CREATE", "networkpolicies", crossPolicy, nil) {
		t.Error("cross-namespace bridge policy without the annotation: admitted, want denied")
	}
	for name, edit := range map[string]func(map[string]any){
		"another namespace": func(f map[string]any) {
			f["namespaceSelector"].(map[string]any)["matchLabels"].(map[string]any)["kubernetes.io/metadata.name"] = "other"
		},
		"an extra label": func(f map[string]any) {
			f["namespaceSelector"].(map[string]any)["matchLabels"].(map[string]any)["team"] = "x"
		},
		"matchExpressions alongside the pinned label": func(f map[string]any) {
			f["namespaceSelector"].(map[string]any)["matchExpressions"] = []any{map[string]any{
				"key": "k", "operator": "In", "values": []any{"v"},
			}}
		},
		"no matchLabels": func(f map[string]any) {
			f["namespaceSelector"] = map[string]any{"matchExpressions": []any{}}
		},
	} {
		policy := mutate(t, crossPolicy, func(m map[string]any) {
			edit(specOf(m)["ingress"].([]any)[0].(map[string]any)["from"].([]any)[0].(map[string]any))
		})
		if admittedIn(t, progs, nsAnn, hiveElsewhere, "CREATE", "networkpolicies", policy, nil) {
			t.Errorf("bridge rule with %s: admitted, want denied", name)
		}
	}
	selfNS := mutate(t, ingressOnly, func(m map[string]any) {
		f := specOf(m)["ingress"].([]any)[0].(map[string]any)["from"].([]any)[0].(map[string]any)
		f["namespaceSelector"] = map[string]any{"matchLabels": map[string]any{"kubernetes.io/metadata.name": celTestNamespace}}
	})
	if !admittedIn(t, progs, nil, hive, "CREATE", "networkpolicies", selfNS, nil) {
		t.Error("a selector naming the policy's own namespace is a no-op and must stay admitted")
	}
	allowAllCross := mutate(t, crossPolicy, func(m map[string]any) { specOf(m)["podSelector"] = map[string]any{} })
	if !admittedIn(t, progs, nsAnn, hive, "CREATE", "networkpolicies", allowAllCross, nil) {
		t.Error("a request from the Jobs namespace's same-named service account must not be checked")
	}

	// An empty or blank annotation is treated as absent (#27641 review):
	// hive is who it always was, and the bridge rule may not name another
	// namespace — never system:serviceaccount::<sa>, which matches nothing
	// while the namespace looks covered.
	blankAnn := map[string]string{"hivecommons.dev/sandbox-job-hive-namespace": " "}
	if !admittedIn(t, progs, blankAnn, hiveElsewhere, "CREATE", "networkpolicies", crossPolicy, nil) {
		t.Error("with a blank hive-namespace annotation a request from another namespace's service account must not be checked")
	}
	if admittedIn(t, progs, blankAnn, hive, "CREATE", "networkpolicies", crossPolicy, nil) {
		t.Error("cross-namespace bridge rule with a blank hive-namespace annotation: admitted, want denied")
	}
	if !admittedIn(t, progs, blankAnn, hive, "CREATE", "networkpolicies", ingressOnly, nil) {
		t.Error("a same-namespace policy with a blank hive-namespace annotation: denied, want admitted")
	}

	// Only hive's own service account is checked: the same allow-all policy
	// from another account (Argo CD, the hub, another namespace's hive) passes.
	allowAll := mutate(t, ingressOnly, func(m map[string]any) { specOf(m)["podSelector"] = map[string]any{} })
	for _, user := range []string{"system:serviceaccount:argocd:argocd-application-controller", "system:serviceaccount:other:" + celTestSA, "system:serviceaccount:" + celTestNamespace + ":default"} {
		if !admitted(t, progs, user, "CREATE", "networkpolicies", allowAll, nil) {
			t.Errorf("request from %s denied; the policy must apply only to hive's service account", user)
		}
	}
}
