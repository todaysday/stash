package envfile

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

type profileOperationRequest struct {
	Action      string            `json:"action"`
	ID          string            `json:"id"`
	OperationID string            `json:"operation_id"`
	Digest      string            `json:"digest"`
	Files       map[string]string `json:"files"`
}

type profileOperationResponse struct {
	OK          bool   `json:"ok"`
	Message     string `json:"message"`
	OperationID string `json:"operation_id"`
	ID          string `json:"id"`
	Digest      string `json:"digest"`
}

type profileReservation struct {
	OperationID string `json:"operation_id"`
	ID          string `json:"id"`
	Digest      string `json:"digest,omitempty"`
	State       string `json:"state"`
}

var operationIDPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,127}$`)
var resourceIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,255}$`)

// ProfileOperation is the narrow JSON interface used by the trusted profile writer.
func ProfileOperation(manifestPath, group string, request []byte) ([]byte, error) {
	response := profileOperationResponse{Message: "invalid profile operation"}
	var req profileOperationRequest
	if err := DecodeJSON(bytes.NewReader(request), &req); err != nil {
		return marshalProfileOperation(response), nil
	}
	response.OperationID, response.ID = req.OperationID, req.ID
	if trustedPath(manifestPath) != nil {
		response.Message = "cannot read ENV manifest"
		return marshalProfileOperation(response), nil
	}
	manifest, err := LoadManifest(manifestPath)
	if err != nil {
		response.Message = "cannot read ENV manifest"
		return marshalProfileOperation(response), nil
	}
	g, ok := manifest.Group(group)
	if !ok || g.ProfileRoot == "" || trustedPath(g.ProfileRoot) != nil || !profileID.MatchString(req.ID) || len(req.ID) > 255 || !operationIDPattern.MatchString(req.OperationID) {
		response.Message = "invalid group or profile operation identity"
		return marshalProfileOperation(response), nil
	}
	lockInfo, err := os.Lstat(manifest.Lock)
	if trustedPath(filepath.Dir(manifest.Lock)) != nil || err != nil || !lockInfo.Mode().IsRegular() || !ownedBy(lockInfo, 0) || lockInfo.Mode().Perm()&0007 != 0 {
		response.Message = "invalid installation lock"
		return marshalProfileOperation(response), nil
	}
	return profileOperationTransaction(manifest.Lock, g.ProfileRoot, req, 0)
}

