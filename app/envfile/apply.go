package envfile

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

const InstalledBinary = "/usr/local/bin/stash-env"

const (
	composeApplyTimeout    = 90 * time.Second
	controllerRestartLimit = 30 * time.Second
	helperApplyTimeout     = composeApplyTimeout + controllerRestartLimit + 5*time.Second
)

type ApplyRequest struct {
	GoogleAuthContract int               `json:"google_auth_contract"`
	Groups             []string          `json:"groups"`
	Expected           map[string]string `json:"expected"`
}

type helperRequest struct {
	ApplyRequest
	Asset   *AssetRequest   `json:"asset,omitempty"`
	Profile *ProfileRequest `json:"profile,omitempty"`
}

type ApplyResult struct {
	FileChecked        bool           `json:"file_checked,omitempty"`
	FileWriteAttempted bool           `json:"file_write_attempted,omitempty"`
	OK                 bool           `json:"ok"`
	Message            string         `json:"message"`
	Applied            []string       `json:"applied,omitempty"`
	Deferred           []string       `json:"deferred,omitempty"`
	Profile            *ProfileResult `json:"profile,omitempty"`
	Asset              *AssetSnapshot `json:"asset,omitempty"`
}

type ApplyPolicy struct {
	Manifest             string            `json:"manifest"`
	Project              string            `json:"project"`
	WorkDir              string            `json:"work_dir"`
	Compose              []string          `json:"compose"`
	Env                  string            `json:"env"`
	State                string            `json:"state"`
	Inputs               map[string]string `json:"inputs"`
	GoogleControllerUnit string            `json:"google_controller_unit"`
}

func (w *Workspace) Pending() (map[string]string, error) {
	saved, err := w.Applied()
	if err != nil {
		return nil, errors.New("initialize the applied baseline during installation")
	}
	result := make(map[string]string)
	retry := w.retryGroups()
	assets, err := w.pendingFiles()
	if err != nil {
		return nil, err
	}
	for _, g := range w.Groups {
		snap, err := ReadFile(g.File)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", g.ID, err)
		}
		if !bytes.Equal(snap.Data, saved[g.ID]) || slices.Contains(retry, g.ID) || assets[g.ID] != "" {
			result[g.ID] = pendingVersion(snap.Data, assets[g.ID])
		}
	}
	return result, nil
}

func (w *Workspace) HasRollback() bool {
	_, err := os.Stat(filepath.Join(w.state, "rollback.json"))
	return err == nil
}

// Apply confirms the versions rendered in the browser. The helper independently verifies
// selected versions while holding the shared lock. The in-process lock also covers state updates.
func (w *Workspace) Apply(ctx context.Context, rollback bool, confirmed map[string]string) (ApplyResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	operationUnlock, err := Lock(filepath.Join(w.state, "operations.lock"))
	if err != nil {
		return ApplyResult{}, err
	}
	defer operationUnlock()
	unlock, err := Lock(w.Lock)
	if err != nil {
		return ApplyResult{}, err
	}
	request, snapshots, assetVersions, err := w.prepareApply(rollback, confirmed)
	unlock()
	if err != nil {
		return ApplyResult{}, err
	}
	if len(request.Groups) == 0 {
		return ApplyResult{}, errors.New("there are no changes to apply")
	}
	old, err := w.Applied()
	if err != nil {
		return ApplyResult{}, errors.New("cannot read applied baseline")
	}
	helperCtx, cancel := context.WithTimeout(ctx, helperApplyTimeout)
	defer cancel()
	result := applyHelper(helperCtx, request)
	if result.OK {
		if err := w.finishApply(old, snapshots); err != nil {
			result.OK = false
			result.Message = "Containers updated, but recording the applied version failed"
		} else if err := w.clearPendingFiles(assetVersions); err != nil {
			result.OK = false
			result.Message = "Containers updated, but file pending status could not be cleared"
		} else if err := os.Remove(filepath.Join(w.state, "retry.json")); err != nil && !errors.Is(err, os.ErrNotExist) {
			result.OK = false
			result.Message = "Containers updated, but pending status could not be cleared"
		}
	}
	if result.OK && w.ApplySignalDir != "" {
		if err := publishApplySignal(w.ApplySignalDir); err != nil {
			result.OK = false
			result.Message = "Containers updated, but Apply success signal could not be published"
			data, marshalErr := json.Marshal(request.Groups)
			if marshalErr != nil || w.saveState("retry.json", data) != nil {
				result.Message += "; pending retry could not be recorded"
			}
		}
	}
	if err := w.record(Status{Message: result.Message, Applied: result.Applied, Deferred: result.Deferred}); err != nil {
		return result, errors.New("cannot record apply status")
	}
	return result, nil
}

