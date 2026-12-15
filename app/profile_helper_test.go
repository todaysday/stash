package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestRunProfileHelperRejectsUntrustedOrInvalidInput(t *testing.T) {
	tests := []struct {
		name  string
		args  []string
		input string
	}{
		{name: "missing trusted arguments", input: `{}`},
		{name: "extra argument", args: []string{"--manifest", "/etc/stash/manifest.yml", "--group", "profiles", "/tmp/x"}, input: `{}`},
		{name: "invalid JSON", args: []string{"--manifest", "/etc/stash/manifest.yml", "--group", "profiles"}, input: `{`},
		{name: "oversized request", args: []string{"--manifest", "/etc/stash/manifest.yml", "--group", "profiles"}, input: strings.Repeat("x", profileHelperMaxRequest+1)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var output bytes.Buffer
			if code := runProfileHelper(tt.args, strings.NewReader(tt.input), &output); code == 0 {
				t.Fatal("expected failure")
			}
			var response profileHelperResponse
			if err := json.Unmarshal(output.Bytes(), &response); err != nil {
				t.Fatalf("response is not JSON: %v", err)
			}
			if response.OK || response.Message != "Profile operation failed" {
				t.Fatalf("unexpected error response: %+v", response)
			}
		})
	}
}
