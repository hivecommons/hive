package hivectl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// Three layers of 100, 200 and 700 bytes, by the short ID the runtimes send.
var pullTestLayers = map[string]int64{"aaaaaaaaaaaa": 100, "bbbbbbbbbbbb": 200, "cccccccccccc": 700}

// pullTestSupervisor records a live supervisor (pid 555) and its launcher.
func pullTestSupervisor(t *testing.T, instance *ProfileStore, launcherPID int) {
	t.Helper()
	writeInstanceFile(t, instance.dir, relaySupervisorFileName, fmt.Sprintf(`{"pid":555,"launcher_pid":%d,"started_at":"x"}`, launcherPID))
}

func pullTestStatus(instance *ProfileStore) RelayStatusV1 {
	return InstanceRelayStatus(context.Background(), "acme-relay", "", instance)
}

// servePullStream is a container runtime's API on a unix socket: it answers
// POST /images/create with lines, then keeps the pull open until release.
func servePullStream(t *testing.T, socket string, lines []string, release <-chan struct{}) {
	t.Helper()
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Error(err)
		return
	}
	server := &http.Server{ReadHeaderTimeout: time.Minute, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Method + " " + r.URL.String(); got != "POST /images/create?fromImage=registry.example%2Fhive%2Fcontributor&tag=candidate" {
			t.Errorf("request = %q", got)
		}
		_, _ = io.WriteString(w, strings.Join(lines, "\n")+"\n")
		_ = http.NewResponseController(w).Flush()
		<-release
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
}

func TestPullImageReportsProgressInRelayStatus(t *testing.T) {
	for _, tt := range []struct {
		name    string
		runtime string
		lines   []string
		want    string
	}{
		{name: "podman, one layer already here", runtime: "podman", lines: []string{
			`{"status":"Already exists","progressDetail":{},"id":"aaaaaaaaaaaa"}`,
			`{"status":"Pulling fs layer","progressDetail":{},"id":"bbbbbbbbbbbb"}`,
			`{"status":"Pulling fs layer","progressDetail":{},"id":"cccccccccccc"}`,
			`{"status":"Downloading","progressDetail":{"current":350,"total":700},"id":"cccccccccccc"}`,
			`{"status":"Download complete","progressDetail":{},"id":"bbbbbbbbbbbb"}`,
		}, want: `{"layers_total":3,"layers_done":2,"bytes_total":1000,"bytes_done":650}`},
		{name: "docker, unpacking is not download", runtime: "docker", lines: []string{
			`{"status":"Pulling from hive/contributor","id":"candidate"}`,
			`{"status":"Pulling fs layer","progressDetail":{},"id":"aaaaaaaaaaaa"}`,
			`{"status":"Pulling fs layer","progressDetail":{},"id":"bbbbbbbbbbbb"}`,
			`{"status":"Pulling fs layer","progressDetail":{},"id":"cccccccccccc"}`,
			`{"status":"Waiting","progressDetail":{},"id":"cccccccccccc"}`,
			`{"status":"Downloading","progressDetail":{"current":60,"total":200},"progress":"[=>  ]","id":"bbbbbbbbbbbb"}`,
			`{"status":"Verifying Checksum","progressDetail":{},"id":"aaaaaaaaaaaa"}`,
			`{"status":"Download complete","progressDetail":{},"id":"aaaaaaaaaaaa"}`,
			`{"status":"Extracting","progressDetail":{"current":10,"total":100},"id":"aaaaaaaaaaaa"}`,
			`{"status":"Pull complete","progressDetail":{},"id":"aaaaaaaaaaaa"}`,
		}, want: `{"layers_total":3,"layers_done":1,"bytes_total":1000,"bytes_done":160}`},
		{name: "docker, already up to date", runtime: "docker", lines: []string{
			`{"status":"Pulling from hive/contributor","id":"candidate"}`,
			`{"status":"Pulling fs layer","progressDetail":{},"id":"aaaaaaaaaaaa"}`,
			`{"status":"Status: Image is up to date for registry.example/hive/contributor:candidate"}`,
		}, want: `null`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p, _ := newRelayTestPlan(t, "codex")
			withSupervisorSeams(t, alivePIDs(555))
			t.Setenv("HIVE_SKIP_PULL", "")
			t.Setenv("HIVE_CONTRIBUTOR_IMAGE_STATE", filepath.Join(t.TempDir(), "ledger"))
			p.runtime, p.image = tt.runtime, "registry.example/hive/contributor:candidate"
			prevLayers, prevInterval := relayImageLayers, relayImagePullInterval
			relayImageLayers = func(context.Context, string) map[string]int64 { return pullTestLayers }
			relayImagePullInterval = 0
			t.Cleanup(func() { relayImageLayers, relayImagePullInterval = prevLayers, prevInterval })

			release := make(chan struct{})
			dir, err := os.MkdirTemp("", "hp") // short: a unix socket path is limited to about 100 bytes
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			dockerSocket := filepath.Join(dir, "docker.sock")
			servePullStream(t, dockerSocket, tt.lines, release)
			stub := stubRelayRuntimeCommand(t, func(argv []string) (string, error) {
				switch strings.Join(argv[1:min(4, len(argv))], " ") {
				case "context inspect --format":
					return "unix://" + dockerSocket + "\n", nil
				case "system service --time=5":
					servePullStream(t, strings.TrimPrefix(argv[4], "unix://"), tt.lines, release)
					<-release // the service runs until the pull is over
				}
				return "", nil
			})

			pullTestSupervisor(t, p.cfg.Instance, os.Getpid())
			ended := make(chan error, 1)
			go func() { ended <- p.pullImage(context.Background()) }()
			got := "no image_pull"
			for deadline := time.Now().Add(5 * time.Second); got != tt.want && time.Now().Before(deadline); <-time.After(5 * time.Millisecond) {
				if pull := pullTestStatus(p.cfg.Instance).ImagePull; pull != nil {
					data, _ := json.Marshal(pull.Progress)
					got = string(data)
					if pull.Image != p.image || pull.StartedAt == "" {
						t.Errorf("image_pull = %+v, want the image and a start time", pull)
					}
				}
			}
			if got != tt.want {
				t.Errorf("image_pull progress during the pull = %s, want %s", got, tt.want)
			}
			close(release)
			if err := <-ended; err != nil {
				t.Fatal(err)
			}
			if pull := pullTestStatus(p.cfg.Instance).ImagePull; pull != nil {
				t.Errorf("image_pull after the pull = %+v, want none", pull)
			}
			if calls := stub.find("pull"); len(calls) != 1 || !equalStrings(calls[0], []string{tt.runtime, "pull", p.image}) {
				t.Errorf("pull commands = %v, want the runtime's own pull once", calls)
			}
		})
	}
}

