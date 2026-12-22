package config

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type ProjectConfig struct {
	Org         string   `yaml:"org"`
	Name        string   `yaml:"name"`
	Repos       []string `yaml:"repos"`
	AIAuthor    string   `yaml:"ai_author"`
	PrimaryRepo string   `yaml:"primary_repo"`
	OpenPRs     *bool    `yaml:"open_prs,omitempty"`
	// PlainTextAgentFooter omits emoji from agent attribution footers.
	PlainTextAgentFooter bool `yaml:"plain_text_agent_footer,omitempty" json:"plain_text_agent_footer,omitempty"`
	// Forge selects the source forge for this project: "github" (default) or
	// "gitlab". It is additive — an absent value means GitHub, so existing
	// GitHub-only configs are unaffected. Use ForgeKind() to read it with the
	// default applied.
	Forge string `yaml:"forge,omitempty"`
	// IssueFilter controls admission by label, reporter, and agent proposal
	// markers. The require_labels allow-list is optional; the proposal gate
	// defaults to strategist/outreach markers. See IssueFilterConfig.
	IssueFilter IssueFilterConfig `yaml:"issue_filter,omitempty"`
	// AgentIssueDecisionPolicy is "resolve" (default) or "escalate". Resolve
	// keeps Hive-authored issues actionable when the only parking reason is a
	// non-risk engineering choice (sequencing, naming, numbering, config shape,
	// or approach A vs B). Risk questions still park at stage/045.
	AgentIssueDecisionPolicy string `yaml:"agent_issue_decision_policy,omitempty" json:"agent_issue_decision_policy,omitempty"`
	// CheckoutsDir is a host-local directory holding one checkout per monitored
	// repo, as "<CheckoutsDir>/<repo name>" — the bare name from Repos, without
	// the org. It is how an operator supplies the per-repo checkout root the
	// AGENTS.md convention needs (kubestellar/hive#5227): Hive agents work over
	// the API and keep no clones of their own, so without this there is no local
	// path for the scheduler to read a repo's AGENTS.md from.
	//
	// Optional and additive. Empty (the default) means no checkout root, which
	// is exactly the previous behavior — AGENTS.md injection stays a no-op. A
	// directory that is absent or holds no AGENTS.md is also a no-op; nothing
	// here can fail a kick. See CheckoutRootFor.
	CheckoutsDir string `yaml:"checkouts_dir,omitempty"`

	// AgentsMdMaxBytes caps the rendered AGENTS.md block prepended to a kick
	// (#12129). The block is cut at heading boundaries — whole sections are
	// kept or dropped, never clipped mid-rule — and when anything is dropped
	// the kick carries a one-line warning naming the omitted sections and the
	// scheduler logs it. Zero means the agentsmd default (32768, or
	// HIVE_AGENTS_MD_MAX_BYTES when set); values below 2048 are raised to
	// 2048 and values above the 262144 hard ceiling are lowered to it.
	// repos.<repo>.agents_md_max_bytes overrides this per repo (#18495).
	AgentsMdMaxBytes int `yaml:"agents_md_max_bytes,omitempty"`

	// AgentsMdPin pins the SHA-256 of the AGENTS.md a hosted spoke accepts from
	// the forge (GHSA-5vwv-36q6-63ww residual, #24005). When set, a fetch whose
	// hash differs is not adopted: the last accepted copy keeps serving kicks
	// and the change is logged and audited so an operator can review it and
	// move the pin. "sha256:<hex>" and a bare hex digest are both accepted.
	// Empty (the default) is trust-on-first-use: the first content is accepted
	// and its hash recorded, and any later change is held and surfaced the same
	// way rather than silently becoming the next kick's instructions.
	// repos.<repo>.agents_md_pin overrides this per repo.
	AgentsMdPin string `yaml:"agents_md_pin,omitempty"`

	// Style is the hive-wide house style: a short list of how-to-change rules
	// prepended to every kick on every backend. A managed repo's HIVE_STYLE.md
	// overrides it; when both this and StyleFile are empty the built-in text
	// applies. Inline text wins over StyleFile. See docs/house-style.md.
	Style string `yaml:"style,omitempty"`
	// StyleFile is a path on the hive host holding the hive-wide house style;
	// used when Style is empty.
	StyleFile string `yaml:"style_file,omitempty"`
	// StyleMaxBytes caps each house-style candidate; a larger file is skipped
	// (not clipped) and the next source applies. Zero means 4096; values below
	// 512 are raised to 512.
	StyleMaxBytes int `yaml:"style_max_bytes,omitempty"`

	// FiledForHelpReleaseAfter lets a hive hand an issue it filed for outside
	// help back to its filer (hivecommons/hive#23105). Empty keeps the
	// filed-for-help binding (#17299) until a maintainer removes the marker;
	// a duration ("24h") admits the filing agent's own claim once the issue
	// is that old; "off" never writes the marker, so a self-filed issue is
	// the filer's to claim at once. See EffectiveFiledForHelpRelease.
	FiledForHelpReleaseAfter string `yaml:"filed_for_help_release_after,omitempty" json:"filed_for_help_release_after,omitempty"`

	// PausedRepos is the per-repo agent pause: the repos in Repos that are
	// currently quiet. It is a RUN-STATE, and deliberately a SEPARATE list
	// rather than a field on a per-repo object, because #6111 (per-repo ACMM
	// levels) proposes turning Repos from []string into objects — this feature
	// must neither depend on that decision nor pre-empt it. A repo listed here
	// stays in Repos: it keeps its dashboard card and its ACMM eval, and only
	// agent activity stops. See RepoPause in repo_pause.go.
	//
	// Optional and additive. Absent — the state of every existing config —
	// means nothing is paused and the hive behaves exactly as before.
	PausedRepos []RepoPause `yaml:"paused_repos,omitempty"`
	// ReferenceRepos are repositories agents may STUDY but do not manage
	// (hivecommons/hive#18015): explicit owner/name entries, read-only by
	// default, with a rare per-entry opt-in for opening issues/PRs. They are
	// NOT in Repos: no work is enumerated from them, no ACMM eval runs on
	// them, and writes to them are refused unless opted in. See
	// reference_repos.go.
	ReferenceRepos []ReferenceRepo `yaml:"reference_repos,omitempty" json:"reference_repos,omitempty"`
	// RemoteWriteIdentity picks which GitHub identity the hive writes to its
	// write-tier reference repos as (hivecommons/hive#18196 follow-up):
	// "bot" (the default when empty) posts as the hive's GitHub App on a
	// granted repo whose owner installed that App themselves and as the hive
	// owner's connected account elsewhere; "bot_only" posts as the App where
	// it is installed and is read-only elsewhere; "owner" always posts as the
	// hive owner's connected account. See remote_write_identity.go.
	RemoteWriteIdentity string `yaml:"remote_write_identity,omitempty" json:"remote_write_identity,omitempty"`
	// RepoPolicies stores optional per-repository policy overrides keyed by
	// repo name. project.repos remains the watched-repo identity list; this
	// sidecar list lets existing string-list configs keep round-tripping.
	RepoPolicies []RepoPolicy `yaml:"repo_policies,omitempty" json:"repo_policies,omitempty"`
	// WorkflowBindings assigns stored workflow models to repositories
	// (hivecommons/hive#17620). Unbound repositories use hive-default.
	WorkflowBindings []WorkflowBinding `yaml:"workflow_bindings,omitempty" json:"workflow_bindings,omitempty"`
	// MergeFrontTimeout is the hive-wide front timeout of the serialized merge
	// lane (hivecommons/hive#12952) as a Go duration ("90m", "2h"); empty
	// keeps the lane default of 60 minutes. repo_policies[].merge_front_timeout
	// overrides it per repo. See RepoMergeFrontTimeout in repo_policy.go.
	MergeFrontTimeout string `yaml:"merge_front_timeout,omitempty" json:"merge_front_timeout,omitempty"`
	// RedMainThreshold is the hive-wide red-main circuit breaker threshold
	// (hivecommons/hive#13630) as a Go duration: once a required check has
	// been red on a repo's default branch for longer, fix-main PRs rank
	// first and new PR opening pauses in that repo until it is green.
	// Empty means 6h; repo_policies[].red_main_threshold overrides it per
	// repo. See RepoRedMainThreshold in repo_policy.go.
	RedMainThreshold string `yaml:"red_main_threshold,omitempty" json:"red_main_threshold,omitempty"`
	// RedMainCancelledIsRed makes a cancelled check run on a base branch
	// count as red for base-red and the red-main breaker
	// (hivecommons/hive#22658). Unset or false keeps a cancelled base run
	// unknown (superseded). PR heads count cancelled as red regardless.
	// repo_policies[].red_main_cancelled_is_red overrides it per repo. See
	// RepoRedMainCancelledIsRed in repo_policy.go.
	RedMainCancelledIsRed *bool `yaml:"red_main_cancelled_is_red,omitempty" json:"red_main_cancelled_is_red,omitempty"`
	// DraftFirst opens hive and relay-contributor PRs as drafts and marks
	// them ready once the work is complete (hivecommons/hive#22937), so a
	// repository's full PR suite runs on the finished head instead of on
	// every intermediate push. Off by default;
	// repo_policies[].draft_first overrides it per repo. See draft_first.go.
	DraftFirst bool `yaml:"draft_first,omitempty" json:"draft_first,omitempty"`
	// DraftFirstSettle is how long a draft-first PR's head must stay
	// unchanged before the hive marks it ready (a Go duration, default
	// DefaultDraftFirstSettle). See draft_first.go.
	DraftFirstSettle string `yaml:"draft_first_settle,omitempty" json:"draft_first_settle,omitempty"`
	// RedMainSettledLookback is how many commits of a base branch, the tip
	// included, a base read walks for a check's newest settled result
	// (hivecommons/hive#22658): 1 to 100. Unset means 20;
	// repo_policies[].red_main_settled_lookback overrides it per repo. See
	// RepoRedMainSettledLookback in repo_policy.go.
	RedMainSettledLookback *int `yaml:"red_main_settled_lookback,omitempty" json:"red_main_settled_lookback,omitempty"`
	// WritingGuide is the hive owner's instruction for how the issues, PRs and
	// reviews its agents write should READ — length, structure, register — as
	// free text (hivecommons/hive#7667). It is rendered into every default
	// policy template that files an issue or PR, as ${WRITING_GUIDE},
	// immediately before the body template the agent is told to fill in. That
	// position is the point: a style rule in AGENTS.md arrives as background
	// knowledge and loses to the template that sits in the prompt, so the rule
	// has to sit next to the template. Review prompts built in Go receive the
	// same rendered section.
	//
	// Empty (the default) renders nothing, so a hive that never sets it gets
	// byte-identical prompts. See WritingGuideSection.
	WritingGuide string `yaml:"writing_guide,omitempty"`

	// LabelDrivenApprovalLabels, LabelDrivenTrustOrgMembers and
	// LabelDrivenTrustedBots configure label-driven approval
	// (hivecommons/hive#11313) on repos that set
	// project.repo_policies[].label_driven. They have no effect on any other
	// repo. See LabelDrivenApprovalLabels / LabelDrivenTrust in repo_policy.go.
	LabelDrivenApprovalLabels  []string `yaml:"label_driven_approval_labels,omitempty" json:"label_driven_approval_labels,omitempty"`
	LabelDrivenTrustOrgMembers *bool    `yaml:"label_driven_trust_org_members,omitempty" json:"label_driven_trust_org_members,omitempty"`
	LabelDrivenTrustedBots     []string `yaml:"label_driven_trusted_bots,omitempty" json:"label_driven_trusted_bots,omitempty"`
	// LabelDrivenSupersedeParkActors are automation logins (a lifecycle bot
	// such as github-actions[bot]) whose park labels a later trusted
	// acceptance removes on label-driven repos (hivecommons/hive#13605).
	// Empty (the default) keeps Hive from removing any park label it did not
	// add. Per-repo override: repo_policies[].label_driven_supersede_park_actors.
	LabelDrivenSupersedeParkActors []string `yaml:"label_driven_supersede_park_actors,omitempty" json:"label_driven_supersede_park_actors,omitempty"`
	// Description is the owner's one-line, plain-text summary of what this
	// hive works on (hivecommons/hive#24543): at most 200 characters, no
	// markup or links. The hive serves it as `description` on
	// GET /api/contribute/status, and a hub lists it on GET /api/hives once
	// the hive sends it on register or heartbeat. Empty means none. See
	// ValidateHiveDescription.
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
	// Charter is the spoke's short scope statement for multi-spoke fleets
	// (hivecommons/hive#26148, RFC #5691 slice 1): one line of plain text,
	// at most 200 characters, describing the kind of work this spoke owns —
	// for example "OS, images, installers, and packaging". It lives here,
	// next to the repo list it scopes, so it cannot drift from it. The hive
	// reports it on every heartbeat; a hub shows it beside the hive in its
	// fleet/registry view, where it makes a repo-claim overlap warning
	// actionable, and a hub operator may override it fleet-side without a
	// spoke redeploy. Empty means no charter. See ValidateSpokeCharter.
	Charter string `yaml:"charter,omitempty" json:"charter,omitempty"`
}

