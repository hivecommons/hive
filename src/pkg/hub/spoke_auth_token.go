package hub

import "time"

// spokeProxyAuthCacheTTL bounds how long a hive's dashboard token is memoized
// so the per-request auth-check subrequest avoids a kubectl exec on every call
// while still picking up a re-provisioned token within a bounded window.
const spokeProxyAuthCacheTTL = 5 * time.Minute

// spokeProxyAuthStaleGrace is how long past its expiry a cached token is still
// served when the refresh fails (kubectl slow, hung or pool-starved), so a
// transient kubectl problem does not fail every signed-in request.
const spokeProxyAuthStaleGrace = 30 * time.Minute

// spokeProxyAuthEntry is a cached dashboard token with its expiry.
type spokeProxyAuthEntry struct {
	token   string
	expires time.Time
	// graceUntil is the last moment the token may still be served when
	// refreshes keep failing. Zero means no grace (test fixtures).
	graceUntil time.Time
}

// spokeProxyAuthRetryBackoff is how long a failed refresh is not retried while
// the stale token is being served, so a hung kubectl costs one timeout per
// window rather than one per request.
const spokeProxyAuthRetryBackoff = 15 * time.Second

// spokeProxyAuthLoad is one in-flight read of a hive's dashboard token. Every
// caller that needs the token while the read runs waits on done and shares
// token, so a hive costs one kubectl exec per refresh however many requests
// arrive at once (hivecommons/hive#28839).
type spokeProxyAuthLoad struct {
	done  chan struct{}
	token string
}

// spokeProxyAuthToken returns the given hive's dashboard token — the shared
// secret the spoke holds as its authToken (DASHBOARD_AUTH_TOKEN / the
// "dashboard-token" key of the "hive-secrets" k8s secret). It memoizes the
// value for spokeProxyAuthCacheTTL; once that has passed, the caller waits for
// one fresh read (shared with every concurrent caller). Returns "" if the
// token cannot be resolved (e.g. the hive isn't in the registry or its cluster
// is unreachable); callers must then omit the proof header rather than send an
// empty one.
//
// The auth-check subrequest does not wait: it uses spokeProxyAuthTokenForCheck.
func (s *HubServer) spokeProxyAuthToken(hiveID string) string {
	return s.spokeProxyAuthTokenWith(hiveID, false)
}

// spokeProxyAuthTokenForCheck is spokeProxyAuthToken for the auth-check
// subrequest nginx runs in front of EVERY hub-proxied dashboard request
// (hivecommons/hive#28839). Once the memoized token has expired it still
// answers at once with the last good token, inside spokeProxyAuthStaleGrace,
// and refreshes it in the background. The read used to run on the request:
// every 5 minutes each hive's next requests each started their own kubectl
// exec and waited for it — up to spokeAuthTokenLoadTimeout, longer when the
// per-cluster kubectl pool was full — so every dashboard request, cheap or
// heavy, stalled for seconds together while the spoke's own handlers took
// milliseconds. A concurrent board load started a dozen execs for one hive and
// filled the cluster's pool for every other hive too.
//
// Serving the last good token for a few seconds more changes nothing the
// spoke trusts: it is the same proof the hub sent a moment earlier, and a
// rotated token is picked up as soon as the background read returns.
func (s *HubServer) spokeProxyAuthTokenForCheck(hiveID string) string {
	return s.spokeProxyAuthTokenWith(hiveID, true)
}

func (s *HubServer) spokeProxyAuthTokenWith(hiveID string, staleOK bool) string {
	now := time.Now()

	s.spokeProxyAuthMu.Lock()
	cached, hadEntry := s.spokeProxyAuthCache[hiveID]
	if hadEntry && now.Before(cached.expires) {
		s.spokeProxyAuthMu.Unlock()
		return cached.token
	}
	load, leader := s.spokeProxyAuthLoadLocked(hiveID)
	if staleOK && hadEntry && cached.token != "" && now.Before(cached.graceUntil) {
		s.spokeProxyAuthMu.Unlock()
		if leader {
			go s.runSpokeProxyAuthLoad(hiveID, load)
		}
		return cached.token
	}
	s.spokeProxyAuthMu.Unlock()

	if leader {
		s.runSpokeProxyAuthLoad(hiveID, load)
	} else {
		<-load.done
	}
	return load.token
}

// spokeProxyAuthLoadLocked returns the hive's in-flight token read, starting a
// new one (leader true: the caller must run it) when none is running. Caller
// holds spokeProxyAuthMu.
func (s *HubServer) spokeProxyAuthLoadLocked(hiveID string) (*spokeProxyAuthLoad, bool) {
	if load, ok := s.spokeProxyAuthLoads[hiveID]; ok {
		return load, false
	}
	if s.spokeProxyAuthLoads == nil {
		s.spokeProxyAuthLoads = make(map[string]*spokeProxyAuthLoad)
	}
	load := &spokeProxyAuthLoad{done: make(chan struct{})}
	s.spokeProxyAuthLoads[hiveID] = load
	return load, true
}

// runSpokeProxyAuthLoad reads the hive's token once, updates the cache and
// releases every caller waiting on load.
func (s *HubServer) runSpokeProxyAuthLoad(hiveID string, load *spokeProxyAuthLoad) {
	defer func() {
		s.spokeProxyAuthMu.Lock()
		if s.spokeProxyAuthLoads[hiveID] == load {
			delete(s.spokeProxyAuthLoads, hiveID)
		}
		s.spokeProxyAuthMu.Unlock()
		close(load.done)
	}()
	load.token = s.refreshSpokeProxyAuthToken(hiveID)
}

// refreshSpokeProxyAuthToken reads the hive's token from its cluster and
// memoizes it. When the read fails it keeps serving the last good token for a
// bounded grace, retried no sooner than spokeProxyAuthRetryBackoff.
func (s *HubServer) refreshSpokeProxyAuthToken(hiveID string) string {
	// Resolve the registry entry (ID + ClusterID) that loadSpokeAuthToken needs.
	var hive *RegistryEntry
	s.mu.RLock()
	for i := range s.registry.Hives {
		if s.registry.Hives[i].ID == hiveID {
			h := s.registry.Hives[i]
			hive = &h
			break
		}
	}
	s.mu.RUnlock()
	if hive == nil {
		return ""
	}

	token := s.loadSpokeAuthToken(hive)
	now := time.Now()

	s.spokeProxyAuthMu.Lock()
	defer s.spokeProxyAuthMu.Unlock()
	if token == "" {
		// Refresh failed: keep serving the last good token for a bounded grace.
		stale, hadEntry := s.spokeProxyAuthCache[hiveID]
		if hadEntry && stale.token != "" && now.Before(stale.graceUntil) {
			s.logger.Warn("spoke auth token refresh failed; serving last good token", "hive", hiveID)
			stale.expires = now.Add(spokeProxyAuthRetryBackoff)
			s.spokeProxyAuthCache[hiveID] = stale
			return stale.token
		}
		return ""
	}
	s.spokeProxyAuthCache[hiveID] = spokeProxyAuthEntry{
		token: token, expires: now.Add(spokeProxyAuthCacheTTL),
		graceUntil: now.Add(spokeProxyAuthCacheTTL + spokeProxyAuthStaleGrace),
	}
	return token
}