var applyHelper = runHelper

func publishApplySignal(dir string) error {
	generation, err := uuid.NewRandom()
	if err != nil {
		return err
	}
	data, err := json.Marshal(map[string]string{"generation": generation.String()})
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return atomicWrite(root, "apply-success.json", data, nil)
}

func (w *Workspace) retryGroups() []string {
	var retry []string
	_ = ReadJSON(filepath.Join(w.state, "retry.json"), &retry)
	return retry
}

func (w *Workspace) prepareApply(rollback bool, confirmed map[string]string) (ApplyRequest, map[string][]byte, map[string]string, error) {
	applied, err := w.Applied()
	if err != nil {
		return ApplyRequest{}, nil, nil, errors.New("applied baseline is unavailable")
	}
	current := make(map[string]Snapshot, len(w.Groups))
	pending := make(map[string]string)
	retry := w.retryGroups()
	assets, err := w.pendingFiles()
	if err != nil {
		return ApplyRequest{}, nil, nil, err
	}
	for _, g := range w.Groups {
		snap, err := ReadFile(g.File)
		if err != nil {
			return ApplyRequest{}, nil, nil, fmt.Errorf("%s: %w", g.ID, err)
		}
		current[g.ID] = snap
		if !bytes.Equal(snap.Data, applied[g.ID]) || slices.Contains(retry, g.ID) || assets[g.ID] != "" {
			pending[g.ID] = pendingVersion(snap.Data, assets[g.ID])
		}
	}
	if !equalVersions(confirmed, pending) {
		return ApplyRequest{}, nil, nil, ErrVersion
	}

	target := applied
	if rollback && len(pending) == 0 {
		target = nil
		if err := ReadJSON(filepath.Join(w.state, "rollback.json"), &target); err != nil {
			return ApplyRequest{}, nil, nil, errors.New("no retained applied version to restore")
		}
	}
	request := ApplyRequest{GoogleAuthContract: 1, Expected: make(map[string]string)}
	for _, g := range w.Groups {
		_, dirty := pending[g.ID]
		if dirty || rollback && !bytes.Equal(current[g.ID].Data, target[g.ID]) {
			request.Groups = append(request.Groups, g.ID)
		}
	}
	if len(request.Groups) > 0 {
		data, _ := json.Marshal(request.Groups)
		if err := w.saveState("retry.json", data); err != nil {
			return ApplyRequest{}, nil, nil, errors.New("cannot record pending apply")
		}
	}
	snapshots := make(map[string][]byte)
	var restored []Group
	for _, g := range w.Groups {
		snap := current[g.ID]
		request.Expected[g.ID] = Digest(snap.Data)
		if rollback {
			data, exists := target[g.ID]
			if !exists {
				return ApplyRequest{}, nil, nil, errors.New("retained baseline is incomplete")
			}
			if bytes.Equal(snap.Data, data) {
				if _, dirty := pending[g.ID]; dirty {
					snapshots[g.ID] = data
				}
				continue
			}
			if err := w.replace(g, snap, data); err != nil {
				for _, previous := range restored {
					if fresh, readErr := ReadFile(previous.File); readErr == nil {
						_ = w.replace(previous, fresh, current[previous.ID].Data)
					}
				}
				_ = w.record(Status{Message: "Rollback could not restore all files; review pending changes"})
				return ApplyRequest{}, nil, nil, errors.New("rollback file replacement failed; review pending changes")
			}
			restored = append(restored, g)
			snap.Data = data
		} else if _, dirty := pending[g.ID]; !dirty {
			continue
		}
		request.Expected[g.ID] = Digest(snap.Data)
		snapshots[g.ID] = snap.Data
	}
	return request, snapshots, assets, nil
}

