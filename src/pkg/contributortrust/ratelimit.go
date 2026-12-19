package contributortrust

import (
	"sync"
	"time"
)

// Rate-limit defaults for the public contributor MCP endpoint. Operators
// tune them through RateLimits; the zero value of a field means "use the
// default", never "unlimited".
const (
	// DefaultRequestsPerMinute is the per-agent request budget per rolling
	// minute, counted across every tool.
	DefaultRequestsPerMinute = 60

	// DefaultWritesPerMinute is the per-agent budget for mutating tools
	// (every tool except the three reads) per rolling minute.
	DefaultWritesPerMinute = 20

	// DefaultAbuseDenials is the number of denied requests inside
	// DefaultAbuseWindow after which the key is put in a cooldown, so a
	// client hammering a refused endpoint stops costing GitHub calls. Reads
	// and the wind-down tools pass the cooldown (see AllowThroughCooldown).
	DefaultAbuseDenials = 10

	// DefaultAbuseWindow is the window the denial count is taken over.
	DefaultAbuseWindow = 5 * time.Minute

	// DefaultAbuseCooldown is how long an abusive key is refused outright.
	DefaultAbuseCooldown = 15 * time.Minute

	// MaxRateLimit bounds any configured per-minute budget so a typo cannot
	// turn the limiter off.
	MaxRateLimit = 10000
)

// RateLimits configures the limiter. Zero fields take the defaults above.
type RateLimits struct {
	RequestsPerMinute int           `yaml:"requests_per_minute,omitempty" json:"requests_per_minute,omitempty"`
	WritesPerMinute   int           `yaml:"writes_per_minute,omitempty" json:"writes_per_minute,omitempty"`
	AbuseDenials      int           `yaml:"abuse_denials,omitempty" json:"abuse_denials,omitempty"`
	AbuseWindow       time.Duration `yaml:"abuse_window,omitempty" json:"abuse_window,omitempty"`
	AbuseCooldown     time.Duration `yaml:"abuse_cooldown,omitempty" json:"abuse_cooldown,omitempty"`
}

func (l RateLimits) withDefaults() RateLimits {
	l.RequestsPerMinute = clampLimit(l.RequestsPerMinute, DefaultRequestsPerMinute)
	l.WritesPerMinute = clampLimit(l.WritesPerMinute, DefaultWritesPerMinute)
	if l.AbuseDenials <= 0 {
		l.AbuseDenials = DefaultAbuseDenials
	}
	if l.AbuseWindow <= 0 {
		l.AbuseWindow = DefaultAbuseWindow
	}
	if l.AbuseCooldown <= 0 {
		l.AbuseCooldown = DefaultAbuseCooldown
	}
	return l
}

func clampLimit(v, def int) int {
	if v <= 0 {
		return def
	}
	if v > MaxRateLimit {
		return MaxRateLimit
	}
	return v
}

// Limiter is a sliding-window rate limiter keyed by agent identity (or by
// client address for unauthenticated calls), with an abuse cooldown that
// refuses a key outright after too many denials in a short window. Keys
// whose every timestamp has aged out are evicted by Sweep, which Allow
// runs itself once per SweepInterval so a public endpoint's memory is
// bounded by its recent callers, not by every address that ever called.
type Limiter struct {
	limits RateLimits

	mu        sync.Mutex
	reads     map[string][]time.Time
	writes    map[string][]time.Time
	denials   map[string][]time.Time
	cooled    map[string]time.Time
	lastSweep time.Time
}

// SweepInterval is how often Allow evicts idle keys on its own.
const SweepInterval = time.Minute

// NewLimiter returns a limiter with the given limits (zero fields default).
func NewLimiter(limits RateLimits) *Limiter {
	return &Limiter{
		limits:  limits.withDefaults(),
		reads:   map[string][]time.Time{},
		writes:  map[string][]time.Time{},
		denials: map[string][]time.Time{},
		cooled:  map[string]time.Time{},
	}
}

// Limits returns the effective limits after defaults.
func (l *Limiter) Limits() RateLimits { return l.limits }

// Verdict is the limiter's answer for one request.
type Verdict struct {
	// Allowed is false when the request must be refused.
	Allowed bool
	// RetryAfter is how long the caller should wait before trying again;
	// zero when allowed.
	RetryAfter time.Duration
	// Reason explains a refusal: "rate-limited", "write-rate-limited" or
	// "abuse-cooldown".
	Reason string
}

// Allow records one request for key at now and reports whether it may
// proceed. write is true for mutating tools, which count against both the
// request budget and the smaller write budget. A key in an abuse cooldown
// is refused outright.
func (l *Limiter) Allow(key string, write bool, now time.Time) Verdict {
	return l.allow(key, write, false, now)
}

// AllowThroughCooldown is Allow for requests an abuse cooldown must not
// refuse: reads, so a cooled agent can see why it is refused, and the
// wind-down tools release_task and report_blocked, so its claims are handed
// back instead of reaped as strikes. The request still spends the per-minute
// budgets, so a cooled key cannot flood these either.
func (l *Limiter) AllowThroughCooldown(key string, write bool, now time.Time) Verdict {
	return l.allow(key, write, true, now)
}

