package dashboard

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/prnotice"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Operator PR notifications: validation shared by every settings surface
// (hivecommons/hive#25216). The dashboard routes and, later, the admin MCP
// all pass their bodies through this service, so an operator sees the same
// answers wherever they edit: which repositories, stages and author kinds
// are known, and which channels the owner's allowed_channels actually
// permits. The service never trusts a caller's identity: the user is always
// the one requestUser resolved, so one operator cannot edit another's
// preferences or follows.

const (
	// prEventsMaxSettleSeconds bounds notifications.pr_events.settle_window.
	// The value is display-and-policy only; a day is far past useful and
	// keeps a typo (a year in seconds) from silencing notices forever.
	prEventsMaxSettleSeconds = 24 * 60 * 60
	// prEventsMaxBurstPeriodSeconds bounds notifications.pr_events.burst_period.
	prEventsMaxBurstPeriodSeconds = 24 * 60 * 60
	// prEventsMaxBurstThreshold bounds notifications.pr_events.burst_threshold.
	prEventsMaxBurstThreshold = 1000
	// prEventsMinDisabled marks the "-1 disables it" convention shared by
	// the settle window, the burst threshold and the burst period.
	prEventsMinDisabled = -1
)

// prKnownChannels is every channel a notice may name. A channel outside this
// list can never deliver, so accepting one would be a silent no-op.
var prKnownChannels = []string{
	config.NotifyChannelNtfy,
	config.NotifyChannelSlack,
	config.NotifyChannelDiscord,
	config.NotifyChannelPush,
	config.NotifyChannelEmailDigest,
}

// prKnownStages is every PR stage an operator may filter on, as the bare slug
// the prnotice audience compares (plus "stalled", the health value the stage
// pass emits). It is derived from the one stage table rather than written
// out, so a renamed stage stays valid here.
var prKnownStages = func() []string {
	out := []string{prnotice.StalledStage}
	for _, def := range stagelabels.Table {
		if def.PR && def.Slug != "" {
			out = append(out, def.Slug)
		}
	}
	return out
}()

// prKnownAuthorKinds is the canonical author-kind vocabulary the audience
// compares. Older surfaces spell "human" for a person; both are accepted and
// stored canonically.
var prKnownAuthorKinds = []string{"person", "clanker", "hive"}

// PRNotificationService validates and applies the PR notification settings.
// A nil store means the durable notice store is not available in this
// process, so the preference and follow routes answer 503 instead of
// pretending a write landed.
type PRNotificationService struct {
	cfg   *config.Config
	store *prnotice.Store
}

func newPRNotificationService(cfg *config.Config, store *prnotice.Store) *PRNotificationService {
	return &PRNotificationService{cfg: cfg, store: store}
}

func (s *PRNotificationService) available() bool { return s != nil && s.store != nil }

// prNotificationService builds the service over the live config and the
// process-wide notice store the delivery engine owns, so a dashboard write is
// visible to the next flush without a reload.
func (s *Server) prNotificationService() *PRNotificationService {
	var store *prnotice.Store
	if s != nil && s.deps != nil && s.deps.PRNoticeStore != nil {
		store = s.deps.PRNoticeStore()
	}
	var cfg *config.Config
	if s != nil && s.deps != nil {
		cfg = s.deps.Config
	}
	return newPRNotificationService(cfg, store)
}

// --- owner hive-wide settings (notifications.pr_events) --------------------

// prEventsBody is the PUT /api/notifications/pr-events body. Every field is a
// pointer so an absent key means "leave it unchanged"; the dashboard panel
// and the admin MCP both send only what they edit.
type prEventsBody struct {
	Enabled             *bool     `json:"enabled"`
	SettleWindowSeconds *int      `json:"settleWindowSeconds"`
	BurstThreshold      *int      `json:"burstThreshold"`
	BurstPeriodSeconds  *int      `json:"burstPeriodSeconds"`
	AllowedChannels     *[]string `json:"allowedChannels"`
}

