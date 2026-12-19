package cruxtest

import "github.com/hivecommons/hive/crux"

// The Recorder's Observer family: the status lookups the serve routes and
// the claim liveness reaper read. GetStatus and GetStatusFast honor Err,
// as the Recorder doc promises — a test that injects Err simulates a
// runtime that cannot answer, not one that lacks the agent.

func (r *Recorder) GetStatus(name string) (*crux.Process, error) {
	r.record("GetStatus", name)
	if r.Err != nil {
		return nil, r.Err
	}
	p, err := r.lookup(name)
	if err != nil {
		return nil, err
	}
	c := copyProcess(p)
	r.mu.Lock()
	pane := append([]string(nil), r.Pane[name]...)
	r.mu.Unlock()
	if len(pane) > 0 {
		c.SetPaneCapture(pane, tail)
	}
	return c, nil
}

func tail(lines []string, n int) []string {
	if n <= 0 || n >= len(lines) {
		return lines
	}
	return lines[len(lines)-n:]
}

func (r *Recorder) GetStatusFast(name string) (*crux.Process, error) {
	r.record("GetStatusFast", name)
	if r.Err != nil {
		return nil, r.Err
	}
	p, err := r.lookup(name)
	if err != nil {
		return nil, err
	}
	return copyProcess(p), nil
}
