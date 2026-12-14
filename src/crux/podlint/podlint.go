// Package podlint checks generated Kubernetes manifests for pod-spec shapes
// that the API server admits but real clusters trip over.
//
// Hive builds its pod specs as plain maps (no k8s.io dependency), so nothing
// type-checks them; a test that asserts a new volume or init container exists
// encodes the change, not its safety. Every package that renders a pod spec
// runs its generated manifests through Check in its tests, and each hazardous
// shape found in the wild becomes another rule here, so the lessons stay
// learned (hivecommons/hive#22928).
package podlint

import (
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strings"
)

// Rule names, stable so a test can match on them.
const (
	// RuleOneVolumePerClaim: a PersistentVolumeClaim referenced by two pod
	// volume entries hangs kubelet volume setup on some clusters (OpenShift
	// with an NFS-backed claim: the pod stays Pending with no events until
	// the start grace kills it, hivecommons/hive#22922). Mount the one
	// volume twice instead.
	RuleOneVolumePerClaim = "one-volume-per-claim"
	// RuleUniqueMountPath: two mounts at the same mountPath within one
	// container; one silently shadows the other.
	RuleUniqueMountPath = "unique-mount-path"
	// RuleInitNoDevices: an init container requesting a device (an extended
	// resource such as <vendor>.com/gpu). Devices gate only the main
	// container; on an init container they double the pod's effective
	// request or leave it unschedulable.
	RuleInitNoDevices = "init-container-no-devices"
)

// Violation is one hazardous shape found in a manifest.
type Violation struct {
	Rule   string // one of the Rule* constants
	Path   string // where in the manifest, e.g. spec.template.spec.volumes
	Detail string
}

func (v Violation) String() string {
	return fmt.Sprintf("%s: %s: %s", v.Rule, v.Path, v.Detail)
}

// Check lints every pod spec in manifest: a Pod, a workload whose spec
// carries a pod template (Job, Deployment, StatefulSet, DaemonSet,
// ReplicaSet), a CronJob, or a bare pod spec. manifest may be any value that
// marshals to JSON, typed nested maps and structs included. A manifest that
// carries no pod spec, or does not marshal, yields no violations.
func Check(manifest any) []Violation {
	obj, ok := normalize(manifest)
	if !ok {
		return nil
	}
	pod, where := podSpec(obj)
	if pod == nil {
		return nil
	}
	return CheckPodSpec(pod, where)
}

// CheckPodSpec lints one pod spec; where prefixes each violation's Path.
func CheckPodSpec(podSpec any, where string) []Violation {
	pod, ok := normalize(podSpec)
	if !ok {
		return nil
	}
	if where == "" {
		where = "spec"
	}
	var out []Violation
	out = append(out, oneVolumePerClaim(pod, where)...)
	for _, field := range []string{"initContainers", "containers", "ephemeralContainers"} {
		for i, c := range list(pod[field]) {
			cpath := fmt.Sprintf("%s.%s[%d]", where, field, i)
			out = append(out, uniqueMountPaths(c, cpath)...)
			if field == "initContainers" {
				out = append(out, initNoDevices(c, cpath)...)
			}
		}
	}
	return out
}

// normalize turns v into the generic JSON shape (map[string]any, []any), so
// the rules see one representation whatever concrete types built it.
func normalize(v any) (map[string]any, bool) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, false
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return nil, false
	}
	return m, true
}

// podSpec finds the pod spec inside obj and the path it sits at.
func podSpec(obj map[string]any) (map[string]any, string) {
	spec, _ := obj["spec"].(map[string]any)
	switch kind, _ := obj["kind"].(string); kind {
	case "Pod":
		return spec, "spec"
	case "CronJob":
		jt, _ := spec["jobTemplate"].(map[string]any)
		js, _ := jt["spec"].(map[string]any)
		return templateSpec(js), "spec.jobTemplate.spec.template.spec"
	case "":
		if _, ok := obj["containers"]; ok {
			return obj, "spec"
		}
		return nil, ""
	}
	if ps := templateSpec(spec); ps != nil {
		return ps, "spec.template.spec"
	}
	return nil, ""
}

func templateSpec(spec map[string]any) map[string]any {
	tmpl, _ := spec["template"].(map[string]any)
	ps, _ := tmpl["spec"].(map[string]any)
	return ps
}

func list(v any) []map[string]any {
	items, _ := v.([]any)
	out := make([]map[string]any, 0, len(items))
	for _, it := range items {
		if m, ok := it.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func oneVolumePerClaim(pod map[string]any, where string) []Violation {
	seen := map[string]string{} // claim -> first volume name
	var out []Violation
	for _, v := range list(pod["volumes"]) {
		pvc, _ := v["persistentVolumeClaim"].(map[string]any)
		claim, _ := pvc["claimName"].(string)
		if claim == "" {
			continue
		}
		name, _ := v["name"].(string)
		if first, dup := seen[claim]; dup {
			out = append(out, Violation{
				Rule:   RuleOneVolumePerClaim,
				Path:   where + ".volumes",
				Detail: fmt.Sprintf("claim %q is volume %q and again volume %q; mount volume %q twice instead", claim, first, name, first),
			})
			continue
		}
		seen[claim] = name
	}
	return out
}

func uniqueMountPaths(c map[string]any, cpath string) []Violation {
	seen := map[string]string{} // cleaned mountPath -> first volume name
	var out []Violation
	for _, m := range list(c["volumeMounts"]) {
		mp, _ := m["mountPath"].(string)
		if mp == "" {
			continue
		}
		mp = path.Clean(mp)
		name, _ := m["name"].(string)
		if first, dup := seen[mp]; dup {
			out = append(out, Violation{
				Rule:   RuleUniqueMountPath,
				Path:   cpath + ".volumeMounts",
				Detail: fmt.Sprintf("mountPath %q is mounted by volume %q and again by volume %q", mp, first, name),
			})
			continue
		}
		seen[mp] = name
	}
	return out
}

func initNoDevices(c map[string]any, cpath string) []Violation {
	res, _ := c["resources"].(map[string]any)
	var out []Violation
	for _, field := range []string{"limits", "requests"} {
		amounts, _ := res[field].(map[string]any)
		names := make([]string, 0, len(amounts))
		for name := range amounts {
			if !isComputeResource(name) {
				names = append(names, name)
			}
		}
		sort.Strings(names)
		for _, name := range names {
			out = append(out, Violation{
				Rule:   RuleInitNoDevices,
				Path:   cpath + ".resources." + field,
				Detail: fmt.Sprintf("init container requests device resource %q; devices belong on the main container only", name),
			})
		}
	}
	return out
}

// isComputeResource reports whether name is a core compute resource rather
// than a device (extended) resource.
func isComputeResource(name string) bool {
	switch name {
	case "cpu", "memory", "ephemeral-storage", "storage":
		return true
	}
	return strings.HasPrefix(name, "hugepages-")
}
