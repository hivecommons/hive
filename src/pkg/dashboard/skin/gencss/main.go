// Command gencss writes every built-in skin's compiled CSS to the checked-in
// sidecars the Dashboard Mobile Shots workflow loads over file:// (RFC
// #22969 S-08, gate G1). Each theme preset's skin CSS is byte-identical to
// the theme's own, so a screenshot taken with a sidecar applied is a
// screenshot of the theme preset exactly as it rendered before skins existed;
// the authored launch skins carry their own looks, and their sidecars are the
// compiled CSS of their documents.
//
// It is wired to `make skin-shots-css`; with -check it writes nothing and
// exits non-zero when a committed sidecar (or the index) is stale.
// TestShotsCSSSidecarsAreGenerated performs the same check in CI.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/hivecommons/hive/pkg/dashboard/skin"
)

// sidecarDir is where the mobile-shots harness looks for the skin CSS,
// relative to this package: pkg/dashboard/skin/gencss -> pkg/dashboard/webstatic.
const sidecarDir = "../../webstatic/testdata/skins"

// shotsSkin is one index entry: the skin a screenshot matrix row renders.
type shotsSkin struct {
	ID       string   `json:"id"`
	Version  string   `json:"version"`
	Digest   string   `json:"digest"`
	File     string   `json:"file"`
	Surfaces []string `json:"surfaces"`
}

func main() {
	os.Exit(run(os.Args[1:], os.Stderr))
}

// builtins and skinCSS are seams over the skin package so the tests can
// exercise the generator's error branches (the same pattern gen/main.go
// uses with schemaJSON).
var (
	builtins = skin.Builtins
	skinCSS  = skin.CSS
)

// run is main without the process exit: 0 on success, 1 when -check finds a
// stale sidecar, 2 on any other error.
func run(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("gencss", flag.ContinueOnError)
	fs.SetOutput(stderr)
	out := fs.String("out", sidecarDir, "directory holding the skin CSS sidecars")
	check := fs.Bool("check", false, "compare only; exit 1 if any sidecar is stale")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	builtinSkins, err := builtins()
	if err != nil {
		fmt.Fprintln(stderr, "gencss:", err)
		return 2
	}
	files := map[string][]byte{}
	entries := make([]shotsSkin, 0, len(builtinSkins))
	for _, sk := range builtinSkins {
		css, err := skinCSS(sk)
		if err != nil {
			fmt.Fprintln(stderr, "gencss:", err)
			return 2
		}
		name := sidecarName(sk.Metadata.ID)
		files[name] = []byte(css)
		entries = append(entries, shotsSkin{ID: sk.Metadata.ID, Version: sk.Metadata.Version, Digest: sk.Digest, File: name, Surfaces: sk.Metadata.Surfaces})
	}
	index, err := json.MarshalIndent(map[string]any{"skins": entries}, "", "  ")
	if err != nil {
		fmt.Fprintln(stderr, "gencss:", err)
		return 2
	}
	files["index.json"] = append(index, '\n')

	if *check {
		committed, err := os.ReadDir(*out)
		if err != nil {
			fmt.Fprintln(stderr, "gencss:", err)
			return 2
		}
		stale := false
		seen := map[string]bool{}
		for name, want := range files {
			seen[name] = true
			have, err := os.ReadFile(filepath.Join(*out, name))
			if err != nil || !bytes.Equal(have, want) {
				fmt.Fprintf(stderr, "gencss: %s is stale (committed sha256 %s / %d bytes, generated sha256 %s / %d bytes); run `make skin-shots-css`\n",
					filepath.Join(*out, name), sha256Hex(have), len(have), sha256Hex(want), len(want))
				stale = true
			}
		}
		for _, e := range committed {
			if !seen[e.Name()] {
				fmt.Fprintf(stderr, "gencss: %s is no longer generated; remove it\n", filepath.Join(*out, e.Name()))
				stale = true
			}
		}
		if stale {
			return 1
		}
		return 0
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		fmt.Fprintln(stderr, "gencss:", err)
		return 2
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(*out, name), files[name], 0o644); err != nil {
			fmt.Fprintln(stderr, "gencss:", err)
			return 2
		}
	}
	return 0
}

// sha256Hex renders a short content fingerprint for the drift message, so a
// stale sidecar report names both sides even when the bytes cannot be shown.
func sha256Hex(b []byte) string {
	if b == nil {
		return "unreadable"
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// sidecarName maps a skin id to a flat file name; the slash cannot appear in
// a file name.
func sidecarName(id string) string {
	return strings.ReplaceAll(id, "/", "__") + ".css"
}
