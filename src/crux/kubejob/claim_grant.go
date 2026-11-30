package kubejob

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// The claim transport with network: none owns its deny-all NetworkPolicy
// through the Job (#19971): the Job starts suspended, the policy names it as
// its owner, and a patch resumes it. That needs patch on jobs, which the
// hive-sandbox-jobs-claim-netnone Role grants and every supported install
// path binds. A spoke still on an older manifest has no such grant, so before
// a claim + network: none kick hive asks the API server whether it may patch
// Jobs (a SelfSubjectAccessReview, which every authenticated user may
// create). When it may not, the kick takes the earlier path instead of
// failing at the resume: the policy is created before the Job, unowned, and
// deleted by name when the run ends. Hive logs one WARN that says how to fix
// it.

// claimGrantRecheckInterval bounds how long a SelfSubjectAccessReview answer
// is trusted, so binding the Role while hive runs takes effect without a
// restart.
const claimGrantRecheckInterval = 5 * time.Minute

// claimGrantAnswer is a cached SelfSubjectAccessReview answer.
type claimGrantAnswer struct {
	allowed bool
	at      time.Time
}

// claimGrantChecked maps "<api server>|<namespace>" to a claimGrantAnswer.
// claimGrantWarned holds the keys whose fallback WARN has been logged, so the
// WARN appears once per namespace, and again only after the grant was seen.
var (
	claimGrantChecked sync.Map
	claimGrantWarned  sync.Map
)

// claimOwnsPolicy reports whether a claim + network: none kick in ns takes the
// owned-policy path (suspend, owned policy, resume). It is false only when
// the API server answers that hive may not patch Jobs in ns; a review that
// cannot be read keeps the owned path, whose resume error names the Role.
func (l *Launcher) claimOwnsPolicy(ctx context.Context, ns string) bool {
	key := l.APIServer + "|" + ns
	now := l.now()
	if v, ok := claimGrantChecked.Load(key); ok {
		if a, ok := v.(claimGrantAnswer); ok && now.Sub(a.at) < claimGrantRecheckInterval && !now.Before(a.at) {
			return a.allowed
		}
	}
	allowed, err := l.mayPatchJobs(ctx, ns)
	if err != nil {
		slog.Debug("kubejob: could not check the patch grant on jobs; using the owned NetworkPolicy path", "namespace", ns, "err", err)
		return true
	}
	claimGrantChecked.Store(key, claimGrantAnswer{allowed: allowed, at: now})
	if allowed {
		claimGrantWarned.Delete(key)
		return true
	}
	if _, warned := claimGrantWarned.LoadOrStore(key, struct{}{}); !warned {
		slog.Warn("kubejob: hive's service account cannot patch jobs, so claim kicks with network: none fall back to an unowned NetworkPolicy deleted by name (needs delete on networkpolicies). To fix it, apply the "+claimNetworkNoneRoleName+" Role and RoleBinding from "+claimNetworkNoneRoleFile+" (hub-provisioned spokes get them from the hub on their next manifest apply)",
			"namespace", ns)
	}
	return false
}

// mayPatchJobs asks the API server, with a SelfSubjectAccessReview, whether
// hive's own identity may patch Jobs in ns.
func (l *Launcher) mayPatchJobs(ctx context.Context, ns string) (bool, error) {
	body, err := json.Marshal(map[string]any{
		"apiVersion": "authorization.k8s.io/v1",
		"kind":       "SelfSubjectAccessReview",
		"spec": map[string]any{
			"resourceAttributes": map[string]any{
				"namespace": ns,
				"verb":      "patch",
				"group":     "batch",
				"resource":  "jobs",
			},
		},
	})
	if err != nil {
		return false, err
	}
	out, err := l.do(ctx, http.MethodPost, "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews", body)
	if err != nil {
		return false, err
	}
	var review struct {
		Status *struct {
			Allowed bool `json:"allowed"`
		} `json:"status"`
	}
	if err := json.Unmarshal(out, &review); err != nil {
		return false, fmt.Errorf("kubejob: reading the SelfSubjectAccessReview: %w", err)
	}
	if review.Status == nil {
		return false, fmt.Errorf("kubejob: the SelfSubjectAccessReview carried no status")
	}
	return review.Status.Allowed, nil
}
