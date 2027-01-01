package dashboard

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/advisory"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/hivenews"
	"github.com/hivecommons/hive/pkg/prosefilter"
)

// Start an RFC from Hive News (hivecommons/hive#28900). A reader picks one
// story or several; POST /api/news/rfc/draft words a draft from them and
// files nothing; POST /api/news/rfc files the text the person read, in the
// repository they picked.
//
// Filing is the publish step of an Inception session (api_sessions_publish.go),
// not a second one: the same switch (dashboard.sessions.publish), the same
// signed-in user with a write role, the same limits and marker rule, the same
// repository pause and the same requested-by note. A repository on another
// code host gets the issue through its forge adapter.

const (
	// hiveNewsRFCMaxStories bounds one draft.
	hiveNewsRFCMaxStories = 20
	// hiveNewsRFCLabel marks a proposal, as the RFC issue template does. It
	// is set only where the repository already has it.
	hiveNewsRFCLabel = "proposal"
	auditHiveNewsRFC = "hive_news_rfc"
)

var (
	errHiveNewsRFCOff      = errors.New("starting an RFC from Hive News is turned off on this hive (dashboard.sessions.publish)")
	errHiveNewsRFCRole     = errors.New("starting an RFC requires owner or read-write role")
	errHiveNewsRFCIdentity = errors.New("starting an RFC needs a signed-in user")
	errHiveNewsStoryGone   = errors.New("a story you picked is not in its edition any more; load the page again")
)

// hiveNewsRFCAccess is GET /api/news/rfc: whether this reader may start an
// RFC, and the repositories it can be filed in.
type hiveNewsRFCAccess struct {
	Allowed bool     `json:"allowed"`
	Repos   []string `json:"repos"`
}

// hiveNewsRFCBody is the body of both POST routes. The draft reads Stories
// and Repo; Repo may be empty while the person has not picked one.
type hiveNewsRFCBody struct {
	Stories []string `json:"stories"`
	Repo    string   `json:"repo"`
	Title   string   `json:"title"`
	Body    string   `json:"body"`
}

// hiveNewsRFCDraft is the answer of the draft route.
type hiveNewsRFCDraft struct {
	Repo  string `json:"repo"`
	Title string `json:"title"`
	Body  string `json:"body"`
	// LeftOut is how many picked stories the draft does not carry, because
	// they come from a private repository and Repo may be read by others.
	LeftOut int `json:"left_out"`
}

// hiveNewsRFCIssue is what was filed. Existed is true when an open issue
// with the same title was there already, so nothing new was filed.
type hiveNewsRFCIssue struct {
	Repo    string `json:"repo"`
	Number  int    `json:"number"`
	URL     string `json:"url"`
	Existed bool   `json:"existed"`
}

// hiveNewsRepoIsPrivate asks the code host whether repo is private. An error
// or no answer counts as not private. Tests replace it.
var hiveNewsRepoIsPrivate = func(ctx context.Context, s *Server, repo string) bool {
	if s.deps.Config.RepoOnGitHub(repo) {
		if s.deps.GHClient == nil {
			return false
		}
		private, err := s.deps.GHClient.RepoIsPrivate(ctx, repo)
		return err == nil && private
	}
	if s.deps.ForgeForRepo == nil {
		return false
	}
	f, err := s.deps.ForgeForRepo(repo)
	if err != nil {
		return false
	}
	r, err := f.GetRepo(ctx, repo)
	return err == nil && r != nil && r.Visibility == forge.VisibilityPrivate
}

