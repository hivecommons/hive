package config

import (
	"fmt"
	"os"
	"strings"
)

// Kiro API-key delivery for pi agents (hivecommons/hive#22037). pi's
// pi-kiro-api provider reads its key from KIRO_API_KEY. Hive reads the key
// from a mounted secret file at LAUNCH time and hands it only to pi agents on
// a kiro-api-key/* model, so the value never sits in the container-wide
// environment, in hive.yaml, in argv or in logs.
const (
	// KiroAPIKeyEnvVar is the env var the pi-kiro-api provider reads. It is the
	// name injected INTO the agent's tmux environment, never set on the hive
	// process.
	KiroAPIKeyEnvVar = "KIRO_API_KEY" // #nosec G101 -- env var name, not a credential

	// DefaultKiroAPIKeyFile is the key file read when KiroAPIKeyFileEnv is not
	// set. Matches the read-only /secrets volume used for k8s Secret mounts.
	DefaultKiroAPIKeyFile = "/secrets/kiro_api_key" // #nosec G101 -- path to the secret file, not a credential

	// KiroAPIKeyFileEnv overrides the key file PATH (never the key value). The
	// override must still live under the managed secret roots
	// (SecretFilePathAllowed); a path elsewhere is refused.
	KiroAPIKeyFileEnv = "HIVE_KIRO_API_KEY_FILE" // #nosec G101 -- env var name, not a credential

	// KiroModelPrefix is the pi model namespace served by the pi-kiro-api
	// provider. Only agents on a model under it receive the key.
	KiroModelPrefix = "kiro-api-key/"
)

// KiroAPIKeyFile returns the configured Kiro key file path: the
// KiroAPIKeyFileEnv override when set, else DefaultKiroAPIKeyFile.
func KiroAPIKeyFile() string {
	if p := strings.TrimSpace(os.Getenv(KiroAPIKeyFileEnv)); p != "" {
		return p
	}
	return DefaultKiroAPIKeyFile
}

// UsesKiroAPIKey reports whether an agent on backend with model needs the Kiro
// key: a pi agent whose model is a kiro-api-key/* model.
func UsesKiroAPIKey(backend, model string) bool {
	return backend == "pi" && strings.HasPrefix(strings.TrimSpace(model), KiroModelPrefix)
}

// ReadKiroAPIKey reads the Kiro API key from KiroAPIKeyFile. It returns the
// key and the path it came from, or an error naming the path (never a value)
// when the path is outside the managed secret roots, unreadable, or empty.
func ReadKiroAPIKey() (key, path string, err error) {
	path = KiroAPIKeyFile()
	if !SecretFilePathAllowed(path) {
		return "", path, fmt.Errorf("kiro API key file %s is outside the allowed secret directories", path)
	}
	data, err := readSecretFile(path)
	if err != nil {
		return "", path, fmt.Errorf("kiro API key file %s is not readable: %w", path, err)
	}
	key = strings.TrimSpace(string(data))
	if key == "" {
		return "", path, fmt.Errorf("kiro API key file %s is empty", path)
	}
	return key, path, nil
}
