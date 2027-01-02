package sessionbackend

import (
	"io"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// maxPipeBacklog bounds what a slow pipe command can make the host hold.
// Past it, output is dropped for the pipe only: the session never stalls.
const maxPipeBacklog = 16 << 20

// outputPipe copies session output to a command's stdin (tmux pipe-pane).
type outputPipe struct {
	mu      sync.Mutex
	cond    *sync.Cond
	buf     []byte
	closing bool // no more input; close stdin once buf is written
	gone    bool // the command exited or stopped reading
	flushed chan struct{}
}

// startPipe runs command with the environment env. It must not hold the
// supervisor's secrets.
func startPipe(command string, env []string) (*outputPipe, error) {
	cmd := exec.Command("sh", "-c", command) // #nosec G204 -- the only in-tree PipeCommand setter builds it with single-quote escaping (plukWatchCommand/quote); the other caller is the tmuxcompat pipe-pane emulation whose client is the session's own user, the same trust tmux's own pipe-pane gives its command
	cmd.Env = env
	// Own process group: killing the session, or C-c at the host's
	// terminal, must not take the command down before it has seen EOF.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &outputPipe{flushed: make(chan struct{})}
	p.cond = sync.NewCond(&p.mu)
	go func() {
		_ = cmd.Wait()
		p.mu.Lock()
		p.gone = true
		p.mu.Unlock()
		p.cond.Broadcast()
	}()
	go p.copy(stdin)
	return p, nil
}

func (p *outputPipe) copy(stdin io.WriteCloser) {
	defer close(p.flushed)
	defer stdin.Close()
	for {
		p.mu.Lock()
		for len(p.buf) == 0 && !p.closing && !p.gone {
			p.cond.Wait()
		}
		chunk := p.buf
		p.buf = nil
		stop := p.gone || len(chunk) == 0
		p.mu.Unlock()
		if stop {
			return
		}
		if _, err := stdin.Write(chunk); err != nil {
			p.mu.Lock()
			p.gone = true
			p.mu.Unlock()
			return
		}
	}
}

// write queues output; it never blocks on the command.
func (p *outputPipe) write(b []byte) {
	p.mu.Lock()
	if !p.closing && !p.gone && len(p.buf)+len(b) <= maxPipeBacklog {
		p.buf = append(p.buf, b...)
	}
	p.mu.Unlock()
	p.cond.Signal()
}

func (p *outputPipe) open() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.closing && !p.gone
}

// close ends the command's input after what is queued. The command itself
// is left to finish on EOF.
func (p *outputPipe) close() {
	p.mu.Lock()
	p.closing = true
	p.mu.Unlock()
	p.cond.Broadcast()
}

// waitFlushed waits until the queued output reached the command.
func (p *outputPipe) waitFlushed(timeout time.Duration) {
	select {
	case <-p.flushed:
	case <-time.After(timeout):
	}
}