func registerHiveNewsRFCRoutes(s *Server, store *hivenews.Store) {
	s.mux.HandleFunc("GET /api/news/rfc", func(w http.ResponseWriter, r *http.Request) {
		access := hiveNewsRFCAccess{Repos: []string{}}
		if _, err := hiveNewsRFCAllowed(s, r); err == nil {
			access.Repos = append(access.Repos, hiveNewsRFCRepos(s)...)
			access.Allowed = len(access.Repos) > 0
		}
		w.Header().Set("Cache-Control", "no-store")
		jsonResponse(w, access)
	})
	s.mux.HandleFunc("POST /api/news/rfc/draft", func(w http.ResponseWriter, r *http.Request) {
		req, ok := readHiveNewsRFC(w, r, s, store)
		if !ok {
			return
		}
		draft := hivenews.DraftRFC(req.shown)
		w.Header().Set("Cache-Control", "no-store")
		jsonResponse(w, hiveNewsRFCDraft{
			Repo: req.repo, LeftOut: len(req.leftOut),
			// The draft quotes titles many people wrote: it notifies nobody.
			Title: advisory.NeutralizeMentions(draft.Title), Body: advisory.NeutralizeMentions(draft.Body),
		})
	})
	s.mux.HandleFunc("POST /api/news/rfc", func(w http.ResponseWriter, r *http.Request) {
		req, ok := readHiveNewsRFC(w, r, s, store)
		if !ok {
			return
		}
		if req.repo == "" {
			jsonError(w, "pick the repository to file the RFC in", http.StatusBadRequest)
			return
		}
		plan, err := validateSessionPublish(sessionPublishBody{RFC: sessionPublishIssue{Title: req.title, Body: req.body}}, s.sessionPublishLabelRefusal)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		for _, st := range req.leftOut {
			if hivenews.NamesItemOf(plan.RFC.Title+"\n"+plan.RFC.Body, st) {
				jsonError(w, "the text names work from a private project, and "+req.repo+" may be read by others; remove it, or start again without that story", http.StatusConflict)
				return
			}
		}
		if detail, paused := s.repoWritesPaused(req.repo); paused {
			jsonError(w, "not filed: repo paused: "+detail, http.StatusConflict)
			return
		}
		// Not tied to the request, so a closed tab does not stop it half way.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), sessionPublishTimeout)
		defer cancel()
		issue, err := fileHiveNewsRFC(ctx, s, r, req.repo, plan.RFC)
		detail := []string{"repo", req.repo, "stories", strconv.Itoa(len(req.shown) + len(req.leftOut)), "left_out", strconv.Itoa(len(req.leftOut))}
		if err != nil {
			s.auditFromRequest(r, auditHiveNewsRFC, auditDetail(append(detail, "error", redactTokens(err.Error()), "outcome", sessionPublishOutcomeFailed)...), "")
			s.logger.Warn("hive news: RFC not filed", "repo", req.repo, "error", err)
			jsonError(w, "the RFC was not filed: "+redactTokens(err.Error()), http.StatusBadGateway)
			return
		}
		s.auditFromRequest(r, auditHiveNewsRFC, auditDetail(append(detail, "number", strconv.Itoa(issue.Number), "existed", strconv.FormatBool(issue.Existed), "outcome", sessionPublishOutcomePublished)...), "")
		jsonStatusResponse(w, http.StatusCreated, issue)
	})
}

// hiveNewsRFCAllowed is the rule of a session publish: switched on, a write
// role and a real signed-in user. The status goes with the error.
func hiveNewsRFCAllowed(s *Server, r *http.Request) (int, error) {
	switch {
	case !hiveNewsSettings(s).Enabled:
		return http.StatusNotFound, errors.New("the news section is off on this hive")
	case !s.sessionPublishEnabled():
		return http.StatusForbidden, errHiveNewsRFCOff
	case auditPseudoUsers[strings.TrimSpace(r.Header.Get("X-Hive-User"))]:
		return http.StatusUnauthorized, errHiveNewsRFCIdentity
	case !s.sessionActorOf(r).write:
		return http.StatusForbidden, errHiveNewsRFCRole
	}
	return http.StatusOK, nil
}

// hiveNewsRFCRepos is every managed repository that is not paused.
func hiveNewsRFCRepos(s *Server) []string {
	cfg := s.deps.Config
	return slices.DeleteFunc(cfg.ManagedRepoSlugs(), cfg.IsRepoPaused)
}

// hiveNewsRFCRequest is a checked request: the picked stories, split into
// those repo may show and those it may not.
type hiveNewsRFCRequest struct {
	repo, title, body string
	shown             []hivenews.RFCStory
	leftOut           []hivenews.Story
}

