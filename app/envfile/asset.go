package envfile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

const ImageLimit = 8 << 20

var googlePathPattern = regexp.MustCompile(`^[A-Za-z0-9_./-]+$`)

// Asset is a file reference resolved from the group's current dotenv value.
type Asset struct {
	Key    string
	Path   string
	Format string
}

// GoogleAsset resolves only the two Google credential files under the configured root.
func (g Group) GoogleAsset(key, value string) (Asset, bool) {
	if (key != "GOOGLE_SA_FILE" && key != "GOOGLE_OAUTH_TOKEN_PATH") ||
		g.FilePrefix != "/app/google" || !googlePathPattern.MatchString(value) {
		return Asset{}, false
	}
	asset, ok := g.FileAsset(key, value)
	if !ok || asset.Format != "json" {
		return Asset{}, false
	}
	return asset, true
}

func (g Group) googleAssets(values map[string]string) (map[string]Asset, error) {
	assets := make(map[string]Asset)
	for _, key := range []string{"GOOGLE_SA_FILE", "GOOGLE_OAUTH_TOKEN_PATH"} {
		value := values[key]
		if value == "" {
			continue
		}
		asset, ok := g.GoogleAsset(key, value)
		if !ok {
			return nil, errors.New("Invalid Google credential path")
		}
		assets[key] = asset
	}
	if sa, ok := assets["GOOGLE_SA_FILE"]; ok && sa.Path == assets["GOOGLE_OAUTH_TOKEN_PATH"].Path {
		return nil, errors.New("Google credential paths must be distinct")
	}
	return assets, nil
}

func (g Group) FileAsset(key, value string) (Asset, bool) {
	if g.FileRoot == "" || !keyPattern.MatchString(key) || value == "" || strings.Contains(value, "://") {
		return Asset{}, false
	}
	path := value
	if filepath.IsAbs(value) {
		if !absolute(value) {
			return Asset{}, false
		}
		if relative, ok := strings.CutPrefix(value, g.FilePrefix+"/"); g.FilePrefix != "" && ok {
			path = filepath.Join(g.FileRoot, relative)
		}
	} else {
		relative := strings.TrimPrefix(value, "./")
		if relative != filepath.Clean(relative) || !filepath.IsLocal(relative) {
			return Asset{}, false
		}
		path = filepath.Join(g.FileRoot, relative)
	}
	if !strings.HasPrefix(path, g.FileRoot+"/") {
		return Asset{}, false
	}

	format := "text"
	switch strings.ToLower(filepath.Ext(path)) {
	case ".json":
		format = "json"
	case ".png":
		format = "png"
	case ".txt", ".md", ".csv", ".tsv", ".xml", ".yaml", ".yml", ".toml", ".ini", ".conf", ".jsonl":
	default:
		if !filepath.IsAbs(value) && !strings.HasPrefix(value, "./") {
			return Asset{}, false
		}
		format = "binary"
	}
	return Asset{Key: key, Path: path, Format: format}, true
}

func (a Asset) Upload() bool { return a.Format == "png" || a.Format == "binary" }

func (a Asset) Limit() int64 {
	if a.Upload() {
		return ImageLimit
	}
	return maxFile
}

type AssetRequest struct {
	validateCurrent bool
	attempted       *bool
	Group           string `json:"group"`
	Key             string `json:"key"`
	Save            bool   `json:"save,omitempty"`
	Version         string `json:"version,omitempty"`
	Data            []byte `json:"data,omitempty"`
}

type AssetSnapshot struct {
	Version string `json:"version"`
	Text    string `json:"text,omitempty"`
	Size    int    `json:"size"`
	Exists  bool   `json:"exists"`
}

func (w *Workspace) ManagedFile(ctx context.Context, req AssetRequest) ApplyResult {
	var previous map[string]string
	if req.Save {
		w.mu.Lock()
		defer w.mu.Unlock()
		unlock, err := Lock(filepath.Join(w.state, "operations.lock"))
		if err != nil {
			return ApplyResult{Message: "Installation is busy"}
		}
		defer unlock()
		previous, err = w.pendingFiles()
		if err != nil {
			return ApplyResult{Message: "Cannot read pending file status"}
		}
		if err := w.markPendingFile(req.Group); err != nil {
			return ApplyResult{Message: "Cannot record pending file change"}
		}
	}
	result := callHelper(ctx, helperRequest{Asset: &req})
	if req.Save && result.FileChecked && !result.FileWriteAttempted {
		if err := w.restorePendingFile(req.Group, previous); err != nil {
			return ApplyResult{Message: "Cannot restore pending file status"}
		}
	}
	if req.Save && !result.OK && (!result.FileChecked || result.FileWriteAttempted) {
		if group, ok := w.Group(req.Group); ok && group.RecreateOnFileChange {
			result.Message += "; file changes may remain pending"
		}
	}
	if req.Save && result.OK {
		_ = w.record(Status{Message: "File saved", Group: req.Group, Key: req.Key})
	}
	return result
}

