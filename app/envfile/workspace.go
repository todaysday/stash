package envfile

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const maxFile = 1 << 20

var identifier = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,62}$`)

type Group struct {
	ID                   string              `json:"id"`
	Label                string              `json:"label"`
	File                 string              `json:"file"`
	Example              string              `json:"example,omitempty"`
	Services             []string            `json:"services"`
	Secrets              []string            `json:"secrets,omitempty"`
	Choices              map[string][]string `json:"choices,omitempty"`
	ProfileRoot          string              `json:"profile_root,omitempty"`
	FileRoot             string              `json:"file_root,omitempty"`
	FilePrefix           string              `json:"file_prefix,omitempty"`
	RecreateOnFileChange bool                `json:"recreate_on_file_change,omitempty"`
}

func (g Group) Secret(key string) bool {
	upper := strings.ToUpper(key)
	for _, token := range []string{"KEY", "TOKEN", "PASS", "SECRET", "CRED", "COOKIE", "PROXY", "PRIVATE", "AUTH", "JSON"} {
		if strings.Contains(upper, token) {
			return true
		}
	}
	return slices.Contains(g.Secrets, key)
}

type Manifest struct {
	ID             string  `json:"id"`
	Label          string  `json:"label"`
	Lock           string  `json:"lock"`
	ApplySignalDir string  `json:"apply_signal_dir,omitempty"`
	Groups         []Group `json:"groups"`
}

func LoadManifest(path string) (Manifest, error) {
	var m Manifest
	if err := ReadJSON(path, &m); err != nil {
		return m, errors.New("cannot read ENV manifest")
	}
	if !identifier.MatchString(m.ID) || !absolute(m.Lock) || m.ApplySignalDir != "" && !absolute(m.ApplySignalDir) || len(m.Groups) == 0 {
		return m, errors.New("invalid ENV manifest")
	}
	groups, files := map[string]bool{}, map[string]bool{}
	for _, g := range m.Groups {
		if !identifier.MatchString(g.ID) || groups[g.ID] || files[g.File] || !absolute(g.File) ||
			g.Example != "" && !absolute(g.Example) || len(g.Services) == 0 ||
			g.ProfileRoot != "" && !absolute(g.ProfileRoot) ||
			g.FileRoot != "" && !absolute(g.FileRoot) ||
			g.FilePrefix != "" && (g.FileRoot == "" || !absolute(g.FilePrefix)) {
			return m, errors.New("invalid or duplicate ENV group")
		}
		groups[g.ID], files[g.File] = true, true
		for _, service := range g.Services {
			if !identifier.MatchString(service) {
				return m, errors.New("invalid service name")
			}
		}
	}
	return m, nil
}

func absolute(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && path != "/"
}

func ReadJSON(path string, value any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return DecodeJSON(bytes.NewReader(data), value)
}

func DecodeJSON(reader io.Reader, value any) error {
	decoder := json.NewDecoder(reader)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return errors.New("expected a single JSON object")
	}
	return nil
}

func Digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

type Snapshot struct {
	Data []byte
	Doc  *Document
	Info os.FileInfo
}

func ReadFile(path string) (Snapshot, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return Snapshot{}, errors.New("cannot open env directory")
	}
	defer root.Close()
	return readIn(root, filepath.Base(path))
}

func readIn(root *os.Root, name string) (Snapshot, error) {
	f, err := openInput(root, name)
	if err != nil {
		return Snapshot{}, errors.New("cannot open env file")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > maxFile {
		return Snapshot{}, errors.New("env file must be a private regular file of at most 1 MiB")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil || len(data) > maxFile {
		return Snapshot{}, errors.New("cannot read env file")
	}
	doc, err := Parse(data)
	if err != nil {
		return Snapshot{}, err
	}
	return Snapshot{Data: data, Doc: doc, Info: info}, nil
}

func Lock(path string) (func(), error) {
	f, err := openLock(path)
	if err != nil {
		return nil, errors.New("cannot open installation lock")
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, errors.New("invalid installation lock")
	}
	if err = tryLock(f); err != nil {
		f.Close()
		return nil, errors.New("installation busy; retry after the current operation")
	}
	return func() { _ = f.Close() }, nil
}

func atomicWrite(root *os.Root, name string, data []byte, current *Snapshot) error {
	return atomicWriteChecked(root, name, data, current, -1, -1, readIn)
}

func atomicWriteChecked(root *os.Root, name string, data []byte, current *Snapshot, uid, gid int,
	read func(*os.Root, string) (Snapshot, error),
) error {
	temp := fmt.Sprintf(".stash-%d-%s.tmp", os.Getpid(), Digest([]byte(time.Now().String()))[:16])
	f, err := root.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(temp)
	defer f.Close()
	if current != nil {
		uid, gid, ok := fileIDs(current.Info)
		if !ok {
			return errors.New("cannot determine env file ownership")
		}
		if err := f.Chown(uid, gid); err != nil {
			return err
		}
		if err := f.Chmod(current.Info.Mode().Perm()); err != nil {
			return err
		}
	}
	if current == nil && uid >= 0 {
		if err := f.Chown(uid, gid); err != nil {
			return err
		}
		if err := f.Chmod(0640); err != nil {
			return err
		}
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if current != nil {
		fresh, err := read(root, name)
		if err != nil || fresh.Info == nil || !os.SameFile(current.Info, fresh.Info) || !bytes.Equal(current.Data, fresh.Data) {
			return ErrVersion
		}
	}
	if current == nil && uid >= 0 {
		if err := root.Link(temp, name); err != nil {
			return err
		}
		if err := root.Remove(temp); err != nil {
			return err
		}
	} else if err := root.Rename(temp, name); err != nil {
		return err
	}
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

type Status struct {
	Time     time.Time `json:"time"`
	Message  string    `json:"message"`
	Group    string    `json:"group,omitempty"`
	Key      string    `json:"key,omitempty"`
	Applied  []string  `json:"applied,omitempty"`
	Deferred []string  `json:"deferred,omitempty"`
}

type Workspace struct {
	Manifest
	state string
	mu    sync.Mutex
}

func NewWorkspace(manifest Manifest, state string) (*Workspace, error) {
	if !absolute(state) {
		return nil, errors.New("state path must be absolute")
	}
	if err := os.MkdirAll(state, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(state)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return nil, errors.New("state directory must have mode 0700")
	}
	lockPath := filepath.Join(state, "operations.lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err == nil {
		if err := f.Close(); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	lockInfo, err := os.Lstat(lockPath)
	if err != nil || !lockInfo.Mode().IsRegular() || lockInfo.Mode().Perm() != 0600 {
		return nil, errors.New("invalid workspace operations lock")
	}
	return &Workspace{Manifest: manifest, state: state}, nil
}

func (m Manifest) Group(id string) (Group, bool) {
	for _, g := range m.Groups {
		if g.ID == id {
			return g, true
		}
	}
	return Group{}, false
}

func (w *Workspace) saveState(name string, data []byte) error {
	root, err := os.OpenRoot(w.state)
	if err != nil {
		return err
	}
	defer root.Close()
	return atomicWrite(root, name, data, nil)
}

func (w *Workspace) Applied() (map[string][]byte, error) {
	var saved map[string][]byte
	err := ReadJSON(filepath.Join(w.state, "applied.json"), &saved)
	return saved, err
}

// Init records the operator-verified effective configuration during installation.
func (w *Workspace) Init() error {
	unlock, err := Lock(w.Lock)
	if err != nil {
		return err
	}
	defer unlock()
	if _, err := os.Lstat(filepath.Join(w.state, "applied.json")); !errors.Is(err, os.ErrNotExist) {
		return errors.New("baseline already exists or cannot be checked")
	}
	all := make(map[string][]byte, len(w.Groups))
	for _, g := range w.Groups {
		snap, err := ReadFile(g.File)
		if err != nil {
			return fmt.Errorf("%s: %w", g.ID, err)
		}
		all[g.ID] = snap.Data
	}
	return w.setApplied(all)
}

func (w *Workspace) setApplied(snapshots map[string][]byte) error {
	data, err := json.Marshal(snapshots)
	if err != nil {
		return err
	}
	return w.saveState("applied.json", data)
}

func (w *Workspace) History() []Status {
	var history []Status
	_ = ReadJSON(filepath.Join(w.state, "history.json"), &history)
	return history
}

func (w *Workspace) record(status Status) error {
	status.Time = time.Now().UTC()
	history := append([]Status{status}, w.History()...)
	history = history[:min(len(history), 40)]
	data, err := json.Marshal(history)
	if err != nil {
		return err
	}
	return w.saveState("history.json", data)
}

func (w *Workspace) replace(g Group, current Snapshot, data []byte) error {
	backupDir := filepath.Join(w.state, "backups", g.ID)
	if err := os.MkdirAll(backupDir, 0700); err != nil {
		return err
	}
	backup, err := os.OpenRoot(backupDir)
	if err != nil {
		return err
	}
	defer backup.Close()
	now := time.Now().UTC()
	filename := now.Format("20060102T150405.000000000Z") + ".env"
	if err := atomicWrite(backup, filename, current.Data, nil); err != nil {
		return err
	}
	dir, err := os.OpenRoot(filepath.Dir(g.File))
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := atomicWrite(dir, filepath.Base(g.File), data, &current); err != nil {
		return err
	}
	files, err := os.ReadDir(backupDir)
	if err != nil {
		return err
	}
	for i, entry := range files {
		created, err := time.Parse("20060102T150405.000000000Z.env", entry.Name())
		if err == nil && (i < len(files)-12 || now.Sub(created) > 30*24*time.Hour) {
			if err := backup.Remove(entry.Name()); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *Workspace) Save(group, version, key, value string, remove bool) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	unlock, err := Lock(w.Lock)
	if err != nil {
		return err
	}
	defer unlock()
	g, ok := w.Group(group)
	if !ok {
		return errors.New("unknown env group")
	}
	if group == "ai" && !remove {
		if err := validateOpenAISetting(key, value); err != nil {
			return err
		}
	}
	if allowed := g.Choices[key]; !remove && len(allowed) > 0 && !slices.Contains(allowed, value) {
		return errors.New("choose one of the permitted values")
	}
	current, err := ReadFile(g.File)
	if err != nil {
		return err
	}
	if version != Digest(current.Data) {
		return ErrVersion
	}
	if !remove && g.Secret(key) && !strings.HasSuffix(key, "_FILE") && !strings.HasSuffix(key, "_PATH") && value == "" && current.Doc.Values[key] != "" {
		return nil
	}
	data, err := current.Doc.Edit(key, value, remove)
	if err != nil || bytes.Equal(data, current.Data) {
		return err
	}
	if err := w.replace(g, current, data); err != nil {
		return fmt.Errorf("save did not finish: %w", err)
	}
	return w.record(Status{Message: "Saved", Group: group, Key: key})
}