const (
	ProjectAgentIssueDecisionResolve  = "resolve"
	ProjectAgentIssueDecisionEscalate = "escalate"
)

func (p ProjectConfig) EffectiveAgentIssueDecisionPolicy() string {
	if strings.EqualFold(strings.TrimSpace(p.AgentIssueDecisionPolicy), ProjectAgentIssueDecisionEscalate) {
		return ProjectAgentIssueDecisionEscalate
	}
	return ProjectAgentIssueDecisionResolve
}

const MaxWritingGuideBytes = 64 * 1024

func ValidateWritingGuide(v string) error {
	if len([]byte(v)) > MaxWritingGuideBytes {
		return fmt.Errorf("project.writing_guide is %d bytes, over the %d byte limit", len([]byte(v)), MaxWritingGuideBytes)
	}
	return nil
}

// WritingGuideSection renders project.writing_guide as the prompt paragraph
// ${WRITING_GUIDE} expands to, or "" when no guide is set (hivecommons/hive#7667).
//
// The header names the guide's authority (the hive owner), its scope (every
// issue body, PR body and review comment the agent writes in this session —
// the variable appears once per template, ahead of the first body template, and
// the later ones in the same policy are covered by this sentence) and its
// limit: it governs how the body reads, never what the policy requires it to
// contain. The quality policy demands evidence and a guide may ask for evidence
// under a fold; the limit is what keeps those from reading as a contradiction.
func (p *ProjectConfig) WritingGuideSection() string {
	guide := strings.TrimSpace(p.WritingGuide)
	if guide == "" {
		return ""
	}
	return "WRITING GUIDE (set by this hive's owner in project.writing_guide). Every issue body, PR body and review comment you write in this session MUST follow it. " +
		"It governs how the body reads — wording, plainness, length, tone — not what it contains or the order the template puts it in: keep every section, field and piece of evidence the template below asks for, in the template's order, and never drop, rename or reorder a template section. " +
		"If the guide asks for a summary or overview, write it at the top, before the template's first section, as an addition; the template's sections still follow in full below it. " +
		"Write that opening paragraph and the title for a newcomer who does not know this codebase: say what the thing is, what the problem or change is, and why it matters to a user, in plain words, with no internal names, file paths or jargon left unexplained. " +
		"The technical detail then follows unchanged in the template's sections below, and this preamble outranks the style of any example or past issue/PR you were shown.\n\n" +
		guide + "\n"
}

