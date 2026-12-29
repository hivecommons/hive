package dashboard

import (
	"maps"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/review/autoscale"
)

// Idle scanner workers review while pull requests wait (hivecommons/hive#27819).
//
// A ClankeR worker's role is fixed when it starts, so a contributor with many
// idle scanners and busy reviewers left pull requests waiting until a person
// changed the counts. A scanner worker whose own lane had nothing for it now
// asks (review_loan=<instance>). When its login has more reviews waiting than
// free reviewers, the answer carries an assignment, and the worker takes one
// turn from the reviewer lane and then reads the scanner lane again.
//
// The assignment grants nothing. The worker claims as a reviewer through the
// same gate, lane admission, verdict grant and max_runners cap as any other
// reviewer, and only heads that lane would offer this login count as demand:
// its own pull requests, repositories outside its grant and heads whose checks
// are running never do.

// fleetLendingRole is the role whose idle workers may review.
const fleetLendingRole = "scanner"

// fleetLentIdleChecks is how many checks a lent worker may neither review nor
// ask before its place goes to another worker: it found scanning work, or it
// is gone.
const fleetLentIdleChecks = 3

// clankerRoleAssignment is the lane answer's request to take one turn of
// another role.
type clankerRoleAssignment struct {
	Role   string `json:"role"`
	Reason string `json:"reason"`
}

// ReviewerFleetRole is one role's demand and serving workers for one login.
type ReviewerFleetRole struct {
	Role string `json:"role"`
	// Demand is the items of the role this login's workers could take that
	// nobody holds.
	Demand int `json:"demand"`
	// Serving is the workers of this login serving the role now.
	Serving int `json:"serving"`
}

// ReviewerFleetStatus is one contributor's row of /api/status.reviewerFleet.
type ReviewerFleetStatus struct {
	Login string              `json:"login"`
	Roles []ReviewerFleetRole `json:"roles"`
	// Target is how many scanner workers should review; Lent is how many
	// were asked to.
	Target       int                     `json:"target"`
	Lent         int                     `json:"lent"`
	LastDecision autoscale.FleetDecision `json:"lastDecision"`
}

// reviewerFleetStore holds one server's allocator state, by lower-case login.
// It is in memory only: after a restart the counts are read again and the
// first cycles rebuild the target.
type reviewerFleetStore struct {
	mu     sync.Mutex
	logins map[string]*reviewerFleetLogin
}

type reviewerFleetLogin struct {
	fleet autoscale.Fleet
	// lent maps a worker instance asked to review to when it last asked.
	lent   map[string]time.Time
	seen   time.Time
	status ReviewerFleetStatus
	// checking is true while one caller reads the hive for this login. The
	// read happens without the store's lock, because /api/status takes that
	// lock and must never wait for a review queue build.
	checking bool
}

var reviewerFleetByServer sync.Map

func (s *Server) reviewerFleetStore() *reviewerFleetStore {
	st, _ := reviewerFleetByServer.LoadOrStore(s, &reviewerFleetStore{logins: map[string]*reviewerFleetLogin{}})
	return st.(*reviewerFleetStore)
}

func reviewerFleetBand(cfg *config.Config) autoscale.FleetBand {
	a, f := cfg.Review.Reviewers.Autoscale, cfg.Review.Reviewers.Fleet
	return autoscale.FleetBand{
		TargetBacklog:   a.EffectiveTargetBacklogPerReviewer(),
		ScaleUpCycles:   a.EffectiveScaleUpCycles(),
		ScaleDownCycles: a.EffectiveScaleDownCycles(),
		Cooldown:        a.EffectiveCooldown(),
		CheckEvery:      f.EffectiveCheckEvery(),
		MinScanners:     f.EffectiveMinScanners(),
		MaxSharePercent: f.EffectiveMaxSharePercent(),
	}
}

// reviewerFleetAssignment decides whether login's idle scanner worker instance
// should take one reviewer turn. scannerDemand is the lane's own offerable count, kept
// for the status. nil means stay on scanning.
func (s *Server) reviewerFleetAssignment(role, login, instance string, scannerDemand int, now time.Time) *clankerRoleAssignment {
	instance = strings.TrimSpace(instance)
	if instance == "" || role != fleetLendingRole || s == nil || s.deps == nil || s.deps.Config == nil {
		return nil
	}
	cfg := s.laneConfig()
	if !cfg.Review.Reviewers.Fleet.On() || resolveClankerLane(cfg, clankerReviewRole).Kind != clankerLaneReviewQueue || !s.mayServeRole(login, clankerReviewRole) {
		return nil
	}
	band := reviewerFleetBand(cfg)
	store := s.reviewerFleetStore()
	store.mu.Lock()
	defer store.mu.Unlock()
	key := strings.ToLower(login)
	st := store.logins[key]
	if st == nil {
		st = &reviewerFleetLogin{lent: map[string]time.Time{}}
		store.logins[key] = st
	}
	st.seen = now
	if !st.checking && st.fleet.Due(now, band) {
		lent := maps.Clone(st.lent)
		st.checking = true
		store.mu.Unlock()
		obs, reviewing, serving, ok := s.observeReviewerFleet(login, lent, now)
		store.mu.Lock()
		st.checking = false
		if !ok {
			return nil
		}
		for held, asked := range st.lent {
			if !reviewing[held] && now.Sub(asked) > fleetLentIdleChecks*band.CheckEvery {
				delete(st.lent, held)
			}
		}
		st.fleet.Observe(band, obs)
		st.status = ReviewerFleetStatus{Login: login, Roles: []ReviewerFleetRole{
			{Role: clankerReviewRole, Demand: obs.Waiting, Serving: serving},
			{Role: fleetLendingRole, Demand: scannerDemand, Serving: obs.Scanners - obs.Reviewing},
		}}
	}
	target := st.fleet.Target()
	_, already := st.lent[instance]
	if already && len(st.lent) > target {
		delete(st.lent, instance)
		already = false
	}
	if !already && len(st.lent) >= target {
		return nil
	}
	st.lent[instance] = now
	return &clankerRoleAssignment{Role: clankerReviewRole, Reason: "reviews are waiting: " + st.fleet.LastDecision().Reason}
}

