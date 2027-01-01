package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/advisory"
	"github.com/hivecommons/hive/pkg/contributorqueue"
	"github.com/hivecommons/hive/pkg/contributortrust"
	"github.com/hivecommons/hive/pkg/contributorusage"
	"github.com/hivecommons/hive/pkg/github"
)

// Contributor MCP tools (hivecommons/hive#27370): the authenticated endpoint
// an enrolled external agent works Hive tasks through. It joins three layers
// that own one thing each: enrollment (contributor_mcp_join.go) says who is
// calling, pkg/contributortrust says whether the call is allowed, and
// pkg/contributorqueue performs it on GitHub. Everything the policy and the
// queue trust about the caller (identity, tier, claim cap, repositories) is
// built here from the enrollment record, never read from the request.

const (
	contributorListDefault = 10
	contributorListMax     = 50
	// contributorCallTimeout bounds one tool call. The call is detached from
	// the client's connection, so a dropped connection cannot stop a claim
	// between its comment and its labels.
	contributorCallTimeout = 90 * time.Second
	// contributorReapEvery ends this process's lapsed claims;
	// contributorSweepEvery lists each repository for ones an earlier
	// process left behind.
	contributorReapEvery  = time.Minute
	contributorSweepEvery = 5 * time.Minute
)

// externalAgentTools is the endpoint's state. The policy's rate limits and
// audit ring and the queue's memory of claims are process-local, like the
// enrollments they serve; the claims themselves are on GitHub, and the kill
// switch set is saved on the data volume (contributor_mcp_killswitch.go).
type externalAgentTools struct {
	policy *contributortrust.Policy

	mu    sync.Mutex
	queue *contributorqueue.Service
	// login is the App bot login queue trusts ledger comments from.
	login string
}

func (s *Server) newExternalAgentTools() *externalAgentTools {
	t := &externalAgentTools{policy: contributortrust.New(contributortrust.Caps{}, contributortrust.RateLimits{}, false)}
	t.policy.Audit.Sink = func(e contributortrust.AuditEntry) {
		if s.audit == nil || (e.Outcome == contributortrust.OutcomeAllowed && !e.Action.Mutating()) {
			return
		}
		kv := []string{"outcome", string(e.Outcome), "tier", string(e.Tier)}
		if e.Reason != "" {
			kv = append(kv, "reason", e.Reason)
		}
		detail := auditDetail(kv...)
		s.audit.LogRecord(e.Agent, "external_agent_"+string(e.Action), detail, e.Agent, e.Repo, e.Issue)
	}
	s.persistExternalAgentKillSwitch(t.policy.Kill)
	return t
}

// externalAgentGitHub is the client the tools act through, or nil when the
// hive has no GitHub App: the claim ledger is only trusted in the App bot's
// own comments, so without its login no claim could be read back.
func (s *Server) externalAgentGitHub() *github.Client {
	if s.deps == nil || s.deps.GHClient == nil || s.deps.GHClient.AppBotLogin() == "" {
		return nil
	}
	return s.deps.GHClient
}

// externalAgentQueue returns the claim queue, building it on first use and
// again when the hive's App identity changes.
func (s *Server) externalAgentQueue() (*contributorqueue.Service, bool) {
	client := s.externalAgentGitHub()
	if client == nil {
		return nil, false
	}
	t := s.externalAgentJoin.tools
	t.mu.Lock()
	defer t.mu.Unlock()
	if login := client.AppBotLogin(); t.queue == nil || t.login != login {
		t.login = login
		t.queue = contributorqueue.New(
			github.NewContributorStore(func() *github.Client { return s.deps.GHClient }),
			// The policy's tier rule decides which tiers need
			// approved-direction, so the queue does not require it of all.
			contributorqueue.Options{LedgerAuthor: login, AllowUnapproved: true})
	}
	return t.queue, true
}

// externalAgentRepos is the hive's own repositories on GitHub that are not
// paused and accept its writes. externalAgentGrant is what an agent gets.
func (s *Server) externalAgentRepos(client *github.Client) []string {
	cfg := s.deps.Config
	var out []string
	for _, repo := range cfg.ActiveRepos() {
		full := qualifyProjectRepo(cfg.Project.Org, repo)
		if strings.Contains(full, "/") && cfg.RepoOnGitHub(repo) && client.ContributorWritesRefused(full) == "" {
			out = append(out, full)
		}
	}
	return out
}

