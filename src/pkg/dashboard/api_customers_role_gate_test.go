package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The customers role gate: customer information - lists, names, counts, hint
// answers, graph nodes, widget aggregates - is visible only to the verified
// owner, mergers and read-write users. Everyone else gets the same bare 403
// on every route, and the widget panel serves its empty fallback. A false
// deny (an allowed role refused) is as bad as a leak, so the allowed side is
// pinned here too.

// Callers below the gate that are not the plain read role: an unrecognized
// "view-only" tier and a request with no role header at all.
var (
	custViewOnly = customersWho{"view-only", "vera", "view-only", false}
	custNoRole   = customersWho{"no role", "nora", "", false}
)

// gateCustomersRoutes is every customers route, the graph and the two
// enrichment endpoints, with the bodies a happy-path call would carry.
var gateCustomersRoutes = []customersRoute{
	custList, custAdd, custGetMe, custGetOther, custEditMe, custEditOther, custForget,
	custAccept, custAttach, custDismiss, custHint, custMerge, custUnmerge, custSplit, custExport,
	{http.MethodPost, "/api/customers/p_other/refresh-profile", `{}`},
	{http.MethodPost, "/api/customers/refresh-profiles", `{}`},
	{http.MethodGet, "/api/customers/enrichment/settings", ""},
	{http.MethodPost, "/api/customers/enrichment/settings", `{"crowddev_token":"t"}`},
	{http.MethodPost, "/api/graph", graphBody},
}

// TestCustomersRoleGateFailsClosed: the read role, a view-only role, a
// request with no role and an unverified owner are refused on every
// customers surface, the enrichment routes and the graph included, and no
// refusal body carries customer data. (A "read" POST is stopped by
// roleEnforcement's read-only write gate before the handler; its refusal is
// checked here too, and the handler-level uniformity in the test below uses
// the callers that reach the handler.)
func TestCustomersRoleGateFailsClosed(t *testing.T) {
	s, _ := apiServer(t)
	for _, who := range []customersWho{custRead, custViewOnly, custNoRole, custNamelessRO, custFakeOwner} {
		for _, r := range gateCustomersRoutes {
			t.Run(r.method+" "+r.path+" as "+who.name, func(t *testing.T) {
				fake := &fakeCustomersService{}
				s.SetCustomersService(fake)
				rec := customersDo(s, who, r.method, r.path, r.body)
				if rec.Code != http.StatusForbidden {
					t.Fatalf("status = %d, want 403; body %s", rec.Code, rec.Body.String())
				}
				if len(fake.calls) != 0 {
					t.Fatalf("a refused request reached the service: %v", fake.calls)
				}
				// Whatever answered, the refusal names nobody the store
				// holds: no user, id, count or route.
				for _, leak := range []string{"reed", "rita", "vera", "nora", "olivia", "p_other", "p_me", "p_new", "s_1", "h_1", "42"} {
					if strings.Contains(rec.Body.String(), leak) {
						t.Fatalf("the refusal mentions %q: %s", leak, rec.Body.String())
					}
				}
			})
		}
	}
}

// TestCustomersRoleGateRefusalIsUniform: the handler's 403 over the whole
// surface is one bare message, byte-identical on every route. The read role
// is walked over the GET routes (its POSTs are answered earlier by the
// read-only write gate); the view-only and no-role callers reach the handler
// on every route.
func TestCustomersRoleGateRefusalIsUniform(t *testing.T) {
	s, _ := apiServer(t)
	s.SetCustomersService(&fakeCustomersService{})
	walk := func(who customersWho, routes []customersRoute) {
		t.Helper()
		var bodies []string
		for _, r := range routes {
			rec := customersDo(s, who, r.method, r.path, r.body)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("%s %s as %s = %d, want 403", r.method, r.path, who.name, rec.Code)
			}
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("as %s the 403 body is not JSON: %s", who.name, rec.Body.String())
			}
			// jsonError's ok flag and the one bare message, nothing else.
			if len(body) != 2 || body["ok"] != false || body["error"] != customersAccessDenied {
				t.Fatalf("as %s the 403 body = %s, want the one bare %q", who.name, rec.Body.String(), customersAccessDenied)
			}
			bodies = append(bodies, rec.Body.String())
		}
		for i, b := range bodies[1:] {
			if b != bodies[0] {
				t.Fatalf("as %s route %d answers a different 403 body: %s vs %s", who.name, i+1, b, bodies[0])
			}
		}
	}
	var gets []customersRoute
	for _, r := range gateCustomersRoutes {
		if r.method == http.MethodGet {
			gets = append(gets, r)
		}
	}
	walk(custRead, gets)
	walk(custViewOnly, gateCustomersRoutes)
	walk(custNoRole, gateCustomersRoutes)
}