// PREventsPayload renders notifications.pr_events for the owner. Durations
// are seconds because every dashboard and MCP client reads JSON.
func (s *PRNotificationService) PREventsPayload() map[string]any {
	pe := config.PREventsConfig{}
	if s != nil && s.cfg != nil {
		pe = s.cfg.Notifications.PREvents
	}
	return map[string]any{
		"enabled":             pe.Enabled,
		"settleWindowSeconds": int(pe.EffectiveSettleWindow() / time.Second),
		"burstThreshold":      pe.EffectiveBurstThreshold(),
		"burstPeriodSeconds":  int(pe.EffectiveBurstPeriod() / time.Second),
		"allowedChannels":     append([]string{}, pe.AllowedChannels...),
		"knownChannels":       append([]string{}, prKnownChannels...),
	}
}

// ApplyPREvents validates the body against a copy of the current settings and
// commits it only when the whole body is valid, so a rejected save never
// leaves a half-applied section behind. Callers persist and re-sync the
// managed hooks after it returns nil.
func (s *PRNotificationService) ApplyPREvents(body prEventsBody) error {
	if s == nil || s.cfg == nil {
		return errors.New("config unavailable")
	}
	next := s.cfg.Notifications.PREvents
	if body.Enabled != nil {
		next.Enabled = *body.Enabled
	}
	if body.SettleWindowSeconds != nil {
		v := *body.SettleWindowSeconds
		if v < prEventsMinDisabled || v > prEventsMaxSettleSeconds {
			return fmt.Errorf("settleWindowSeconds must be between %d and %d", prEventsMinDisabled, prEventsMaxSettleSeconds)
		}
		next.SettleWindow = time.Duration(v) * time.Second
	}
	if body.BurstThreshold != nil {
		v := *body.BurstThreshold
		if v < prEventsMinDisabled || v > prEventsMaxBurstThreshold {
			return fmt.Errorf("burstThreshold must be between %d and %d", prEventsMinDisabled, prEventsMaxBurstThreshold)
		}
		next.BurstThreshold = v
	}
	if body.BurstPeriodSeconds != nil {
		v := *body.BurstPeriodSeconds
		if v < prEventsMinDisabled || v > prEventsMaxBurstPeriodSeconds {
			return fmt.Errorf("burstPeriodSeconds must be between %d and %d", prEventsMinDisabled, prEventsMaxBurstPeriodSeconds)
		}
		next.BurstPeriod = time.Duration(v) * time.Second
	}
	if body.AllowedChannels != nil {
		channels, err := s.normalizeAllowedChannels(*body.AllowedChannels)
		if err != nil {
			return err
		}
		next.AllowedChannels = channels
	}
	s.cfg.Notifications.PREvents = next
	return nil
}

// normalizeAllowedChannels validates an owner's allowed_channels list. Empty
// means "every configured channel", which is the config's own meaning.
func (s *PRNotificationService) normalizeAllowedChannels(in []string) ([]string, error) {
	allowed := map[string]bool{}
	for _, ch := range prKnownChannels {
		allowed[ch] = true
	}
	seen := map[string]bool{}
	out := []string{}
	for _, raw := range in {
		ch := strings.ToLower(strings.TrimSpace(raw))
		if ch == "" {
			continue
		}
		if !allowed[ch] {
			return nil, fmt.Errorf("unknown channel %q (valid: %s)", raw, strings.Join(prKnownChannels, ", "))
		}
		if seen[ch] {
			continue
		}
		seen[ch] = true
		out = append(out, ch)
	}
	sort.Strings(out)
	return out, nil
}

// --- per-operator preferences ---------------------------------------------

// prChannelBody names one destination. Kind must be a known channel and, at
// save time, one the owner's allowed_channels permits.
type prChannelBody struct {
	Kind string `json:"kind"`
	Name string `json:"name,omitempty"`
}

