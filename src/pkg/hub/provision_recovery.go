package hub

import (
	"strings"
	"time"
)

// Provisioning recovery (#21226).
//
// handleCreateHive saves a hive record as "provisioning" and then hands the
// work to provisionQueue, an in-memory slice. A hub restart drops that job, and
// the provision watcher used to interpret the still-provisioning record as a
// timeout five minutes later even though nothing had ever been applied.
//
// The record is now the durable source of truth for recovery:
//
//   - a job records provision_attempt_at when it actually starts, so the
//     watcher can tell "never ran" from "ran and is converging";
//   - at startup (before the watcher starts timing anything out) every record
//     still provisioning, without a dashboard token hash and whose deployment
//     is not already healthy, is requeued once with the same idempotent apply;
//   - provision_requeues bounds that recovery so a record that can never be
//     applied is reported, not retried forever.
//
// The queue itself stays in-memory, which is the smallest change consistent
// with "the record is the source of truth": recovery never depends on the
// queue surviving, only on the record surviving.
const (
	// provisionLostQueueError is the distinct, operator-visible text written
	// when a lost (never-attempted) job has been put back on the queue.
	provisionLostQueueError = "provisioning queue lost; requeued"
	// provisionRequeueFailedPrefix prefixes the distinct text written when the
	// recovery path itself could not requeue the record.
	provisionRequeueFailedPrefix = "requeue failed: "
	// maxProvisionRequeues caps recovery for one record. A hub that rolls
	// repeatedly can lose the same queued job more than once, so this is
	// deliberately greater than one; it is still bounded.
	maxProvisionRequeues = 3
)

// provisionRequestFromHive rebuilds the create request needed by the
// idempotent apply from the durable hive record. The create request's secret
// fields (github_token, app_private_key, installation_id) are deliberately not
// persisted on the record, so a recovered provision relies on the cluster's
// hub-managed GitHub App and the fleet App keys the hub already holds. The
// resulting spoke may start at "App not installed" when the original request
// carried an installation that was never recorded; the owner completes that
// install afterwards, which is the same state as any App-auth hive awaiting
// install.
func provisionRequestFromHive(h *SaaSHive) *CreateHiveRequest {
	isPublic := h.IsPublic
	return &CreateHiveRequest{
		Org:           h.Org,
		PrimaryRepo:   h.PrimaryRepo,
		ProjectName:   h.ProjectName,
		ACMMLevel:     h.ACMMLevel,
		ClusterID:     h.ClusterID,
		IsPublic:      &isPublic,
		GitHubBaseURL: h.GitHubBaseURL,
		GitHubAPIURL:  h.GitHubAPIURL,
	}
}

// noteProvisionAttempt records the in-memory attempt marker and clears any
// pending-requeue marker for the hive. Called as a provision job starts.
func (s *HubServer) noteProvisionAttempt(id string) {
	s.provisionStateMu.Lock()
	defer s.provisionStateMu.Unlock()
	if s.provisionAttempts == nil {
		s.provisionAttempts = make(map[string]time.Time)
	}
	s.provisionAttempts[id] = time.Now()
	delete(s.provisionRequeued, id)
}

// markProvisionRequeued remembers that this process has already put the hive
// back on the queue, so the watcher does not requeue it again every poll while
// the job waits for a per-cluster slot.
func (s *HubServer) markProvisionRequeued(id string) {
	s.provisionStateMu.Lock()
	defer s.provisionStateMu.Unlock()
	if s.provisionRequeued == nil {
		s.provisionRequeued = make(map[string]time.Time)
	}
	s.provisionRequeued[id] = time.Now()
}

// provisionRequeuePending reports whether this process has already requeued the
// hive and its job has not started yet.
func (s *HubServer) provisionRequeuePending(id string) bool {
	s.provisionStateMu.Lock()
	defer s.provisionStateMu.Unlock()
	_, ok := s.provisionRequeued[id]
	return ok
}

// provisionAttemptFor resolves when (if ever) a provision job started for this
// record. The durable record wins; the in-memory marker is a fallback for the
// window after a job starts but before its record write lands.
func (s *HubServer) provisionAttemptFor(h *SaaSHive) (time.Time, bool) {
	if h.ProvisionAttemptAt != "" {
		if t, err := time.Parse(time.RFC3339, h.ProvisionAttemptAt); err == nil {
			return t, true
		}
	}
	s.provisionStateMu.Lock()
	defer s.provisionStateMu.Unlock()
	if t, ok := s.provisionAttempts[h.ID]; ok {
		return t, true
	}
	return time.Time{}, false
}

// provisionedHiveReady reports whether the hive's Deployment is already serving
// one replica. A Deployment cannot exist without its namespace, so this is also
// the "namespace exists and is healthy" test that keeps startup reconciliation
// from blindly re-applying an already-live hive.
func provisionedHiveReady(cluster *ClusterConfig, id string) bool {
	if cluster == nil {
		return false
	}
	ns := "hive-hosted-" + id
	out, err := kubectlForCluster(cluster, "get", "deployment", "hive", "-n", ns, "-o", "jsonpath={.status.availableReplicas}").Output()
	return err == nil && strings.TrimSpace(string(out)) == "1"
}

