package hivectl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// Progress of the contributor image pull, for `hivectl relay status`.
//
// Neither `docker pull` nor `podman pull` prints a usable amount without a
// terminal: docker names finished layers but no bytes, and podman names a
// layer only when it starts. Both runtimes do stream bytes per layer from
// POST /images/create on their API, so the launcher pulls through the API
// first and counts that stream against the layer sizes in the registry's
// manifest. All of it is best-effort: the launcher runs `<runtime> pull`
// afterwards in every case, and only that command decides whether the pull
// worked. When any step here is not possible, the status names the image
// being pulled and gives no progress.

// relayImagePullFileName is the launcher's record of the pull it is running,
// in the instance directory. It exists only while the pull runs.
const relayImagePullFileName = "relay-image-pull.json"

// RelayImagePullV1 is the image pull a starting relay is waiting for.
type RelayImagePullV1 struct {
	Image     string `json:"image" yaml:"image"`
	StartedAt string `json:"started_at" yaml:"started_at"`
	// Progress is absent while the amount is not known.
	Progress *RelayImagePullProgressV1 `json:"progress,omitempty" yaml:"progress,omitempty"`
}

// RelayImagePullProgressV1 counts the image's distinct layers and their
// compressed bytes. Layers this machine already had count as done.
type RelayImagePullProgressV1 struct {
	LayersTotal int   `json:"layers_total" yaml:"layers_total"`
	LayersDone  int   `json:"layers_done" yaml:"layers_done"`
	BytesTotal  int64 `json:"bytes_total" yaml:"bytes_total"`
	BytesDone   int64 `json:"bytes_done" yaml:"bytes_done"`
}

// relayImagePullRecord is relay-image-pull.json. LauncherPID ties it to one
// launch, so a file left by a killed launcher is never reported.
type relayImagePullRecord struct {
	LauncherPID int `json:"launcher_pid"`
	RelayImagePullV1
}

var (
	// relayImagePullInterval is the shortest time between two writes of the
	// record. A var so tests can shorten it.
	relayImagePullInterval = time.Second
	// relayImageLayers reads an image's layer sizes; tests replace it.
	relayImageLayers = fetchRelayImageLayers
	// relayRegistryClient reads image manifests; tests replace it.
	relayRegistryClient = &http.Client{Timeout: 10 * time.Second}
)

const (
	// relayRegistryWait bounds the whole manifest lookup.
	relayRegistryWait = 15 * time.Second
	// relayPodmanServiceWait bounds how long podman's API may take to listen.
	relayPodmanServiceWait = 10 * time.Second
)

func (s *ProfileStore) relayImagePullPath() string {
	return filepath.Join(s.dir, relayImagePullFileName)
}

// relayImagePull is the pull the instance's live launcher is running; nil when
// it is not pulling. The caller has checked that the supervisor is alive.
func relayImagePull(instance *ProfileStore) *RelayImagePullV1 {
	sup, err := readRelaySupervisor(instance)
	if err != nil || sup == nil || sup.LauncherPID <= 0 {
		return nil
	}
	data, err := os.ReadFile(instance.relayImagePullPath())
	if err != nil {
		return nil
	}
	var rec relayImagePullRecord
	if json.Unmarshal(data, &rec) != nil || rec.LauncherPID != sup.LauncherPID {
		return nil
	}
	return &rec.RelayImagePullV1
}

// reportImagePull records that the image is being pulled and, when it can,
// pulls it through the runtime's API while recording the progress. The caller
// runs `<runtime> pull` next and then calls the returned function, which
// removes the record.
func (p *relayLaunchPlan) reportImagePull(ctx context.Context) func() {
	instance := p.cfg.Instance
	rec := relayImagePullRecord{LauncherPID: os.Getpid(), RelayImagePullV1: RelayImagePullV1{
		Image: p.image, StartedAt: time.Now().UTC().Format(time.RFC3339)}}
	write := func(progress *RelayImagePullProgressV1) {
		rec.Progress = progress
		if data, err := json.Marshal(rec); err == nil {
			_ = instance.writeFile(instance.relayImagePullPath(), "relay-image-pull-*.json.tmp", append(data, '\n'))
		}
	}
	write(nil)
	if last := p.pullImageThroughAPI(ctx, write); last == nil || last.LayersDone != last.LayersTotal {
		// Not the whole image: what `<runtime> pull` still does is unknown.
		write(nil)
	}
	return func() { _ = os.Remove(instance.relayImagePullPath()) }
}

