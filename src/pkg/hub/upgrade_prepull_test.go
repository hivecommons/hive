package hub

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func prepullET(t *testing.T, y int, m time.Month, d, hh, mm int) time.Time {
	t.Helper()
	loc, err := time.LoadLocation(autoUpgradeTimezone)
	if err != nil {
		t.Fatalf("load %s: %v", autoUpgradeTimezone, err)
	}
	return time.Date(y, m, d, hh, mm, 0, 0, loc)
}

func TestUpgradePrepullDueTiming(t *testing.T) {
	const lead = 2 * time.Hour
	// 2026-12-01 is a Tuesday, the weekly window day.
	cases := []struct {
		name      string
		mode      string
		lastFired string
		now       time.Time
		want      bool
	}{
		{"daily, well before lead", AutoUpgradeModeDaily, "2026-11-30", prepullET(t, 2026, 12, 1, 10, 0), false},
		{"daily, inside lead", AutoUpgradeModeDaily, "2026-11-30", prepullET(t, 2026, 12, 1, 11, 30), true},
		{"daily, exactly at lead", AutoUpgradeModeDaily, "2026-11-30", prepullET(t, 2026, 12, 1, 11, 0), true},
		{"daily, window open", AutoUpgradeModeDaily, "2026-11-30", prepullET(t, 2026, 12, 1, 13, 30), true},
		{"daily, already fired today", AutoUpgradeModeDaily, "2026-12-01", prepullET(t, 2026, 12, 1, 14, 0), false},
		{"daily, fired today, late evening", AutoUpgradeModeDaily, "2026-12-01", prepullET(t, 2026, 12, 1, 23, 30), false},
		{"legacy empty mode is daily", "", "2026-11-30", prepullET(t, 2026, 12, 1, 12, 0), true},
		{"weekly, monday", AutoUpgradeModeWeekly, "2026-11-24", prepullET(t, 2026, 11, 30, 12, 0), false},
		{"weekly, tuesday inside lead", AutoUpgradeModeWeekly, "2026-11-24", prepullET(t, 2026, 12, 1, 11, 30), true},
		{"weekly, fired this week", AutoUpgradeModeWeekly, "2026-12-01", prepullET(t, 2026, 12, 2, 12, 0), false},
		{"instant has no window", AutoUpgradeModeInstant, "", prepullET(t, 2026, 12, 1, 12, 0), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := upgradePrepullDue(tc.mode, tc.lastFired, "", tc.now, lead); got != tc.want {
				t.Fatalf("upgradePrepullDue(%q, %q, %s) = %v, want %v", tc.mode, tc.lastFired, tc.now, got, tc.want)
			}
		})
	}
}

func TestUpgradePrepullDueZeroLeadOnlyWhenOpen(t *testing.T) {
	if upgradePrepullDue(AutoUpgradeModeDaily, "2026-11-30", "", prepullET(t, 2026, 12, 1, 12, 59), 0) {
		t.Fatal("zero lead must not pull before the window opens")
	}
	if !upgradePrepullDue(AutoUpgradeModeDaily, "2026-11-30", "", prepullET(t, 2026, 12, 1, 13, 0), 0) {
		t.Fatal("zero lead must pull once the window is open")
	}
}

func TestUpgradePrepullConfigDefaults(t *testing.T) {
	t.Setenv(upgradePrepullEnv, "")
	t.Setenv(upgradePrepullLeadEnv, "")
	if upgradePrepullEnabled() {
		t.Fatal("pre-pull must default to off")
	}
	if got := upgradePrepullLead(); got != defaultUpgradePrepullLead {
		t.Fatalf("default lead = %s, want %s", got, defaultUpgradePrepullLead)
	}
	t.Setenv(upgradePrepullEnv, "on")
	t.Setenv(upgradePrepullLeadEnv, "45")
	if !upgradePrepullEnabled() {
		t.Fatal("pre-pull should be on")
	}
	if got := upgradePrepullLead(); got != 45*time.Minute {
		t.Fatalf("lead = %s, want 45m", got)
	}
	t.Setenv(upgradePrepullLeadEnv, "-3")
	if got := upgradePrepullLead(); got != defaultUpgradePrepullLead {
		t.Fatalf("negative lead should fall back to default, got %s", got)
	}
}

