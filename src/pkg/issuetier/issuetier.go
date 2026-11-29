// Package issuetier is issues.write_for_floor_tier: writing the work items
// the hive files for contributors so the weakest model likely to pick them up
// can do a good job.
//
// It owns the whole feature's text and rules, in one place, so no policy
// template carries its own copy:
//
//   - Guidance is the "write this issue for a <tier> model" block the
//     scheduler appends to ${WRITING_GUIDE} in every filing kick;
//   - MissingParts is the relay's structural check, and MissingNote the
//     short visible line it adds to a new work item that misses a part;
//   - WithMarker records on the issue which tier it was written for;
//   - Resolver picks the tier: standby.WritingTarget over recent contributor
//     runs (T3 when the weakest model seen cannot be determined), clamped
//     only to a standby floor the owner configured on the lane the issue
//     routes to.
//
// Nothing here can refuse, hold or drop an issue: the relay always files it,
// and at most adds a note and a marker. It only changes how issues are
// WRITTEN, never who may take one. The lane floor is read through
// StandbyFloor and never written, and the owner's item-tier list and an
// item's tier are not read at all.
//
// There is no built-in model-name-to-tier table in the hive (modelfamily
// names a vendor, not a tier, and rotation tiers are keyed on agent names),
// so a run's tier comes only from the owner's hub.standby_model_tiers; an
// unmapped run is unknown, and unknown writes for T3.
package issuetier

import (
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/issueshape"
	"github.com/hivecommons/hive/pkg/standby"
)

// Part is one structural part of a work item the relay looks for.
type Part string

const (
	// PartFiles: at least one file reference (a path, or file:line).
	PartFiles Part = "files"
	// PartTests: a tests, acceptance criteria or verification section.
	PartTests Part = "tests"
	// PartOutOfScope: an out-of-scope (non-goals) section.
	PartOutOfScope Part = "out_of_scope"
)

// Label is the short name of a part, for the note, logs and audits.
func (p Part) Label() string {
	switch p {
	case PartFiles:
		return "file references"
	case PartTests:
		return "tests"
	case PartOutOfScope:
		return "out of scope"
	}
	return string(p)
}

// The structural heuristics. They look for shape, not meaning: a path, a
// section label, a phrase. They are deliberately generous; a miss only adds
// a note to the issue, it never stops the issue being filed.
var (
	// A path with a directory and an extension, a bare file with :line, or
	// a backticked file name with an extension.
	fileRefRE = regexp.MustCompile("(?:[A-Za-z0-9_.-]+/)+[A-Za-z0-9_.-]+\\.[A-Za-z0-9]{1,10}\\b" +
		"|\\b[A-Za-z0-9_-][A-Za-z0-9_.-]*\\.[A-Za-z0-9]{1,10}:\\d+" +
		"|`[A-Za-z0-9_.-]+\\.[A-Za-z0-9]{1,10}`")
	// testsKeywords names a tests, acceptance or verification section.
	testsKeywords = `(?:acceptance(?:[ \t]+criteria)?|success[ \t]+criteria|(?:unit|integration|regression|e2e|end-to-end)[ \t]+tests?|tests?[ \t]+to[ \t]+add|tests?|testing|test[ \t]+plan|how[ \t]+to[ \t]+(?:test|verify|check)|verification|validation|done[ \t]+when|definition[ \t]+of[ \t]+done)`
	// sectionNumber is an optional "4." or "4)" before a section name.
	sectionNumber = `(?:\d+[.)][ \t]*)?`
	// A heading, a bold label, or a "Label:" line naming the tests or the
	// acceptance criteria, numbered or not.
	testsRE = regexp.MustCompile(`(?im)^[ \t]*#{1,6}[ \t]*` + sectionNumber + testsKeywords + `\b` +
		`|^[ \t>*+-]*\*\*[ \t]*` + sectionNumber + testsKeywords + `\b` +
		`|^[ \t>*+-]*` + sectionNumber + testsKeywords + `[ \t]*:`)
	outOfScopeRE = regexp.MustCompile(`(?i)\b(?:out[ -]of[ -]scope|not[ \t]+in[ \t]+scope|non-goals?|scope[ \t]+exclusions?)\b`)
)

// MissingParts reports which parts body lacks, in checklist order. Empty
// means nothing is missing.
func MissingParts(body string) []Part {
	var missing []Part
	if !fileRefRE.MatchString(body) {
		missing = append(missing, PartFiles)
	}
	if !testsRE.MatchString(body) {
		missing = append(missing, PartTests)
	}
	if !outOfScopeRE.MatchString(body) {
		missing = append(missing, PartOutOfScope)
	}
	return missing
}

