package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/hivectl"
)

type fakeRegistrar struct {
	calls        []string
	result       hubRegistration
	err          error
	errorsByBase map[string]error
	clients      []hivectl.RegistrationClient
}

func (f *fakeRegistrar) Register(_ context.Context, base, user string, client hivectl.RegistrationClient) (hubRegistration, error) {
	f.calls = append(f.calls, base+" "+user)
	f.clients = append(f.clients, client)
	if err := f.errorsByBase[base]; err != nil {
		return hubRegistration{}, err
	}
	return f.result, f.err
}

type fakeReissuer struct {
	calls  []string
	result hubRegistration
	err    error
}

func (f *fakeReissuer) Reissue(_ context.Context, base, token string) (hubRegistration, error) {
	f.calls = append(f.calls, base+" "+token)
	return f.result, f.err
}

type hivesHarness struct {
	dir          string
	store        *hivectl.ProfileStore
	reg          *fakeRegistrar
	reissuer     *fakeReissuer
	out          *bytes.Buffer
	errs         *bytes.Buffer
	in           *bytes.Reader
	githubToken  string
	githubErr    error
	signalResult hivectl.RelaySwitchResult
	signalErr    error
	signalCalls  int
}

// newHivesHarness points `hivectl hives` at a temporary config directory and a
// fake hub, so no test ever touches the developer's real credentials or the
// network.
func newHivesHarness(t *testing.T) *hivesHarness {
	t.Helper()
	dir := t.TempDir()
	h := &hivesHarness{
		dir:   dir,
		store: hivectl.NewProfileStore(dir),
		reg:   &fakeRegistrar{result: hubRegistration{RegistrationToken: "new-token", ContributorID: "contrib_new", Message: "registered"}},
		reissuer: &fakeReissuer{result: hubRegistration{
			RegistrationToken: "reissued-token",
			ContributorID:     "contrib_reissued",
			Message:           "reissued",
		}},
		out:         &bytes.Buffer{},
		errs:        &bytes.Buffer{},
		in:          bytes.NewReader(nil),
		githubToken: "gh-token",
	}
	prev := hivesDepsFor
	hivesDepsFor = func(*commandEnv) (*hivesDeps, error) {
		return &hivesDeps{
			store:      h.store,
			registrar:  h.reg,
			reissuer:   h.reissuer,
			githubUser: func(context.Context) (string, error) { return "octocat", nil },
			githubToken: func(context.Context) (string, error) {
				return h.githubToken, h.githubErr
			},
			signalRelay: func(context.Context, *hivectl.ProfileStore) (hivectl.RelaySwitchResult, error) {
				h.signalCalls++
				return h.signalResult, h.signalErr
			},
			now: func() time.Time { return time.Date(2026, 9, 21, 10, 0, 0, 0, time.UTC) },
		}, nil
	}
	t.Cleanup(func() { hivesDepsFor = prev })
	return h
}

func (h *hivesHarness) run(t *testing.T, stdin string, args ...string) error {
	t.Helper()
	h.out.Reset()
	h.errs.Reset()
	root := NewRootCommand(strings.NewReader(stdin), h.out, h.errs)
	root.SetArgs(args)
	return root.Execute()
}

func (h *hivesHarness) writeEnv(t *testing.T, contents string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(h.dir, "contributor.env"), []byte(contents), 0o600); err != nil {
		t.Fatalf("write contributor.env: %v", err)
	}
}

func (h *hivesHarness) seed(t *testing.T, set *hivectl.ProfileSet) {
	t.Helper()
	if err := h.store.Save(set); err != nil {
		t.Fatalf("seed profiles: %v", err)
	}
}

func (h *hivesHarness) profiles(t *testing.T) *hivectl.ProfileSet {
	t.Helper()
	set, err := h.store.Load()
	if err != nil {
		t.Fatalf("load profiles: %v", err)
	}
	if set == nil {
		t.Fatal("no profiles.yml was written")
	}
	return set
}

func (h *hivesHarness) env(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(h.dir, "contributor.env"))
	if err != nil {
		t.Fatalf("read contributor.env: %v", err)
	}
	return string(data)
}

func twoHives() *hivectl.ProfileSet {
	return &hivectl.ProfileSet{
		Active: "acme",
		Profiles: []hivectl.Profile{
			{Name: "acme", Hub: "wss://acme.example/contribute", ContributorID: "c1", RegistrationToken: "tok-acme"},
			{Name: "other", Hub: "wss://other.example/contribute", ContributorID: "c2", RegistrationToken: "tok-other"},
		},
	}
}

func TestHivesListMarksTheActiveHive(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())

	if err := h.run(t, "", "hives", "list"); err != nil {
		t.Fatalf("hives list: %v", err)
	}
	out := h.out.String()
	for _, want := range []string{"acme", "other", "wss://acme.example/contribute", "c1"} {
		if !strings.Contains(out, want) {
			t.Errorf("hives list output missing %q:\n%s", want, out)
		}
	}
	// The active hive is first and carries the marker; the list order is the
	// order the relay will walk.
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) < 3 || !strings.HasPrefix(lines[1], "*") {
		t.Errorf("active marker not on the first row:\n%s", out)
	}
	if strings.Index(out, "acme") > strings.Index(out, "other") {
		t.Errorf("active hive is not listed first:\n%s", out)
	}
}

func TestHivesListShowsLastSeen(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())
	seen := `{"wss://acme.example/contribute":"2026-09-21T15:04:05Z"}`
	if err := os.WriteFile(h.store.HubsSeenPath(), []byte(seen), 0o600); err != nil {
		t.Fatalf("write hubs-seen: %v", err)
	}

	if err := h.run(t, "", "hives", "list"); err != nil {
		t.Fatalf("hives list: %v", err)
	}
	out := h.out.String()
	if !strings.Contains(out, "LAST SEEN") || !strings.Contains(out, "2026-09-21T15:04:05Z") {
		t.Fatalf("last-seen column missing:\n%s", out)
	}
}

// A token pasted into a terminal or a CI log is a token that has to be
// reissued. No output format may print one.
func TestHivesListNeverPrintsTokens(t *testing.T) {
	for _, format := range []string{"table", "json", "yaml", "jsonl"} {
		t.Run(format, func(t *testing.T) {
			h := newHivesHarness(t)
			h.seed(t, twoHives())
			if err := h.run(t, "", "hives", "list", "-o", format); err != nil {
				t.Fatalf("hives list -o %s: %v", format, err)
			}
			if strings.Contains(h.out.String(), "tok-acme") || strings.Contains(h.out.String(), "tok-other") {
				t.Fatalf("hives list -o %s printed a registration token:\n%s", format, h.out.String())
			}
		})
	}
}

func TestHivesListJSONShape(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())
	if err := h.run(t, "", "hives", "list", "-o", "json"); err != nil {
		t.Fatalf("hives list -o json: %v", err)
	}
	var rows []map[string]any
	if err := json.Unmarshal(h.out.Bytes(), &rows); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, h.out.String())
	}
	if len(rows) != 2 {
		t.Fatalf("got %d rows, want 2", len(rows))
	}
	if rows[0]["name"] != "acme" || rows[0]["active"] != true {
		t.Errorf("first row = %+v, want the active hive", rows[0])
	}
	if rows[1]["active"] != false {
		t.Errorf("second row = %+v, want active false", rows[1])
	}
	if _, present := rows[0]["reachable"]; present {
		t.Error("reachable was reported without --check")
	}
}