// contributorToolDef is one tool: its schema, which also says which
// arguments it accepts, and its action in the trust policy (the same name).
type contributorToolDef struct {
	name, description string
	properties        map[string]any
	required          []string
}

func contributorToolDefs() []contributorToolDef {
	str := func(d string) map[string]any { return map[string]any{"type": "string", "description": d} }
	repo := str("Repository as owner/name, one of the repos whoami lists.")
	number := map[string]any{"type": "integer", "description": "Issue number."}
	dry := map[string]any{"type": "boolean", "description": "Check eligibility and return the GitHub writes this call would make, without making them."}
	return []contributorToolDef{
		{"list_tasks", "List the issues you may claim now, with acceptance criteria and the trust tier each needs.", map[string]any{
			"repo":  str("Repository as owner/name. Optional when you are granted exactly one."),
			"limit": map[string]any{"type": "integer", "description": fmt.Sprintf("Max tasks (default %d, max %d).", contributorListDefault, contributorListMax)},
		}, nil},
		{"whoami", "Your identity, tier, claim cap, repositories, live claims and usage.", map[string]any{}, nil},
		{"usage_status", "The usage state the hive holds for you.", map[string]any{}, nil},
		{"claim_task", "Claim an actionable issue. Repeating a claim you hold returns it unchanged.", map[string]any{
			"repo": repo, "number": number, "dry_run": dry,
			"note": str("Shown in the claim comment. Required on a needs-triage issue: say why it is ready to work."),
		}, []string{"repo", "number"}},
		{"heartbeat", "Renew your claim before it expires.", map[string]any{
			"repo": repo, "number": number, "dry_run": dry,
			"status": str("Short progress word."), "note": str("Progress note."),
		}, []string{"repo", "number"}},
		{"submit_work", "Hand over an open, non-draft pull request that references the claimed issue. Ends the claim; grants no merge authority.", map[string]any{
			"repo": repo, "number": number, "dry_run": dry,
			"pr_url":  str("Pull request web URL, on the claimed issue's repository."),
			"summary": str("What changed."), "tests": str("What was tested."),
		}, []string{"repo", "number", "pr_url"}},
		{"release_task", "Give your claim back so someone else can take the issue.", map[string]any{
			"repo": repo, "number": number, "dry_run": dry, "reason": str("Why."),
		}, []string{"repo", "number"}},
		{"report_blocked", "End your claim with a structured reason, optionally parking the issue for a person.", map[string]any{
			"repo": repo, "number": number, "dry_run": dry,
			"reason": map[string]any{"type": "string", "enum": []string{
				contributorqueue.ReasonMissingInfo, contributorqueue.ReasonNeedsDecision, contributorqueue.ReasonInfra,
				contributorqueue.ReasonQuotaFrozen, contributorqueue.ReasonDuplicate}},
			"needs_human": map[string]any{"type": "boolean", "description": "Park the issue for a person instead of returning it to the queue."},
			"note":        str("Details."),
		}, []string{"repo", "number", "reason"}},
		{"report_usage", "Report your own rate-limit state. A frozen agent's claims may be taken over early.", map[string]any{
			"state":     map[string]any{"type": "string", "enum": []string{"ok", "limited", "frozen", "unknown"}},
			"resets_at": str("RFC 3339 time a limited or frozen quota comes back."),
			"dry_run":   dry,
		}, []string{"state"}},
	}
}

func contributorMCPToolList() []mcpToolDef {
	var out []mcpToolDef
	for _, d := range contributorToolDefs() {
		schema := map[string]any{"type": "object", "properties": d.properties, "additionalProperties": false}
		if len(d.required) > 0 {
			schema["required"] = d.required
		}
		def := mcpToolDef{Name: d.name, Description: d.description, InputSchema: schema}
		if !contributortrust.Action(d.name).Mutating() {
			def.Annotations = mcpReadOnlyAnnotations
		}
		out = append(out, def)
	}
	return out
}

