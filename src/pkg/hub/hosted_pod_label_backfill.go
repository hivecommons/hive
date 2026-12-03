package hub

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// hostedPodLabelBackfillTimeout bounds each kubectl call the startup backfill
// makes. It is far shorter than kubectlDefaultTimeout because this is
// best-effort hygiene in a background goroutine, not a request anyone waits
// on: one wedged cluster must not pin a worker for minutes.
const hostedPodLabelBackfillTimeout = 20 * time.Second

// hostedPodLabelBackfillWorkers caps concurrent per-hive backfill work.
const hostedPodLabelBackfillWorkers = 8

// hostedPodLabelBackfillNote is the durable record that a hosted hive's
// Deployment pod template still lacks the hive-id label. The startup backfill
// can only label the RUNNING pods — patching the template would change the
// pod-template hash and roll the customer's hive, which the hub must not do
// unprompted — so this note is what survives until a maintenance window fixes
// the template. The label is lost when the pod is recreated, which is why the
// poller's app=hive fallback stays in place (#21227).
type hostedPodLabelBackfillNote struct {
	ClusterID   string    `json:"clusterId"`
	Namespace   string    `json:"namespace"`
	PodsLabeled int       `json:"podsLabeled"`
	Note        string    `json:"note"`
	At          time.Time `json:"at"`
}

const hostedPodLabelBackfillNoteText = "Deployment pod template lacks hive-id; labeled running pods only, so the label is lost on pod recreation. Fix the template in a maintenance window."

func hostedPodLabelBackfillNotesPath() string {
	return filepath.Join(filepath.Dir(saasHivesDir), "hosted-pod-label-backfill.json")
}

// hostedPodLabelTemplateHasHiveID reports whether an apps/v1 Deployment's pod
// template already carries hive-id=<id>. An unreadable body is an error so the
// caller skips the hive rather than labeling pods on a guess.
func hostedPodLabelTemplateHasHiveID(deploymentJSON []byte, id string) (bool, error) {
	var deployment struct {
		Spec struct {
			Template struct {
				Metadata struct {
					Labels map[string]string `json:"labels"`
				} `json:"metadata"`
			} `json:"template"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(deploymentJSON, &deployment); err != nil {
		return false, err
	}
	return deployment.Spec.Template.Metadata.Labels["hive-id"] == id, nil
}

// countLabeledPodsOutput counts kubectl label's "<resource> labeled" lines.
// "not labeled" lines are failures and never count.
func countLabeledPodsOutput(out string) int {
	n := 0
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasSuffix(line, " labeled") && !strings.Contains(line, "not labeled") {
			n++
		}
	}
	return n
}

func loadHostedPodLabelBackfillNotes(path string) map[string]hostedPodLabelBackfillNote {
	notes := make(map[string]hostedPodLabelBackfillNote)
	data, err := os.ReadFile(path)
	if err != nil {
		return notes
	}
	_ = json.Unmarshal(data, &notes)
	return notes
}

func saveHostedPodLabelBackfillNotes(path string, notes map[string]hostedPodLabelBackfillNote) error {
	data, err := json.MarshalIndent(notes, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".hosted-pod-label-backfill-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// backfillHostedPodLabel ensures the running pods of one hosted hive carry
// hive-id. It returns the number of pods labeled and whether the Deployment's
// pod template is still missing the label.
//
// It deliberately does NOT patch the Deployment: adding hive-id to the pod
// template changes the pod-template hash and triggers a rolling restart of a
// customer hive, which the hub has no business causing at startup. Labeling
// the existing pods is enough to clear the poller's false incident today.
func backfillHostedPodLabel(cluster *ClusterConfig, namespace, id string) (podsLabeled int, templateMissing bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), hostedPodLabelBackfillTimeout)
	raw, err := kubectlForClusterContext(ctx, cluster, "get", "deployment", "hive", "-n", namespace, "-o", "json").Output()
	cancel()
	if err != nil {
		return 0, false, err
	}
	has, err := hostedPodLabelTemplateHasHiveID(raw, id)
	if err != nil || has {
		return 0, false, err
	}
	ctx, cancel = context.WithTimeout(context.Background(), hostedPodLabelBackfillTimeout)
	out, labelErr := kubectlForClusterContext(ctx, cluster, "label", "pods", "-n", namespace, "-l", "app=hive", "hive-id="+id, "--overwrite").Output()
	cancel()
	if labelErr != nil {
		return countLabeledPodsOutput(string(out)), true, labelErr
	}
	return countLabeledPodsOutput(string(out)), true, nil
}

// runHostedPodLabelBackfill labels existing pods for hosted hives whose
// Deployment pod template predates the hive-id label, and records a durable
// note when the template still needs a maintenance-window fix (#21227).
//
// It runs once at hub startup in its own goroutine. Every action is scoped to
// the hive's own namespace; it never touches another hive's pods.
func (s *HubServer) runHostedPodLabelBackfill() {
	hives, ok := listSaaSHivesWithReadStatus()
	if !ok {
		return
	}
	type backfillJob struct {
		id, namespace string
		cluster       *ClusterConfig
	}
	var jobs []backfillJob
	for _, h := range hives {
		cluster := s.clusterForHive(&h)
		if !cluster.KubectlReachable() {
			continue
		}
		jobs = append(jobs, backfillJob{h.ID, hostedNamespaceForHive(&h), cluster})
	}
	if len(jobs) == 0 {
		return
	}

	path := hostedPodLabelBackfillNotesPath()
	notes := loadHostedPodLabelBackfillNotes(path)
	var mu sync.Mutex
	changed := false

	queue := make(chan backfillJob, len(jobs))
	for _, j := range jobs {
		queue <- j
	}
	close(queue)
	var wg sync.WaitGroup
	for i := 0; i < hostedPodLabelBackfillWorkers && i < len(jobs); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range queue {
				labeled, missing, err := backfillHostedPodLabel(j.cluster, j.namespace, j.id)
				if err != nil {
					// A placeholder hive that is not provisioned yet has no
					// Deployment; that is expected, not an error worth a warn.
					s.logger.Debug("hosted pod label backfill: could not inspect deployment or label pods",
						"hive_id", j.id, "cluster", j.cluster.ID, "error", err)
				}
				mu.Lock()
				if missing {
					old, existed := notes[j.id]
					if !existed || old.PodsLabeled != labeled || old.Namespace != j.namespace || old.ClusterID != j.cluster.ID {
						at := time.Now().UTC()
						if existed {
							at = old.At
						}
						notes[j.id] = hostedPodLabelBackfillNote{
							ClusterID:   j.cluster.ID,
							Namespace:   j.namespace,
							PodsLabeled: labeled,
							Note:        hostedPodLabelBackfillNoteText,
							At:          at,
						}
						changed = true
					}
				} else if _, existed := notes[j.id]; existed && err == nil {
					delete(notes, j.id)
					changed = true
				}
				mu.Unlock()
				if missing {
					s.logger.Warn("hosted pod label backfill: deployment template lacks hive-id",
						"hive_id", j.id, "cluster", j.cluster.ID, "namespace", j.namespace,
						"pods_labeled", labeled, "note", hostedPodLabelBackfillNoteText)
				}
			}
		}()
	}
	wg.Wait()

	if !changed {
		return
	}
	if err := saveHostedPodLabelBackfillNotes(path, notes); err != nil {
		s.logger.Warn("hosted pod label backfill: could not save notes", "path", path, "error", err)
	}
}