func (l *Limiter) allow(key string, write, throughCooldown bool, now time.Time) Verdict {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.maybeSweep(now)

	if until, ok := l.cooled[key]; ok {
		switch {
		case !now.Before(until):
			delete(l.cooled, key)
			delete(l.denials, key)
		case !throughCooldown:
			return Verdict{RetryAfter: until.Sub(now), Reason: "abuse-cooldown"}
		}
	}

	minute := now.Add(-time.Minute)
	l.reads[key] = prune(l.reads[key], minute)
	if len(l.reads[key]) >= l.limits.RequestsPerMinute {
		return l.deny(key, now, l.reads[key][0].Add(time.Minute).Sub(now), "rate-limited")
	}
	if write {
		l.writes[key] = prune(l.writes[key], minute)
		if len(l.writes[key]) >= l.limits.WritesPerMinute {
			return l.deny(key, now, l.writes[key][0].Add(time.Minute).Sub(now), "write-rate-limited")
		}
		l.writes[key] = append(l.writes[key], now)
	}
	l.reads[key] = append(l.reads[key], now)
	return Verdict{Allowed: true}
}

// Penalize records a denial that happened outside the limiter (an
// authentication failure, a refused action) so repeated refusals also trip
// the abuse cooldown. It returns the cooldown verdict when the key just
// crossed the abuse threshold, otherwise an allowed verdict.
func (l *Limiter) Penalize(key string, now time.Time) Verdict {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.deny(key, now, 0, "")
}

// deny records the refusal and escalates to a cooldown once the key has too
// many denials in the abuse window. Callers hold l.mu.
func (l *Limiter) deny(key string, now time.Time, retry time.Duration, reason string) Verdict {
	l.denials[key] = append(prune(l.denials[key], now.Add(-l.limits.AbuseWindow)), now)
	if len(l.denials[key]) >= l.limits.AbuseDenials {
		until := now.Add(l.limits.AbuseCooldown)
		l.cooled[key] = until
		return Verdict{RetryAfter: l.limits.AbuseCooldown, Reason: "abuse-cooldown"}
	}
	if reason == "" {
		return Verdict{Allowed: true}
	}
	return Verdict{RetryAfter: retry, Reason: reason}
}

// CooledUntil reports the end of key's abuse cooldown, if one is active.
func (l *Limiter) CooledUntil(key string, now time.Time) (time.Time, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	until, ok := l.cooled[key]
	if !ok || !now.Before(until) {
		return time.Time{}, false
	}
	return until, true
}

// Forget drops every record for key, including an active cooldown. It is
// the operator's reset after a false positive.
func (l *Limiter) Forget(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.reads, key)
	delete(l.writes, key)
	delete(l.denials, key)
	delete(l.cooled, key)
}

// Sweep evicts every key with no request inside the last minute, no denial
// inside the abuse window and no active cooldown, and returns how many keys
// it dropped. Allow calls it once per SweepInterval; an operator may call
// it directly.
func (l *Limiter) Sweep(now time.Time) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.sweep(now)
}

// Keys reports how many distinct keys the limiter currently tracks.
func (l *Limiter) Keys() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.keys()
}

// keys is Keys without the lock. Callers hold l.mu.
func (l *Limiter) keys() int {
	seen := map[string]struct{}{}
	for _, m := range []map[string][]time.Time{l.reads, l.writes, l.denials} {
		for k := range m {
			seen[k] = struct{}{}
		}
	}
	for k := range l.cooled {
		seen[k] = struct{}{}
	}
	return len(seen)
}

func (l *Limiter) maybeSweep(now time.Time) {
	if !l.lastSweep.IsZero() && now.Sub(l.lastSweep) < SweepInterval {
		return
	}
	l.sweep(now)
}

// sweep is Sweep without the lock. Callers hold l.mu.
func (l *Limiter) sweep(now time.Time) int {
	l.lastSweep = now
	before := l.keys()
	minute := now.Add(-time.Minute)
	for _, m := range []map[string][]time.Time{l.reads, l.writes} {
		for k, ts := range m {
			if m[k] = prune(ts, minute); len(m[k]) == 0 {
				delete(m, k)
			}
		}
	}
	for k, until := range l.cooled {
		if !now.Before(until) {
			delete(l.cooled, k)
			delete(l.denials, k)
		}
	}
	abuse := now.Add(-l.limits.AbuseWindow)
	for k, ts := range l.denials {
		if l.denials[k] = prune(ts, abuse); len(l.denials[k]) == 0 {
			delete(l.denials, k)
		}
	}
	return before - l.keys()
}

// prune drops timestamps at or before cutoff. Timestamps are appended in
// order, so the first kept index bounds the rest.
func prune(ts []time.Time, cutoff time.Time) []time.Time {
	i := 0
	for i < len(ts) && !ts[i].After(cutoff) {
		i++
	}
	return ts[i:]
}
