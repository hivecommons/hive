package hivedefault

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"

	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// bundled is hive-default as it ships: hive-default/<version>.json, laid out
// as the store lays out a saved model (hivecommons/hive#28654). A test keeps
// it identical to Generate but for its lineage block, which says where it came
// from and what it assumes about its forge, and which nothing compiled reads.
//
//go:embed hive-default/1.json
var bundled []byte

// load decodes and compiles b the way the store does a saved model, and
// refuses a file that is not hive-default at Version.
func load(b []byte) (*workflowmodel.Model, error) {
	var m workflowmodel.Model
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	if m.Metadata.Name != Name || m.Spec.Meta.Version != Version {
		return nil, fmt.Errorf("file holds %s@%s, want %s@%s", m.Metadata.Name, m.Spec.Meta.Version, Name, Version)
	}
	if _, diags, err := workflowmodel.Compile(&m); err != nil {
		return nil, fmt.Errorf("compile: %w (%d diagnostics)", err, len(diags))
	}
	return &m, nil
}

// loadOrGenerate returns the model in b, or the generated one and the reason
// b cannot be used. Every repository without its own workflow follows
// hive-default, so a bad file must not stop a hive.
func loadOrGenerate(b []byte) (*workflowmodel.Model, error) {
	m, err := load(b)
	if err != nil {
		return Generate(), err
	}
	return m, nil
}

// bundledUsable checks the shipped file once per process and says so in the
// log when it cannot be used.
var bundledUsable = sync.OnceValue(func() bool {
	_, err := loadOrGenerate(bundled)
	if err != nil {
		slog.Error("the hive-default workflow file is unusable; running the same workflow generated from the stage table", "err", err)
	}
	return err == nil
})

// Model returns hive-default from the file it ships as. Each call returns a
// fresh copy the caller may edit.
func Model() *workflowmodel.Model {
	if !bundledUsable() {
		return Generate()
	}
	var m workflowmodel.Model
	if err := json.Unmarshal(bundled, &m); err != nil {
		return Generate() // unreachable: bundledUsable decoded the same bytes
	}
	return &m
}