// profileOperationTransaction runs after manifest, group, identity, and trustedPath checks.
// It owns the shared lock and enforces the same filesystem transaction for production and tests.
func profileOperationTransaction(lockPath, profileRoot string, req profileOperationRequest, fileUID int) ([]byte, error) {
	response := profileOperationResponse{Message: "invalid profile operation", OperationID: req.OperationID, ID: req.ID}
	unlock, err := Lock(lockPath)
	if err != nil {
		response.Message = err.Error()
		return marshalProfileOperation(response), nil
	}
	defer unlock()
	rootInfo, err := os.Lstat(profileRoot)
	if err != nil || !rootInfo.IsDir() || rootInfo.Mode()&os.ModeSymlink != 0 || rootInfo.Mode().Perm()&0022 != 0 {
		response.Message = "profile directory unavailable or unsafe"
		return marshalProfileOperation(response), nil
	}
	_, gid, idsOK := fileIDs(rootInfo)
	if !idsOK {
		response.Message = "cannot verify profile directory ownership"
		return marshalProfileOperation(response), nil
	}
	root, err := os.OpenRoot(profileRoot)
	if err != nil {
		response.Message = "cannot open profile directory"
		return marshalProfileOperation(response), nil
	}
	defer root.Close()
	state := filepath.Join(profileRoot, ".stash-profile-operations")
	if err := os.MkdirAll(state, 0700); err != nil {
		response.Message = "cannot prepare operation state"
		return marshalProfileOperation(response), nil
	}
	if info, err := os.Lstat(state); err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm() != 0700 || !ownedBy(info, fileUID) {
		response.Message = "invalid operation state directory"
		return marshalProfileOperation(response), nil
	}
	if err := syncProfileDir(root, "."); err != nil {
		response.Message = "cannot sync operation state directory"
		return marshalProfileOperation(response), nil
	}
	stateRoot, err := os.OpenRoot(state)
	if err != nil {
		response.Message = "cannot open operation state"
		return marshalProfileOperation(response), nil
	}
	defer stateRoot.Close()
	reservationName := profileReservationName(req.ID)
	var reservation profileReservation
	readReservation := func() error {
		f, err := stateRoot.Open(reservationName)
		if err != nil {
			return err
		}
		defer f.Close()
		return DecodeJSON(io.LimitReader(f, 4097), &reservation)
	}
	writeReservation := func(v profileReservation) error {
		data, err := json.Marshal(v)
		if err != nil {
			return err
		}
		var nonce [16]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return err
		}
		temp := "." + hex.EncodeToString(nonce[:]) + ".tmp"
		f, err := stateRoot.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		if _, err = f.Write(data); err == nil {
			err = f.Sync()
		}
		closeErr := f.Close()
		if err == nil {
			err = closeErr
		}
		if err != nil {
			_ = stateRoot.Remove(temp)
			return err
		}
		if err = stateRoot.Rename(temp, reservationName); err != nil {
			_ = stateRoot.Remove(temp)
			return err
		}
		dir, err := stateRoot.Open(".")
		if err == nil {
			err = dir.Sync()
			_ = dir.Close()
		}
		return err
	}
	respond := func(ok bool, msg, digest string) ([]byte, error) {
		response.OK, response.Message, response.Digest = ok, msg, digest
		return marshalProfileOperation(response), nil
	}
	switch req.Action {
	case "available":
		if _, err := root.Lstat(req.ID); err == nil {
			return respond(false, "profile ID already exists", "")
		} else if !errors.Is(err, os.ErrNotExist) {
			return respond(false, "cannot inspect profile ID", "")
		}
		if err := readReservation(); err == nil {
			return respond(false, "profile ID is reserved", reservation.Digest)
		} else if !errors.Is(err, os.ErrNotExist) {
			return respond(false, "cannot inspect reservation", "")
		}
		return respond(true, "profile ID available", "")
	case "restore_reserve":
		if err := readReservation(); err == nil {
			if reservation.OperationID == req.OperationID && reservation.ID == req.ID {
				if reservation.State == "reserved" {
					return respond(true, "profile ID reserved", reservation.Digest)
				}
				if reservation.State == "published" && verifyPublished(root, req.ID, req.OperationID, reservation.Digest) == nil {
					return respond(true, "profile ID reserved", reservation.Digest)
				}
				return respond(false, "published profile does not match receipt", reservation.Digest)
			}
			if reservation.State != "published" {
				return respond(false, "profile ID is reserved by another operation", reservation.Digest)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return respond(false, "cannot inspect reservation", "")
		}
		if _, err := root.Lstat(req.ID); err == nil {
			return respond(false, "profile ID already exists", "")
		} else if !errors.Is(err, os.ErrNotExist) {
			return respond(false, "cannot inspect profile ID", "")
		}
		if err := writeReservation(profileReservation{OperationID: req.OperationID, ID: req.ID, State: "reserved"}); err != nil {
			return respond(false, "cannot reserve profile ID", "")
		}
		return respond(true, "profile ID reserved", "")
	case "reserve":
		if err := readReservation(); err == nil {
			if reservation.OperationID == req.OperationID {
				return respond(true, "profile ID reserved", reservation.Digest)
			}
			return respond(false, "profile ID is reserved by another operation", reservation.Digest)
		} else if !errors.Is(err, os.ErrNotExist) {
			return respond(false, "cannot inspect reservation", "")
		}
		if _, err := root.Lstat(req.ID); err == nil {
			return respond(false, "profile ID already exists", "")
		} else if !errors.Is(err, os.ErrNotExist) {
			return respond(false, "cannot inspect profile ID", "")
		}
		if err := writeReservation(profileReservation{OperationID: req.OperationID, ID: req.ID, State: "reserved"}); err != nil {
			return respond(false, "cannot reserve profile ID", "")
		}
		return respond(true, "profile ID reserved", "")
	case "release":
		if err := readReservation(); err != nil || reservation.OperationID != req.OperationID {
			return respond(false, "reservation does not belong to operation", "")
		}
		if reservation.State == "published" {
			return respond(false, "published profile reservation cannot be released", reservation.Digest)
		}
		if digest, err := publishedDigest(root, req.ID, req.OperationID); err == nil {
			reservation.State, reservation.Digest = "published", digest
			if err := writeReservation(reservation); err != nil {
				return respond(false, "published receipt recovery required", digest)
			}
			return respond(false, "published profile reservation cannot be released", digest)
		}
		if _, err := root.Lstat(req.ID); err == nil || !errors.Is(err, os.ErrNotExist) {
			return respond(false, "profile exists or cannot be inspected; manual recovery required", "")
		}
		if err := stateRoot.Remove(reservationName); err != nil {
			return respond(false, "cannot release reservation", "")
		}
		if err := syncProfileDir(stateRoot, "."); err != nil {
			return respond(false, "reservation release durability uncertain", "")
		}
		return respond(true, "profile ID reservation released", "")
	case "receipt":
		if err := readReservation(); err != nil || reservation.OperationID != req.OperationID || reservation.ID != req.ID {
			return respond(false, "reservation does not match operation", "")
		}
		if reservation.State == "reserved" {
			recovered, err := publishedDigest(root, req.ID, req.OperationID)
			if err != nil {
				if _, statErr := root.Lstat(req.ID); errors.Is(statErr, os.ErrNotExist) {
					return respond(false, "no matching profile receipt", "")
				}
				return respond(false, "profile exists or cannot be inspected; manual recovery required", "")
			}
			reservation.State, reservation.Digest = "published", recovered
			if err := writeReservation(reservation); err != nil {
				return respond(false, "receipt recovery could not be recorded", recovered)
			}
		}
		if reservation.State != "published" {
			return respond(false, "invalid profile receipt state", "")
		}
		if err := verifyPublished(root, req.ID, req.OperationID, reservation.Digest); err != nil {
			return respond(false, "published profile does not match receipt", reservation.Digest)
		}
		return respond(true, "profile receipt verified", reservation.Digest)
	case "create", "restore":
		if err := readReservation(); err != nil || reservation.OperationID != req.OperationID || reservation.ID != req.ID {
			return respond(false, "operation does not own profile reservation", "")
		}
		files, data, digest, err := checkedOperationFiles(req.Files, req.Action == "restore")
		if err != nil {
			return respond(false, err.Error(), "")
		}
		if req.Digest != digest {
			return respond(false, "profile digest mismatch", digest)
		}
		if reservation.State == "published" {
			if reservation.Digest != digest {
				return respond(false, "operation receipt digest conflict", reservation.Digest)
			}
			if err := verifyPublished(root, req.ID, req.OperationID, digest); err != nil {
				return respond(false, "published profile does not match receipt", digest)
			}
			return respond(true, "profile already published", digest)
		}
		if _, err := root.Lstat(req.ID); err == nil {
			recovered, recoverErr := publishedDigest(root, req.ID, req.OperationID)
			if recoverErr != nil || recovered != digest {
				return respond(false, "profile ID already exists", "")
			}
			reservation.State, reservation.Digest = "published", digest
			if err := writeReservation(reservation); err != nil {
				return respond(false, "receipt recovery could not be recorded", digest)
			}
			return respond(true, "profile publication recovered and verified", digest)
		} else if !errors.Is(err, os.ErrNotExist) {
			return respond(false, "cannot inspect profile ID", "")
		}
		stage := ".stash-stage-" + req.OperationID
		if _, err := root.Lstat(stage); err == nil {
			return respond(false, "staging directory exists; manual recovery required", "")
		}
		if err := root.Mkdir(stage, 0700); err != nil {
			return respond(false, "cannot create staging directory", "")
		}
		if err := root.Chown(stage, fileUID, gid); err != nil {
			_ = root.RemoveAll(stage)
			return respond(false, "cannot set staging directory owner", "")
		}
		if err := root.Chmod(stage, 0750); err != nil {
			_ = root.RemoveAll(stage)
			return respond(false, "cannot set staging directory permissions", "")
		}
		cleanup := true
		defer func() {
			if cleanup {
				_ = root.RemoveAll(stage)
			}
		}()
		stageRoot, err := root.OpenRoot(stage)
		if err != nil {
			return respond(false, "cannot open staging directory", "")
		}
		dirs := map[string]bool{".": true}
		for _, name := range files {
			dir := path.Dir(name)
			for dir != "." {
				dirs[dir] = true
				dir = path.Dir(dir)
			}
		}
		orderedDirs := make([]string, 0, len(dirs))
		for dir := range dirs {
			if dir != "." {
				orderedDirs = append(orderedDirs, dir)
			}
		}
		sort.Slice(orderedDirs, func(i, j int) bool { return len(orderedDirs[i]) < len(orderedDirs[j]) })
		for _, dir := range orderedDirs {
			if err := stageRoot.Mkdir(dir, 0750); err != nil {
				_ = stageRoot.Close()
				return respond(false, "cannot create profile structure", "")
			}
			if err := stageRoot.Chown(dir, fileUID, gid); err != nil {
				_ = stageRoot.Close()
				return respond(false, "cannot set profile directory owner", "")
			}
			if err := stageRoot.Chmod(dir, 0750); err != nil {
				_ = stageRoot.Close()
				return respond(false, "cannot set profile directory permissions", "")
			}
		}
		for _, name := range files {
			if err := writeProfileFile(stageRoot, name, data[name], fileUID, gid); err != nil {
				_ = stageRoot.Close()
				return respond(false, "cannot write profile files", "")
			}
		}
		markerData := map[string]string{"operation_id": req.OperationID, "id": req.ID, "digest": digest}
		if req.Action == "restore" {
			markerData["action"] = "restore"
		}
		marker, _ := json.Marshal(markerData)
		if err := writeStaged(stageRoot, ".stash-operation.json", marker); err != nil {
			_ = stageRoot.Close()
			return respond(false, "cannot write profile marker", "")
		}
		sort.Slice(orderedDirs, func(i, j int) bool { return len(orderedDirs[i]) > len(orderedDirs[j]) })
		orderedDirs = append(orderedDirs, ".")
		for _, dir := range orderedDirs {
			if err := syncProfileDir(stageRoot, dir); err != nil {
				_ = stageRoot.Close()
				return respond(false, "cannot sync profile structure", "")
			}
		}
		if err := stageRoot.Close(); err != nil {
			return respond(false, "cannot close staging directory", "")
		}
		// Recheck reservation immediately before the no-replace publication.
		if err := readReservation(); err != nil || reservation.OperationID != req.OperationID || reservation.ID != req.ID || reservation.State != "reserved" {
			return respond(false, "profile reservation changed", "")
		}
		if err := renameProfileNoReplace(root, stage, req.ID); err != nil {
			return respond(false, "cannot publish profile", "")
		}
		cleanup = false
		if err := syncProfileDir(root, "."); err != nil {
			return respond(false, "profile published; receipt recovery required", digest)
		}
		reservation.State, reservation.Digest = "published", digest
		if err := writeReservation(reservation); err != nil {
			return respond(false, "profile published; receipt recovery required", digest)
		}
		if err := verifyPublished(root, req.ID, req.OperationID, digest); err != nil {
			return respond(false, "profile published but read-back verification failed", digest)
		}
		return respond(true, "profile published and verified", digest)
	default:
		return respond(false, "unknown profile operation", "")
	}
}

