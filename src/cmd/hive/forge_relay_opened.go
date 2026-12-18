package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"strings"

	"github.com/hivecommons/hive/pkg/atomicfile"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// The forge relay's record of the change requests it opened (#20826).
//
// A forge has no App bot whose login proves the hive opened a change request,
// and configured forge account names can be personal token users. So the
// relay writes down each change request it creates itself, and the PR base
// gate trusts only that record: a base branch may be stacked on when a record
// names the same repo, change request number and source branch. Agents never
// write this file: it is written only by the hive process, 0600, outside
// every request queue, and a file that is not a regular file owned by the
// hive's own user, or that others can write, is not trusted.
//
// The record is opened once, without following a symlink, and every check
// runs on that descriptor (#20843). Each entry is keyed by the forge instance
// (its normalised base URL) as well as repo, number and head, so a repo that
// is deleted and recreated elsewhere, or moved to another forge_url, never
// matches an entry from before. Entries written before the instance key
// existed match nothing: stacking on those change requests is refused, which
// is the fail-closed direction.

// forgeRelayOpenedPath is where the record is kept, next to the hive's other
// state under /data.
const forgeRelayOpenedPath = "/data/forge-relay-opened-change-requests.json"

// forgeRelayOpenedMax bounds the record; the oldest entries go first.
const forgeRelayOpenedMax = 5000

// forgeRelayOpenedMaxBytes caps the record read; forgeRelayOpenedMax entries
// stay well under it.
const forgeRelayOpenedMaxBytes = 4 << 20

// forgeRelayOpenedOthersWrite is the group and other write bits; a record
// with either set is not trusted.
const forgeRelayOpenedOthersWrite = 0o022

type forgeOpenedChangeRequest struct {
	// Forge is the forge instance's normalised base URL
	// (normalizeForgeInstance). An entry without it matches nothing.
	Forge  string `json:"forge"`
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Head   string `json:"head"`
}

// forgeOpenedKey normalizes a record field set so "widgets" and
// "acme/widgets" name the same repo, and keys it by repo's forge instance.
func forgeOpenedKey(cfg *config.Config, repo string, number int, head string) forgeOpenedChangeRequest {
	repo = strings.TrimSpace(repo)
	instance := normalizeForgeInstance(cfg.ForgeURLForRepo(repo))
	if !strings.Contains(repo, "/") && cfg != nil && cfg.Project.Org != "" {
		repo = cfg.Project.Org + "/" + repo
	}
	return forgeOpenedChangeRequest{
		Forge:  instance,
		Repo:   strings.ToLower(repo),
		Number: number,
		Head:   strings.TrimPrefix(strings.TrimSpace(head), "refs/heads/"),
	}
}

// normalizeForgeInstance reduces a forge base URL to scheme, host, port
// (only when not the scheme's default) and path without a trailing slash,
// with scheme and host lowercased. Anything that is not an absolute http or
// https URL with a host normalises to "", which no entry matches.
func normalizeForgeInstance(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	port := u.Port()
	switch {
	case scheme == "https" && port == "443", scheme == "http" && port == "80":
		port = ""
	case scheme != "https" && scheme != "http":
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if port != "" {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return scheme + "://" + host + strings.TrimRight(u.EscapedPath(), "/")
}

// readForgeOpened loads the record. A missing file is an empty record; any
// other failure, or a file the hive did not write, is an error, so the caller
// fails closed. The file is opened once with O_NOFOLLOW, and the type, mode
// and owner checks run on that descriptor's fstat, so nothing can be swapped
// in between the checks and the read.
func readForgeOpened(path string) ([]forgeOpenedChangeRequest, error) {
	b, fi, err := github.ReadOwnedFile(path, forgeRelayOpenedMaxBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s is not a hive-owned record: %w", path, err)
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm()&forgeRelayOpenedOthersWrite != 0 || github.FileInfoOwnerUID(fi) != os.Geteuid() {
		return nil, fmt.Errorf("%s is not a hive-owned record", path)
	}
	var out []forgeOpenedChangeRequest
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return out, nil
}

// recordForgeOpened adds a change request the relay itself opened.
func recordForgeOpened(path string, rec forgeOpenedChangeRequest) error {
	if path == "" || rec.Forge == "" || rec.Number <= 0 || rec.Head == "" || rec.Repo == "" {
		return fmt.Errorf("incomplete change request record %+v", rec)
	}
	recs, err := readForgeOpened(path)
	if err != nil {
		return err
	}
	for _, r := range recs {
		if r == rec {
			return nil
		}
	}
	recs = append(recs, rec)
	if len(recs) > forgeRelayOpenedMax {
		recs = recs[len(recs)-forgeRelayOpenedMax:]
	}
	b, err := json.Marshal(recs)
	if err != nil {
		return err
	}
	// Keep the file under the read cap, or every later read and write would
	// fail: drop the oldest entries until it fits.
	for len(b) > forgeRelayOpenedMaxBytes && len(recs) > 1 {
		recs = recs[len(recs)/2:]
		if b, err = json.Marshal(recs); err != nil {
			return err
		}
	}
	if len(b) > forgeRelayOpenedMaxBytes {
		return fmt.Errorf("change request record entry is larger than %d bytes", forgeRelayOpenedMaxBytes)
	}
	return atomicfile.WriteFile(path, b, 0o600)
}

// forgeOpenedByHive reports whether the record names rec exactly. A key with
// no forge instance matches nothing, so neither it nor an entry written
// before the instance key existed can allow stacking.
func forgeOpenedByHive(path string, rec forgeOpenedChangeRequest) (bool, error) {
	if path == "" || rec.Forge == "" {
		return false, nil
	}
	recs, err := readForgeOpened(path)
	if err != nil {
		return false, err
	}
	for _, r := range recs {
		if r == rec {
			return true, nil
		}
	}
	return false, nil
}

// forgeOpenedChangeRequestByNumber reports whether the record names a change
// request the relay opened in rec's repo with rec's number, whatever branch it
// was opened from: the edit_pr gate's proof of hive authorship
// (hivecommons/hive#22074). The head is ignored because an edit_pr request
// names a change request, not a branch. A key with no forge instance matches
// nothing, and an entry without a head still matches by number: the record's
// proof is that the relay created the change request, which the number alone
// carries.
func forgeOpenedChangeRequestByNumber(path string, rec forgeOpenedChangeRequest) (bool, error) {
	if path == "" || rec.Forge == "" || rec.Number <= 0 || rec.Repo == "" {
		return false, nil
	}
	recs, err := readForgeOpened(path)
	if err != nil {
		return false, err
	}
	for _, r := range recs {
		if r.Forge == rec.Forge && r.Repo == rec.Repo && r.Number == rec.Number {
			return true, nil
		}
	}
	return false, nil
}