func equalVersions(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for key, version := range a {
		if subtle.ConstantTimeCompare([]byte(version), []byte(b[key])) != 1 {
			return false
		}
	}
	return true
}

func (w *Workspace) finishApply(old, snapshots map[string][]byte) error {
	data, err := json.Marshal(old)
	if err != nil {
		return err
	}
	if err := w.saveState("rollback.json", data); err != nil {
		return err
	}
	for group, value := range snapshots {
		old[group] = value
	}
	return w.setApplied(old)
}

func runHelper(ctx context.Context, request ApplyRequest) ApplyResult {
	return callHelper(ctx, helperRequest{ApplyRequest: request})
}

func callHelper(ctx context.Context, request helperRequest) ApplyResult {
	data, err := json.Marshal(request)
	if err != nil {
		return ApplyResult{Message: "Cannot prepare apply"}
	}
	cmd := exec.CommandContext(ctx, "/usr/bin/sudo", "-n", "--", InstalledBinary, "env-helper")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C"}
	cmd.Stdin = bytes.NewReader(data)
	out, err := cmd.Output()
	if err != nil {
		return ApplyResult{Message: "Apply helper failed or timed out; verify container state before retrying"}
	}
	var result ApplyResult
	if err := DecodeJSON(bytes.NewReader(out), &result); err != nil {
		return ApplyResult{Message: "Apply helper returned an invalid result"}
	}
	return result
}

// RunPrivileged is called only by the installed binary's fixed env-helper invocation.
func RunPrivileged(reader io.Reader, writer io.Writer) {
	result := ApplyResult{Message: "Apply policy denied the request"}
	defer func() { _ = json.NewEncoder(writer).Encode(result) }()
	caller := os.Getenv("SUDO_UID")
	uid, err := strconv.Atoi(caller)
	if os.Geteuid() != 0 || err != nil || uid < 1 || strconv.Itoa(uid) != caller {
		return
	}
	const requestLimit = 12 << 20
	payload, err := io.ReadAll(io.LimitReader(reader, requestLimit+1))
	var req helperRequest
	if err != nil || len(payload) > requestLimit || DecodeJSON(bytes.NewReader(payload), &req) != nil {
		return
	}
	if req.Asset != nil && req.Profile != nil ||
		req.Asset == nil && req.Profile == nil && (len(req.Groups) == 0 || len(payload) > 32768) ||
		(req.Asset != nil || req.Profile != nil) && (len(req.Groups) != 0 || len(req.Expected) != 0) {
		return
	}
	path := filepath.Join("/etc/stash-env/apply", caller+".json")
	var policy ApplyPolicy
	if trustedPath(path) != nil || ReadJSON(path, &policy) != nil || validatePolicy(policy) != nil {
		return
	}
	if trustedPath(policy.Manifest) != nil {
		return
	}
	manifest, err := LoadManifest(policy.Manifest)
	if err != nil || manifest.ID != policy.Project || trustedPath(filepath.Dir(manifest.Lock)) != nil {
		return
	}
	lockInfo, err := os.Lstat(manifest.Lock)
	if err != nil || !lockInfo.Mode().IsRegular() || !ownedBy(lockInfo, 0) || lockInfo.Mode().Perm()&0007 != 0 {
		return
	}
	unlock, err := Lock(manifest.Lock)
	if err != nil {
		result.Message = "Installation is busy"
		return
	}
	defer unlock()
	if req.Profile != nil {
		var attempted bool
		req.Profile.attempted = &attempted
		result = handleProfile(manifest, uid, *req.Profile)
		result.FileChecked, result.FileWriteAttempted = true, attempted
		return
	}
	if req.Asset != nil {
		var attempted bool
		req.Asset.attempted = &attempted
		result = handleAsset(manifest, uid, *req.Asset)
		result.FileChecked, result.FileWriteAttempted = true, attempted
		return
	}

	if req.GoogleAuthContract != 1 {
		result.Message = "Incompatible Google authentication Apply version"
		return
	}
	dir, err := os.MkdirTemp(policy.State, "env-")
	if err != nil {
		return
	}
	defer os.RemoveAll(dir)
	env, services, err := stageInputs(dir, uid, manifest, policy, req.ApplyRequest)
	if err != nil {
		result.Message = err.Error()
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), composeApplyTimeout)
	defer cancel()
	run := composeRunner(ctx, policy, env)
	if err := validateGoogleCompose(run, env); err != nil {
		result.Message = err.Error()
		return
	}
	googleChanged := slices.Contains(req.Groups, "google") && policy.Inputs["google"] == "PINPROFIT_GOOGLE_ENV"
	if googleChanged && policy.GoogleControllerUnit != "pinprofit-control.service" {
		result.Message = "Google controller restart policy is missing or incompatible"
		return
	}
	result = applyServices(policy.State, services, run)
	if result.OK && googleChanged {
		controllerCtx, controllerCancel := newControllerRestartContext()
		defer controllerCancel()
		if err := restartGoogleController(systemctlRunner(controllerCtx)); err != nil {
			result.OK = false
			result.Message = "Google controller restart failed; changes remain pending"
		}
	}
}

func newControllerRestartContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), controllerRestartLimit)
}

func ownedBy(info os.FileInfo, uid int) bool {
	owner, _, ok := fileIDs(info)
	return ok && owner == uid
}

func validatePolicy(p ApplyPolicy) error {
	if !identifier.MatchString(p.Project) || len(p.Compose) == 0 {
		return errors.New("invalid Compose policy")
	}
	for _, path := range append([]string{p.WorkDir, p.Env, p.State}, p.Compose...) {
		if err := trustedPath(path); err != nil {
			return err
		}
	}
	s, err := os.Lstat(p.State)
	if err != nil || !s.IsDir() || s.Mode().Perm() != 0700 {
		return errors.New("apply state must be a private directory")
	}
	return nil
}

func trustedPath(path string) error {
	if !absolute(path) {
		return errors.New("invalid trusted path")
	}
	for part := path; part != "/"; part = filepath.Dir(part) {
		info, err := os.Lstat(part)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0022 != 0 ||
			!ownedBy(info, 0) || !info.IsDir() && !info.Mode().IsRegular() {
			return errors.New("unsafe trusted path")
		}
	}
	return nil
}

func stageInputs(dir string, uid int, m Manifest, p ApplyPolicy, req ApplyRequest) ([]string, []string, error) {
	if len(p.Inputs) != len(m.Groups) || len(req.Expected) != len(m.Groups) {
		return nil, nil, errors.New("incomplete apply policy")
	}
	var env []string
	serviceSet := make(map[string]bool)
	inputs, accepted := make(map[string]bool), make(map[string]bool)
	for _, g := range m.Groups {
		variable := p.Inputs[g.ID]
		if !keyPattern.MatchString(variable) || !strings.HasSuffix(variable, "_ENV") ||
			strings.HasPrefix(variable, "DOCKER_") || strings.HasPrefix(variable, "COMPOSE_") ||
			inputs[variable] || trustedPath(filepath.Dir(filepath.Dir(g.File))) != nil {
			return nil, nil, errors.New("unsafe apply input policy")
		}
		inputs[variable] = true
		parent, err := os.Lstat(filepath.Dir(g.File))
		if err != nil || !parent.IsDir() || !ownedBy(parent, uid) || parent.Mode().Perm()&0022 != 0 {
			return nil, nil, errors.New("unsafe env input directory")
		}
		snap, err := ReadFile(g.File)
		if err != nil || !ownedBy(snap.Info, uid) {
			return nil, nil, errors.New("cannot verify env input")
		}
		if req.Expected[g.ID] != Digest(snap.Data) {
			return nil, nil, ErrVersion
		}
		if g.ID == "ai" && slices.Contains(req.Groups, g.ID) {
			if err := validateAISettings(snap.Doc.Values); err != nil {
				return nil, nil, err
			}
		}
		staged := filepath.Join(dir, g.ID+".env")
		if err := os.WriteFile(staged, snap.Data, 0600); err != nil {
			return nil, nil, errors.New("cannot stage env input")
		}
		env = append(env, variable+"="+staged)
		if variable == "PINPROFIT_GOOGLE_ENV" && g.FileRoot != "" && g.FilePrefix == "/app/google" {
			googleEnv, err := googleComposeInputs(g, snap.Doc.Values, func(asset Asset) error {
				snap, err := editAsset(g.FileRoot, asset, AssetRequest{validateCurrent: true})
				if err != nil {
					return err
				}
				if !snap.Exists {
					return errors.New("Required Google credential file is missing")
				}
				return nil
			})
			if err != nil {
				return nil, nil, err
			}
			env = append(env, googleEnv...)
		}
		if slices.Contains(req.Groups, g.ID) {
			accepted[g.ID] = true
			for _, s := range g.Services {
				serviceSet[s] = true
			}
		}
	}
	if len(accepted) != len(req.Groups) {
		return nil, nil, errors.New("request includes a group outside the apply policy")
	}
	services := make([]string, 0, len(serviceSet))
	for service := range serviceSet {
		services = append(services, service)
	}
	slices.Sort(services)
	return env, services, nil
}

