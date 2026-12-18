package hub

// The hub's top-repo footprint cache lives in colony (#20118): one colony
// answer per person from source hub:top_repo (the repo as an activity, the
// refresh time as FetchedAt), mirrored as the local_only top_repo and
// top_repo_url enrichment facts. SaaSUser no longer has TopRepo, TopRepoURL
// or TopRepoUpdatedAt fields.
//
// Nothing is dropped on the way:
//
//   - a user JSON or a hub.crm attachment written before #20118 still holds
//     the old keys. They are read into SaaSUser.topRepo and
//     hubCRMRecord.legacyTopRepo, never serialized as fields, and are written
//     back out as they were by every write that cannot put them in colony
//     (writeSaaSUserFile, hubCRMRecord.MarshalJSON);
//   - a write that can reach colony moves them first (topRepoPut), and only
//     then leaves them out: crmPutRecord, syncPerson, and the boot pass
//     migrateHubTopRepoAnswers, which runs on every boot that opens
//     colony.db and changes nothing when colony already holds the same or a
//     newer answer;
//   - in json mode (colony.db not open) the cache is kept in the user JSON
//     under the old keys, and the next boot that opens colony.db moves it.
//
// The answer and the facts never leave the hub: colony never exports an
// answer, and both facts are local_only. Nothing here changes who customer
// data may reach (customer_trust.go). Nothing here logs a value.

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/hivecommons/colony/resolver"
	"github.com/hivecommons/colony/store"
)

// colony v0.4.0's limits on an answer's activity project and URL.
const (
	topRepoAnswerMaxProject = 512
	topRepoAnswerMaxURL     = 2048
)

// topRepoUnstampedAt is the FetchedAt of an answer moved from a cache that
// recorded no refresh time. colony stamps a zero time as now, which would make
// the value look fresh; this time reads back as "no time" (topRepoCacheOfPerson),
// so such a user stays due for a refresh, as before.
var topRepoUnstampedAt = time.Unix(0, 0).UTC()

// errTopRepoUnstorable marks a cached value colony would refuse. It is kept
// where it is (the JSON or the hub.crm attachment) rather than dropped.
var errTopRepoUnstorable = errors.New("hub top repo: value colony does not accept")

// topRepoCache is the top-repo footprint cache, with the JSON keys the
// SaaSUser record and the hub.crm attachment used before #20118.
type topRepoCache struct {
	TopRepo    string `json:"top_repo,omitempty"`
	TopRepoURL string `json:"top_repo_url,omitempty"`
	UpdatedAt  string `json:"top_repo_updated_at,omitempty"`
}

func (c topRepoCache) empty() bool { return c == topRepoCache{} }

// fetchedAt is when the cache was refreshed, when it records a valid time.
func (c topRepoCache) fetchedAt() (time.Time, bool) {
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(c.UpdatedAt))
	if err != nil {
		return time.Time{}, false
	}
	return t.UTC(), true
}

// newerTopRepo returns whichever of a and b was refreshed later; a when
// neither records a time, or both record the same one.
func newerTopRepo(a, b topRepoCache) topRepoCache {
	if a.empty() {
		return b
	}
	if b.empty() {
		return a
	}
	at, aok := a.fetchedAt()
	bt, bok := b.fetchedAt()
	if bok && (!aok || bt.After(at)) {
		return b
	}
	return a
}

// saasUserFile is the user JSON as written to disk: the record, then the
// top-repo cache under its old keys while colony does not hold it.
type saasUserFile struct {
	*SaaSUser
	topRepoCache
}

func marshalSaaSUserFile(u *SaaSUser) ([]byte, error) {
	return json.MarshalIndent(saasUserFile{SaaSUser: u, topRepoCache: u.topRepo}, "", "  ")
}

// UnmarshalJSON reads a user record, and the top-repo cache keys a record
// written before #20118 (or in json mode) holds, into u.topRepo.
func (u *SaaSUser) UnmarshalJSON(data []byte) error {
	type plain SaaSUser
	if err := json.Unmarshal(data, (*plain)(u)); err != nil {
		return err
	}
	var c topRepoCache
	if json.Unmarshal(data, &c) != nil {
		c = topRepoCache{}
	}
	u.topRepo = c
	return nil
}

// MarshalJSON writes the record; a cache not yet moved to colony is written
// back into "fields" under its old keys.
func (r hubCRMRecord) MarshalJSON() ([]byte, error) {
	type plain hubCRMRecord
	if r.legacyTopRepo.empty() {
		return json.Marshal(plain(r))
	}
	type fields struct {
		crmFields
		topRepoCache
	}
	return json.Marshal(struct {
		plain
		Fields fields `json:"fields"`
	}{plain: plain(r), Fields: fields{crmFields: r.Fields, topRepoCache: r.legacyTopRepo}})
}

