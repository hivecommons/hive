package dashboard

// dataJanitorAlertID is the system alert raised while the /data size guard is
// tripped (hivecommons/hive#20927).
const dataJanitorAlertID = "data-janitor-size-guard"

// dataJanitorAlertSeverity is a warning, not critical: the hive still works,
// but the volume is filling and pod starts are getting slower.
const dataJanitorAlertSeverity = "warning"

// DataJanitorReporter is what the dashboard needs from the /data janitor
// (pkg/datajanitor.Janitor implements it). Taking an interface keeps
// pkg/dashboard from importing the janitor package.
type DataJanitorReporter interface {
	// StatusBlock is the data_janitor block of /api/status.
	StatusBlock() any
	// SizeGuardWarning reports whether the size guard is tripped and the
	// operator-facing message.
	SizeGuardWarning() (tripped bool, message string)
}

type dataJanitorHolder struct{ r DataJanitorReporter }

// SetDataJanitor wires the /data janitor so /api/status reports it and the
// dashboard shows its size-guard warning.
func (s *Server) SetDataJanitor(r DataJanitorReporter) {
	if r == nil {
		s.dataJanitor.Store(nil)
		return
	}
	s.dataJanitor.Store(&dataJanitorHolder{r: r})
}

func (s *Server) dataJanitorReporter() DataJanitorReporter {
	if h := s.dataJanitor.Load(); h != nil {
		return h.r
	}
	return nil
}

// dataJanitorStatus is the data_janitor block of /api/status, nil when no
// janitor is wired.
func (s *Server) dataJanitorStatus() any {
	r := s.dataJanitorReporter()
	if r == nil {
		return nil
	}
	return r.StatusBlock()
}

// reconcileDataJanitorAlert raises the size-guard banner while the guard is
// tripped and clears it once /data is back under the threshold.
func (s *Server) reconcileDataJanitorAlert() {
	r := s.dataJanitorReporter()
	if r == nil {
		s.ClearSystemAlert(dataJanitorAlertID)
		return
	}
	tripped, msg := r.SizeGuardWarning()
	if !tripped {
		s.ClearSystemAlert(dataJanitorAlertID)
		return
	}
	s.AddSystemAlert(dataJanitorAlertID, dataJanitorAlertSeverity, msg)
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