// pullImageThroughAPI pulls the image with POST /images/create, calls write
// as the pull advances and returns the last count; nil when nothing could be
// counted.
func (p *relayLaunchPlan) pullImageThroughAPI(ctx context.Context, write func(*RelayImagePullProgressV1)) *RelayImagePullProgressV1 {
	host, repo, reference, ok := splitRelayImage(p.image)
	if !ok {
		return nil
	}
	sizes := relayImageLayers(ctx, p.image)
	if len(sizes) == 0 {
		return nil
	}
	socket, stop, ok := p.runtimeAPISocket(ctx)
	defer stop()
	if !ok {
		return nil
	}
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}}
	defer client.CloseIdleConnections()
	query := url.Values{"fromImage": {host + "/" + repo}, "tag": {reference}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://runtime/images/create?"+query.Encode(), nil)
	if err != nil {
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	count := relayPullCount{sizes: sizes, have: map[string]int64{}, done: map[string]bool{}}
	var last *RelayImagePullProgressV1
	var written time.Time
	stream := json.NewDecoder(resp.Body)
	for {
		var event relayPullEvent
		if stream.Decode(&event) != nil {
			return last // the end of the pull, or a broken stream
		}
		if !count.add(event) {
			continue
		}
		last = count.progress()
		// The last layer is always written: docker unpacks for a while after it.
		if time.Since(written) >= relayImagePullInterval || last.LayersDone == last.LayersTotal {
			written = time.Now()
			write(last)
		}
	}
}

// relayPullEvent is one line of the POST /images/create stream.
type relayPullEvent struct {
	ID       string `json:"id"`
	Status   string `json:"status"`
	Progress struct {
		Current int64 `json:"current"`
	} `json:"progressDetail"`
}

// relayPullCount adds the events up. Every map is keyed by the layer's short
// ID, the first 12 hex digits of its digest, which is what both runtimes send.
type relayPullCount struct {
	sizes map[string]int64
	have  map[string]int64
	done  map[string]bool
}

// add takes one event and reports whether the count changed. Events about
// anything but the image's layers (its config, the tag, the digest) are not
// counted. Neither are "Pulling fs layer", which docker can send for an image
// that is up to date, and "Extracting", whose bytes are not download.
func (c *relayPullCount) add(e relayPullEvent) bool {
	size, ok := c.sizes[e.ID]
	if !ok || c.done[e.ID] {
		return false
	}
	before, seen := c.have[e.ID]
	switch e.Status {
	case "Downloading":
		c.have[e.ID] = max(0, min(e.Progress.Current, size))
		return !seen || c.have[e.ID] != before
	case "Already exists", "Download complete", "Pull complete":
		c.have[e.ID], c.done[e.ID] = size, true
		return true
	}
	return false
}

func (c *relayPullCount) progress() *RelayImagePullProgressV1 {
	out := &RelayImagePullProgressV1{LayersTotal: len(c.sizes), LayersDone: len(c.done)}
	for _, size := range c.sizes {
		out.BytesTotal += size
	}
	for _, have := range c.have {
		out.BytesDone += have
	}
	return out
}

// runtimeAPISocket finds the unix socket of the runtime's API. Docker's daemon
// always has one, named by the CLI's current context. Podman has no daemon, so
// this runs `podman system service` for the length of the pull, on a socket in
// a private temporary directory. stop is never nil.
func (p *relayLaunchPlan) runtimeAPISocket(ctx context.Context) (socket string, stop func(), ok bool) {
	stop = func() {}
	if p.runtime != "podman" {
		out, err := relayRuntimeOutput(ctx, p.env.environ(), p.runtime, "context", "inspect", "--format", "{{.Endpoints.docker.Host}}")
		if err != nil {
			return "", stop, false
		}
		socket, ok = strings.CutPrefix(strings.TrimSpace(out), "unix://")
		return socket, stop, ok
	}
	dir, err := os.MkdirTemp("", "hive-pull-") // 0700
	if err != nil {
		return "", stop, false
	}
	socket = filepath.Join(dir, "podman.sock")
	serviceCtx, cancel := context.WithCancel(ctx)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		// --time=5: should this launcher be killed, the service ends by itself
		// 5 seconds after its last connection.
		_ = relayRuntimeRunCommand(serviceCtx, p.env.environ(), nil, nil, p.runtime, "system", "service", "--time=5", "unix://"+socket)
	}()
	stop = func() {
		cancel()
		<-exited
		_ = os.RemoveAll(dir)
	}
	deadline := time.After(relayPodmanServiceWait)
	for {
		if conn, err := net.Dial("unix", socket); err == nil {
			_ = conn.Close()
			return socket, stop, true
		}
		select {
		case <-exited: // podman's remote client (macOS) has no service command
			return "", stop, false
		case <-deadline:
			return "", stop, false
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// splitRelayImage splits "host/repo:tag" or "host/repo@digest". A name without
// a registry host is refused: the two runtimes resolve it differently.
func splitRelayImage(image string) (host, repo, reference string, ok bool) {
	host, rest, found := strings.Cut(image, "/")
	if !found || (!strings.ContainsAny(host, ".:") && host != "localhost") {
		return "", "", "", false
	}
	rest, digest, pinned := strings.Cut(rest, "@")
	repo, tag, tagged := strings.Cut(rest, ":")
	switch {
	case pinned:
		reference = digest
	case tagged:
		reference = tag
	default:
		reference = "latest"
	}
	return host, repo, reference, repo != "" && reference != ""
}

// relayManifestTypes are the manifest formats the lookup reads.
const relayManifestTypes = "application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, " +
	"application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json"

// relayManifest is an image manifest (Layers) or an index of them (Manifests).
type relayManifest struct {
	Manifests []struct {
		Digest   string `json:"digest"`
		Platform struct {
			OS           string `json:"os"`
			Architecture string `json:"architecture"`
		} `json:"platform"`
	} `json:"manifests"`
	Layers []struct {
		Digest string `json:"digest"`
		Size   int64  `json:"size"`
	} `json:"layers"`
}

// fetchRelayImageLayers reads the compressed size of each distinct layer of
// the image for this machine's architecture, keyed by short ID. It asks the
// registry anonymously and reads no credential; nil means not known (a
// private image, no network, an unusual registry).
func fetchRelayImageLayers(ctx context.Context, image string) map[string]int64 {
	host, repo, reference, ok := splitRelayImage(image)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, relayRegistryWait)
	defer cancel()
	base := "https://" + host + "/v2/" + repo + "/manifests/"
	token := ""
	var manifest relayManifest
	challenge, err := relayRegistryJSON(ctx, base+reference, token, &manifest)
	if err != nil && challenge != "" {
		if token = relayRegistryToken(ctx, challenge); token == "" {
			return nil
		}
		_, err = relayRegistryJSON(ctx, base+reference, token, &manifest)
	}
	if err != nil {
		return nil
	}
	for _, m := range manifest.Manifests {
		if m.Platform.OS == "linux" && m.Platform.Architecture == runtime.GOARCH {
			if _, err := relayRegistryJSON(ctx, base+m.Digest, token, &manifest); err != nil {
				return nil
			}
			break
		}
	}
	sizes := map[string]int64{}
	for _, layer := range manifest.Layers {
		_, hex, _ := strings.Cut(layer.Digest, ":")
		if len(hex) < 12 || layer.Size < 0 {
			return nil
		}
		sizes[hex[:12]] = layer.Size
	}
	return sizes
}

// relayRegistryJSON decodes one https GET into out. On 401 it returns the
// WWW-Authenticate challenge with the error.
func relayRegistryJSON(ctx context.Context, address, token string, out any) (challenge string, err error) {
	if !strings.HasPrefix(address, "https://") {
		return "", errors.New("registry address is not https")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", relayManifestTypes)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := relayRegistryClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusUnauthorized {
			challenge = resp.Header.Get("WWW-Authenticate")
		}
		return challenge, fmt.Errorf("registry answered %s", resp.Status)
	}
	return "", json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(out)
}

var relayChallengeParam = regexp.MustCompile(`([a-z]+)="([^"]*)"`)

// relayRegistryToken gets the anonymous pull token a Bearer challenge asks for.
func relayRegistryToken(ctx context.Context, challenge string) string {
	if !strings.HasPrefix(challenge, "Bearer ") {
		return ""
	}
	realm, query := "", url.Values{}
	for _, m := range relayChallengeParam.FindAllStringSubmatch(challenge, -1) {
		if m[1] == "realm" {
			realm = m[2]
		} else {
			query.Set(m[1], m[2])
		}
	}
	var answer struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if _, err := relayRegistryJSON(ctx, realm+"?"+query.Encode(), "", &answer); err != nil {
		return ""
	}
	if answer.Token != "" {
		return answer.Token
	}
	return answer.AccessToken
}