// requeueLostProvision puts a provisioning record whose job never started back
// on the queue, or reports why it could not. It is safe to call from startup
// reconciliation and from the watcher: the in-memory marker makes repeated
// calls in one process a no-op once the job is queued, and the durable
// provision_requeues counter bounds retries across restarts.
func (s *HubServer) requeueLostProvision(h *SaaSHive, cluster *ClusterConfig) {
	if s.provisionRequeuePending(h.ID) {
		return
	}
	if h.ProvisionRequeues >= maxProvisionRequeues {
		h.Status = "error"
		h.Error = provisionRequeueFailedPrefix + "provisioning retries exhausted"
		s.persistProvisionRecovery(h, "provision retries exhausted")
		return
	}
	h.ProvisionRequeues++
	if cluster == nil {
		h.Error = provisionRequeueFailedPrefix + "no cluster config for " + h.ClusterID
		s.persistProvisionRecovery(h, "no cluster config")
		return
	}
	req := provisionRequestFromHive(h)
	h.Error = provisionLostQueueError
	if err := saveSaaSHive(h); err != nil {
		s.logger.Warn("failed to persist provision requeue marker", "hive_id", h.ID, "error", err)
		// Not marking the job pending is deliberate: if the record did not
		// take the requeue, the next watcher poll should try again rather than
		// leave the hive silently stuck.
		return
	}
	s.markProvisionRequeued(h.ID)
	clusterID := h.ClusterID
	if clusterID == "" {
		clusterID = defaultClusterID
	}
	enqueueProvision(clusterID, func() {
		s.runProvisionJob(h, req)
	})
	s.logger.Info("requeued lost provisioning job", "hive_id", h.ID, "cluster", clusterID, "attempts", h.ProvisionRequeues)
}

// markProvisionAttempt stamps and persists the durable + in-memory attempt
// marker as a provision job starts.
func (s *HubServer) markProvisionAttempt(h *SaaSHive) {
	s.noteProvisionAttempt(h.ID)
	h.ProvisionAttemptAt = time.Now().UTC().Format(time.RFC3339)
	if err := saveSaaSHive(h); err != nil {
		s.logger.Warn("failed to persist provision attempt marker", "hive_id", h.ID, "error", err)
	}
}

// runProvisionJob is the worker body for one hive provision. It stamps the
// attempt marker (durably, so a restart mid-apply is distinguishable from a job
// that never started) and then runs the idempotent apply. Failure is recorded on
// the record exactly as before, which also takes the record out of the
// "provisioning" set that recovery scans — so a genuinely failed apply is
// reported, not requeued.
func (s *HubServer) runProvisionJob(h *SaaSHive, req *CreateHiveRequest) {
	s.markProvisionAttempt(h)
	cluster := s.clusterForHive(h)
	if cluster == nil {
		h.Status = "error"
		h.Error = "no cluster config available"
		if saveErr := saveSaaSHive(h); saveErr != nil {
			s.logger.Warn("failed to persist hive error status", "hive_id", h.ID, "error", saveErr)
		}
		s.logger.Error("no cluster config for provisioning", "hive_id", h.ID, "cluster_id", h.ClusterID)
		return
	}
	if err := provisionHive(h, req, cluster, s.appKeysByAppID(), s.logger); err != nil {
		h.Status = "error"
		h.Error = err.Error()
		if saveErr := saveSaaSHive(h); saveErr != nil {
			s.logger.Warn("failed to persist hive error status", "hive_id", h.ID, "error", saveErr)
		}
		s.logger.Warn("hosted hive provision failed", "hive_id", h.ID, "error", err)
		return
	}
	h.Status = "provisioning"
	h.Error = ""
	if saveErr := saveSaaSHive(h); saveErr != nil {
		s.logger.Warn("failed to persist hive provisioning status", "hive_id", h.ID, "error", saveErr)
	}
}

// persistProvisionRecovery saves a recovery outcome that is not followed by a
// queued job (retries exhausted, no cluster config).
func (s *HubServer) persistProvisionRecovery(h *SaaSHive, reason string) {
	if err := saveSaaSHive(h); err != nil {
		s.logger.Warn("failed to persist provision recovery status", "hive_id", h.ID, "reason", reason, "error", err)
	}
	s.logger.Warn("provision recovery could not requeue hive", "hive_id", h.ID, "reason", reason, "error", h.Error)
}

// reconcileProvisioningQueue is the startup recovery pass. It runs before the
// provision watcher starts timing anything out, so a hive whose queued job was
// lost to a restart is requeued instead of being stamped with a timeout it did
// not cause.
//
// A record whose apply already completed (dashboard_token_hash set) is left to
// the watcher's readiness check. A record whose deployment is already healthy is
// marked running without a second apply. Everything else still provisioning,
// without a token hash, is requeued.
func (s *HubServer) reconcileProvisioningQueue() {
	for _, h := range listSaaSHives() {
		if h.Status != "provisioning" || h.DashboardTokenHash != "" {
			continue
		}
		h := h
		cluster := s.clusterForHive(&h)
		if provisionedHiveReady(cluster, h.ID) {
			h.Status = "running"
			h.Error = ""
			if err := saveSaaSHive(&h); err != nil {
				s.logger.Warn("failed to persist reconciled running status", "hive_id", h.ID, "error", err)
				continue
			}
			s.logger.Info("audit: saas hive running (startup reconciliation)", "hive_id", h.ID)
			continue
		}
		s.requeueLostProvision(&h, cluster)
	}
}