// Without layer sizes the status still says which image is being pulled, and
// the runtime's own pull is the only one that runs.
func TestPullImageWithoutLayerSizesGivesNoProgress(t *testing.T) {
	p, stderr := newRelayTestPlan(t, "codex")
	withSupervisorSeams(t, alivePIDs(555))
	t.Setenv("HIVE_SKIP_PULL", "")
	t.Setenv("HIVE_CONTRIBUTOR_IMAGE_STATE", filepath.Join(t.TempDir(), "ledger"))
	p.image = "registry.example/hive/contributor:candidate"
	prev := relayImageLayers
	relayImageLayers = func(context.Context, string) map[string]int64 { return nil }
	t.Cleanup(func() { relayImageLayers = prev })
	pullTestSupervisor(t, p.cfg.Instance, os.Getpid())
	var during RelayStatusV1
	stub := stubRelayRuntimeCommand(t, func(argv []string) (string, error) {
		if argv[1] == "pull" {
			during = pullTestStatus(p.cfg.Instance)
			return "", errors.New("offline")
		}
		return "", nil
	})
	if err := p.pullImage(context.Background()); err != nil {
		t.Fatal(err)
	}
	if during.ImagePull == nil || during.ImagePull.Image != p.image || during.ImagePull.Progress != nil {
		t.Errorf("image_pull during the pull = %+v, want the image and no progress", during.ImagePull)
	}
	if during.State != RelayStateStopped || during.Reason != "" {
		t.Errorf("state during the pull = %q (%q), want stopped as before", during.State, during.Reason)
	}
	if !strings.Contains(stderr.String(), "Pull failed — using local image") {
		t.Errorf("the failed pull was not reported:\n%s", stderr.String())
	}
	if calls := stub.find("service"); len(calls) != 0 {
		t.Errorf("podman's API was started with nothing to count: %v", calls)
	}
	if fileExists(filepath.Join(p.cfg.Instance.dir, "relay-image-pull.json")) {
		t.Error("the pull record was left behind")
	}
}