// readHiveNewsRFC checks who asks and reads what they picked, writing the
// refusal itself.
func readHiveNewsRFC(w http.ResponseWriter, r *http.Request, s *Server, store *hivenews.Store) (hiveNewsRFCRequest, bool) {
	var req hiveNewsRFCRequest
	if status, err := hiveNewsRFCAllowed(s, r); err != nil {
		jsonError(w, err.Error(), status)
		return req, false
	}
	if !githubTokenRequestAllowed(w, r) {
		return req, false
	}
	var body hiveNewsRFCBody
	if !readSessionPublishJSON(w, r, &body) {
		return req, false
	}
	if len(body.Stories) == 0 || len(body.Stories) > hiveNewsRFCMaxStories {
		jsonError(w, fmt.Sprintf("pick 1 to %d stories", hiveNewsRFCMaxStories), http.StatusBadRequest)
		return req, false
	}
	req.title, req.body = body.Title, body.Body
	if repo := strings.TrimSpace(body.Repo); repo != "" {
		repos := s.deps.Config.ManagedRepoSlugs()
		i := slices.IndexFunc(repos, func(m string) bool { return strings.EqualFold(m, repo) })
		if i < 0 {
			jsonError(w, "repo is not one of this hive's managed repositories", http.StatusBadRequest)
			return req, false
		}
		req.repo = repos[i]
	}
	stories, err := hiveNewsRFCStories(r.Context(), s, store, body.Stories)
	switch {
	case errors.Is(err, hivenews.ErrBadStoryRef):
		jsonError(w, "write a story as YYYY-MM-DD|id, or start|end|made|id for an edition on demand", http.StatusBadRequest)
		return req, false
	case err != nil:
		jsonError(w, err.Error(), http.StatusNotFound)
		return req, false
	}
	req.shown, req.leftOut = hiveNewsRFCSplit(r.Context(), s, stories, req.repo)
	return req, true
}

// hiveNewsRFCStories reads the picked stories. The text and the private mark
// always come from the hive's own edition, never from the request.
func hiveNewsRFCStories(ctx context.Context, s *Server, store *hivenews.Store, picked []string) ([]hivenews.RFCStory, error) {
	var out []hivenews.RFCStory
	type built struct{ start, end, made time.Time }
	editions := map[built]hivenews.Edition{}
	seen := map[string]bool{}
	for _, raw := range picked {
		if seen[raw] {
			continue
		}
		seen[raw] = true
		ref, err := hivenews.ParseStoryRef(raw)
		if err != nil {
			return nil, err
		}
		var e hivenews.Edition
		if ref.OnDemand() {
			key := built{ref.Start.UTC(), ref.End.UTC(), ref.Made.UTC()}
			known, ok := editions[key]
			if !ok {
				p := hiveNewsPublisher(s)
				p.Collect = func(ctx context.Context, start, end time.Time, withOpen bool) (hivenews.Collected, bool) {
					return collectHiveNews(ctx, s, start, end, withOpen, true, false)
				}
				if !ref.Made.IsZero() {
					// The edition is made again as the reader saw it. Made is
					// the clock their page was built with: without it the live
					// clock decides, and a window more than lateAfter old
					// counts as late, so its open work is left out and the
					// story is lost behind a gone-story answer. What the hive
					// reads now can still differ (a ticked pull request may
					// have merged since); that is the gone-story answer.
					p.Now = func() time.Time { return ref.Made }
				}
				if known, ok = p.OnDemand(ctx, ref.Start, ref.End); !ok {
					return nil, errHiveNewsStoryGone
				}
				editions[key] = known
			}
			e = known
		} else if e, err = store.Get(ref.Date); err != nil {
			// A day without an edition is the reader's answer; anything else
			// (a file that cannot be read) is the operator's, and is logged.
			if !errors.Is(err, hivenews.ErrNotFound) && s.logger != nil {
				s.logger.Warn("hive news: edition not read for an RFC", "date", ref.Date, "error", err)
			}
			return nil, errHiveNewsStoryGone
		}
		story, ok := e.Find(ref.ID)
		if !ok {
			return nil, errHiveNewsStoryGone
		}
		out = append(out, hivenews.RFCStory{Edition: e, Story: story})
	}
	return out, nil
}

// hiveNewsRFCSplit keeps private words out of an RFC others may read. A story
// goes in when all its repositories are known to be public, when it is only
// about the target repository itself, or when the code host says the target
// is private. publicRepos calls a repository private when it does not know,
// so it cannot answer that last question for the target.
func hiveNewsRFCSplit(ctx context.Context, s *Server, stories []hivenews.RFCStory, target string) (shown []hivenews.RFCStory, leftOut []hivenews.Story) {
	public := s.publicRepos()
	var asked, targetPrivate bool
	for _, st := range stories {
		open := !st.Story.Private && !slices.ContainsFunc(st.Story.Repos, func(repo string) bool { return !public.allows(repo) })
		own := target != "" && !slices.ContainsFunc(st.Story.Repos, func(repo string) bool { return !strings.EqualFold(repo, target) })
		if !open && !own && target != "" && !asked {
			asked, targetPrivate = true, hiveNewsRepoIsPrivate(ctx, s, target)
		}
		if open || own || targetPrivate {
			shown = append(shown, st)
		} else {
			leftOut = append(leftOut, st.Story)
		}
	}
	return shown, leftOut
}