type contributorToolArgs struct {
	Repo       string      `json:"repo"`
	Number     wholeNumber `json:"number"`
	Limit      wholeNumber `json:"limit"`
	Note       string      `json:"note"`
	Status     string      `json:"status"`
	PRURL      string      `json:"pr_url"`
	Summary    string      `json:"summary"`
	Tests      string      `json:"tests"`
	Reason     string      `json:"reason"`
	NeedsHuman bool        `json:"needs_human"`
	State      string      `json:"state"`
	ResetsAt   *time.Time  `json:"resets_at"`
	DryRun     bool        `json:"dry_run"`
}

// decode reads raw against the tool's schema. An argument the tool does not
// have is refused rather than ignored: a misspelt dry_run must not write.
func (d contributorToolDef) decode(raw json.RawMessage) (contributorToolArgs, error) {
	var args contributorToolArgs
	given := map[string]json.RawMessage{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &given); err != nil {
			return args, errors.New("arguments must be an object")
		}
		if err := json.Unmarshal(raw, &args); err != nil {
			return args, errors.New("an argument has the wrong type")
		}
	}
	for name := range given {
		if _, ok := d.properties[name]; !ok {
			return args, fmt.Errorf("unknown argument %q", name)
		}
	}
	for _, name := range d.required {
		if _, ok := given[name]; !ok {
			return args, fmt.Errorf("%s is required", name)
		}
	}
	if slices.Contains(d.required, "number") && args.Number <= 0 {
		return args, errors.New("number must be a positive issue number")
	}
	return args, nil
}

// contributorText prepares an agent's words for a comment the hive's App
// posts: secrets and invisible characters go, and nothing in them may act as
// a slash command or notify anyone under the App's name.
func contributorText(text string) string {
	text, _ = contributortrust.ScrubNote(text)
	return advisory.NeutralizeMentions(github.NeutralizeSlashCommands(text))
}

