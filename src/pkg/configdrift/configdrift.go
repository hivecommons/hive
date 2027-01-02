// Package configdrift detects a live hive setting that diverges from the
// persisted configuration files: the reconcile the 2027-01-02 reviewer
// autoscale incident asked for (hivecommons/hive#29523, section 3), where the
// lane ran at max=1 all day while every persisted layer said max=5 — the
// dashboard overlay had stripped the key at some past write, and nothing
// compared what ran against what the files said.
//
// This package is a pure evaluator plus a small process-wide snapshot, the
// same shape as pkg/checkdrift (branch-protection drift). It never repairs
// anything: a finding names the field, the live value, the persisted value
// and the layer that carries it, and the operator decides. Reading the layer
// files lives in pkg/config (LoadIntendedForReconcile); the periodic pass
// that records the snapshot lives in cmd/hive's config_drift sweep; the
// dashboard health surface and the Governor board tile read the snapshot.
package configdrift

import (
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// Drift is one live setting whose value differs from what the persisted
// configuration files say a restart would run with.
type Drift struct {
	// Field is the dotted config path, e.g. "review.reviewers.autoscale.max".
	Field string `json:"field"`
	// Live is the running config's value, rendered for display. Empty means
	// the live config does not set the field.
	Live string `json:"live,omitempty"`
	// Persisted is the value the persisted layers resolve to. Empty means no
	// persisted layer carries the field, so a restart would run the default.
	Persisted string `json:"persisted,omitempty"`
	// Layer names the persisted layer that carries the winning value — the
	// file an operator edits to change what a restart runs. Empty when no
	// persisted layer carries the field at all.
	Layer string `json:"layer"`
	// Path is where that layer lives on disk.
	Path string `json:"path,omitempty"`
	// AlsoSetBy lists the other persisted layers that also carry the field,
	// lowest first. What reveals a stale lower layer that looks
	// authoritative and is not.
	AlsoSetBy []string `json:"also_set_by,omitempty"`
}

// Summary renders the finding for a log line or a health row.
func (d Drift) Summary() string {
	live := d.Live
	if live == "" {
		live = "(unset)"
	}
	if d.Layer == "" {
		// No persisted layer carries the key, so Persisted is empty too: a
		// restart would run the default wherever the live value came from.
		return d.Field + ": live " + live + ", no persisted layer carries the key, so a restart would run the default"
	}
	return d.Field + ": live " + live + ", persisted " + d.Persisted + " (" + d.Layer + ")"
}

// LayerSource is one persisted configuration layer available for
// attribution, in merge order: lowest first, so the LAST layer that carries a
// field wins — the same overlay-wins rule pkg/config's mergeLayers applies to
// every field outside its three seed-backfill exceptions (none of which is a
// reconciled field).
type LayerSource struct {
	// Name identifies the layer in findings and logs, e.g.
	// "dashboard-overlay". Stable: it is rendered on the Governor board.
	Name string
	// Path is the file the layer was read from.
	Path string
	// Config is the parsed layer. Nil means the layer was absent; a field it
	// leaves unset contributes nothing, exactly as at boot.
	Config *config.Config
}

// probe is one reconciled setting: a dotted path and how to read its
// configured value. The set is deliberately CURATED, like
// config.enumerateFields: it covers the scaling bands /api/status reports
// (reviewerAutoscale, scannerAutoscale) and the fleet replica cap they clamp
// against — the knobs whose silent divergence under- or over-sizes a lane —
// rather than dumping every nested field. Adding a field here is additive.
type probe struct {
	field string
	get   func(*config.Config) string
}

// renderInt renders a configured int; zero means unset and renders empty,
// mirroring the yaml omitempty tags the layers are parsed with.
func renderInt(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}

// renderEnabledBool renders an autoscale band's enabled switch. The field is
// a plain bool, so false and unset are indistinguishable on the wire; only
// "true" counts as set, the same reading config.provenance gives booleans.
func renderEnabledBool(b bool) string {
	if !b {
		return ""
	}
	return "true"
}

var probes = []probe{
	{"review.reviewers.autoscale.enabled", func(c *config.Config) string {
		return renderEnabledBool(c.Review.Reviewers.Autoscale.Enabled)
	}},
	{"review.reviewers.autoscale.min", func(c *config.Config) string {
		return renderInt(c.Review.Reviewers.Autoscale.Min)
	}},
	{"review.reviewers.autoscale.max", func(c *config.Config) string {
		return renderInt(c.Review.Reviewers.Autoscale.Max)
	}},
	{"scanner.autoscale.enabled", func(c *config.Config) string {
		return renderEnabledBool(c.Scanner.Autoscale.Enabled)
	}},
	{"scanner.autoscale.min", func(c *config.Config) string {
		return renderInt(c.Scanner.Autoscale.Min)
	}},
	{"scanner.autoscale.max", func(c *config.Config) string {
		return renderInt(c.Scanner.Autoscale.Max)
	}},
	{"max_agent_replicas", func(c *config.Config) string {
		return renderInt(c.MaxAgentReplicas)
	}},
}

// Fields lists the dotted paths the reconcile compares, in probe order.
func Fields() []string {
	out := make([]string, 0, len(probes))
	for _, p := range probes {
		out = append(out, p.field)
	}
	return out
}

// Evaluate compares the live config against the persisted layers and returns
// one Drift per reconciled field whose live value differs from the value the
// layers resolve to. Both directions count: a live value no layer carries
// (the stripped-key shape — a restart would silently change behaviour) and a
// persisted value the live config never adopted (the hand-edited-file shape).
// An absent layer (nil Config) contributes nothing, exactly as at boot.
//
// The persisted value of a field is the value carried by the LAST layer that
// sets it (LayerSource order is lowest first); when no layer sets it, the
// persisted value is unset and the finding says a restart would run the
// default. Fields the live config and every layer leave unset produce
// nothing.
func Evaluate(live *config.Config, layers []LayerSource) []Drift {
	var out []Drift
	for _, p := range probes {
		liveValue := ""
		if live != nil {
			liveValue = p.get(live)
		}
		persisted := ""
		winner := -1
		var also []string
		for i, l := range layers {
			if l.Config == nil {
				continue
			}
			if v := p.get(l.Config); v != "" {
				persisted = v
				winner = i
			}
		}
		// AlsoSetBy names every layer that carries the field except the
		// winner, lowest first.
		for i, l := range layers {
			if l.Config == nil || i == winner {
				continue
			}
			if p.get(l.Config) != "" {
				also = append(also, l.Name)
			}
		}
		if liveValue == persisted {
			continue
		}
		d := Drift{Field: p.field, Live: liveValue, Persisted: persisted, AlsoSetBy: also}
		if winner >= 0 {
			d.Layer = layers[winner].Name
			d.Path = layers[winner].Path
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Field < out[j].Field })
	return out
}

// Snapshot is the reconcile's last verdict, recorded by the sweep and read by
// the dashboard health surface and the Governor board tile.
type Snapshot struct {
	// At is when the sweep recorded the snapshot (RFC3339).
	At time.Time `json:"at"`
	// Drifts is one row per divergent field, sorted by field.
	Drifts []Drift `json:"drifts"`
	// Unknown is true when the persisted layers could not be read at all.
	// That is "we do not know", never clean: the tile and health rows say so
	// instead of reporting no drift on a hive whose files are unreadable.
	Unknown bool `json:"unknown,omitempty"`
	// Detail explains Unknown.
	Detail string `json:"detail,omitempty"`
}

// HasDrift reports whether the snapshot names at least one divergent field.
func (s Snapshot) HasDrift() bool { return !s.Unknown && len(s.Drifts) > 0 }

// snapshot holds the last recorded verdict; Replace stores a fully-built
// value and Findings only loads it, so an atomic pointer is enough.
var snapshot atomic.Pointer[Snapshot]

// Replace records the sweep's verdict. A zero-value Snapshot (no drift, not
// unknown) clears the surface.
func Replace(s Snapshot) {
	s.Drifts = append([]Drift(nil), s.Drifts...)
	sort.Slice(s.Drifts, func(i, j int) bool { return s.Drifts[i].Field < s.Drifts[j].Field })
	snapshot.Store(&s)
}

// Findings returns the last recorded snapshot. The zero Snapshot (never
// swept, or a hive without the sweep) reports no drift and not unknown, so
// surfaces stay quiet rather than alarming.
func Findings() Snapshot {
	if s := snapshot.Load(); s != nil {
		return *s
	}
	return Snapshot{}
}

// Counts returns how many fields drift and whether the last pass was unknown,
// for log lines and aggregate health.
func Counts() (drift int, unknown bool) {
	s := Findings()
	return len(s.Drifts), s.Unknown
}

// Line renders a one-line summary of the snapshot for logs, or "" when there
// is nothing to say.
func (s Snapshot) Line() string {
	switch {
	case s.Unknown:
		if s.Detail != "" {
			return "config drift unknown: " + s.Detail
		}
		return "config drift unknown: the persisted config could not be read"
	case len(s.Drifts) == 0:
		return ""
	default:
		parts := make([]string, 0, len(s.Drifts))
		for _, d := range s.Drifts {
			parts = append(parts, d.Summary())
		}
		return strings.Join(parts, "; ")
	}
}