// TestCustomersRoleGateAdmitsOwnerMergerReadWrite: the allowed roles are
// not falsely denied; the list answers the full view.
func TestCustomersRoleGateAdmitsOwnerMergerReadWrite(t *testing.T) {
	s, _ := apiServer(t)
	for _, who := range []customersWho{custOwner, custMerger, custReadWrite} {
		fake := &fakeCustomersService{}
		s.SetCustomersService(fake)
		for _, r := range []customersRoute{custList, custGetMe, custGetOther} {
			rec := customersDo(s, who, r.method, r.path, r.body)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s %s as %s = %d: %s", r.method, r.path, who.name, rec.Code, rec.Body.String())
			}
		}
		if len(fake.calls) != 3 {
			t.Fatalf("as %s the service saw %v, want list and two gets", who.name, fake.calls)
		}
		for _, call := range fake.calls {
			if !strings.Contains(call, "full=true") {
				t.Fatalf("as %s the service saw a non-full viewer: %s", who.name, call)
			}
		}
		var list map[string]any
		if err := json.Unmarshal(customersDo(s, who, http.MethodGet, "/api/customers", "").Body.Bytes(), &list); err != nil {
			t.Fatalf("list body: %v", err)
		}
		if list["enabled"] != true || list["full"] != true {
			t.Fatalf("as %s the list = %v, want the full view", who.name, list)
		}
	}
}

// fakeCustomersAggregate is the customers fake plus the widget panel's
// aggregate source, seeded with numbers a leak would carry.
type fakeCustomersAggregate struct {
	fakeCustomersService
}

func (f *fakeCustomersAggregate) CustomerAggregate() (CustomerAggregate, bool) {
	return CustomerAggregate{
		Total: 42, New7d: 3, New30d: 7, Previous30d: 5, Active7d: 4, Active30d: 9,
		ByTag: map[string]int{"vip": 2}, Satisfaction: map[string]int{"satisfied": 6},
		PendingSuggestions: 1, Sparkline: []int{1, 2, 3},
	}, true
}

// TestCustomersWidgetPanelOmitsDataBelowReadWrite: the customers widget
// panel is aggregate-only, but its numbers are customer information. Below
// read-write the panel answers its empty fallback (not a 403, so one denied
// panel does not blank the widget set) and carries no numbers at all; the
// allowed roles get the real aggregate.
func TestCustomersWidgetPanelOmitsDataBelowReadWrite(t *testing.T) {
	s, _ := apiServer(t)
	s.SetCustomersService(&fakeCustomersAggregate{})
	for _, who := range []customersWho{custRead, custViewOnly, custNoRole, custFakeOwner} {
		rec := customersDo(s, who, http.MethodGet, widgetCustomersPath, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s as %s = %d: %s", widgetCustomersPath, who.name, rec.Code, rec.Body.String())
		}
		var agg CustomerAggregate
		if err := json.Unmarshal(rec.Body.Bytes(), &agg); err != nil {
			t.Fatalf("as %s the panel body: %v", who.name, err)
		}
		if agg.Total != 0 || agg.New7d != 0 || agg.New30d != 0 || agg.Active7d != 0 || agg.Active30d != 0 ||
			agg.PendingSuggestions != 0 || len(agg.ByTag) != 0 || len(agg.Satisfaction) != 0 || len(agg.Sparkline) != 0 {
			t.Fatalf("as %s the panel served customer numbers: %s", who.name, rec.Body.String())
		}
		if !agg.Derived {
			t.Fatalf("as %s the fallback is not labelled derived: %s", who.name, rec.Body.String())
		}
		for _, leak := range []string{"42", "vip", "satisfied"} {
			if strings.Contains(rec.Body.String(), leak) {
				t.Fatalf("as %s the panel body leaks %q: %s", who.name, leak, rec.Body.String())
			}
		}
	}
	for _, who := range []customersWho{custOwner, custMerger, custReadWrite} {
		rec := customersDo(s, who, http.MethodGet, widgetCustomersPath, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s as %s = %d: %s", widgetCustomersPath, who.name, rec.Code, rec.Body.String())
		}
		var agg CustomerAggregate
		if err := json.Unmarshal(rec.Body.Bytes(), &agg); err != nil || agg.Total != 42 {
			t.Fatalf("as %s the panel = %s, want the real aggregate", who.name, rec.Body.String())
		}
	}
}

