// Package gfi is hive-curated `good first issue` selection: the hive picks a
// small subset of its open, unclaimed issues, labels them with GitHub's
// canonical `good first issue` (plus `help wanted`) so they surface in the
// repository's Contribute page and in good-first-issue aggregators, and leaves
// ONE welcoming comment that points a new contributor — one who brings their
// own coding agent — at this hive's contributor relay to claim the issue.
//
// The label is advertising, not a hold. The issue stays in the hive's own
// queue; if a hive agent starts on it first the label is released and the
// welcome comment is edited to say so (Release). A claim through the relay on
// a labelled issue is a conversion and is counted (Stats).
//
// The package is deliberately stdlib-only: the scorer, the comment template
// and the sweep take plain Candidates and a small Forge interface so the
// decision logic is testable without a GitHub client.
package gfi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

const (
	// Label is GitHub's canonical good-first-issue label. The exact spelling
	// matters: github.com/<repo>/contribute and the topic aggregators key on
	// it, so a `good-first-issue` or `beginner` spelling would be invisible
	// to the people this feature exists to attract.
	Label = "good first issue"
	// LabelColor is GitHub's default colour for the label.
	LabelColor = "7057ff"
	// LabelDescription seeds the label when the repository lacks it.
	LabelDescription = "Good for newcomers"
	// HelpWantedLabel is applied alongside Label: both are what the Contribute
	// page and aggregators look for.
	HelpWantedLabel = "help wanted"
	// HelpWantedColor is GitHub's default colour for `help wanted`.
	HelpWantedColor = "008672"
	// HelpWantedDescription seeds the label when the repository lacks it.
	HelpWantedDescription = "Extra attention is needed"

	// Marker opens every comment this package writes; Supersede edits the
	// same comment rather than posting a second one.
	Marker = "<!-- hive:gfi -->"
	// SupersededMarker replaces Marker when the hive took the issue itself.
	SupersededMarker = "<!-- hive:gfi superseded=true -->"

	// DefaultMaxPerRepo caps how many issues may carry a hive-applied label
	// in one repository at once.
	DefaultMaxPerRepo = 5
	// DefaultMaxPerSweep caps selections per repository per pass so one
	// sweep never floods a tracker with welcome comments.
	DefaultMaxPerSweep = 2
	// DefaultMinAge keeps the hive from racing a fresh issue its reporter may
	// still be editing or about to fix. An hour is enough for that; a day
	// meant the scanner had long since claimed anything worth advertising.
	DefaultMinAge = time.Hour
	// DefaultMinBodyChars / DefaultMaxBodyChars bound the body length: too
	// short has no acceptance criteria, too long is rarely a first issue.
	DefaultMinBodyChars = 80
	DefaultMaxBodyChars = 4000
	// DefaultMaxPackages is how many distinct source directories an issue may
	// mention and still count as scoped.
	DefaultMaxPackages = 2
	// DefaultMinScore is the positive-signal count an issue needs.
	DefaultMinScore = 2
	// DefaultReselectCooldown is how long a released issue stays ineligible.
	DefaultReselectCooldown = 7 * 24 * time.Hour

	// ReasonClaimedByHive is the release reason when a hive agent started on
	// the issue.
	ReasonClaimedByHive = "claimed-by-hive"

	// SkipLinkedPR is the Decision.Skip reason for an issue a pull request
	// already covers (Candidate.HasLinkedPR).
	SkipLinkedPR = "linked-pr"
	// SkipRemainderCovered is the Decision.Skip reason for an issue whose
	// workable remainder is empty (Candidate.RemainderCovered): every item
	// it tracks is delivered by an open or merged PR, so there is no work
	// to invite a newcomer to (hivecommons/hive#22571).
	SkipRemainderCovered = "remainder-covered"
	// SkipRelaySkip prefixes the Decision.Skip reason for an issue wearing a
	// label the contributor relay refuses (Policy.RelaySkip).
	SkipRelaySkip = "relay-skip"
	// SkipOutsideReporter is the Decision.Skip reason for an issue a person
	// outside the project filed (Candidate.OutsideReporter): the hive does
	// not label it or post an invitation on it (hivecommons/hive#24285).
	SkipOutsideReporter = "outside-reporter"
)

// AlwaysExcludeLabels disqualify an issue whatever Policy.ExcludeLabels or
// Policy.HardSuppressLabels say: an issue held for a person (`needs-human`,
// hivecommons/hive#12680 was stamped `good first issue` minutes after its
// owner said "Agents stand down"), parked on a maintainer decision
// (`stage/045-needs-decision`, the pre-045 `stage/085-needs-decision` and
// the retired word spellings), or waiting on a
// spec is never a newcomer's first issue. `approved-direction` on its own
// is fine — it is the maintainer's go-ahead — but next to `needs-human` the
// go-ahead is for people, and `needs-human` still wins.
var AlwaysExcludeLabels = []string{
	"needs-human", stagelabels.IssueNeedsDecision.Label(), stagelabels.NeedsDecision.Label(), "needs-decision", "needs-direction", "needs-spec",
}

// ClaimedByPrefix is the hive's issue-claim label namespace; any label under
// it disqualifies the issue (an agent owns it).
const ClaimedByPrefix = "hive/claimed-by-"

// DefaultExcludeLabels are labels that disqualify an issue outright, beyond
// the hard-suppress set the caller supplies.
var DefaultExcludeLabels = []string{
	"kind/epic", "epic", "meta", "meta-tracker", "tracker", "roadmap", "security", "kind/security",
	"blocked", "hold", "do-not-merge", "wontfix", "duplicate", "invalid",
	// Claimed / in-progress / PR-covered issues, under the stage labels
	// (hivecommons/hive#12436) and the retired spellings they replaced.
	stagelabels.Claimed.Label(), stagelabels.PRInProgress.Label(), stagelabels.CoveredByPR.Label(),
	stagelabels.LegacyInProgress, "hive/already-done", stagelabels.LegacyCoveredByPRASCII, stagelabels.LegacyCoveredByPR,
	// The hive's own reports to itself are never a newcomer's first issue.
	"hive/advisory", "hive/selfreport", "hive/sentinel", "hive/fleet", "fleet",
}

// sizeLabels are labels that already say "small".
var sizeLabels = []string{"size/xs", "size/s", "good-first-issue", "good first issue", "beginner", "easy", "starter", "first-timers-only", "low-hanging-fruit"}

// bugLabels mark a concrete, reproducible report.
var bugLabels = []string{"bug", "kind/bug", "type/bug"}

// epicTitlePrefixes disqualify by title shape. They are matched against the
// title after NormalizeTitle strips emoji, brackets and punctuation, so
// "📝 Epic: …", "[RFC]: …" and "✨ [v6] proposal …" all match.
var epicTitlePrefixes = []string{"epic", "tracking", "umbrella", "rfc", "proposal", "hive advisory report", "self-report", "selfreport", "fleet report"}

