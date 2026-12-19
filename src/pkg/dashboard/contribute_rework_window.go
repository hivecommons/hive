package dashboard

import "time"

// reworkAcceptWindowDefault is how long a fix dispatch handed out to a relay
// but not yet leased still counts as live inflight work: the acceptance
// window fixqueue.Scheduler.LiveInFlight ages an unattended dispatch by, and
// the one the tracker's FixWorkFor and the reroute/release gates pass it. The
// hub.rework_accept_window_s operator knob and its resolution in the config
// package arrive with the claims rework call (hivecommons/hive#25423); until
// that merges the takeover gates use the documented default directly, so a
// relay that never takes its dispatch stops holding the author's lane after
// a minute instead of for the life of the process (hivecommons/hive#25168).
const reworkAcceptWindowDefault = 60 * time.Second

// reworkAcceptWindow reports the acceptance window an unleased fix dispatch
// stays live for. See reworkAcceptWindowDefault.
func (h *ContributeWSHub) reworkAcceptWindow() time.Duration {
	return reworkAcceptWindowDefault
}