const (
	// ForgeGitHub is the default forge kind (GitHub / GHE).
	ForgeGitHub = "github"
	// ForgeGitLab selects the GitLab forge (gitlab.com or self-managed).
	ForgeGitLab = "gitlab"
	// ForgeGitea selects the Gitea/Forgejo forge (self-managed or Codeberg).
	ForgeGitea = "gitea"
	// ForgeForgejo selects the Forgejo forge (self-managed or Codeberg).
	ForgeForgejo = "forgejo"
)

// ForgeKind returns the configured forge kind, defaulting to ForgeGitHub when
// unset so existing GitHub-only configs keep working unchanged.
func (p *ProjectConfig) ForgeKind() string {
	if p.Forge == "" {
		return ForgeGitHub
	}
	return p.Forge
}

// CheckoutRootFor returns the host-local checkout root for one monitored repo,
// or "" when none is configured. repo may be a bare name ("hive") or an
// org-qualified slug ("hivecommons/hive"); only the name portion is used, since
// CheckoutsDir is keyed by bare repo name.
//
// Returning "" is the no-op case and is deliberately the default: a hive that
// never sets checkouts_dir behaves exactly as it did before this existed.
func (p *ProjectConfig) CheckoutRootFor(repo string) string {
	dir := strings.TrimSpace(p.CheckoutsDir)
	name := strings.TrimSpace(repo)
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	if dir == "" || name == "" {
		return ""
	}
	// Refuse a name that would escape CheckoutsDir. A repo name comes from
	// config rather than from a forge, but this is a filesystem path built from
	// a string and the guard costs nothing.
	if name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return ""
	}
	return filepath.Join(dir, name)
}

