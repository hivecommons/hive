package main

// Bounded reads of the bead store (#20371).
//
// A supervisor's store can hold hundreds of open beads, and `bd list --json`
// used to print every one of them in full — 246 KB on a measured spoke, about
// 60k tokens for an agent in a 131k-token window. The options here let an agent
// ask for exactly the slice it needs ("the 10 least recently confirmed, id and
// title only") instead of piping the whole store through a script, read one
// bead by id (`bd show`), and retire stale beads by age (`bd close
// --older-than`) without reading them first.

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/beads"
)

// Sort keys accepted by `bd list --sort`.
const (
	sortCreated = "created"
	sortUpdated = "updated"
	sortSeen    = "seen"
)

// briefFields is what `bd list --brief` projects each bead to.
var briefFields = []string{"id", "title"}

// beadFieldNames is every JSON field a bead carries, in declaration order. It
// is what --fields validates against, so a typo fails loudly instead of
// printing a column of blanks.
var beadFieldNames = []string{
	"id", "title", "type", "status", "priority", "actor", "external_ref",
	"metadata", "notes", "created_at", "updated_at", "closed_at",
	"last_seen_at", "depends_on",
}

// seenTime is when a bead's condition was last confirmed: its last-seen stamp,
// or its creation time when it was never re-confirmed. It is the order
// `--sort seen` uses and the age `--older-than` measures.
func seenTime(b *beads.Bead) time.Time {
	if t, ok := b.LastSeen(); ok {
		return t
	}
	return b.CreatedAt.Time
}

func sortKeyTime(key string) (func(*beads.Bead) time.Time, error) {
	switch key {
	case sortCreated:
		return func(b *beads.Bead) time.Time { return b.CreatedAt.Time }, nil
	case sortUpdated:
		return func(b *beads.Bead) time.Time { return b.UpdatedAt.Time }, nil
	case sortSeen:
		return seenTime, nil
	}
	return nil, fmt.Errorf("invalid --sort %q (valid: %s, %s, %s)", key, sortCreated, sortUpdated, sortSeen)
}

// parseAge parses a duration for --older-than. It accepts everything
// time.ParseDuration does plus a whole-day suffix ("7d"), because a stale bead
// is measured in days and Go durations stop at hours.
func parseAge(s string) (time.Duration, error) {
	if s == "" {
		return 0, errors.New("empty duration")
	}
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("invalid duration %q", s)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("invalid duration %q", s)
	}
	if d < 0 {
		return 0, fmt.Errorf("invalid duration %q: must not be negative", s)
	}
	return d, nil
}

// parseFields splits and validates a --fields value.
func parseFields(s string) ([]string, error) {
	valid := make(map[string]bool, len(beadFieldNames))
	for _, f := range beadFieldNames {
		valid[f] = true
	}
	var out []string
	for _, f := range strings.Split(s, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if !valid[f] {
			return nil, fmt.Errorf("unknown field %q (valid: %s)", f, strings.Join(beadFieldNames, ","))
		}
		out = append(out, f)
	}
	if len(out) == 0 {
		return nil, errors.New("--fields needs at least one field")
	}
	return out, nil
}

// listQuery is a parsed `bd list` request beyond the store-level filter.
type listQuery struct {
	sortBy    string
	reverse   bool
	limit     int
	olderThan time.Duration // 0 = no age filter
	now       time.Time
}

// apply orders, age-filters and truncates results. It never mutates the
// store's beads; it only reorders the slice List returned.
func (q listQuery) apply(results []*beads.Bead) ([]*beads.Bead, error) {
	key, err := sortKeyTime(q.sortBy)
	if err != nil {
		return nil, err
	}
	if q.olderThan > 0 {
		cutoff := q.now.Add(-q.olderThan)
		kept := results[:0:0]
		for _, b := range results {
			if seenTime(b).Before(cutoff) {
				kept = append(kept, b)
			}
		}
		results = kept
	}
	sort.SliceStable(results, func(i, j int) bool {
		a, b := key(results[i]), key(results[j])
		if q.reverse {
			return a.After(b)
		}
		return a.Before(b)
	})
	if q.limit > 0 && len(results) > q.limit {
		results = results[:q.limit]
	}
	return results, nil
}

