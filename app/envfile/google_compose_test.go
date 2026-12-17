package envfile

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestValidateGoogleCompose(t *testing.T) {
	env := []string{"PINPROFIT_GOOGLE_ROOT=/safe/google", "PINPROFIT_GOOGLE_OAUTH_CONTAINER_PATH=/app/google/token.json", "PINPROFIT_GOOGLE_SA_CONTAINER_PATH=/app/google/sa.json"}
	services := map[string]any{}
	for _, name := range []string{"text_generator", "pin_generator", "uniqualizer", "publisher", "warmer", "analytics"} {
		services[name] = map[string]any{"labels": map[string]string{"com.pinprofit.google-auth-contract": "1"}, "environment": map[string]string{"GOOGLE_OAUTH_TOKEN_PATH": "/app/google/token.json", "GOOGLE_SA_FILE": "/app/google/sa.json"}, "volumes": []any{map[string]any{"type": "bind", "source": "/safe/google", "target": "/app/google", "read_only": true}}}
	}
	run := func(args ...string) (string, error) {
		if len(args) != 5 || args[0] != "--profile" || args[1] != "*" {
			t.Fatalf("profiles not enabled: %v", args)
		}
		data, _ := json.Marshal(map[string]any{"services": services})
		return string(data), nil
	}
	if err := validateGoogleCompose(run, env); err != nil {
		t.Fatal(err)
	}
	service := services["publisher"].(map[string]any)
	service["labels"] = map[string]string{"com.pinprofit.google-auth-contract": "0"}
	if validateGoogleCompose(run, env) == nil {
		t.Fatal("accepted incompatible version")
	}
	service["labels"] = map[string]string{"com.pinprofit.google-auth-contract": "1"}
	service["volumes"] = []any{map[string]any{"type": "bind", "source": "/wrong", "target": "/app/google", "read_only": true}}
	if validateGoogleCompose(run, env) == nil {
		t.Fatal("accepted wrong mount")
	}
	if validateGoogleCompose(func(...string) (string, error) { return "", errors.New("failed") }, env) == nil {
		t.Fatal("accepted failed inspection")
	}
}

func TestRestartGoogleController(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		restartErr  bool
		wantErr     bool
		calls       int
	}{
		{"active", "active", false, false, 3}, {"inactive", "inactive", false, false, 1},
		{"failed", "failed", false, true, 1}, {"restart failure", "active", true, true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			err := restartGoogleController(func(args ...string) (string, error) {
				calls++
				if args[0] == "show" {
					return tc.state, nil
				}
				if args[0] == "restart" && tc.restartErr {
					return "", errors.New("failure")
				}
				return "active", nil
			})
			if (err != nil) != tc.wantErr || calls != tc.calls {
				t.Fatalf("err=%v calls=%d", err, calls)
			}
		})
	}
}

func TestControllerRestartHasIndependentBoundedDeadline(t *testing.T) {
	controllerCtx, cancelController := newControllerRestartContext()
	defer cancelController()
	deadline, ok := controllerCtx.Deadline()
	if !ok || controllerCtx.Err() != nil {
		t.Fatalf("controller context unavailable: deadline=%v err=%v", ok, controllerCtx.Err())
	}
	remaining := time.Until(deadline)
	if remaining <= 0 || remaining > controllerRestartLimit {
		t.Fatalf("controller timeout outside bound: %v", remaining)
	}
	if helperApplyTimeout < composeApplyTimeout+controllerRestartLimit {
		t.Fatalf("outer helper deadline %v cannot cover Compose and controller limits", helperApplyTimeout)
	}
}

func TestGoogleCredentialStructure(t *testing.T) {
	for _, tc := range []struct {
		key, data string
		valid     bool
	}{
		{"GOOGLE_OAUTH_TOKEN_PATH", `{"refresh_token":"r","client_id":"i","client_secret":"s","token_uri":"https://oauth2.googleapis.com/token"}`, true},
		{"GOOGLE_OAUTH_TOKEN_PATH", `{}`, false},
		{"GOOGLE_SA_FILE", `{"type":"service_account","client_email":"a","private_key":"k","token_uri":"https://oauth2.googleapis.com/token"}`, true},
		{"GOOGLE_SA_FILE", `{"type":"service_account"}`, false},
	} {
		err := validateAsset(Asset{Key: tc.key, Format: "json"}, []byte(tc.data))
		if (err == nil) != tc.valid {
			t.Fatalf("%s: %v", tc.key, err)
		}
	}
}

func TestGoogleCredentialPrivatePermissions(t *testing.T) {
	dir := t.TempDir()
	data := []byte(`{"refresh_token":"r","client_id":"i","client_secret":"s","token_uri":"https://oauth2.googleapis.com/token"}`)
	if err := os.Chmod(dir, 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "token.json"), data, 0640); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		t.Fatal(err)
	}
	asset := Asset{Key: "GOOGLE_OAUTH_TOKEN_PATH", Path: filepath.Join(dir, "token.json"), Format: "json"}
	if _, err := editAssetScope(dir, info, asset, AssetRequest{validateCurrent: true}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(asset.Path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := editAssetScope(dir, info, asset, AssetRequest{validateCurrent: true}); err == nil {
		t.Fatal("world-readable token accepted")
	}
}
