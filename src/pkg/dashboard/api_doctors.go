package dashboard

import (
	"net/http"
	"os"
	"strings"

	"github.com/hivecommons/hive/pkg/fleetreport"
)

// Hive Doctors detail (hivecommons/hive#24939).
//
// A doctor row names the person running the Clanker. Opening it shows the
// same identity table this hive puts in its own self-report, built by
// fleetreport.IdentityRows so the panel and the issue body cannot drift in
// fields or labels. The rows are served on demand rather than in the
// agent-status payload.

// hiveDoctorIdentityRows renders this hive's self-report identity table.
func (s *Server) hiveDoctorIdentityRows() []fleetreport.IdentityRow {
	obs := fleetreport.Observation{
		HiveName: s.FleetReportHiveName(),
		SpokeURL: s.FleetReportSpokeURL(),
		Cluster:  os.Getenv("HIVE_CLUSTER_ID"),
		Owners:   s.FleetReportOwners(),
		OwnersHidden: func() bool {
			return s.deps != nil && s.deps.Config != nil && !s.deps.Config.Governor.FleetReport.IncludesOwners()
		}(),
		Mode: s.currentGovernorMode(),
	}
	hiveID := ""
	if s.deps != nil && s.deps.Config != nil {
		hiveID = strings.TrimSpace(s.deps.Config.HiveID)
	}
	// Mirror the report builder: a hub-managed spoke is named by its hub id,
	// an anonymous one by its instance digest.
	hive := s.FleetReportHiveSlug()
	if hive == "" {
		hive = fleetreport.AnonymousInstanceID(hiveID)
	}
	instance := fleetreport.AnonymousInstanceID(hiveID)
	version, commit := fleetReportBuildInfo()
	return fleetreport.IdentityRows(obs, hive, instance, version, commit)
}

// currentGovernorMode reads the last published governor mode without forcing
// a status build.
func (s *Server) currentGovernorMode() string {
	if s == nil {
		return ""
	}
	s.statusMu.RLock()
	defer s.statusMu.RUnlock()
	if s.status == nil {
		return ""
	}
	return s.status.Governor.Mode
}

// handleDoctorIdentity serves the identity rows for the doctors panel.
func (s *Server) handleDoctorIdentity(w http.ResponseWriter, r *http.Request) {
	jsonResponse(w, map[string]any{"rows": s.hiveDoctorIdentityRows()})
}