// PRsAllowed returns whether agents may open pull requests. Defaults to true.
func (p *ProjectConfig) PRsAllowed() bool {
	if p.OpenPRs != nil {
		return *p.OpenPRs
	}
	return true
}

type PoliciesConfig struct {
	Repo         string        `yaml:"repo"`
	Branch       string        `yaml:"branch"`
	Path         string        `yaml:"path"`
	PollInterval time.Duration `yaml:"poll_interval"`
	LocalDir     string        `yaml:"local_dir"`
}

// ProjectObservabilityBackendRef names references an agent may place in managed
// project configuration. Values are identifiers only: EndpointEnv is an
// environment-variable NAME and CredentialSecret is a Kubernetes-style
// "secret-name/key" reference, never a literal endpoint or credential.
type ProjectObservabilityBackendRef struct {
	EndpointEnv      string `yaml:"endpoint_env,omitempty" json:"endpoint_env,omitempty"`
	CredentialSecret string `yaml:"credential_secret,omitempty" json:"credential_secret,omitempty"`
}

// ProjectObservabilityConfig is the operator-confirmed target stack for the
// managed project's telemetry and operations agents. Empty means detect and
// report only; it never authorizes an exporter to send data off-box.
type ProjectObservabilityConfig struct {
	OpenSource []string                                  `yaml:"open_source,omitempty" json:"open_source,omitempty"`
	KubeNative []string                                  `yaml:"kube_native,omitempty" json:"kube_native,omitempty"`
	Commercial []string                                  `yaml:"commercial,omitempty" json:"commercial,omitempty"`
	References map[string]ProjectObservabilityBackendRef `yaml:"references,omitempty" json:"references,omitempty"`
}

