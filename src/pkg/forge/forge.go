// Package forge provides a source-forge abstraction so Hive is not hardcoded
// to GitHub. It defines a small, forge-neutral Forge interface and neutral data
// types (Repo, Issue, ChangeRequest), plus concrete adapters for GitHub (a thin
// wrapper over pkg/github) and GitLab (a stdlib net/http client for the REST v4
// API).
//
// The read path (enumerate open issues / merge requests, get a repo) and the
// core write path (comment on an issue/CR, add/remove labels, set a hold gate)
// are implemented and tested for GitHub, GitLab, Gitea and Forgejo. The optional
// Merger extension interface defines the merge primitive; concrete adapters
// implement it as their forge-specific merge semantics are integrated.
package forge

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Kind identifies a supported forge implementation.
type Kind string

const (
	// KindGitHub selects the GitHub adapter (wraps pkg/github).
	KindGitHub Kind = "github"
	// KindGitLab selects the GitLab adapter (REST API v4 over net/http).
	KindGitLab Kind = "gitlab"
	// KindGitea selects the Gitea adapter (REST API v1 over net/http).
	KindGitea Kind = "gitea"
	// KindForgejo selects the Forgejo adapter. It shares the Gitea REST client
	// but is its own kind.
	KindForgejo Kind = "forgejo"
)

const (
	// holdLabel is the forge-neutral label used by SetHold to gate a change from
	// merging. It matches the "hold" convention already used by the GitHub client.
	holdLabel = "hold"
)

var (
	// ErrHoldActive is returned when a change request carries the hold gate label.
	ErrHoldActive = errors.New("forge: merge refused: hold label is active")

	// ErrNotMergeable is returned when the forge refuses to merge because the
	// change request is not in a mergeable state (HTTP 405: e.g. conflicts,
	// draft/WIP, pending approvals or CI checks).
	ErrNotMergeable = errors.New("forge: change request is not mergeable")

	// ErrAlreadyMerged is returned when the change request has already been
	// merged (HTTP 406 on GitLab; or inspected state).
	ErrAlreadyMerged = errors.New("forge: change request is already merged")

	// ErrConflict is returned when the merge encounters a conflict or head SHA
	// mismatch (HTTP 409).
	ErrConflict = errors.New("forge: merge conflict or head SHA mismatch")
)

// Repo is a forge-neutral description of a repository / project.
type Repo struct {
	// FullName is the human "owner/name" (GitHub) or "namespace/path" (GitLab)
	// slug that identifies the repo within its forge.
	FullName string `json:"full_name"`
	// Owner is the org/namespace portion of FullName.
	Owner string `json:"owner"`
	// Name is the repository/project name portion of FullName.
	Name string `json:"name"`
	// URL is the canonical web URL of the repo.
	URL string `json:"url"`
	// DefaultBranch is the repo's default branch (may be empty if unknown).
	DefaultBranch string `json:"default_branch,omitempty"`
	// Description is the repo's short description (may be empty).
	Description string `json:"description,omitempty"`
}

// Issue is a forge-neutral issue. It maps GitHub issues and GitLab issues onto
// one shape. Fields absent on a given forge are left at their zero value.
type Issue struct {
	Repo      string    `json:"repo"`
	Number    int       `json:"number"`
	Title     string    `json:"title"`
	Author    string    `json:"author"`
	Labels    []string  `json:"labels"`
	Assignees []string  `json:"assignees"`
	State     string    `json:"state"`
	CreatedAt time.Time `json:"created_at"`
	URL       string    `json:"url"`
	// Body and UpdatedAt are filled by the GitLab, Gitea and Forgejo
	// adapters; the GitHub adapter leaves them empty.
	Body      string    `json:"body,omitempty"`
	UpdatedAt time.Time `json:"updated_at,omitzero"`
}