func profileReservationName(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:]) + ".json"
}

func syncProfileDir(root *os.Root, name string) error {
	dir, err := root.Open(name)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func marshalProfileOperation(v profileOperationResponse) []byte { b, _ := json.Marshal(v); return b }

func operationFiles(encoded map[string]string) ([]string, map[string][]byte, string, error) {
	return checkedOperationFiles(encoded, false)
}

func checkedOperationFiles(encoded map[string]string, restore bool) ([]string, map[string][]byte, string, error) {
	if len(encoded) > 256 || (!restore && len(encoded) != len(profileFiles)) {
		return nil, nil, "", errors.New("profile must contain complete file set")
	}
	paths := map[string]bool{}
	for _, p := range profileFiles {
		paths[p] = true
	}
	files := make([]string, 0, len(encoded))
	data := make(map[string][]byte, len(encoded))
	var total int64
	for name, value := range encoded {
		clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(name)))
		if clean != name || (!restore && !paths[name]) || !safeRestorePath(name) {
			return nil, nil, "", fmt.Errorf("invalid profile file path: %s", name)
		}
		b, err := base64.StdEncoding.Strict().DecodeString(value)
		if err != nil || int64(len(b)) > profileFileLimit(name) {
			return nil, nil, "", fmt.Errorf("invalid profile file data: %s", name)
		}
		if paths[name] && strings.HasSuffix(name, ".json") && !json.Valid(b) {
			return nil, nil, "", fmt.Errorf("invalid JSON profile file: %s", name)
		}
		if paths[name] && strings.HasSuffix(name, ".png") && (len(b) < 8 || !bytes.Equal(b[:8], []byte("\x89PNG\r\n\x1a\n"))) {
			return nil, nil, "", fmt.Errorf("invalid PNG profile file: %s", name)
		}
		total += int64(len(b))
		if restore && total > 30<<20 {
			return nil, nil, "", errors.New("profile file set exceeds limit")
		}
		data[name] = b
		files = append(files, name)
	}
	for _, path := range profileFiles {
		if _, exists := data[path]; !exists {
			return nil, nil, "", fmt.Errorf("missing profile file: %s", path)
		}
	}
	for _, path := range profileFiles {
		format := "text"
		if strings.HasSuffix(path, ".json") {
			format = "json"
		}
		if strings.HasSuffix(path, ".png") {
			format = "png"
		}
		if err := validateAsset(Asset{Path: path, Format: format}, data[path]); err != nil {
			return nil, nil, "", fmt.Errorf("invalid profile file %s: %w", path, err)
		}
	}
	var config map[string]any
	if err := json.Unmarshal(data["config.json"], &config); err != nil {
		return nil, nil, "", errors.New("invalid profile config")
	}
	for _, key := range []string{"content_sheet_id", "pin_drive_folder_id", "uniq_drive_folder_id"} {
		id, ok := config[key].(string)
		if !ok || !resourceIDPattern.MatchString(id) {
			return nil, nil, "", fmt.Errorf("invalid resource ID in config.json: %s", key)
		}
	}
	sort.Strings(files)
	// AP-05 canonical digest: uint32_be(path length), path UTF-8, uint64_be(data length), data.
	h := sha256.New()
	for _, name := range files {
		var pathLength [4]byte
		binary.BigEndian.PutUint32(pathLength[:], uint32(len(name)))
		_, _ = h.Write(pathLength[:])
		_, _ = h.Write([]byte(name))
		var dataLength [8]byte
		binary.BigEndian.PutUint64(dataLength[:], uint64(len(data[name])))
		_, _ = h.Write(dataLength[:])
		_, _ = h.Write(data[name])
	}
	return files, data, hex.EncodeToString(h.Sum(nil)), nil
}