func googleComposeInputs(g Group, values map[string]string, validate func(Asset) error) ([]string, error) {
	mode := values["GOOGLE_AUTH_MODE"]
	if mode != "oauth" && mode != "service_account" {
		return nil, errors.New("Select Google authentication mode: oauth or service_account")
	}
	assets, err := g.googleAssets(values)
	if err != nil {
		return nil, err
	}
	required := []string{"GOOGLE_OAUTH_TOKEN_PATH"}
	if mode == "service_account" {
		required = append(required, "GOOGLE_SA_FILE")
	}
	for _, key := range required {
		asset, ok := assets[key]
		if !ok {
			return nil, errors.New("Required Google credential path is missing")
		}
		if err := validate(asset); err != nil {
			return nil, err
		}
	}
	sa := assets["GOOGLE_SA_FILE"].Path
	if sa == "" {
		sa = filepath.Join(g.FileRoot, "service_account.json")
	}
	oauth := assets["GOOGLE_OAUTH_TOKEN_PATH"].Path
	if sa == oauth {
		return nil, errors.New("Google credential paths must be distinct")
	}
	container := func(path string) string {
		rel, _ := filepath.Rel(g.FileRoot, path)
		return "/app/google/" + filepath.ToSlash(rel)
	}
	return []string{"PINPROFIT_GOOGLE_ROOT=" + g.FileRoot, "PINPROFIT_GOOGLE_SA_CONTAINER_PATH=" + container(sa), "PINPROFIT_GOOGLE_OAUTH_CONTAINER_PATH=" + container(oauth)}, nil
}

// Check the resolved model, so stale Compose versions and overridden mounts fail closed.
func validateGoogleCompose(run runner, env []string) error {
	vars := map[string]string{}
	for _, item := range env {
		key, value, ok := strings.Cut(item, "=")
		if ok {
			vars[key] = value
		}
	}
	root := vars["PINPROFIT_GOOGLE_ROOT"]
	if root == "" {
		return nil
	}
	output, err := run("--profile", "*", "config", "--format", "json")
	if err != nil {
		return errors.New("Cannot verify Google Compose configuration")
	}
	var model struct {
		Services map[string]struct {
			Labels  map[string]string `json:"labels"`
			Volumes []struct {
				Type     string `json:"type"`
				Source   string `json:"source"`
				Target   string `json:"target"`
				ReadOnly bool   `json:"read_only"`
			} `json:"volumes"`
			Environment map[string]any `json:"environment"`
		} `json:"services"`
	}
	if json.Unmarshal([]byte(output), &model) != nil {
		return errors.New("Cannot verify Google Compose configuration")
	}
	for _, name := range []string{"text_generator", "pin_generator", "uniqualizer", "publisher", "warmer", "analytics"} {
		service, ok := model.Services[name]
		if !ok || service.Labels["com.pinprofit.google-auth-contract"] != "1" {
			return errors.New("Incompatible Google Compose version")
		}
		mounted := false
		for _, volume := range service.Volumes {
			if volume.Type == "bind" && volume.Source == root && volume.Target == "/app/google" && volume.ReadOnly {
				mounted = true
			}
		}
		if !mounted || service.Environment["GOOGLE_OAUTH_TOKEN_PATH"] != vars["PINPROFIT_GOOGLE_OAUTH_CONTAINER_PATH"] || service.Environment["GOOGLE_SA_FILE"] != vars["PINPROFIT_GOOGLE_SA_CONTAINER_PATH"] {
			return errors.New("Google Compose credential mount mismatch")
		}
	}
	return nil
}

