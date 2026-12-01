package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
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

// forgeRelayOpenedPath is where the record is kept, next to the hive's other
// state under /data.
const forgeRelayOpenedPath = "/data/forge-relay-opened-change-requests.json"

// forgeRelayOpenedMax bounds the record; the oldest entries go first.
const forgeRelayOpenedMax = 5000

type forgeOpenedChangeRequest struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Head   string `json:"head"`
}

// forgeOpenedKey normalizes a record field set so "widgets" and
// "acme/widgets" name the same repo.
func forgeOpenedKey(cfg *config.Config, repo string, number int, head string) forgeOpenedChangeRequest {
	repo = strings.TrimSpace(repo)
	if !strings.Contains(repo, "/") && cfg != nil && cfg.Project.Org != "" {
		repo = cfg.Project.Org + "/" + repo
	}
	return forgeOpenedChangeRequest{
		Repo:   strings.ToLower(repo),
		Number: number,
		Head:   strings.TrimPrefix(strings.TrimSpace(head), "refs/heads/"),
	}
}

// readForgeOpened loads the record. A missing file is an empty record; any
// other failure, or a file the hive did not write, is an error, so the caller
// fails closed.
func readForgeOpened(path string) ([]forgeOpenedChangeRequest, error) {
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm()&0o022 != 0 || github.RequestFileOwnerUID(path) != os.Geteuid() {
		return nil, fmt.Errorf("%s is not a hive-owned record", path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []forgeOpenedChangeRequest
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return out, nil
}

// recordForgeOpened adds a change request the relay itself opened.
func recordForgeOpened(path string, rec forgeOpenedChangeRequest) error {
	if path == "" || rec.Number <= 0 || rec.Head == "" || rec.Repo == "" {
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
	return atomicfile.WriteFile(path, b, 0o600)
}

// forgeOpenedByHive reports whether the record names rec exactly.
func forgeOpenedByHive(path string, rec forgeOpenedChangeRequest) (bool, error) {
	if path == "" {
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
