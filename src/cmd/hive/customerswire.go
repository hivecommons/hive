package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"

	cstore "github.com/hivecommons/colony/store"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/customers"
	"github.com/hivecommons/hive/pkg/customers/gql"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/meetings/betty"
	"github.com/hivecommons/hive/pkg/scheduler"
)

const (
	// customersDataDir holds people.json, the truth for the Customers
	// section. It never leaves the hive's volume.
	customersDataDir = "/data/customers"
	// customersGraphDir holds customers.db, the rebuildable edge index,
	// beside the knowledge graph store.
	customersGraphDir = "/data/graph"
)

// customersDashboard implements dashboard.CustomersService over the people
// store (hivecommons/hive#18742). pkg/dashboard does not import
// pkg/customers; this adapter is the only place the two meet.
type customersDashboard struct {
	svc *customers.Service
	// graph is the read-only GraphQL engine; nil if it failed to start.
	graph *gql.Engine
	// mentions is the accept-time GitHub search (step E, #18884); nil when
	// it is not wired. Only Accept and AcceptInto reach it.
	mentions *customers.MentionSearch
	// hubImport is the accept-time hub pull (#19163); nil when not wired.
	// It asks only about the person just accepted and is off unless
	// customers.hub_import.enabled and a hub registration.
	hubImport func(ctx context.Context, person string)
	// profileFill fills profile fields from public forge profiles
	// (#19302); nil when not wired. Off unless
	// customers.profile_fill.enabled.
	profileFill *customers.ProfileFill
	logger      *slog.Logger
	// spawn runs the search; nil means a goroutine. Tests run it inline.
	spawn func(func())
}

// wireCustomers opens the people store and the edge index when
// customers.enabled is on. It returns nil when the feature is off or the
// store cannot be opened; the routes then answer 503 and the section hides.
// The error says why the store did not open (nil when the feature is off).
func wireCustomers(cfg *config.Config, resolvers customers.Resolvers, logger *slog.Logger) (*customersDashboard, func(), error) {
	if !cfg.CustomersEnabled() {
		return nil, nil, nil
	}
	// colony is the only store (#20150): a retired json or shadow setting
	// is logged and the hive runs on colony, importing the JSON once.
	if retired := cfg.RetiredCustomersStore(); retired != "" && logger != nil {
		logger.Warn("[customers] customers.store / HIVE_CUSTOMERS_STORE value is retired; the colony store is used",
			"value", retired)
	}
	mode := customers.ParseStoreMode(cfg.CustomersStoreMode())
	return openCustomersAtMode(customersDataDir, customersGraphDir, mode, resolvers, logger)
}

func wireCustomersAt(dataDir, graphDir string, resolvers customers.Resolvers, logger *slog.Logger) (*customersDashboard, func()) {
	return wireCustomersAtMode(dataDir, graphDir, customers.StoreJSON, resolvers, logger)
}

// wireCustomersAtMode is wireCustomersAt with a store state. Production runs
// colony-only (#20150); the json and colony states are for tests and
// offline tools. A colony store that cannot be opened leaves the section
// off and every file untouched.
func wireCustomersAtMode(dataDir, graphDir string, mode customers.StoreMode, resolvers customers.Resolvers, logger *slog.Logger) (*customersDashboard, func()) {
	svc, stop, _ := openCustomersAtMode(dataDir, graphDir, mode, resolvers, logger)
	return svc, stop
}

