// Command hive-doctor-file is the hive doctor's ONLY issue-writing path.
//
// The doctor runs as a contributor's ClankeR relay on the contributor's own
// machine, so it has no hive App credential and no access to an in-hive
// request watcher. What it does have is the contributor's `gh` login. This
// command turns that login into a bounded, deduplicated reporter:
//
//   - every write goes through pkg/doctor.Filer, which enforces the per-run cap
//     and, with a FileLedger, a per-hive per-day cap that survives runs;
//   - a duplicate search runs before every write, by the hidden per-hive signal
//     marker, so the same signal becomes a comment, never a second issue;
//   - the action is checked against the doctor's declared set, so the command
//     cannot be used for a merge, a config change, an upgrade or anything else
//     the role refuses.
//
// The kick names this command and only this command. It is not a wrapper that
// other tools can bypass on the hive side; it is the only filing command the
// doctor is given.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/doctor"
)

// exit codes: 0 wrote or commented; 1 the write failed; 2 the request was
// refused before any write; 3 the doctor's own caps refused it.
const (
	exitOK      = 0
	exitFailed  = 1
	exitRefused = 2
	exitCapped  = 3
)

type options struct {
	repo        string
	action      string
	hiveID      string
	hiveSlug    string
	hiveName    string
	spokeURL    string
	projectOrg  string
	acmm        int
	version     string
	commit      string
	clusterID   string
	signal      string
	summary     string
	checked     string
	repro       string
	contributor string
	ledgerPath  string
	dryRun      bool
}

// runner runs an external command and returns its stdout. It is an interface
// so the tests can assert the exact gh invocations without a network.
type runner interface {
	Output(ctx context.Context, name string, args ...string) ([]byte, error)
}

type execRunner struct{}

func (execRunner) Output(ctx context.Context, name string, args ...string) ([]byte, error) {
	// #nosec G204 -- argv is built from validated flags and passed as a slice,
	// never through a shell.
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && len(exitErr.Stderr) > 0 {
			return out, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(exitErr.Stderr)))
		}
		return out, fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return out, nil
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, execRunner{}))
}

func run(args []string, stdout, stderr io.Writer, cmdRunner runner) int {
	opts, err := parseOptions(args, stderr)
	if err != nil {
		return exitRefused
	}
	action := doctor.Action(opts.action)
	if !doctor.Allowed(action) {
		reason, refused := doctor.Refusal(action)
		fmt.Fprintf(stderr, "hive-doctor-file: action %q is not a declared hive-doctor action; nothing was written\n", opts.action)
		if refused {
			fmt.Fprintf(stderr, "hive-doctor-file: refused because %s\n", reason)
		}
		return exitRefused
	}

	payload := doctor.Payload{
		HiveID:      opts.hiveID,
		HiveSlug:    opts.hiveSlug,
		HiveName:    opts.hiveName,
		SpokeURL:    opts.spokeURL,
		ProjectOrg:  opts.projectOrg,
		ACMMLevel:   opts.acmm,
		Version:     opts.version,
		Commit:      opts.commit,
		ClusterID:   opts.clusterID,
		Signal:      opts.signal,
		Summary:     opts.summary,
		Checked:     splitList(opts.checked),
		Repro:       opts.repro,
		Contributor: opts.contributor,
		CapturedAt:  time.Now(),
	}
	if err := payload.Validate(); err != nil {
		fmt.Fprintf(stderr, "hive-doctor-file: %v; nothing was written\n", err)
		return exitRefused
	}
	if opts.dryRun {
		fmt.Fprintln(stdout, payload.Title())
		fmt.Fprintln(stdout)
		fmt.Fprint(stdout, payload.Body())
		return exitOK
	}

	sink := cliSink{runner: cmdRunner, repo: opts.repo}
	ledger := doctor.FileLedger{HiveID: payload.HiveID, Path: opts.ledgerPath}
	filer := doctor.NewFilerWithLedger(sink, time.Now, ledger)
	// One CLI invocation files at most one report. The session-wide courtesy
	// limit is in the role policy; only the day ledger spans invocations.
	filer.BeginRun()
	outcome, err := filer.File(context.Background(), payload)
	fmt.Fprintln(stdout, outcome.Reason)
	if err != nil {
		fmt.Fprintf(stderr, "hive-doctor-file: %v\n", err)
		return exitFailed
	}
	switch outcome.Kind {
	case doctor.OutcomeFiled, doctor.OutcomeCommented:
		return exitOK
	case doctor.OutcomeRefused:
		if strings.Contains(outcome.Reason, "writes per") {
			return exitCapped
		}
		return exitRefused
	}
	return exitFailed
}