// TestCustomersWidgetTokenGetsDerivedAggregate: the widget token
// authenticates as the read role, but the customers widget panel is an
// aggregate-only surface the owner's sharing rule permits. The token receives
// the derived aggregate (counts only, no names/domains), while a regular
// read-role session still gets the empty fallback.
func TestCustomersWidgetTokenGetsDerivedAggregate(t *testing.T) {
	s := serverWithWidgetToken(t)
	s.SetCustomersService(&fakeCustomersAggregate{})
	token := mintWidgetTokenAsOwner(t, s)["token"].(string)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, widgetCustomersPath, nil)
	req.Header.Set(widgetTokenHeader, token)
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s with the widget token = %d: %s", widgetCustomersPath, rec.Code, rec.Body.String())
	}
	var agg CustomerAggregate
	if err := json.Unmarshal(rec.Body.Bytes(), &agg); err != nil {
		t.Fatalf("widget token response not JSON: %v", err)
	}
	// Widget token gets the real aggregate numbers.
	if agg.Total != 42 || agg.New30d != 7 || len(agg.ByTag) == 0 {
		t.Fatalf("widget token did not get aggregate: %s", rec.Body.String())
	}
	// But no names, domains or per-person rows — the payload is strictly
	// aggregate. The fake aggregate seeds ByTag and Satisfaction maps; verify
	// they are present (the widget only renders counts).
	if agg.ByTag["vip"] != 2 || agg.Satisfaction["satisfied"] != 6 {
		t.Fatalf("aggregate maps missing: %s", rec.Body.String())
	}
}

// TestLinuxWidgetKeyGetsDerivedAggregate: a Linux widget key (created for the
// customers panel) authenticates as the read role with a widget-key:<id>
// identity. Like the widget token, it receives the derived aggregate while
// a regular read-role session still gets the empty fallback.
func TestLinuxWidgetKeyGetsDerivedAggregate(t *testing.T) {
	s := serverWithWidgetKeys(t)
	s.SetCustomersService(&fakeCustomersAggregate{})
	keys := createTestWidgetKeys(t, 1, "customers")
	token := keys[0].Token

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, widgetCustomersPath, nil)
	req.Header.Set(widgetTokenHeader, token)
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s with a Linux widget key = %d: %s", widgetCustomersPath, rec.Code, rec.Body.String())
	}
	var agg CustomerAggregate
	if err := json.Unmarshal(rec.Body.Bytes(), &agg); err != nil {
		t.Fatalf("Linux widget key response not JSON: %v", err)
	}
	if agg.Total != 42 || agg.New30d != 7 || len(agg.ByTag) == 0 {
		t.Fatalf("Linux widget key did not get aggregate: %s", rec.Body.String())
	}
	if agg.ByTag["vip"] != 2 || agg.Satisfaction["satisfied"] != 6 {
		t.Fatalf("aggregate maps missing: %s", rec.Body.String())
	}
}
