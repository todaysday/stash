package envfile

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// A durable generation is recorded before a privileged file mutation. A crash
// or failed mutation may leave a conservative pending entry, never a missed one.
func (w *Workspace) markPendingFile(group string) error {
	g, ok := w.Group(group)
	if !ok || !g.RecreateOnFileChange {
		return nil
	}
	unlock, err := Lock(w.Lock)
	if err != nil {
		return err
	}
	defer unlock()
	pending, err := w.pendingFiles()
	if err != nil {
		return err
	}
	var generation [32]byte
	if _, err := rand.Read(generation[:]); err != nil {
		return err
	}
	pending[group] = hex.EncodeToString(generation[:])
	return w.writePendingFiles(pending)
}

func (w *Workspace) pendingFiles() (map[string]string, error) {
	pending := make(map[string]string)
	err := ReadJSON(filepath.Join(w.state, "pending-files.json"), &pending)
	if errors.Is(err, os.ErrNotExist) {
		return pending, nil
	}
	if err != nil || pending == nil {
		return nil, errors.New("cannot read pending file status")
	}
	return pending, nil
}

func (w *Workspace) writePendingFiles(pending map[string]string) error {
	data, err := json.Marshal(pending)
	if err != nil {
		return err
	}
	return w.saveState("pending-files.json", data)
}

func pendingVersion(env []byte, generation string) string {
	if generation == "" {
		return Digest(env)
	}
	return Digest([]byte(Digest(env) + "\x00" + generation))
}

func (w *Workspace) clearPendingFiles(applied map[string]string) error {
	unlock, err := Lock(w.Lock)
	if err != nil {
		return err
	}
	defer unlock()
	pending, err := w.pendingFiles()
	if err != nil {
		return err
	}
	for group, generation := range applied {
		if pending[group] == generation {
			delete(pending, group)
		}
	}
	return w.writePendingFiles(pending)
}

// Restore pre-request state only when helper confirms no mutation was attempted.
func (w *Workspace) restorePendingFile(group string, previous map[string]string) error {
	g, ok := w.Group(group)
	if !ok || !g.RecreateOnFileChange {
		return nil
	}
	unlock, err := Lock(w.Lock)
	if err != nil {
		return err
	}
	defer unlock()
	pending, err := w.pendingFiles()
	if err != nil {
		return err
	}
	if value := previous[group]; value != "" {
		pending[group] = value
	} else {
		delete(pending, group)
	}
	return w.writePendingFiles(pending)
}
