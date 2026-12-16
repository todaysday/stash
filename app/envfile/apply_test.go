//go:build unix

package envfile

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestApplyStatusMatchesSignalOutcomeAndRetryState(t *testing.T) {
	for _, tc := range []struct {
		name       string
		goodSignal bool
	}{
		{name: "signal published", goodSignal: true},
		{name: "signal failed and queued for retry"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			lock, file := filepath.Join(dir, "lock"), filepath.Join(dir, "group.env")
			if err := os.WriteFile(lock, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte("A=one\n"), 0600); err != nil {
				t.Fatal(err)
			}
			signalDir := filepath.Join(dir, "signals")
			if tc.goodSignal {
				if err := os.Mkdir(signalDir, 0700); err != nil {
					t.Fatal(err)
				}
			} else {
				signalDir = filepath.Join(dir, "missing-signals")
			}
			w, err := NewWorkspace(Manifest{
				Lock: lock, ApplySignalDir: signalDir,
				Groups: []Group{{ID: "main", File: file, Services: []string{"worker"}}},
			}, filepath.Join(dir, "state"))
			if err != nil {
				t.Fatal(err)
			}
			if err := w.Init(); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte("A=two\n"), 0600); err != nil {
				t.Fatal(err)
			}
			confirmed, err := w.Pending()
			if err != nil {
				t.Fatal(err)
			}

			previousHelper := applyHelper
			applyHelper = func(context.Context, ApplyRequest) ApplyResult {
				return ApplyResult{OK: true, Message: "Applied", Applied: []string{"main"}, Deferred: []string{"later"}}
			}
			t.Cleanup(func() { applyHelper = previousHelper })

			result, err := w.Apply(context.Background(), false, confirmed)
			if err != nil {
				t.Fatal(err)
			}
			if result.OK != tc.goodSignal {
				t.Fatalf("Apply result: %+v", result)
			}
			history := w.History()
			if len(history) == 0 || history[0].Message != result.Message ||
				!reflect.DeepEqual(history[0].Applied, result.Applied) || !reflect.DeepEqual(history[0].Deferred, result.Deferred) {
				t.Fatalf("history does not match result: result=%+v history=%+v", result, history)
			}
			var retries []string
			err = ReadJSON(filepath.Join(w.state, "retry.json"), &retries)
			if tc.goodSignal {
				if !os.IsNotExist(err) {
					t.Fatalf("unexpected retry state %v (%v)", retries, err)
				}
				if _, err := os.Stat(filepath.Join(signalDir, "apply-success.json")); err != nil {
					t.Fatalf("success signal missing: %v", err)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(retries, []string{"main"}) {
				t.Fatalf("retry not recorded: %v %v", retries, err)
			}
			if result.Message != "Containers updated, but Apply success signal could not be published" {
				t.Fatalf("unexpected failure message: %q", result.Message)
			}
			pending, err := w.Pending()
			if err != nil || len(pending) != 1 {
				t.Fatalf("retry not reflected as pending: %v %v", pending, err)
			}
		})
	}
}