func (s *Server) registerExternalAgentToolRoutes(enabled func(http.ResponseWriter) bool) {
	s.externalAgentJoin.tools = s.newExternalAgentTools()
	s.mux.HandleFunc("POST /api/contribute/mcp/tools", func(w http.ResponseWriter, r *http.Request) {
		if enabled(w) {
			s.handleExternalAgentMCP(w, r)
		}
	})
	// A streamable-HTTP client may probe for an event stream; without this
	// the dashboard's page handler would answer it.
	s.mux.HandleFunc("GET /api/contribute/mcp/tools", func(w http.ResponseWriter, r *http.Request) {
		if enabled(w) {
			w.Header().Set("Allow", http.MethodPost)
			jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})
	s.registerExternalAgentKillRoutes(enabled)
}

// externalAgentGrant is the repositories every enrolled agent gets: the public
// ones of externalAgentRepos. list_tasks shows titles and acceptance criteria,
// and approving an enrollment is not a grant of read access to a private
// repository. One whose visibility cannot be read counts as private.
func (s *Server) externalAgentGrant(ctx context.Context, client *github.Client) []string {
	return slices.DeleteFunc(s.externalAgentRepos(client), func(repo string) bool {
		return client.TaintSourceRepoPrivate(ctx, repo)
	})
}

// handleExternalAgentMCP serves the contributor MCP: one JSON-RPC 2.0 request
// per POST, authenticated with the enrollment token.
func (s *Server) handleExternalAgentMCP(w http.ResponseWriter, r *http.Request) {
	token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	identity, valid := s.authenticateExternalAgent(token, scopeContributorClaim)
	// An enrolled agent spends its own budget and any other caller its
	// address's, so a bad caller cannot lock out an agent behind the same
	// address. The credential check before it is one hash and a map scan.
	source := clientAddress(r)
	budget := source
	if bearer && valid {
		budget = "agent:" + identity.Identity
	}
	if !s.externalAgentJoin.pollSrc.allow(budget) {
		jsonError(w, "rate limit exceeded", http.StatusTooManyRequests)
		return
	}
	if !bearer || !valid {
		if v := s.externalAgentJoin.tools.policy.Limiter.Penalize("addr:"+source, time.Now()); !v.Allowed {
			w.Header().Set("Retry-After", strconv.Itoa(int(v.RetryAfter.Seconds())))
			jsonError(w, "too many failed attempts", http.StatusTooManyRequests)
			return
		}
		jsonError(w, "invalid contributor credential", http.StatusUnauthorized)
		return
	}
	fail := func(status int, id json.RawMessage, code int, msg string) {
		writeJSONRPC(w, status, jsonRPCResponse{JSONRPC: "2.0", ID: id, Error: &jsonRPCError{Code: code, Message: msg}})
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, publicKnowledgeMaxBodyBytes+1))
	if err != nil || len(body) > publicKnowledgeMaxBodyBytes {
		fail(http.StatusRequestEntityTooLarge, nullID, jsonRPCInvalidRequest, "request body too large")
		return
	}
	if trimmed := bytes.TrimSpace(body); len(trimmed) > 0 && trimmed[0] == '[' {
		fail(http.StatusBadRequest, nullID, jsonRPCInvalidRequest, "JSON-RPC batch requests are not supported; send one request per POST")
		return
	}
	var req jsonRPCRequest
	if err := json.Unmarshal(body, &req); err != nil {
		fail(http.StatusBadRequest, nullID, jsonRPCParseError, "invalid JSON")
		return
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		fail(http.StatusBadRequest, idOrNull(req.ID), jsonRPCInvalidRequest, "expected JSON-RPC 2.0 request with a method")
		return
	}
	if strings.HasPrefix(req.Method, "notifications/") {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	resp := jsonRPCResponse{JSONRPC: "2.0", ID: idOrNull(req.ID)}
	switch req.Method {
	case "initialize":
		resp.Result = map[string]any{
			"protocolVersion": mcpProtocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "hive-contributor", "version": "1"},
			"instructions":    "Work this hive's tasks: list_tasks, claim_task, heartbeat before the claim expires, open a pull request from your own fork, then submit_work. Pass dry_run: true to any write tool to rehearse it.",
		}
	case "ping":
		resp.Result = map[string]any{}
	case "tools/list":
		resp.Result = map[string]any{"tools": contributorMCPToolList()}
	case "tools/call":
		var params mcpToolCallParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			resp.Error = &jsonRPCError{Code: jsonRPCInvalidParams, Message: "invalid tools/call params"}
			break
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), contributorCallTimeout)
		defer cancel()
		resp.Result, resp.Error = s.callExternalAgentTool(ctx, identity, params)
	default:
		resp.Error = &jsonRPCError{Code: jsonRPCMethodNotFound, Message: "method not found: " + req.Method}
	}
	writeJSONRPC(w, http.StatusOK, resp)
}

