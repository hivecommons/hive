package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/customers"
)

// colony mode opens colony.db beside people.json; a store with none attached never
// creates it.
func TestWireCustomersStoreMode(t *testing.T) {
	t.Setenv(config.EnvCustomersStore, "")
	dir := t.TempDir()
	data := filepath.Join(dir, "customers")
	svc, stop := wireCustomersAtMode(data, filepath.Join(dir, "graph"), customers.StoreJSON, nil, nil)
	if svc == nil {
		t.Fatal("json mode did not wire")
	}
	stop()
	if _, err := os.Stat(filepath.Join(data, customers.ColonyFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("json mode created colony.db: %v", err)
	}

	svc, stop = wireCustomersAtMode(data, filepath.Join(dir, "graph"), customers.StoreColony, nil, nil)
	if svc == nil {
		t.Fatal("colony mode did not wire")
	}
	t.Cleanup(stop)
	if svc.svc.Store().Colony().Mode() != customers.StoreColony {
		t.Fatal("colony mode attached no colony store")
	}
	if _, err := os.Stat(filepath.Join(data, customers.ColonyFileName)); err != nil {
		t.Fatalf("colony mode: %v", err)
	}
	p, err := svc.svc.Add(ownerViewer, "Ada", []customers.Identity{{Kind: customers.KindGitHub, Value: "ada"}})
	if err != nil {
		t.Fatal(err)
	}
	par, err := svc.svc.Store().ColonyParity()
	if err != nil || par.JSONPeople == 0 || par.ColonyPeople != par.JSONPeople || par.Mismatches != 0 {
		t.Fatalf("parity = %+v, %v", par, err)
	}
	if _, err := svc.svc.Forget(ownerViewer, p.ID); err != nil {
		t.Fatal(err)
	}
	// The forgotten person is gone, and the two stores still agree (the
	// viewer's own dashboard profile may have been created meanwhile).
	if _, err := svc.svc.Store().Get(p.ID); !errors.Is(err, customers.ErrNotFound) {
		t.Fatalf("the forgotten person is still in people.json: %v", err)
	}
	after, err := svc.svc.Store().ColonyParity()
	if err != nil || after.JSONPeople != after.ColonyPeople || after.JSONIdentities != after.ColonyIdent || after.Mismatches != 0 {
		t.Fatalf("parity after forget = %+v (before %+v), %v", after, par, err)
	}
	if !svc.svc.Store().Forgotten(customers.KindGitHub, "ada") {
		t.Fatal("the forgotten login has no tombstone")
	}
}

func TestCustomersStoreModeFromConfig(t *testing.T) {
	// colony is the only store (#20150): every saved or env value, the
	// retired json and shadow included, runs the colony store.
	for _, env := range []string{"", "json", "shadow", "colony"} {
		t.Setenv(config.EnvCustomersStore, env)
		for _, saved := range []string{"", "json", "shadow", "colony", "colony-only", "nonsense"} {
			cfg := &config.Config{Customers: config.CustomersConfig{Store: saved}}
			if got := customers.ParseStoreMode(cfg.CustomersStoreMode()); got != customers.StoreColonyOnly {
				t.Fatalf("env %q saved %q = %q, want the colony store", env, saved, got)
			}
		}
	}
}

// A spoke upgraded onto the colony store (#20150) from the json era, from
// the shadow default or from the old colony mode: the first boot imports
// every person, verifies the copy, renames people.json to *.migrated (never
// deletes it), loses nobody, and writes no JSON afterwards; a restart keeps
// everyone.
func TestWireCustomersDefaultUpgrade(t *testing.T) {
	for _, prev := range []customers.StoreMode{customers.StoreJSON, customers.StoreColony} {
		t.Run(string(prev), func(t *testing.T) {
			t.Setenv(config.EnvCustomersStore, "")
			dir := t.TempDir()
			data := filepath.Join(dir, "customers")
			graph := filepath.Join(dir, "graph")
			svc, stop := wireCustomersAtMode(data, graph, prev, nil, nil)
			if svc == nil {
				t.Fatalf("%s mode did not wire", prev)
			}
			ada, err := svc.svc.Add(ownerViewer, "Ada Example", []customers.Identity{{Kind: customers.KindGitHub, Value: "ada-example"}})
			if err != nil {
				t.Fatal(err)
			}
			bea, err := svc.svc.Add(ownerViewer, "Bea Example", []customers.Identity{{Kind: customers.KindGitHub, Value: "bea-example"}})
			if err != nil {
				t.Fatal(err)
			}
			stop()
			before, err := os.ReadFile(filepath.Join(data, customers.FileName))
			if err != nil {
				t.Fatal(err)
			}

			mode := customers.ParseStoreMode((&config.Config{}).CustomersStoreMode())
			svc, stop = wireCustomersAtMode(data, graph, mode, nil, nil)
			if svc == nil {
				t.Fatalf("the colony store did not wire over a %s store", prev)
			}
			for _, want := range []customers.PersonView{ada, bea} {
				if got, err := svc.svc.Store().Get(want.ID); err != nil || got.Name != want.Name {
					t.Fatalf("%s after the upgrade from %s = %+v, %v", want.Name, prev, got, err)
				}
			}
			if _, err := os.Stat(filepath.Join(data, customers.FileName)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("people.json still in place after the upgrade: %v", err)
			}
			kept, _ := filepath.Glob(filepath.Join(data, customers.FileName+customers.MigratedSuffix+"*"))
			if len(kept) != 1 {
				t.Fatalf("people.json*.migrated = %v, want one kept copy", kept)
			}
			if got, err := os.ReadFile(kept[0]); err != nil || string(got) != string(before) {
				t.Fatalf("the kept copy is not people.json as it stood: %v", err)
			}
			if _, err := svc.svc.Add(ownerViewer, "Cy Example", []customers.Identity{{Kind: customers.KindGitHub, Value: "cy-example"}}); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(data, customers.FileName)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a write after the upgrade recreated people.json: %v", err)
			}
			stop()

			svc, stop = wireCustomersAtMode(data, graph, mode, nil, nil)
			if svc == nil {
				t.Fatal("the colony store did not wire on restart")
			}
			t.Cleanup(stop)
			people := svc.svc.Store().People()
			names := map[string]bool{}
			for _, p := range people {
				names[p.Name] = true
			}
			for _, n := range []string{"Ada Example", "Bea Example", "Cy Example"} {
				if !names[n] {
					t.Fatalf("%s lost after restart: %v", n, names)
				}
			}
		})
	}
}

