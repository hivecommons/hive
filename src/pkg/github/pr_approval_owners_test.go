package github

import (
	"slices"
	"strings"
	"testing"
)

// Each case is a rule of kubernetes-sigs/prow pkg/repoowners at 52df65096139.
func TestOwnersApproversFollowProw(t *testing.T) {
	const aliases = "aliases:\n  Team:\n    - Ann\n    - other\n  other: [bob]\n"
	for name, tc := range map[string]struct {
		files map[string]string
		path  string
		want  string
	}{
		"every file up to the root adds":                    {map[string]string{".": "approvers: [root]", "a": "approvers: [mid]", "a/b": "approvers: [leaf]"}, "a/b/x.go", "leaf mid root"},
		"a file covers its own directory tree only":         {map[string]string{".": "approvers: [root]", "a": "approvers: [mid]"}, "ab/x.go", "root"},
		"no_parent_owners stops the walk":                   {map[string]string{".": "approvers: [root]", "a": "options: {no_parent_owners: true}\napprovers: [mid]"}, "a/b/x.go", "mid"},
		"no_parent_owners stops it above a deeper file too": {map[string]string{".": "approvers: [root]", "a": "options: {no_parent_owners: true}", "a/b": "approvers: [leaf]"}, "a/b/x.go", "leaf"},
		"no_parent_owners with nobody found goes on":        {map[string]string{".": "approvers: [root]", "a": "options: {no_parent_owners: true}\nreviewers: [mid]"}, "a/x.go", "root"},
		"a filter adds for the paths it matches":            {map[string]string{".": "filters:\n  '.*':\n    approvers: [all]\n  '\\.go$':\n    approvers: [gopher]\n  '\\.md$':\n    approvers: [writer]"}, "a/x.go", "all gopher"},
		"a filter's pattern sees the path below its file":   {map[string]string{"a": "filters:\n  '^b/':\n    approvers: [inner]\n  '^a/':\n    approvers: [never]"}, "a/b/x.go", "inner"},
		"top-level approvers switch the filters off":        {map[string]string{".": "approvers: [top]\nfilters:\n  '.*':\n    approvers: [filtered]"}, "x.go", "top"},
		"so do top-level reviewers alone":                   {map[string]string{".": "reviewers: [top]\nfilters:\n  '.*':\n    approvers: [filtered]"}, "x.go", ""},
		"so do top-level labels alone":                      {map[string]string{".": "labels: [area]\nfilters:\n  '.*':\n    approvers: [filtered]"}, "x.go", ""},
		"an empty top-level list does not":                  {map[string]string{".": "approvers: []\nfilters:\n  '.*':\n    approvers: [filtered]"}, "x.go", "filtered"},
		"a pattern that does not compile is skipped":        {map[string]string{".": "filters:\n  '(':\n    approvers: [never]\n  '.*':\n    approvers: [all]"}, "x.go", "all"},
		"an alias is expanded once":                         {map[string]string{".": "approvers: [team]"}, "x.go", "ann other"},
		"logins lose their at sign and case":                {map[string]string{".": "approvers: ['@Sam']"}, "x.go", "sam"},
		"nobody":                                            {map[string]string{".": "", "a": "# only a comment\n"}, "a/x.go", ""},
	} {
		t.Run(name, func(t *testing.T) {
			members, err := parseOwnersAliases([]byte(aliases))
			if err != nil {
				t.Fatal(err)
			}
			tree := ownersTree{}
			for dir, data := range tc.files {
				if tree[dir], err = parseOwnersFile([]byte(data), members); err != nil {
					t.Fatalf("%s: %v", dir, err)
				}
			}
			var got []string
			for login := range tree.approversOf(tc.path) {
				got = append(got, login)
			}
			slices.Sort(got)
			if strings.Join(got, " ") != tc.want {
				t.Fatalf("approvers of %s = %v, want %q", tc.path, got, tc.want)
			}
		})
	}
}

// What the hive cannot read as Prow would is refused, never guessed at.
func TestOwnersFilesReadWithCertaintyOnly(t *testing.T) {
	for name, data := range map[string]string{
		"not YAML":                    "approvers: [ann",
		"a scalar for a list":         "approvers: ann",
		"a number for a name":         "approvers: [123]",
		"a bare truth value":          "approvers: [yes]",
		"another letter case":         "Reviewers: [ann]\nfilters:\n  '.*':\n    approvers: [bob]",
		"a key given twice":           "approvers: [ann]\napprovers: [bob]",
		"a filter given twice":        "filters:\n  '.*': {approvers: [ann]}\n  '.*': {approvers: [bob]}",
		"a merged mapping":            "x: &x {approvers: [ann]}\n<<: *x",
		"filters that are a list":     "filters: [ann]",
		"another case in the options": "options: {No_Parent_Owners: true}\napprovers: [ann]",
	} {
		if got, err := parseOwnersFile([]byte(data), nil); err == nil {
			t.Errorf("%s: read as %+v, want an error", name, got)
		}
	}
	for name, data := range map[string]string{"a string for the members": "aliases: {team: ann}", "an alias given twice": "aliases:\n  team: [ann]\n  Team: [bob]"} {
		if got, err := parseOwnersAliases([]byte(data)); err == nil {
			t.Errorf("%s: read as %v, want an error", name, got)
		}
	}
}

func TestOwnersFilesProwDoesNotEnter(t *testing.T) {
	for dir, want := range map[string]bool{".": false, "src": false, "vendor/x": false, "vendor/x/y": true, "vendor/x/y/z": true, "build/_output": true, "build/_output/bin": true, "_outputs": false} {
		if got := ownersDirIgnored(dir); got != want {
			t.Errorf("%s ignored = %v, want %v", dir, got, want)
		}
	}
}
