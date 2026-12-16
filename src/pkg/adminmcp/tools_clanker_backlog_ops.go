package adminmcp

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

// repository.clanker_requested_backlog: the clanker-requested policy's
// backlog close (hivecommons/hive#23935), the Repos tab's "Close parked
// backlog…" dialog. The preview lists the parked PRs the backlog would close
// (POST /api/clanker-requested/backlog/preview, which changes nothing), and
// the confirm queues exactly that list (POST .../confirm with the list's
// fingerprint). write_confirm reads the list again and is refused when it
// changed; the endpoint refuses a changed list too.

const (
	WriteOpRepositoryClankerBacklog = "repository.clanker_requested_backlog"

	clankerBacklogPreviewPath = "/api/clanker-requested/backlog/preview"
	clankerBacklogConfirmPath = "/api/clanker-requested/backlog/confirm"
)

type clankerBacklogOp struct{}

// clankerBacklogPR is one PR the backlog would close.
type clankerBacklogPR struct {
	Number      int    `json:"number"`
	Title       string `json:"-"`
	AuthorLogin string `json:"author_login"`
	AuthorID    int64  `json:"author_id"`
}

type clankerBacklogList struct {
	repo        string
	prs         []clankerBacklogPR
	fingerprint string
}

func parseClankerBacklogArgs(args map[string]any) (string, error) {
	const where = WriteOpRepositoryClankerBacklog
	if err := rejectUnknownKeys(args, where, "repo"); err != nil {
		return "", err
	}
	repo, _ := args["repo"].(string)
	if repo = strings.TrimSpace(repo); repo == "" {
		return "", fmt.Errorf("%s.repo is required: owner/repo, or a bare name in this hive's org", where)
	}
	return repo, nil
}

// readClankerBacklog checks the repository is one where the backlog is
// offered (effective action park or close) and reads its list.
func readClankerBacklog(ctx context.Context, provider Provider, repoArg string) (clankerBacklogList, error) {
	const what = "clanker-requested settings"
	m, err := readGovernorSettings(ctx, provider, what)
	if err != nil {
		return clankerBacklogList{}, err
	}
	repo, err := clankerProjectRepo(repoArg, stringListValueLoose(m["repos"]))
	if err != nil {
		return clankerBacklogList{}, err
	}
	repos, _ := m["repoClankerRequested"].(map[string]any)
	entry, _ := repos[repo].(map[string]any)
	effective, _ := entry["effective"].(map[string]any)
	action, ok := effective["action"].(string)
	if !ok {
		return clankerBacklogList{}, missingSetting(what, "repoClankerRequested["+repo+"].effective.action")
	}
	if action != string(config.ClankerActionPark) && action != string(config.ClankerActionClose) {
		return clankerBacklogList{}, fmt.Errorf("%s: the backlog close is offered only on a repository whose effective clanker-requested action is park or close; %s's is %s", WriteOpRepositoryClankerBacklog, repo, action)
	}
	data, err := clankerPost(ctx, provider, clankerBacklogPreviewPath, map[string]any{"repo": repo})
	if err != nil {
		return clankerBacklogList{}, fmt.Errorf("the backlog of %s could not be listed: %s", repo, clankerRefusalReason(err))
	}
	return parseClankerBacklogList(repo, data)
}

func parseClankerBacklogList(repo string, data any) (clankerBacklogList, error) {
	out := clankerBacklogList{repo: repo}
	m, _ := data.(map[string]any)
	fingerprint, _ := m["fingerprint"].(string)
	if out.fingerprint = strings.TrimSpace(fingerprint); out.fingerprint == "" {
		return out, fmt.Errorf("the backlog list of %s came back without its fingerprint", repo)
	}
	raw, present := m["prs"]
	items, ok := raw.([]any)
	if present && raw != nil && !ok {
		return out, fmt.Errorf("the backlog list of %s is not a list", repo)
	}
	for _, item := range items {
		pr, _ := item.(map[string]any)
		number, okNumber := wholeNumber(pr["number"])
		if !okNumber || number <= 0 {
			return out, fmt.Errorf("the backlog list of %s holds an entry without a PR number", repo)
		}
		authorID, _ := wholeNumber(pr["authorId"])
		title, _ := pr["title"].(string)
		login, _ := pr["authorLogin"].(string)
		out.prs = append(out.prs, clankerBacklogPR{Number: number, Title: title, AuthorLogin: login, AuthorID: int64(authorID)})
	}
	return out, nil
}

