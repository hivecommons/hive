package hub

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Image pre-pull ahead of a scheduled upgrade window (#20920).
//
// The hive image is several GB. When a daily/weekly window opened, every hive
// pod on a cluster pulled the target image on the critical path of its own
// rollout, while the old pods were restarting, so neither generation served.
// This lane pulls the target image onto the nodes hives can be scheduled to
// BEFORE the window opens, using one short-lived pod per (node, image) pinned
// with spec.nodeName. Nodes that already report the image are skipped, and
// every pull pod is deleted once its node has the image, once it finishes, or
// once it exceeds upgradePrepullPodMaxAge.
//
// Only hives on a daily or weekly schedule are considered: an instant hive has
// no window to get ahead of. The lane is OFF by default, because it creates
// pods in spoke clusters and therefore needs write access the pull-only
// upgrade path deliberately avoids (see pullonly_upgrade.go). Push-reported
// clusters are never touched.
const (
	// upgradePrepullEnv turns the lane on ("1", "true", "yes", "on").
	upgradePrepullEnv = "HIVE_UPGRADE_PREPULL"

	// upgradePrepullLeadEnv is how many minutes before a window opens the
	// pre-pull starts. Unset, invalid or non-positive uses the default.
	upgradePrepullLeadEnv = "HIVE_UPGRADE_PREPULL_LEAD_MINUTES"

	// defaultUpgradePrepullLead leaves room for a slow multi-GB pull on every
	// node and one retry pass before the window opens.
	defaultUpgradePrepullLead = 2 * time.Hour

	// upgradePrepullInterval throttles the sweep; the poller ticks faster.
	upgradePrepullInterval = 5 * time.Minute

	// upgradePrepullPodMaxAge bounds how long a pull pod may live before it is
	// deleted regardless of state (e.g. stuck in ImagePullBackOff).
	upgradePrepullPodMaxAge = 2 * time.Hour

	// upgradePrepullKubectlTimeout bounds each kubectl call in the sweep.
	upgradePrepullKubectlTimeout = 30 * time.Second

	// upgradePrepullLabelKey/Value select the pull pods this lane owns, and
	// upgradePrepullPodPrefix names them.
	upgradePrepullLabelKey   = "app.kubernetes.io/name"
	upgradePrepullLabelValue = "hive-image-prepull"
	upgradePrepullPodPrefix  = "hive-prepull-"
)

// upgradePrepullEnabled reports whether the pre-pull lane is switched on.
func upgradePrepullEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(upgradePrepullEnv))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// upgradePrepullLead resolves the configured lead time.
func upgradePrepullLead() time.Duration {
	if v := strings.TrimSpace(os.Getenv(upgradePrepullLeadEnv)); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return time.Duration(n) * time.Minute
		}
	}
	return defaultUpgradePrepullLead
}

// upgradePrepullDue is the PURE trigger-timing decision for one hive: true when
// the hive's scheduled window opens within lead of now, or is open now. It
// reuses the schedule's own gate (shouldAutoUpgradeNow) evaluated at now and at
// now+lead, so "already upgraded today/this week" also suppresses the pull.
// Instant hives and candidate hives whose schedule is bypassed have no window
// and are never due.
func upgradePrepullDue(mode, lastFiredDate, channel string, now time.Time, lead time.Duration) bool {
	switch effectiveAutoUpgradeSchedule(mode, channel) {
	case AutoUpgradeModeDaily, AutoUpgradeModeWeekly:
	default:
		return false
	}
	if lead < 0 {
		lead = 0
	}
	if shouldAutoUpgradeNow(mode, lastFiredDate, now).FireDate != "" {
		return true
	}
	return shouldAutoUpgradeNow(mode, lastFiredDate, now.Add(lead)).FireDate != ""
}

// upgradePrepullCandidate is the subset of one hive the target selection needs.
type upgradePrepullCandidate struct {
	HiveID      string
	ClusterID   string
	AutoUpgrade bool
	Pinned      bool
	Status      string
	Mode        string
	LastFired   string
	Channel     string
	CurrentSHA  string
	TargetSHA   string
}