func handleAsset(manifest Manifest, caller int, req AssetRequest) ApplyResult {
	group, ok := manifest.Group(req.Group)
	if !ok || trustedPath(filepath.Dir(filepath.Dir(group.File))) != nil {
		return ApplyResult{Message: "Unknown file variable"}
	}
	parent, err := os.Lstat(filepath.Dir(group.File))
	if err != nil || !parent.IsDir() || !ownedBy(parent, caller) || parent.Mode().Perm()&0022 != 0 {
		return ApplyResult{Message: "Cannot verify file variable"}
	}
	env, err := ReadFile(group.File)
	if err != nil || !ownedBy(env.Info, caller) {
		return ApplyResult{Message: "Cannot verify file variable"}
	}
	asset, ok := group.FileAsset(req.Key, env.Doc.Values[req.Key])
	if group.FilePrefix == "/app/google" && (req.Key == "GOOGLE_SA_FILE" || req.Key == "GOOGLE_OAUTH_TOKEN_PATH") {
		assets, err := group.googleAssets(env.Doc.Values)
		if err != nil {
			return ApplyResult{Message: err.Error()}
		}
		asset, ok = assets[req.Key]
	}
	if !ok {
		return ApplyResult{Message: "Variable does not point to a supported file in this group"}
	}
	snapshot, err := editAsset(group.FileRoot, asset, req)
	if err != nil {
		return ApplyResult{Message: err.Error()}
	}
	return ApplyResult{OK: true, Asset: &snapshot}
}

func editAsset(scopePath string, asset Asset, req AssetRequest) (AssetSnapshot, error) {
	directoryError := errors.New("Managed file directory is unavailable or unsafe")
	scopeInfo, err := os.Lstat(scopePath)
	if err != nil || !scopeInfo.IsDir() || scopeInfo.Mode().Perm()&0022 != 0 ||
		isGoogleCredential(asset) && scopeInfo.Mode().Perm()&0007 != 0 ||
		trustedPath(filepath.Dir(scopePath)) != nil {
		return AssetSnapshot{}, directoryError
	}
	return editAssetScope(scopePath, scopeInfo, asset, req)
}

func editAssetScope(scopePath string, scopeInfo os.FileInfo, asset Asset, req AssetRequest) (AssetSnapshot, error) {
	directoryError := errors.New("Managed file directory is unavailable or unsafe")
	uid, gid, ok := fileIDs(scopeInfo)
	if !ok {
		return AssetSnapshot{}, directoryError
	}
	scope, err := os.OpenRoot(scopePath)
	if err != nil {
		return AssetSnapshot{}, directoryError
	}
	defer scope.Close()
	opened, err := scope.Stat(".")
	if err != nil || !os.SameFile(scopeInfo, opened) {
		return AssetSnapshot{}, directoryError
	}

	parent, err := filepath.Rel(scopePath, filepath.Dir(asset.Path))
	if err != nil || !filepath.IsLocal(parent) {
		return AssetSnapshot{}, directoryError
	}
	info := scopeInfo
	for part := parent; part != "."; part = filepath.Dir(part) {
		dir, err := scope.Lstat(part)
		if err != nil || !dir.IsDir() || dir.Mode().Perm()&0022 != 0 ||
			(!ownedBy(dir, 0) && !ownedBy(dir, uid)) ||
			isGoogleCredential(asset) && (dir.Mode().Perm()&0007 != 0 || !sameGroup(dir, gid)) {
			return AssetSnapshot{}, directoryError
		}
		if part == parent {
			info = dir
		}
	}
	root, err := scope.OpenRoot(parent)
	if err != nil {
		return AssetSnapshot{}, directoryError
	}
	defer root.Close()
	opened, err = root.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		return AssetSnapshot{}, directoryError
	}
	return editAssetIn(root, asset, req, uid, gid)
}

