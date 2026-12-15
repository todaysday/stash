package envfile

import (
	"os"
	"path/filepath"
	"testing"
)

func TestProfileIDsAndFields(t *testing.T) {
	for _, id := range []string{"1fitness", "fitness-en", "en_test"} {
		if !profileID.MatchString(id) {
			t.Fatalf("valid ID rejected: %s", id)
		}
	}
	for _, id := range []string{"", "../escape", ".hidden", "UPPER", "a/b"} {
		if profileID.MatchString(id) {
			t.Fatalf("invalid ID accepted: %s", id)
		}
	}
	for key, path := range profileFiles {
		asset := profileAsset("/profiles", "a", key)
		if asset.Path != filepath.Join("/profiles", "a", path) || !filepath.IsLocal(path) {
			t.Fatalf("invalid field: %s", key)
		}
	}
}

func TestProfileFileConflictAndValidation(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	asset := profileAsset(dir, "one", "config")
	asset.Path = filepath.Join(dir, "config.json")
	missing := assetVersion(asset.Path, nil, false)
	if _, err = editAssetIn(root, asset, AssetRequest{Save: true, Version: missing, Data: []byte("{")}, os.Getuid(), os.Getgid()); err == nil {
		t.Fatal("invalid JSON accepted")
	}
	data := []byte(`{"language":"en"}`)
	if _, err = editAssetIn(root, asset, AssetRequest{Save: true, Version: missing, Data: data}, os.Getuid(), os.Getgid()); err != nil {
		t.Fatal(err)
	}
	if _, err = editAssetIn(root, asset, AssetRequest{Save: true, Version: missing, Data: []byte(`{}`)}, os.Getuid(), os.Getgid()); err == nil {
		t.Fatal("stale version accepted")
	}
	if got, err := os.ReadFile(asset.Path); err != nil || string(got) != string(data) {
		t.Fatalf("content changed after conflict: %s, %v", got, err)
	}
}

func TestNewProfileDirectoriesAndAssetOperations(t *testing.T) {
	dir := t.TempDir()
	info, err := os.Lstat(dir)
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := createProfile(root, "new-profile", os.Getuid(), os.Getgid()); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"config", "text-config", "pin-prompt", "uniq-profile"} {
		asset := profileAsset(dir, "new-profile", field)
		snap, err := editAssetScope(dir, info, asset, AssetRequest{})
		if err != nil || snap.Exists {
			t.Fatalf("read %s: %+v %v", field, snap, err)
		}
		data := []byte(`{}`)
		if field == "pin-prompt" {
			data = []byte("prompt")
		}
		if _, err = editAssetScope(dir, info, asset, AssetRequest{Save: true, Version: snap.Version, Data: data}); err != nil {
			t.Fatalf("save %s: %v", field, err)
		}
		if _, err = editAssetScope(dir, info, asset, AssetRequest{Save: true, Version: snap.Version, Data: data}); err == nil {
			t.Fatalf("stale save accepted: %s", field)
		}
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "escape")); err != nil {
		t.Fatal(err)
	}
	if _, err := editAssetScope(dir, info, profileAsset(dir, "escape", "config"), AssetRequest{}); err == nil {
		t.Fatal("symlink accepted")
	}
}

func TestProfileListingValidatesStoredSnapshot(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	asset := Asset{Path: filepath.Join(dir, "config.json"), Format: "json"}
	for _, tc := range []struct {
		content string
		valid   bool
	}{{`{}`, true}, {`{`, false}} {
		if err := os.WriteFile(asset.Path, []byte(tc.content), 0600); err != nil {
			t.Fatal(err)
		}
		snap, err := editAssetIn(root, asset, AssetRequest{validateCurrent: true}, os.Getuid(), os.Getgid())
		if (err == nil) != tc.valid || !snap.Exists {
			t.Fatalf("content %q: snapshot %+v, error %v", tc.content, snap, err)
		}
	}
}