// ChangeRequest is a forge-neutral pull request (GitHub) / merge request
// (GitLab). The name is deliberately forge-neutral because "pull request" is a
// GitHub term.
type ChangeRequest struct {
	Repo      string    `json:"repo"`
	Number    int       `json:"number"`
	Title     string    `json:"title"`
	Author    string    `json:"author"`
	Labels    []string  `json:"labels"`
	Draft     bool      `json:"draft"`
	State     string    `json:"state"`
	CreatedAt time.Time `json:"created_at"`
	URL       string    `json:"url"`
	// SourceBranch / TargetBranch describe the change's direction. GitHub calls
	// these head/base; GitLab calls them source/target. Empty when unknown.
	SourceBranch string `json:"source_branch,omitempty"`
	TargetBranch string `json:"target_branch,omitempty"`
	// HeadSHA is the tip commit of the change (GitHub head SHA / GitLab sha).
	HeadSHA string `json:"head_sha,omitempty"`
}

// MergeStrategy represents a forge-neutral merge strategy.
type MergeStrategy string

const (
	// MergeStrategyMerge creates a merge commit preserving full branch history.
	MergeStrategyMerge MergeStrategy = "merge"
	// MergeStrategySquash combines all commits in the change request into a single commit.
	MergeStrategySquash MergeStrategy = "squash"
	// MergeStrategyRebase rebases the change request commits onto the target branch.
	MergeStrategyRebase MergeStrategy = "rebase"
)

// MergeOptions configures a change-request merge operation.
//
// Semantics are forge-neutral: concrete adapters translate these options into
// their native wire parameters (e.g. GitHub merge_method, GitLab squash/rebase,
// Gitea Do).
type MergeOptions struct {
	// Strategy is the forge-neutral merge strategy (MergeStrategyMerge,
	// MergeStrategySquash, MergeStrategyRebase). Empty string uses the forge
	// or repository default.
	Strategy string

	// HeadSHA, when non-empty, specifies the expected commit SHA at the tip of
	// the change request. If the head has moved since eligibility was checked,
	// the merge fails cleanly with ErrConflict.
	HeadSHA string

	// DeleteBranch requests removing the source branch after merging.
	DeleteBranch bool
}

// IssueWriter is the narrow write seam production callers are typed against.
//
// It is the "post the evidence, then label it" pair — the only forge writes on
// Hive's scheduler/governor path — split out of Forge so a caller can depend on
// the abstraction WITHOUT forcing every hive through an adapter. *github.Client
// already carries these two methods with exactly these signatures (its own doc
// comments say they mirror this interface for precisely this swap), so a GitHub
// hive keeps running on the concrete client it always used — same code path,
// same behavior — while a GitLab or Gitea hive gets the matching adapter at the
// same call site.
//
// Every Forge is an IssueWriter: Forge embeds this interface.
type IssueWriter interface {
	// CreateIssueComment posts a comment on the issue or change request numbered
	// `number` in `repo`. GitHub, GitLab and Gitea all model issue and PR/MR
	// comments through the same endpoint, so a single method covers both.
	CreateIssueComment(ctx context.Context, repo string, number int, body string) error

	// AddLabels adds the given labels to an issue or change request. It is a
	// no-op (returning nil) when labels is empty. Labels that already exist are
	// left as-is by every forge.
	AddLabels(ctx context.Context, repo string, number int, labels []string) error
}