func (clankerBacklogOp) Name() string { return WriteOpRepositoryClankerBacklog }
func (clankerBacklogOp) Description() string {
	return "Close the PRs the clanker-requested policy parked in one repository, the Repos tab's \"Close parked backlog…\" dialog. Offered only where the repository's effective action is park or close. The preview lists every PR it would close through POST /api/clanker-requested/backlog/preview, which changes nothing: open PRs carrying the policy label, without released, relay, automation and now-approved PRs. write_confirm reads the list again and is refused if it changed, then queues exactly those PRs through POST /api/clanker-requested/backlog/confirm, which also refuses a changed list. The hive closes them at most 10 per poll after new PRs, re-checks each one first, posts the close notice on each, and records a clanker_requested_backlog_run audit entry naming you; backlog closes do not count toward the hourly safety limit. Owner only: the endpoints refuse any other role."
}
func (clankerBacklogOp) InputSchema() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{
		"repo": map[string]any{"type": "string", "description": "owner/repo, or a bare name in this hive's org; must be in project.repos."},
	}, "required": []string{"repo"}, "additionalProperties": false}
}

// Preview without a provider checks the arguments and names the endpoint.
func (clankerBacklogOp) Preview(_ context.Context, args map[string]any) (WritePreview, error) {
	repo, err := parseClankerBacklogArgs(args)
	if err != nil {
		return WritePreview{}, err
	}
	return WritePreview{
		Operation:           WriteOpRepositoryClankerBacklog,
		Summary:             "Close the parked clanker-requested backlog of " + repo + " (backlog not read)",
		Target:              repo,
		Request:             WriteRequest{Method: http.MethodPost, Path: clankerBacklogConfirmPath},
		WideningDisclosure:  "No widening: the backlog close only closes PRs. The backlog was not read, so this preview cannot say which PRs it would close.",
		ConfirmationMessage: "Preview this change through write_preview to see every PR it would close.",
	}, nil
}

// ConfirmGuard lists the backlog again at write_confirm. Stale means the list
// is not exactly the one the preview showed.
func (clankerBacklogOp) ConfirmGuard(ctx context.Context, args map[string]any, provider Provider) (string, error) {
	repo, err := parseClankerBacklogArgs(args)
	if err != nil {
		return "", err
	}
	list, err := readClankerBacklog(ctx, provider, repo)
	if err != nil {
		return "", fmt.Errorf("write_confirm lists the backlog again before closing anything, and could not; preview it again: %w", err)
	}
	return list.fingerprint, nil
}

// PreviewWithProvider lists the PRs the backlog would close and builds the
// confirm request for exactly that list.
func (clankerBacklogOp) PreviewWithProvider(ctx context.Context, args map[string]any, provider Provider) (WritePreview, error) {
	op := WriteOpRepositoryClankerBacklog
	repoArg, err := parseClankerBacklogArgs(args)
	if err != nil {
		return WritePreview{}, err
	}
	list, err := readClankerBacklog(ctx, provider, repoArg)
	if err != nil {
		return WritePreview{}, err
	}
	repo := list.repo
	if len(list.prs) == 0 {
		return WritePreview{}, fmt.Errorf("%s changes nothing: no parked PR in %s is eligible for the backlog close", op, repo)
	}
	numbers := make([]string, 0, len(list.prs))
	effects := make([]string, 0, len(list.prs)+3)
	for _, pr := range list.prs {
		ref := fmt.Sprintf("%s#%d", repo, pr.Number)
		numbers = append(numbers, ref)
		effects = append(effects, fmt.Sprintf("Closes %s by %s (account %d): %s", ref, pr.AuthorLogin, pr.AuthorID, pr.Title))
	}
	effects = append(effects,
		"Hive queues exactly these PRs through POST "+clankerBacklogConfirmPath+" and closes them at most 10 per poll, after any new PRs waiting to be handled. Each PR is checked again when its turn comes and skipped if its author became approved, it was released, or it was closed meanwhile.",
		"Each closed PR receives the close notice. The run is recorded as a clanker_requested_backlog_run audit entry naming you, and does not count toward the hourly safety limit.",
		"Closing is public: each author sees the close and the notice. A maintainer reopening a closed PR releases it from the policy.",
	)
	n := len(list.prs)
	return WritePreview{
		Operation:           op,
		Summary:             fmt.Sprintf("Close %d parked clanker-requested PRs in %s", n, repo),
		Target:              repo,
		Request:             WriteRequest{Method: http.MethodPost, Path: clankerBacklogConfirmPath, Body: map[string]any{"repo": repo, "fingerprint": list.fingerprint}},
		Effects:             effects,
		WideningDisclosure:  "No widening: the backlog close only closes PRs whose authors the policy does not approve.",
		ConfirmationMessage: fmt.Sprintf("Confirm closing %d parked PRs: %s.", n, strings.Join(numbers, ", ")),
		Details:             map[string]any{"repo": repo, "prs": list.prs},
		StateFingerprint:    list.fingerprint,
	}, nil
}