// When the colony store cannot be opened, the Customers section stays off:
// nothing falls back to writing a JSON store a later boot would take as
// the truth, and people.json and colony.db are left exactly as they were.
func TestWireCustomersDefaultDamagedStoreLeavesDataAlone(t *testing.T) {
	t.Setenv(config.EnvCustomersStore, "")
	dir := t.TempDir()
	data := filepath.Join(dir, "customers")
	graph := filepath.Join(dir, "graph")
	svc, stop := wireCustomersAtMode(data, graph, customers.StoreJSON, nil, nil)
	if svc == nil {
		t.Fatal("json mode did not wire")
	}
	if _, err := svc.svc.Add(ownerViewer, "Bea Example", []customers.Identity{{Kind: customers.KindGitHub, Value: "bea-example"}}); err != nil {
		t.Fatal(err)
	}
	stop()
	people, err := os.ReadFile(filepath.Join(data, customers.FileName))
	if err != nil {
		t.Fatal(err)
	}
	garbage := []byte("not a bbolt file")
	if err := os.WriteFile(filepath.Join(data, customers.ColonyFileName), garbage, 0o600); err != nil {
		t.Fatal(err)
	}
	svc, stop = wireCustomersAtMode(data, graph, customers.ParseStoreMode((&config.Config{}).CustomersStoreMode()), nil, nil)
	if svc != nil {
		stop()
		t.Fatal("a damaged colony.db left the Customers section on")
	}
	if left, _ := os.ReadFile(filepath.Join(data, customers.ColonyFileName)); string(left) != string(garbage) {
		t.Fatal("colony.db was rewritten")
	}
	if left, _ := os.ReadFile(filepath.Join(data, customers.FileName)); string(left) != string(people) {
		t.Fatal("people.json was changed")
	}
}

// A data directory whose people.json is in colony.db only is never started
// outside the colony store: that would begin an empty people.json. Nothing
// writes the JSON back on such a boot (#20150).
func TestWireCustomersOutsideColonyRefusesMigratedStore(t *testing.T) {
	t.Setenv(config.EnvCustomersStore, "")
	dir := t.TempDir()
	data := filepath.Join(dir, "customers")
	graph := filepath.Join(dir, "graph")
	svc, stop := wireCustomersAtMode(data, graph, customers.StoreJSON, nil, nil)
	if svc == nil {
		t.Fatal("json state did not wire")
	}
	if _, err := svc.svc.Add(ownerViewer, "Ada Example", []customers.Identity{{Kind: customers.KindGitHub, Value: "ada-example"}}); err != nil {
		t.Fatal(err)
	}
	stop()
	svc, stop = wireCustomersAtMode(data, graph, customers.StoreColonyOnly, nil, nil)
	if svc == nil {
		t.Fatal("colony store did not wire")
	}
	stop()
	for _, mode := range []customers.StoreMode{customers.StoreJSON, customers.StoreColony} {
		if svc, stop := wireCustomersAtMode(data, graph, mode, nil, nil); svc != nil {
			stop()
			t.Fatalf("%s state started over a colony-only store", mode)
		}
		if _, err := os.Stat(filepath.Join(data, customers.FileName)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s state wrote people.json back: %v", mode, err)
		}
	}
}
