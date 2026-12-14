package github

import (
	"context"
	"fmt"
	"strings"

	gh "github.com/google/go-github/v72/github"
)

// Decompose-time bundle stamping (hivecommons/hive#22364, #22389).
//
// The dispatch-time bundler honors a directive on a decomposed root, but the
// root carried one only when a maintainer had written it by hand: a fresh
// decomposition fell back to the overlap rule, so children editing disjoint
// files went back to one PR each - the merge train the bundler exists to
// avoid. The decomposition path (the issue relay's --parent child filings)
// now stamps the consolidator's directive on the root the moment it files
// the children, so the whole family bundles into one work package from the
// moment the children exist.
//
// The stamp is best-effort exactly like the sub-issue link made in the same
// breath: it never fails the child's create. It is also idempotent and
// ruling-preserving:
//
//   - a root already carrying the same directive is left alone (one child
//     per family stamps it; the rest find it present);
//   - a default stamp (no explicit instruction on the request) lands only
//     on a root with no directive at all - an existing ruling, typed marker
//     or prose, wins;
//   - an explicit instruction (separate for deliberately parallel children)
//     appends its marker even when an earlier one is present, because the
//     typed markers' documented precedence is last-wins; a maintainer
//     re-rules the same way.

// stampRootBundleDirective appends the decompose-time bundle directive to
// the root issue's body, for a child request (req.Parent > 0) the relay just
// fulfilled. It returns the directive stamped, or "" when nothing was
// written: the root already carries that directive, or it carries a ruling
// the request's default must not override. A read or write failure returns
// the error; the caller reports it without failing the create.
func (c *Client) stampRootBundleDirective(ctx context.Context, req IssueRequest) (string, error) {
	if req.Parent <= 0 {
		return "", nil
	}
	rootRepo := c.crossRepoParent(req)
	if rootRepo == "" {
		rootRepo = req.Repo
	}
	owner, name := c.splitRepo(rootRepo)
	root, _, err := c.client.Issues.Get(ctx, owner, name, req.Parent)
	if err != nil {
		return "", fmt.Errorf("reading %s/%s#%d for the bundle directive: %w", owner, name, req.Parent, err)
	}
	directive, explicit := bundleDirectiveInstruction(req.BundleDirective)
	if existing := ParseBundleDirective(root.GetBody()); existing != "" {
		if existing == directive || !explicit {
			// Already ruled exactly this, or ruled otherwise and the request
			// adds no instruction of its own: a stamp would either duplicate
			// the marker or override a ruling with a default.
			return "", nil
		}
	}
	newBody := withBundleDirectiveMarker(root.GetBody(), directive)
	if newBody == root.GetBody() {
		return "", nil
	}
	if _, _, err := c.client.Issues.Edit(ctx, owner, name, req.Parent, &gh.IssueRequest{Body: gh.Ptr(newBody)}); err != nil {
		return "", fmt.Errorf("stamping the %s bundle directive on %s/%s#%d: %w", directive, owner, name, req.Parent, err)
	}
	return directive, nil
}

// bundleDirectiveInstruction is the request-side view of a decompose
// instruction: the canonical directive plus whether the caller stated one
// explicitly. An absent or unrecognized value means the default
// (consolidate) with no explicit instruction - the relay refuses
// unrecognized values at shape validation, so this is defense in depth.
func bundleDirectiveInstruction(raw string) (directive string, explicit bool) {
	if normalized, err := NormalizeBundleDirective(raw); err == nil {
		return normalized, strings.TrimSpace(raw) != ""
	}
	return BundleDirectiveConsolidate, false
}

// withBundleDirectiveMarker appends the typed bundle-directive marker to
// body, the same append shape withParentMarker uses. The caller has decided
// a stamp is warranted; last-wins is the documented precedence, so an
// existing different marker stays and the new one lands after it. An
// unknown directive leaves the body unchanged.
func withBundleDirectiveMarker(body, directive string) string {
	marker := BundleDirectiveMarker(directive)
	if marker == "" {
		return body
	}
	body = strings.TrimRight(body, "\n")
	if body == "" {
		return marker
	}
	return body + "\n\n" + marker
}