func prepullCand(id, cluster string) upgradePrepullCandidate {
	return upgradePrepullCandidate{
		HiveID: id, ClusterID: cluster, AutoUpgrade: true,
		Mode: AutoUpgradeModeDaily, LastFired: "2026-11-30",
		CurrentSHA: "aaaaaaa", TargetSHA: "bbbbbbb",
	}
}

func TestUpgradePrepullTargets(t *testing.T) {
	now := prepullET(t, 2026, 12, 1, 12, 0)
	behindB := prepullCand("zeta", "c1")
	behindA := prepullCand("alpha", "c1")
	current := prepullCand("cur", "c2")
	current.CurrentSHA = "bbbbbbb"
	pinned := prepullCand("pin", "c3")
	pinned.Pinned = true
	off := prepullCand("off", "c4")
	off.AutoUpgrade = false
	instant := prepullCand("inst", "c5")
	instant.Mode = AutoUpgradeModeInstant
	cands := []upgradePrepullCandidate{behindB, behindA, current, pinned, off, instant}

	got := upgradePrepullTargets(true, cands, now, 2*time.Hour)
	if len(got) != 1 {
		t.Fatalf("want only c1 targeted, got %+v", got)
	}
	c1 := got["c1"]
	if c1.Namespace != hiveHostedNamespacePrefix+"alpha" {
		t.Fatalf("namespace = %q, want the first hive's", c1.Namespace)
	}
	if len(c1.Images) != 1 || c1.Images[0] != templateHiveImageRepo+":bbbbbbb" {
		t.Fatalf("images = %v", c1.Images)
	}

	// Off switch: nothing is targeted at all.
	if off := upgradePrepullTargets(false, cands, now, 2*time.Hour); len(off) != 0 {
		t.Fatalf("disabled lane must target nothing, got %+v", off)
	}
}

func TestPlanUpgradePrepullSkipsNodesThatHaveImage(t *testing.T) {
	img := templateHiveImageRepo + ":bbbbbbb"
	nodes := []upgradePrepullNode{
		{Name: "n1", Schedulable: true, Images: map[string]bool{img: true}},
		{Name: "n2", Schedulable: true, Images: map[string]bool{}},
		{Name: "n3", Schedulable: false, Images: map[string]bool{}},
	}
	plan := planUpgradePrepull(nodes, nil, []string{img}, time.Now(), upgradePrepullPodMaxAge)
	if plan.Skipped != 1 {
		t.Fatalf("skipped = %d, want 1", plan.Skipped)
	}
	if len(plan.Create) != 1 || plan.Create[0].Node != "n2" || plan.Create[0].Image != img {
		t.Fatalf("create = %+v, want one pod on n2", plan.Create)
	}
	if plan.Create[0].Name != upgradePrepullPodName("n2", img) {
		t.Fatalf("pod name not deterministic: %s", plan.Create[0].Name)
	}
	if len(plan.Delete) != 0 {
		t.Fatalf("nothing to delete, got %v", plan.Delete)
	}
}

func TestPlanUpgradePrepullDoesNotDuplicateLivePod(t *testing.T) {
	img := templateHiveImageRepo + ":bbbbbbb"
	now := time.Now()
	nodes := []upgradePrepullNode{{Name: "n2", Schedulable: true, Images: map[string]bool{}}}
	pods := []upgradePrepullPod{{Name: "p", Node: "n2", Image: img, Phase: "Pending", Created: now.Add(-time.Minute)}}
	plan := planUpgradePrepull(nodes, pods, []string{img}, now, upgradePrepullPodMaxAge)
	if len(plan.Create) != 0 || len(plan.Delete) != 0 {
		t.Fatalf("a live pull pod should be left alone, got %+v", plan)
	}
}

