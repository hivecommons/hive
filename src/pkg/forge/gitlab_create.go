package forge

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

// Issue and merge request creation for GitLab (hivecommons/hive#22081, the
// create-seam phase of the forge-parity epic #22066): the GitLab half of the
// seams the Gitea family has (gitea_create.go, #19670), so a GitLab-only
// hive's forge request relay can serve an issue, comment, label or
// hive-open-pr request instead of refusing every one of them at its writer
// assert.
//
// Like the Gitea family, an item is created bare and its labels are then
// added by name, so a label failure after a successful create is reported as
// ErrLabelsNotApplied together with the created item's ref and the caller
// can retry the labels instead of filing a second copy. GitLab numbers
// issues and merge requests apart, so the label write follows the item's own
// tree: AddLabels for an issue, the merge request endpoint for a merge
// request (the same split SetHold makes, since the issue endpoint would
// label an unrelated issue that happens to carry the same iid).

var (
	_ IssueSeam            = (*gitLabForge)(nil)
	_ ChangeRequestCreator = (*gitLabForge)(nil)
)

// glCreated is the subset of a created issue or merge request we read back.
type glCreated struct {
	IID    int    `json:"iid"`
	WebURL string `json:"web_url"`
}

// CreateIssue files an issue via POST /projects/:id/issues and then adds its
// labels by name. Like the GitHub and Gitea seams, every issue carries
// exactly one origin/<source> provenance label: the caller's, else
// origin/forge.
func (f *gitLabForge) CreateIssue(ctx context.Context, repo, title, body string, labels []string) (IssueRef, error) {
	slug := f.projectSlug(repo)
	if strings.TrimSpace(title) == "" {
		return IssueRef{}, fmt.Errorf("gitlab: create issue in %s: a title is required", slug)
	}
	endpoint := fmt.Sprintf("/projects/%s/issues", url.PathEscape(slug))
	payload := map[string]string{"title": title, "description": body}
	var out glCreated
	if err := f.doWriteJSON(ctx, http.MethodPost, endpoint, payload, &out); err != nil {
		return IssueRef{}, fmt.Errorf("gitlab: create issue in %s: %w", slug, err)
	}
	ref := IssueRef{Number: out.IID, URL: out.WebURL}
	labels = config.WithOriginLabel(labels, config.OriginSourceForge)
	if err := f.AddLabels(ctx, repo, ref.Number, labels); err != nil { // writeback:solicited labels of the issue the caller is creating
		return ref, fmt.Errorf("%w: issue %s#%d: %w", ErrLabelsNotApplied, slug, ref.Number, err)
	}
	return ref, nil
}

// FindIssueByMarker scans the most recent open issues for one whose body
// carries the exact marker text, bounded like the GitHub and Gitea seams.
// GitLab numbers issues and merge requests apart, so the issue listing never
// carries a merge request and no pull-request filtering is needed.
func (f *gitLabForge) FindIssueByMarker(ctx context.Context, repo, marker string) (IssueRef, bool, error) {
	if marker == "" {
		return IssueRef{}, false, fmt.Errorf("gitlab: a marker lookup requires a marker")
	}
	slug := f.projectSlug(repo)
	endpoint := fmt.Sprintf("/projects/%s/issues", url.PathEscape(slug))
	q := url.Values{}
	q.Set("state", "opened")
	q.Set("order_by", "created_at")
	q.Set("sort", "desc")
	for page := 1; page <= markerLookupMaxPages; page++ {
		q.Set("per_page", strconv.Itoa(markerLookupPerPage))
		q.Set("page", strconv.Itoa(page))
		var issues []glIssue
		if err := f.getJSON(ctx, endpoint, q, &issues); err != nil {
			return IssueRef{}, false, fmt.Errorf("gitlab: list issues in %s: %w", slug, err)
		}
		for _, is := range issues {
			if strings.Contains(is.Description, marker) {
				return IssueRef{Number: is.IID, URL: is.WebURL}, true, nil
			}
		}
		if len(issues) < markerLookupPerPage {
			break
		}
	}
	return IssueRef{}, false, nil
}

// CreateChangeRequest opens a merge request via POST
// /projects/:id/merge_requests. An open merge request from the same head is
// returned with AlreadyExisted rather than duplicated, so a retried request
// is idempotent. An empty Base resolves the repo's default branch.
func (f *gitLabForge) CreateChangeRequest(ctx context.Context, repo string, spec ChangeRequestSpec) (ChangeRequestRef, error) {
	slug := f.projectSlug(repo)
	if strings.TrimSpace(spec.Head) == "" || strings.TrimSpace(spec.Title) == "" {
		return ChangeRequestRef{}, fmt.Errorf("gitlab: open merge request in %s: head and title are required", slug)
	}
	open, err := f.ListOpenChangeRequests(ctx, repo)
	if err != nil {
		return ChangeRequestRef{}, fmt.Errorf("gitlab: open merge request in %s: checking for an existing one: %w", slug, err)
	}
	for _, cr := range open {
		if cr.SourceBranch == spec.Head && (spec.Base == "" || cr.TargetBranch == spec.Base) {
			return ChangeRequestRef{Number: cr.Number, URL: cr.URL, AlreadyExisted: true}, nil
		}
	}
	base := spec.Base
	if base == "" {
		r, err := f.GetRepo(ctx, repo)
		if err != nil {
			return ChangeRequestRef{}, fmt.Errorf("gitlab: open merge request in %s: resolving the default branch: %w", slug, err)
		}
		if r.DefaultBranch == "" {
			return ChangeRequestRef{}, fmt.Errorf("gitlab: open merge request in %s: the repo reports no default branch; set a base", slug)
		}
		base = r.DefaultBranch
	}
	endpoint := fmt.Sprintf("/projects/%s/merge_requests", url.PathEscape(slug))
	payload := map[string]string{"source_branch": spec.Head, "target_branch": base, "title": spec.Title, "description": spec.Body}
	var out glCreated
	if err := f.doWriteJSON(ctx, http.MethodPost, endpoint, payload, &out); err != nil {
		return ChangeRequestRef{}, fmt.Errorf("gitlab: open merge request in %s: %w", slug, err)
	}
	ref := ChangeRequestRef{Number: out.IID, URL: out.WebURL}
	if err := f.addMergeRequestLabels(ctx, repo, ref.Number, spec.Labels); err != nil { // writeback:solicited labels of the merge request the caller is opening
		return ref, fmt.Errorf("%w: merge request %s!%d: %w", ErrLabelsNotApplied, slug, ref.Number, err)
	}
	return ref, nil
}

// addMergeRequestLabels adds labels to a merge request by name via PUT
// /projects/:id/merge_requests/:iid. GitLab numbers issues and merge
// requests apart, so the issue endpoint behind AddLabels would label an
// unrelated issue (or 404) instead of the merge request, the same way
// SetHold reaches for the merge request endpoint. It is a no-op when labels
// is empty.
func (f *gitLabForge) addMergeRequestLabels(ctx context.Context, repo string, number int, labels []string) error {
	if len(labels) == 0 {
		return nil
	}
	slug := f.projectSlug(repo)
	endpoint := fmt.Sprintf("/projects/%s/merge_requests/%d", url.PathEscape(slug), number)
	payload := map[string]string{"add_labels": strings.Join(labels, ",")}
	if err := f.doWrite(ctx, http.MethodPut, endpoint, payload); err != nil {
		return fmt.Errorf("gitlab: add labels to %q!%d: %w", slug, number, err)
	}
	return nil
}