// prEventPrefBody is one event's settings as the operator sees them.
type prEventPrefBody struct {
	Enabled     *bool           `json:"enabled"`
	Channels    []prChannelBody `json:"channels"`
	Repos       []string        `json:"repos"`
	Stages      []string        `json:"stages"`
	Authors     []string        `json:"authors"`
	AuthorKinds []string        `json:"authorKinds"`
	Digest      *bool           `json:"digest"`
}

// prPrefsBody is the PUT /api/notifications/pr-prefs body. The user is never
// part of it: it comes from the authenticated request, so a body cannot
// address somebody else's preferences.
type prPrefsBody struct {
	Events map[string]*prEventPrefBody `json:"events"`
}

// PrefsPayload renders one operator's preferences. Every event is present so
// a client does not have to know the vocabulary, and the watches ride along
// because they are stored on the same record.
func (s *PRNotificationService) PrefsPayload(user string) (map[string]any, error) {
	if !s.available() {
		return nil, errPRNotificationStoreUnavailable
	}
	prefs, _ := s.store.Prefs(user)
	events := map[string]any{}
	for _, name := range prnotice.AllEvents {
		events[name] = prEventPrefPayload(prefs.Events[name])
	}
	return map[string]any{
		"user":    strings.TrimSpace(user),
		"events":  events,
		"watches": append([]string{}, prefs.Watches...),
		// options is the vocabulary this hive accepts, so a non-owner panel
		// can offer exactly the channels allowed_channels permits without
		// needing the owner-only pr-events read.
		"options": map[string]any{
			"events":          append([]string{}, prnotice.AllEvents...),
			"channels":        append([]string{}, prKnownChannels...),
			"allowedChannels": prAllowedChannelList(s.cfg),
			"stages":          append([]string{}, prKnownStages...),
			"authorKinds":     append([]string{}, prKnownAuthorKinds...),
			"repos":           s.knownRepos(),
		},
	}, nil
}

// prAllowedChannelList is the sorted channel list allowed_channels permits.
func prAllowedChannelList(cfg *config.Config) []string {
	set := prAllowedChannelSet(cfg)
	out := make([]string, 0, len(set))
	for ch := range set {
		out = append(out, ch)
	}
	sort.Strings(out)
	return out
}

// knownRepos renders the monitored repositories as canonical owner/repo.
func (s *PRNotificationService) knownRepos() []string {
	if s == nil || s.cfg == nil {
		return []string{}
	}
	org := strings.TrimSpace(s.cfg.Project.Org)
	out := make([]string, 0, len(s.cfg.Project.Repos))
	for _, r := range s.cfg.Project.Repos {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		if org != "" && !strings.Contains(r, "/") {
			r = org + "/" + r
		}
		out = append(out, r)
	}
	sort.Strings(out)
	return out
}

func prEventPrefPayload(p *prnotice.EventPref) map[string]any {
	out := map[string]any{
		"enabled":     false,
		"channels":    []any{},
		"repos":       []string{},
		"stages":      []string{},
		"authors":     []string{},
		"authorKinds": []string{},
		"digest":      false,
	}
	if p == nil {
		return out
	}
	channels := make([]map[string]string, 0, len(p.Channels))
	for _, c := range p.Channels {
		channels = append(channels, map[string]string{"kind": c.Kind, "name": c.Name})
	}
	out["enabled"] = p.Enabled
	out["channels"] = channels
	out["repos"] = append([]string{}, p.Repos...)
	out["stages"] = append([]string{}, p.Stages...)
	out["authors"] = append([]string{}, p.Authors...)
	out["authorKinds"] = append([]string{}, p.AuthorKinds...)
	out["digest"] = p.Digest
	return out
}