// Acceptance (#8097): a contributor with the old positional file runs ANY
// hives command, gets a migrated profiles.yml, and the relay's configuration
// is untouched.
func TestHivesListMigratesLegacyEnvAndLeavesTheRelayAlone(t *testing.T) {
	h := newHivesHarness(t)
	legacy := "HIVE_REGISTRATION_TOKEN=t1,t2\nHIVE_HUB=wss://acme.example/contribute,wss://other.example/contribute\nCONTRIBUTOR_ID=c1,c2\nAGENT_BACKEND=claude\n"
	h.writeEnv(t, legacy)

	if err := h.run(t, "", "hives", "list"); err != nil {
		t.Fatalf("hives list: %v", err)
	}
	if !strings.Contains(h.errs.String(), "Migrated 2 hive(s)") {
		t.Errorf("migration was not reported on stderr: %q", h.errs.String())
	}
	set := h.profiles(t)
	if len(set.Profiles) != 2 || set.Active != "acme" {
		t.Fatalf("migrated set = %+v", set)
	}
	if got := h.env(t); got != legacy {
		t.Errorf("migration changed contributor.env:\ngot:\n%s\nwant:\n%s", got, legacy)
	}
}

func TestHivesListRefusesMisalignedLegacyEnv(t *testing.T) {
	h := newHivesHarness(t)
	h.writeEnv(t, "HIVE_HUB=wss://a.example/contribute,wss://b.example/contribute\nHIVE_REGISTRATION_TOKEN=t1\n")
	err := h.run(t, "", "hives", "list")
	if err == nil || !strings.Contains(err.Error(), "misaligned") {
		t.Fatalf("error = %v, want a refusal naming the misalignment", err)
	}
}

func TestHivesListWithNothingConfigured(t *testing.T) {
	h := newHivesHarness(t)
	err := h.run(t, "", "hives", "list")
	if err == nil || !strings.Contains(err.Error(), "no hives configured yet") {
		t.Fatalf("error = %v, want setup guidance", err)
	}
}

func TestHivesUseReordersTheProjection(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())
	h.writeEnv(t, "HIVE_REGISTRATION_TOKEN=tok-acme,tok-other\nHIVE_HUB=wss://acme.example/contribute,wss://other.example/contribute\nCONTRIBUTOR_ID=c1,c2\nHIVE_LITELLM_ENDPOINT=https://llm.example\n")

	if err := h.run(t, "", "hives", "use", "other"); err != nil {
		t.Fatalf("hives use: %v", err)
	}
	if got := h.profiles(t).Active; got != "other" {
		t.Errorf("active = %q, want other", got)
	}
	env := h.env(t)
	// The relay starts at activeHubIndex 0, so "use" means "project first".
	if !strings.Contains(env, "HIVE_HUB=wss://other.example/contribute,wss://acme.example/contribute") {
		t.Errorf("hub list not reordered:\n%s", env)
	}
	if !strings.Contains(env, "HIVE_REGISTRATION_TOKEN=tok-other,tok-acme") {
		t.Errorf("token list not reordered with the hubs:\n%s", env)
	}
	if !strings.Contains(env, "CONTRIBUTOR_ID=c2,c1") {
		t.Errorf("id list not reordered with the hubs:\n%s", env)
	}
	if !strings.Contains(env, "HIVE_LITELLM_ENDPOINT=https://llm.example") {
		t.Errorf("unmanaged key dropped from the projection:\n%s", env)
	}
	if h.signalCalls != 1 {
		t.Fatalf("signal relay calls = %d, want 1", h.signalCalls)
	}
	if !strings.Contains(h.out.String(), "no running relay found") {
		t.Errorf("output did not say no relay was running:\n%s", h.out.String())
	}
}

func TestHivesInstanceProjectsProfile(t *testing.T) {
	h := newHivesHarness(t)
	set := twoHives()
	set.Profiles[0].Backend = "claude"
	set.Profiles[0].Model = "opus"
	if err := h.store.Save(set); err != nil {
		t.Fatal(err)
	}

	if err := h.run(t, "", "hives", "instance", "acme"); err != nil {
		t.Fatalf("hives instance: %v", err)
	}
	wantDir := filepath.Join(h.dir, "instances", "acme")
	if got := strings.TrimSpace(h.out.String()); got != wantDir {
		t.Fatalf("instance output = %q, want %q", got, wantDir)
	}
	instance, err := hivectl.NewProfileStore(wantDir).Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(instance.Profiles) != 1 || instance.Profiles[0].Name != "acme" {
		t.Fatalf("instance profiles = %#v, want only acme", instance.Profiles)
	}
}

func TestHivesUseSignalsRunningRelay(t *testing.T) {
	h := newHivesHarness(t)
	h.signalResult = hivectl.RelaySwitchResult{Running: true, Target: "pid 1234"}
	h.seed(t, twoHives())
	h.writeEnv(t, "HIVE_REGISTRATION_TOKEN=tok-acme,tok-other\nHIVE_HUB=wss://acme.example/contribute,wss://other.example/contribute\nCONTRIBUTOR_ID=c1,c2\n")

	if err := h.run(t, "", "hives", "use", "other"); err != nil {
		t.Fatalf("hives use: %v", err)
	}
	if !strings.Contains(h.out.String(), "running relay signaled (pid 1234)") {
		t.Fatalf("output did not report the live switch:\n%s", h.out.String())
	}
	if !strings.Contains(h.out.String(), "in-flight work finishes on its original hive") {
		t.Fatalf("output did not document in-flight task handling:\n%s", h.out.String())
	}
}

func TestHivesMoveRanksTheCommonsProjection(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())

	if err := h.run(t, "", "hives", "move", "other", "up"); err != nil {
		t.Fatalf("hives move: %v", err)
	}
	set := h.profiles(t)
	if set.Profiles[0].Name != "other" || set.Profiles[1].Name != "acme" {
		t.Fatalf("rank order = %+v, want other first", set.Profiles)
	}
	if set.Active != "other" {
		t.Fatalf("active = %q, want top-ranked other", set.Active)
	}
	env := h.env(t)
	if !strings.Contains(env, "HIVE_HUB=wss://other.example/contribute,wss://acme.example/contribute") {
		t.Fatalf("projection did not follow rank order:\n%s", env)
	}
	if !strings.Contains(h.out.String(), "Moved \"other\" up in The Commons rank") {
		t.Fatalf("output = %s", h.out.String())
	}
	if h.signalCalls != 1 {
		t.Fatalf("signal relay calls = %d, want 1", h.signalCalls)
	}
}

func TestHivesStrategyShowsAndSetsTheCommonsStrategy(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())

	if err := h.run(t, "", "hives", "strategy"); err != nil {
		t.Fatalf("hives strategy show: %v", err)
	}
	if !strings.Contains(h.out.String(), "The Commons strategy: ranked") {
		t.Fatalf("default strategy output = %s", h.out.String())
	}
	if err := h.run(t, "", "hives", "strategy", "neediest"); err != nil {
		t.Fatalf("hives strategy set: %v", err)
	}
	if got := h.profiles(t).CommonsStrategy; got != hivectl.CommonsStrategyNeediest {
		t.Fatalf("strategy = %q, want neediest", got)
	}
	if !strings.Contains(h.env(t), "HIVE_COMMONS_STRATEGY=neediest") {
		t.Fatalf("projection missing strategy:\n%s", h.env(t))
	}
	if h.signalCalls != 1 {
		t.Fatalf("signal relay calls = %d, want 1", h.signalCalls)
	}
	if err := h.run(t, "", "hives", "strategy", "random"); err == nil {
		t.Fatal("invalid strategy was accepted")
	}
}

