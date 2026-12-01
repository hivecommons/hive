package dashboard

import "github.com/hivecommons/hive/pkg/datajanitor"

// dataJanitorAlertID is the system alert raised while the /data size guard is
// tripped (hivecommons/hive#20927).
const dataJanitorAlertID = "data-janitor-size-guard"

// dataJanitorAlertSeverity is a warning, not critical: the hive still works,
// but the volume is filling and pod starts are getting slower.
const dataJanitorAlertSeverity = "warning"

// SetDataJanitor wires the /data janitor so /api/status reports it and the
// dashboard shows its size-guard warning.
func (s *Server) SetDataJanitor(j *datajanitor.Janitor) {
	s.dataJanitor.Store(j)
}

// dataJanitorStatus is the data_janitor block of /api/status, nil when no
// janitor is wired.
func (s *Server) dataJanitorStatus() *datajanitor.Status {
	j := s.dataJanitor.Load()
	if j == nil {
		return nil
	}
	st := j.Status()
	return &st
}

// reconcileDataJanitorAlert raises the size-guard banner while the guard is
// tripped and clears it once /data is back under the threshold.
func (s *Server) reconcileDataJanitorAlert() {
	st := s.dataJanitorStatus()
	if st == nil || !st.SizeGuard.Tripped {
		s.ClearSystemAlert(dataJanitorAlertID)
		return
	}
	s.AddSystemAlert(dataJanitorAlertID, dataJanitorAlertSeverity, st.SizeGuard.Message)
}

// RemoveTree deletes a file or tree, falling back to the per-agent UID when
// the hive process cannot delete it directly (see removeTree). The data
// janitor uses it so trees owned by agent UIDs are reclaimable.
func RemoveTree(path string) error { return removeTree(path) }

// WithAgentConfigLock runs fn while holding the lock the agent config
// writers hold, so a reader can range over cfg.Agents (which those writers
// change in place) without a concurrent map read and write.
func (s *Server) WithAgentConfigLock(fn func()) {
	s.agentConfigMu.Lock()
	defer s.agentConfigMu.Unlock()
	fn()
}