// openCustomersAtMode is wireCustomersAtMode that also returns why the
// section is off, so boot can tell a colony.db another process still holds
// (store.ErrLocked, #22690) from a store that will not open at all.
func openCustomersAtMode(dataDir, graphDir string, mode customers.StoreMode, resolvers customers.Resolvers, logger *slog.Logger) (*customersDashboard, func(), error) {
	if mode != customers.StoreColonyOnly && customersOnlyInColony(dataDir) {
		// The data lives only in colony.db and nothing writes it back any
		// more: starting here would begin an empty people.json. The way out
		// is hive colony export.
		if logger != nil {
			logger.Error("[customers] people.json is in colony.db only; the Customers section is off outside the colony store")
		}
		return nil, nil, nil
	}
	store, err := customers.Open(dataDir, nil)
	if err != nil {
		if logger != nil {
			logger.Error("[customers] people store unavailable; the Customers section is off", "error", err)
		}
		return nil, nil, err
	}
	colony, err := customers.AttachColony(store, mode, logger)
	if err != nil && mode == customers.StoreColonyOnly {
		// In colony-only there may be no people.json: running on json now
		// would start an empty one, which the next colony-only boot would
		// then take as the truth. The section stays off instead.
		logColonyOnlyOpenFailure(logger, err)
		return nil, nil, err
	}
	if mode == customers.StoreColonyOnly {
		customersColonyLockLogged.Store(false)
	}
	if err != nil {
		colony = nil
		if logger != nil {
			logger.Error("[customers] colony store unavailable; Customers stays on people.json",
				"mode", string(mode), "error", err)
		}
	}
	if colony != nil {
		logCustomersColonyParity(store, logger, true)
	}
	// The index holds the edges. Without it the store still works, so a
	// failure here is logged and not fatal.
	index, err := customers.OpenIndex(graphDir)
	if err != nil {
		index = nil
		if logger != nil {
			logger.Warn("[customers] edge index unavailable; profiles show no activity", "error", err)
		}
	}
	if logger != nil {
		logger.Info("[customers] people store opened", "file", store.Path(), "index", index != nil)
	}
	stop := func() {
		if index != nil {
			_ = index.Close()
		}
		_ = colony.Close()
	}
	svc := customers.NewService(store, index, resolvers)
	graph, err := gql.New(svc, gql.Limits{})
	if err != nil {
		graph = nil
		if logger != nil {
			logger.Error("[customers] graph endpoint unavailable", "error", err)
		}
	}
	return &customersDashboard{svc: svc, graph: graph, logger: logger}, stop, nil
}

// customersColonyLockLogged is set once a locked colony.db has been logged
// and cleared when a colony-only open succeeds (#22858).
var customersColonyLockLogged atomic.Bool

// logColonyOnlyOpenFailure logs a colony-only open that failed. A colony.db
// another process still holds (store.ErrLocked, as the old pod during a
// rollout) is transient and retried, so it is logged at Info once until an
// open succeeds (#22858); any other failure stays an Error.
func logColonyOnlyOpenFailure(logger *slog.Logger, err error) {
	if logger == nil {
		return
	}
	if errors.Is(err, cstore.ErrLocked) {
		if !customersColonyLockLogged.Swap(true) {
			logger.Info("[customers] colony.db locked by another process (transient); the Customers section is off until it opens",
				"error", err)
		}
		return
	}
	logger.Error("[customers] colony-only store unavailable; the Customers section is off until it opens",
		"error", err)
}

// logCustomersColonyParity logs the colony parity check: counts only, never
// a value. A clean check after a sweep is logged at debug level.
func logCustomersColonyParity(store *customers.Store, logger *slog.Logger, boot bool) {
	if logger == nil || store == nil || store.Colony() == nil {
		return
	}
	p, err := store.ColonyParity()
	if err != nil {
		logger.Warn("[customers] colony parity check failed", "error", err)
		return
	}
	args := []any{"mode", string(p.Mode), "json_people", p.JSONPeople, "colony_people", p.ColonyPeople,
		"json_identities", p.JSONIdentities, "colony_identities", p.ColonyIdent, "facts_user", p.FactsUser,
		"facts_hub_shared", p.FactsHubShared, "facts_enrichment", p.FactsEnrichment, "mismatches", p.Mismatches,
		"write_failures", p.Failures}
	if boot || p.Mismatches > 0 || p.Failures > 0 {
		logger.Info("[customers] colony parity", args...)
		return
	}
	logger.Debug("[customers] colony parity", args...)
}

// customersError maps a store error onto the dashboard's sentinels, which
// pick the HTTP status.
func customersError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, customers.ErrNotFound):
		return fmt.Errorf("%w: %v", dashboard.ErrCustomerNotFound, err)
	case errors.Is(err, customers.ErrInvalid):
		return fmt.Errorf("%w: %v", dashboard.ErrCustomerInvalid, err)
	case errors.Is(err, customers.ErrConflict):
		return fmt.Errorf("%w: %v", dashboard.ErrCustomerConflict, err)
	case errors.Is(err, customers.ErrForbidden):
		return fmt.Errorf("%w: %v", dashboard.ErrCustomerForbidden, err)
	default:
		return err
	}
}

