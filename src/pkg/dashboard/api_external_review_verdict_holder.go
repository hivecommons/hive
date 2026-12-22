package dashboard

import (
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Which worker instance of a login may deliver a head's review
// (hivecommons/hive#26188).
//
// A reviewer farm runs many worker instances behind one login, and the lane
// claim serialises them. The verdict route used to refuse, as a stale holder,
// every verdict from an instance that was not the live claim holder. That is
// right for a worker that died and was taken over, but a claim can also lapse
// under a worker that is alive and mid-review (a lost renewal on a loaded
// hive). A second worker then took the head, and the first worker's FINISHED
// review was refused perspective by perspective and thrown away.
//
// The rule now, for a verdict that names its instance X, from login L, on one
// pull request head:
//
//  1. A head has at most one DELIVERING instance per login: the first
//     instance whose verdict the route admits for that head. While the
//     delivering instance is still on the item (it holds the live reviewer
//     claim, or its presence heartbeat names the pull request), every other
//     instance of L is refused stale_holder, including one that holds the
//     claim. Its review would be a second copy of work already being
//     delivered.
//  2. With no delivering instance on the item, X is admitted and becomes it
//     when no OTHER instance of L holds the live claim (the claim is X's own,
//     nobody's, or another login's), or when one does but X's own heartbeat
//     names the pull request: X is alive and reviewing it, its claim merely
//     lapsed. An instance with no claim and no heartbeat on the item is the
//     dead worker of the takeover case and is refused exactly as before.
//
// So two instances of one login never both deliver to a head while the first
// is still working it, and a bundle mixes instances only after the first has
// stopped (no claim, no heartbeat naming the item). That is the takeover that
// already existed, and there the per-perspective duplicate guard in
// SubmitExternalVerdict keeps exactly one verdict per perspective and the
// aggregated comment names each perspective's reporter. Nothing here admits a
// verdict SubmitExternalVerdict would refuse: it only decides which
// same-login instance gets to ask.
//
// The record is in memory. A restart forgets it, and the first instance to
// deliver afterwards becomes the delivering instance again.

const (
	// verdictDeliverersMax bounds the delivering-instance records kept.
	verdictDeliverersMax = 4096
	// verdictDelivererMaxAge is how long a record is kept after its instance
	// last delivered; older records are dropped when the map is pruned.
	verdictDelivererMaxAge = 24 * time.Hour
)

type verdictDeliverer struct {
	instance string
	at       time.Time
}

// verdictDeliverers records the delivering instance per login and head.
type verdictDeliverers struct {
	mu   sync.Mutex
	byID map[string]verdictDeliverer
}

var verdictDeliverersByServer sync.Map

func (s *Server) verdictDeliverers() *verdictDeliverers {
	store, _ := verdictDeliverersByServer.LoadOrStore(s, &verdictDeliverers{byID: map[string]verdictDeliverer{}})
	out, _ := store.(*verdictDeliverers)
	return out
}

func verdictDelivererKey(login, repo string, number int, head string) string {
	return strings.ToLower(strings.TrimSpace(login)) + "\x00" + normalizeClankerLaneRepo(repo) + "#" + strconv.Itoa(number) +
		"@" + strings.ToLower(strings.TrimSpace(head))
}

// externalVerdictRequestHead is the head a verdict request names: its own
// head_sha, or the first report's. Empty when it names none; the record is
// then kept for the pull request without a head, and SubmitExternalVerdict
// refuses the verdict itself for carrying no head.
func externalVerdictRequestHead(req externalVerdictHTTPRequest) string {
	if head := strings.TrimSpace(req.HeadSHA); head != "" {
		return head
	}
	var one struct {
		HeadSHA string `json:"head_sha"`
	}
	if json.Unmarshal(req.Report, &one) == nil && strings.TrimSpace(one.HeadSHA) != "" {
		return strings.TrimSpace(one.HeadSHA)
	}
	var many []struct {
		HeadSHA string `json:"head_sha"`
	}
	if json.Unmarshal(req.Report, &many) == nil {
		for _, r := range many {
			if head := strings.TrimSpace(r.HeadSHA); head != "" {
				return head
			}
		}
	}
	return ""
}

// instanceHeartbeatNames reports whether login's instance has a live presence
// heartbeat for role that names repo#number as work in hand.
func (s *Server) instanceHeartbeatNames(login, role, instance, repo string, number int) bool {
	store := s.workerPresence()
	if store == nil {
		return false
	}
	want := normalizeClankerLaneRepo(repo)
	for _, rec := range store.List(store.now()) {
		if !strings.EqualFold(rec.Login, login) || rec.Role != role || rec.Instance != instance {
			continue
		}
		for _, item := range rec.Items {
			if item.Number != number || externalWorkerPresenceTerminalStates[strings.ToLower(strings.TrimSpace(item.State))] {
				continue
			}
			if laneRepoMatches(item.Repo, want) || laneRepoMatches(want, normalizeClankerLaneRepo(item.Repo)) {
				return true
			}
		}
	}
	return false
}

// admitVerdictInstance applies the rule at the top of this file. It returns
// the holder to name in a stale_holder refusal (empty when the verdict is
// admitted) and a release the caller runs when the admitted submission
// recorded nothing, so an instance that delivered nothing does not keep the
// head from the others.
func (s *Server) admitVerdictInstance(login, role, instance, repo string, number int, head string) (refusedFor string, release func()) {
	release = func() {}
	claims := s.clankerLaneClaims()
	holderOf := func(inst string) string { return laneClaimHolder(login, inst) }
	var claimHolder string
	if claims != nil {
		if claim, held := claims.liveClaimForRoleItem(role, repo, number); held && holderBelongsToLogin(claim.Holder, login) {
			claimHolder = claim.Holder
		}
	}
	onItem := func(inst string) bool {
		return strings.EqualFold(claimHolder, holderOf(inst)) || s.instanceHeartbeatNames(login, role, inst, repo, number)
	}
	store := s.verdictDeliverers()
	key := verdictDelivererKey(login, repo, number, head)
	now := time.Now()

	store.mu.Lock()
	defer store.mu.Unlock()
	if current, ok := store.byID[key]; ok {
		if current.instance == instance {
			store.byID[key] = verdictDeliverer{instance: instance, at: now}
			return "", release
		}
		if onItem(current.instance) {
			return holderOf(current.instance), release
		}
		// The delivering instance has left the item: the head is open again.
		delete(store.byID, key)
	}
	if claimHolder != "" && !strings.EqualFold(claimHolder, holderOf(instance)) &&
		!s.instanceHeartbeatNames(login, role, instance, repo, number) {
		return claimHolder, release
	}
	store.pruneLocked(now)
	store.byID[key] = verdictDeliverer{instance: instance, at: now}
	return "", func() {
		store.mu.Lock()
		defer store.mu.Unlock()
		if current, ok := store.byID[key]; ok && current.instance == instance {
			delete(store.byID, key)
		}
	}
}

// pruneLocked drops records past verdictDelivererMaxAge and, when the map is
// still full, arbitrary ones: a dropped record only reopens its head to the
// first instance that delivers next.
func (d *verdictDeliverers) pruneLocked(now time.Time) {
	if len(d.byID) < verdictDeliverersMax {
		return
	}
	for key, rec := range d.byID {
		if now.Sub(rec.at) > verdictDelivererMaxAge {
			delete(d.byID, key)
		}
	}
	for key := range d.byID {
		if len(d.byID) < verdictDeliverersMax {
			break
		}
		delete(d.byID, key)
	}
}