// MissingNote is the short visible line the relay adds to a new work item
// that misses parts, or "" when nothing is missing.
func MissingNote(missing []Part) string {
	if len(missing) == 0 {
		return ""
	}
	labels := make([]string, 0, len(missing))
	for _, p := range missing {
		labels = append(labels, p.Label())
	}
	return "_Missing for a weaker model: " + strings.Join(labels, ", ") + "._"
}

// tierLines scales the fixed checklist to the target tier.
var tierLines = map[standby.Tier]string{
	standby.T1: "For a T1 model: it handles ambiguity and design choices, but it starts with no context. Keep each part short; an outline of the steps is enough.",
	standby.T2: "For a T2 model: settle every design choice the issue can settle, give file:line for every change, and name the exact test command.",
	standby.T3: "For a T3 model: it does what the text says and nothing more. Make every step mechanical, quote the code to change where that helps, give the exact command and the result to expect, and leave no decision open. If the work still needs a design decision, settle it in the issue.",
}

// tierOrT3 reads an unknown tier as T3, the weakest and most explicit:
// writing more explicitly than a strong model needs costs a few tokens.
func tierOrT3(t standby.Tier) standby.Tier {
	if !t.Known() {
		return standby.T3
	}
	return t
}

// Guidance is the block the filing kicks carry when the switch is on. It
// names the tier and the fixed checklist, scaled to that tier.
func Guidance(tier standby.Tier) string {
	tier = tierOrT3(tier)
	t := tier.String()
	var b strings.Builder
	fmt.Fprintf(&b, "WRITE EACH ISSUE FOR A %s MODEL (issues.write_for_floor_tier is on). ", t)
	fmt.Fprintf(&b, "The weakest model likely to pick up the work items you file for contributors is %s. ", t)
	fmt.Fprintf(&b, "Write every work item you file (with gh issue create or hive-open-issue; both go through the hive's issue relay) so a %s model can finish it from the issue alone, using this checklist:\n", t)
	b.WriteString("1. Files: the exact files, with file:line for each place to change.\n")
	b.WriteString("2. Behaviour: the current behaviour and the wanted behaviour.\n")
	b.WriteString("3. Steps: numbered steps, in the order to do them.\n")
	b.WriteString("4. Tests: the tests to add or change, and how to run or check them.\n")
	b.WriteString("5. Out of scope: what this issue does not cover.\n")
	b.WriteString("6. One task per issue: one coherent change per issue, and never one change split into several issues. When the work is several independent tasks, file each as its own issue. Pass --parent only when a parent issue already exists; a new parent issue you file to group them must carry the hive/tracking label.\n")
	b.WriteString(tierLines[tier] + "\n")
	b.WriteString("The relay always files the issue. When a work item has no file references, no Tests or Acceptance criteria section or no Out of scope section, it adds a short note naming what is missing for a weaker model.\n")
	return b.String()
}

// The tier marker: which tier an issue was written for, and the lane it
// routes to, so PR outcomes by model can later be compared with it.
var (
	markerRE    = regexp.MustCompile(`<!--\s*hive:written-for-tier\s+tier=(T[123])(?:\s+lane=([a-z0-9_.-]*))?\s*-->`)
	laneCleanRE = regexp.MustCompile(`[^a-z0-9_.-]+`)
)

// Marker renders the tier marker.
func Marker(tier standby.Tier, lane string) string {
	lane = laneCleanRE.ReplaceAllString(strings.ToLower(strings.TrimSpace(lane)), "")
	if lane == "" {
		return fmt.Sprintf("<!-- hive:written-for-tier tier=%s -->", tierOrT3(tier))
	}
	return fmt.Sprintf("<!-- hive:written-for-tier tier=%s lane=%s -->", tierOrT3(tier), lane)
}

// WithMarker appends the tier marker to body, replacing one already there.
func WithMarker(body string, tier standby.Tier, lane string) string {
	body = strings.TrimRight(markerRE.ReplaceAllString(body, ""), "\n")
	if strings.TrimSpace(body) == "" {
		return Marker(tier, lane)
	}
	return body + "\n\n" + Marker(tier, lane)
}

// ParseMarker reads the tier marker back from an issue body.
func ParseMarker(body string) (tier standby.Tier, lane string, ok bool) {
	m := markerRE.FindStringSubmatch(body)
	if m == nil {
		return standby.TierUnknown, "", false
	}
	return standby.NormalizeTier(m[1]), m[2], true
}