// fileHiveNewsRFC files the RFC: on GitHub with the session publish step, on
// every other code host through the repository's forge adapter.
func fileHiveNewsRFC(ctx context.Context, s *Server, r *http.Request, repo string, rfc sessionPublishIssue) (hiveNewsRFCIssue, error) {
	out := hiveNewsRFCIssue{Repo: repo}
	title := rfc.Title
	if !spekHasRFCPrefix(title) {
		title = "RFC: " + title
	}
	entry := dashboardActorEntry("RFC started in Hive News and filed", s.dashboardActorFromRequest(r), "", time.Now())
	note := renderDashboardActorNoteWithHeader(dashboardActorNoteMarker(dashboardActorKindPublish), dashboardActorPublishHeader, "", entry)
	if s.deps.Config.RepoOnGitHub(repo) {
		gh := s.sessionPublishClientOrNil()
		if gh == nil {
			return out, errors.New("this hive has no GitHub client to file it with")
		}
		labels, _, err := sessionPublishRepoLabels(ctx, gh, repo, []string{hiveNewsRFCLabel})
		if err != nil {
			return out, fmt.Errorf("reading the labels of %s: %w", repo, err)
		}
		filed, err := s.publishSessionIssue(ctx, gh, repo, title, rfc.Body+"\n\n---\n"+note, entry, labels)
		out.Number, out.URL, out.Existed = filed.Number, filed.URL, filed.Existed
		return out, err
	}
	if s.deps.ForgeForRepo == nil {
		return out, errors.New("this hive cannot reach the code host of " + repo)
	}
	f, err := s.deps.ForgeForRepo(repo)
	if err != nil {
		return out, err
	}
	title = prosefilter.SanitizeTitle(title)
	// The GitHub create reuses an open issue with the same title, so a repeat
	// submit, or a retry after an answer was lost on the way, files nothing
	// new. The forge seam has no such guard of its own, so the open issues are
	// read first; a list that cannot be read fails the filing rather than
	// risk a second issue.
	issues, err := f.ListOpenIssues(ctx, repo)
	if err != nil {
		return out, fmt.Errorf("reading the open issues of %s: %w", repo, err)
	}
	if i := slices.IndexFunc(issues, func(it forge.Issue) bool { return it.Title == title }); i >= 0 {
		out.Number, out.URL, out.Existed = issues[i].Number, issues[i].URL, true
		noteHiveNewsRFCReuse(ctx, s.logger, f, repo, issues[i].Number, note)
		return out, nil
	}
	creator, ok := f.(forge.IssueCreator)
	if !ok {
		return out, fmt.Errorf("the %s adapter cannot file issues", f.Kind())
	}
	body := prosefilter.NeutralizeSlashCommands(prosefilter.Sanitize(rfc.Body)) + "\n\n---\n" + entry
	ref, err := creator.CreateIssue(ctx, repo, title, body, []string{hiveNewsRFCLabel, config.OriginLabel(config.OriginSourceDashboard)}) // writeback:solicited the person pressed Publish on this RFC in the dashboard
	if errors.Is(err, forge.ErrLabelsNotApplied) {
		s.logger.Warn("hive news: RFC filed without its labels", "repo", repo, "number", ref.Number, "error", err)
		err = nil
	}
	out.Number, out.URL = ref.Number, ref.URL
	return out, err
}

// noteHiveNewsRFCReuse leaves the requested-by note on an issue the filing
// reused, as the GitHub path does on its reused issues. A comment that cannot
// be posted is logged, not failed: the audit log already names who asked.
// It is a package function, not a Server method, so the filing path adds no
// method to the package root (shape admission, #28368).
func noteHiveNewsRFCReuse(ctx context.Context, log *slog.Logger, f forge.Forge, repo string, number int, note string) {
	ctx, cancel := context.WithTimeout(ctx, dashboardActorNoteTimeout)
	defer cancel()
	if err := f.CreateIssueComment(ctx, repo, number, note); err != nil && log != nil { // writeback:solicited the person pressed Publish on this RFC in the dashboard
		log.Warn("hive news: RFC note on a reused issue not posted; the audit log still names the user", "repo", repo, "number", number, "error", err)
	}
}