func TestPlanUpgradePrepullCleanup(t *testing.T) {
	img := templateHiveImageRepo + ":bbbbbbb"
	old := templateHiveImageRepo + ":ccccccc"
	now := time.Now()
	nodes := []upgradePrepullNode{
		{Name: "has", Schedulable: true, Images: map[string]bool{img: true}},
		{Name: "done", Schedulable: true, Images: map[string]bool{}},
		{Name: "failed", Schedulable: true, Images: map[string]bool{}},
		{Name: "slow", Schedulable: true, Images: map[string]bool{}},
	}
	pods := []upgradePrepullPod{
		{Name: "p-has", Node: "has", Image: img, Phase: "Running", Created: now},
		{Name: "p-done", Node: "done", Image: img, Phase: "Succeeded", Created: now},
		{Name: "p-failed", Node: "failed", Image: img, Phase: "Failed", Created: now},
		{Name: "p-slow", Node: "slow", Image: img, Phase: "Pending", Created: now.Add(-3 * time.Hour)},
		{Name: "p-stale-image", Node: "slow", Image: old, Phase: "Running", Created: now},
		{Name: "p-gone-node", Node: "gone", Image: img, Phase: "Running", Created: now},
	}
	plan := planUpgradePrepull(nodes, pods, []string{img}, now, upgradePrepullPodMaxAge)
	want := []string{"p-done", "p-gone-node", "p-has", "p-slow", "p-stale-image"}
	if len(plan.Delete) != len(want) {
		t.Fatalf("delete = %v, want %v", plan.Delete, want)
	}
	for i := range want {
		if plan.Delete[i] != want[i] {
			t.Fatalf("delete = %v, want %v", plan.Delete, want)
		}
	}
	// Succeeded and timed-out pods are not recreated in the same pass, and a
	// Failed pod is kept (not churned) until it times out.
	if len(plan.Create) != 0 {
		t.Fatalf("create = %+v, want none", plan.Create)
	}

	// Window passed or lane switched off: no wanted images, every pod goes.
	all := planUpgradePrepull(nil, pods, nil, now, upgradePrepullPodMaxAge)
	if len(all.Delete) != len(pods) || len(all.Create) != 0 {
		t.Fatalf("with nothing wanted every pull pod must be deleted, got %+v", all)
	}
}

func TestParseUpgradePrepullNodes(t *testing.T) {
	raw := []byte(`{"items":[
	 {"metadata":{"name":"ok"},"spec":{},"status":{"conditions":[{"type":"Ready","status":"True"}],
	  "images":[{"names":["ghcr.io/hivecommons/hive@sha256:abc","ghcr.io/hivecommons/hive:bbbbbbb"]}]}},
	 {"metadata":{"name":"cordoned"},"spec":{"unschedulable":true},"status":{"conditions":[{"type":"Ready","status":"True"}]}},
	 {"metadata":{"name":"tainted"},"spec":{"taints":[{"effect":"NoSchedule"}]},"status":{"conditions":[{"type":"Ready","status":"True"}]}},
	 {"metadata":{"name":"prefer"},"spec":{"taints":[{"effect":"PreferNoSchedule"}]},"status":{"conditions":[{"type":"Ready","status":"True"}]}},
	 {"metadata":{"name":"notready"},"spec":{},"status":{"conditions":[{"type":"Ready","status":"False"}]}}
	]}`)
	nodes, err := parseUpgradePrepullNodes(raw)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"ok": true, "cordoned": false, "tainted": false, "prefer": true, "notready": false}
	for _, n := range nodes {
		if n.Schedulable != want[n.Name] {
			t.Errorf("%s schedulable = %v, want %v", n.Name, n.Schedulable, want[n.Name])
		}
	}
	if !nodes[0].Images["ghcr.io/hivecommons/hive:bbbbbbb"] {
		t.Fatal("node image list not parsed")
	}
}

