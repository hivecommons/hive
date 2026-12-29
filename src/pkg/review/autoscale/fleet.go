package autoscale

import (
	"fmt"
	"time"
)

// Fleet decides how many of one contributor's scanner workers should review
// (hivecommons/hive#27875). It holds no clock and reads nothing itself: the
// caller observes the hive and asks. Not safe for concurrent use.
type Fleet struct {
	target               int
	upStreak, downStreak int
	lastCheck            time.Time
	lastChange           time.Time
	lastWasDown          bool
	last                 FleetDecision
}

// FleetBand is the operator's settings for one decision.
type FleetBand struct {
	TargetBacklog   int           // pull requests that may wait per free reviewer
	ScaleUpCycles   int           // cycles more reviewers must be wanted
	ScaleDownCycles int           // cycles fewer must be wanted
	Cooldown        time.Duration // before a decrease, and before reversing one
	CheckEvery      time.Duration // length of one cycle
	MinScanners     int           // workers never asked to review
	MaxSharePercent int           // largest share of the scanner workers
}

// FleetObservation is what the hive sees for one contributor now.
type FleetObservation struct {
	Now time.Time
	// Waiting is the pull requests this contributor could review that nobody
	// is reviewing.
	Waiting int
	// IdleReviewers is the contributor's own reviewer workers with nothing
	// in hand.
	IdleReviewers int
	// Scanners is the contributor's live scanner workers, lent ones included.
	Scanners int
	// Reviewing is the lent scanner workers holding a review now.
	Reviewing int
	// Room is how many more reviewers the contributor's grant allows beside
	// its own; negative means no limit.
	Room int
	// HiveRoom is how many more reviews the hive may run at once beside the
	// ones its own reviewers and the ClankeR reviewers are running.
	HiveRoom int
}

// FleetDecision is the last change of the target, or why there was none.
type FleetDecision struct {
	At     time.Time `json:"at"`
	From   int       `json:"from"`
	To     int       `json:"to"`
	Reason string    `json:"reason"`
}

// Target is how many scanner workers should review now.
func (f *Fleet) Target() int { return f.target }

// LastDecision is the most recent decision and its reason.
func (f *Fleet) LastDecision() FleetDecision { return f.last }

// Due reports whether a cycle has passed, so the caller can skip building an
// observation Observe would not count.
func (f *Fleet) Due(now time.Time, band FleetBand) bool {
	return f.lastCheck.IsZero() || now.Sub(f.lastCheck) >= band.CheckEvery
}

// Observe folds one cycle in and returns the target.
func (f *Fleet) Observe(band FleetBand, obs FleetObservation) int {
	f.lastCheck = obs.Now
	want := obs.Reviewing
	if perReviewer := max(1, band.TargetBacklog); obs.Waiting > 0 {
		needed := (obs.Waiting + perReviewer - 1) / perReviewer
		want += max(0, needed-obs.IdleReviewers)
	}
	limit, limitName := fleetLimit(band, obs)
	held := ""
	if want > limit {
		held = fmt.Sprintf("; %d wanted, held at %d by %s", want, limit, limitName)
		want = limit
	}
	seen := fmt.Sprintf("%d waiting, %d reviewers idle, %d scanners%s", obs.Waiting, obs.IdleReviewers, obs.Scanners, held)

	cooling := !f.lastChange.IsZero() && obs.Now.Sub(f.lastChange) < band.Cooldown
	switch {
	case want > f.target:
		f.upStreak, f.downStreak = f.upStreak+1, 0
		switch {
		case f.upStreak < max(1, band.ScaleUpCycles):
			f.hold(obs.Now, fmt.Sprintf("more reviewers wanted for %d of %d cycles: %s", f.upStreak, band.ScaleUpCycles, seen))
		case cooling && f.lastWasDown:
			f.hold(obs.Now, "cooldown after a decrease: "+seen)
		default:
			f.set(obs.Now, want, seen)
		}
	case want < f.target:
		f.upStreak, f.downStreak = 0, f.downStreak+1
		switch {
		case f.downStreak < max(1, band.ScaleDownCycles):
			f.hold(obs.Now, fmt.Sprintf("fewer reviewers wanted for %d of %d cycles: %s", f.downStreak, band.ScaleDownCycles, seen))
		case cooling:
			f.hold(obs.Now, "cooldown: "+seen)
		default:
			f.set(obs.Now, want, seen)
		}
	default:
		f.upStreak, f.downStreak = 0, 0
		f.hold(obs.Now, seen)
	}
	return f.target
}

// fleetLimit is the most scanner workers that may review, and which setting
// says so.
func fleetLimit(band FleetBand, obs FleetObservation) (int, string) {
	spare := max(0, obs.Scanners-band.MinScanners)
	limit, name := spare, "min_scanners"
	// A share that rounds to nothing still lends one worker when one is spare,
	// so a small fleet is not left out.
	if share := max(min(1, spare), obs.Scanners*band.MaxSharePercent/100); share < limit {
		limit, name = share, "max_share_percent"
	}
	if obs.Room >= 0 && obs.Room < limit {
		limit, name = obs.Room, "the reviewer grant's max_runners"
	}
	if obs.HiveRoom < limit {
		limit, name = max(0, obs.HiveRoom), "max_concurrent_reviews"
	}
	return limit, name
}

func (f *Fleet) set(now time.Time, to int, reason string) {
	f.last = FleetDecision{At: now, From: f.target, To: to, Reason: reason}
	f.lastWasDown = to < f.target
	f.target, f.lastChange = to, now
	f.upStreak, f.downStreak = 0, 0
}

func (f *Fleet) hold(now time.Time, reason string) {
	f.last = FleetDecision{At: now, From: f.target, To: f.target, Reason: reason}
}
