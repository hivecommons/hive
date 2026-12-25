package hub

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/dashboard/skin"
)

// Golden API shapes for the skin marketplace (hivecommons/hive#26996).
//
// The docs storefront (hivecommons/docs) vendors testdata/skinmarket/ at a
// pinned v6 tag and reads these files in its storefront API and session
// tests, the same way it vendors pkg/dashboard/skin/skin.schema.json. A
// change to what these handlers serve therefore shows up as a golden diff
// in the hive PR that makes it, not as a broken live storefront
// (hivecommons/docs#939, #940, #943). Reshaping or renaming the files is
// fine between tags; docs only sees its pin.
//
// Every read golden is the served body, indented. requests.golden records
// the write requests the storefront makes (method, path, the headers it
// sets, body) together with the status and body the hub answers; the test
// replays each one through the real routes. UPDATE_GOLDEN=1 rewrites the
// read goldens and the recorded answers.

// skinGoldenNow is the clock the handlers see: the trending decay, the Skin
// of the Week pick and every timestamp a replayed write records. The seeded
// day counters all fall on this date, so every trending decay factor is
// exactly e^0 and the scores stay exact decimals.
var skinGoldenNow = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// skinGoldenSessionUser is the signed-in storefront user of session.golden
// and of every recorded write, so the CSRF token in session.golden is the
// one requests.golden presents.
const skinGoldenSessionUser = "alice"

var (
	// The bundle digest and signature are a hash of, and an Ed25519
	// signature over, the canonical bundle bytes. Any unrelated change to
	// the skin package's canonical form would churn every golden without
	// the API shape changing, so both are checked for their format here
	// (the store tests verify the signature itself) and then replaced by a
	// fixed placeholder.
	skinGoldenDigestRE    = regexp.MustCompile(`"digest":"sha256:[0-9a-f]{64}"`)
	skinGoldenSignatureRE = regexp.MustCompile(`"signature":"[A-Za-z0-9+/_=-]{40,}"`)
)

const (
	skinGoldenDigest    = `"digest":"sha256:<normalized>"`
	skinGoldenSignature = `"signature":"<normalized>"`
)

// skinGoldenAt is a fixed seeding instant.
func skinGoldenAt(month time.Month, day, hour, minute int) time.Time {
	return time.Date(2026, month, day, hour, minute, 0, 0, time.UTC)
}

// skinGoldenSkin is a validating, compiling skin document (mktPreviewSkin)
// under another id.
func skinGoldenSkin(t *testing.T, id, name, version, author, description, remixOf string) *skin.Skin {
	t.Helper()
	sk := mktPreviewSkin(t, version)
	sk.Metadata.ID = id
	sk.Metadata.Name = name
	sk.Metadata.Author = author
	sk.Metadata.Description = description
	sk.Metadata.RemixOf = remixOf
	return sk
}

