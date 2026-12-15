//go:build unix

package envfile

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestPendingFilesPersistAndClearOnlyAppliedGeneration(t *testing.T) {
	dir := t.TempDir()
	lock, file := filepath.Join(dir, "lock"), filepath.Join(dir, "group.env")
	if err := os.WriteFile(lock, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("A=one\n"), 0600); err != nil {
		t.Fatal(err)
	}
	manifest := Manifest{Lock: lock, Groups: []Group{{ID: "files", File: file, Services: []string{"worker"}, RecreateOnFileChange: true}}}
	w, err := NewWorkspace(manifest, filepath.Join(dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Init(); err != nil {
		t.Fatal(err)
	}
	if err := w.markPendingFile("files"); err != nil {
		t.Fatal(err)
	}
	pending, err := w.Pending()
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending: %v %v", pending, err)
	}
	req, _, versions, err := w.prepareApply(false, pending)
	if err != nil || len(req.Groups) != 1 || req.Groups[0] != "files" {
		t.Fatalf("prepare: %+v %v", req, err)
	}
	if err := w.markPendingFile("files"); err != nil {
		t.Fatal(err)
	}
	if err := w.clearPendingFiles(versions); err != nil {
		t.Fatal(err)
	}
	restarted, err := NewWorkspace(manifest, filepath.Join(dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	newer, err := restarted.Pending()
	if err != nil || newer["files"] == "" || newer["files"] == pending["files"] {
		t.Fatalf("new generation lost: %v %v", newer, err)
	}
	if _, _, _, err := restarted.prepareApply(false, pending); !errors.Is(err, ErrVersion) {
		t.Fatalf("stale confirmation accepted: %v", err)
	}
	_, _, versions, err = restarted.prepareApply(false, newer)
	if err != nil {
		t.Fatal(err)
	}
	if err := restarted.clearPendingFiles(versions); err != nil {
		t.Fatal(err)
	}
	// retry.json remains until the entire apply succeeds.
	if err := os.Remove(filepath.Join(dir, "state", "retry.json")); err != nil {
		t.Fatal(err)
	}
	clean, err := restarted.Pending()
	if err != nil || len(clean) != 0 {
		t.Fatalf("pending after success: %v %v", clean, err)
	}
}

func TestPendingFileOptInAndRollback(t *testing.T) {
	dir := t.TempDir()
	lock, file := filepath.Join(dir, "lock"), filepath.Join(dir, "group.env")
	if err := os.WriteFile(lock, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("A=one\n"), 0600); err != nil {
		t.Fatal(err)
	}
	w, err := NewWorkspace(Manifest{Lock: lock, Groups: []Group{{ID: "live", File: file}}}, filepath.Join(dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Init(); err != nil {
		t.Fatal(err)
	}
	if err := w.markPendingFile("live"); err != nil {
		t.Fatal(err)
	}
	pending, err := w.Pending()
	if err != nil || len(pending) != 0 {
		t.Fatalf("default should not recreate: %v %v", pending, err)
	}
	w.Groups[0].RecreateOnFileChange = true
	if err := w.markPendingFile("live"); err != nil {
		t.Fatal(err)
	}
	pending, err = w.Pending()
	if err != nil {
		t.Fatal(err)
	}
	req, _, _, err := w.prepareApply(true, pending)
	if err != nil || len(req.Groups) != 1 {
		t.Fatalf("rollback must apply file group: %+v %v", req, err)
	}
}

func TestAssetSaveReportsAttemptOnlyWhenChanged(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "asset.json")
	if err := os.WriteFile(name, []byte(`{"ok":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	asset := Asset{Path: name, Format: "json"}
	original := assetVersion(name, []byte(`{"ok":true}`), true)
	for _, tc := range []struct {
		name, version, data string
		wantErr, attempted  bool
	}{
		{"unchanged", original, `{"ok":true}`, false, false},
		{"stale", "stale", `{"ok":false}`, true, false},
		{"invalid", original, `invalid`, true, false},
		{"changed", original, `{"ok":false}`, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempted := false
			_, err := editAssetIn(root, asset, AssetRequest{Save: true, Version: tc.version, Data: []byte(tc.data), attempted: &attempted}, os.Getuid(), os.Getgid())
			if (err != nil) != tc.wantErr || attempted != tc.attempted {
				t.Fatalf("err=%v attempted=%v", err, attempted)
			}
		})
	}
}

func TestRestorePendingFileKeepsPreviousChange(t *testing.T) {
	dir := t.TempDir()
	lock := filepath.Join(dir, "lock")
	if err := os.WriteFile(lock, nil, 0600); err != nil {
		t.Fatal(err)
	}
	w, err := NewWorkspace(Manifest{Lock: lock, Groups: []Group{{ID: "files", RecreateOnFileChange: true}}}, filepath.Join(dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	if err := w.markPendingFile("files"); err != nil {
		t.Fatal(err)
	}
	previous, err := w.pendingFiles()
	if err != nil {
		t.Fatal(err)
	}
	if err := w.markPendingFile("files"); err != nil {
		t.Fatal(err)
	}
	if err := w.restorePendingFile("files", previous); err != nil {
		t.Fatal(err)
	}
	after, err := w.pendingFiles()
	if err != nil || after["files"] != previous["files"] {
		t.Fatalf("previous pending lost: %v %v", after, err)
	}
}

func TestMixedEnvAndFileChangesShareApply(t *testing.T) {
	dir := t.TempDir()
	lock, first, second := filepath.Join(dir, "lock"), filepath.Join(dir, "one.env"), filepath.Join(dir, "two.env")
	for path, data := range map[string]string{lock: "", first: "A=old\n", second: "B=same\n"} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	w, err := NewWorkspace(Manifest{Lock: lock, Groups: []Group{{ID: "env", File: first}, {ID: "asset", File: second, RecreateOnFileChange: true}}}, filepath.Join(dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Init(); err != nil {
		t.Fatal(err)
	}
	if err := w.Save("env", Digest([]byte("A=old\n")), "A", "new", false); err != nil {
		t.Fatal(err)
	}
	if err := w.markPendingFile("asset"); err != nil {
		t.Fatal(err)
	}
	pending, err := w.Pending()
	if err != nil || len(pending) != 2 {
		t.Fatalf("mixed pending: %v %v", pending, err)
	}
	req, snapshots, versions, err := w.prepareApply(false, pending)
	if err != nil || len(req.Groups) != 2 || len(snapshots) != 2 || versions["asset"] == "" {
		t.Fatalf("mixed apply: %+v %v", req, err)
	}
}