func customersViewer(v dashboard.CustomersViewer) customers.Viewer {
	return customers.Viewer{User: v.User, Full: v.Full, Owner: v.Owner}
}

func customerResult(view customers.PersonView, err error) (dashboard.CustomerResult, error) {
	if err != nil {
		return dashboard.CustomerResult{}, customersError(err)
	}
	return dashboard.CustomerResult{View: view, ID: view.ID, Me: view.Me}, nil
}

// customersList is GET /api/customers.
type customersList struct {
	Enabled bool `json:"enabled"`
	customers.ListView
}

func (c *customersDashboard) List(v dashboard.CustomersViewer) (any, error) {
	out, err := c.svc.List(customersViewer(v))
	if err != nil {
		return nil, customersError(err)
	}
	return customersList{Enabled: true, ListView: out}, nil
}

func (c *customersDashboard) Get(v dashboard.CustomersViewer, id string) (dashboard.CustomerResult, error) {
	return customerResult(c.svc.Get(customersViewer(v), id))
}

func (c *customersDashboard) Add(v dashboard.CustomersViewer, req dashboard.CustomerAddRequest) (dashboard.CustomerResult, error) {
	ids := make([]customers.Identity, 0, len(req.Identities))
	for _, i := range req.Identities {
		ids = append(ids, customers.Identity{Kind: customers.IdentityKind(i.Kind), Value: i.Value})
	}
	return customerResult(c.svc.Add(customersViewer(v), req.Name, ids))
}

func (c *customersDashboard) Edit(v dashboard.CustomersViewer, id string, req dashboard.CustomerEditRequest) (dashboard.CustomerResult, error) {
	return customerResult(c.svc.Edit(customersViewer(v), id, customers.Edit{
		Op: req.Op, Name: req.Name, Notes: req.Notes, Kind: req.Kind, Value: req.Value, Key: req.Key,
		Tag: req.Tag, State: req.State, GoalID: req.GoalID, Text: req.Text, Level: req.Level, Field: req.Field,
	}))
}

func (c *customersDashboard) Forget(v dashboard.CustomersViewer, id string) (int, error) {
	n, err := c.svc.Forget(customersViewer(v), id)
	return n, customersError(err)
}

func (c *customersDashboard) Accept(v dashboard.CustomersViewer, suggestionID string) (dashboard.CustomerResult, error) {
	ident, found := c.suggestedIdentity(suggestionID)
	res, err := customerResult(c.svc.Accept(customersViewer(v), suggestionID))
	if err == nil {
		c.searchOnAccept(res.ID, ident, found)
		c.hubImportOnAccept(res.ID)
		c.profileFillOnAccept(res.ID)
	}
	return res, err
}

func (c *customersDashboard) Dismiss(v dashboard.CustomersViewer, suggestionID string) error {
	return customersError(c.svc.Dismiss(customersViewer(v), suggestionID))
}

// Graph is POST /api/graph: one read-only GraphQL query as the viewer.
func (c *customersDashboard) Graph(ctx context.Context, v dashboard.CustomersViewer, req dashboard.CustomerGraphRequest) (dashboard.CustomerGraphResult, error) {
	if c.graph == nil {
		return dashboard.CustomerGraphResult{}, dashboard.ErrCustomerUnavailable
	}
	res := c.graph.Exec(ctx, customersViewer(v), req.Query, req.OperationName, req.Variables)
	return dashboard.CustomerGraphResult{Body: res.Body, Nodes: res.Nodes, Errors: res.Errors}, nil
}

func (c *customersDashboard) AnswerHint(v dashboard.CustomersViewer, hintID string, same bool) (dashboard.CustomerResult, error) {
	return customerResult(c.svc.AnswerHint(customersViewer(v), hintID, same))
}

// meetingsPeople holds the people directory the meeting persona reads. The
// persona is built before customers are wired, so it asks at call time.
var meetingsPeople atomic.Pointer[customersPeopleDirectory]

func meetingsPeopleDirectory() betty.PeopleDirectory {
	if d := meetingsPeople.Load(); d != nil {
		return d
	}
	return nil
}

// customersPeopleDirectory answers the persona's "who is this?" from the
// customers service. The persona speaks in a room, so the directory hands
// over only what customers.PeopleBriefs allows: a name, tags and confirmed
// goals.
type customersPeopleDirectory struct{ svc *customers.Service }

