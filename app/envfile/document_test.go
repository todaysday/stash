//go:build unix

package envfile

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestDocumentEditPreservesRecords(t *testing.T) {
	source := "# heading\r\n\r\nexport A = 'old' # keep me\r\nB='one\ntwo'\r\nEMPTY=\r\n"
	doc, err := Parse([]byte(source))
	if err != nil {
		t.Fatal(err)
	}
	value := " # $FALLBACK = 'quote' \"quote\" \\ slash\nsecond line\t"
	edited, err := doc.Edit("A", value, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(edited), "# heading\r\n\r\nexport A = ") ||
		!strings.HasSuffix(string(edited), " # keep me\r\nB='one\ntwo'\r\nEMPTY=\r\n") {
		t.Fatalf("unrelated source changed: %q", edited)
	}
	updated, err := Parse(edited)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"A": value, "B": "one\ntwo", "EMPTY": ""}
	if !reflect.DeepEqual(updated.Values, want) {
		t.Fatalf("unexpected round trip: %v", updated.Values)
	}
	deleted, err := updated.Edit("A", "", true)
	if err != nil || !strings.Contains(string(deleted), "# keep me\r\n") || strings.Contains(string(deleted), "export A") {
		t.Fatalf("delete with comment: %q %v", deleted, err)
	}
}

func TestDocumentRejectsAmbiguousInputs(t *testing.T) {
	for _, s := range []string{"A=1\nA=2", "A='incomplete", "A\n", "A=${X}", "A='one' trailing", "A=\x00"} {
		if _, err := Parse([]byte(s)); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
}

func TestExampleFieldsIgnoresColonProseAndKeepsAssignments(t *testing.T) {
	path := filepath.Join(t.TempDir(), "example.env")
	data := "# Optional: own paths (delete line to use defaults)\n# CONFIG_PATH=/srv/config.json\nACTIVE: value\n"
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}

	fields := ExampleFields(path)
	if _, ok := fields["Optional"]; ok {
		t.Fatalf("prose parsed as field: %v", fields)
	}
	if fields["CONFIG_PATH"] == "" {
		t.Fatalf("commented example assignment missing: %v", fields)
	}
	if _, ok := fields["ACTIVE"]; !ok {
		t.Fatalf("active colon assignment missing: %v", fields)
	}
}

func TestWorkspaceConflictAndAtomicReplacement(t *testing.T) {
	dir := t.TempDir()
	lock := filepath.Join(dir, "lock")
	file := filepath.Join(dir, "ai.env")
	if err := os.WriteFile(lock, nil, 0600); err != nil {
		t.Fatal(err)
	}
	first := []byte("# start\nKEY='old'\n")
	if err := os.WriteFile(file, first, 0600); err != nil {
		t.Fatal(err)
	}
	w, err := NewWorkspace(Manifest{Lock: lock, Groups: []Group{{ID: "ai", File: file}}}, filepath.Join(dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Init(); err != nil {
		t.Fatal(err)
	}
	stale, err := ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := Lock(lock)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Save("ai", Digest(stale.Data), "KEY", "new", false); err == nil {
		t.Fatal("write proceeded while installation was locked")
	}
	unlock()
	if err := os.WriteFile(file, []byte("# manual\nKEY='changed'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := w.Save("ai", Digest(stale.Data), "KEY", "new", false); !errors.Is(err, ErrVersion) {
		t.Fatalf("expected conflict, got %v", err)
	}
	current, err := ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Save("ai", Digest(current.Data), "KEY", "new", false); err != nil {
		t.Fatal(err)
	}
	saved, err := ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Doc.Values["KEY"] != "new" || os.SameFile(saved.Info, current.Info) || saved.Info.Mode().Perm() != 0600 {
		t.Fatal("file was not atomically replaced with private permissions")
	}
	applied, err := w.Applied()
	if err != nil || string(applied["ai"]) != string(first) {
		t.Fatal("Save advanced the applied baseline")
	}
	backups, _ := filepath.Glob(filepath.Join(dir, "state", "backups", "ai", "*.env"))
	if len(backups) != 1 {
		t.Fatalf("expected one backup, got %v", backups)
	}
	if err := os.Symlink(file, filepath.Join(dir, "linked.env")); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFile(filepath.Join(dir, "linked.env")); err == nil {
		t.Fatal("read symlink as env")
	}
}

func TestApplyServicesRecreatesRunningTargetsAndRetriesFailedService(t *testing.T) {
	state := t.TempDir()
	var calls []string
	failed := true
	run := func(args ...string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		switch args[0] {
		case "ps":
			if args[len(args)-1] == "text" && (failed && len(calls) < 4 || !failed && len(calls) > 4) {
				return "container-id", nil
			}
		case "up":
			if failed {
				return "", errors.New("synthetic failure")
			}
		}
		return "", nil
	}
	targets := []string{"text", "pin"}
	result := applyServices(state, targets, run)
	if result.OK || !reflect.DeepEqual(result.Deferred, []string{"pin"}) ||
		!strings.HasSuffix(calls[3], " text") {
		t.Fatalf("unexpected failed apply: %+v %q", result, calls)
	}
	failed = false
	calls = nil
	result = applyServices(state, targets, run)
	if !result.OK || !reflect.DeepEqual(result.Applied, []string{"text"}) ||
		!strings.HasSuffix(calls[3], " text") {
		t.Fatalf("unexpected retry: %+v %q", result, calls)
	}
}