// SetPrefs validates and stores one operator's preferences. Watches are
// preserved by the store when the body does not carry them.
func (s *PRNotificationService) SetPrefs(user string, body prPrefsBody) error {
	if !s.available() {
		return errPRNotificationStoreUnavailable
	}
	user = strings.TrimSpace(user)
	if user == "" {
		return errors.New("no user identity on the request")
	}
	if body.Events == nil {
		return errors.New("events is required")
	}
	prefs := prnotice.UserPrefs{User: user, Events: map[string]*prnotice.EventPref{}}
	for name, in := range body.Events {
		name = strings.TrimSpace(name)
		if !prIsKnownEvent(name) {
			return fmt.Errorf("unknown event %q (valid: %s)", name, strings.Join(prnotice.AllEvents, ", "))
		}
		pref, err := s.normalizeEventPref(in)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		prefs.Events[name] = pref
	}
	return s.store.SetPrefs(prefs)
}

func (s *PRNotificationService) normalizeEventPref(in *prEventPrefBody) (*prnotice.EventPref, error) {
	out := &prnotice.EventPref{}
	if in == nil {
		return out, nil
	}
	if in.Enabled != nil {
		out.Enabled = *in.Enabled
	}
	if in.Digest != nil {
		out.Digest = *in.Digest
	}
	channels, err := s.normalizeChannels(in.Channels)
	if err != nil {
		return nil, err
	}
	out.Channels = channels
	repos, err := s.normalizeFilterRepos(in.Repos)
	if err != nil {
		return nil, err
	}
	out.Repos = repos
	stages, err := s.normalizeStages(in.Stages)
	if err != nil {
		return nil, err
	}
	out.Stages = stages
	authors := make([]string, 0, len(in.Authors))
	for _, a := range in.Authors {
		a = strings.TrimSpace(a)
		if a != "" {
			authors = append(authors, a)
		}
	}
	out.Authors = authors
	kinds, err := normalizeAuthorKinds(in.AuthorKinds)
	if err != nil {
		return nil, err
	}
	out.AuthorKinds = kinds
	return out, nil
}

// normalizeChannels validates each destination against the known channels and
// the owner's allowed_channels. Empty allowed_channels means every channel.
func (s *PRNotificationService) normalizeChannels(in []prChannelBody) ([]prnotice.ChannelRef, error) {
	allowed := prAllowedChannelSet(s.cfg)
	seen := map[string]bool{}
	out := make([]prnotice.ChannelRef, 0, len(in))
	for _, raw := range in {
		kind := strings.ToLower(strings.TrimSpace(raw.Kind))
		if kind == "" {
			return nil, errors.New("channel kind is required")
		}
		if !prKnownChannel(kind) {
			return nil, fmt.Errorf("unknown channel %q (valid: %s)", raw.Kind, strings.Join(prKnownChannels, ", "))
		}
		if !allowed[kind] {
			return nil, fmt.Errorf("channel %q is not allowed by this hive's notifications.pr_events.allowed_channels", raw.Kind)
		}
		ref := prnotice.ChannelRef{Kind: kind, Name: strings.TrimSpace(raw.Name)}
		if seen[ref.Key()] {
			continue
		}
		seen[ref.Key()] = true
		out = append(out, ref)
	}
	return out, nil
}

// prAllowedChannelSet resolves the owner's allowed_channels. An empty list
// means every known channel, matching the config accessor's own meaning.
func prAllowedChannelSet(cfg *config.Config) map[string]bool {
	allowed := map[string]bool{}
	var configured []string
	if cfg != nil {
		configured = cfg.Notifications.PREvents.AllowedChannels
	}
	if len(configured) == 0 {
		for _, ch := range prKnownChannels {
			allowed[ch] = true
		}
		return allowed
	}
	for _, ch := range configured {
		allowed[strings.ToLower(strings.TrimSpace(ch))] = true
	}
	return allowed
}

func prKnownChannel(kind string) bool {
	for _, ch := range prKnownChannels {
		if ch == kind {
			return true
		}
	}
	return false
}