// epicTitleWords disqualify wherever they appear as a whole word ("v6 epic
// + readiness bar", "[meta] …" once the bracket is unwrapped).
var epicTitleWords = map[string]bool{"epic": true, "rfc": true, "umbrella": true, "meta": true}

// securityTitleWords disqualify an issue whose title says it is a security
// item even when nobody applied a security label ("Review backlog (security): …").
var securityTitleWords = regexp.MustCompile(`(?i)\b(security|vulnerab\w*|cve-\d+|exploit|xss|csrf|rce|injection)\b`)

// bracketTag turns a bracketed tag such as [RFC] or [v6] into a bare word
// and leadingNoise strips everything before the first letter or digit
// (emoji, variation selectors, punctuation, whitespace).
var (
	bracketTag   = regexp.MustCompile(`\[([^\]]*)\]`)
	leadingNoise = regexp.MustCompile(`^[^\p{L}\p{N}]+`)
)

// NormalizeTitle lowercases a title, unwraps bracketed tags and strips
// leading emoji and punctuation so shape checks see the first real word.
// "[RFC]: Evidence pipeline" → "rfc : evidence pipeline"; "📝 v6 epic + …" →
// "v6 epic + …".
func NormalizeTitle(title string) string {
	t := strings.ToLower(strings.TrimSpace(title))
	t = bracketTag.ReplaceAllString(t, " $1 ")
	t = leadingNoise.ReplaceAllString(t, "")
	return strings.Join(strings.Fields(t), " ")
}

var (
	// pathPattern finds source paths mentioned in a body: at least one slash,
	// or a bare filename with a code extension.
	pathPattern = regexp.MustCompile("(?i)\\b(?:src/|pkg/|cmd/|internal/|lib/|app/|docs/)?[a-z0-9_.-]+(?:/[a-z0-9_.-]+)+(?:\\.[a-z]{1,5})?\\b")
	// urlPattern strips links before path extraction.
	urlPattern = regexp.MustCompile(`https?://\S+`)
	// fileExt marks a path segment as a file rather than a directory.
	fileExt = regexp.MustCompile(`(?i)\.(go|md|ts|tsx|js|jsx|py|rs|java|rb|yaml|yml|json|html|css|sh|txt|toml|proto|sql)$`)
	// headingOrBullet finds structure that reads as steps or acceptance
	// criteria.
	headingOrBullet = regexp.MustCompile(`(?m)^\s*(?:#{1,6}\s+\S|[-*+]\s+\S|\d+[.)]\s+\S|- \[[ xX]\]\s+\S)`)
	// criteriaWords are phrases that signal a definition of done.
	criteriaWords = regexp.MustCompile(`(?i)acceptance criteria|definition of done|steps to reproduce|expected behavio|how to verify|to reproduce|should:|must:`)
)

// Candidate is the issue-shaped input to the scorer. The caller (cmd/hive)
// projects it from the hive's enumeration envelope so this package does not
// import the GitHub client.
type Candidate struct {
	// Repo is owner/name. Number is the issue number.
	Repo   string
	Number int
	Title  string
	Body   string
	// URL is the issue's html_url; derived from Repo/Number when empty.
	URL    string
	Labels []string
	// MaintainerLabels is the verified subset added by human maintainers.
	// Missing provenance gives no size/help-wanted scoring credit.
	MaintainerLabels []string
	Assignees        []string
	CreatedAt        time.Time
	// IsPR marks a pull request wearing the issue shape.
	IsPR bool
	// ClaimedBy is a live claimant (hive:claim marker or assignee).
	ClaimedBy string
	// HasLinkedPR says an open PR already references the issue.
	HasLinkedPR bool
	// AuthorTrusted is the enumeration's verdict that the issue's author is
	// trusted (one of the hive's own accounts, or an author the
	// reporter-trust predicate trusts; false when unknown). Policy.RelaySkip receives it so
	// the relay's skip set treats the reporter-trust awaiting label the
	// same way the relay itself does.
	AuthorTrusted bool
	// OutsideReporter says a person the reporter-trust predicate does not
	// trust filed the issue (a human author with AuthorTrusted false). The
	// hive never advertises such an issue: the reporter asked the project
	// for something and gets labels and a recruiting comment from a bot
	// instead (hivecommons/hive#24285). Bots and the hive's own accounts are
	// never outside reporters.
	OutsideReporter bool
	// Children is the number of sub-issues of a decomposed parent (0 when
	// the issue has none or the count is unknown).
	Children int
	// RemainderCovered says every item the issue tracks is delivered by an
	// open or merged pull request: the workable remainder is empty
	// (hivecommons/hive#22571). Such an issue is never advertised, however
	// eligible its labels look, and an advertisement that already landed is
	// withdrawn.
	RemainderCovered bool
}

// Key is the owner/name#number identity.
func (c Candidate) Key() string { return c.Repo + "#" + strconv.Itoa(c.Number) }

// IssueURL returns URL or the github.com form.
func (c Candidate) IssueURL() string {
	if strings.TrimSpace(c.URL) != "" {
		return c.URL
	}
	return "https://github.com/" + c.Repo + "/issues/" + strconv.Itoa(c.Number)
}

// Policy is the tunable half of the scorer and sweep. Zero values mean the
// package defaults; see Normalized.
type Policy struct {
	MaxPerRepo       int
	MaxPerSweep      int
	MinAge           time.Duration
	MinBodyChars     int
	MaxBodyChars     int
	MaxPackages      int
	MinScore         int
	ReselectCooldown time.Duration
	// ExcludeLabels replaces DefaultExcludeLabels when non-empty.
	ExcludeLabels []string
	// HardSuppressLabels are the hive's escalation labels; always excluded.
	HardSuppressLabels []string
	// RelaySkip, when set, reports the first label the contributor relay
	// refuses to hand out (hub.contribute_skip_labels) for an issue whose
	// author is trusted or not (Candidate.AuthorTrusted). Such an issue is
	// never advertised: its welcome comment's claim link would lead nowhere.
	RelaySkip func(labels []string, authorTrusted bool) (string, bool)
	// UmbrellaFor resolves the umbrella / owner-only policy for a repo
	// (hive-wide with the repo's override laid over it). Nil means the
	// defaults (hivecommons/hive#19078).
	UmbrellaFor func(repo string) UmbrellaPolicy
}

// umbrellaPolicy is the resolved umbrella policy for repo.
func (p Policy) umbrellaPolicy(repo string) UmbrellaPolicy {
	if p.UmbrellaFor == nil {
		return UmbrellaPolicy{}
	}
	return p.UmbrellaFor(repo)
}

