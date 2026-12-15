package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"io"

	"github.com/umputun/stash/app/envfile"
)

// 42 MiB covers base64 JSON for the three 8 MiB references and seven 1 MiB files.
const profileHelperMaxRequest = 42 << 20

type profileHelperResponse struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
}

// runProfileHelper handles one systemd-accepted connection. Its manifest and
// group come from the trusted unit, while stdin contains only the operation.
func runProfileHelper(args []string, input io.Reader, output io.Writer) int {
	flags := flag.NewFlagSet("profile-helper", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	manifest := flags.String("manifest", "", "trusted manifest path")
	group := flags.String("group", "", "trusted manifest group")
	if flags.Parse(args) != nil || flags.NArg() != 0 || *manifest == "" || *group == "" {
		writeProfileHelperError(output)
		return 2
	}

	request, err := io.ReadAll(io.LimitReader(input, profileHelperMaxRequest+1))
	if err != nil || len(request) > profileHelperMaxRequest || !json.Valid(request) {
		writeProfileHelperError(output)
		return 1
	}

	response, err := envfile.ProfileOperation(*manifest, *group, request)
	if err != nil || !json.Valid(response) {
		writeProfileHelperError(output)
		return 1
	}
	if _, err := output.Write(bytes.TrimSpace(response)); err != nil {
		return 1
	}
	if _, err := io.WriteString(output, "\n"); err != nil {
		return 1
	}
	return 0
}

func writeProfileHelperError(output io.Writer) {
	_ = json.NewEncoder(output).Encode(profileHelperResponse{OK: false, Message: "Profile operation failed"})
}