// mayServeRole asks the ClankeR gate whether login may run role, without the
// refusal audit localClankerGate writes: a contributor who only scans is not
// being refused anything here.
func (s *Server) mayServeRole(login, role string) bool {
	profile := findContributorByVerifiedLogin(login)
	if profile == nil {
		return false
	}
	h := &ContributeWSHub{server: s, logger: s.logger}
	allowed, _ := h.roleClaimAllowedForRunner(&ContributorConnection{profile: profile}, role, true)
	return allowed
}

// observeReviewerFleet reads one login's demand and workers, and says which of
// its lent instances hold a review and how many workers serve reviews. ok is
// false when the review queue cannot be read: no reading is no reason to change
// anything.
func (s *Server) observeReviewerFleet(login string, lent map[string]time.Time, now time.Time) (obs autoscale.FleetObservation, reviewing map[string]bool, serving int, ok bool) {
	waiting, ok := s.reviewsWaitingFor(login)
	if !ok {
		return autoscale.FleetObservation{}, nil, 0, false
	}
	claims := s.clankerLaneClaims()
	obs = autoscale.FleetObservation{Now: now, Waiting: waiting, Room: -1}
	reviewing = map[string]bool{}
	for instance := range lent {
		if claims.CountByHolder(clankerReviewRole, laneClaimHolder(login, instance)) > 0 {
			reviewing[instance] = true
		}
	}
	obs.Reviewing = len(reviewing)
	serving = s.clankerWorkerCount(login, clankerReviewRole, now)
	// While it reviews, a lent worker is listed as a reviewer.
	obs.Scanners = s.clankerWorkerCount(login, fleetLendingRole, now) + obs.Reviewing
	own := max(0, serving-obs.Reviewing)
	obs.IdleReviewers = max(0, own-(claims.CountByLogin(clankerReviewRole, login)-obs.Reviewing))
	if limit := s.clankerGrantMaxRunners(login, clankerReviewRole); limit > 0 {
		obs.Room = max(0, limit-own)
	}
	return obs, reviewing, serving, true
}

// reviewsWaitingFor counts the heads the reviewer lane would hand login now
// that nobody is reviewing.
func (s *Server) reviewsWaitingFor(login string) (int, bool) {
	snapshot, err := s.sharedReviewQueueSnapshot()
	if err != nil {
		return 0, false
	}
	refusal, waitForChecks := s.reviewerLaneVerdictRefusal(login), s.reviewWaitsForChecks()
	claims, n := s.clankerLaneClaims(), 0
	for _, entry := range snapshot.Queue {
		if _, withheld := reviewerLaneAdmission(entry, refusal); withheld || (waitForChecks && entry.ChecksRunning) || reviewerLaneDispatchPending(entry) {
			continue
		}
		if _, held := claims.liveClaim(clankerReviewRole, entry.Repo, entry.Number); !held {
			n++
		}
	}
	return n, true
}

func (s *Server) clankerWorkerCount(login, role string, now time.Time) int {
	n := 0
	for _, row := range s.contributeHub.ClankerAgents(now) {
		if strings.EqualFold(row.Login, login) && normalizeAgentRole(row.Role) == role {
			n++
		}
	}
	return n
}

// reviewerFleetStatus is /api/status.reviewerFleet: one row per contributor
// whose scanner workers can review, in login order. A login that stopped
// asking is dropped after the cooldown.
func (s *Server) reviewerFleetStatus(now time.Time) []ReviewerFleetStatus {
	if s == nil || s.deps == nil || s.deps.Config == nil || !s.deps.Config.Review.Reviewers.Fleet.On() {
		return nil
	}
	band := reviewerFleetBand(s.deps.Config)
	store := s.reviewerFleetStore()
	store.mu.Lock()
	defer store.mu.Unlock()
	var out []ReviewerFleetStatus
	for key, st := range store.logins {
		if now.Sub(st.seen) > max(band.Cooldown, band.CheckEvery) {
			delete(store.logins, key)
			continue
		}
		row := st.status
		row.Target, row.Lent, row.LastDecision = st.fleet.Target(), len(st.lent), st.fleet.LastDecision()
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Login < out[j].Login })
	return out
}
