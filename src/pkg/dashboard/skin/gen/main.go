// Command gen writes skin.schema.json from the Go types in package skin. It
// is wired to `go generate` in package skin and to `make skin-schema`.
//
// With -check it writes nothing and exits non-zero when the committed file
// is not byte-identical to SchemaJSON. TestSchemaFileIsGenerated performs
// the same check in CI, comparing the parsed documents.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/hivecommons/hive/pkg/dashboard/skin"
)

// schemaJSON is skin.SchemaJSON, a variable so the test can make it fail.
var schemaJSON = skin.SchemaJSON

func main() {
	os.Exit(run(os.Args[1:], os.Stderr))
}

// run is main without the process exit: 0 on success, 1 when -check finds
// the file stale, 2 on any other error.
func run(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("gen", flag.ContinueOnError)
	fs.SetOutput(stderr)
	out := fs.String("out", skin.SchemaFile, "schema file to write")
	check := fs.Bool("check", false, "compare only; exit 1 if -out is not up to date")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	want, err := schemaJSON()
	if err != nil {
		fmt.Fprintln(stderr, "gen:", err)
		return 2
	}
	if *check {
		have, err := os.ReadFile(*out)
		if err != nil {
			fmt.Fprintln(stderr, "gen:", err)
			return 2
		}
		if !bytes.Equal(have, want) {
			fmt.Fprintf(stderr, "gen: %s is stale; run `make skin-schema`\n", *out)
			return 1
		}
		return 0
	}
	if err := os.WriteFile(*out, want, 0o644); err != nil {
		fmt.Fprintln(stderr, "gen:", err)
		return 2
	}
	return 0
}