// skinGoldenHub seeds the deterministic catalogue every golden reads:
//
//   - clubanderson/honey-amp in three versions whose semver order (1.0.0 <
//     1.2.0 < 1.10.0) differs from their string order, on stable, candidate
//     and edge;
//   - someuser/ember-remix, a remix of honey-amp@1.0.0;
//   - two installs, one download, three votes and three ratings, all on
//     skinGoldenNow's date.
func skinGoldenHub(t *testing.T) *HubServer {
	t.Helper()
	// Pin every env knob these answers read, so a CI runner's environment
	// cannot leak into a golden.
	t.Setenv(hubSkinsGalleryURLEnv, "")
	t.Setenv(skinBlockedWordsEnv, "")
	t.Setenv(skinStorefrontOriginEnv, "")
	oldNow := skinMarketplaceNow
	skinMarketplaceNow = func() time.Time { return skinGoldenNow }
	t.Cleanup(func() { skinMarketplaceNow = oldNow })

	s := skinTestHub(t)
	mkUser(t, "alice")
	mkUser(t, "bob")
	st := s.skinMarketplace()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	publish := func(sk *skin.Skin, by string, at time.Time) {
		t.Helper()
		_, _, err := st.Publish(sk, by, at, "")
		must(err)
	}

	const honeyDesc = "Warm amber on near-black."
	publish(skinGoldenSkin(t, "clubanderson/honey-amp", "Honey Amp", "1.0.0", "clubanderson", honeyDesc, ""),
		"clubanderson", skinGoldenAt(time.November, 20, 9, 0))
	must(st.Promote("clubanderson", "honey-amp", "1.0.0", "clubanderson", skinGoldenAt(time.November, 21, 9, 0)))
	must(st.Promote("clubanderson", "honey-amp", "1.0.0", "clubanderson", skinGoldenAt(time.November, 24, 9, 0)))
	publish(skinGoldenSkin(t, "clubanderson/honey-amp", "Honey Amp", "1.2.0", "clubanderson", honeyDesc, ""),
		"clubanderson", skinGoldenAt(time.November, 25, 9, 0))
	must(st.Promote("clubanderson", "honey-amp", "1.2.0", "clubanderson", skinGoldenAt(time.November, 26, 9, 0)))
	publish(skinGoldenSkin(t, "clubanderson/honey-amp", "Honey Amp", "1.10.0", "clubanderson", honeyDesc, ""),
		"clubanderson", skinGoldenAt(time.November, 28, 9, 0))
	publish(skinGoldenSkin(t, "someuser/ember-remix", "Ember Remix", "1.0.0", "someuser",
		"Honey Amp, turned up to ember.", "clubanderson/honey-amp@1.0.0"),
		"someuser", skinGoldenAt(time.November, 29, 9, 0))

	must(st.RecordInstalls(mktTestHive, []skinInstallReport{{ID: "clubanderson/honey-amp", Version: "1.0.0"}}, nil, nil,
		skinGoldenAt(time.December, 1, 7, 0)))
	must(st.RecordInstalls("hive-golden-b", []skinInstallReport{{ID: "clubanderson/honey-amp", Version: "1.2.0"}}, nil, nil,
		skinGoldenAt(time.December, 1, 7, 5)))
	_, err := st.RecordDownload("someuser", "ember-remix", "1.0.0", "golden-ip", skinGoldenAt(time.December, 1, 7, 30))
	must(err)

	must(st.Vote("clubanderson", "honey-amp", "alice", true, skinGoldenAt(time.December, 1, 8, 0)))
	must(st.Vote("clubanderson", "honey-amp", "bob", true, skinGoldenAt(time.December, 1, 8, 1)))
	must(st.Vote("someuser", "ember-remix", "alice", true, skinGoldenAt(time.December, 1, 8, 2)))

	// The last seeding write stamps the index's generatedAt.
	must(st.Rate("clubanderson", "honey-amp", "alice", 5, "lovely", skinGoldenAt(time.December, 1, 8, 10)))
	must(st.Rate("clubanderson", "honey-amp", "bob", 4, "", skinGoldenAt(time.December, 1, 8, 11)))
	must(st.Rate("someuser", "ember-remix", "alice", 3, "Warm, but busy.", skinGoldenAt(time.December, 1, 8, 12)))
	return s
}

// skinGoldenDo serves one request through every route the storefront
// calls: the marketplace routes and the spotlight routes.
func skinGoldenDo(s *HubServer, req *http.Request) (int, []byte) {
	s.mux = http.NewServeMux()
	s.registerSkinMarketplaceRoutes()
	s.registerSkinSpotlightRoutes()
	rec := skinPreviewDo(s, req)
	return rec.Code, rec.Body.Bytes()
}

// skinGoldenNormalize compacts a served body and replaces the bundle
// digests and signatures with fixed placeholders. A digest or signature of
// an unexpected format is left as served, so it shows up as a golden diff.
func skinGoldenNormalize(t *testing.T, body []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := json.Compact(&buf, body); err != nil {
		t.Fatalf("served body is not JSON: %v\n%s", err, body)
	}
	out := skinGoldenDigestRE.ReplaceAll(buf.Bytes(), []byte(skinGoldenDigest))
	return skinGoldenSignatureRE.ReplaceAll(out, []byte(skinGoldenSignature))
}

// skinGoldenIndent renders a normalized body the way the golden files are
// written: two-space indent, served key order, trailing newline.
func skinGoldenIndent(t *testing.T, compact []byte) string {
	t.Helper()
	var buf bytes.Buffer
	if err := json.Indent(&buf, compact, "", "  "); err != nil {
		t.Fatal(err)
	}
	return buf.String() + "\n"
}

// TestSkinMarketplaceGoldenReads pins the bodies of every read the docs
// storefront makes.
func TestSkinMarketplaceGoldenReads(t *testing.T) {
	s := skinGoldenHub(t)
	cases := []struct {
		golden, target, session string
	}{
		{"list", "/api/marketplace/skins", ""},
		{"list-new", "/api/marketplace/skins?sort=new", ""},
		{"detail", "/api/marketplace/skins/clubanderson/honey-amp", ""},
		{"detail-remix", "/api/marketplace/skins/someuser/ember-remix", ""},
		{"reviews", "/api/marketplace/skins/clubanderson/honey-amp/reviews", ""},
		{"session", "/api/marketplace/skins/session", skinGoldenSessionUser},
		{"week", "/api/skins/week", ""},
	}
	for _, tc := range cases {
		t.Run(tc.golden, func(t *testing.T) {
			req := skinReq(http.MethodGet, tc.target, "")
			if tc.session != "" {
				req = skinUserReq(http.MethodGet, tc.target, "", tc.session)
			}
			code, body := skinGoldenDo(s, req)
			if code != http.StatusOK {
				t.Fatalf("GET %s = %d: %s", tc.target, code, body)
			}
			checkGolden(t, "skinmarket/"+tc.golden, skinGoldenIndent(t, skinGoldenNormalize(t, body)))
		})
	}

	// The session golden's token is the one the hub mints for that user,
	// so the storefront can present it exactly as requests.golden does.
	_, body := skinGoldenDo(s, skinUserReq(http.MethodGet, "/api/marketplace/skins/session", "", skinGoldenSessionUser))
	var sess struct {
		CSRF string `json:"csrf"`
	}
	if err := json.Unmarshal(body, &sess); err != nil {
		t.Fatal(err)
	}
	if want := s.skinCSRFToken(skinGoldenSessionUser); sess.CSRF != want {
		t.Errorf("session csrf = %q, want %q", sess.CSRF, want)
	}
}