// normalizeFilterRepos resolves each filter repository to the canonical
// owner/repo the audience compares a notice's Repo against. A bare name is
// qualified with project.org.
func (s *PRNotificationService) normalizeFilterRepos(in []string) ([]string, error) {
	seen := map[string]bool{}
	out := []string{}
	for _, raw := range in {
		repo, err := s.normalizeRepo(raw)
		if err != nil {
			return nil, err
		}
		if seen[repo] {
			continue
		}
		seen[repo] = true
		out = append(out, repo)
	}
	return out, nil
}

// normalizeStages validates each stage filter and stores the bare slug the
// audience compares: "085-needs-decision" and "needs-decision" are the same
// stage, and so are stored identically.
func (s *PRNotificationService) normalizeStages(in []string) ([]string, error) {
	seen := map[string]bool{}
	out := []string{}
	for _, raw := range in {
		slug := prStageSlug(raw)
		if slug == "" {
			continue
		}
		if !prKnownStage(slug) {
			return nil, fmt.Errorf("unknown stage %q (valid: %s)", raw, strings.Join(prKnownStages, ", "))
		}
		if seen[slug] {
			continue
		}
		seen[slug] = true
		out = append(out, slug)
	}
	return out, nil
}

// prStageSlug drops an optional "stage/" prefix and the numeric stage number,
// mirroring the prnotice audience so validation and matching agree.
func prStageSlug(stage string) string {
	s := strings.ToLower(strings.TrimSpace(stage))
	s = strings.TrimPrefix(s, "stage/")
	if i := strings.Index(s, "-"); i > 0 && i <= 4 && prAllDigits(s[:i]) {
		s = s[i+1:]
	}
	return s
}

func prAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func prKnownStage(slug string) bool {
	for _, known := range prKnownStages {
		if known == slug {
			return true
		}
	}
	return false
}

func prIsKnownEvent(name string) bool {
	for _, ev := range prnotice.AllEvents {
		if ev == name {
			return true
		}
	}
	return false
}

// normalizeAuthorKinds canonicalises the author-kind filter. An empty field
// is no constraint, exactly as the audience reads it.
func normalizeAuthorKinds(in []string) ([]string, error) {
	seen := map[string]bool{}
	out := []string{}
	for _, raw := range in {
		kind := prCanonicalAuthorKind(raw)
		if kind == "" {
			continue
		}
		if !prKnownAuthorKind(kind) {
			return nil, fmt.Errorf("unknown authorKind %q (valid: %s)", raw, strings.Join(prKnownAuthorKinds, ", "))
		}
		if seen[kind] {
			continue
		}
		seen[kind] = true
		out = append(out, kind)
	}
	return out, nil
}

func prCanonicalAuthorKind(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "", "any":
		return ""
	case "person", "human":
		return "person"
	case "clanker", "contributor-clanker", "agent":
		return "clanker"
	case "hive":
		return "hive"
	default:
		return strings.ToLower(strings.TrimSpace(kind))
	}
}

func prKnownAuthorKind(kind string) bool {
	for _, known := range prKnownAuthorKinds {
		if known == kind {
			return true
		}
	}
	return false
}

// --- per-operator follows (watches) ---------------------------------------

// prFollowBody is the POST /api/pr-follow body. Either name the PR as
// repo+number, or pass the canonical "repo#number" key; both reach the same
// store key.
type prFollowBody struct {
	Repo     string `json:"repo"`
	Number   int    `json:"number"`
	Watching *bool  `json:"watching"`
	// PR is the canonical "repo#number" form, accepted so a client that
	// already holds a tracker key does not have to split it.
	PR string `json:"pr"`
}

var errPRNotificationStoreUnavailable = errors.New("PR notification store is unavailable")

// WatchesPayload renders the caller's follows.
func (s *PRNotificationService) WatchesPayload(user string) (map[string]any, error) {
	if !s.available() {
		return nil, errPRNotificationStoreUnavailable
	}
	return map[string]any{
		"user":    strings.TrimSpace(user),
		"watches": append([]string{}, s.store.Watches(user)...),
	}, nil
}