func parseOptions(args []string, stderr io.Writer) (options, error) {
	var opts options
	fs := flag.NewFlagSet("hive-doctor-file", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&opts.repo, "repo", "", "owner/repo the report is filed in (required)")
	fs.StringVar(&opts.action, "action", string(doctor.ActionFileIssue), "declared doctor action to perform (file-issue)")
	fs.StringVar(&opts.hiveID, "hive-id", "", "hive id (required)")
	fs.StringVar(&opts.hiveSlug, "hive-slug", "", "hive slug")
	fs.StringVar(&opts.hiveName, "hive-name", "", "hive display name")
	fs.StringVar(&opts.spokeURL, "spoke-url", "", "hive dashboard URL")
	fs.StringVar(&opts.projectOrg, "project-org", "", "project organization")
	fs.IntVar(&opts.acmm, "acmm", 0, "ACMM level")
	fs.StringVar(&opts.version, "version", "", "running hive version (required)")
	fs.StringVar(&opts.commit, "commit", "", "running hive commit (required)")
	fs.StringVar(&opts.clusterID, "cluster-id", "", "cluster id")
	fs.StringVar(&opts.signal, "signal", "", "diagnostic signal name (required)")
	fs.StringVar(&opts.summary, "summary", "", "one-sentence failure summary (required)")
	fs.StringVar(&opts.checked, "checked", "", "diagnostics read, separated by ';' (required)")
	fs.StringVar(&opts.repro, "repro", "", "repro command, log pointer or metric (required)")
	fs.StringVar(&opts.contributor, "contributor", "", "GitHub login of the contributor whose relay ran the doctor (required)")
	fs.StringVar(&opts.ledgerPath, "ledger", "", "daily ledger file (default: ~/.hive-doctor/ledger-<hive>.json)")
	fs.BoolVar(&opts.dryRun, "dry-run", false, "validate and print the report without writing")
	if err := fs.Parse(args); err != nil {
		return options{}, err
	}
	if strings.TrimSpace(opts.repo) == "" {
		return options{}, errors.New("--repo is required")
	}
	return opts, nil
}

func splitList(s string) []string {
	parts := strings.Split(s, ";")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// cliSink files through the contributor's gh login. Read and write are the
// two commands a relay already has; the doctor adds no credential of its own.
type cliSink struct {
	runner runner
	repo   string
}

// listLimit bounds the duplicate search. A doctor's own volume cap is ten
// writes a day, so a marker older than 200 open issues is outside the window
// this search can miss in practice; the bound keeps the read cheap.
const listLimit = 200

func (s cliSink) FindOpen(ctx context.Context, signalKey string) (*doctor.ExistingIssue, error) {
	out, err := s.runner.Output(ctx, "gh", "issue", "list",
		"--repo", s.repo, "--state", "open", "--limit", strconv.Itoa(listLimit),
		"--json", "number,url,body")
	if err != nil {
		return nil, err
	}
	var rows []struct {
		Number int    `json:"number"`
		URL    string `json:"url"`
		Body   string `json:"body"`
	}
	if err := json.Unmarshal(out, &rows); err != nil {
		return nil, fmt.Errorf("could not parse gh issue list output: %w", err)
	}
	marker := doctor.MarkerForSignalKey(signalKey)
	for _, row := range rows {
		if strings.Contains(row.Body, marker) {
			return &doctor.ExistingIssue{Number: row.Number, URL: row.URL}, nil
		}
	}
	return nil, nil
}

func (s cliSink) Create(ctx context.Context, payload doctor.Payload) (doctor.ExistingIssue, error) {
	file, cleanup, err := writeTempBody(payload.Body())
	if err != nil {
		return doctor.ExistingIssue{}, err
	}
	defer cleanup()
	out, err := s.runner.Output(ctx, "gh", "issue", "create",
		"--repo", s.repo, "--title", payload.Title(), "--body-file", file)
	if err != nil {
		return doctor.ExistingIssue{}, err
	}
	return parseIssueRef(string(out)), nil
}

func (s cliSink) Comment(ctx context.Context, issue doctor.ExistingIssue, payload doctor.Payload) error {
	file, cleanup, err := writeTempBody(payload.Body())
	if err != nil {
		return err
	}
	defer cleanup()
	_, err = s.runner.Output(ctx, "gh", "issue", "comment", strconv.Itoa(issue.Number),
		"--repo", s.repo, "--body-file", file)
	return err
}

func writeTempBody(body string) (string, func(), error) {
	f, err := os.CreateTemp("", "hive-doctor-*.md")
	if err != nil {
		return "", func() {}, err
	}
	name := f.Name()
	cleanup := func() { os.Remove(name) }
	if _, err := f.WriteString(body); err != nil {
		f.Close()
		cleanup()
		return "", func() {}, err
	}
	if err := f.Close(); err != nil {
		cleanup()
		return "", func() {}, err
	}
	return name, cleanup, nil
}

// parseIssueRef reads the issue URL gh prints on create. A create that
// succeeded but printed an unparseable URL still counts as filed; number 0 is
// reported rather than failing the run.
func parseIssueRef(out string) doctor.ExistingIssue {
	for _, field := range strings.Fields(out) {
		if !strings.Contains(field, "/issues/") {
			continue
		}
		url := strings.TrimRight(field, ".,)")
		ref := doctor.ExistingIssue{URL: url}
		if at := strings.LastIndex(url, "/issues/"); at >= 0 {
			if n, err := strconv.Atoi(strings.TrimSpace(url[at+len("/issues/"):])); err == nil {
				ref.Number = n
			}
		}
		return ref
	}
	return doctor.ExistingIssue{}
}