// Forge is the forge-neutral operation set Hive depends on.
//
// Read path — implemented by the GitHub, GitLab and Gitea adapters:
//   - Kind
//   - GetRepo
//   - ListOpenIssues
//   - ListOpenChangeRequests
//
// Write path — implemented by all three adapters:
//   - CreateIssueComment (comment on an issue or change request) — via IssueWriter
//   - AddLabels — via IssueWriter
//   - RemoveLabel
//   - SetHold (add/remove the hold gate label — a forge-neutral merge gate)
//
// A full Merge primitive is kept off this core interface: callers that need to
// merge type-assert against the optional Merger interface. See MergeOptions
// and Merger below.
type Forge interface {
	// The forge-neutral write seam (CreateIssueComment, AddLabels). Embedded so
	// any Forge can be handed to a caller typed against IssueWriter alone.
	IssueWriter

	// Kind reports which forge implementation this is.
	Kind() Kind

	// GetRepo fetches a single repo by its forge slug ("owner/name" for GitHub,
	// "namespace/path" for GitLab, "owner/repo" for Gitea).
	GetRepo(ctx context.Context, repo string) (*Repo, error)

	// ListOpenIssues returns the open issues for a repo. On GitHub this excludes
	// pull requests (which the REST API models as issues); on GitLab and Gitea
	// issues and change requests are already separate resources.
	ListOpenIssues(ctx context.Context, repo string) ([]Issue, error)

	// ListOpenChangeRequests returns the open pull requests (GitHub / Gitea) /
	// merge requests (GitLab) for a repo.
	ListOpenChangeRequests(ctx context.Context, repo string) ([]ChangeRequest, error)

	// RemoveLabel removes a single label from an issue or change request. Removing
	// a label that is not present is treated as success (the desired end state is
	// reached), so callers need not pre-check.
	RemoveLabel(ctx context.Context, repo string, number int, label string) error

	// SetHold applies (hold=true) or clears (hold=false) the forge-neutral hold
	// gate on a change request. It is the merge-gate primitive: a held change must
	// not be merged. It is implemented on top of AddLabels/RemoveLabel using the
	// conventional "hold" label, so it works uniformly across forges.
	SetHold(ctx context.Context, repo string, number int, hold bool) error
}

// IssueRef is the bounded provenance of a created or found issue: enough to
// link and audit, never the issue content.
type IssueRef struct {
	Number int
	URL    string
}

// IssueCreator is the OPTIONAL forge-neutral issue-create seam the audit
// campaign's authorized publisher (#8353) files through. It is kept off the
// core Forge interface because the GitHub, Gitea and Forgejo adapters
// implement it and GitLab does not; a caller that needs it type-asserts and
// refuses cleanly when absent.
type IssueCreator interface {
	// CreateIssue files a new issue in repo and returns its reference. The
	// publisher's mutation journal and marker lookup are its idempotency
	// guards; the GitHub seam additionally reuses an open issue with the same
	// subject or file set rather than twinning it (#11578).
	CreateIssue(ctx context.Context, repo, title, body string, labels []string) (IssueRef, error)
}

// IssueFinder is the OPTIONAL lookup seam the publisher uses to reconcile an
// uncertain create and to dedupe against issues already carrying a finding
// marker, so a crash between intent and acknowledgment never files twice.
type IssueFinder interface {
	// FindIssueByMarker returns the open issue in repo whose body contains the
	// exact marker text, or ok=false when none does. It is bounded to recent
	// issues; an error means the observation was not authoritative.
	FindIssueByMarker(ctx context.Context, repo, marker string) (ref IssueRef, ok bool, err error)
}

// IssueSeam is the pair the publisher is typed against.
type IssueSeam interface {
	IssueCreator
	IssueFinder
}

// ErrReportClosed is returned, wrapped, by UpsertMarkedComment when the target
// issue is closed. The hive never closes its own report issue, so a closed
// report means a person closed it and the caller must stop writing to it.
var ErrReportClosed = errors.New("forge: the report issue is closed")

// ErrIssuesDisabled is returned, wrapped, when the repository has its issue
// tracker turned off, so no report issue can be read or written there.
var ErrIssuesDisabled = errors.New("forge: issues are disabled on the repository")

// CommentUpserter is the OPTIONAL seam the advisory report (#22086) posts its
// single digest comment through. It is kept off the core Forge interface
// because only the Gitea family implements it today; the GitHub path keeps
// *github.Client.PostAdvisoryDigest, and a caller type-asserts and refuses
// cleanly when absent.
type CommentUpserter interface {
	// UpsertMarkedComment edits the comment on issue number whose body
	// contains marker, or creates one when a bounded scan finds none, so a
	// repeated post edits one comment in place instead of adding another.
	// body must itself contain marker so the next upsert finds it. A closed
	// issue yields ErrReportClosed and a repo without issues yields
	// ErrIssuesDisabled, both wrapped.
	UpsertMarkedComment(ctx context.Context, repo string, number int, marker, body string) error
}

