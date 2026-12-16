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

func TestGoogleAssets(t *testing.T) {
	dir := t.TempDir()
	group := Group{FileRoot: dir, FilePrefix: "/app"}
	for _, value := range []string{"token.json", "./token.json", "/app/token.json", filepath.Join(dir, "token.json")} {
		asset, ok := group.GoogleAsset("GOOGLE_OAUTH_TOKEN_PATH", value)
		if !ok || asset.Path != filepath.Join(dir, "token.json") {
			t.Fatalf("%q: %+v, %v", value, asset, ok)
		}
	}
	for _, value := range []string{"../token.json", "/app/../token.json", "token.txt", "x $(id).json", "a\n.json", "https://x/a.json"} {
		if _, ok := group.GoogleAsset("GOOGLE_SA_FILE", value); ok {
			t.Fatalf("unsafe path accepted: %q", value)
		}
	}
	if _, ok := group.GoogleAsset("OTHER", "token.json"); ok {
		t.Fatal("unknown key accepted")
	}
	if _, err := group.googleAssets(map[string]string{"GOOGLE_SA_FILE": "/app/token.json", "GOOGLE_OAUTH_TOKEN_PATH": "token.json"}); err == nil {
		t.Fatal("same credential path accepted")
	}
}

func TestGoogleComposeInputs(t *testing.T) {
	dir := t.TempDir()
	group := Group{FileRoot: dir, FilePrefix: "/app"}
	var checked []string
	validate := func(asset Asset) error { checked = append(checked, asset.Path); return nil }
	values := map[string]string{"GOOGLE_SA_FILE": "/app/custom-sa.json", "GOOGLE_OAUTH_TOKEN_PATH": "nested/oauth.json"}
	env, err := googleComposeInputs(group, values, validate)
	if err != nil || len(checked) != 2 || len(env) != 2 ||
		env[0] != "PINPROFIT_GOOGLE_SA_FILE="+filepath.Join(dir, "custom-sa.json") ||
		env[1] != "PINPROFIT_GOOGLE_OAUTH_FILE="+filepath.Join(dir, "nested/oauth.json") {
		t.Fatalf("env=%v checked=%v err=%v", env, checked, err)
	}
	env, err = googleComposeInputs(group, nil, validate)
	if err != nil || env[0] != "PINPROFIT_GOOGLE_SA_FILE="+filepath.Join(dir, "service_account.json") ||
		env[1] != "PINPROFIT_GOOGLE_OAUTH_FILE="+filepath.Join(dir, "token.json") {
		t.Fatalf("missing credentials: env=%v err=%v", env, err)
	}
	if _, err := googleComposeInputs(group, map[string]string{"GOOGLE_SA_FILE": "../outside.json"}, validate); err == nil {
		t.Fatal("invalid path accepted")
	}
	if _, err := googleComposeInputs(group, map[string]string{"GOOGLE_SA_FILE": "token.json"}, validate); err == nil {
		t.Fatal("path colliding with default accepted")
	}
}
