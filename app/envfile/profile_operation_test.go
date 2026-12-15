package envfile

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
)

func operationTestFiles(t *testing.T) map[string]string {
	t.Helper()
	files := make(map[string]string, len(profileFiles))
	for _, path := range profileFiles {
		data := []byte("test")
		switch {
		case path == "config.json":
			data = []byte(`{"content_sheet_id":"sheet-a","pin_drive_folder_id":"pins-a","uniq_drive_folder_id":"variants-a"}`)
		case path == "text_generator/config.json", path == "text_generator/niche_profile.json", path == "uniqualizer/profile.json":
			data = []byte(`{}`)
		case path == "pin_generator/refs/ref1.png" || path == "pin_generator/refs/ref2.png" || path == "pin_generator/refs/ref3.png":
			var buf bytes.Buffer
			if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
				t.Fatal(err)
			}
			data = buf.Bytes()
		}
		files[path] = base64.StdEncoding.EncodeToString(data)
	}
	return files
}

func TestOperationFilesUsesCanonicalSortedDigest(t *testing.T) {
	encoded := operationTestFiles(t)
	paths, data, digest, err := operationFiles(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if !sort.StringsAreSorted(paths) {
		t.Fatalf("paths not sorted: %v", paths)
	}
	want := sha256ForOperationTest(t, paths, data)
	if digest != want {
		t.Fatalf("digest mismatch: got %s want %s", digest, want)
	}
	encoded["config.json"] = base64.StdEncoding.EncodeToString([]byte(`{"content_sheet_id":"bad id","pin_drive_folder_id":"pins-a","uniq_drive_folder_id":"variants-a"}`))
	if _, _, _, err := operationFiles(encoded); err == nil {
		t.Fatal("invalid resource ID accepted")
	}
}

func sha256ForOperationTest(t *testing.T, paths []string, data map[string][]byte) string {
	t.Helper()
	var canonical bytes.Buffer
	for _, name := range paths {
		var n4 [4]byte
		binary.BigEndian.PutUint32(n4[:], uint32(len([]byte(name))))
		canonical.Write(n4[:])
		canonical.WriteString(name)
		var n8 [8]byte
		binary.BigEndian.PutUint64(n8[:], uint64(len(data[name])))
		canonical.Write(n8[:])
		canonical.Write(data[name])
	}
	return operationDigestTest(canonical.Bytes())
}

func operationDigestTest(data []byte) string {
	// Share no encoding logic with operationFiles beyond the specified SHA-256 primitive.
	return Digest(data)
}

func invokeOperation(t *testing.T, lock, root string, req profileOperationRequest) profileOperationResponse {
	t.Helper()
	result, err := profileOperationTransaction(lock, root, req, os.Getuid())
	if err != nil {
		t.Fatal(err)
	}
	var response profileOperationResponse
	if err := json.Unmarshal(result, &response); err != nil {
		t.Fatal(err)
	}
	return response
}

func TestProfileOperationIdempotenceReceiptAndRecheck(t *testing.T) {
	root := t.TempDir()
	lock := filepath.Join(t.TempDir(), "manifest.lock")
	if err := os.WriteFile(lock, nil, 0600); err != nil {
		t.Fatal(err)
	}
	files := operationTestFiles(t)
	_, decoded, digest, err := operationFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	_ = decoded
	reserve := profileOperationRequest{Action: "reserve", ID: "fitness-en", OperationID: "op-1"}
	if got := invokeOperation(t, lock, root, reserve); !got.OK {
		t.Fatalf("reserve: %+v", got)
	}
	wrong := reserve
	wrong.Action = "create"
	wrong.OperationID = "op-2"
	wrong.Digest = digest
	wrong.Files = files
	if got := invokeOperation(t, lock, root, wrong); got.OK {
		t.Fatalf("wrong operation created profile: %+v", got)
	}
	create := reserve
	create.Action = "create"
	create.Digest = digest
	create.Files = files
	if got := invokeOperation(t, lock, root, create); !got.OK || got.Digest != digest {
		t.Fatalf("create: %+v", got)
	}
	if got := invokeOperation(t, lock, root, create); !got.OK || got.Message != "profile already published" {
		t.Fatalf("retry not idempotent: %+v", got)
	}
	receipt := reserve
	receipt.Action = "receipt"
	if got := invokeOperation(t, lock, root, receipt); !got.OK || got.Digest != digest {
		t.Fatalf("receipt: %+v", got)
	}
	if err := os.WriteFile(filepath.Join(root, "fitness-en", "config.json"), []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	if got := invokeOperation(t, lock, root, receipt); got.OK {
		t.Fatalf("tampered profile passed receipt: %+v", got)
	}
}

func TestProfileOperationNoOverwriteAndLostResponseRecovery(t *testing.T) {
	t.Run("existing profile", func(t *testing.T) {
		root := t.TempDir()
		lock := filepath.Join(t.TempDir(), "manifest.lock")
		_ = os.WriteFile(lock, nil, 0600)
		if err := os.Mkdir(filepath.Join(root, "occupied"), 0700); err != nil {
			t.Fatal(err)
		}
		got := invokeOperation(t, lock, root, profileOperationRequest{Action: "reserve", ID: "occupied", OperationID: "op"})
		if got.OK {
			t.Fatalf("reserved existing ID: %+v", got)
		}
	})
	t.Run("published before reservation receipt", func(t *testing.T) {
		root := t.TempDir()
		lock := filepath.Join(t.TempDir(), "manifest.lock")
		_ = os.WriteFile(lock, nil, 0600)
		files := operationTestFiles(t)
		paths, data, digest, err := operationFiles(files)
		if err != nil {
			t.Fatal(err)
		}
		op := "lost-response"
		reserve := profileOperationRequest{Action: "reserve", ID: "recovered", OperationID: op}
		if got := invokeOperation(t, lock, root, reserve); !got.OK {
			t.Fatalf("reserve: %+v", got)
		}
		profile := filepath.Join(root, "recovered")
		for _, dir := range []string{"text_generator", "pin_generator/refs", "uniqualizer"} {
			if err := os.MkdirAll(filepath.Join(profile, dir), 0700); err != nil {
				t.Fatal(err)
			}
		}
		for _, name := range paths {
			if err := os.WriteFile(filepath.Join(profile, name), data[name], 0600); err != nil {
				t.Fatal(err)
			}
		}
		marker, _ := json.Marshal(map[string]string{"operation_id": op, "id": "recovered", "digest": digest})
		if err := os.WriteFile(filepath.Join(profile, ".stash-operation.json"), marker, 0600); err != nil {
			t.Fatal(err)
		}
		receipt := reserve
		receipt.Action = "receipt"
		if got := invokeOperation(t, lock, root, receipt); !got.OK || got.Digest != digest {
			t.Fatalf("recovered receipt: %+v", got)
		}
		// Recovered receipt binds reservation to operation and content; foreign release stays rejected.
		wrong := reserve
		wrong.Action = "release"
		wrong.OperationID = "foreign"
		if got := invokeOperation(t, lock, root, wrong); got.OK {
			t.Fatalf("foreign release succeeded: %+v", got)
		}
	})
}

func TestProfileOperationReservationRacesManualCreate(t *testing.T) {
	for i := 0; i < 20; i++ {
		root := t.TempDir()
		lock := filepath.Join(t.TempDir(), "manifest.lock")
		if err := os.WriteFile(lock, nil, 0600); err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		var reserveOK, manualOK bool
		go func() {
			defer wg.Done()
			<-start
			response := invokeOperation(t, lock, root, profileOperationRequest{Action: "reserve", ID: "same-id", OperationID: "race-op"})
			reserveOK = response.OK
		}()
		go func() {
			defer wg.Done()
			<-start
			unlock, err := Lock(lock)
			if err != nil {
				return
			}
			defer unlock()
			profileRoot, err := os.OpenRoot(root)
			if err != nil {
				return
			}
			defer profileRoot.Close()
			manualOK = createProfileIfUnreserved(profileRoot, "same-id", os.Getuid(), os.Getgid()) == nil
		}()
		close(start)
		wg.Wait()
		if reserveOK == manualOK {
			t.Fatalf("race must have exactly one winner (reserve=%v manual=%v)", reserveOK, manualOK)
		}
	}
}

func TestProfilePublicationNeverReplacesExistingDirectory(t *testing.T) {
	rootPath := t.TempDir()
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.Mkdir("stage", 0700); err != nil {
		t.Fatal(err)
	}
	if err := root.Mkdir("existing", 0700); err != nil {
		t.Fatal(err)
	}
	if err := renameProfileNoReplace(root, "stage", "existing"); err == nil {
		t.Fatal("replaced existing empty directory")
	}
	if _, err := root.Stat("stage"); err != nil {
		t.Fatalf("stage missing: %v", err)
	}
	if _, err := root.Stat("existing"); err != nil {
		t.Fatalf("existing directory missing: %v", err)
	}
}

func TestLongProfileIDAndUnsafeRelease(t *testing.T) {
	root := t.TempDir()
	lock := filepath.Join(t.TempDir(), "manifest.lock")
	if err := os.WriteFile(lock, nil, 0600); err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("a", 255)
	req := profileOperationRequest{Action: "reserve", ID: id, OperationID: strings.Repeat("b", 128)}
	if got := invokeOperation(t, lock, root, req); !got.OK {
		t.Fatalf("reserve: %+v", got)
	}
	if err := os.Mkdir(filepath.Join(root, id), 0700); err != nil {
		t.Fatal(err)
	}
	req.Action = "release"
	if got := invokeOperation(t, lock, root, req); got.OK {
		t.Fatalf("released reservation with existing profile: %+v", got)
	}
	req.Action = "reserve"
	req.OperationID = "other"
	if got := invokeOperation(t, lock, root, req); got.OK {
		t.Fatalf("reserved ID held by another operation: %+v", got)
	}
}

func TestRestoreCompleteFileSetAndConflict(t *testing.T) {
	root := t.TempDir()
	lock := filepath.Join(t.TempDir(), "lock")
	_ = os.WriteFile(lock, nil, 0600)
	files := operationTestFiles(t)
	files["nested/more/data.bin"] = base64.StdEncoding.EncodeToString([]byte("extra"))
	_, _, digest, err := checkedOperationFiles(files, true)
	if err != nil {
		t.Fatal(err)
	}
	req := profileOperationRequest{Action: "restore_reserve", ID: "restored", OperationID: "restore-1"}
	if got := invokeOperation(t, lock, root, req); !got.OK {
		t.Fatal(got)
	}
	if got := invokeOperation(t, lock, root, req); !got.OK {
		t.Fatal(got)
	}
	req.Action = "restore"
	req.Files = files
	req.Digest = digest
	if got := invokeOperation(t, lock, root, req); !got.OK {
		t.Fatal(got)
	}
	if got := invokeOperation(t, lock, root, req); !got.OK {
		t.Fatal(got)
	}
	if b, err := os.ReadFile(filepath.Join(root, "restored/nested/more/data.bin")); err != nil || string(b) != "extra" {
		t.Fatalf("extra: %q %v", b, err)
	}
	req.Action = "receipt"
	if got := invokeOperation(t, lock, root, req); !got.OK {
		t.Fatal(got)
	}
	if err := os.WriteFile(filepath.Join(root, "restored/nested/more/data.bin"), []byte("changed"), 0640); err != nil {
		t.Fatal(err)
	}
	if got := invokeOperation(t, lock, root, req); got.OK {
		t.Fatal("tampered extra accepted")
	}
	if err := os.RemoveAll(filepath.Join(root, "restored")); err != nil {
		t.Fatal(err)
	}
	req = profileOperationRequest{Action: "restore_reserve", ID: "restored", OperationID: "restore-2"}
	if got := invokeOperation(t, lock, root, req); !got.OK {
		t.Fatalf("prior published reservation: %+v", got)
	}
	req.Action = "restore"
	req.Files = files
	req.Digest = digest
	if got := invokeOperation(t, lock, root, req); !got.OK {
		t.Fatal(got)
	}
	if err := os.WriteFile(filepath.Join(root, "restored/foreign"), []byte("x"), 0640); err != nil {
		t.Fatal(err)
	}
	req.Action = "receipt"
	if got := invokeOperation(t, lock, root, req); got.OK {
		t.Fatal("unbound extra accepted")
	}
}

func TestRestoreRejectsUnsafeFilesAndCreationRemainsStrict(t *testing.T) {
	for _, name := range []string{"../escape", "nested/../x", "/abs", "nested/session/x", "nested/.stash-operation.json", "a/file.tmp", "x\\y", "a/b/c/d/e/f/g/h/i"} {
		files := operationTestFiles(t)
		files[name] = base64.StdEncoding.EncodeToString([]byte("x"))
		if _, _, _, err := checkedOperationFiles(files, true); err == nil {
			t.Fatalf("accepted %q", name)
		}
	}
	files := operationTestFiles(t)
	files["nested/extra"] = base64.StdEncoding.EncodeToString([]byte("x"))
	if _, _, _, err := operationFiles(files); err == nil {
		t.Fatal("creation accepted extra")
	}
	for i := 0; i < 257; i++ {
		files[fmt.Sprintf("f%d", i)] = ""
	}
	if _, _, _, err := checkedOperationFiles(files, true); err == nil {
		t.Fatal("accepted too many files")
	}
}

func TestRestoreRequestBoundFitsTransport(t *testing.T) {
	// Worst-case JSON escaping for UTF-8 paths is bounded at six bytes per input byte.
	const maxFiles, maxPath, maxData = 256, 1024, 30 << 20
	const maxWire = ((maxData+2)/3)*4 + maxFiles*(maxPath*6+32) + 4096
	if maxWire >= 42<<20 {
		t.Fatalf("request bound %d exceeds helper limit", maxWire)
	}
}

func TestCreateReceiptIgnoresAddedFiles(t *testing.T) {
	root := t.TempDir()
	lock := filepath.Join(t.TempDir(), "lock")
	if err := os.WriteFile(lock, nil, 0600); err != nil {
		t.Fatal(err)
	}
	files := operationTestFiles(t)
	_, _, digest, err := operationFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	req := profileOperationRequest{Action: "reserve", ID: "created", OperationID: "create-1"}
	if got := invokeOperation(t, lock, root, req); !got.OK {
		t.Fatal(got)
	}
	req.Action, req.Files, req.Digest = "create", files, digest
	if got := invokeOperation(t, lock, root, req); !got.OK {
		t.Fatal(got)
	}
	if err := os.WriteFile(filepath.Join(root, "created", "extra.txt"), []byte("extra"), 0640); err != nil {
		t.Fatal(err)
	}
	req.Action = "receipt"
	if got := invokeOperation(t, lock, root, req); !got.OK || got.Digest != digest {
		t.Fatalf("receipt: %+v", got)
	}
}

func TestReceiptMissingOnlyForOwnedAbsentProfile(t *testing.T) {
	root := t.TempDir()
	lock := filepath.Join(t.TempDir(), "lock")
	if err := os.WriteFile(lock, nil, 0600); err != nil {
		t.Fatal(err)
	}
	req := profileOperationRequest{Action: "restore_reserve", ID: "recover", OperationID: "op"}
	if got := invokeOperation(t, lock, root, req); !got.OK {
		t.Fatal(got)
	}
	req.Action = "receipt"
	if got := invokeOperation(t, lock, root, req); got.Message != "no matching profile receipt" {
		t.Fatal(got)
	}
	if err := os.Mkdir(filepath.Join(root, "recover"), 0700); err != nil {
		t.Fatal(err)
	}
	if got := invokeOperation(t, lock, root, req); got.Message == "no matching profile receipt" || got.OK {
		t.Fatal(got)
	}
	req.OperationID = "other"
	if got := invokeOperation(t, lock, root, req); got.Message == "no matching profile receipt" || got.OK {
		t.Fatal(got)
	}
}