func TestHivesUseUnknownName(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())
	err := h.run(t, "", "hives", "use", "nope")
	if err == nil || !errors.Is(err, hivectl.ErrProfileNotFound) {
		t.Fatalf("error = %v, want ErrProfileNotFound", err)
	}
	if !strings.Contains(err.Error(), "acme, other") {
		t.Errorf("error did not list the configured hives: %v", err)
	}
	if h.profiles(t).Active != "acme" {
		t.Error("a failed 'use' changed the active hive")
	}
}

func TestHivesExportImportRoundTripEncrypted(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())
	bundle := filepath.Join(h.dir, "acme.hive-profile")

	if err := h.run(t, "passphrase\n", "hives", "export", "acme", "--out", bundle, "--passphrase-stdin"); err != nil {
		t.Fatalf("hives export: %v", err)
	}
	data, err := os.ReadFile(bundle)
	if err != nil {
		t.Fatalf("read bundle: %v", err)
	}
	if strings.Contains(string(data), "tok-acme") {
		t.Fatalf("encrypted bundle contains plaintext token:\n%s", data)
	}

	h2 := newHivesHarness(t)
	if err := h2.run(t, "passphrase\n", "hives", "import", bundle, "--name", "acme-copy", "--passphrase-stdin", "--activate"); err != nil {
		t.Fatalf("hives import: %v", err)
	}
	set := h2.profiles(t)
	got, _ := set.Find("acme-copy")
	if got == nil {
		t.Fatal("imported profile not found")
	}
	if got.RegistrationToken != "tok-acme" || got.ContributorID != "c1" || set.Active != "acme-copy" {
		t.Fatalf("imported profile mismatch: active=%q profile=%+v", set.Active, got)
	}
	if !strings.Contains(h2.env(t), "HIVE_HUB=wss://acme.example/contribute") {
		t.Fatalf("projection was not written:\n%s", h2.env(t))
	}
}

func TestHivesImportWrongPassphraseDoesNotWrite(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())
	bundle := filepath.Join(h.dir, "acme.hive-profile")
	if err := h.run(t, "right\n", "hives", "export", "acme", "--out", bundle, "--passphrase-stdin"); err != nil {
		t.Fatalf("hives export: %v", err)
	}

	h2 := newHivesHarness(t)
	err := h2.run(t, "wrong\n", "hives", "import", bundle, "--passphrase-stdin")
	if err == nil || !strings.Contains(err.Error(), "wrong passphrase") {
		t.Fatalf("error = %v, want wrong passphrase", err)
	}
	if _, statErr := os.Stat(h2.store.Path()); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("profiles file was written after failed import: %v", statErr)
	}
}

func TestHivesSessionCopiesProfileWithLabel(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())
	h.writeEnv(t, "HIVE_REGISTRATION_TOKEN=tok-acme,tok-other\nHIVE_HUB=wss://acme.example/contribute,wss://other.example/contribute\nCONTRIBUTOR_ID=c1,c2\nHIVE_SESSION=stale\n")

	if err := h.run(t, "", "hives", "session", "acme", "--label", "review", "--activate"); err != nil {
		t.Fatalf("hives session: %v", err)
	}
	set := h.profiles(t)
	got, _ := set.Find("acme-review")
	if got == nil || got.Session != "review" || got.RegistrationToken != "tok-acme" {
		t.Fatalf("session profile mismatch: %+v", got)
	}
	if set.Active != "acme-review" {
		t.Fatalf("active = %q, want acme-review", set.Active)
	}
	if !strings.Contains(h.env(t), "HIVE_SESSION=review") {
		t.Fatalf("active session label not projected:\n%s", h.env(t))
	}
	if err := h.run(t, "", "hives", "use", "other"); err != nil {
		t.Fatalf("hives use other: %v", err)
	}
	if strings.Contains(h.env(t), "HIVE_SESSION=") {
		t.Fatalf("session label from previous active profile leaked into projection:\n%s", h.env(t))
	}
}

func TestHivesAddRegistersAndAppends(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())

	if err := h.run(t, "", "hives", "add", "third", "--hub", "wss://third.example/contribute",
		"--quota-reserve", "10", "--quota-reserve-weekly", "25"); err != nil {
		t.Fatalf("hives add: %v", err)
	}
	if len(h.reg.calls) != 1 || h.reg.calls[0] != "https://third.example octocat" {
		t.Fatalf("registrar calls = %v, want one POST to the hub's HTTP base as octocat", h.reg.calls)
	}
	set := h.profiles(t)
	if len(set.Profiles) != 3 {
		t.Fatalf("got %d profiles, want 3", len(set.Profiles))
	}
	added, _ := set.Find("third")
	if added == nil || added.RegistrationToken != "new-token" || added.ContributorID != "contrib_new" {
		t.Fatalf("added profile = %+v", added)
	}
	if added.QuotaReserve != (hivectl.QuotaReserve{MinRemainingPct: "10", WeeklyMinRemainingPct: "25"}) {
		t.Errorf("profile quota reserve = %+v", added.QuotaReserve)
	}
	// Adding does not steal the active slot from a hive already in use.
	if set.Active != "acme" {
		t.Errorf("active = %q, want the previously active hive", set.Active)
	}
	// Existing credentials survive the append — the bug #4408 fixed for
	// contribute-setup must not come back through a new path.
	env := h.env(t)
	for _, want := range []string{"tok-acme", "tok-other", "new-token"} {
		if !strings.Contains(env, want) {
			t.Errorf("projection lost %q:\n%s", want, env)
		}
	}
}

// `hives add` names its client to the hub (#24544): hivectl by default, the
// flags when an outside tool drives it.
func TestHivesAddSendsRegistrationClient(t *testing.T) {
	t.Setenv(hivectl.ClientNameEnv, "")
	t.Setenv(hivectl.ClientVersionEnv, "")
	h := newHivesHarness(t)
	h.seed(t, twoHives())
	if err := h.run(t, "", "hives", "add", "third", "--hub", "wss://third.example/contribute"); err != nil {
		t.Fatalf("hives add: %v", err)
	}
	if err := h.run(t, "", "hives", "add", "fourth", "--hub", "wss://fourth.example/contribute",
		"--client-name", "forager", "--client-version", "0.1.0"); err != nil {
		t.Fatalf("hives add with client flags: %v", err)
	}
	want := []hivectl.RegistrationClient{{Name: "hivectl"}, {Name: "forager", Version: "0.1.0"}}
	if len(h.reg.clients) != 2 || h.reg.clients[0] != want[0] || h.reg.clients[1] != want[1] {
		t.Fatalf("clients = %+v, want %+v", h.reg.clients, want)
	}
}

// Adding a hive on a machine still carrying the positional file must migrate
// first, or the append would land on an empty set and the existing hives'
// tokens — which the hub cannot reprint — would vanish from the projection.
func TestHivesAddMigratesBeforeAppending(t *testing.T) {
	h := newHivesHarness(t)
	h.writeEnv(t, "HIVE_REGISTRATION_TOKEN=t1\nHIVE_HUB=wss://legacy.example/contribute\nCONTRIBUTOR_ID=c1\nAGENT_BACKEND=claude\n")

	if err := h.run(t, "", "hives", "add", "third", "--hub", "wss://third.example/contribute"); err != nil {
		t.Fatalf("hives add: %v", err)
	}
	if !strings.Contains(h.errs.String(), "Migrated 1 hive(s)") {
		t.Errorf("migration was not reported: %q", h.errs.String())
	}
	set := h.profiles(t)
	if len(set.Profiles) != 2 {
		t.Fatalf("got %d profiles, want the migrated one plus the new one: %+v", len(set.Profiles), set.Profiles)
	}
	if set.Active != "legacy" {
		t.Errorf("active = %q; adding must not move a running relay off its hub", set.Active)
	}
	env := h.env(t)
	if !strings.Contains(env, "HIVE_REGISTRATION_TOKEN=t1,new-token") {
		t.Errorf("projection lost the pre-existing credential:\n%s", env)
	}
	if !strings.Contains(env, "AGENT_BACKEND=claude") {
		t.Errorf("projection dropped an unmanaged key:\n%s", env)
	}
}

