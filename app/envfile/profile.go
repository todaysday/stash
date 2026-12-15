package envfile

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var profileID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
var profileFiles = map[string]string{
	"config":       "config.json",
	"text-config":  "text_generator/config.json",
	"text-profile": "text_generator/niche_profile.json",
	"text-prompt":  "text_generator/prompt_template.txt",
	"pin-prompt":   "pin_generator/prompt_template.txt",
	"ref1":         "pin_generator/refs/ref1.png",
	"ref2":         "pin_generator/refs/ref2.png",
	"ref3":         "pin_generator/refs/ref3.png",
	"uniq-profile": "uniqualizer/profile.json",
	"uniq-prompt":  "uniqualizer/prompt.txt",
}

type ProfileRequest struct {
	attempted *bool
	Group     string `json:"group"`
	ID        string `json:"id,omitempty"`
	Field     string `json:"field,omitempty"`
	Action    string `json:"action"`
	Version   string `json:"version,omitempty"`
	Data      []byte `json:"data,omitempty"`
}
type ProfileFile struct {
	Key, Path, Error string
	Exists           bool
}
type ProfileEntry struct {
	ID    string
	Files []ProfileFile
}
type ProfileResult struct {
	Profiles []ProfileEntry `json:"profiles,omitempty"`
	Asset    *AssetSnapshot `json:"asset,omitempty"`
}

func (w *Workspace) Profiles(ctx context.Context, req ProfileRequest) ApplyResult {
	var previous map[string]string
	if req.Action != "list" && req.Action != "read" {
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
	result := callHelper(ctx, helperRequest{Profile: &req})
	if previous != nil && result.FileChecked && !result.FileWriteAttempted {
		if err := w.restorePendingFile(req.Group, previous); err != nil {
			return ApplyResult{Message: "Cannot restore pending file status"}
		}
	}
	if !result.OK && (req.Action == "save" || req.Action == "create") && (!result.FileChecked || result.FileWriteAttempted) {
		if group, ok := w.Group(req.Group); ok && group.RecreateOnFileChange {
			result.Message += "; file changes may remain pending"
		}
	}
	if result.OK && (req.Action == "save" || req.Action == "create") {
		_ = w.record(Status{Message: "Profile saved", Group: req.Group, Key: req.ID})
	}
	return result
}

func handleProfile(m Manifest, caller int, req ProfileRequest) ApplyResult {
	g, ok := m.Group(req.Group)
	if !ok || g.ProfileRoot == "" || trustedPath(g.ProfileRoot) != nil || trustedPath(filepath.Dir(filepath.Dir(g.File))) != nil {
		return ApplyResult{Message: "Profile directory unavailable or unsafe"}
	}
	parent, err := os.Lstat(filepath.Dir(g.File))
	if err != nil || !parent.IsDir() || !ownedBy(parent, caller) || parent.Mode().Perm()&0022 != 0 {
		return ApplyResult{Message: "Cannot verify group"}
	}
	env, err := ReadFile(g.File)
	if err != nil || !ownedBy(env.Info, caller) {
		return ApplyResult{Message: "Cannot verify group"}
	}
	rootInfo, err := os.Lstat(g.ProfileRoot)
	if err != nil || !rootInfo.IsDir() {
		return ApplyResult{Message: "Profile directory unavailable"}
	}
	_, gid, ok := fileIDs(rootInfo)
	if !ok {
		return ApplyResult{Message: "Cannot verify profile directory"}
	}
	root, err := os.OpenRoot(g.ProfileRoot)
	if err != nil {
		return ApplyResult{Message: "Cannot open profile directory"}
	}
	defer root.Close()
	if req.Action == "list" {
		entries, err := os.ReadDir(g.ProfileRoot)
		if err != nil {
			return ApplyResult{Message: "Cannot list profiles"}
		}
		result := &ProfileResult{}
		keys := make([]string, 0, len(profileFiles))
		for key := range profileFiles {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		for _, entry := range entries {
			if !entry.IsDir() || !profileID.MatchString(entry.Name()) {
				continue
			}
			p := ProfileEntry{ID: entry.Name()}
			for _, key := range keys {
				a := profileAsset(g.ProfileRoot, p.ID, key)
				snap, err := editAsset(g.ProfileRoot, a, AssetRequest{validateCurrent: true})
				f := ProfileFile{Key: key, Path: profileFiles[key], Exists: snap.Exists}
				if err != nil {
					f.Error = err.Error()
				} else if !snap.Exists {
					f.Error = "Missing"
				}
				p.Files = append(p.Files, f)
			}
			result.Profiles = append(result.Profiles, p)
		}
		return ApplyResult{OK: true, Profile: result}
	}
	if !profileID.MatchString(req.ID) || len(req.ID) > 255 {
		return ApplyResult{Message: "Invalid profile ID"}
	}
	if req.Action == "create" {
		unlock, err := Lock(m.Lock)
		if err != nil {
			return ApplyResult{Message: "Installation is busy"}
		}
		defer unlock()
		if req.attempted != nil {
			*req.attempted = true
		}
		if err := createProfileIfUnreserved(root, req.ID, 0, gid); err != nil {
			return ApplyResult{Message: "Cannot create profile; it may exist or be partially created"}
		}
		return ApplyResult{OK: true, Profile: &ProfileResult{}}
	}
	if _, ok := profileFiles[req.Field]; !ok || (req.Action != "read" && req.Action != "save") {
		return ApplyResult{Message: "Unknown profile field"}
	}
	asset := profileAsset(g.ProfileRoot, req.ID, req.Field)
	snap, err := editAsset(g.ProfileRoot, asset, AssetRequest{Save: req.Action == "save", Version: req.Version, Data: req.Data, attempted: req.attempted})
	if err != nil {
		return ApplyResult{Message: err.Error()}
	}
	return ApplyResult{OK: true, Profile: &ProfileResult{Asset: &snap}}
}

// createProfileIfUnreserved is called while holding Manifest.Lock, shared with ProfileOperation.
func createProfileIfUnreserved(root *os.Root, id string, uid, gid int) error {
	if _, err := root.Lstat(filepath.Join(".stash-profile-operations", id+".json")); err == nil {
		return errors.New("profile ID is reserved")
	} else if !os.IsNotExist(err) {
		return errors.New("cannot verify profile reservation")
	}
	if _, err := root.Lstat(id); err == nil {
		return errors.New("profile already exists")
	} else if !os.IsNotExist(err) {
		return errors.New("cannot verify profile directory")
	}
	return createProfile(root, id, uid, gid)
}

func createProfile(root *os.Root, id string, uid, gid int) error {
	for _, dir := range []string{"", "text_generator", "pin_generator", "pin_generator/refs", "uniqualizer"} {
		name := filepath.Join(id, dir)
		if err := root.Mkdir(name, 0750); err != nil {
			return err
		}
		if err := root.Chown(name, uid, gid); err != nil {
			return err
		}
		if err := root.Chmod(name, 0750); err != nil {
			return err
		}
	}
	return nil
}

func profileAsset(root, id, key string) Asset {
	path := filepath.Join(root, id, profileFiles[key])
	format := "text"
	if strings.HasSuffix(path, ".json") {
		format = "json"
	}
	if strings.HasSuffix(path, ".png") {
		format = "png"
	}
	return Asset{Key: key, Path: path, Format: format}
}