// upgradePrepullClusterTarget is what one cluster should have pre-pulled.
type upgradePrepullClusterTarget struct {
	// Namespace is the hosted namespace the pull pods are created in: the
	// lexicographically first eligible hive's, which is known to exist.
	// Re-derived every sweep; the tracked namespace is only used for cleanup.
	Namespace string
	// Images is the sorted, de-duplicated set of target images.
	Images []string
}

// upgradePrepullImage maps a target commit to the image the spoke will land on.
// Layers are content-addressed, so pulling the commit tag also warms a spoke
// that re-pulls a floating tag resolving to the same build.
func upgradePrepullImage(sha string) (string, bool) {
	sha = strings.ToLower(strings.TrimSpace(sha))
	if sha == "" || validateImageTag(sha) != nil || !imageTagSHAPattern.MatchString(sha) {
		return "", false
	}
	return templateHiveImageRepo + ":" + sha, true
}

// upgradePrepullTargets selects, per cluster, the images to pre-pull. With the
// lane disabled it returns nothing, which makes the reconcile below delete any
// pull pods it still tracks: the off switch is also the cleanup path.
func upgradePrepullTargets(enabled bool, cands []upgradePrepullCandidate, now time.Time, lead time.Duration) map[string]upgradePrepullClusterTarget {
	out := map[string]upgradePrepullClusterTarget{}
	if !enabled {
		return out
	}
	images := map[string]map[string]bool{}
	firstHive := map[string]string{}
	for _, c := range cands {
		if !c.AutoUpgrade || c.Pinned || c.ClusterID == "" || c.HiveID == "" {
			continue
		}
		if c.Status == "provisioning" || c.Status == "error" {
			continue
		}
		if c.CurrentSHA == "" || c.TargetSHA == "" || sameCommit(c.CurrentSHA, c.TargetSHA) {
			continue
		}
		if !upgradePrepullDue(c.Mode, c.LastFired, c.Channel, now, lead) {
			continue
		}
		img, ok := upgradePrepullImage(c.TargetSHA)
		if !ok {
			continue
		}
		if images[c.ClusterID] == nil {
			images[c.ClusterID] = map[string]bool{}
		}
		images[c.ClusterID][img] = true
		if cur, ok := firstHive[c.ClusterID]; !ok || c.HiveID < cur {
			firstHive[c.ClusterID] = c.HiveID
		}
	}
	for cluster, set := range images {
		list := make([]string, 0, len(set))
		for img := range set {
			list = append(list, img)
		}
		sort.Strings(list)
		out[cluster] = upgradePrepullClusterTarget{
			Namespace: hiveHostedNamespacePrefix + firstHive[cluster],
			Images:    list,
		}
	}
	return out
}

// upgradePrepullNode is one node as the planner sees it.
type upgradePrepullNode struct {
	Name string
	// Schedulable is Ready, not cordoned, and free of NoSchedule/NoExecute
	// taints, i.e. a node a hive pod can land on.
	Schedulable bool
	Images      map[string]bool
}

// upgradePrepullPod is one existing pull pod.
type upgradePrepullPod struct {
	Name    string
	Node    string
	Image   string
	Phase   string
	Created time.Time
}

// upgradePrepullPlan is the planner's output for one cluster.
type upgradePrepullPlan struct {
	Create []upgradePrepullPod
	Delete []string
	// Skipped counts (node, image) pairs left alone because the node already
	// reports the image.
	Skipped int
}

func upgradePrepullKey(node, image string) string { return node + "\x00" + image }

// upgradePrepullPodName is deterministic per (node, image), so a second create
// for the same pair is rejected by the API server instead of doubling up.
func upgradePrepullPodName(node, image string) string {
	sum := sha256.Sum256([]byte(upgradePrepullKey(node, image)))
	return upgradePrepullPodPrefix + hex.EncodeToString(sum[:])[:16]
}