func TestParseUpgradePrepullPods(t *testing.T) {
	raw := []byte(`{"items":[{"metadata":{"name":"p","creationTimestamp":"2026-12-01T10:00:00Z"},
	 "spec":{"nodeName":"n1","containers":[{"image":"ghcr.io/hivecommons/hive:bbbbbbb"}]},
	 "status":{"phase":"Pending"}}]}`)
	pods, err := parseUpgradePrepullPods(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(pods) != 1 || pods[0].Node != "n1" || pods[0].Image != "ghcr.io/hivecommons/hive:bbbbbbb" ||
		pods[0].Phase != "Pending" || pods[0].Created.IsZero() {
		t.Fatalf("parsed = %+v", pods)
	}
}

func TestUpgradePrepullPodManifest(t *testing.T) {
	p := upgradePrepullPod{Name: "hive-prepull-x", Node: "n1", Image: templateHiveImageRepo + ":bbbbbbb"}
	raw, err := upgradePrepullPodManifest(p, "hive-hosted-a")
	if err != nil {
		t.Fatal(err)
	}
	var pod struct {
		Metadata struct {
			Namespace string            `json:"namespace"`
			Labels    map[string]string `json:"labels"`
		} `json:"metadata"`
		Spec struct {
			NodeName              string `json:"nodeName"`
			RestartPolicy         string `json:"restartPolicy"`
			ActiveDeadlineSeconds int64  `json:"activeDeadlineSeconds"`
			Containers            []struct {
				Image           string `json:"image"`
				ImagePullPolicy string `json:"imagePullPolicy"`
			} `json:"containers"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(raw, &pod); err != nil {
		t.Fatal(err)
	}
	if pod.Metadata.Namespace != "hive-hosted-a" || pod.Metadata.Labels[upgradePrepullLabelKey] != upgradePrepullLabelValue {
		t.Fatalf("metadata = %+v", pod.Metadata)
	}
	if pod.Spec.NodeName != "n1" || pod.Spec.RestartPolicy != "Never" || pod.Spec.ActiveDeadlineSeconds <= 0 {
		t.Fatalf("spec = %+v", pod.Spec)
	}
	if len(pod.Spec.Containers) != 1 || pod.Spec.Containers[0].Image != p.Image ||
		pod.Spec.Containers[0].ImagePullPolicy != "IfNotPresent" {
		t.Fatalf("containers = %+v", pod.Spec.Containers)
	}
}

func installPrepullKubectl(t *testing.T, script string) string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls.log")
	body := "#!/bin/sh\necho \"$*\" >> " + log + "\n" + script
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

func prepullTestServer() *HubServer {
	return &HubServer{logger: slog.Default()}
}

func TestReconcileUpgradePrepullCluster(t *testing.T) {
	img := templateHiveImageRepo + ":bbbbbbb"
	log := installPrepullKubectl(t, `
case "$*" in
  *"get nodes"*)
    echo '{"items":[{"metadata":{"name":"n1"},"spec":{},"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}' ;;
  *"get pods"*)
    echo '{"items":[{"metadata":{"name":"old-pod","creationTimestamp":"2026-01-01T00:00:00Z"},"spec":{"nodeName":"gone"},"status":{"phase":"Running"}}]}' ;;
  *"create"*)
    cat >/dev/null
    echo 'Error from server (AlreadyExists): pods already exists' >&2
    exit 1 ;;
esac
exit 0
`)
	cluster := &ClusterConfig{ID: "c1", InCluster: true}
	done := prepullTestServer().reconcileUpgradePrepullCluster(cluster,
		upgradePrepullClusterTarget{Namespace: "ns1", Images: []string{img}}, time.Now())
	if done {
		t.Fatal("cluster with wanted images must stay tracked")
	}
	raw, _ := os.ReadFile(log)
	calls := string(raw)
	for _, want := range []string{"delete pod -n ns1", "old-pod", "create -f -"} {
		if !strings.Contains(calls, want) {
			t.Errorf("kubectl calls missing %q:\n%s", want, calls)
		}
	}

	// Off-switch: nothing wanted, pods removed, tracking stops.
	if !prepullTestServer().reconcileUpgradePrepullCluster(cluster,
		upgradePrepullClusterTarget{Namespace: "ns1"}, time.Now()) {
		t.Fatal("cleanup with nothing wanted should untrack")
	}
}

func TestReconcileUpgradePrepullClusterDeleteFailureRetries(t *testing.T) {
	installPrepullKubectl(t, `
case "$*" in
  *"get pods"*)
    echo '{"items":[{"metadata":{"name":"p1"},"spec":{"nodeName":"n1"},"status":{"phase":"Running"}}]}' ;;
  *"delete"*)
    echo 'forbidden' >&2
    exit 1 ;;
esac
exit 0
`)
	cluster := &ClusterConfig{ID: "c2", InCluster: true}
	if prepullTestServer().reconcileUpgradePrepullCluster(cluster,
		upgradePrepullClusterTarget{Namespace: "ns1"}, time.Now()) {
		t.Fatal("failed delete must keep the cluster tracked for retry")
	}
}

func TestReconcileUpgradePrepullClusterNamespaceGone(t *testing.T) {
	installPrepullKubectl(t, `
echo 'Error from server (NotFound): namespaces "ns1" not found' >&2
exit 1
`)
	cluster := &ClusterConfig{ID: "c3", InCluster: true}
	if !prepullTestServer().reconcileUpgradePrepullCluster(cluster,
		upgradePrepullClusterTarget{Namespace: "ns1"}, time.Now()) {
		t.Fatal("cleanup of a deleted namespace should finish")
	}
}