// UnmarshalJSON reads the record and the old top-repo keys in "fields".
func (r *hubCRMRecord) UnmarshalJSON(data []byte) error {
	type plain hubCRMRecord
	var p plain
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	var legacy struct {
		Fields topRepoCache `json:"fields"`
	}
	if json.Unmarshal(data, &legacy) != nil {
		legacy.Fields = topRepoCache{}
	}
	*r = hubCRMRecord(p)
	r.legacyTopRepo = legacy.Fields
	return nil
}

// topRepoCacheOfPerson reads the cache from colony's answer.
func topRepoCacheOfPerson(p store.Person) (topRepoCache, bool) {
	a, ok := p.Answer(crmSourceTopRepo)
	if !ok {
		return topRepoCache{}, false
	}
	var c topRepoCache
	if !a.FetchedAt.IsZero() && !a.FetchedAt.Equal(topRepoUnstampedAt) {
		c.UpdatedAt = a.FetchedAt.UTC().Format(time.RFC3339)
	}
	if len(a.Activity) > 0 {
		c.TopRepo, c.TopRepoURL = a.Activity[0].Project, a.Activity[0].URL
	}
	return c, true
}

// colonyTopRepo is u's cache as colony holds it: the answer, unless a copy
// not moved yet (a hub.crm attachment or u's own record, written before
// #20118 or holding a value colony could not take) is newer; u's own copy
// when colony holds no such person.
func colonyTopRepo(st *store.Store, u *SaaSUser) (topRepoCache, error) {
	p, err := st.Get(crmPersonID(u))
	if errors.Is(err, store.ErrNotFound) {
		return u.topRepo, nil
	}
	if err != nil {
		return topRepoCache{}, err
	}
	c := u.topRepo
	rec, ok, err := crmRecordOfPerson(p)
	if err != nil {
		return topRepoCache{}, err
	}
	if ok {
		c = newerTopRepo(c, rec.legacyTopRepo)
	}
	if a, ok := topRepoCacheOfPerson(p); ok {
		c = newerTopRepo(a, c)
	}
	return c, nil
}

// userTopRepoCache is the read path: colony whenever colony.db is open and
// this person's colony copy is current; the JSON's copy otherwise (json
// mode, or a colony-mode person whose last sync failed).
func userTopRepoCache(u *SaaSUser) topRepoCache {
	if u == nil {
		return topRepoCache{}
	}
	st, mode := hubCRM.active()
	if st == nil || mode == hubCustomerStoreJSON || (mode == hubCustomerStoreColony && hubCRM.isDirty(crmPersonID(u))) {
		return u.topRepo
	}
	c, err := colonyTopRepo(st, u)
	if err != nil {
		slog.Warn("hub top repo: colony read failed; using the record's copy", "error", crmErrClass(err))
		return u.topRepo
	}
	return c
}

// saveUserTopRepoCache saves a refresh: the affiliation fields on the
// record, the top-repo cache into colony with the same save.
func saveUserTopRepoCache(u *SaaSUser, assoc topRepoAssociation, now time.Time) error {
	if u == nil {
		return fmt.Errorf("nil user")
	}
	// Serialized with profile edits and user deletion, so a refresh neither
	// loses a concurrent edit nor writes a deleted user back.
	customerProfileMu.Lock()
	defer customerProfileMu.Unlock()
	latest := loadSaaSUser(userCanonicalID(u))
	if latest == nil && userCanonicalID(u) != u.GitHubUsername {
		latest = loadSaaSUser(u.GitHubUsername)
	}
	if latest == nil {
		return nil // deleted while the refresh ran
	}
	// The top-repo cache goes to colony with the save (top_repo_colony.go).
	latest.topRepo = topRepoCache{TopRepo: assoc.TopRepo, TopRepoURL: assoc.TopRepoURL, UpdatedAt: now.UTC().Format(time.RFC3339)}
	latest.Affiliation = assoc.Affiliation
	latest.AffiliationSource = assoc.AffiliationSource
	latest.AffiliationConfidence = assoc.AffiliationConfidence
	latest.CNCFContributions = assoc.CNCFContributions
	latest.LFXContributions = assoc.LFXContributions
	latest.LFXRole = assoc.LFXRole
	latest.LFXOrgMembership = assoc.LFXOrgMembership
	latest.ProfileBio = assoc.ProfileBio
	latest.ProfileLocation = assoc.ProfileLocation
	latest.PublicActivity = assoc.PublicActivity
	return saveSaaSUser(latest)
}