func writeStaged(root *os.Root, name string, data []byte) error {
	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	return err
}

func profileFileLimit(name string) int64 {
	if strings.HasSuffix(name, ".png") {
		return ImageLimit
	}
	return maxFile
}

func writeProfileFile(root *os.Root, name string, data []byte, uid, gid int) error {
	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if err = f.Chown(uid, gid); err == nil {
		err = f.Chmod(0640)
	}
	if err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	return err
}

func verifyPublished(root *os.Root, id, operationID, want string) error {
	digest, err := publishedDigest(root, id, operationID)
	if err != nil || digest != want {
		return errors.New("receipt marker mismatch")
	}
	return nil
}

func publishedDigest(root *os.Root, id, operationID string) (string, error) {
	info, err := root.Lstat(id)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("unsafe published profile directory")
	}
	profile, err := root.OpenRoot(id)
	if err != nil {
		return "", err
	}
	defer profile.Close()
	markerInfo, err := profile.Lstat(".stash-operation.json")
	if err != nil || !markerInfo.Mode().IsRegular() || markerInfo.Mode().Perm()&0077 != 0 || markerInfo.Size() > 4096 {
		return "", errors.New("unsafe profile marker")
	}
	markerFile, err := profile.Open(".stash-operation.json")
	if err != nil {
		return "", err
	}
	defer markerFile.Close()
	var marker struct {
		OperationID string `json:"operation_id"`
		ID          string `json:"id"`
		Digest      string `json:"digest"`
		Action      string `json:"action,omitempty"`
	}
	if err := DecodeJSON(io.LimitReader(markerFile, 4097), &marker); err != nil || marker.ID != id || marker.OperationID != operationID {
		return "", errors.New("receipt marker mismatch")
	}
	if marker.Action != "" && marker.Action != "restore" {
		return "", errors.New("invalid receipt action")
	}
	encoded := make(map[string]string)
	if marker.Action == "" {
		for _, name := range profileFiles {
			info, err := profile.Lstat(name)
			if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0027 != 0 || info.Size() > profileFileLimit(name) {
				return "", errors.New("unsafe published profile file")
			}
			f, err := profile.Open(name)
			if err != nil {
				return "", err
			}
			b, err := io.ReadAll(io.LimitReader(f, profileFileLimit(name)+1))
			_ = f.Close()
			if err != nil || int64(len(b)) > profileFileLimit(name) {
				return "", errors.New("cannot read published profile file")
			}
			encoded[name] = base64.StdEncoding.EncodeToString(b)
		}
		_, _, actual, err := operationFiles(encoded)
		if err != nil || actual != marker.Digest {
			return "", errors.New("published profile digest mismatch")
		}
		return marker.Digest, nil
	}
	var visit func(string, int) error
	visit = func(dir string, depth int) error {
		if depth > 8 {
			return errors.New("profile nesting exceeds limit")
		}
		directory, err := profile.Open(dir)
		if err != nil {
			return err
		}
		entries, err := directory.ReadDir(-1)
		_ = directory.Close()
		if err != nil {
			return err
		}
		for _, entry := range entries {
			name := entry.Name()
			if dir != "." {
				name = dir + "/" + name
			}
			if name == ".stash-operation.json" {
				continue
			}
			if !safeRestorePath(name) {
				return errors.New("unsafe published profile path")
			}
			info, err := profile.Lstat(name)
			if err != nil || info.Mode()&os.ModeSymlink != 0 {
				return errors.New("unsafe published profile entry")
			}
			if info.IsDir() {
				if err := visit(name, depth+1); err != nil {
					return err
				}
				continue
			}
			if !info.Mode().IsRegular() || info.Mode().Perm()&0027 != 0 || info.Size() > profileFileLimit(name) || len(encoded) >= 256 {
				return errors.New("unsafe published profile file")
			}
			f, err := profile.Open(name)
			if err != nil {
				return err
			}
			b, err := io.ReadAll(io.LimitReader(f, profileFileLimit(name)+1))
			_ = f.Close()
			if err != nil || int64(len(b)) > profileFileLimit(name) {
				return errors.New("cannot read published profile file")
			}
			encoded[name] = base64.StdEncoding.EncodeToString(b)
		}
		return nil
	}
	if err := visit(".", 0); err != nil {
		return "", err
	}
	_, _, actual, err := checkedOperationFiles(encoded, true)
	if err != nil || actual != marker.Digest {
		return "", errors.New("published profile digest mismatch")
	}
	return marker.Digest, nil
}

// safeRestorePath rejects paths that could escape the profile or carry runtime state.
func safeRestorePath(name string) bool {
	if !utf8.ValidString(name) || len(name) == 0 || len(name) > 1024 || path.Clean(name) != name || strings.HasPrefix(name, "/") || strings.ContainsAny(name, "\\\x00") {
		return false
	}
	parts := strings.Split(name, "/")
	if len(parts) > 8 {
		return false
	}
	for _, part := range parts {
		lower := strings.ToLower(part)
		if part == "" || part == "." || part == ".." || len(part) > 255 || strings.HasPrefix(lower, ".stash") {
			return false
		}
		switch lower {
		case "browser", "browsers", "browser_data", "browser-data", "chromium", "chrome", "firefox", "sessions", "session":
			return false
		}
		for _, suffix := range []string{".lock", ".pid", ".sock", ".tmp", ".pyc", "-wal", "-shm"} {
			if strings.HasSuffix(lower, suffix) {
				return false
			}
		}
	}
	return true
}
