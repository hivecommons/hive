package commands

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/hivecommons/hive/pkg/hivectl"
	"github.com/spf13/cobra"
)

// `hivectl decide` (hivecommons/hive#24268): the scriptable front door to the
// dashboard's "Let hive decide". The dashboard's POST
// /api/repos/{owner}/{repo}/items/{number}/decide-delegated already resolves
// the caller's identity (per-user session, hub proxy or shared dashboard
// token), enforces the repo-hold role bar and the decisions.delegate.enabled
// gate, and writes the same audit events and operator-action ledger records
// whichever client reaches it — so this command adds only a transport, never
// a second authorization path. It authenticates with the client's existing
// lanes (`hivectl login` session cookie, HIVE_DASHBOARD_COOKIE, or the shared
// HIVE_DASHBOARD_TOKEN), which is exactly what the dashboard's own browser
// fetch presents, and the server answers 202 with the started job, 409 when
// one is already running, and 403/401 with the dashboard's own refusals.
//
// The job runs in the background on the hive: without --wait the command
// prints the started job; --wait polls the status endpoint until the job is
// done or failed; --status only reads the latest job (in memory or from the
// operator-action ledger) without starting one.

const (
	// decideDefaultMaxWait bounds --wait when --max-wait is not given.
	decideDefaultMaxWait = 10 * time.Minute
)

// decidePollInterval is how often --wait re-reads the job's status; a var so
// tests can shorten it.
var decidePollInterval = 2 * time.Second

// Job statuses the dashboard reports (delegatedJobStatus* server-side).
const (
	decideJobStatusRunning = "running"
	decideJobStatusFailed  = "failed"
)

// cliDelegatedDecision is the verdict the dashboard's job carries.
type cliDelegatedDecision struct {
	Verdict string `json:"verdict"`
	Rule    string `json:"rule"`
	Text    string `json:"text"`
}

// cliDelegatedJob is the wire shape of one "Let hive decide" job, as the
// dashboard's POST answer and GET status report it.
type cliDelegatedJob struct {
	ID         string                `json:"id"`
	Repo       string                `json:"repo"`
	Number     int                   `json:"number"`
	Type       string                `json:"type"`
	Status     string                `json:"status"`
	Requester  string                `json:"requester"`
	StartedAt  time.Time             `json:"started_at"`
	EndedAt    *time.Time            `json:"ended_at,omitempty"`
	Decision   *cliDelegatedDecision `json:"decision,omitempty"`
	Notes      []string              `json:"notes,omitempty"`
	Error      string                `json:"error,omitempty"`
	Items      []cliDelegatedItem    `json:"items,omitempty"`
	FromLedger bool                  `json:"from_ledger,omitempty"`
}

// cliDelegatedItem is one nested pull request's outcome inside an issue job.
type cliDelegatedItem struct {
	Number   int                   `json:"number"`
	Status   string                `json:"status"`
	Decision *cliDelegatedDecision `json:"decision,omitempty"`
	Error    string                `json:"error,omitempty"`
}

// decideRefTarget parses `owner/repo#N` (or `owner/repo N`, or a github.com
// issue/pull URL) into the item the decision targets.
func decideRefTarget(args []string) (owner, repo string, number int, err error) {
	ref := strings.TrimSpace(strings.Join(args, "#"))
	ref = strings.TrimPrefix(ref, "https://github.com/")
	ref = strings.Replace(ref, "/issues/", "#", 1)
	ref = strings.Replace(ref, "/pull/", "#", 1)
	full, num, ok := strings.Cut(ref, "#")
	if !ok {
		return "", "", 0, &usageError{message: fmt.Sprintf("expected owner/repo#N, got %q", strings.Join(args, " "))}
	}
	owner, name, ok := strings.Cut(strings.Trim(full, "/"), "/")
	n, convErr := strconv.Atoi(strings.TrimSpace(num))
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") || convErr != nil || n <= 0 {
		return "", "", 0, &usageError{message: fmt.Sprintf("expected owner/repo#N, got %q", strings.Join(args, " "))}
	}
	return owner, name, n, nil
}

// decideDelegatedPath is the dashboard route both the browser and this
// command call; the server's checks are the authorization, not the client.
func decideDelegatedPath(owner, repo string, number int) string {
	return fmt.Sprintf("/api/repos/%s/%s/items/%d/decide-delegated", url.PathEscape(owner), url.PathEscape(repo), number)
}

