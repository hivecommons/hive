package rossoctl

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux"
)

var (
	_ crux.Lifecycle = (*Runtime)(nil)
	_ crux.Observer  = (*Runtime)(nil)
	_ crux.Kicker    = (*Runtime)(nil)
)

const archiveLimit = 8

// Runtime controls a fixed set of logical agents. There is no resident CLI,
// and no session, workspace, or resume handle carried between kicks.
type Runtime struct {
	client   mocaClient
	mu       sync.Mutex
	agents   map[string]*agent
	observer func(string, string, string)
}

type agent struct {
	state               crux.ProcessState
	operatorStopped     bool
	started             time.Time
	pauseAt             time.Time
	trigger, reason, by string
	active              *kick
	dispatch            crux.KickDispatch
	seq                 uint64
	logs                []archive
}

type kick struct {
	cancel context.CancelFunc
	done   chan struct{}
}

type archive struct {
	info crux.KickLogInfo
	text string
}

// New constructs a pilot for named agents, initially stopped. The token is
// control-plane only. Neither endpoint may redirect a request.
func New(controlURL, harnessURL, apiToken string, names ...string) (*Runtime, error) {
	control, err := baseURL(controlURL)
	if err != nil {
		return nil, fmt.Errorf("moca control URL: %w", err)
	}
	harness, err := baseURL(harnessURL)
	if err != nil {
		return nil, fmt.Errorf("moca harness URL: %w", err)
	}
	if strings.TrimSpace(apiToken) == "" {
		return nil, errors.New("moca requires a control-plane API token")
	}
	r := &Runtime{
		client: mocaClient{control: control, harness: harness, token: apiToken, http: http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}},
		agents: make(map[string]*agent, len(names)),
	}
	for _, name := range names {
		if name == "" || r.agents[name] != nil {
			return nil, fmt.Errorf("empty or duplicate moca agent name %q", name)
		}
		r.agents[name] = &agent{state: crux.StateStopped}
	}
	return r, nil
}

func (r *Runtime) lookup(name string) (*agent, error) {
	a := r.agents[name]
	if a == nil {
		return nil, fmt.Errorf("unknown moca agent %q", name)
	}
	return a, nil
}

func (r *Runtime) Start(ctx context.Context, name string) error {
	return r.start(ctx, name, false)
}

func (r *Runtime) Resume(ctx context.Context, name, _, _ string) error {
	return r.start(ctx, name, true)
}

func (r *Runtime) start(ctx context.Context, name string, resume bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, err := r.lookup(name)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if a.state == crux.StatePaused && !resume {
		return fmt.Errorf("moca agent %q is paused", name)
	}
	if a.state == crux.StateStopped || a.state == crux.StatePaused {
		a.state, a.started, a.operatorStopped = crux.StateIdle, time.Now(), false
		a.pauseAt, a.trigger, a.reason, a.by = time.Time{}, "", "", ""
	}
	return nil
}

func (r *Runtime) Stop(name string) error {
	return r.quiesce(name, crux.StateStopped, "", "", "")
}

func (r *Runtime) Pause(name, trigger, reason string) error {
	return r.PauseBy(name, trigger, reason, "")
}

func (r *Runtime) PauseBy(name, trigger, reason, by string) error {
	return r.quiesce(name, crux.StatePaused, trigger, reason, by)
}

func (r *Runtime) quiesce(name string, state crux.ProcessState, trigger, reason, by string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, err := r.lookup(name)
	if err != nil {
		return err
	}
	a.state, a.operatorStopped = state, state == crux.StateStopped
	a.pauseAt, a.trigger, a.reason, a.by = time.Time{}, trigger, reason, by
	if state == crux.StatePaused {
		a.pauseAt = time.Now()
	}
	if a.active != nil {
		a.active.cancel()
	}
	return nil
}

func (r *Runtime) IsPaused(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	a := r.agents[name]
	return a != nil && a.state == crux.StatePaused
}

