package dashboard

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/inbox"
)

// Inbox complete-with-link (hivecommons/hive#22555): an item that became an
// issue outside the hive (a spek run someone did on their own machine) is
// marked processed and linked to that issue, without kicking an agent or
// creating anything.
func (s *Server) registerInboxCompleteRoutes() {
	s.mux.HandleFunc("POST /api/inbox/complete", s.handleInboxComplete)
}

// inboxCompleteTimeout bounds one complete call (one issue read on GitHub).
const inboxCompleteTimeout = 20 * time.Second

type inboxCompleteRequest struct {
	Source string `json:"source"`
	ItemID string `json:"item_id"`
	// URL is the issue the item became, outside the hive.
	URL string `json:"url"`
	// Children are the issue's child issue URLs, when it has any.
	Children []string `json:"children,omitempty"`
}

// InboxCompleteResponse is POST /api/inbox/complete.
type InboxCompleteResponse struct {
	Source string           `json:"source"`
	ItemID string           `json:"item_id"`
	State  inbox.RouteState `json:"state"`
	// Linked is false when the same issue was linked before: the call is
	// idempotent and records nothing new.
	Linked bool `json:"linked"`
}

// inboxIssuePathRE splits an issue (or, for children, pull) URL path into
// owner, repo and number, the same shape spektacular publish output carries.
var inboxIssuePathRE = regexp.MustCompile(`^/([^/]+)/([^/]+)/(issues|pull)/([1-9][0-9]*)/?$`)

// inboxIssueRef is one issue URL the complete API accepts.
type inboxIssueRef struct {
	Owner  string
	Repo   string
	Number int
}

// parseInboxIssueURL validates raw as an https issue URL and returns its
// repo and number. children may also be pull requests.
func parseInboxIssueURL(raw string, children bool) (inboxIssueRef, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return inboxIssueRef{}, fmt.Errorf("%q is not an https issue URL", raw)
	}
	m := inboxIssuePathRE.FindStringSubmatch(u.Path)
	if m == nil || (!children && m[3] != "issues") {
		return inboxIssueRef{}, fmt.Errorf("%q is not an issue URL", raw)
	}
	n, _ := strconv.Atoi(m[4])
	return inboxIssueRef{Owner: m[1], Repo: m[2], Number: n}, nil
}

// inboxIssueRepoKnown reports whether owner/repo is one of the hive's
// configured repos (the route API's repo picker list): entries may be full
// "owner/repo" or a bare name inside the configured org.
func (s *Server) inboxIssueRepoKnown(owner, repo string) bool {
	var org string
	if s.deps != nil && s.deps.Config != nil {
		org = s.deps.Config.Project.Org
	}
	for _, r := range s.inboxRepos() {
		if o, n, ok := strings.Cut(r, "/"); ok {
			if o == owner && n == repo {
				return true
			}
			continue
		}
		if r == repo && (org == "" || org == owner) {
			return true
		}
	}
	return false
}

// handleInboxComplete (owner or read-write, like the route and dismiss
// writes) marks one item processed and links the issue that was created for
// it outside the hive: the spek_rfc route becomes filed with the issue URL
// and children and the share history records the link. The issue must exist
// in a repo this hive knows about; repeating the call with the same issue
// records nothing new. Audited as inbox_complete.
func (s *Server) handleInboxComplete(w http.ResponseWriter, r *http.Request) {
	if !requireInboxShareRole(w, r) {
		return
	}
	svc, ok := s.inboxService(w)
	if !ok {
		return
	}
	var req inboxCompleteRequest
	if err := decodeBody(r, &req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}
	req.Source, req.ItemID, req.URL = strings.TrimSpace(req.Source), strings.TrimSpace(req.ItemID), strings.TrimSpace(req.URL)
	if req.Source == "" || req.ItemID == "" || req.URL == "" {
		jsonError(w, "source, item_id and url are required", http.StatusBadRequest)
		return
	}
	ref, err := parseInboxIssueURL(req.URL, false)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	children := make([]string, 0, len(req.Children))
	for _, ch := range req.Children {
		if _, err := parseInboxIssueURL(ch, true); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		children = append(children, strings.TrimSpace(ch))
	}
	if !s.inboxIssueRepoKnown(ref.Owner, ref.Repo) {
		jsonError(w, ref.Owner+"/"+ref.Repo+" is not a repository this hive knows about", http.StatusBadRequest)
		return
	}
	if s.deps == nil || s.deps.GHClient == nil {
		jsonError(w, "the GitHub client is not available, so the issue cannot be verified", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), inboxCompleteTimeout)
	defer cancel()
	if _, found, err := s.deps.GHClient.IssueSummary(ctx, ref.Owner+"/"+ref.Repo, ref.Number); err != nil {
		jsonError(w, "reading the issue: "+err.Error(), http.StatusBadGateway)
		return
	} else if !found {
		jsonError(w, fmt.Sprintf("%s/%s#%d does not exist", ref.Owner, ref.Repo, ref.Number), http.StatusUnprocessableEntity)
		return
	}
	it, found, err := svc.Find(ctx, req.Source, req.ItemID)
	if !found || !s.inboxItemVisibleToRequest(r, svc, req.Source, req.ItemID) {
		jsonError(w, "unknown inbox item", http.StatusNotFound)
		return
	}
	_ = err
	if it.AwaitingApproval {
		jsonError(w, inbox.ErrAwaitingApproval.Error(), http.StatusConflict)
		return
	}
	actor := requestUser(r)
	st, linked, err := svc.CompleteLinked(it.Source, it.ID, inbox.Result{URL: req.URL, Children: children}, actor)
	if err != nil {
		if errors.Is(err, inbox.ErrNoIssueURL) {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		jsonError(w, "complete failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	s.auditFromRequest(r, "inbox_complete", auditDetail("source", req.Source, "item", req.ItemID, "url", req.URL, "actor", actor, "linked", strconv.FormatBool(linked)), "")
	jsonResponse(w, InboxCompleteResponse{Source: it.Source, ItemID: it.ID, State: st, Linked: linked})
}