func newDecideCommand(env *commandEnv) *cobra.Command {
	var (
		itemType   string
		reason     string
		force      bool
		noMerge    bool
		prs        []int
		statusOnly bool
		wait       bool
		maxWait    time.Duration
	)
	cmd := &cobra.Command{
		Use:   "decide owner/repo#N",
		Short: "Let hive decide a needs-decision item as your delegate, outside the browser",
		Long: "Start a delegated decision on one item through the dashboard's own\n" +
			"POST /api/repos/{owner}/{repo}/items/{number}/decide-delegated route — the same\n" +
			"identity, role, decisions.delegate.enabled gate, audit trail and operator-action\n" +
			"ledger records as the dashboard's \"Let hive decide\", so the browser session stops\n" +
			"being the only front door (hivecommons/hive#24268).\n\n" +
			"Authentication is this client's usual lanes: the `hivectl login` session cookie\n" +
			"(HIVE_DASHBOARD_COOKIE overrides it) or the shared HIVE_DASHBOARD_TOKEN. The hive\n" +
			"resolves the acting GitHub user from them and refuses the request exactly as it\n" +
			"refuses the dashboard's own click: 401 without a user, 403 without permission or\n" +
			"with delegated decisions disabled, 409 when a job already runs for the item.\n\n" +
			"The job runs in the background: the command prints the started job and exits 0.\n" +
			"--wait polls its status until it is done or failed (exit 1 on failure);\n" +
			"--status reads the latest job without starting one.",
		Args: wrapArgs(cobra.RangeArgs(1, 2)),
		Example: "  hivectl decide hivecommons/hive#15126\n" +
			"  hivectl decide hivecommons/hive#15126 --wait\n" +
			"  hivectl decide hivecommons/hive#15126 --type pr --no-merge --reason \"reviewer requires_human\"\n" +
			"  hivectl decide hivecommons/hive#15126 --status -o json",
		RunE: func(cmd *cobra.Command, args []string) error {
			owner, repo, number, err := decideRefTarget(args)
			if err != nil {
				return err
			}
			client, err := env.client()
			if err != nil {
				return err
			}
			path := decideDelegatedPath(owner, repo, number)
			if statusOnly {
				result, err := client.Do(cmd.Context(), http.MethodGet, path, nil, nil)
				if err != nil {
					return decideStartRefusal(err)
				}
				return env.printDecideJob(cmd, result)
			}
			body := map[string]any{}
			if itemType != "" {
				body["type"] = strings.ToLower(strings.TrimSpace(itemType))
			}
			if reason != "" {
				body["reason"] = reason
			}
			if force {
				body["force"] = true
			}
			if noMerge {
				body["no_merge"] = true
			}
			if len(prs) > 0 {
				body["prs"] = prs
			}
			result, err := client.Do(cmd.Context(), http.MethodPost, path, nil, body)
			var job cliDelegatedJob
			switch {
			case err == nil:
				if err := decodeResult(result, &job, "delegated decision"); err != nil {
					return err
				}
			default:
				var apiErr *hivectl.APIError
				if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusConflict {
					return decideStartRefusal(err)
				}
				// 409 answers with the job another request is already running.
				// Without --wait that is the answer; with --wait it is the job
				// to follow, the same way a fresh 202 would be.
				if json.Unmarshal(apiErr.Body, &job) != nil || job.ID == "" {
					return decideStartRefusal(err)
				}
				if !wait {
					_ = env.printDecideJob(cmd, job)
					return &hivectl.APIError{StatusCode: apiErr.StatusCode,
						Message: fmt.Sprintf("a delegated decision is already running for %s/%s#%d; re-run with --wait to follow it", owner, repo, number),
						Body:    apiErr.Body}
				}
			}
			if !wait {
				return env.printDecideJob(cmd, job)
			}
			job, err = awaitDecideJob(cmd, client, path, job, maxWait)
			if err != nil {
				return err
			}
			if job.Status == decideJobStatusFailed {
				_ = env.printDecideJob(cmd, job)
				return fmt.Errorf("delegated decision failed for %s/%s#%d: %s", owner, repo, number, compactString(job.Error))
			}
			return env.printDecideJob(cmd, job)
		},
	}
	cmd.Flags().StringVar(&itemType, "type", "", "item kind as the tracker row showed it: issue or pr (default: the hive reads the item)")
	cmd.Flags().StringVar(&reason, "reason", "", "the park's reason, as the tracker row sent it to the dashboard")
	cmd.Flags().BoolVar(&force, "force", false, "re-run past the \"already recorded\" check on a stuck decision")
	cmd.Flags().BoolVar(&noMerge, "no-merge", false, "decide without the merger role: an approval is /lgtm + /approve, never a merge queued")
	cmd.Flags().IntSliceVar(&prs, "prs", nil, "issue only: comma-separated open pull requests to decide one by one (two or more)")
	cmd.Flags().BoolVar(&statusOnly, "status", false, "read the latest job's status instead of starting one")
	cmd.Flags().BoolVar(&wait, "wait", false, "poll the job until it is done or failed")
	cmd.Flags().DurationVar(&maxWait, "max-wait", decideDefaultMaxWait, "bound for --wait (default 10m)")
	return cmd
}