// skinGoldenRequests is the shape of testdata/skinmarket/requests.golden.
type skinGoldenRequests struct {
	Notes    string               `json:"notes"`
	Requests []skinGoldenRecorded `json:"requests"`
}

// skinGoldenRecorded is one write the storefront makes and the answer it
// gets. Session names the signed-in hub user whose session cookie the
// browser carries (credentials: "include"); the cookie itself is minted
// per run, so it is not recorded.
type skinGoldenRecorded struct {
	Name     string            `json:"name"`
	Session  string            `json:"session"`
	Method   string            `json:"method"`
	Path     string            `json:"path"`
	Headers  map[string]string `json:"headers"`
	Body     json.RawMessage   `json:"body,omitempty"`
	Status   int               `json:"status"`
	Response json.RawMessage   `json:"response"`
}

// TestSkinMarketplaceGoldenWrites replays every recorded storefront write
// through the real routes, in order, on the seeded catalogue: each must be
// accepted with the recorded status and answer.
func TestSkinMarketplaceGoldenWrites(t *testing.T) {
	s := skinGoldenHub(t)
	path := filepath.Join("testdata", "skinmarket", "requests.golden")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var file skinGoldenRequests
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	want := map[string]bool{
		"POST /api/marketplace/skins":                               false,
		"PUT /api/marketplace/skins/clubanderson/honey-amp/rating":  false,
		"PUT /api/marketplace/skins/clubanderson/honey-amp/vote":    false,
		"DELETE /api/marketplace/skins/clubanderson/honey-amp/vote": false,
		"POST /api/marketplace/skins/clubanderson/honey-amp/report": false,
	}
	changed := false
	for i := range file.Requests {
		rq := &file.Requests[i]
		route := rq.Method + " " + rq.Path
		if _, ok := want[route]; !ok {
			t.Errorf("%s: unexpected recorded route %s", rq.Name, route)
			continue
		}
		want[route] = true
		// The token the storefront presents is the one /session handed it.
		if tok := s.skinCSRFToken(rq.Session); rq.Headers["X-Hive-CSRF"] != tok {
			t.Errorf("%s: recorded X-Hive-CSRF = %q, want the session token %q", rq.Name, rq.Headers["X-Hive-CSRF"], tok)
		}
		// skinUserReq attaches the session cookie and the Origin a browser
		// sends from a hub-accepted origin (isCSRFSafe); everything else
		// comes from the recording.
		req := skinUserReq(rq.Method, rq.Path, string(rq.Body), rq.Session)
		for k, v := range rq.Headers {
			req.Header.Set(k, v)
		}
		code, body := skinGoldenDo(s, req)
		got := skinGoldenNormalize(t, body)
		var recorded bytes.Buffer
		if len(rq.Response) > 0 {
			if err := json.Compact(&recorded, rq.Response); err != nil {
				t.Fatalf("%s: recorded response: %v", rq.Name, err)
			}
		}
		if code != rq.Status || !bytes.Equal(got, recorded.Bytes()) {
			if os.Getenv("UPDATE_GOLDEN") == "1" {
				rq.Status = code
				rq.Response = json.RawMessage(append([]byte(nil), got...))
				changed = true
				continue
			}
			t.Errorf("%s: %s = %d %s, recorded %d %s (UPDATE_GOLDEN=1 to accept)",
				rq.Name, route, code, got, rq.Status, recorded.Bytes())
		}
	}
	for route, seen := range want {
		if !seen {
			t.Errorf("requests.golden records no %s", route)
		}
	}
	if changed {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(file); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestSkinMarketplaceGoldenFileSet: docs vendors the directory as a whole,
// so a golden nothing writes any more must not linger in it.
func TestSkinMarketplaceGoldenFileSet(t *testing.T) {
	entries, err := os.ReadDir(filepath.Join("testdata", "skinmarket"))
	if err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{
		"list.golden": true, "list-new.golden": true, "detail.golden": true, "detail-remix.golden": true,
		"reviews.golden": true, "session.golden": true, "week.golden": true, "requests.golden": true,
	}
	for _, e := range entries {
		if !known[e.Name()] && !strings.HasPrefix(e.Name(), ".") {
			t.Errorf("testdata/skinmarket/%s is not written by any golden test", e.Name())
		}
	}
}