// planUpgradePrepull is the PURE reconcile decision for one cluster. A pod is
// deleted when its image is no longer wanted, it succeeded, it is older than
// maxAge, or its node is gone or already has the image. A pod is created for
// every schedulable node that lacks a wanted image and has no live pull pod.
func planUpgradePrepull(nodes []upgradePrepullNode, pods []upgradePrepullPod, images []string, now time.Time, maxAge time.Duration) upgradePrepullPlan {
	var plan upgradePrepullPlan
	want := map[string]bool{}
	for _, img := range images {
		want[img] = true
	}
	byName := map[string]upgradePrepullNode{}
	for _, n := range nodes {
		byName[n.Name] = n
	}
	covered := map[string]bool{}
	for _, p := range pods {
		node, nodeKnown := byName[p.Node]
		key := upgradePrepullKey(p.Node, p.Image)
		switch {
		case !want[p.Image], !nodeKnown:
			plan.Delete = append(plan.Delete, p.Name)
		case p.Phase == "Succeeded":
			// Finished: the pull happened. Do not recreate on this pass; the
			// next pass re-checks the node's image list.
			plan.Delete = append(plan.Delete, p.Name)
			covered[key] = true
		case node.Images[p.Image]:
			plan.Delete = append(plan.Delete, p.Name)
		case maxAge > 0 && !p.Created.IsZero() && now.Sub(p.Created) > maxAge:
			plan.Delete = append(plan.Delete, p.Name)
			covered[key] = true
		default:
			// Includes Failed pods: they stay (covering the pair) until maxAge,
			// so a permanently failing pull is retried once per maxAge rather
			// than every sweep.
			covered[key] = true
		}
	}
	sorted := append([]upgradePrepullNode(nil), nodes...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	imgs := append([]string(nil), images...)
	sort.Strings(imgs)
	for _, n := range sorted {
		if !n.Schedulable {
			continue
		}
		for _, img := range imgs {
			if n.Images[img] {
				plan.Skipped++
				continue
			}
			if covered[upgradePrepullKey(n.Name, img)] {
				continue
			}
			plan.Create = append(plan.Create, upgradePrepullPod{
				Name:  upgradePrepullPodName(n.Name, img),
				Node:  n.Name,
				Image: img,
			})
		}
	}
	sort.Strings(plan.Delete)
	return plan
}

// parseUpgradePrepullNodes reads `kubectl get nodes -o json`.
func parseUpgradePrepullNodes(raw []byte) ([]upgradePrepullNode, error) {
	var list struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				Unschedulable bool `json:"unschedulable"`
				Taints        []struct {
					Effect string `json:"effect"`
				} `json:"taints"`
			} `json:"spec"`
			Status struct {
				Conditions []struct {
					Type   string `json:"type"`
					Status string `json:"status"`
				} `json:"conditions"`
				Images []struct {
					Names []string `json:"names"`
				} `json:"images"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("parsing nodes: %w", err)
	}
	out := make([]upgradePrepullNode, 0, len(list.Items))
	for _, it := range list.Items {
		ready := false
		for _, c := range it.Status.Conditions {
			if c.Type == "Ready" && c.Status == "True" {
				ready = true
			}
		}
		tainted := false
		for _, t := range it.Spec.Taints {
			if t.Effect == "NoSchedule" || t.Effect == "NoExecute" {
				tainted = true
			}
		}
		imgs := map[string]bool{}
		for _, im := range it.Status.Images {
			for _, n := range im.Names {
				imgs[n] = true
			}
		}
		out = append(out, upgradePrepullNode{
			Name:        it.Metadata.Name,
			Schedulable: ready && !it.Spec.Unschedulable && !tainted,
			Images:      imgs,
		})
	}
	return out, nil
}

// parseUpgradePrepullPods reads `kubectl get pods -l <prepull label> -o json`.
func parseUpgradePrepullPods(raw []byte) ([]upgradePrepullPod, error) {
	var list struct {
		Items []struct {
			Metadata struct {
				Name              string    `json:"name"`
				CreationTimestamp time.Time `json:"creationTimestamp"`
			} `json:"metadata"`
			Spec struct {
				NodeName   string `json:"nodeName"`
				Containers []struct {
					Image string `json:"image"`
				} `json:"containers"`
			} `json:"spec"`
			Status struct {
				Phase string `json:"phase"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("parsing pods: %w", err)
	}
	out := make([]upgradePrepullPod, 0, len(list.Items))
	for _, it := range list.Items {
		img := ""
		if len(it.Spec.Containers) > 0 {
			img = it.Spec.Containers[0].Image
		}
		out = append(out, upgradePrepullPod{
			Name:    it.Metadata.Name,
			Node:    it.Spec.NodeName,
			Image:   img,
			Phase:   it.Status.Phase,
			Created: it.Metadata.CreationTimestamp,
		})
	}
	return out, nil
}