// Find implements betty.PeopleDirectory.
func (d *customersPeopleDirectory) Find(terms []string, limit int) []betty.PersonBrief {
	var out []betty.PersonBrief
	for _, b := range d.svc.PeopleBriefs(terms, limit) {
		out = append(out, betty.PersonBrief{Name: b.Name, Tags: b.Tags, Goals: b.Goals})
	}
	return out
}

// installCustomersAgentContext hands the customers service to the two
// places agents and the persona read it: the kick prompt and the persona's
// retrievers. Neither can query the store; they receive a bounded slice. It
// also installs the enumeration's end-user lookup (github.EndUserAuthor),
// which stamps Issue.EndUser so an end-user customer's issue is ordered
// ahead of ordinary work and marked in the activity monitor.
func installCustomersAgentContext(c *customersDashboard, setKickLookup func(scheduler.CustomerContextLookup)) {
	if c == nil {
		meetingsPeople.Store(nil)
		github.SetEndUserResolver(nil)
		if setKickLookup != nil {
			setKickLookup(nil)
		}
		return
	}
	meetingsPeople.Store(&customersPeopleDirectory{svc: c.svc})
	github.SetEndUserResolver(c.svc.IsEndUser)
	if setKickLookup != nil {
		setKickLookup(c.svc.KickContext)
	}
}

func (c *customersDashboard) AcceptInto(v dashboard.CustomersViewer, suggestionID, into string) (dashboard.CustomerResult, error) {
	ident, found := c.suggestedIdentity(suggestionID)
	res, err := customerResult(c.svc.AcceptInto(customersViewer(v), suggestionID, into))
	if err == nil {
		c.searchOnAccept(res.ID, ident, found)
		c.hubImportOnAccept(res.ID)
		c.profileFillOnAccept(res.ID)
	}
	return res, err
}

func (c *customersDashboard) Merge(v dashboard.CustomersViewer, id, from string) (dashboard.CustomerResult, error) {
	return customerResult(c.svc.Merge(customersViewer(v), id, from))
}

func (c *customersDashboard) Unmerge(v dashboard.CustomersViewer, id, from string) (dashboard.CustomerResult, error) {
	return customerResult(c.svc.Unmerge(customersViewer(v), id, from))
}

func (c *customersDashboard) Split(v dashboard.CustomersViewer, id string, keys []string, name string) (dashboard.CustomerResult, error) {
	return customerResult(c.svc.Split(customersViewer(v), id, keys, name))
}

func (c *customersDashboard) Export(v dashboard.CustomersViewer, id string) (any, error) {
	out, err := c.svc.Export(customersViewer(v), id)
	if err != nil {
		return nil, customersError(err)
	}
	return out, nil
}

// CustomerAggregate implements the focused Customers widget's derived
// aggregate source (RFC #22969 S-51 follow-up). It maps pkg/customers.Stats —
// numbers and distributions only — onto the dashboard's wire shape; no name,
// identity, domain or repository crosses the boundary.
func (c *customersDashboard) CustomerAggregate() (dashboard.CustomerAggregate, bool) {
	if c == nil || c.svc == nil {
		return dashboard.CustomerAggregate{}, false
	}
	st := c.svc.Stats()
	return dashboard.CustomerAggregate{
		Total:              st.Total,
		New7d:              st.New7d,
		New30d:             st.New30d,
		Previous30d:        st.Previous30d,
		Active7d:           st.Active7d,
		Active30d:          st.Active30d,
		ByTag:              st.ByTag,
		Satisfaction:       st.Satisfaction,
		PendingSuggestions: st.PendingSuggestions,
		Sparkline:          st.NewPerDay,
	}, true
}

// customersOnlyInColony reports a data directory whose people.json is gone
// while colony.db is there: after the colony-only migration it holds the
// only copy.
func customersOnlyInColony(dataDir string) bool {
	// #nosec G703 -- dataDir is the hive's configured data directory joined with a
	// fixed file name, not request input; it is only stat'd for existence.
	if _, err := os.Stat(filepath.Join(dataDir, customers.FileName)); !errors.Is(err, os.ErrNotExist) {
		return false
	}
	// #nosec G703 -- configured data directory plus a fixed file name; stat only.
	_, err := os.Stat(filepath.Join(dataDir, customers.ColonyFileName))
	return err == nil
}
