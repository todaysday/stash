package envfile

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestPublishApplySignalReplacesGeneration(t *testing.T) {
	dir := t.TempDir()
	read := func() string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, "apply-success.json"))
		require.NoError(t, err)
		var marker struct {
			Generation string `json:"generation"`
		}
		require.NoError(t, json.Unmarshal(data, &marker))
		_, err = uuid.Parse(marker.Generation)
		require.NoError(t, err)
		return marker.Generation
	}
	require.NoError(t, publishApplySignal(dir))
	first := read()
	require.NoError(t, publishApplySignal(dir))
	require.NotEqual(t, first, read())
	info, err := os.Stat(filepath.Join(dir, "apply-success.json"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), info.Mode().Perm())
	require.Error(t, publishApplySignal(filepath.Join(dir, "missing")))
}
