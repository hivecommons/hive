package dashboard

import (
	"context"
	"fmt"
	"maps"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review/autoscale"
)

// Idle scanner workers review while pull requests wait (hivecommons/hive#27875).
//
// A ClankeR worker's role is fixed when it starts, so a contributor with many
// idle scanners and busy reviewers left pull requests waiting until a person
// changed the counts. With review.reviewers.fleet on, a scanner worker whose
// own lane had nothing for it asks (review_loan=<instance>). When its login has
// more reviews waiting than free reviewers, the answer is a loan: one claim on
// the reviewer lane, after which the worker reads the scanner lane again.
//
// A loan grants nothing. The claim passes the same role gate, lane admission,
// verdict grant and max_runners cap as any other reviewer's, and three rules
// that apply to loans only: the claim needs a live loan, a loan is good for one
// claim, and a lent worker never gets a head its own login wrote or last
// pushed, the hive owner included. A lent review that is not delivered ends
// loans for that worker.

const (
	// fleetLendingRole is the role whose idle workers may review.
	fleetLendingRole = "scanner"
	// fleetLoanClaimChecks is how many checks a loan waits for its claim. A
	// worker that found scanning work, or is gone, frees the place.
	fleetLoanClaimChecks = 3
	// headPusherCacheMax bounds the remembered heads.
	headPusherCacheMax = 4096

	auditReviewerFleetLend   = "reviewer_fleet_lend"
	auditReviewerFleetReturn = "reviewer_fleet_return"
)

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
	// hold a loan.
	Target       int                     `json:"target"`
	Lent         int                     `json:"lent"`
	LastDecision autoscale.FleetDecision `json:"lastDecision"`
	// Stopped are the workers that get no more loans, with the reason.
	Stopped map[string]string `json:"stopped,omitempty"`
}

// reviewerLoan is one worker's permission to take one review.
type reviewerLoan struct {
	at      time.Time
	claimed bool
}

// reviewerFleetStore holds one server's allocator state, by lower-case login.
// It is in memory only: after a restart no loan exists, so a worker that was
// asked just before is refused its claim and goes back to scanning.
type reviewerFleetStore struct {
	mu     sync.Mutex
	logins map[string]*reviewerFleetLogin
	// hiveRoom is how many loans fit under max_concurrent_reviews, as last
	// read, for all logins together.
	hiveRoom int
}