// FollowNormalized is what the POST /api/pr-follow handler records: the
// canonical key, the resolved repository and number, and the resulting state.
type FollowResult struct {
	PR       string
	Repo     string
	Number   int
	Watching bool
}

// SetFollow validates the body and applies the watch or unwatch for one
// operator. It never touches another operator's record.
func (s *PRNotificationService) SetFollow(user string, body prFollowBody) (FollowResult, error) {
	if !s.available() {
		return FollowResult{}, errPRNotificationStoreUnavailable
	}
	user = strings.TrimSpace(user)
	if user == "" {
		return FollowResult{}, errors.New("no user identity on the request")
	}
	if body.Watching == nil {
		return FollowResult{}, errors.New("watching is required")
	}
	repo, number, err := s.resolveFollowTarget(body)
	if err != nil {
		return FollowResult{}, err
	}
	pr := prnotice.PRKey(repo, number)
	if *body.Watching {
		err = s.store.Watch(user, pr)
	} else {
		err = s.store.Unwatch(user, pr)
	}
	if err != nil {
		return FollowResult{}, err
	}
	return FollowResult{PR: pr, Repo: repo, Number: number, Watching: *body.Watching}, nil
}

func (s *PRNotificationService) resolveFollowTarget(body prFollowBody) (string, int, error) {
	repoRaw, number := body.Repo, body.Number
	if raw := strings.TrimSpace(body.PR); raw != "" {
		hash := strings.LastIndex(raw, "#")
		if hash <= 0 || hash == len(raw)-1 {
			return "", 0, fmt.Errorf("pr %q is not repo#number", raw)
		}
		repoRaw = raw[:hash]
		n, err := strconv.Atoi(raw[hash+1:])
		if err != nil || n <= 0 {
			return "", 0, fmt.Errorf("pr %q does not name a PR number", raw)
		}
		number = n
	}
	if number <= 0 {
		return "", 0, errors.New("number must be a positive PR number")
	}
	repo, err := s.normalizeRepo(repoRaw)
	if err != nil {
		return "", 0, err
	}
	return repo, number, nil
}

// normalizeRepo validates a repository filter or follow target and returns
// the canonical owner/repo lower-cased form.
func (s *PRNotificationService) normalizeRepo(raw string) (string, error) {
	repo := strings.ToLower(strings.TrimSpace(raw))
	if repo == "" {
		return "", errors.New("repo is required")
	}
	org := ""
	if s != nil && s.cfg != nil {
		org = strings.ToLower(strings.TrimSpace(s.cfg.Project.Org))
	}
	full := repo
	if !strings.Contains(repo, "/") {
		if org == "" {
			return "", fmt.Errorf("repo %q must be owner/repo (this hive has no project.org to qualify it)", raw)
		}
		full = org + "/" + repo
	}
	if !s.knownRepo(full) {
		return "", fmt.Errorf("unknown repo %q (watching: %s)", raw, s.knownRepoList())
	}
	return full, nil
}

func (s *PRNotificationService) knownRepo(full string) bool {
	if s == nil || s.cfg == nil {
		return false
	}
	org := strings.ToLower(strings.TrimSpace(s.cfg.Project.Org))
	for _, r := range s.cfg.Project.Repos {
		r = strings.ToLower(strings.TrimSpace(r))
		if r == "" {
			continue
		}
		if r == full {
			return true
		}
		if !strings.Contains(r, "/") && org != "" && org+"/"+r == full {
			return true
		}
	}
	return false
}

func (s *PRNotificationService) knownRepoList() string {
	if s == nil || s.cfg == nil || len(s.cfg.Project.Repos) == 0 {
		return "no repositories configured"
	}
	org := strings.TrimSpace(s.cfg.Project.Org)
	out := make([]string, 0, len(s.cfg.Project.Repos))
	for _, r := range s.cfg.Project.Repos {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		if org != "" && !strings.Contains(r, "/") {
			r = org + "/" + r
		}
		out = append(out, r)
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}