// Normalized fills zero fields with the defaults.
func (p Policy) Normalized() Policy {
	if p.MaxPerRepo <= 0 {
		p.MaxPerRepo = DefaultMaxPerRepo
	}
	if p.MaxPerSweep <= 0 {
		p.MaxPerSweep = DefaultMaxPerSweep
	}
	if p.MinAge <= 0 {
		p.MinAge = DefaultMinAge
	}
	if p.MinBodyChars <= 0 {
		p.MinBodyChars = DefaultMinBodyChars
	}
	if p.MaxBodyChars <= 0 {
		p.MaxBodyChars = DefaultMaxBodyChars
	}
	if p.MaxPackages <= 0 {
		p.MaxPackages = DefaultMaxPackages
	}
	if p.MinScore <= 0 {
		p.MinScore = DefaultMinScore
	}
	if p.ReselectCooldown <= 0 {
		p.ReselectCooldown = DefaultReselectCooldown
	}
	if len(p.ExcludeLabels) == 0 {
		p.ExcludeLabels = append([]string(nil), DefaultExcludeLabels...)
	}
	return p
}

// Decision is the scorer's verdict for one Candidate.
type Decision struct {
	// Eligible is true when every gate passed and Score >= MinScore.
	Eligible bool
	// Score counts positive signals.
	Score int
	// Reasons are the human-readable positive signals, in a form that can be
	// quoted in the welcome comment ("scoped to one package").
	Reasons []string
	// Skip names the first failed gate when Eligible is false.
	Skip string
	// AlreadyLabelled is true when the issue already carries Label.
	AlreadyLabelled bool
	// WithdrawAd is true when the skip is an umbrella or owner-only
	// exclusion and the issue wears `help wanted` or `good first issue`
	// while the policy withdraws the advertisement: the sweep takes both
	// labels off (hivecommons/hive#19078).
	WithdrawAd bool
}

// shouldWithdraw reports whether the sweep must take the advertisement back
// from a skipped issue.
func (d Decision) shouldWithdraw() bool {
	return d.WithdrawAd || (d.AlreadyLabelled && Withdrawable(d.Skip))
}

// Score applies the qualification heuristic. It never calls out; everything
// it needs is on the Candidate.
func Score(c Candidate, p Policy, now time.Time) Decision {
	p = p.Normalized()
	labels := lowerSet(c.Labels)
	d := Decision{AlreadyLabelled: labels[Label]}
	switch {
	case c.IsPR:
		return skip(d, "pull-request")
	case c.Number <= 0 || strings.TrimSpace(c.Repo) == "":
		return skip(d, "no-identity")
	}
	// Umbrella and owner-only issues are never newcomer work, whoever has
	// claimed them: checked before the claim gates so a hive-claimed
	// umbrella still loses its public invitation (hivecommons/hive#19078).
	if d, ok := scoreUmbrella(c, p, d); ok {
		return d
	}
	switch {
	case strings.TrimSpace(c.ClaimedBy) != "":
		return skip(d, "claimed")
	case len(c.Assignees) > 0:
		return skip(d, "assigned")
	case c.HasLinkedPR:
		return skip(d, SkipLinkedPR)
	case c.RemainderCovered:
		return skip(d, SkipRemainderCovered)
	}
	for _, l := range AlwaysExcludeLabels {
		if labels[l] {
			return skip(d, "hard-suppress:"+l)
		}
	}
	for _, l := range p.HardSuppressLabels {
		if labels[strings.ToLower(strings.TrimSpace(l))] {
			return skip(d, "hard-suppress:"+l)
		}
	}
	for _, l := range p.ExcludeLabels {
		if labels[strings.ToLower(strings.TrimSpace(l))] {
			return skip(d, "excluded-label:"+l)
		}
	}
	for _, l := range c.Labels {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(l)), ClaimedByPrefix) {
			return skip(d, "excluded-label:"+l)
		}
	}
	if why, ok := TrackingReason(c.Title, c.Labels, c.Body); ok {
		return skip(d, SkipTracking+":"+why)
	}
	if why, ok := OpsTrackingReason(c.Title, c.Body); ok {
		return skip(d, SkipOpsTracking+":"+why)
	}
	if ReadyBranch(c.Body) != "" {
		return skip(d, SkipReadyBranch)
	}
	if _, ok := ParseRecheckAfter(c.Body); ok {
		return skip(d, SkipTimeGated)
	}
	// After every withdrawable gate: the relay's default skip set also lists
	// `blocked` and `tracking`, and those must still withdraw.
	if p.RelaySkip != nil {
		if l, ok := p.RelaySkip(c.Labels, c.AuthorTrusted); ok {
			return skip(d, SkipRelaySkip+":"+l)
		}
	}
	// After every withdrawable gate, and never withdrawable itself: an
	// outside reporter's issue gets no hive write at all, so a skip here
	// must not turn into a withdrawal comment either.
	if c.OutsideReporter {
		return skip(d, SkipOutsideReporter)
	}
	title := NormalizeTitle(c.Title)
	for _, prefix := range epicTitlePrefixes {
		if strings.HasPrefix(title, prefix) {
			return skip(d, "title:"+prefix)
		}
	}
	for _, w := range strings.Fields(title) {
		if epicTitleWords[w] {
			return skip(d, "title:"+w)
		}
	}
	if securityTitleWords.MatchString(c.Title) {
		return skip(d, "title:security")
	}
	if c.CreatedAt.IsZero() || now.Sub(c.CreatedAt) < p.MinAge {
		return skip(d, "too-fresh")
	}
	body := strings.TrimSpace(c.Body)
	if len(body) < p.MinBodyChars {
		return skip(d, "body-too-short")
	}
	if len(body) > p.MaxBodyChars {
		return skip(d, "body-too-long")
	}
	pkgs := MentionedPackages(body)
	if len(pkgs) > p.MaxPackages {
		return skip(d, fmt.Sprintf("touches-%d-packages", len(pkgs)))
	}

	maintainerLabels := lowerSet(c.MaintainerLabels)
	for label := range maintainerLabels {
		if !labels[label] {
			delete(maintainerLabels, label)
		}
	}
	if hasAny(maintainerLabels, sizeLabels) {
		d.Reasons = append(d.Reasons, "already sized small by a maintainer")
	}
	if hasAny(labels, bugLabels) {
		d.Reasons = append(d.Reasons, "a concrete, reproducible bug report")
	}
	if maintainerLabels[HelpWantedLabel] {
		d.Reasons = append(d.Reasons, "maintainers asked for help on it")
	}
	if len(headingOrBullet.FindAllStringIndex(body, -1)) >= 2 || criteriaWords.MatchString(body) {
		d.Reasons = append(d.Reasons, "has clear steps or acceptance criteria")
	}
	switch len(pkgs) {
	case 1:
		d.Reasons = append(d.Reasons, "scoped to one package ("+pkgs[0]+")")
	case 2:
		d.Reasons = append(d.Reasons, "scoped to two packages ("+pkgs[0]+", "+pkgs[1]+")")
	}
	if len(body) <= p.MaxBodyChars/2 {
		d.Reasons = append(d.Reasons, "short, focused description")
	}
	d.Score = len(d.Reasons)
	if d.Score < p.MinScore {
		return skip(d, fmt.Sprintf("score-%d-below-%d", d.Score, p.MinScore))
	}
	d.Eligible = true
	return d
}