// upgradePrepullPodManifest renders one pull pod. It is pinned to its node
// with spec.nodeName, runs a no-op command as an unprivileged user with tiny
// requests, and has an active deadline so it can never outlive the lane. The
// container exiting (or even failing to start) does not matter: the kubelet
// has pulled the image by then, which is the only effect wanted.
func upgradePrepullPodManifest(p upgradePrepullPod, namespace string) ([]byte, error) {
	deadline := int64(upgradePrepullPodMaxAge / time.Second)
	zero := int64(0)
	nobody := int64(65534)
	yes, no := true, false
	pod := map[string]any{
		"apiVersion": "v1",
		"kind":       "Pod",
		"metadata": map[string]any{
			"name":      p.Name,
			"namespace": namespace,
			"labels": map[string]string{
				upgradePrepullLabelKey:         upgradePrepullLabelValue,
				"app.kubernetes.io/managed-by": "hive-hub",
			},
		},
		"spec": map[string]any{
			"nodeName":                      p.Node,
			"restartPolicy":                 "Never",
			"activeDeadlineSeconds":         deadline,
			"terminationGracePeriodSeconds": zero,
			"automountServiceAccountToken":  no,
			"enableServiceLinks":            no,
			"securityContext": map[string]any{
				"runAsNonRoot":   yes,
				"runAsUser":      nobody,
				"seccompProfile": map[string]string{"type": "RuntimeDefault"},
			},
			"containers": []map[string]any{{
				"name":            "prepull",
				"image":           p.Image,
				"imagePullPolicy": "IfNotPresent",
				"command":         []string{"/bin/sh", "-c", "exit 0"},
				"resources": map[string]any{
					"requests": map[string]string{"cpu": "1m", "memory": "8Mi"},
					"limits":   map[string]string{"cpu": "50m", "memory": "32Mi"},
				},
				"securityContext": map[string]any{
					"allowPrivilegeEscalation": no,
					"readOnlyRootFilesystem":   yes,
					"capabilities":             map[string]any{"drop": []string{"ALL"}},
				},
			}},
		},
	}
	return json.Marshal(pod)
}

// upgradePrepullState is poller-loop state: the last sweep and the namespace
// each cluster's pull pods live in, so cleanup still reaches them after the
// window opens, the lane is switched off, or the hive set changes.
var upgradePrepullState struct {
	mu      sync.Mutex
	lastRun time.Time
	tracked map[string]string // cluster ID -> namespace
}

// prepullUpgradeImagesIfDue runs the sweep at most once per
// upgradePrepullInterval. Safe to call from the poller loop every tick.
func (s *HubServer) prepullUpgradeImagesIfDue() {
	now := time.Now()
	upgradePrepullState.mu.Lock()
	due := upgradePrepullState.lastRun.IsZero() || now.Sub(upgradePrepullState.lastRun) >= upgradePrepullInterval
	if due {
		upgradePrepullState.lastRun = now
	}
	upgradePrepullState.mu.Unlock()
	if !due {
		return
	}
	s.prepullUpgradeImages(now)
}