func TestRelayStatusShowsOnlyTheLiveLaunchersImagePull(t *testing.T) {
	record := `{"launcher_pid":556,"image":"registry.example/hive/contributor:candidate","started_at":"2026-12-24T10:00:00Z"}`
	for _, tt := range []struct {
		name      string
		launcher  int
		alive     []int
		relayUp   bool
		wantImage bool
	}{
		{name: "the live launcher's", launcher: 556, alive: []int{555}, wantImage: true},
		{name: "left by an earlier launcher", launcher: 777, alive: []int{555}},
		{name: "the supervisor died", launcher: 556},
		{name: "the relay is up", launcher: 556, alive: []int{555, 4242}, relayUp: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			instance := NewProfileStore(t.TempDir())
			withSupervisorSeams(t, alivePIDs(tt.alive...))
			pullTestSupervisor(t, instance, tt.launcher)
			writeInstanceFile(t, instance.dir, "relay-image-pull.json", record)
			if tt.relayUp {
				writeInstanceFile(t, instance.dir, "contributor-relay.pid", nativeRecord)
				writeInstanceFile(t, instance.dir, "relay-status.json", startedStatus)
			}
			if got := pullTestStatus(instance).ImagePull; (got != nil) != tt.wantImage {
				t.Errorf("image_pull = %+v, want it reported: %t", got, tt.wantImage)
			}
		})
	}
}

// The registry asks for an anonymous token, answers with an index, and the
// manifest for this architecture names one layer twice.
func TestFetchRelayImageLayersReadsTheRegistry(t *testing.T) {
	digest := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }
	mux := http.NewServeMux()
	server := httptest.NewTLSServer(mux)
	t.Cleanup(server.Close)
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("scope") != "repository:hive/contributor:pull" || r.Header.Get("Authorization") != "" {
			t.Errorf("token request = %s", r.URL)
		}
		_, _ = io.WriteString(w, `{"token":"anonymous"}`)
	})
	mux.HandleFunc("/v2/hive/contributor/manifests/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer anonymous" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+server.URL+`/token",service="registry",scope="repository:hive/contributor:pull"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch strings.TrimPrefix(r.URL.Path, "/v2/hive/contributor/manifests/") {
		case "candidate":
			_, _ = fmt.Fprintf(w, `{"manifests":[{"digest":%q,"platform":{"os":"linux","architecture":"other"}},{"digest":%q,"platform":{"os":"linux","architecture":%q}}]}`,
				digest("1"), digest("2"), runtime.GOARCH)
		case digest("2"):
			_, _ = fmt.Fprintf(w, `{"layers":[{"digest":%q,"size":100},{"digest":%q,"size":200},{"digest":%q,"size":100}]}`,
				digest("a"), digest("b"), digest("a"))
		default:
			http.NotFound(w, r)
		}
	})
	prev := relayRegistryClient
	relayRegistryClient = server.Client()
	t.Cleanup(func() { relayRegistryClient = prev })
	host := strings.TrimPrefix(server.URL, "https://")

	got := fetchRelayImageLayers(context.Background(), host+"/hive/contributor:candidate")
	if len(got) != 2 || got["aaaaaaaaaaaa"] != 100 || got["bbbbbbbbbbbb"] != 200 {
		t.Errorf("layers = %v, want aaaaaaaaaaaa:100 bbbbbbbbbbbb:200", got)
	}
	for _, image := range []string{host + "/hive/contributor:missing", "hive-contributor:candidate"} {
		if got := fetchRelayImageLayers(context.Background(), image); len(got) != 0 {
			t.Errorf("layers of %s = %v, want none", image, got)
		}
	}
}

func TestCapabilitiesAdvertiseRelayStatusImagePull(t *testing.T) {
	if !slices.Contains(Features(), "relay.status_image_pull") {
		t.Errorf("features %v lack relay.status_image_pull", Features())
	}
}