func skip(d Decision, reason string) Decision {
	d.Eligible = false
	d.Skip = reason
	return d
}

// MentionedPackages returns the distinct source directories (first two path
// segments, with a leading src/ dropped) named in body, sorted.
func MentionedPackages(body string) []string {
	seen := map[string]bool{}
	body = urlPattern.ReplaceAllString(body, " ")
	for _, m := range pathPattern.FindAllString(body, -1) {
		m = strings.Trim(m, ".")
		if !strings.Contains(m, "/") {
			continue
		}
		parts := strings.Split(m, "/")
		if parts[0] == "src" && len(parts) > 1 {
			parts = parts[1:]
		}
		// pkg/file.go → pkg; pkg/paginate.Pages → pkg/paginate.
		last := len(parts) - 1
		if fileExt.MatchString(parts[last]) {
			parts = parts[:last]
		} else if i := strings.Index(parts[last], "."); i > 0 {
			parts[last] = parts[last][:i]
		}
		// A bare top-level file (README.md) is not a package.
		if len(parts) == 0 {
			continue
		}
		n := 2
		if len(parts) < n {
			n = len(parts)
		}
		seen[strings.Join(parts[:n], "/")] = true
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func lowerSet(labels []string) map[string]bool {
	out := make(map[string]bool, len(labels))
	for _, l := range labels {
		out[strings.ToLower(strings.TrimSpace(l))] = true
	}
	return out
}

func hasAny(set map[string]bool, labels []string) bool {
	for _, l := range labels {
		if set[l] {
			return true
		}
	}
	return false
}

// Forge is the slice of the GitHub client the sweep needs.
type Forge interface {
	EnsureIssueLabel(ctx context.Context, repo, name, color, description string) error
	AddLabels(ctx context.Context, repo string, number int, labels []string) error
	RemoveLabel(ctx context.Context, repo string, number int, label string) error
	// UpsertIssueMarkerComment finds the first comment containing marker,
	// edits it to body when it differs, and — only when create is true —
	// creates it when none exists. It reports what it found.
	UpsertIssueMarkerComment(ctx context.Context, repo string, number int, marker, body string, create bool) (MarkerComment, error)
}

// ArchivedWriteTracker remembers GitHub's explicit archived-repository write
// refusals. A nil error asks whether the repository was already recorded.
type ArchivedWriteTracker interface {
	ArchivedWrite(repo string, err error) bool
}

func archivedWrite(forge Forge, repo string, err error) bool {
	tracker, ok := forge.(ArchivedWriteTracker)
	return ok && tracker.ArchivedWrite(repo, err)
}

// LabelReader is the optional half of Forge the sweep uses to re-read an
// issue's labels immediately before advertising it. Candidates come from
// the last enumeration, which can be many minutes old; hivecommons/hive
// #13267 picked up `blocked` (and lost its claim labels) between the
// enumeration and the sweep, and the stale snapshot was what got labelled.
type LabelReader interface {
	IssueLabels(ctx context.Context, repo string, number int) ([]string, error)
}

// MaintainerLabelReader verifies the latest application of scoring labels.
// Bots, unknown actors and failed lookups must never grant scoring credit.
type MaintainerLabelReader interface {
	MaintainerAppliedLabels(ctx context.Context, repo string, number int, labels []string) ([]string, error)
}

// verifyLabelSignals reads provenance only for potentially eligible issues.
func verifyLabelSignals(ctx context.Context, forge Forge, c *Candidate, p Policy, now time.Time, logger *slog.Logger) {
	reader, ok := forge.(MaintainerLabelReader)
	if !ok {
		return
	}
	c.MaintainerLabels = nil
	potential := *c
	potential.MaintainerLabels = c.Labels
	if !Score(potential, p, now).Eligible {
		return
	}
	signalLabels := lowerSet(sizeLabels)
	signalLabels[HelpWantedLabel] = true
	var signals []string
	for _, label := range c.Labels {
		l := strings.ToLower(strings.TrimSpace(label))
		if signalLabels[l] {
			signals = append(signals, label)
		}
	}
	if len(signals) == 0 {
		return
	}
	verified, err := reader.MaintainerAppliedLabels(ctx, c.Repo, c.Number, signals)
	if err != nil {
		if logger == nil {
			logger = slog.Default()
		}
		logger.Warn("gfi: label provenance lookup failed; size and help-wanted labels earn no point",
			"issue", c.Key(), "error", err)
		return
	}
	c.MaintainerLabels = verified
}

// MarkerComment is what UpsertIssueMarkerComment found before it wrote.
type MarkerComment struct {
	// Found is true when a comment containing the marker already existed.
	Found bool
	// Previous is that comment's body before the call ("" when !Found).
	Previous string
	// Created is true when the call posted a new comment.
	Created bool
}

// Links are the hive-specific URLs the comment template renders.
type Links struct {
	// Origin is this dashboard's public origin (https://host), no path.
	Origin string
	// HiveID names the hive in the comment.
	HiveID string
	// DocsBase is the base URL for the hive docs tree; the default template
	// links contributor-relay.md and hive-merge.md under it.
	DocsBase string
}

// DefaultDocsBase is where the hive's own contributor docs live.
const DefaultDocsBase = "https://github.com/hivecommons/hive/blob/HEAD/src/docs"

// ClaimURL is the deep link into this hive's relay page for one issue:
// <origin>/contribute?issue=<owner/name>%23<n>. The landing page reads the
// parameter and shows the issue the visitor arrived from.
func ClaimURL(origin, repo string, number int) string {
	origin = strings.TrimRight(strings.TrimSpace(origin), "/")
	if origin == "" {
		return ""
	}
	return origin + "/contribute?issue=" + url.QueryEscape(repo+"#"+strconv.Itoa(number))
}

// Stats are process-lifetime counters.
type Stats struct {
	Selected  int `json:"selected"`
	Released  int `json:"released"`
	Converted int `json:"converted"`
	Labelled  int `json:"labelled"`
	// Withdrawn counts advertisements taken back from issues that turned
	// out to be blocked, held, parked on a person, ops tracking or
	// time-gated while labelled.
	Withdrawn int `json:"withdrawn"`
}

// Sweeper owns the in-process memory a sweep needs: which issues the hive
// labelled (so Release knows which labels it added), when an issue was last
// released (reselect cooldown), and the counters.
type Sweeper struct {
	mu       sync.Mutex
	selected map[string]selection
	released map[string]time.Time
	// commentForbidden memoises repositories whose welcome comments GitHub
	// refused with 403 "Resource not accessible by integration" while the
	// label writes still succeeded: later issues in the same repository skip
	// the doomed comment POST instead of failing it again (hivecommons/hive
	// #22598). Keyed by lower-cased owner/repo, like the archive cache.
	commentForbidden map[string]bool
	// writeForbidden memoises repositories no part of the invitation can be
	// written to (GitHub refused the label writes with the same 403), so the
	// sweep skips every candidate there without further API calls until the
	// process restarts (hivecommons/hive#22598).
	writeForbidden map[string]bool
	stats          Stats
}

type selection struct {
	added []string
	at    time.Time
}

// NewSweeper returns an empty Sweeper.
func NewSweeper() *Sweeper {
	return &Sweeper{
		selected:         map[string]selection{},
		released:         map[string]time.Time{},
		commentForbidden: map[string]bool{},
		writeForbidden:   map[string]bool{},
	}
}

// repoCommentForbidden reports whether the welcome comment was already
// refused in repo (403 by integration) this process.
func (s *Sweeper) repoCommentForbidden(repo string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.commentForbidden[repoKey(repo)]
}

// rememberCommentForbidden records that repo's welcome comment cannot be
// posted, so later issues there skip the POST.
func (s *Sweeper) rememberCommentForbidden(repo string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.commentForbidden[repoKey(repo)] = true
}

// repoWriteForbidden reports whether every invitation write (comment and
// labels) was already refused in repo this process.
func (s *Sweeper) repoWriteForbidden(repo string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writeForbidden[repoKey(repo)]
}

// rememberWriteForbidden records that no invitation can be written in repo.
func (s *Sweeper) rememberWriteForbidden(repo string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writeForbidden[repoKey(repo)] = true
}

// repoKey normalises owner/repo for the Sweeper's per-repository caches.
func repoKey(repo string) string { return strings.ToLower(strings.TrimSpace(repo)) }

// Stats returns a copy of the counters.
func (s *Sweeper) Stats() Stats {
	if s == nil {
		return Stats{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stats
}

// Selected reports whether the hive labelled key in this process.
func (s *Sweeper) Selected(key string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.selected[key]
	return ok
}

// SweepOptions parameterise one pass.
type SweepOptions struct {
	Policy   Policy
	Links    Links
	Template string
	Now      time.Time
	Logger   *slog.Logger
	// AgentsMD, when set, returns the URL of the repository's AGENTS.md (or
	// "" when it has none); the template points agents at it.
	AgentsMD func(ctx context.Context, repo string) string
	// RepoAutoMerge, when set, reports whether the hive auto-merges the
	// repository's contributor PRs; the welcome comment promises an
	// automatic merge only where it does. Unset keeps that promise.
	RepoAutoMerge func(repo string) bool
	// Audit, when set, receives one event per label applied or released.
	Audit func(Event)
}

// Event is one sweep action for the audit log.
type Event struct {
	Action  string // "select" | "release" | "convert" | "withdraw"
	Repo    string
	Number  int
	Reasons []string
	Reason  string
}

// Result summarises one pass.
type Result struct {
	Scanned  int
	Selected []string
	// Withdrawn lists the labelled issues whose advertisement this pass
	// took back (see Withdrawable).
	Withdrawn []string
	Skipped   map[string]int
	Errors    int
}

// Skip reasons the sweep records for GitHub App installation-permission
// refusals (hivecommons/hive#22598): GitHub answered a write with 403
// "Resource not accessible by integration", meaning the repository is
// outside the App installation's reach and no amount of retrying fixes it.
const (
	// SkipRepoWriteForbidden: no part of the invitation (welcome comment or
	// labels) can be written in the repository; the sweep stops trying there
	// for the rest of the process.
	SkipRepoWriteForbidden = "repo-write-forbidden"
	// SkipWelcomeCommentForbidden: the labels were applied but the welcome
	// comment cannot be posted, so the invitation stands without the comment.
	SkipWelcomeCommentForbidden = "welcome-comment-forbidden"
)

// Sweep scores candidates, selects up to MaxPerSweep per repo (and MaxPerRepo
// in total per repo, counting issues already carrying Label), labels them and
// posts the welcome comment. It is idempotent: an issue already labelled by a
// person gets the comment (once) but no second label; one labelled by this
// hive earlier is skipped.
func (s *Sweeper) Sweep(ctx context.Context, forge Forge, candidates []Candidate, opts SweepOptions) Result {
	res := Result{Skipped: map[string]int{}}
	if forge == nil {
		return res
	}
	p := opts.Policy.Normalized()
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	tmpl, err := ParseTemplate(opts.Template)
	if err != nil {
		logger.Warn("gfi: comment template invalid; using the default", "error", err)
		tmpl, _ = ParseTemplate("")
	}

	type scored struct {
		c Candidate
		d Decision
	}
	perRepo := map[string][]scored{}
	labelledPerRepo := map[string]int{}
	for _, c := range candidates {
		res.Scanned++
		if archivedWrite(forge, c.Repo, nil) {
			res.Skipped["archived-repo"]++
			continue
		}
		if s.repoWriteForbidden(c.Repo) {
			// Recorded when this process first tried and GitHub refused
			// every invitation write with 403 by integration: the repository
			// is outside the App installation's reach, so no API call here
			// can succeed and none is spent (hivecommons/hive#22598).
			res.Skipped[SkipRepoWriteForbidden]++
			continue
		}
		if lowerSet(c.Labels)[Label] {
			labelledPerRepo[c.Repo]++
		}
		if s.Selected(c.Key()) {
			// The hive's own advertisement is still checked against what the
			// issue has become. One that parks for a person, is blocked or
			// held, or turns out to be an ops checklist after it was selected
			// is withdrawn, not left inviting newcomers until the process
			// restarts (projectbluefin/utah-packages#527: invited at 00:38Z,
			// parked at stage/045 at 00:57Z, still labelled 17 hours later).
			if d := Score(c, p, now); !d.Eligible && d.AlreadyLabelled && Withdrawable(d.Skip) {
				res.Skipped[d.Skip]++
				if err := s.Withdraw(ctx, forge, c, d.Skip, opts); err != nil {
					res.Errors++
				} else {
					res.Withdrawn = append(res.Withdrawn, c.Key())
				}
				continue
			}
			res.Skipped["already-selected"]++
			continue
		}
		if until, ok := s.releasedUntil(c.Key(), p.ReselectCooldown); ok && now.Before(until) {
			res.Skipped["reselect-cooldown"]++
			logger.Debug("gfi skip", "issue", c.Key(), "reason", "reselect-cooldown", "until", until)
			continue
		}
		verifyLabelSignals(ctx, forge, &c, p, now, logger)
		d := Score(c, p, now)
		if !d.Eligible {
			res.Skipped[d.Skip]++
			logger.Debug("gfi skip", "issue", c.Key(), "reason", d.Skip)
			if d.shouldWithdraw() {
				if _, released := s.releasedUntil(c.Key(), p.ReselectCooldown); !released {
					if err := s.Withdraw(ctx, forge, c, d.Skip, opts); err != nil {
						if archivedWrite(forge, c.Repo, err) {
							logger.Info("gfi: repository is archived and read-only; skipping until restart", "repo", c.Repo, "error", err)
							res.Skipped["archived-repo"]++
							continue
						}
						res.Errors++
					} else {
						res.Withdrawn = append(res.Withdrawn, c.Key())
					}
				}
			}
			continue
		}
		perRepo[c.Repo] = append(perRepo[c.Repo], scored{c, d})
	}

	repos := make([]string, 0, len(perRepo))
	for r := range perRepo {
		repos = append(repos, r)
	}
	sort.Strings(repos)
	for _, repo := range repos {
		list := perRepo[repo]
		sort.SliceStable(list, func(i, j int) bool {
			if list[i].d.Score != list[j].d.Score {
				return list[i].d.Score > list[j].d.Score
			}
			return list[i].c.CreatedAt.Before(list[j].c.CreatedAt)
		})
		picked := 0
		for _, sc := range list {
			if archivedWrite(forge, repo, nil) {
				res.Skipped["archived-repo"]++
				continue
			}
			if s.repoWriteForbidden(repo) {
				res.Skipped[SkipRepoWriteForbidden]++
				logger.Debug("gfi skip", "issue", sc.c.Key(), "reason", SkipRepoWriteForbidden)
				continue
			}
			if picked >= p.MaxPerSweep {
				res.Skipped["sweep-cap"]++
				logger.Debug("gfi skip", "issue", sc.c.Key(), "reason", "sweep-cap")
				continue
			}
			if !sc.d.AlreadyLabelled && labelledPerRepo[repo] >= p.MaxPerRepo {
				res.Skipped["repo-cap"]++
				logger.Info("gfi skip", "issue", sc.c.Key(), "reason", "repo-cap", "labelled", labelledPerRepo[repo], "max", p.MaxPerRepo)
				continue
			}
			if stale, reason := s.staleSkip(ctx, forge, &sc.c, opts, p, now); stale {
				res.Skipped["stale:"+reason]++
				logger.Info("gfi skip", "issue", sc.c.Key(), "reason", "stale:"+reason)
				continue
			}
			sc.d = Score(sc.c, p, now)
			agentsMD := ""
			if opts.AgentsMD != nil {
				agentsMD = opts.AgentsMD(ctx, repo)
			}
			autoMerge := true
			if opts.RepoAutoMerge != nil {
				autoMerge = opts.RepoAutoMerge(repo)
			}
			body, err := RenderComment(tmpl, Vars{
				Candidate: sc.c, Links: opts.Links, Reasons: sc.d.Reasons, AgentsMDURL: agentsMD, AutoMerge: autoMerge,
			})
			if err != nil {
				logger.Warn("gfi: rendering comment failed", "issue", sc.c.Key(), "error", err)
				res.Errors++
				continue
			}
			added, commentSkipped, err := s.apply(ctx, forge, sc.c, body)
			if err != nil {
				if archivedWrite(forge, repo, err) {
					logger.Info("gfi: repository is archived and read-only; skipping until restart", "repo", repo, "error", err)
					res.Skipped["archived-repo"]++
					continue
				}
				if errors.Is(err, errSuperseded) {
					res.Skipped["previously-released"]++
					logger.Debug("gfi skip", "issue", sc.c.Key(), "reason", "previously-released")
					s.rememberRelease(sc.c.Key(), now)
					continue
				}
				if errors.Is(err, errWriteForbidden) {
					// Terminal for this repository (hivecommons/hive#22598):
					// the App installation cannot write it, so retrying every
					// sweep would only loop. Record it, keep labelling the
					// project's other repositories, and name the remedy.
					s.rememberWriteForbidden(repo)
					res.Skipped[SkipRepoWriteForbidden]++
					logger.Warn(fmt.Sprintf("gfi: labelling forbidden: the App installation lacks access to %s, so GFI invitations cannot be posted there; install the hive App on the repository or drop it from the project's repos", repo), "issue", sc.c.Key(), "error", err)
					continue
				}
				logger.Warn("gfi: labelling failed", "issue", sc.c.Key(), "error", err)
				res.Errors++
				continue
			}
			picked++
			if commentSkipped {
				// The labels stand as the invitation even without the
				// welcome comment; the skip is counted and logged so it stays
				// visible instead of silently narrowing the advertisement
				// (hivecommons/hive#22598).
				res.Skipped[SkipWelcomeCommentForbidden]++
				logger.Warn(fmt.Sprintf("gfi: welcome comment skipped: the App installation cannot post the invitation comment on %s; the good first issue label stands without it; install the hive App on the repository or drop it from the project's repos", repo), "issue", sc.c.Key())
			}
			if !sc.d.AlreadyLabelled {
				labelledPerRepo[repo]++
			}
			s.rememberSelection(sc.c.Key(), added, now)
			res.Selected = append(res.Selected, sc.c.Key())
			logger.Info("gfi select", "issue", sc.c.Key(), "score", sc.d.Score, "reasons", strings.Join(sc.d.Reasons, "; "), "labels_added", strings.Join(added, ","), "claim_url", ClaimURL(opts.Links.Origin, sc.c.Repo, sc.c.Number))
			if opts.Audit != nil {
				opts.Audit(Event{Action: "select", Repo: sc.c.Repo, Number: sc.c.Number, Reasons: sc.d.Reasons})
			}
		}
	}
	return res
}

var errSuperseded = errors.New("gfi: issue was released earlier; welcome comment is superseded")

// writeForbiddenMessage is GitHub's 403 body when an installation token may
// not act on the repository: the App is not installed on it, or the
// repository is outside the installation's selected repositories. Mirrors
// githubWriteForbiddenText in cmd/hive and writeForbiddenMessage in
// pkg/github; kept local so this stdlib-only package classifies its own
// errors the same way those paths do.
const writeForbiddenMessage = "Resource not accessible by integration"

// isWriteForbidden reports whether err is GitHub's 403 "Resource not
// accessible by integration": a permanent refusal for this repository that
// retrying cannot fix (hivecommons/hive#22598). The text match covers errors
// wrapped into plain strings by the Forge adapters.
func isWriteForbidden(err error) bool {
	if err == nil {
		return false
	}
	text := err.Error()
	return strings.Contains(text, "403") && strings.Contains(text, writeForbiddenMessage)
}

// errWriteForbidden marks a repository the App installation cannot write:
// GitHub refused the invitation writes with 403 "Resource not accessible by
// integration", so GFI invitations cannot be posted there at all. It is
// terminal for the repository (the remedy is to install the App on it or
// drop it from the project's repos), so the sweep records it once and stops
// retrying instead of looping (hivecommons/hive#22598).
var errWriteForbidden = errors.New("gfi: the App installation lacks access to this repository, so GFI invitations cannot be posted there")

// staleSkip re-reads the issue's labels when the forge can, and re-scores
// with them. It reports true, with the fresh skip reason, when the live
// labels disqualify an issue the enumeration snapshot had admitted. On
// success the candidate's labels are replaced so apply sees the truth. A
// failed read skips with "label-read": advertising on a snapshot the hive
// could not confirm is the failure mode this guard exists to stop.
func (s *Sweeper) staleSkip(ctx context.Context, forge Forge, c *Candidate, opts SweepOptions, p Policy, now time.Time) (bool, string) {
	lr, ok := forge.(LabelReader)
	if !ok {
		return false, ""
	}
	fresh, err := lr.IssueLabels(ctx, c.Repo, c.Number)
	if err != nil {
		return true, "label-read"
	}
	live := *c
	live.Labels = fresh
	verifyLabelSignals(ctx, forge, &live, p, now, opts.Logger)
	if d := Score(live, p, now); !d.Eligible {
		if d.shouldWithdraw() {
			if _, released := s.releasedUntil(c.Key(), p.ReselectCooldown); !released {
				_ = s.Withdraw(ctx, forge, live, d.Skip, opts)
			}
		}
		return true, d.Skip
	}
	*c = live
	return false, ""
}

// WithdrawnComment is the correction left on an issue whose advertisement
// was withdrawn: the hive explains why the issue is not newcomer work and
// where other issues are. It carries SupersededMarker so the issue is never
// re-advertised.
func WithdrawnComment(c Candidate, reason string, l Links, at time.Time) string {
	hive := strings.TrimSpace(l.HiveID)
	if hive == "" {
		hive = "this hive"
	}
	if coveredByPR(reason) {
		// It was newcomer work; someone took it. No "not newcomer work"
		// correction and no apology.
		var b strings.Builder
		b.WriteString(SupersededMarker + "\n")
		fmt.Fprintf(&b, "~~Good first issue~~ — **withdrawn** by %s: a pull request now covers this issue, so it is no longer open to new contributors. The `%s` and `%s` labels have been removed (%s).",
			hive, Label, HelpWantedLabel, at.UTC().Format(time.RFC3339))
		if origin := strings.TrimRight(strings.TrimSpace(l.Origin), "/"); origin != "" {
			fmt.Fprintf(&b, " Other issues open to new contributors are listed on the relay page: %s/contribute", origin)
		}
		b.WriteString("\n")
		return b.String()
	}
	var why string
	switch {
	case strings.HasPrefix(reason, SkipTracking+":"):
		why = "it is a persistent tracking/archive issue (" + TrackingReasonText(strings.TrimPrefix(reason, SkipTracking+":")) + "), not work"
	case strings.HasPrefix(reason, SkipUmbrella+":"):
		why = "it is an umbrella or tracker issue (" + UmbrellaReasonText(strings.TrimPrefix(reason, SkipUmbrella+":")) + "): the owner and the hive coordinate it, and its child issues carry the work"
	case strings.HasPrefix(reason, SkipHumanOnly+":"):
		why = "it needs a person, not a contributor (" + UmbrellaReasonText(strings.TrimPrefix(reason, SkipHumanOnly+":")) + ")"
	case strings.HasPrefix(reason, SkipOpsTracking):
		why = "it is a maintainer's operations checklist, not a code change"
	case reason == SkipReadyBranch:
		why = "its filer has already pushed a branch with the fix and will open the pull request itself"
	case reason == SkipRemainderCovered:
		why = "every item it tracks is delivered by an open or merged pull request, so there is no work left for a contributor"
	case reason == SkipTimeGated:
		why = "its checklist cannot be completed until a deadline has passed"
	case strings.HasPrefix(reason, "hard-suppress:"):
		why = "it is waiting on a person (`" + strings.TrimPrefix(reason, "hard-suppress:") + "`)"
	case strings.HasPrefix(reason, "excluded-label:"):
		why = "it carries the `" + strings.TrimPrefix(reason, "excluded-label:") + "` label, so it cannot be worked right now"
	default:
		why = reason
	}
	var b strings.Builder
	b.WriteString(SupersededMarker + "\n")
	fmt.Fprintf(&b, "~~Good first issue~~ — **withdrawn** by %s: this issue is not open to new contributors — %s. The `%s` and `%s` labels have been removed (%s). Sorry for the noise!",
		hive, why, Label, HelpWantedLabel, at.UTC().Format(time.RFC3339))
	if origin := strings.TrimRight(strings.TrimSpace(l.Origin), "/"); origin != "" {
		fmt.Fprintf(&b, " Issues open to new contributors are listed on the relay page: %s/contribute", origin)
	}
	b.WriteString("\n")
	return b.String()
}

// Withdraw takes the advertisement back from an issue that is not newcomer
// work (see Withdrawable): both labels come off whoever applied them, and
// the welcome comment is edited in place to a correction — or, when the
// labels arrived without a welcome comment, one short correction is
// posted. Idempotent: an issue already carrying the superseded note gets no
// second comment, and the release is remembered so the reselect cooldown
// keeps the sweep from re-advertising it.
func (s *Sweeper) Withdraw(ctx context.Context, forge Forge, c Candidate, reason string, opts SweepOptions) error {
	if forge == nil {
		return nil
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	have := lowerSet(c.Labels)
	var removed []string
	var firstErr error
	for _, l := range []string{Label, HelpWantedLabel} {
		if !have[l] {
			continue
		}
		if err := forge.RemoveLabel(ctx, c.Repo, c.Number, l); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("remove label %q: %w", l, err)
			}
			continue
		}
		removed = append(removed, l)
	}
	peek, err := forge.UpsertIssueMarkerComment(ctx, c.Repo, c.Number, SupersededMarker, "", false)
	if err != nil && firstErr == nil {
		firstErr = fmt.Errorf("withdraw comment lookup: %w", err)
	}
	if err == nil && !peek.Found {
		body := WithdrawnComment(c, reason, opts.Links, now)
		if _, err := forge.UpsertIssueMarkerComment(ctx, c.Repo, c.Number, Marker, body, true); err != nil && firstErr == nil {
			firstErr = fmt.Errorf("withdraw comment: %w", err)
		}
	}
	s.mu.Lock()
	delete(s.selected, c.Key())
	s.released[c.Key()] = now
	s.stats.Withdrawn++
	s.mu.Unlock()
	logger.Info("gfi withdraw", "issue", c.Key(), "reason", reason, "labels_removed", strings.Join(removed, ","), "error", firstErr)
	if opts.Audit != nil {
		opts.Audit(Event{Action: "withdraw", Repo: c.Repo, Number: c.Number, Reason: reason})
	}
	return firstErr
}

// apply ensures the labels and the comment on one issue. It returns the
// labels it added (those the issue lacked) and whether the welcome comment
// was skipped because GitHub refused it with 403 "Resource not accessible by
// integration": the labels still count as applied (the invitation stands
// without the comment) and the caller records the skip so it stays visible
// (hivecommons/hive#22598). A repository whose label writes are refused the
// same way returns errWriteForbidden: no part of the invitation can be
// posted there.
func (s *Sweeper) apply(ctx context.Context, forge Forge, c Candidate, body string) ([]string, bool, error) {
	commentSkipped := s.repoCommentForbidden(c.Repo)
	if !commentSkipped {
		// A superseded marker means the hive released this issue in an earlier
		// process; it must not be re-advertised. The welcome comment is written
		// first so the labels never appear without it.
		peek, err := forge.UpsertIssueMarkerComment(ctx, c.Repo, c.Number, SupersededMarker, "", false)
		if err != nil {
			if !isWriteForbidden(err) {
				return nil, false, fmt.Errorf("welcome comment: %w", err)
			}
			// The App installation cannot comment on this repository. That is
			// permanent for the repository, so remember it (later issues skip
			// the doomed POST) and fall through to the labels: an invitation
			// that can be labelled is still worth placing (#22598).
			commentSkipped = true
		} else if peek.Found {
			return nil, false, errSuperseded
		} else if _, err := forge.UpsertIssueMarkerComment(ctx, c.Repo, c.Number, Marker, body, true); err != nil {
			if !isWriteForbidden(err) {
				return nil, false, fmt.Errorf("welcome comment: %w", err)
			}
			commentSkipped = true
		}
		if commentSkipped {
			s.rememberCommentForbidden(c.Repo)
		}
	}
	have := lowerSet(c.Labels)
	var want []string
	if !have[Label] {
		if err := forge.EnsureIssueLabel(ctx, c.Repo, Label, LabelColor, LabelDescription); err != nil {
			if isWriteForbidden(err) {
				return nil, false, fmt.Errorf("%w: ensure label %q: %w", errWriteForbidden, Label, err)
			}
			return nil, false, fmt.Errorf("ensure label %q: %w", Label, err)
		}
		want = append(want, Label)
	}
	if !have[HelpWantedLabel] {
		if err := forge.EnsureIssueLabel(ctx, c.Repo, HelpWantedLabel, HelpWantedColor, HelpWantedDescription); err != nil {
			if isWriteForbidden(err) {
				return nil, false, fmt.Errorf("%w: ensure label %q: %w", errWriteForbidden, HelpWantedLabel, err)
			}
			return nil, false, fmt.Errorf("ensure label %q: %w", HelpWantedLabel, err)
		}
		want = append(want, HelpWantedLabel)
	}
	if len(want) > 0 {
		if err := forge.AddLabels(ctx, c.Repo, c.Number, want); err != nil {
			if isWriteForbidden(err) {
				return nil, false, fmt.Errorf("%w: add labels: %w", errWriteForbidden, err)
			}
			return nil, false, fmt.Errorf("add labels: %w", err)
		}
	}
	return want, commentSkipped, nil
}

func (s *Sweeper) rememberSelection(key string, added []string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.selected[key] = selection{added: append([]string(nil), added...), at: at}
	s.stats.Selected++
	s.stats.Labelled += len(added)
}

func (s *Sweeper) rememberRelease(key string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.selected, key)
	s.released[key] = at
}

func (s *Sweeper) releasedUntil(key string, cooldown time.Duration) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.released[key]
	if !ok {
		return time.Time{}, false
	}
	return at.Add(cooldown), true
}

// Release withdraws the hive's advertisement because the hive is now working
// the issue itself: the `good first issue` label comes off (and `help wanted`
// when this process added it), and the welcome comment is edited in place to
// a short superseded note. Idempotent; safe on an issue that was never
// labelled (the label removal is a no-op and no comment is created unless a
// marker comment already exists).
func (s *Sweeper) Release(ctx context.Context, forge Forge, c Candidate, reason string, opts SweepOptions) error {
	if forge == nil {
		return nil
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	s.mu.Lock()
	sel, known := s.selected[c.Key()]
	s.mu.Unlock()

	labels := []string{Label}
	if known {
		for _, l := range sel.added {
			if !strings.EqualFold(l, Label) {
				labels = append(labels, l)
			}
		}
	}
	var firstErr error
	for _, l := range labels {
		if err := forge.RemoveLabel(ctx, c.Repo, c.Number, l); err != nil && firstErr == nil {
			firstErr = fmt.Errorf("remove label %q: %w", l, err)
		}
	}
	body := SupersededComment(c, reason, opts.Links, now)
	if _, err := forge.UpsertIssueMarkerComment(ctx, c.Repo, c.Number, Marker, body, false); err != nil && firstErr == nil {
		firstErr = fmt.Errorf("supersede comment: %w", err)
	}
	s.mu.Lock()
	delete(s.selected, c.Key())
	s.released[c.Key()] = now
	s.stats.Released++
	s.mu.Unlock()
	logger.Info("gfi release", "issue", c.Key(), "reason", reason, "labels_removed", strings.Join(labels, ","), "error", firstErr)
	if opts.Audit != nil {
		opts.Audit(Event{Action: "release", Repo: c.Repo, Number: c.Number, Reason: reason})
	}
	return firstErr
}

// Convert records that an outside contributor claimed a labelled issue —
// the outcome the label exists for. Logs and counts; the label stays until
// the issue closes, as it would on any repository.
func (s *Sweeper) Convert(c Candidate, contributor, kind string, opts SweepOptions) {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	s.mu.Lock()
	s.stats.Converted++
	s.mu.Unlock()
	logger.Info("gfi converted", "issue", c.Key(), "contributor", contributor, "kind", kind)
	if opts.Audit != nil {
		opts.Audit(Event{Action: "convert", Repo: c.Repo, Number: c.Number, Reason: kind + ":" + contributor})
	}
}

// HasLabel reports whether labels carries Label (case-insensitive).
func HasLabel(labels []string) bool { return lowerSet(labels)[Label] }
