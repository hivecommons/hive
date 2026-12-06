package dashboard

import (
	"fmt"
	"os"
	"os/exec"

	"golang.org/x/sys/unix"
)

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

// RemoveTree removes name relative to an already validated parent, falling
// back to the file owner's UID. Never pass an unanchored path to a fallback.
func RemoveTree(parent *os.File, name string) error {
	path := fmt.Sprintf("/dev/fd/%d/%s", parent.Fd(), name)
	err := os.RemoveAll(path)
	if err == nil || !isPermError(err) {
		return err
	}
	owner, lookupErr := fileOwnerName(path)
	if lookupErr != nil {
		return fmt.Errorf("remove: %w; owner lookup: %v", err, lookupErr)
	}
	makeAnchoredTreeWritable(parent, name, owner)
	cmd := exec.Command("su-exec", owner, "rm", "-rf", "--", "/dev/fd/3/"+name)
	cmd.ExtraFiles = []*os.File{parent}
	if suErr := cmd.Run(); suErr != nil {
		return fmt.Errorf("remove: %w; su-exec rm: %v", err, suErr)
	}
	return nil
}

// makeAnchoredTreeWritable pins the selected directory without following a
// final symlink, so a replacement cannot redirect chmod to another tree.
func makeAnchoredTreeWritable(parent *os.File, name, owner string) {
	fd, err := unix.Openat(int(parent.Fd()), name, anchorOpenFlag|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return
	}
	dir := os.NewFile(uintptr(fd), name)
	defer dir.Close()
	cmd := exec.Command("su-exec", owner, "chmod", "-R", "u+w", "--", "/dev/fd/3/.")
	cmd.ExtraFiles = []*os.File{dir}
	_ = cmd.Run()
}

// WithAgentConfigLock runs fn while holding the lock the agent config
// writers hold, so a reader can range over cfg.Agents (which those writers
// change in place) without a concurrent map read and write.
func (s *Server) WithAgentConfigLock(fn func()) {
	s.agentConfigMu.Lock()
	defer s.agentConfigMu.Unlock()
	fn()
}