func TestHivesAddActivateMakesItActive(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())
	if err := h.run(t, "", "hives", "add", "third", "--hub", "wss://third.example/contribute", "--activate"); err != nil {
		t.Fatalf("hives add --activate: %v", err)
	}
	set := h.profiles(t)
	if set.Active != "third" {
		t.Fatalf("active = %q, want third", set.Active)
	}
	if !strings.HasPrefix(h.env(t), "HIVE_REGISTRATION_TOKEN=new-token,") {
		t.Errorf("the activated hive was not projected first:\n%s", h.env(t))
	}
}

// The first hive added on a fresh machine has to become active, or the relay
// would have no hub to start from.
func TestHivesAddFirstProfileBecomesActive(t *testing.T) {
	h := newHivesHarness(t)
	if err := h.run(t, "", "hives", "add", "first", "--hub", "wss://first.example/contribute"); err != nil {
		t.Fatalf("hives add: %v", err)
	}
	if got := h.profiles(t).Active; got != "first" {
		t.Errorf("active = %q, want first", got)
	}
}

func TestHivesAddTokenStdinSkipsRegistration(t *testing.T) {
	h := newHivesHarness(t)
	err := h.run(t, "  moved-token\n", "hives", "add", "moved", "--hub", "wss://moved.example/contribute",
		"--token-stdin", "--contributor-id", "contrib_moved")
	if err != nil {
		t.Fatalf("hives add --token-stdin: %v", err)
	}
	if len(h.reg.calls) != 0 {
		t.Errorf("--token-stdin still contacted the hub: %v", h.reg.calls)
	}
	added, _ := h.profiles(t).Find("moved")
	if added == nil || added.RegistrationToken != "moved-token" || added.ContributorID != "contrib_moved" {
		t.Fatalf("added profile = %+v", added)
	}
}

func TestHivesAddValidation(t *testing.T) {
	for _, tt := range []struct {
		name  string
		stdin string
		args  []string
		want  string
	}{
		{name: "quota reserve outside range", args: []string{"hives", "add", "x", "--hub", "wss://x.example/contribute", "--quota-reserve", "101"}, want: "0 to 100"},
		{name: "fractional relay reserve", args: []string{"hives", "add", "x", "--relay", "x-codex", "--quota-reserve-short", "10.5"}, want: "0 to 100"},
		{name: "hub required", args: []string{"hives", "add", "x"}, want: "--hub is required"},
		{name: "hub scheme", args: []string{"hives", "add", "x", "--hub", "ftp://x.example"}, want: "must use ws://"},
		{name: "hub with a comma", args: []string{"hives", "add", "x", "--hub", "wss://a.example/contribute,wss://b.example/contribute"}, want: "comma"},
		{name: "bad name", args: []string{"hives", "add", "a/b", "--hub", "wss://x.example/contribute"}, want: "may use only letters"},
		{name: "contributor id needs token-stdin", args: []string{"hives", "add", "x", "--hub", "wss://x.example/contribute", "--contributor-id", "c"}, want: "applies only with --token-stdin"},
		{name: "empty stdin token", args: []string{"hives", "add", "x", "--hub", "wss://x.example/contribute", "--token-stdin"}, want: "stdin was empty"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newHivesHarness(t)
			err := h.run(t, tt.stdin, tt.args...)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want one containing %q", err, tt.want)
			}
			if _, statErr := os.Stat(h.store.Path()); !os.IsNotExist(statErr) {
				t.Error("a rejected add still wrote profiles.yml")
			}
		})
	}
}

func TestHivesAddRejectsDuplicateName(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())
	err := h.run(t, "", "hives", "add", "ACME", "--hub", "wss://dup.example/contribute")
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("error = %v, want a duplicate-name refusal", err)
	}
	if len(h.profiles(t).Profiles) != 2 {
		t.Error("a rejected add still appended a profile")
	}
}

// The hub refuses to reprint an existing contributor's token, and that refusal
// is correct (register is unauthenticated). What the operator needs is the
// supported way forward, not a bare failure.
func TestHivesAddAlreadyRegisteredNamesTheWayForward(t *testing.T) {
	h := newHivesHarness(t)
	h.reg.result = hubRegistration{Message: "already registered"}
	err := h.run(t, "", "hives", "add", "acme", "--hub", "wss://acme.example/contribute")
	if err == nil {
		t.Fatal("hives add succeeded with no token")
	}
	for _, want := range []string{"already registered", "--token-stdin", "hives reissue acme --hub wss://acme.example/contribute", "hives export", "hives import", "rewrites contributor.env behind profiles.yml", "unauthenticated"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error missing %q: %v", want, err)
		}
	}
	if _, statErr := os.Stat(h.store.Path()); !os.IsNotExist(statErr) {
		t.Error("a failed registration still wrote profiles.yml")
	}
}

func TestHivesAddSurfacesRegistrationFailure(t *testing.T) {
	h := newHivesHarness(t)
	h.reg.err = errors.New("hub unreachable")
	err := h.run(t, "", "hives", "add", "x", "--hub", "wss://x.example/contribute")
	if err == nil || !strings.Contains(err.Error(), "hub unreachable") {
		t.Fatalf("error = %v, want the registrar's failure", err)
	}
}

