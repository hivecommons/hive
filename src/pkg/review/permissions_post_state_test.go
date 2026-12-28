package review

import (
	"slices"
	"strings"
	"testing"
)

const readOnlyPostStateBase = `name: audit
on:
  pull_request:
permissions:
  contents: read
jobs:
  audit:
    runs-on: ubuntu-latest
    env:
      contents: write
      id-token: write
    steps:
      - run: |
          echo start
          contents: read
`

// hivecommons/hive#27328: the release is decided by what the workflow grants
// before and after, not by what the changed lines look like.
func TestWorkflowPermissionsReadOnlyPostState(t *testing.T) {
	edit := func(old, with string) string {
		t.Helper()
		if strings.Count(readOnlyPostStateBase, old) != 1 {
			t.Fatalf("fixture: %q must occur once", old)
		}
		return strings.Replace(readOnlyPostStateBase, old, with, 1)
	}
	top := "permissions:\n  contents: read\n"
	cases := []struct {
		name   string
		before string // readOnlyPostStateBase when empty
		after  string
		want   []string // nil: not proved
	}{
		{name: "read scope added to an existing block", after: edit(top, top+"  actions: read\n"), want: []string{"actions: read"}},
		{name: "read-only job block added", after: edit("    env:\n", "    permissions:\n      checks: read\n      actions: read\n    env:\n"), want: []string{"actions: read", "checks: read"}},
		{name: "scope raised from none to read", before: edit(top, top+"  actions: none\n"), after: edit(top, top+"  actions: read\n"), want: []string{"actions: read"}},
		{name: "unchanged write scope beside the addition", before: edit(top, top+"  issues: write\n"), after: edit(top, top+"  issues: write\n  actions: read\n"), want: []string{"actions: read"}},

		{name: "added header turns unchanged env entries into grants", after: edit("    env:\n", "    env:\n    permissions:\n      actions: read\n")},
		{name: "scope-shaped line under env", after: edit("    env:\n", "    env:\n      actions: read\n")},
		{name: "scope-shaped line in a run script", after: edit("          echo start\n", "          echo start\n          actions: read\n")},
		{name: "write scope added", after: edit(top, top+"  issues: write\n")},
		{name: "scope raised from read to write", after: edit(top, "permissions:\n  contents: write\n")},
		{name: "id-token granted", after: edit(top, top+"  id-token: write\n")},
		{name: "blanket read-all replaces the block", after: edit(top, "permissions: read-all\n")},
		{name: "read-all job block added", after: edit("    env:\n", "    permissions: read-all\n    env:\n")},
		{name: "block removed", after: edit(top, "")},
		{name: "empty block value", after: edit(top, "permissions:\n")},
		{name: "unknown scope", after: edit(top, top+"  everything: read\n")},
		{name: "duplicate key", after: edit(top, top+"  actions: read\n  contents: write\n")},
		{name: "anchor", after: edit(top, "permissions: &grant\n  contents: read\n  actions: read\n")},
		{name: "second document", after: edit(top, top+"  actions: read\n") + "---\npermissions: write-all\n"},
		{name: "invalid YAML", after: "permissions: ["},
		{name: "empty file", after: ""},
		{name: "trigger changed alongside", after: strings.Replace(edit(top, top+"  actions: read\n"), "  pull_request:\n", "  push:\n", 1)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := tc.before
			if before == "" {
				before = readOnlyPostStateBase
			}
			got, ok := WorkflowPermissionsReadOnlyPostState(before, tc.after)
			if ok != (tc.want != nil) || (ok && !slices.Equal(got, tc.want)) {
				t.Fatalf("got %v ok=%v, want %v", got, ok, tc.want)
			}
		})
	}
}

// The security review may have held a workflow for what its trigger exposes,
// which the added scope says nothing about.
func TestWorkflowPermissionsReadOnlyPostStateTriggers(t *testing.T) {
	for _, tc := range []struct {
		on   string
		want bool
	}{
		{"on: push", true},
		{"on: [push, pull_request]", true},
		{"on:\n  merge_group:\n  schedule:\n    - cron: '0 0 * * *'", true},
		{"on: pull_request_target", false},
		{"on: [push, workflow_run]", false},
		{"on:\n  push:\n  issue_comment:", false},
		{"on: workflow_call", false},
		{"on: []", false},
		{"name: no trigger", false},
	} {
		body := "\npermissions:\n  contents: read\nACTIONSjobs:\n  a:\n    runs-on: ubuntu-latest\n"
		before := tc.on + strings.Replace(body, "ACTIONS", "", 1)
		after := tc.on + strings.Replace(body, "ACTIONS", "  actions: read\n", 1)
		if _, ok := WorkflowPermissionsReadOnlyPostState(before, after); ok != tc.want {
			t.Errorf("%q: ok = %v, want %v", tc.on, ok, tc.want)
		}
	}
}