// projectBead reduces a bead to the named JSON fields, in the order given.
// A field the bead omits (an unset closed_at, say) is present as null so every
// row has the same shape.
func projectBead(b *beads.Bead, fields []string) (map[string]json.RawMessage, error) {
	raw, err := json.Marshal(b)
	if err != nil {
		return nil, err
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, err
	}
	out := make(map[string]json.RawMessage, len(fields))
	for _, f := range fields {
		if v, ok := all[f]; ok {
			out[f] = v
		} else {
			out[f] = json.RawMessage("null")
		}
	}
	return out, nil
}

// fieldText renders one projected value for line output: strings bare,
// null as empty, everything else as compact JSON.
func fieldText(v json.RawMessage) string {
	if string(v) == "null" {
		return ""
	}
	var s string
	if err := json.Unmarshal(v, &s); err == nil {
		return s
	}
	return string(v)
}

// printFields prints the projection of items: a JSON array of objects with
// --json, otherwise one tab-separated line per bead with no header, which is
// the smallest output an agent can still parse.
func printFields(items []*beads.Bead, fields []string, jsonOut bool) error {
	rows := make([]map[string]json.RawMessage, 0, len(items))
	for _, b := range items {
		row, err := projectBead(b, fields)
		if err != nil {
			return err
		}
		rows = append(rows, row)
	}
	if jsonOut {
		printJSON(rows)
		return nil
	}
	for _, row := range rows {
		cols := make([]string, len(fields))
		for i, f := range fields {
			cols[i] = strings.ReplaceAll(fieldText(row[f]), "\n", " ")
		}
		fmt.Println(strings.Join(cols, "\t"))
	}
	return nil
}

func listFail(format string, a ...interface{}) {
	fmt.Fprintf(os.Stderr, "bd list: "+format+"\n", a...)
	os.Exit(1)
}

// ---------- list ----------

func cmdList(args []string) {
	fs := flag.NewFlagSet("list", flag.ExitOnError)
	jsonOut := fs.Bool("json", false, "Output as JSON")
	statusFilter := fs.String("status", "", "Filter by status")
	actorFilter := fs.String("actor", "", "Filter by actor name")
	limit := fs.Int("limit", 0, "Print at most n beads (0 = all)")
	sortBy := fs.String("sort", sortCreated, "Order by created|updated|seen (oldest first)")
	reverse := fs.Bool("reverse", false, "Reverse the order (newest first)")
	fieldsFlag := fs.String("fields", "", "Comma-separated fields to print, e.g. id,title")
	brief := fs.Bool("brief", false, "Shorthand for --fields id,title")
	olderThan := fs.String("older-than", "", "Only beads not seen within this duration (e.g. 72h, 7d)")
	_ = fs.Parse(args)

	if *limit < 0 {
		listFail("--limit must not be negative")
	}
	var fields []string
	switch {
	case *fieldsFlag != "" && *brief:
		listFail("--fields and --brief are mutually exclusive")
	case *fieldsFlag != "":
		f, err := parseFields(*fieldsFlag)
		if err != nil {
			listFail("%v", err)
		}
		fields = f
	case *brief:
		fields = briefFields
	}
	q := listQuery{sortBy: *sortBy, reverse: *reverse, limit: *limit, now: time.Now()}
	if *olderThan != "" {
		d, err := parseAge(*olderThan)
		if err != nil {
			listFail("--older-than: %v", err)
		}
		q.olderThan = d
	}
	if _, err := sortKeyTime(q.sortBy); err != nil {
		listFail("%v", err)
	}

	store := openStore()
	filter := beads.ListFilter{}
	if *statusFilter != "" {
		s := beads.Status(*statusFilter)
		filter.Status = &s
	}
	if *actorFilter != "" {
		filter.Actor = actorFilter
	}

	results, err := q.apply(store.List(filter))
	if err != nil {
		listFail("%v", err)
	}
	switch {
	case fields != nil:
		if err := printFields(results, fields, *jsonOut); err != nil {
			listFail("%v", err)
		}
	case *jsonOut:
		printJSON(ensureSlice(results))
	default:
		printTable(results)
	}
}

// ---------- show ----------