func systemctlRunner(ctx context.Context) runner {
	return func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "/usr/bin/systemctl", args...)
		cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C"}
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err
	}
}

func restartGoogleController(run runner) error {
	const unit = "pinprofit-control.service"
	state, err := run("show", unit, "--property=ActiveState", "--value")
	if err != nil {
		return err
	}
	if state == "inactive" {
		return nil
	}
	if state != "active" {
		return errors.New("controller is not in a stable state")
	}
	if _, err = run("restart", unit); err != nil {
		return err
	}
	state, err = run("is-active", unit)
	if err != nil || state != "active" {
		return errors.New("controller did not become active")
	}
	return nil
}

type runner func(args ...string) (string, error)

func composeRunner(ctx context.Context, p ApplyPolicy, inputs []string) runner {
	base := []string{"--host", "unix:///var/run/docker.sock", "compose", "--project-name", p.Project,
		"--project-directory", p.WorkDir, "--env-file", p.Env}
	for _, file := range p.Compose {
		base = append(base, "-f", file)
	}
	return func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "/usr/bin/docker", append(slices.Clone(base), args...)...)
		cmd.Env = append([]string{"HOME=/root", "PATH=/usr/bin:/bin", "LANG=C"}, inputs...)
		cmd.Dir = p.WorkDir
		out, err := cmd.Output()
		if err != nil {
			return "", errors.New("Compose command failed")
		}
		return strings.TrimSpace(string(out)), nil
	}
}

func applyServices(state string, services []string, run runner) ApplyResult {
	result := ApplyResult{Message: "Compose configuration validation failed"}
	if _, err := run(append([]string{"config", "--quiet"}, services...)...); err != nil {
		return result
	}
	stateFile := filepath.Join(state, "attempt.json")
	var prior []string
	if err := ReadJSON(stateFile, &prior); err != nil && !errors.Is(err, os.ErrNotExist) {
		return ApplyResult{Message: "Cannot read the previous apply attempt"}
	}
	var running []string
	for _, service := range services {
		out, err := run("ps", "--status", "running", "-q", service)
		if err != nil {
			return ApplyResult{Message: "Cannot determine running Compose services"}
		}
		if out != "" || slices.Contains(prior, service) {
			running = append(running, service)
		} else {
			result.Deferred = append(result.Deferred, service)
		}
	}
	if len(running) == 0 {
		result.OK, result.Message = true, "Configuration saved for the next Compose start"
		return result
	}

	data, _ := json.Marshal(running)
	root, err := os.OpenRoot(state)
	if err != nil {
		return ApplyResult{Message: "Cannot record the apply attempt"}
	}
	defer root.Close()
	if err := atomicWrite(root, "attempt.json", data, nil); err != nil {
		return ApplyResult{Message: "Cannot record the apply attempt"}
	}
	runArgs := []string{"up", "-d", "--no-deps", "--force-recreate", "--no-build", "--pull", "never", "--wait", "--wait-timeout", "45"}
	if _, err := run(append(runArgs, running...)...); err != nil {
		result.Message = "Apply failed or was partially completed; retry or roll back"
		return result
	}
	for _, service := range running {
		out, err := run("ps", "--status", "running", "-q", service)
		if err != nil || out == "" {
			result.Message = "Apply was partially completed; a selected service is not running"
			return result
		}
		result.Applied = append(result.Applied, service)
	}
	if err := root.Remove("attempt.json"); err != nil {
		result.Message = "Containers updated, but the attempt status could not be cleared"
		return result
	}
	result.OK, result.Message = true, "Applied"
	return result
}
