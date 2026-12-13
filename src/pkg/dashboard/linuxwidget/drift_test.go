package linuxwidget

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

// TestEmbeddedAssetsMatchAuthoringCopy fails when the embedded Linux widget
// sources drift from the authoring copy at dashboard/linux/: same file set,
// same bytes. Both must be edited together (copy dashboard/linux/ into
// src/pkg/dashboard/linuxwidget/assets/ in the same change). The test skips
// when the repository tree is not present (a module-only checkout).
func TestEmbeddedAssetsMatchAuthoringCopy(t *testing.T) {
	authoring := "../../../../dashboard/linux"
	if _, err := os.Stat(authoring); err != nil {
		if os.IsNotExist(err) {
			t.Skip("authoring Linux widget copy not present (module-only checkout)")
		}
		t.Fatalf("stat %s: %v", authoring, err)
	}
	want := map[string][]byte{}
	err := filepath.WalkDir(authoring, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(authoring, p)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		want[filepath.ToSlash(rel)] = data
		return nil
	})
	if err != nil {
		t.Fatalf("walking %s: %v", authoring, err)
	}
	got := map[string][]byte{}
	err = fs.WalkDir(assets, "assets", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(assets, p)
		if err != nil {
			return err
		}
		got[p[len("assets/"):]] = data
		return nil
	})
	if err != nil {
		t.Fatalf("walking embedded assets: %v", err)
	}
	var names []string
	for name := range want {
		names = append(names, name)
	}
	for name := range got {
		if _, ok := want[name]; !ok {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		w, inWant := want[name]
		g, inGot := got[name]
		switch {
		case !inGot:
			t.Errorf("%s is in dashboard/linux/ but not embedded: copy it into src/pkg/dashboard/linuxwidget/assets/", name)
		case !inWant:
			t.Errorf("%s is embedded but not in dashboard/linux/: remove it or add the authoring copy", name)
		case !bytes.Equal(w, g):
			t.Errorf("embedded %s differs from dashboard/linux/%s: copy the authoring file in the same change", name, name)
		}
	}
	if len(want) == 0 {
		t.Fatal("dashboard/linux/ holds no files")
	}
}
