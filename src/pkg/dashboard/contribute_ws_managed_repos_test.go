package dashboard

import (
	"reflect"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

func TestQualifiedManagedReposQualifiesBareNames(t *testing.T) {
	cfg := &config.Config{}
	cfg.Project.Org = "acme"
	cfg.Project.Repos = []string{"app", "other/lib", " ", "tools"}
	got := qualifiedManagedRepos(cfg)
	want := []string{"acme/app", "other/lib", "acme/tools"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("qualifiedManagedRepos = %v, want %v", got, want)
	}
	if qualifiedManagedRepos(nil) != nil {
		t.Fatal("nil config must yield no repos")
	}
}
