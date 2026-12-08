package config

import (
	"reflect"
	"strings"
	"testing"
)

// TestNoFleetWideWebhookSecretConfigKey is the #22441 config invariant: the
// GitHub App webhook secret is PER-HIVE and must never be a config-layering
// key. A `github.webhook_secret` (or any `webhook_secret`) key could be
// inherited across hives from a shared config layer, which is exactly the
// fleet-wide secret this design forbids. The secret lives only in the hive's
// own /data/github-webhook-secret.key (or its own env var); `webhook_secret_env`
// is allowed because it names an env var, not a shared value.
func TestNoFleetWideWebhookSecretConfigKey(t *testing.T) {
	var cfg Config
	walkYAMLKeys(t, reflect.TypeOf(cfg), "Config", map[reflect.Type]bool{}, func(path, key string) {
		if key == "webhook_secret" {
			t.Errorf("config layering key %q at %s would be a fleet-wide webhook secret; the secret must stay per-hive", key, path)
		}
	})
}

func walkYAMLKeys(t *testing.T, typ reflect.Type, path string, seen map[reflect.Type]bool, visit func(path, key string)) {
	t.Helper()
	for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array || typ.Kind() == reflect.Map {
		if typ.Kind() == reflect.Map {
			typ = typ.Elem()
			continue
		}
		typ = typ.Elem()
	}
	if typ.Kind() != reflect.Struct {
		return
	}
	if typ.PkgPath() != reflect.TypeOf(Config{}).PkgPath() {
		return // only walk this package's config types
	}
	if seen[typ] {
		return
	}
	seen[typ] = true
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		if !f.IsExported() {
			continue
		}
		key := strings.Split(f.Tag.Get("yaml"), ",")[0]
		if key != "" && key != "-" {
			visit(path+"."+f.Name, key)
		}
		walkYAMLKeys(t, f.Type, path+"."+f.Name, seen, visit)
	}
}