type reviewerFleetLogin struct {
	fleet   autoscale.Fleet
	loans   map[string]*reviewerLoan // by claim instance
	stopped map[string]string        // by claim instance
	seen    time.Time
	status  ReviewerFleetStatus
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

func (st *reviewerFleetStore) loansLocked() int {
	n := 0
	for _, l := range st.logins {
		n += len(l.loans)
	}
	return n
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
// should take one reviewer turn. scannerDemand is the lane's own offerable
// count, kept for the status. nil means stay on scanning.
func (s *Server) reviewerFleetAssignment(ctx context.Context, role, login, instance string, scannerDemand int, now time.Time) *clankerRoleAssignment {
	instance = strings.TrimSpace(instance)
	if !clankerLaneInstanceRE.MatchString(instance) || role != fleetLendingRole || s == nil || s.deps == nil || s.deps.Config == nil {
		return nil
	}
	cfg := s.laneConfig()
	if !cfg.Review.Reviewers.Fleet.Enabled || resolveClankerLane(cfg, clankerReviewRole).Kind != clankerLaneReviewQueue || !s.mayServeRole(login, clankerReviewRole) {
		return nil
	}
	band := reviewerFleetBand(cfg)
	store := s.reviewerFleetStore()
	store.mu.Lock()
	key := strings.ToLower(login)
	st := store.logins[key]
	if st == nil {
		st = &reviewerFleetLogin{loans: map[string]*reviewerLoan{}, stopped: map[string]string{}}
		store.logins[key] = st
	}
	st.seen = now
	// Asking again means the worker is not using the loan it had.
	if l := st.loans[instance]; l != nil {
		delete(st.loans, instance)
	}
	if !st.checking && st.fleet.Due(now, band) {
		loans := map[string]bool{}
		for held, l := range st.loans {
			loans[held] = l.claimed
		}
		st.checking = true
		store.mu.Unlock()
		read, ok := s.readReviewerFleet(ctx, login, loans, cfg.Review.Reviewers.Fleet.EffectiveMaxConcurrentReviews(), now)
		store.mu.Lock()
		st.checking = false
		if !ok {
			store.mu.Unlock()
			return nil
		}
		for held, l := range st.loans {
			ended := l.claimed && loans[held] && !read.reviewing[held]
			if ended || (!l.claimed && now.Sub(l.at) > fleetLoanClaimChecks*band.CheckEvery) {
				delete(st.loans, held)
			}
		}
		store.hiveRoom = read.obs.HiveRoom
		// The room is shared: other logins' loans take from it.
		read.obs.HiveRoom -= store.loansLocked() - len(st.loans)
		st.fleet.Observe(band, read.obs)
		st.status = ReviewerFleetStatus{Login: login, Roles: []ReviewerFleetRole{
			{Role: clankerReviewRole, Demand: read.obs.Waiting, Serving: read.reviewers},
			{Role: fleetLendingRole, Demand: scannerDemand, Serving: read.obs.Scanners - read.obs.Reviewing},
		}}
	}
	if st.stopped[instance] != "" || len(st.loans) >= st.fleet.Target() || store.loansLocked() >= store.hiveRoom {
		store.mu.Unlock()
		return nil
	}
	st.loans[instance] = &reviewerLoan{at: now}
	reason := st.fleet.LastDecision().Reason
	store.mu.Unlock()
	s.auditReviewerFleet(auditReviewerFleetLend, login, auditDetail("instance", instance, "reason", reason), "", 0)
	return &clankerRoleAssignment{Role: clankerReviewRole, Reason: reason}
}

func (s *Server) auditReviewerFleet(action, login, detail, repo string, number int) {
	if s.audit != nil {
		s.audit.LogRecord(login, action, detail, clankerReviewRole, repo, number)
	}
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

// reviewerFleetReading is one login's demand and workers.
type reviewerFleetReading struct {
	obs       autoscale.FleetObservation
	reviewing map[string]bool // lent instances holding a review
	reviewers int             // workers serving reviews, lent ones included
}

// readReviewerFleet reads the hive for one login. loans says which lent
// instances had claimed. ok is false when the review state cannot be read: no
// reading is no reason to change anything.
func (s *Server) readReviewerFleet(ctx context.Context, login string, loans map[string]bool, maxReviews int, now time.Time) (reviewerFleetReading, bool) {
	out := reviewerFleetReading{reviewing: map[string]bool{}}
	snapshot, err := s.sharedReviewQueueSnapshot()
	if err != nil {
		return out, false
	}
	out.obs = autoscale.FleetObservation{Now: now, Waiting: s.lendableHeads(ctx, login, snapshot.Queue), Room: -1}

	// Reviews running now: the hive's own (one per head) and every reviewer
	// lane claim. Lent ones are counted apart, against the room that is left.
	running := map[string]bool{}
	for _, p := range snapshot.Dispatch.Pending {
		running[ghpkg.ReviewQueueKey(p.Repo, p.Number)+"@"+p.HeadSHA] = true
	}
	others, own := 0, 0
	for _, claim := range s.clankerLaneClaims().liveClaims() {
		if claim.Source != string(clankerLaneReviewQueue) {
			continue
		}
		if holder, instance := splitLaneClaimHolder(claim.Holder); strings.EqualFold(holder, login) {
			if _, lent := loans[instance]; lent {
				out.reviewing[instance] = true
				continue
			}
			own++
		}
		others++
	}
	out.obs.Reviewing = len(out.reviewing)
	out.obs.HiveRoom = maxReviews - len(running) - others

	// A lent worker is listed under either role while it changes over, so it
	// is told apart by its claim instance and counted as a scanner only.
	ownReviewers := 0
	for _, row := range s.contributeHub.ClankerAgents(now) {
		if !strings.EqualFold(row.Login, login) {
			continue
		}
		_, lent := loans[row.ClaimInstance]
		switch normalizeAgentRole(row.Role) {
		case clankerReviewRole:
			out.reviewers++
			if !lent {
				ownReviewers++
			}
		case fleetLendingRole:
			if !lent {
				out.obs.Scanners++
			}
		}
	}
	out.obs.Scanners += len(loans)
	out.obs.IdleReviewers = max(0, ownReviewers-own)
	if limit := s.clankerGrantMaxRunners(login, clankerReviewRole); limit > 0 {
		out.obs.Room = max(0, limit-ownReviewers)
	}
	return out, true
}

// lendableHeads counts the heads a lent worker of login could review now that
// nobody is reviewing.
func (s *Server) lendableHeads(ctx context.Context, login string, queue []ghpkg.ReviewQueueEntry) int {
	refusal, waitForChecks := s.reviewerLaneVerdictRefusal(login), s.reviewWaitsForChecks()
	claims, n := s.clankerLaneClaims(), 0
	for _, entry := range queue {
		if _, withheld := reviewerLaneAdmission(entry, refusal); withheld || (waitForChecks && entry.ChecksRunning) || reviewerLaneDispatchPending(entry) {
			continue
		}
		if _, held := claims.liveClaim(clankerReviewRole, entry.Repo, entry.Number); !held && s.lentReviewRefusal(ctx, login, entry) == "" {
			n++
		}
	}
	return n
}

// reviewerFleetHeadPusher reads who pushed a head; tests swap it.
var reviewerFleetHeadPusher = func(ctx context.Context, s *Server, repo, sha string) (string, error) {
	if s.deps == nil || s.deps.GHClient == nil {
		return "", ghpkg.ErrNoGitHubClient
	}
	return s.deps.GHClient.HeadCommitPusher(ctx, repo, sha)
}

// headPushers remembers who pushed each head. A commit's identities never
// change, so an answer is good for as long as it is kept.
var headPushers = struct {
	sync.Mutex
	login map[string]string
}{login: map[string]string{}}

// lentReviewRefusal says why a lent worker of login must not review the head,
// or "". An ordinary reviewer is subject to the verdict route's self-review
// rule, which exempts the hive owner; a loan is the hive's own idea, so it
// never puts a login on its own work, and an unknown pusher is a refusal.
func (s *Server) lentReviewRefusal(ctx context.Context, login string, entry ghpkg.ReviewQueueEntry) string {
	if strings.TrimSpace(entry.Author) == "" || strings.EqualFold(entry.Author, login) {
		return "a lent worker does not review a pull request its own login opened, or one with no known author"
	}
	key := strings.ToLower(entry.Repo) + "@" + entry.HeadSHA
	headPushers.Lock()
	pusher := headPushers.login[key]
	headPushers.Unlock()
	if pusher == "" {
		var err error
		if pusher, err = reviewerFleetHeadPusher(ctx, s, entry.Repo, entry.HeadSHA); err != nil || pusher == "" {
			return "a lent worker does not review a head whose pusher is not known"
		}
		headPushers.Lock()
		if len(headPushers.login) >= headPusherCacheMax {
			clear(headPushers.login)
		}
		headPushers.login[key] = pusher
		headPushers.Unlock()
	}
	if strings.EqualFold(pusher, login) {
		return "a lent worker does not review a head its own login pushed"
	}
	return ""
}

// lentClaimRefusal applies the loan rules to a claim on the reviewer lane. lent
// is what the worker said; a worker holding a loan is lent whatever it says.
// "" means the claim may go on.
func (s *Server) lentClaimRefusal(ctx context.Context, lent bool, login, instance, repo string, number int) string {
	store := s.reviewerFleetStore()
	store.mu.Lock()
	var loan *reviewerLoan
	if st := store.logins[strings.ToLower(login)]; st != nil {
		loan = st.loans[instance]
	}
	live := loan != nil && !loan.claimed
	store.mu.Unlock()
	if loan == nil && !lent {
		return ""
	}
	if !live || !s.laneConfig().Review.Reviewers.Fleet.Enabled {
		return "this worker holds no loan for a review: a loan is good for one review and ends when it is not used"
	}
	entry, found, err := s.reviewQueueEntryFor(repo, number, time.Now())
	if err != nil || !found {
		return "the pull request could not be read from the review queue"
	}
	return s.lentReviewRefusal(ctx, login, entry)
}

// noteLentClaim uses up the loan of a worker that claimed a review.
func (s *Server) noteLentClaim(login, instance string) {
	store := s.reviewerFleetStore()
	store.mu.Lock()
	defer store.mu.Unlock()
	if st := store.logins[strings.ToLower(login)]; st != nil && st.loans[instance] != nil {
		st.loans[instance].claimed = true
	}
}

// finishLentClaim ends the loan of a worker that released its review. A review
// that ran and recorded nothing stops loans for that worker: whatever kept the
// verdict from the hive would keep the next one too, at the same cost.
func (s *Server) finishLentClaim(login, instance, repo string, number int, outcome string) {
	store := s.reviewerFleetStore()
	store.mu.Lock()
	st := store.logins[strings.ToLower(login)]
	if st == nil || st.loans[instance] == nil || !st.loans[instance].claimed {
		store.mu.Unlock()
		return
	}
	delete(st.loans, instance)
	outcome = strings.TrimSpace(outcome)
	failed := outcome == lentOutcomeNotDelivered || outcome == clankerLaneOutcomeFailed
	if failed {
		st.stopped[instance] = fmt.Sprintf("review of %s#%d ended %s", repo, number, outcome)
	}
	store.mu.Unlock()
	s.auditReviewerFleet(auditReviewerFleetReturn, login, auditDetail("instance", instance, "outcome", outcome, "stopped", fmt.Sprint(failed)), repo, number)
	if failed && s.logger != nil {
		s.logger.Warn("a lent scanner worker's review was not recorded; it gets no more reviews until it restarts under a new instance or the hive restarts",
			"username", login, "instance", instance, "repo", repo, "pr", number, "outcome", outcome)
	}
}

// lentOutcomeNotDelivered is the reviewer farm's release outcome for a review
// that ran and whose verdict did not reach the hive.
const lentOutcomeNotDelivered = "not_delivered"

// reviewerFleetStatus is /api/status.reviewerFleet: one row per contributor
// whose scanner workers can review, in login order. A login that stopped
// asking is dropped after the cooldown.
func (s *Server) reviewerFleetStatus(now time.Time) []ReviewerFleetStatus {
	if s == nil || s.deps == nil || s.deps.Config == nil || !s.deps.Config.Review.Reviewers.Fleet.Enabled {
		return nil
	}
	band := reviewerFleetBand(s.deps.Config)
	store := s.reviewerFleetStore()
	store.mu.Lock()
	defer store.mu.Unlock()
	var out []ReviewerFleetStatus
	for key, st := range store.logins {
		if len(st.loans) == 0 && len(st.stopped) == 0 && !st.checking && now.Sub(st.seen) > max(band.Cooldown, band.CheckEvery) {
			delete(store.logins, key)
			continue
		}
		row := st.status
		if row.Login == "" {
			continue // not read yet
		}
		row.Target, row.Lent, row.LastDecision = st.fleet.Target(), len(st.loans), st.fleet.LastDecision()
		row.Stopped = maps.Clone(st.stopped)
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Login < out[j].Login })
	return out
}