func TestHivesReissueWithHTTPHub(t *testing.T) {
	tests := []struct {
		name         string
		githubToken  string
		profileName  string
		args         []string
		wantErr      string
		wantToken    string
		wantOther    string
		wantEnvToken string
	}{
		{
			name:         "success updates one profile and projection",
			githubToken:  "good-token",
			profileName:  "acme",
			args:         []string{"hives", "reissue", "acme"},
			wantToken:    "new-token",
			wantOther:    "tok-other",
			wantEnvToken: "HIVE_REGISTRATION_TOKEN=new-token,tok-other",
		},
		{
			name:        "not registered points at add",
			githubToken: "not-registered",
			profileName: "acme",
			args:        []string{"hives", "reissue", "acme"},
			wantErr:     "hivectl hives add acme",
			wantToken:   "tok-acme",
			wantOther:   "tok-other",
		},
		{
			name:        "bad token rejected",
			githubToken: "bad-token",
			profileName: "acme",
			args:        []string{"hives", "reissue", "acme"},
			wantErr:     "HTTP 401",
			wantToken:   "tok-acme",
			wantOther:   "tok-other",
		},
		{
			name:         "hub flag can add missing local profile",
			githubToken:  "good-token",
			profileName:  "missing",
			args:         []string{"hives", "reissue", "missing", "--hub"},
			wantToken:    "new-token",
			wantOther:    "tok-other",
			wantEnvToken: "tok-acme,tok-other,new-token",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var sawAuth string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/api/contribute/reissue-token" {
					t.Errorf("request = %s %s, want POST /api/contribute/reissue-token", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				sawAuth = r.Header.Get("Authorization")
				switch strings.TrimPrefix(sawAuth, "Bearer ") {
				case "good-token":
					_ = json.NewEncoder(w).Encode(hubRegistration{
						RegistrationToken: "new-token",
						ContributorID:     "contrib_new",
						Message:           "Token reissued",
					})
				case "not-registered":
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"error":"Not registered as a contributor"}`))
				default:
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = w.Write([]byte(`{"error":"Invalid or missing GitHub token"}`))
				}
			}))
			defer server.Close()

			dir := t.TempDir()
			store := hivectl.NewProfileStore(dir)
			hub := strings.Replace(server.URL, "http://", "ws://", 1) + "/contribute"
			set := &hivectl.ProfileSet{
				Active: "acme",
				Profiles: []hivectl.Profile{
					{Name: "acme", Hub: hub, ContributorID: "c1", RegistrationToken: "tok-acme", Session: "review"},
					{Name: "other", Hub: "wss://other.example/contribute", ContributorID: "c2", RegistrationToken: "tok-other"},
				},
			}
			if err := store.Save(set); err != nil {
				t.Fatalf("seed profiles: %v", err)
			}

			prev := hivesDepsFor
			hivesDepsFor = func(*commandEnv) (*hivesDeps, error) {
				return &hivesDeps{
					store:       store,
					registrar:   &fakeRegistrar{},
					reissuer:    httpReissuer{timeout: 5 * time.Second},
					githubUser:  func(context.Context) (string, error) { return "octocat", nil },
					githubToken: func(context.Context) (string, error) { return tt.githubToken, nil },
					now:         func() time.Time { return time.Date(2026, 9, 29, 12, 0, 0, 0, time.UTC) },
				}, nil
			}
			t.Cleanup(func() { hivesDepsFor = prev })

			args := append([]string{}, tt.args...)
			if len(args) > 0 && args[len(args)-1] == "--hub" {
				args = append(args, hub)
			}
			out, errs := &bytes.Buffer{}, &bytes.Buffer{}
			root := NewRootCommand(strings.NewReader(""), out, errs)
			root.SetArgs(args)
			err := root.Execute()
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want one containing %q", err, tt.wantErr)
				}
			} else if err != nil {
				t.Fatalf("hives reissue: %v", err)
			}
			if sawAuth != "Bearer "+tt.githubToken {
				t.Fatalf("Authorization = %q, want bearer GitHub token", sawAuth)
			}

			got, err := store.Load()
			if err != nil {
				t.Fatalf("load profiles: %v", err)
			}
			profile, _ := got.Find(tt.profileName)
			if profile == nil || profile.RegistrationToken != tt.wantToken {
				t.Fatalf("profile %q = %+v, want token %q", tt.profileName, profile, tt.wantToken)
			}
			other, _ := got.Find("other")
			if other == nil || other.RegistrationToken != tt.wantOther {
				t.Fatalf("other profile = %+v, want token %q", other, tt.wantOther)
			}
			if tt.wantEnvToken != "" {
				data, err := os.ReadFile(store.EnvPath())
				if err != nil {
					t.Fatalf("read contributor.env: %v", err)
				}
				if !strings.Contains(string(data), tt.wantEnvToken) {
					t.Fatalf("projection missing %q:\n%s", tt.wantEnvToken, string(data))
				}
			}
		})
	}
}

func TestHivesReissueUpdatesSiblingSessions(t *testing.T) {
	const hub = "wss://acme.example/alpha/contribute"
	const replacement = "wss://replacement.example/contribute"
	type credential struct {
		token string
		id    string
	}
	legacyDestination := map[string]credential{
		"replacement":             {token: "replacement"},
		"replacement-other":       {token: "other-replacement"},
		"replacement-empty-token": {},
	}
	for _, tc := range []struct {
		name, profileName, responseID, hubOverride string
		initialCredentials, wantChanges            map[string]credential
		wantWarning, targetDisabled                bool
	}{
		{
			name: "same contributor", profileName: "acme", responseID: "c1",
			wantChanges: map[string]credential{
				"acme-review": {"new", "c1"}, "acme": {"new", "c1"},
				"same-id": {"new", "c1"}, "legacy": {"new", "c1"},
			},
		},
		{
			name: "legacy response", profileName: "acme",
			wantChanges: map[string]credential{"acme": {"new", "c1"}},
			wantWarning: true,
		},
		{
			name: "different contributor", profileName: "acme", responseID: "c2",
			wantChanges: map[string]credential{
				"acme": {"new", "c2"}, "other-user": {"new", "c2"},
			},
		},
		{
			name: "different contributor with legacy target", profileName: "acme", responseID: "c2",
			initialCredentials: map[string]credential{"acme": {token: "old"}, "same-id": {"old", "c1"}},
			wantChanges:        map[string]credential{"acme": {"new", "c2"}, "other-user": {"new", "c2"}},
			wantWarning:        true,
		},
		{
			name: "changed hub", profileName: "acme", responseID: "c1", hubOverride: replacement,
			wantChanges: map[string]credential{
				"acme": {"new", "c1"}, "replacement": {"new", "c1"},
				"replacement-review": {"new", "c1"}, "replacement-empty-token": {"new", "c1"},
			},
		},
		{
			name: "new profile", profileName: "fresh", responseID: "c1", hubOverride: replacement,
			wantChanges: map[string]credential{
				"fresh": {"new", "c1"}, "replacement": {"new", "c1"},
				"replacement-review": {"new", "c1"}, "replacement-empty-token": {"new", "c1"},
			},
		},
		{
			name: "new profile on legacy destination", profileName: "fresh", responseID: "c1", hubOverride: replacement,
			initialCredentials: legacyDestination,
			wantChanges:        map[string]credential{"fresh": {"new", "c1"}},
			wantWarning:        true,
		},
		{
			name: "changed hub to legacy destination with disabled target", profileName: "acme", responseID: "c1", hubOverride: replacement,
			initialCredentials: legacyDestination,
			wantChanges:        map[string]credential{"acme": {"new", "c1"}},
			wantWarning:        true,
			targetDisabled:     true,
		},
		{
			name: "conflicting token owners", profileName: "fresh", responseID: "c1", hubOverride: replacement,
			initialCredentials: map[string]credential{"replacement-other": {"replacement", "c2"}},
			wantChanges: map[string]credential{
				"fresh": {"new", "c1"}, "replacement": {"new", "c1"}, "replacement-empty-token": {"new", "c1"},
			},
			wantWarning: true,
		},
		{
			name: "changed hub with legacy response", profileName: "acme", hubOverride: replacement,
			wantChanges: map[string]credential{"acme": {"new", ""}},
			wantWarning: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHivesHarness(t)
			h.reissuer.result = hubRegistration{RegistrationToken: "new", ContributorID: tc.responseID}
			profiles := []hivectl.Profile{
				{Name: "acme", Hub: hub, ContributorID: "c1", RegistrationToken: "old", Backend: "claude", Model: "custom", Disabled: tc.targetDisabled},
				{Name: "same-id", Hub: "https://ACME.example:443/alpha", ContributorID: "c1", RegistrationToken: "stale"},
				{Name: "legacy", Hub: hub, RegistrationToken: "old"},
				{Name: "other-user", Hub: hub, ContributorID: "c2", RegistrationToken: "other-token"},
				{Name: "other-endpoint", Hub: "wss://acme.example/beta/contribute", ContributorID: "c1", RegistrationToken: "old"},
				{Name: "replacement", Hub: replacement, ContributorID: "c1", RegistrationToken: "replacement"},
				{Name: "replacement-review", Hub: replacement, RegistrationToken: "replacement", Session: "review"},
				{Name: "replacement-other", Hub: replacement, ContributorID: "c2", RegistrationToken: "other-replacement"},
				{Name: "replacement-empty-token", Hub: replacement, ContributorID: "c1"},
				{Name: "replacement-empty-legacy", Hub: replacement},
			}
			for i := range profiles {
				if initial, ok := tc.initialCredentials[profiles[i].Name]; ok {
					profiles[i].RegistrationToken = initial.token
					profiles[i].ContributorID = initial.id
				}
			}
			h.seed(t, &hivectl.ProfileSet{Active: "acme", Profiles: profiles})

			activeName, activeHub := "acme-review", hub
			if tc.hubOverride != "" {
				activeName, activeHub = "replacement-review", replacement
				if err := h.run(t, "", "hives", "use", activeName); err != nil {
					t.Fatal(err)
				}
			} else if err := h.run(t, "", "hives", "session", "acme", "--label", "review", "--activate"); err != nil {
				t.Fatal(err)
			}
			before := h.profiles(t).Ordered()
			args := []string{"hives", "reissue", tc.profileName}
			if tc.hubOverride != "" {
				args = append(args, "--hub", tc.hubOverride)
			}
			if err := h.run(t, "", args...); err != nil {
				t.Fatal(err)
			}

			set := h.profiles(t)
			active, _ := set.Find(activeName)
			if set.Active != activeName || active == nil || active.Session != "review" || active.Hub != activeHub {
				t.Fatalf("active session metadata changed: %+v", active)
			}
			if activeName == "acme-review" && (active.Backend != "claude" || active.Model != "custom") {
				t.Fatalf("copied session settings changed: %+v", active)
			}
			stderr := h.errs.String()
			if strings.Contains(stderr, "warning:") != tc.wantWarning {
				t.Errorf("warning expected = %t, stderr = %q", tc.wantWarning, stderr)
			}
			if tc.wantWarning && !strings.Contains(stderr, "hivectl hives use -- "+tc.profileName) {
				t.Errorf("warning lacks command to switch to the refreshed profile: %q", stderr)
			}
			if !strings.Contains(h.out.String(), "restart the relay") {
				t.Errorf("output lacks relay restart guidance: %q", h.out.String())
			}
			if tc.targetDisabled {
				target, _ := set.Find(tc.profileName)
				if target == nil || !target.Disabled {
					t.Errorf("reissue enabled the disabled profile %q", tc.profileName)
				}
				if !strings.Contains(stderr, "hivectl hives enable -- "+tc.profileName) {
					t.Errorf("warning lacks command to enable the refreshed profile: %q", stderr)
				}
			}

			if tc.profileName == "fresh" {
				before = append(before, hivectl.Profile{Name: "fresh"})
			}
			if len(set.Profiles) != len(before) {
				t.Fatalf("got %d profiles, want %d", len(set.Profiles), len(before))
			}
			var wantTokens, wantIDs []string
			for _, old := range before {
				want := credential{old.RegistrationToken, old.ContributorID}
				if changed, ok := tc.wantChanges[old.Name]; ok {
					want = changed
				}
				profile, _ := set.Find(old.Name)
				if profile == nil || profile.RegistrationToken != want.token || profile.ContributorID != want.id {
					t.Errorf("profile %q = %+v, want token %q and ID %q", old.Name, profile, want.token, want.id)
				}
				wantTokens = append(wantTokens, want.token)
				wantIDs = append(wantIDs, want.id)
			}
			env := h.env(t)
			for _, line := range []string{
				"HIVE_REGISTRATION_TOKEN=" + strings.Join(wantTokens, ","),
				"CONTRIBUTOR_ID=" + strings.Join(wantIDs, ","),
				"HIVE_SESSION=review",
			} {
				if !strings.Contains(env, line+"\n") {
					t.Errorf("contributor.env is missing %q:\n%s", line, env)
				}
			}
		})
	}
}

func TestHivesReissueMatchesDefaultPortForInternalHost(t *testing.T) {
	h := newHivesHarness(t)
	const hub = "ws://hive_internal/contribute"
	h.reissuer.result = hubRegistration{RegistrationToken: "new", ContributorID: "c1"}
	h.seed(t, &hivectl.ProfileSet{
		Active: "acme",
		Profiles: []hivectl.Profile{
			{Name: "acme", Hub: hub, ContributorID: "c1", RegistrationToken: "old"},
			{Name: "acme-review", Hub: "http://hive_internal:80", ContributorID: "c1", RegistrationToken: "old", Session: "review"},
			{Name: "other", Hub: "ws://other_internal/contribute", ContributorID: "c1", RegistrationToken: "old"},
			{Name: "other-port", Hub: "ws://hive_internal:8080/contribute", ContributorID: "c1", RegistrationToken: "old"},
		},
	})
	if err := h.run(t, "", "hives", "reissue", "acme"); err != nil {
		t.Fatal(err)
	}

	set := h.profiles(t)
	for name, want := range map[string]string{"acme-review": "new", "other": "old", "other-port": "old"} {
		profile, _ := set.Find(name)
		if profile == nil || profile.RegistrationToken != want {
			t.Errorf("profile %q = %+v, want token %q", name, profile, want)
		}
	}
}

func TestHivesReissueValidationAndFailures(t *testing.T) {
	tests := []struct {
		name    string
		setup   func(*hivesHarness)
		args    []string
		wantErr string
	}{
		{
			name:    "bad profile name",
			args:    []string{"hives", "reissue", "bad/name", "--hub", "wss://acme.example/contribute"},
			wantErr: "may use only letters",
		},
		{
			name:    "missing hub for new profile",
			args:    []string{"hives", "reissue", "acme"},
			wantErr: "--hub is required",
		},
		{
			name: "invalid hub",
			args: []string{"hives", "reissue", "acme", "--hub", "ftp://acme.example/contribute"},
			setup: func(h *hivesHarness) {
				h.seed(t, twoHives())
			},
			wantErr: "must use ws://",
		},
		{
			name: "gh token failure",
			args: []string{"hives", "reissue", "acme"},
			setup: func(h *hivesHarness) {
				h.seed(t, twoHives())
				h.githubErr = errors.New("not logged in")
			},
			wantErr: "not logged in",
		},
		{
			name: "not registered guidance",
			args: []string{"hives", "reissue", "acme"},
			setup: func(h *hivesHarness) {
				h.seed(t, twoHives())
				h.reissuer.err = fmt.Errorf("%w on hub", hivectl.ErrContributorNotRegistered)
			},
			wantErr: "hivectl hives add acme",
		},
		{
			name: "empty hub response token",
			args: []string{"hives", "reissue", "acme"},
			setup: func(h *hivesHarness) {
				h.seed(t, twoHives())
				h.reissuer.result.RegistrationToken = ""
			},
			wantErr: "no registration token",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHivesHarness(t)
			if tt.setup != nil {
				tt.setup(h)
			}
			err := h.run(t, "", tt.args...)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want one containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestHivesReissueWithFakeHubUpdatesExistingProfile(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())
	h.writeEnv(t, "HIVE_REGISTRATION_TOKEN=tok-acme,tok-other\nHIVE_HUB=wss://acme.example/contribute,wss://other.example/contribute\nCONTRIBUTOR_ID=c1,c2\n")

	if err := h.run(t, "", "hives", "reissue", "acme", "--hub", "wss://replacement.example/contribute"); err != nil {
		t.Fatalf("hives reissue: %v", err)
	}
	if len(h.reissuer.calls) != 1 || h.reissuer.calls[0] != "https://replacement.example gh-token" {
		t.Fatalf("reissuer calls = %v, want replacement hub and gh token", h.reissuer.calls)
	}
	set := h.profiles(t)
	acme, _ := set.Find("acme")
	if acme == nil || acme.Hub != "wss://replacement.example/contribute" || acme.RegistrationToken != "reissued-token" || acme.ContributorID != "contrib_reissued" {
		t.Fatalf("acme profile after reissue = %+v", acme)
	}
	other, _ := set.Find("other")
	if other == nil || other.RegistrationToken != "tok-other" {
		t.Fatalf("other profile token was not preserved: %+v", other)
	}
	if env := h.env(t); !strings.Contains(env, "HIVE_REGISTRATION_TOKEN=reissued-token,tok-other") ||
		!strings.Contains(env, "HIVE_HUB=wss://replacement.example/contribute,wss://other.example/contribute") {
		t.Fatalf("projection not regenerated from profiles:\n%s", env)
	}
	if !strings.Contains(h.out.String(), "Reissued token for hive \"acme\"") {
		t.Fatalf("output did not confirm reissue:\n%s", h.out.String())
	}
}

func TestHivesRename(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())
	if err := h.run(t, "", "hives", "rename", "acme", "acme-prod"); err != nil {
		t.Fatalf("hives rename: %v", err)
	}
	set := h.profiles(t)
	if p, _ := set.Find("acme-prod"); p == nil {
		t.Fatal("renamed profile is missing")
	}
	// Renaming the active hive must carry the active marker with it, or the
	// set would name a profile that no longer exists.
	if set.Active != "acme-prod" {
		t.Errorf("active = %q, want acme-prod", set.Active)
	}
}

func TestHivesRenameRejectsACollision(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())
	err := h.run(t, "", "hives", "rename", "acme", "other")
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("error = %v, want a collision refusal", err)
	}
	if p, _ := h.profiles(t).Find("acme"); p == nil {
		t.Error("a rejected rename still changed the profile")
	}
}

// "acme" -> "Acme" collides with itself under case-insensitive uniqueness; it
// must still be allowed.
func TestHivesRenameAllowsACaseChange(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())
	if err := h.run(t, "", "hives", "rename", "acme", "Acme"); err != nil {
		t.Fatalf("hives rename: %v", err)
	}
	set := h.profiles(t)
	if set.Profiles[0].Name != "Acme" || set.Active != "Acme" {
		t.Errorf("set = %+v", set)
	}
}

func TestHivesRemoveRequiresConfirmation(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())
	if err := h.run(t, "not-the-name\n", "hives", "remove", "acme"); err != nil {
		t.Fatalf("hives remove: %v", err)
	}
	if len(h.profiles(t).Profiles) != 2 {
		t.Fatal("an unconfirmed remove discarded a registration token the hub cannot reprint")
	}
	if !strings.Contains(h.out.String(), "Left \"acme\" in place") {
		t.Errorf("output did not say the hive was kept:\n%s", h.out.String())
	}
}

func TestHivesRemoveConfirmed(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())
	h.writeEnv(t, "HIVE_REGISTRATION_TOKEN=tok-acme,tok-other\nHIVE_HUB=wss://acme.example/contribute,wss://other.example/contribute\nCONTRIBUTOR_ID=c1,c2\n")

	if err := h.run(t, "acme\n", "hives", "remove", "acme"); err != nil {
		t.Fatalf("hives remove: %v", err)
	}
	set := h.profiles(t)
	if len(set.Profiles) != 1 || set.Profiles[0].Name != "other" {
		t.Fatalf("profiles after remove = %+v", set.Profiles)
	}
	// Removing the active hive hands the active slot to a surviving one, so
	// the relay still has a hub to start from.
	if set.Active != "other" {
		t.Errorf("active = %q, want other", set.Active)
	}
	env := h.env(t)
	if strings.Contains(env, "tok-acme") {
		t.Errorf("removed hive's token is still in the projection:\n%s", env)
	}
	if !strings.Contains(env, "HIVE_HUB=wss://other.example/contribute") {
		t.Errorf("projection = %s", env)
	}
	// The discarded credential is still recoverable from the backup, because
	// the hub will not reprint it.
	bak, err := os.ReadFile(filepath.Join(h.dir, "contributor.env.bak"))
	if err != nil {
		t.Fatalf("read backup: %v", err)
	}
	if !strings.Contains(string(bak), "tok-acme") {
		t.Errorf("backup did not keep the removed credential:\n%s", bak)
	}
}

func TestHivesRemoveYesSkipsThePrompt(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())
	if err := h.run(t, "", "hives", "remove", "other", "--yes"); err != nil {
		t.Fatalf("hives remove --yes: %v", err)
	}
	if len(h.profiles(t).Profiles) != 1 {
		t.Fatal("--yes did not remove the hive")
	}
}

func TestHivesRemoveLastHiveSaysSo(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, &hivectl.ProfileSet{Active: "only", Profiles: []hivectl.Profile{{Name: "only", Hub: "wss://only.example/contribute", RegistrationToken: "t"}}})
	if err := h.run(t, "", "hives", "remove", "only", "--yes"); err != nil {
		t.Fatalf("hives remove: %v", err)
	}
	set := h.profiles(t)
	if len(set.Profiles) != 0 || set.Active != "" {
		t.Fatalf("set = %+v", set)
	}
	if !strings.Contains(h.out.String(), "no hives left") {
		t.Errorf("output did not warn that nothing is left:\n%s", h.out.String())
	}
}

func TestHivesRemoveUnknownName(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())
	err := h.run(t, "", "hives", "remove", "nope", "--yes")
	if err == nil || !errors.Is(err, hivectl.ErrProfileNotFound) {
		t.Fatalf("error = %v, want ErrProfileNotFound", err)
	}
}

func TestHivesListCheckProbesTheHub(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/contribute/status" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer up.Close()

	h := newHivesHarness(t)
	h.seed(t, &hivectl.ProfileSet{
		Active: "up",
		Profiles: []hivectl.Profile{
			{Name: "up", Hub: strings.Replace(up.URL, "http://", "ws://", 1) + "/contribute", RegistrationToken: "t1"},
			// Port 0 is never listenable, so this one is reliably unreachable
			// without depending on a name that might resolve.
			{Name: "down", Hub: "ws://127.0.0.1:0/contribute", RegistrationToken: "t2"},
		},
	})
	if err := h.run(t, "", "hives", "list", "--check", "-o", "json"); err != nil {
		t.Fatalf("hives list --check: %v", err)
	}
	var rows []map[string]any
	if err := json.Unmarshal(h.out.Bytes(), &rows); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, h.out.String())
	}
	if rows[0]["reachable"] != true {
		t.Errorf("a hub that answered was reported as %v", rows[0]["reachable"])
	}
	if rows[1]["reachable"] != false {
		t.Errorf("a hub that cannot be dialled was reported as %v", rows[1]["reachable"])
	}
}

// The registrar must not forward any bearer credential to a hub URL that can
// come from a registry entry (#4408, H7/CWE-522).
func TestHTTPRegistrarSendsNoCredential(t *testing.T) {
	var gotAuth, gotBody string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		gotBody = string(body)
		_, _ = w.Write([]byte(`{"registration_token":"tok","contributor_id":"c","message":"registered"}`))
	}))
	defer server.Close()

	reg, err := httpRegistrar{timeout: 5 * time.Second}.Register(context.Background(), server.URL, "octocat", hivectl.RegistrationClient{})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if reg.RegistrationToken != "tok" || reg.ContributorID != "c" {
		t.Errorf("registration = %+v", reg)
	}
	if gotAuth != "" {
		t.Errorf("Register sent an Authorization header (%q); the hub URL is attacker-influenceable", gotAuth)
	}
	if !strings.Contains(gotBody, `"github_username":"octocat"`) {
		t.Errorf("request body = %q", gotBody)
	}
}

func TestHTTPRegistrarReportsHTTPErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("hub is down"))
	}))
	defer server.Close()

	_, err := httpRegistrar{timeout: 5 * time.Second}.Register(context.Background(), server.URL, "octocat", hivectl.RegistrationClient{})
	if err == nil || !strings.Contains(err.Error(), "503") || !strings.Contains(err.Error(), "hub is down") {
		t.Fatalf("error = %v, want one naming the status and body", err)
	}
}

func TestHTTPRegistrarRejectsNonJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<html>login</html>"))
	}))
	defer server.Close()

	_, err := httpRegistrar{timeout: 5 * time.Second}.Register(context.Background(), server.URL, "octocat", hivectl.RegistrationClient{})
	if err == nil || !strings.Contains(err.Error(), "non-JSON") {
		t.Fatalf("error = %v, want a non-JSON complaint", err)
	}
}

// The production wiring resolves the profile store under $HOME/.config/hive
// and the GitHub login through gh. Both are exercised against a throwaway
// HOME and a stubbed gh, so the default path is covered without touching the
// developer's real credentials.
func TestDefaultHivesDepsWiresTheProductionPieces(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	deps, err := defaultHivesDeps(3 * time.Second)
	if err != nil {
		t.Fatalf("defaultHivesDeps: %v", err)
	}
	if deps.store == nil || deps.registrar == nil || deps.reissuer == nil || deps.githubUser == nil || deps.githubToken == nil || deps.now == nil {
		t.Fatalf("defaultHivesDeps left a dependency nil: %+v", deps)
	}
	if reg, ok := deps.registrar.(httpRegistrar); !ok || reg.timeout != 3*time.Second {
		t.Errorf("registrar = %#v, want httpRegistrar with the given timeout", deps.registrar)
	}
	if reissuer, ok := deps.reissuer.(httpReissuer); !ok || reissuer.timeout != 3*time.Second {
		t.Errorf("reissuer = %#v, want httpReissuer with the given timeout", deps.reissuer)
	}

	// With no override installed, commandEnv.hivesDeps() takes the same path.
	prev := hivesDepsFor
	hivesDepsFor = nil
	t.Cleanup(func() { hivesDepsFor = prev })
	env := &commandEnv{options: &rootOptions{timeout: 3 * time.Second}}
	got, err := env.hivesDeps()
	if err != nil || got == nil {
		t.Fatalf("hivesDeps() = %v, %v", got, err)
	}
}

// The GitHub-login lookup itself moved to pkg/hivectl with the `gh`
// subprocess; it is pinned there (TestGitHubLogin). What this asserts is the
// WIRING — that the production deps resolve the login through that shared
// function rather than through a second copy of the lookup.
func TestDefaultHivesDepsUsesTheSharedGitHubLogin(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	deps, err := defaultHivesDeps(3 * time.Second)
	if err != nil {
		t.Fatalf("defaultHivesDeps: %v", err)
	}
	old := hivectl.RunGH
	t.Cleanup(func() { hivectl.RunGH = old })
	hivectl.RunGH = func(_ context.Context, args ...string) (string, error) {
		if strings.Join(args, " ") != "api user --jq .login" {
			t.Errorf("unexpected gh invocation: %v", args)
		}
		return "octocat\n", nil
	}
	if user, err := deps.githubUser(context.Background()); err != nil || user != "octocat" {
		t.Errorf("deps.githubUser = %q, %v; want octocat", user, err)
	}
}

func TestDefaultHivesDepsUsesTheSharedGitHubToken(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	deps, err := defaultHivesDeps(3 * time.Second)
	if err != nil {
		t.Fatalf("defaultHivesDeps: %v", err)
	}
	old := hivectl.RunGH
	t.Cleanup(func() { hivectl.RunGH = old })
	hivectl.RunGH = func(_ context.Context, args ...string) (string, error) {
		if strings.Join(args, " ") != "auth token" {
			t.Errorf("unexpected gh invocation: %v", args)
		}
		return "ghp_test\n", nil
	}
	if token, err := deps.githubToken(context.Background()); err != nil || token != "ghp_test" {
		t.Errorf("deps.githubToken = %q, %v; want ghp_test", token, err)
	}
}

func TestHivesListTableShowsReachabilityAndDashes(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer up.Close()

	h := newHivesHarness(t)
	h.seed(t, &hivectl.ProfileSet{
		Active: "up",
		Profiles: []hivectl.Profile{
			{Name: "up", Hub: strings.Replace(up.URL, "http://", "ws://", 1) + "/contribute", RegistrationToken: "t1", ContributorID: "contrib_up"},
			{Name: "down", Hub: "ws://127.0.0.1:0/contribute", RegistrationToken: "t2"},
		},
	})
	if err := h.run(t, "", "hives", "list", "--check"); err != nil {
		t.Fatalf("hives list --check: %v", err)
	}
	out := h.out.String()
	for _, want := range []string{"REACHABLE", "* = active", "yes", "no"} {
		if !strings.Contains(out, want) {
			t.Errorf("table output lacks %q:\n%s", want, out)
		}
	}
	// The profile with no contributor id or session prints dashes, not blanks.
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "down") && !strings.Contains(line, "\t-\t-\t") {
			t.Errorf("empty columns should print as dashes: %q", line)
		}
	}
	if strings.Contains(out, "t1") || strings.Contains(out, "t2") {
		t.Errorf("table output leaked a registration token:\n%s", out)
	}
}

func TestUnknownHiveErrorListsWhatIsConfigured(t *testing.T) {
	err := unknownHiveError("nope", &hivectl.ProfileSet{})
	if !errors.Is(err, hivectl.ErrProfileNotFound) || !strings.Contains(err.Error(), "no hives are configured") {
		t.Errorf("empty set: %v", err)
	}
	err = unknownHiveError("nope", &hivectl.ProfileSet{Profiles: []hivectl.Profile{{Name: "a"}, {Name: "b"}}})
	if !strings.Contains(err.Error(), "configured: a, b") {
		t.Errorf("populated set should list names: %v", err)
	}
}

func TestAlreadyRegisteredErrorDefaultsTheMessage(t *testing.T) {
	err := alreadyRegisteredError("octocat", "https://hub", "", "acme", "wss://hub/contribute")
	if !strings.Contains(err.Error(), "the hub returned no registration token") {
		t.Errorf("empty message should get the default wording: %v", err)
	}
	if !strings.Contains(err.Error(), "--token-stdin") || !strings.Contains(err.Error(), "contribute-move") {
		t.Errorf("error should name both ways forward: %v", err)
	}
}

func TestHivesListShowsUnsupportedRepositoryScope(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())
	body := `{"wss://acme.example/contribute":{"last_seen":"2026-10-17T19:00:00Z","subscriptions":{"c1":"unsupported"}}}`
	if err := os.WriteFile(h.store.HubsSeenPath(), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.run(t, "", "hives", "list"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.out.String(), "acme (scope: unsupported)") {
		t.Fatalf("unsupported scope not visible: %s", h.out.String())
	}
}

// hivecommons/hive#24315: a second instance of the SAME hive carries its own
// backend, model and effort, so two models can run side by side under one
// contributor identity.
func TestHivesSessionOverridesSelectionForSameHive(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())
	if err := h.run(t, "", "hives", "session", "acme", "--label", "opus-high",
		"--model", "opus", "--effort", "high", "--backend", "claude"); err != nil {
		t.Fatalf("hives session with overrides: %v", err)
	}
	set := h.profiles(t)
	got, _ := set.Find("acme-opus-high")
	if got == nil {
		t.Fatalf("session profile missing: %+v", set.Profiles)
	}
	if got.Hub != "wss://acme.example/contribute" {
		t.Fatalf("session profile hub = %q, want the same hive", got.Hub)
	}
	if got.Model != "opus" || got.Effort != "high" || got.Backend != "claude" {
		t.Fatalf("session selection = backend %q model %q effort %q, want claude/opus/high", got.Backend, got.Model, got.Effort)
	}
	if got.RegistrationToken != "tok-acme" {
		t.Fatalf("session profile did not keep the source credential")
	}
}