// awaitDecideJob polls the status endpoint until the job leaves running, the
// caller cancels, or the --max-wait bound is reached. It returns the last
// read job either way, so the caller can print what is known.
func awaitDecideJob(cmd *cobra.Command, client *hivectl.Client, path string, job cliDelegatedJob, maxWait time.Duration) (cliDelegatedJob, error) {
	deadline := time.Now().Add(maxWait)
	for job.Status == decideJobStatusRunning {
		waitFor := decidePollInterval
		if remaining := time.Until(deadline); remaining <= 0 {
			return job, fmt.Errorf("delegated decision still running after %s; re-run with --status to read it", maxWait)
		} else if remaining < waitFor {
			waitFor = remaining
		}
		select {
		case <-cmd.Context().Done():
			return job, cmd.Context().Err()
		case <-time.After(waitFor):
		}
		result, err := client.Do(cmd.Context(), http.MethodGet, path, nil, nil)
		if err != nil {
			// A failed status read is not a failed decision: keep polling
			// while the bound allows, and report the read error only when it
			// never succeeded again.
			if deadlinePassed := time.Now().After(deadline); deadlinePassed {
				return job, err
			}
			continue
		}
		var next cliDelegatedJob
		if err := decodeResult(result, &next, "delegated decision status"); err != nil {
			return job, err
		}
		job = next
	}
	return job, nil
}

// printDecideJob prints one job (and, on a fan-out, each nested pull
// request's outcome) as a table, or raw for the non-table outputs.
func (e *commandEnv) printDecideJob(cmd *cobra.Command, job any) error {
	if e.options.output != "table" {
		return e.print(cmd, job)
	}
	var typed cliDelegatedJob
	switch v := job.(type) {
	case cliDelegatedJob:
		typed = v
	default:
		if err := decodeResult(job, &typed, "delegated decision"); err != nil {
			return err
		}
	}
	out := cmd.OutOrStdout()
	writer := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(writer, "REPO\tNUMBER\tTYPE\tSTATUS\tVERDICT\tRULE\tDETAIL")
	rows := []decideJobRow{{
		number: typed.Number, typ: typed.Type, status: typed.Status,
		verdict: decideVerdictWord(typed.Decision), rule: decideRuleWord(typed.Decision),
		detail: decideJobDetail(typed),
	}}
	for _, it := range typed.Items {
		rows = append(rows, decideJobRow{
			number: it.Number, typ: "pr", status: it.Status,
			verdict: decideVerdictWord(it.Decision), rule: decideRuleWord(it.Decision),
			detail: compactString(it.Error),
		})
	}
	for _, row := range rows {
		_, _ = fmt.Fprintf(writer, "%s\t%d\t%s\t%s\t%s\t%s\t%s\n",
			compactString(typed.Repo), row.number, compactString(row.typ), compactString(row.status), row.verdict, row.rule, row.detail)
	}
	return writer.Flush()
}

// decideJobRow is one table row: the job itself, or one nested pull request.
type decideJobRow struct {
	number  int
	typ     string
	status  string
	verdict string
	rule    string
	detail  string
}

func decideVerdictWord(d *cliDelegatedDecision) string {
	if d == nil || d.Verdict == "" {
		return "-"
	}
	return compactString(d.Verdict)
}

func decideRuleWord(d *cliDelegatedDecision) string {
	if d == nil || d.Rule == "" {
		return "-"
	}
	return compactString(d.Rule)
}

// decideJobDetail is a job's outcome in a few words: its error when it
// failed, else its notes, else the verdict's own text.
func decideJobDetail(job cliDelegatedJob) string {
	if job.Error != "" {
		return job.Error
	}
	if len(job.Notes) > 0 {
		return strings.Join(job.Notes, "; ")
	}
	if job.Decision != nil {
		return compactString(job.Decision.Text)
	}
	return ""
}

// decideStartRefusal keeps an API refusal's status and message but points the
// 401/403 the route answers at the lanes this command authenticates with.
func decideStartRefusal(err error) error {
	var apiErr *hivectl.APIError
	if !errors.As(err, &apiErr) {
		return err
	}
	switch apiErr.StatusCode {
	case http.StatusUnauthorized:
		apiErr.Message = strings.TrimSpace(apiErr.Message + "\nauthenticate with `hivectl login` (session cookie) or HIVE_DASHBOARD_TOKEN, as the dashboard's own browser session does")
	case http.StatusForbidden:
		apiErr.Message = strings.TrimSpace(apiErr.Message + "\nthe hive enforces the same gate for this command as for the dashboard's \"Let hive decide\"")
	}
	return apiErr
}