// cmdShow prints one bead as JSON. A bead has no body, so the full record is
// small; agents reach for `bd show <id>` first, so it exists. --json is
// accepted and ignored because the output is already JSON.
func cmdShow(args []string) {
	var ids []string
	for _, a := range args {
		switch {
		case a == "--json" || a == "-json":
		case a == "-h" || a == "--help":
			fmt.Fprintln(os.Stderr, "Usage: bd show <id> [--json]")
			return
		case strings.HasPrefix(a, "-"):
			fmt.Fprintf(os.Stderr, "bd show: unknown option %q\n", a)
			os.Exit(1)
		default:
			ids = append(ids, a)
		}
	}
	if len(ids) != 1 {
		fmt.Fprintln(os.Stderr, "bd show: requires exactly one bead ID")
		os.Exit(1)
	}
	store := storeFor(openStore(), ids[0])
	b, err := store.Get(ids[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "bd show: %v\n", err)
		os.Exit(1)
	}
	printJSON(b)
}

// ---------- close ----------

// cmdClose closes beads by id (`bd close <id>...`) or by age
// (`bd close --older-than <d> [--actor a] [--dry-run]`). The age form closes
// only open beads whose condition was last confirmed before the cutoff — the
// same age `bd list --older-than` reports — so an advisory agent can retire
// stale findings without listing them first.
func cmdClose(args []string) {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "bd close: requires a bead ID or --older-than <duration>")
		os.Exit(1)
	}
	if !strings.HasPrefix(args[0], "-") {
		closeIDs(args)
		return
	}

	fs := flag.NewFlagSet("close", flag.ExitOnError)
	olderThan := fs.String("older-than", "", "Close open beads not seen within this duration (e.g. 72h, 7d)")
	actor := fs.String("actor", "", "Only close beads of this actor")
	dryRun := fs.Bool("dry-run", false, "Print what would be closed without closing it")
	_ = fs.Parse(args)
	if fs.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "bd close: give bead IDs or --older-than, not both")
		os.Exit(1)
	}
	if *olderThan == "" {
		fmt.Fprintln(os.Stderr, "bd close: requires a bead ID or --older-than <duration>")
		os.Exit(1)
	}
	age, err := parseAge(*olderThan)
	if err != nil || age == 0 {
		if err == nil {
			err = errors.New("must be greater than zero")
		}
		fmt.Fprintf(os.Stderr, "bd close: --older-than: %v\n", err)
		os.Exit(1)
	}

	store := openStore()
	open := beads.StatusOpen
	filter := beads.ListFilter{Status: &open}
	if *actor != "" {
		filter.Actor = actor
	}
	q := listQuery{sortBy: sortSeen, olderThan: age, now: time.Now()}
	stale, err := q.apply(store.List(filter))
	if err != nil {
		fmt.Fprintf(os.Stderr, "bd close: %v\n", err)
		os.Exit(1)
	}
	// Copy ids out before mutating: List returns the store's live pointers.
	ids := make([]string, len(stale))
	titles := make([]string, len(stale))
	for i, b := range stale {
		ids[i], titles[i] = b.ID, b.Title
	}

	reason := "older than " + *olderThan
	verb := "Closed"
	if *dryRun {
		verb = "Would close"
	}
	for i, id := range ids {
		if !*dryRun {
			if err := store.Update(id, func(b *beads.Bead) {
				b.Status = beads.StatusClosed
				if b.Metadata == nil {
					b.Metadata = make(map[string]interface{})
				}
				b.Metadata["close_reason"] = reason
			}); err != nil {
				fmt.Fprintf(os.Stderr, "bd close: %v\n", err)
				os.Exit(1)
			}
		}
		fmt.Printf("%s bead %s\t%s\n", verb, id, titles[i])
	}
	fmt.Printf("%s %d bead(s) (reason: %s)\n", verb, len(ids), reason)
}

func closeIDs(ids []string) {
	own := openStore()
	for _, id := range ids {
		if strings.HasPrefix(id, "-") {
			fmt.Fprintf(os.Stderr, "bd close: unexpected option %q after bead IDs\n", id)
			os.Exit(1)
		}
		if err := writeStoreFor(own, id).Close(id); err != nil {
			fmt.Fprintf(os.Stderr, "bd close: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Closed bead %s\n", id)
	}
}
