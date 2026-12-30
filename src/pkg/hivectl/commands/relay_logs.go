package commands

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"sync"

	"github.com/spf13/cobra"

	"github.com/hivecommons/hive/pkg/hivectl"
)

// newRelayLogsCommand is `relay logs`.
func newRelayLogsCommand(env *commandEnv) *cobra.Command {
	var tail int
	var follow bool
	cmd := &cobra.Command{
		Use:   "logs <name>",
		Short: "Follow the logs of a relay and all its copies as one stream",
		Long: "Print the relay log of every running copy of <name> as one stream, each line marked with the copy it " +
			"came from, and keep following until interrupted or until they have all stopped. Interrupting stops only " +
			"this view, never a relay. Name one copy, such as <name>.2, to see only that one. A copy started later is " +
			"not picked up; run the command again.\n\n" +
			"This is the relay's own output (connections, assigned tasks, results), not the agent's session.",
		Example: "  hivectl relay logs acme-opus\n  hivectl relay logs acme-opus --tail 200\n  hivectl relay logs acme-opus.2 --follow=false",
		Args:    argsExact(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return env.runRelayLogs(cmd, args[0], tail, follow)
		},
	}
	cmd.Flags().IntVar(&tail, "tail", 20, "lines of history to print from each copy")
	cmd.Flags().BoolVar(&follow, "follow", true, "keep printing new lines; --follow=false prints the history and exits")
	return cmd
}

// runRelayLogs prints the container log of name, and of each of its copies, as
// one stream (`relay logs`).
func (e *commandEnv) runRelayLogs(cmd *cobra.Command, name string, tail int, follow bool) error {
	if tail < 0 {
		return &usageError{message: fmt.Sprintf("--tail must be 0 or more, got %d", tail)}
	}
	display, _, _, _, err := e.relayTarget(cmd, name)
	if err != nil {
		return err
	}
	deps, err := e.hivesDeps()
	if err != nil {
		return err
	}
	set, err := loadProfiles(cmd, deps, false)
	if err != nil {
		return err
	}
	numbers, err := deps.store.RelayCopyNumbers(set, display)
	if err != nil {
		return err
	}
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	type source struct {
		name  string
		relay *hivectl.ContributorRelay
	}
	var sources []source
	for _, n := range append([]int{1}, numbers...) {
		copyName := hivectl.RelayCopyName(display, n)
		relay, err := hivectl.RunningContributor(ctx, deps.store.InstanceStore(copyName))
		if err != nil {
			return fmt.Errorf("read relay %s: %w", copyName, err)
		}
		switch {
		case relay == nil:
			continue
		case relay.ContainerName == "":
			return fmt.Errorf("%s runs without a container, so there is no container log to follow; its log file is %s", copyName, relay.LogFile)
		case relay.Mode == "krun":
			// Its log is the drawn console screen, not lines.
			return fmt.Errorf("%s runs in a krun microVM, whose log is its console screen; open it with '%s attach %s'", copyName, relay.ContainerRuntime, relay.ContainerName)
		}
		sources = append(sources, source{copyName, relay})
	}
	if len(sources) == 0 {
		return fmt.Errorf("%s is not running; start it with 'hivectl relay start %s'", display, display)
	}

	var mu sync.Mutex // one line at a time on the shared output
	var wg sync.WaitGroup
	errs := make([]error, len(sources))
	for i, s := range sources {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out := &relayLogWriter{mu: &mu, out: cmd.OutOrStdout(), prefix: "[" + s.name + "] "}
			args := []string{"logs", "--tail", strconv.Itoa(tail)}
			if follow {
				args = append(args, "-f")
			}
			run := exec.CommandContext(ctx, s.relay.ContainerRuntime, append(args, s.relay.ContainerName)...) // #nosec G204 -- runtime checked by RunningContributor, name from the relay's own record
			// The same writer for both, so exec never writes to it twice at once.
			run.Stdout, run.Stderr = out, out
			err := run.Run()
			out.flush()
			if err != nil && ctx.Err() == nil {
				errs[i] = fmt.Errorf("read the log of %s: %w", s.name, err)
			}
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

// relayLogWriter writes whole lines to out, each with a prefix, so the logs of
// several relays can share one output without mixing within a line.
type relayLogWriter struct {
	mu      *sync.Mutex
	out     io.Writer
	prefix  string
	partial []byte
}

func (w *relayLogWriter) Write(p []byte) (int, error) {
	w.partial = append(w.partial, p...)
	end := bytes.LastIndexByte(w.partial, '\n')
	if end < 0 {
		return len(p), nil
	}
	var b bytes.Buffer
	for _, line := range bytes.SplitAfter(w.partial[:end+1], []byte("\n")) {
		if len(line) > 0 {
			b.WriteString(w.prefix)
			b.Write(line)
		}
	}
	w.partial = append([]byte(nil), w.partial[end+1:]...)
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, err := w.out.Write(b.Bytes()); err != nil {
		return 0, err
	}
	return len(p), nil
}

// flush writes a last line that did not end in a newline.
func (w *relayLogWriter) flush() {
	if len(w.partial) > 0 {
		_, _ = w.Write([]byte("\n"))
	}
}