// PromptSection renders the confirmed managed-project targets without exposing
// any secret values. The result is injected only into the telemetry and
// operations policy templates through ${PROJECT_OBSERVABILITY}.
func (p ProjectObservabilityConfig) PromptSection() string {
	var b strings.Builder
	b.WriteString("MANAGED-PROJECT OBSERVABILITY TARGETS (operator-confirmed):\n")
	writeFamily := func(label string, values []string) {
		if len(values) == 0 {
			b.WriteString("  " + label + ": (none configured)\n")
			return
		}
		b.WriteString("  " + label + ": " + strings.Join(values, ", ") + "\n")
	}
	writeFamily("open source", p.OpenSource)
	writeFamily("kube-native", p.KubeNative)
	writeFamily("commercial", p.Commercial)
	if len(p.OpenSource)+len(p.KubeNative)+len(p.Commercial) == 0 {
		b.WriteString("  No backend is confirmed. Detect the existing stack and report recommendations only; do not add an exporter or external data flow.\n")
	}
	if len(p.References) > 0 {
		b.WriteString("  safe references (names only):\n")
		keys := make([]string, 0, len(p.References))
		for name := range p.References {
			keys = append(keys, name)
		}
		sort.Strings(keys)
		for _, name := range keys {
			ref := p.References[name]
			parts := make([]string, 0, 2)
			if ref.EndpointEnv != "" {
				parts = append(parts, "endpoint env="+ref.EndpointEnv)
			}
			if ref.CredentialSecret != "" {
				parts = append(parts, "credential secret="+ref.CredentialSecret)
			}
			if len(parts) > 0 {
				b.WriteString("    " + name + ": " + strings.Join(parts, ", ") + "\n")
			}
		}
	}
	return strings.TrimSpace(b.String())
}