func editAssetIn(root *os.Root, asset Asset, req AssetRequest, uid, gid int) (AssetSnapshot, error) {
	name := filepath.Base(asset.Path)
	current, err := readAsset(root, name, asset.Limit())
	if err != nil {
		return AssetSnapshot{}, err
	}
	snapshot := AssetSnapshot{Version: assetVersion(asset.Path, nil, false)}
	if current.Info != nil {
		if (!ownedBy(current.Info, uid) && !ownedBy(current.Info, 0)) || isGoogleCredential(asset) && !sameGroup(current.Info, gid) {
			return AssetSnapshot{}, errors.New("Managed file has unexpected ownership")
		}
		snapshot.Version, snapshot.Exists, snapshot.Size = assetVersion(asset.Path, current.Data, true), true, len(current.Data)
		if !asset.Upload() {
			snapshot.Text = string(current.Data)
		}
	}
	if !req.Save {
		if req.validateCurrent && current.Info != nil {
			if err := validateAsset(asset, current.Data); err != nil {
				return snapshot, err
			}
		}
		return snapshot, nil
	}
	if req.Version != snapshot.Version {
		return AssetSnapshot{}, errors.New("File changed; reopen it before saving")
	}
	if err := validateAsset(asset, req.Data); err != nil {
		return AssetSnapshot{}, err
	}
	if !snapshot.Exists || !bytes.Equal(req.Data, current.Data) {
		if req.attempted != nil {
			*req.attempted = true
		}
		if err := writeAsset(root, name, req.Data, current, uid, gid, asset.Limit()); err != nil {
			return AssetSnapshot{}, err
		}
	}
	return AssetSnapshot{Exists: true, Version: assetVersion(asset.Path, req.Data, true), Size: len(req.Data)}, nil
}

func assetVersion(path string, data []byte, exists bool) string {
	if !exists {
		return Digest([]byte(path + "\x00missing"))
	}
	return Digest([]byte(path + "\x00" + Digest(data)))
}

func readAsset(root *os.Root, name string, limit int64) (Snapshot, error) {
	file, err := openInput(root, name)
	if errors.Is(err, os.ErrNotExist) {
		return Snapshot{}, nil
	}
	if err != nil {
		return Snapshot{}, errors.New("Cannot open the managed file")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || !singleLink(info) || info.Size() > limit || info.Mode().Perm()&0027 != 0 {
		return Snapshot{}, errors.New("Managed file must be a size-limited private regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || int64(len(data)) > limit {
		return Snapshot{}, errors.New("Cannot read the managed file")
	}
	return Snapshot{Data: data, Info: info}, nil
}

func isGoogleCredential(asset Asset) bool {
	return asset.Key == "GOOGLE_OAUTH_TOKEN_PATH" || asset.Key == "GOOGLE_SA_FILE"
}

func sameGroup(info os.FileInfo, gid int) bool {
	_, actual, ok := fileIDs(info)
	return ok && actual == gid
}

func validateAsset(asset Asset, data []byte) error {
	if int64(len(data)) > asset.Limit() {
		return errors.New("File is too large")
	}
	switch asset.Format {
	case "json":
		if !utf8.Valid(data) || !json.Valid(data) {
			return errors.New("Enter valid JSON")
		}
		if isGoogleCredential(asset) {
			var credential map[string]any
			if json.Unmarshal(data, &credential) != nil {
				return errors.New("Google credential is incomplete")
			}
			keys := []string{"refresh_token", "client_id", "client_secret", "token_uri"}
			if asset.Key == "GOOGLE_SA_FILE" {
				keys = []string{"type", "client_email", "private_key", "token_uri"}
			}
			for _, key := range keys {
				value, ok := credential[key].(string)
				if !ok || strings.TrimSpace(value) == "" {
					return errors.New("Google credential is incomplete")
				}
			}
			if credential["token_uri"] != "https://oauth2.googleapis.com/token" || asset.Key == "GOOGLE_SA_FILE" && credential["type"] != "service_account" {
				return errors.New("Google credential is invalid")
			}
		}
	case "text":
		if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
			return errors.New("Enter UTF-8 text")
		}
	case "png":
		image, err := png.DecodeConfig(bytes.NewReader(data))
		if err != nil || image.Width > 8192 || image.Height > 8192 {
			return errors.New("Select a valid PNG of at most 8192 × 8192 pixels")
		}
		if _, err := png.Decode(bytes.NewReader(data)); err != nil {
			return errors.New("Select a valid PNG")
		}
	case "binary":
		return nil
	default:
		return errors.New("Unsupported file format")
	}
	return nil
}

func writeAsset(root *os.Root, name string, data []byte, current Snapshot, uid, gid int, limit int64) error {
	var existing *Snapshot
	if current.Info != nil {
		existing = &current
	}
	return atomicWriteChecked(root, name, data, existing, uid, gid, func(root *os.Root, name string) (Snapshot, error) {
		return readAsset(root, name, limit)
	})
}