// callExternalAgentTool runs one tool call: decode, resolve the repository
// against the grant, Authorize, then act. No GitHub write happens before
// Authorize allows it.
func (s *Server) callExternalAgentTool(ctx context.Context, identity externalAgentIdentity, params mcpToolCallParams) (any, *jsonRPCError) {
	policy := s.externalAgentJoin.tools.policy
	action := contributortrust.Action(params.Name)
	request := contributortrust.Request{Agent: identity.Identity, Tier: contributortrust.Tier(identity.Tier), Action: action}
	defs := contributorToolDefs()
	i := slices.IndexFunc(defs, func(d contributorToolDef) bool { return d.name == params.Name })
	if i < 0 {
		if action.Forbidden() {
			// Asked for an authority no tier has: refused and audited.
			return toolError(policy.Authorize(request).Reason), nil
		}
		policy.Limiter.Penalize(identity.Identity, time.Now())
		return nil, &jsonRPCError{Code: jsonRPCInvalidParams, Message: "unknown tool"}
	}
	args, err := defs[i].decode(params.Arguments)
	if err != nil {
		policy.Limiter.Penalize(identity.Identity, time.Now())
		return nil, &jsonRPCError{Code: jsonRPCInvalidParams, Message: params.Name + ": " + err.Error()}
	}
	if action == contributortrust.ActionSubmit && !slices.Contains(identity.Scopes, scopeContributorSubmit) {
		return toolError("this credential does not carry the " + scopeContributorSubmit + " scope"), nil
	}
	queue, ok := s.externalAgentQueue()
	client := s.externalAgentGitHub()
	if !ok || client == nil {
		return toolError("this hive has no GitHub App connected, so contributor tools are unavailable"), nil
	}
	agent := contributorqueue.Agent{ID: identity.Identity, Tier: identity.Tier, ClaimCap: identity.MaxClaims, Repos: s.externalAgentGrant(ctx, client)}

	var ref contributorqueue.Ref
	if _, takesRepo := defs[i].properties["repo"]; takesRepo {
		if args.Repo == "" && len(agent.Repos) == 1 {
			args.Repo = agent.Repos[0]
		}
		at := slices.IndexFunc(agent.Repos, func(r string) bool { return strings.EqualFold(r, strings.TrimSpace(args.Repo)) })
		if at < 0 {
			policy.Limiter.Penalize(identity.Identity, time.Now())
			return toolError(fmt.Sprintf("repo %q is not one you may work on now; whoami lists yours", args.Repo)), nil
		}
		ref = contributorqueue.Ref{Repo: agent.Repos[at], Number: int(args.Number)}
	}
	request.Repo, request.Issue, request.DryRun = ref.Repo, ref.Number, args.DryRun
	request.Note = args.Note
	if action == contributortrust.ActionRelease {
		request.Note = args.Reason
	}
	if action == contributortrust.ActionClaim {
		for _, c := range queue.WhoAmI(agent).Claims {
			// Repeating a held claim is a retry, not one more claim.
			if c.Ref != ref {
				request.ActiveClaims++
			}
		}
		// A stopped or cooled-down agent is refused without the labels, so
		// it does not cost a GitHub read.
		_, stopped := policy.Kill.Stopped(agent.ID, ref.Repo)
		_, cooled := policy.Limiter.CooledUntil(agent.ID, time.Now())
		if !stopped && !cooled {
			is, err := queue.Issue(ctx, agent, ref)
			if err != nil {
				policy.Limiter.Penalize(agent.ID, time.Now())
				return s.externalAgentFailure(agent, action, ref, err), nil
			}
			request.IssueLabels = is.Labels
		}
	}
	decision := policy.Authorize(request)
	if !decision.Allowed {
		return toolError(decision.Reason), nil
	}
	var rehearsal *contributorqueue.Rehearsal
	if decision.DryRun {
		queue, rehearsal = queue.DryRun()
	}
	result, err := s.runExternalAgentTool(ctx, client, queue, agent, action, ref, args, rehearsal != nil)
	if err != nil {
		return s.externalAgentFailure(agent, action, ref, err), nil
	}
	if rehearsal != nil {
		return toolJSON(map[string]any{"dry_run": true, "writes": rehearsal.Writes()})
	}
	return toolJSON(result)
}