// Target is the tier to write one issue for, and the lane the issue routes
// to (whose configured floor, if any, clamped it).
type Target struct {
	Tier standby.Tier
	Lane string
}

// Options wires a Resolver. Every field is optional.
type Options struct {
	// Config returns the live config: the switch and the lane floors.
	Config func() *config.Config
	// Lane returns the lane an issue with this title and these labels routes
	// to. Nil uses the title's filer tag, which is the classifier's first
	// routing rule for an agent-filed issue.
	Lane func(title string, labels []string) string
	// Floor returns a lane's configured floor, or TierUnknown for none. Nil
	// is LaneFloor.
	Floor func(cfg *config.Config, lane string) standby.Tier
	// Observations returns recent contributor runs with their tiers, and
	// whether the source was ready. Nil, or no runs, means no contributor
	// data, so the target is T3 (or a configured T2 lane floor). A source
	// that is not ready yet is asked again next time instead of cached.
	Observations func() ([]standby.TierObservation, bool)
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// Window is how far back a run counts; zero is
	// standby.DefaultWritingWindow.
	Window time.Duration
	// CacheTTL is how long Observations is cached; zero is five minutes.
	CacheTTL time.Duration
}

// Resolver answers "which tier should this issue be written for". The zero
// value and a nil Resolver are off.
type Resolver struct {
	opts     Options
	mu       sync.Mutex
	cached   []standby.TierObservation
	cachedAt time.Time
	loaded   bool
}

// New returns a Resolver over opts.
func New(opts Options) *Resolver {
	if opts.CacheTTL <= 0 {
		opts.CacheTTL = 5 * time.Minute
	}
	return &Resolver{opts: opts}
}

func (r *Resolver) config() *config.Config {
	if r == nil || r.opts.Config == nil {
		return nil
	}
	return r.opts.Config()
}

func (r *Resolver) now() time.Time {
	if r != nil && r.opts.Now != nil {
		return r.opts.Now()
	}
	return time.Now()
}

// Enabled reports whether issues.write_for_floor_tier is on.
func (r *Resolver) Enabled() bool {
	cfg := r.config()
	return cfg != nil && cfg.Issues.WriteForFloorTierEnabled()
}

// LaneFloor is the default Floor: the standby floor the owner configured on
// the lane, read and never written, or TierUnknown when the lane has none,
// which clamps nothing.
//
// Only a floor the owner wrote counts. A lane with no standby block has no
// floor. Inside a block, an unwritten floor resolves to the standby default
// T1, and once the config is saved that default is written back to
// hive.yaml, so a T1 floor cannot be told apart from the default after the
// defaults pass. T1 is therefore never treated as a configured floor here:
// skipping it can only make the hive write more explicitly than the lane
// needs, which is the safe side. T2 and T3 can only come from hive.yaml, so
// they clamp.
func LaneFloor(cfg *config.Config, lane string) standby.Tier {
	if cfg == nil {
		return standby.TierUnknown
	}
	agent, ok := cfg.Agents[strings.TrimSpace(lane)]
	if !ok || agent.Standby == nil {
		return standby.TierUnknown
	}
	switch floor := standby.NormalizeTier(agent.Standby.StandbyFloor()); floor {
	case standby.T2, standby.T3:
		return floor
	}
	return standby.TierUnknown
}

func (r *Resolver) observations() []standby.TierObservation {
	if r == nil || r.opts.Observations == nil {
		return nil
	}
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.loaded && now.Sub(r.cachedAt) < r.opts.CacheTTL {
		return r.cached
	}
	obs, ready := r.opts.Observations()
	if !ready {
		return nil
	}
	r.cached = obs
	r.cachedAt = now
	r.loaded = true
	return r.cached
}

// TargetFor returns the tier to write an issue with this title and these
// labels for.
func (r *Resolver) TargetFor(title string, labels []string) Target {
	cfg := r.config()
	lane := ""
	if r != nil && r.opts.Lane != nil {
		lane = r.opts.Lane(title, labels)
	} else {
		lane = issueshape.AgentPrefix(title)
	}
	floorFn := LaneFloor
	if r != nil && r.opts.Floor != nil {
		floorFn = r.opts.Floor
	}
	window := standby.DefaultWritingWindow
	if r != nil && r.opts.Window > 0 {
		window = r.opts.Window
	}
	tier := standby.WritingTarget(r.observations(), floorFn(cfg, lane), r.now(), window)
	return Target{Tier: tier, Lane: lane}
}