// IssueStateReader is the OPTIONAL seam that tells whether an issue is still
// open, so the report path can stop writing to a report a person closed.
type IssueStateReader interface {
	// IssueOpen reports whether issue number in repo is open. A closed or
	// missing issue is false with a nil error; a repo without issues yields
	// ErrIssuesDisabled, wrapped.
	IssueOpen(ctx context.Context, repo string, number int) (bool, error)
}

// Merger is an OPTIONAL extension interface for the merge primitive. It is kept
// off the core Forge interface so callers that only need read/write operations
// do not require every adapter to support merging. Adapters that support
// merging implement this interface.
type Merger interface {
	Merge(ctx context.Context, repo string, number int, opts MergeOptions) error
}

// CommitStatusReader is an OPTIONAL extension interface for the combined
// commit status at a SHA, so a caller such as the merge relay can check CI
// before landing a forge merge. It is kept off the core Forge interface
// because not every adapter implements it; the Gitea and Forgejo adapters
// do, and a caller that needs it type-asserts and refuses cleanly when
// absent.
type CommitStatusReader interface {
	// CombinedStatus returns the combined commit status state at sha
	// ("success", "pending", "failure", "error" or "") and how many statuses
	// it combines. Zero statuses means no CI reported at sha.
	CombinedStatus(ctx context.Context, repo, sha string) (state string, total int, err error)
}

// Options configures a forge at construction time. All fields are optional; a
// zero Options yields sensible defaults (public forge endpoints).
type Options struct {
	// BaseURL overrides the forge API base URL. For GitHub this is the REST API
	// URL (e.g. GHE "https://github.example.com/api/v3"); empty uses the public
	// default. For GitLab this is the instance root (e.g.
	// "https://gitlab.example.com"); empty uses "https://gitlab.com". The GitLab
	// adapter appends the "/api/v4" path itself. For Gitea this is the instance
	// root (e.g. "https://gitea.example.com" or "https://codeberg.org"); it has
	// no public default and MUST be supplied. The Gitea adapter appends the
	// "/api/v1" path itself.
	BaseURL string
	// Org is the default owner/namespace used when a repo slug has no "/" prefix.
	Org string
	// Login is the hive's own forge username. It is optional and not a secret.
	// On Forgejo it lets the sweeps recognize the hive's own pull requests and
	// issues without the GET /user lookup, which a repository-limited token
	// cannot perform (#19994). Empty keeps the lookup against the API.
	Login string
}

// NewForge constructs a Forge of the given kind.
//
// token authenticates against the forge. It must be supplied by the caller
// (typically from an environment variable such as GITHUB_TOKEN / GITLAB_TOKEN);
// this package never reads or defaults secrets itself.
//
// For KindGitHub this builds a thin adapter over pkg/github.NewClient. For
// KindGitLab this builds the stdlib REST v4 adapter.
func NewForge(kind Kind, token string, opts Options) (Forge, error) {
	switch kind {
	case KindGitHub, Kind(""):
		// Empty kind defaults to GitHub so existing GitHub-only configs keep
		// working without naming a forge.
		return newGitHubForge(token, opts), nil
	case KindGitLab:
		return newGitLabForge(token, opts)
	case KindGitea:
		return newGiteaForge(token, opts)
	case KindForgejo:
		return newForgejoForge(token, opts)
	default:
		return nil, fmt.Errorf("unknown forge kind %q (want %q, %q, %q or %q)", kind, KindGitHub, KindGitLab, KindGitea, KindForgejo)
	}
}

// splitRepo splits an "owner/name" slug into its parts, falling back to
// defaultOwner when no "/" is present. It is shared by the adapters.
func splitRepo(repo, defaultOwner string) (owner, name string) {
	for i := 0; i < len(repo); i++ {
		if repo[i] == '/' {
			return repo[:i], repo[i+1:]
		}
	}
	return defaultOwner, repo
}
