// Command effectdemo runs one external write through the effect ledger and
// records the result in the audit chain.
//
// The fake service applies the write and then loses the answer, which is the
// ambiguous case the ledger exists for. The next call reconciles against the
// service's own state instead of writing twice.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	"github.com/hivecommons/hive/crux/audit"
	"github.com/hivecommons/hive/crux/effectledger"
)

// fakeService is an external service that applies a write before its response
// is lost.
type fakeService struct {
	mu      sync.Mutex
	records map[string]struct{}
	writes  int
}

func newFakeService() *fakeService {
	return &fakeService{records: map[string]struct{}{}}
}

func (s *fakeService) Write(_ context.Context, payload []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writes++
	s.records[string(payload)] = struct{}{}
	return errors.New("connection reset after the write")
}

func (s *fakeService) Has(_ context.Context, payload []byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.records[string(payload)]
	return ok
}

func (s *fakeService) Writes() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writes
}

// serviceReconciler answers from the service's own state.
type serviceReconciler struct{ service *fakeService }

func (r serviceReconciler) Reconcile(ctx context.Context, e effectledger.Effect) (effectledger.Outcome, error) {
	if r.service.Has(ctx, e.Payload) {
		return effectledger.Applied, nil
	}
	return effectledger.NotApplied, nil
}

func entry(out io.Writer, dir string) error {
	ctx := context.Background()
	ledger, err := effectledger.Open(filepath.Join(dir, "effects.jsonl"))
	if err != nil {
		return err
	}
	defer ledger.Close()
	chain, err := audit.Open(filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		return err
	}
	service := newFakeService()
	gate := &effectledger.Gate{
		Ledger:     ledger,
		Reconciler: serviceReconciler{service: service},
	}
	e := effectledger.Effect{
		Kind:           "record.write",
		Target:         "record/42",
		Payload:        []byte(`{"name":"demo"}`),
		IdempotencyKey: "demo-1",
	}
	write := func(context.Context) error { return service.Write(ctx, e.Payload) }

	first, firstErr := gate.Execute(ctx, e, write)
	second, err := gate.Execute(ctx, e, write)
	if err != nil {
		return err
	}
	rec, err := chain.Append(ctx, audit.Record{
		Actor:   "effectdemo",
		Subject: e.Target,
		Action:  "effect." + string(second),
		Detail:  json.RawMessage(fmt.Sprintf(`{"kind":%q,"target":%q}`, e.Kind, e.Target)),
	})
	if err != nil {
		return err
	}
	report, err := audit.Verify(filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "first=%s ambiguous=%v outcome=%s writes=%d seq=%d audit_ok=%v\n",
		first, errors.Is(firstErr, effectledger.ErrAmbiguous), second, service.Writes(), rec.Seq, report.OK())
	return nil
}

func runIn(out, errOut io.Writer, dir string) int {
	if err := entry(out, dir); err != nil {
		fmt.Fprintln(errOut, "effectdemo:", err)
		return 1
	}
	return 0
}

func run(out, errOut io.Writer) int {
	dir, err := os.MkdirTemp("", "effectdemo-")
	if err != nil {
		fmt.Fprintln(errOut, "effectdemo:", err)
		return 1
	}
	defer os.RemoveAll(dir)
	return runIn(out, errOut, dir)
}

func main() {
	if code := run(os.Stdout, os.Stderr); code != 0 {
		os.Exit(code)
	}
}