// topRepoStorable reports whether colony accepts c as an answer and facts.
func topRepoStorable(repo, url string) bool {
	if !crmStorableText(repo, topRepoAnswerMaxProject) || !crmStorableText(url, topRepoAnswerMaxURL) ||
		store.CheckFactValue(crmFieldTopRepo, repo) != nil || store.CheckFactValue(crmFieldTopRepoURL, url) != nil {
		return false
	}
	return url == "" || strings.HasPrefix(url, "https://") || strings.HasPrefix(url, "http://")
}

// topRepoPut moves c into person id's colony answer, unless colony already
// holds an answer refreshed at the same time or later, then brings the
// facts in line with the answer. It reports whether it wrote the answer;
// running it again changes nothing. A nil error means colony holds c or a
// newer answer, so the copy c came from may be left out.
func topRepoPut(st *store.Store, id string, c topRepoCache) (bool, error) {
	if c.empty() {
		return false, nil
	}
	repo, url := strings.TrimSpace(c.TopRepo), strings.TrimSpace(c.TopRepoURL)
	// A URL without its repo would have no activity to sit on.
	if !topRepoStorable(repo, url) || (repo == "" && url != "") {
		return false, errTopRepoUnstorable
	}
	p, err := st.Get(id)
	if err != nil {
		return false, err
	}
	at, stamped := c.fetchedAt()
	if !stamped {
		at = topRepoUnstampedAt
	}
	have, found := p.Answer(crmSourceTopRepo)
	held, _ := topRepoCacheOfPerson(p)
	differs := held.TopRepo != repo || held.TopRepoURL != url
	// Newer wins; at the same refresh time a different value does too (two
	// refreshes in one second). An older copy never replaces the answer.
	wrote := false
	if !found || (stamped && (at.After(have.FetchedAt) || (at.Equal(have.FetchedAt) && differs))) {
		a := store.Answer{Source: crmSourceTopRepo, FetchedAt: at}
		if repo != "" {
			a.Activity = []resolver.Activity{{Project: repo, URL: url, Source: crmSourceTopRepo}}
		}
		if wrote, err = st.SetAnswer(id, a); err != nil {
			return false, err
		}
		if p, err = st.Get(id); err != nil {
			return wrote, err
		}
	}
	return wrote, topRepoSyncFacts(st, id, p)
}

// topRepoSyncFacts makes the top_repo and top_repo_url facts match p's
// answer. They are local_only, at rank enrichment.
func topRepoSyncFacts(st *store.Store, id string, p store.Person) error {
	c, _ := topRepoCacheOfPerson(p)
	for _, field := range []struct{ name, value string }{
		{crmFieldTopRepo, strings.TrimSpace(c.TopRepo)},
		{crmFieldTopRepoURL, strings.TrimSpace(c.TopRepoURL)},
	} {
		have, ok := p.FactAt(field.name, store.RankEnrichment)
		if field.value == "" {
			if ok {
				if _, err := st.DeleteFact(id, field.name, store.RankEnrichment); err != nil {
					return err
				}
			}
			continue
		}
		want := store.Fact{Field: field.name, Value: field.value, Rank: store.RankEnrichment, Source: crmSourceTopRepo,
			Locality: store.LocalityLocalOnly}
		if ok && crmFactEqual(have, want) {
			continue
		}
		if _, err := st.SetFact(id, want); err != nil {
			return err
		}
	}
	return nil
}

// crmTopRepoFact reports a fact field the top-repo cache owns: syncPerson
// neither writes nor removes it.
func crmTopRepoFact(field string) bool {
	return field == crmFieldTopRepo || field == crmFieldTopRepoURL
}

// migrateHubTopRepoAnswers moves every user's top-repo cache that colony
// does not hold yet into colony: the copy in the user JSON and the one in
// the hub.crm attachment, the newer of the two. It never rewrites a file or
// an attachment, so a value it could not move stays where it was, and a
// second run changes nothing. A person colony does not hold yet is left to
// the boot sync (syncPerson).
func migrateHubTopRepoAnswers(st *store.Store) (moved, failed int) {
	files, err := listHubUserFiles()
	if err != nil {
		return 0, 0
	}
	hubCRM.mu.Lock()
	defer hubCRM.mu.Unlock()
	for _, f := range files {
		u, err := readHubUserForSync(f.Path)
		if err != nil {
			continue
		}
		id := crmPersonID(u)
		rec, ok, err := crmGetRecord(st, id)
		if err != nil {
			failed++
			continue
		}
		c := u.topRepo
		if ok {
			c = newerTopRepo(c, rec.legacyTopRepo)
		}
		if c.empty() {
			continue
		}
		wrote, err := topRepoPut(st, id, c)
		switch {
		case err == nil && wrote:
			moved++
		case err == nil, errors.Is(err, store.ErrNotFound):
		default:
			failed++
		}
	}
	return moved, failed
}
