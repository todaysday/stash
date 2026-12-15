package envfile

import (
	"bytes"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func TestManagedFileEdit(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	asset := Asset{Path: filepath.Join(dir, "config.json"), Format: "json"}
	edit := func(req AssetRequest) (AssetSnapshot, error) {
		return editAssetIn(root, asset, req, os.Getuid(), os.Getgid())
	}
	original := []byte(`{"first": true}`)
	if _, err := edit(AssetRequest{Save: true, Version: assetVersion(asset.Path, nil, false), Data: original}); err != nil {
		t.Fatal(err)
	}
	if snapshot, err := edit(AssetRequest{}); err != nil || snapshot.Text != string(original) {
		t.Fatalf("read saved JSON: %v", err)
	}
	if _, err := edit(AssetRequest{Save: true, Version: assetVersion(asset.Path, nil, false), Data: []byte("{}")}); err == nil {
		t.Fatal("stale create accepted")
	}
	if _, err := edit(AssetRequest{Save: true, Version: assetVersion(asset.Path, original, true), Data: []byte("{")}); err == nil {
		t.Fatal("invalid JSON accepted")
	}
	replacement := []byte(`{"second": true}`)
	if _, err := edit(AssetRequest{Save: true, Version: assetVersion(asset.Path, original, true), Data: replacement}); err != nil {
		t.Fatal(err)
	}
	if snapshot, err := edit(AssetRequest{}); err != nil || snapshot.Text != string(replacement) {
		t.Fatalf("read edited JSON: %v", err)
	}
	if err := os.Link(asset.Path, filepath.Join(dir, "hardlink")); err != nil {
		t.Fatal(err)
	}
	if _, err := edit(AssetRequest{}); err == nil {
		t.Fatal("hard-linked file was opened")
	}
	info, err := os.Stat(asset.Path)
	if err != nil || info.Mode().Perm() != 0640 {
		t.Fatalf("new file mode is not 0640: %v", err)
	}
	if err := os.Remove(asset.Path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/passwd", asset.Path); err != nil {
		t.Fatal(err)
	}
	if _, err := edit(AssetRequest{}); err == nil {
		t.Fatal("symlink was opened")
	}
}

func TestManagedPNG(t *testing.T) {
	var data bytes.Buffer
	asset := Asset{Format: "png"}
	if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	if err := validateAsset(asset, data.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := validateAsset(asset, data.Bytes()[:32]); err == nil {
		t.Fatal("truncated PNG accepted")
	}
}

func TestFileAssetFromValue(t *testing.T) {
	group := Group{FileRoot: "/etc/pinprofit/google", FilePrefix: "/app"}
	for _, tc := range []struct {
		value, path, format string
	}{
		{"/app/token.json", "/etc/pinprofit/google/token.json", "json"},
		{"/app/next/config.yaml", "/etc/pinprofit/google/next/config.yaml", "text"},
		{"./next/ref.png", "/etc/pinprofit/google/next/ref.png", "png"},
		{"settings.json", "/etc/pinprofit/google/settings.json", "json"},
		{"/etc/pinprofit/google/prompt.txt", "/etc/pinprofit/google/prompt.txt", "text"},
		{"./report.pdf", "/etc/pinprofit/google/report.pdf", "binary"},
		{"/app/../other.json", "", ""},
		{"../other.json", "", ""},
		{"/etc/pinprofit/google-other/tokens.json", "", ""},
		{"/etc/passwd", "", ""},
		{"https://example.test/settings.json", "", ""},
		{"openai/gpt-4o-mini", "", ""},
		{"example.com", "", ""},
	} {
		t.Run(tc.value, func(t *testing.T) {
			file, ok := group.FileAsset("ANY_FUTURE_VARIABLE", tc.value)
			if ok != (tc.path != "") || file.Path != tc.path || file.Format != tc.format {
				t.Fatalf("file = %+v, ok = %v", file, ok)
			}
		})
	}
}

func TestFileRevisionRejectsRetarget(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	same := []byte("{}")
	first := Asset{Path: filepath.Join(dir, "first.json"), Format: "json"}
	second := Asset{Path: filepath.Join(dir, "second.json"), Format: "json"}
	for _, file := range []Asset{first, second} {
		if err := os.WriteFile(file.Path, same, 0600); err != nil {
			t.Fatal(err)
		}
	}
	req := AssetRequest{Save: true, Version: assetVersion(first.Path, same, true), Data: []byte(`{"new":true}`)}
	if _, err := editAssetIn(root, second, req, os.Getuid(), os.Getgid()); err == nil {
		t.Fatal("old form accepted after variable switched target")
	}
}