// prepullUpgradeImages gathers candidates, selects per-cluster targets and
// reconciles every cluster that either wants images or still has pull pods.
func (s *HubServer) prepullUpgradeImages(now time.Time) {
	enabled := upgradePrepullEnabled()
	if _, paused := s.spokeUpgradesPaused(); paused {
		enabled = false
	}
	clusters := map[string]*ClusterConfig{}
	var cands []upgradePrepullCandidate
	if enabled {
		type regInfo struct{ sha, branch, imageRef string }
		reg := map[string]regInfo{}
		s.mu.RLock()
		for _, r := range s.registry.Hives {
			reg[r.ID] = regInfo{sha: r.GitHash, branch: r.GitBranch, imageRef: r.ImageRef}
		}
		s.mu.RUnlock()
		for _, h := range listSaaSHives() {
			if !h.AutoUpgrade {
				continue
			}
			cluster := s.clusterForHive(&h)
			if cluster == nil || !cluster.KubectlReachable() || s.clusterRecentlyUnreachable(cluster.ID) {
				continue
			}
			ri := reg[h.ID]
			reach := s.reachableUpgradeTarget(s.upgradeBranchOrDefault(ri.branch), ri.imageRef, h.TrackedChannel)
			if !reach.Resolved {
				continue
			}
			clusters[cluster.ID] = cluster
			cands = append(cands, upgradePrepullCandidate{
				HiveID:      h.ID,
				ClusterID:   cluster.ID,
				AutoUpgrade: h.AutoUpgrade,
				Pinned:      h.DigestPinned(),
				Status:      h.Status,
				Mode:        h.AutoUpgradeMode,
				LastFired:   h.AutoUpgradeLastFired,
				Channel:     reach.Channel,
				CurrentSHA:  ri.sha,
				TargetSHA:   reach.SHA,
			})
		}
	}
	targets := upgradePrepullTargets(enabled, cands, now, upgradePrepullLead())

	upgradePrepullState.mu.Lock()
	if upgradePrepullState.tracked == nil {
		upgradePrepullState.tracked = map[string]string{}
	}
	work := map[string]upgradePrepullClusterTarget{}
	for id, ns := range upgradePrepullState.tracked {
		work[id] = upgradePrepullClusterTarget{Namespace: ns}
	}
	var moved []string
	for id, t := range targets {
		if prev, ok := upgradePrepullState.tracked[id]; ok && prev != t.Namespace {
			moved = append(moved, id)
			work[id] = upgradePrepullClusterTarget{Namespace: prev}
			continue
		}
		upgradePrepullState.tracked[id] = t.Namespace
		work[id] = t
	}
	upgradePrepullState.mu.Unlock()

	// The previously tracked namespace may belong to a deleted or no-longer
	// eligible hive: clean it up first, then adopt the freshly derived one.
	for _, id := range moved {
		t := targets[id]
		cluster := clusters[id]
		if cluster == nil || !cluster.KubectlReachable() || s.clusterRecentlyUnreachable(id) {
			continue
		}
		if s.reconcileUpgradePrepullCluster(cluster, work[id], now) {
			upgradePrepullState.mu.Lock()
			upgradePrepullState.tracked[id] = t.Namespace
			upgradePrepullState.mu.Unlock()
			work[id] = t
		} else {
			delete(work, id)
		}
	}

	for id, t := range work {
		cluster := clusters[id]
		if cluster == nil {
			if c, ok := s.clusters[id]; ok {
				cluster = &c
			}
		}
		if cluster == nil || !cluster.KubectlReachable() {
			s.untrackUpgradePrepull(id)
			continue
		}
		if s.clusterRecentlyUnreachable(id) {
			continue
		}
		if s.reconcileUpgradePrepullCluster(cluster, t, now) {
			s.untrackUpgradePrepull(id)
		}
	}
}