func (s *Server) runExternalAgentTool(ctx context.Context, client *github.Client, queue *contributorqueue.Service, agent contributorqueue.Agent, action contributortrust.Action, ref contributorqueue.Ref, args contributorToolArgs, dry bool) (any, error) {
	note, reason := contributorText(args.Note), contributorText(args.Reason)
	switch action {
	case contributortrust.ActionListTasks:
		limit := int(args.Limit)
		if limit <= 0 {
			limit = contributorListDefault
		}
		return queue.ListTasksWithUsage(ctx, agent, ref.Repo, min(limit, contributorListMax))
	case contributortrust.ActionWhoami:
		return queue.WhoAmI(agent), nil
	case contributortrust.ActionUsageStatus:
		return queue.UsageStatus(agent), nil
	case contributortrust.ActionClaim:
		return queue.ClaimWithNote(ctx, agent, ref, 0, note)
	case contributortrust.ActionHeartbeat:
		expires, err := queue.Heartbeat(ctx, agent, ref, contributorText(args.Status), note)
		return map[string]any{"repo": ref.Repo, "number": ref.Number, "expires_at": expires}, err
	case contributortrust.ActionSubmit:
		// Checked before the read, so the App's access cannot be used to
		// probe pull requests on repositories the agent does not work on.
		repo, _, err := client.ParsePullRequestURL(args.PRURL)
		if err != nil {
			return nil, err
		}
		if !strings.EqualFold(repo, ref.Repo) {
			return nil, &contributorqueue.ErrPR{URL: args.PRURL, Reason: "not on " + ref.Repo}
		}
		return queue.Submit(ctx, agent, ref, args.PRURL, contributorText(args.Summary), contributorText(args.Tests))
	case contributortrust.ActionRelease:
		return map[string]any{"repo": ref.Repo, "number": ref.Number, "released": true}, queue.Release(ctx, agent, ref, reason)
	case contributortrust.ActionReportBlocked:
		return map[string]any{"repo": ref.Repo, "number": ref.Number, "blocked": args.Reason}, queue.ReportBlocked(ctx, agent, ref, args.Reason, args.NeedsHuman, note)
	case contributortrust.ActionReportUsage:
		if _, err := contributorusage.ParseState(args.State); err != nil || dry {
			return nil, err
		}
		var resets time.Time
		if args.ResetsAt != nil {
			resets = *args.ResetsAt
		}
		return queue.ReportUsage(agent, args.State, resets)
	}
	return nil, fmt.Errorf("contributor MCP: no handler for %s", action)
}

// externalAgentFailure is the agent's answer to err: a refusal in full, and
// for anything else only that it failed, with the cause in the hive's log.
func (s *Server) externalAgentFailure(agent contributorqueue.Agent, action contributortrust.Action, ref contributorqueue.Ref, err error) mcpToolResult {
	if contributorqueue.IsRefusal(err) || action == contributortrust.ActionReportUsage {
		return toolError(err.Error())
	}
	s.externalJoinLogger().Warn("contributor MCP: tool call failed", "agent", agent.ID, "tool", string(action), "ref", ref.String(), "error", err)
	return toolError("the hive could not finish this on GitHub; check the issue, then retry")
}

// StartExternalAgentReaper returns lapsed contributor claims to the queue
// until ctx ends. It does nothing on a hive that never enabled enrollment.
func (s *Server) StartExternalAgentReaper(ctx context.Context) {
	go func() {
		t := time.NewTicker(contributorReapEvery)
		defer t.Stop()
		var swept time.Time
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-t.C:
				sweep := now.Sub(swept) >= contributorSweepEvery
				if sweep {
					swept = now
				}
				s.reapExternalAgentClaims(ctx, sweep)
			}
		}
	}()
}

// reapExternalAgentClaims ends the lapsed claims this process made, and with
// sweep also those an earlier process left on the hive's repositories.
// Claims already made are still ended after the setting is turned off, but
// only while this process lives: a restart with the setting off finds no
// queue built, returns early, and leaves lapsed claims holding their
// stage/020-claimed label until the setting is turned on again.
func (s *Server) reapExternalAgentClaims(ctx context.Context, sweep bool) {
	if s.externalAgentJoin == nil || s.deps == nil || s.deps.Config == nil {
		return
	}
	on := s.deps.Config.Contribute.ExternalAgentJoin
	s.externalAgentJoin.tools.mu.Lock()
	used := s.externalAgentJoin.tools.queue != nil
	s.externalAgentJoin.tools.mu.Unlock()
	if !on && !used {
		return
	}
	queue, ok := s.externalAgentQueue()
	client := s.externalAgentGitHub()
	if !ok || client == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, contributorCallTimeout)
	defer cancel()
	reaped, err := queue.Reap(ctx)
	errs := []error{err}
	if sweep {
		// Not only the public ones: a repository may have been made private
		// while an agent held a claim on it.
		for _, repo := range s.externalAgentRepos(client) {
			more, err := queue.ReapRepo(ctx, repo)
			reaped, errs = append(reaped, more...), append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		s.externalJoinLogger().Warn("contributor MCP: could not return every lapsed claim", "error", err)
	}
	for _, ref := range reaped {
		s.audit.LogRecord("", "external_agent_claim_expired", ref.String(), "", ref.Repo, ref.Number)
	}
}