func (r *Runtime) Restart(ctx context.Context, name string) error {
	r.mu.Lock()
	a, err := r.lookup(name)
	if err == nil {
		err = ctx.Err()
	}
	if err == nil && a.state == crux.StatePaused {
		err = fmt.Errorf("moca agent %q is paused", name)
	}
	if err != nil {
		r.mu.Unlock()
		return err
	}
	a.state, a.started, a.operatorStopped = crux.StateIdle, time.Now(), false
	active := a.active
	if active != nil {
		active.cancel()
	}
	r.mu.Unlock()
	if active == nil {
		return nil
	}
	select {
	case <-active.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *Runtime) RestartWithBootstrap(ctx context.Context, name, prompt string) error {
	if err := r.Restart(ctx, name); err != nil {
		return err
	}
	return r.send(ctx, name, prompt, "bootstrap", false)
}

func (r *Runtime) RestartAfterModelChange(ctx context.Context, name, _ string) error {
	// There is no CLI model-rejection pause to lift in this adapter.
	return r.Restart(ctx, name)
}

func (r *Runtime) ResetRestartCount(name string) error {
	if _, err := r.lookup(name); err != nil {
		return err
	}
	return errors.New("moca has no resident process or crash-loop counter")
}

func validate(a *agent, name string) error {
	switch a.state {
	case crux.StatePaused, crux.StateStopped:
		return fmt.Errorf("moca agent %q is %s", name, a.state)
	}
	if a.active != nil {
		return crux.ErrAgentBusy
	}
	return nil
}

func (r *Runtime) ValidateKick(name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, err := r.lookup(name)
	if err != nil {
		return err
	}
	return validate(a, name)
}

func (r *Runtime) SendKick(name, prompt string) error {
	return r.SendKickWithSource(name, prompt, "send-kick")
}

func (r *Runtime) SendKickWithSource(name, prompt, source string) error {
	return r.send(context.Background(), name, prompt, source, false)
}

func (r *Runtime) SendKickAsync(name, prompt string) (bool, error) {
	err := r.send(context.Background(), name, prompt, "send-kick", true)
	return err == nil, err
}

func (r *Runtime) send(parent context.Context, name, prompt, source string, async bool) error {
	r.mu.Lock()
	a, err := r.lookup(name)
	if err == nil {
		err = validate(a, name)
	}
	if err == nil {
		err = parent.Err()
	}
	if err != nil {
		r.mu.Unlock()
		return err
	}
	ctx, cancel := context.WithTimeout(parent, turnTimeout)
	k := &kick{cancel: cancel, done: make(chan struct{})}
	a.active, a.state = k, crux.StateRunning
	a.dispatch = crux.KickDispatch{Agent: name, Phase: crux.KickPhasePending, QueuedAt: time.Now()}
	r.mu.Unlock()
	if async {
		go r.run(ctx, k, a, name, prompt, source)
		return nil
	}
	return r.run(ctx, k, a, name, prompt, source)
}

func (r *Runtime) run(ctx context.Context, k *kick, a *agent, name, prompt, source string) error {
	text, err := r.client.turn(ctx, prompt)
	r.mu.Lock()
	if ctx.Err() != nil {
		text, err = "", ctx.Err()
	}
	k.cancel()
	a.active = nil
	if a.state == crux.StateRunning {
		a.state = crux.StateIdle
	}
	a.dispatch.SettledAt = time.Now()
	a.dispatch.Phase = crux.KickPhaseDelivered
	if err != nil {
		a.dispatch.Phase, a.dispatch.Error = crux.KickPhaseFailed, err.Error()
		text = a.dispatch.Error
	}
	a.seq++
	if len(a.logs) == archiveLimit {
		copy(a.logs, a.logs[1:])
		a.logs = a.logs[:archiveLimit-1]
	}
	info := crux.KickLogInfo{ID: strconv.FormatUint(a.seq, 10), Timestamp: a.dispatch.QueuedAt,
		SizeBytes: int64(len(text)), Reason: a.dispatch.Phase, Source: "transcript"}
	a.logs = append(a.logs, archive{info: info, text: text})
	observer := r.observer
	close(k.done)
	r.mu.Unlock()
	if observer != nil {
		if err == nil {
			observer(name, crux.KickEventDelivered, source)
		}
		detail := info.Reason
		if source != "" {
			detail += " source=" + source
		}
		observer(name, crux.KickEventArchived, detail)
	}
	return err
}

func (r *Runtime) KickDispatchState(name string) (crux.KickDispatch, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if a := r.agents[name]; a != nil && a.dispatch.Phase != "" {
		return a.dispatch, true
	}
	return crux.KickDispatch{}, false
}

func (r *Runtime) SetKickObserver(fn func(string, string, string)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.observer = fn
}

func (a *agent) status(name string) *crux.Process {
	p := &crux.Process{Name: name, ID: name, State: a.state, OperatorStopped: a.operatorStopped,
		Paused: a.state == crux.StatePaused, PausedAt: a.pauseAt, PausedTrigger: a.trigger,
		PausedReason: a.reason, PausedBy: a.by, LastKickError: a.dispatch.Error}
	if !a.started.IsZero() {
		started := a.started
		p.StartedAt, p.HasLaunched = &started, true
	}
	if a.dispatch.Phase != "" {
		queued := a.dispatch.QueuedAt
		p.LastKick = &queued
		if a.active != nil {
			p.BusySince = queued
		}
	}
	return p
}

func (r *Runtime) GetStatus(name string) (*crux.Process, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, err := r.lookup(name)
	if err != nil {
		return nil, err
	}
	return a.status(name), nil
}

func (r *Runtime) GetStatusFast(name string) (*crux.Process, error) { return r.GetStatus(name) }

func (r *Runtime) AllStatuses() map[string]*crux.Process {
	r.mu.Lock()
	defer r.mu.Unlock()
	snapshots := make(map[string]*crux.Process, len(r.agents))
	for name, a := range r.agents {
		snapshots[name] = a.status(name)
	}
	return snapshots
}

func (r *Runtime) ResolveAgent(name string) string {
	if r.agents[name] == nil {
		return ""
	}
	return name
}

func (r *Runtime) GetOutput(name string, lines int) ([]string, error) {
	text, err := r.CaptureFullLog(name)
	if err != nil || text == "" {
		return nil, err
	}
	out := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	if lines > 0 && lines < len(out) {
		out = out[len(out)-lines:]
	}
	return out, nil
}

func (r *Runtime) GetBufferOutput(name string, lines int) ([]string, error) {
	return r.GetOutput(name, lines)
}

func (r *Runtime) CaptureFullLog(name string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, err := r.lookup(name)
	if err != nil || len(a.logs) == 0 {
		return "", err
	}
	return a.logs[len(a.logs)-1].text, nil
}

func (r *Runtime) FullLogHeader(name string) string {
	if r.agents[name] == nil {
		return ""
	}
	return "# source: transcript\n# backend: moca " + MocaVersion + "\n"
}

func (r *Runtime) ListKickLogs(name string) ([]crux.KickLogInfo, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, err := r.lookup(name)
	if err != nil {
		return nil, err
	}
	logs := make([]crux.KickLogInfo, len(a.logs))
	for i, log := range a.logs {
		logs[len(logs)-1-i] = log.info
	}
	return logs, nil
}

func (r *Runtime) ReadKickLog(name, id string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, err := r.lookup(name)
	if err != nil {
		return "", err
	}
	for _, log := range a.logs {
		if log.info.ID == id {
			return log.text, nil
		}
	}
	return "", fmt.Errorf("unknown moca kick log %q", id)
}