// upgradePrepullKubectl runs one bounded kubectl call. On success it returns
// stdout alone (so JSON stays parseable); on failure stdout and stderr.
func upgradePrepullKubectl(cluster *ClusterConfig, stdin io.Reader, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), upgradePrepullKubectlTimeout)
	defer cancel()
	cmd := kubectlForClusterContext(ctx, cluster, args...)
	if stdin != nil {
		cmd.Stdin = stdin
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return append(stdout.Bytes(), stderr.Bytes()...), err
	}
	return stdout.Bytes(), nil
}

func (s *HubServer) untrackUpgradePrepull(clusterID string) {
	upgradePrepullState.mu.Lock()
	delete(upgradePrepullState.tracked, clusterID)
	upgradePrepullState.mu.Unlock()
}

// reconcileUpgradePrepullCluster applies the plan to one cluster. It returns
// true when the cluster has nothing wanted and no pull pods left, so tracking
// can stop.
func (s *HubServer) reconcileUpgradePrepullCluster(cluster *ClusterConfig, t upgradePrepullClusterTarget, now time.Time) bool {
	var nodes []upgradePrepullNode
	if len(t.Images) > 0 {
		out, err := upgradePrepullKubectl(cluster, nil, "get", "nodes", "-o", "json")
		if err != nil {
			s.logger.Debug("image pre-pull: could not list nodes", "cluster", cluster.ID, "error", err)
			return false
		}
		if nodes, err = parseUpgradePrepullNodes(out); err != nil {
			s.logger.Warn("image pre-pull: could not parse nodes", "cluster", cluster.ID, "error", err)
			return false
		}
	}
	out, err := upgradePrepullKubectl(cluster, nil, "get", "pods", "-n", t.Namespace,
		"-l", upgradePrepullLabelKey+"="+upgradePrepullLabelValue, "-o", "json")
	if err != nil {
		if len(t.Images) == 0 && strings.Contains(string(out), "NotFound") {
			// The namespace is gone, and its pull pods with it.
			s.markClusterReachable(cluster.ID)
			return true
		}
		s.logger.Debug("image pre-pull: could not list pull pods", "cluster", cluster.ID, "namespace", t.Namespace, "error", err)
		return false
	}
	pods, err := parseUpgradePrepullPods(out)
	if err != nil {
		s.logger.Warn("image pre-pull: could not parse pull pods", "cluster", cluster.ID, "error", err)
		return false
	}
	s.markClusterReachable(cluster.ID)

	plan := planUpgradePrepull(nodes, pods, t.Images, now, upgradePrepullPodMaxAge)
	cleanedUp := true
	if len(plan.Delete) > 0 {
		args := append([]string{"delete", "pod", "-n", t.Namespace, "--ignore-not-found", "--wait=false"}, plan.Delete...)
		dout, derr := upgradePrepullKubectl(cluster, nil, args...)
		if derr != nil {
			cleanedUp = false
			s.logger.Warn("image pre-pull: cleanup failed, will retry next sweep", "cluster", cluster.ID,
				"namespace", t.Namespace, "output", strings.TrimSpace(string(dout)), "error", derr)
		}
	}
	created := 0
	for _, p := range plan.Create {
		manifest, merr := upgradePrepullPodManifest(p, t.Namespace)
		if merr != nil {
			continue
		}
		cout, cerr := upgradePrepullKubectl(cluster, bytes.NewReader(manifest), "create", "-f", "-")
		if cerr != nil {
			if !strings.Contains(string(cout), "AlreadyExists") {
				s.logger.Warn("image pre-pull: could not create pull pod", "cluster", cluster.ID,
					"node", p.Node, "image", p.Image, "output", strings.TrimSpace(string(cout)), "error", cerr)
			}
			continue
		}
		created++
	}
	if len(t.Images) > 0 || len(plan.Create) > 0 || len(plan.Delete) > 0 {
		s.logger.Info("image pre-pull reconciled", "cluster", cluster.ID, "namespace", t.Namespace,
			"images", strings.Join(t.Images, ","), "created", created, "deleted", len(plan.Delete),
			"already_present", plan.Skipped)
	}
	return len(t.Images) == 0 && cleanedUp
}
