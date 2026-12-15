//go:build !linux && !darwin

package envfile

import (
	"errors"
	"os"
)

func renameProfileNoReplace(*os.Root, string, string) error {
	return errors.New("atomic no-replace profile publication unavailable")
}
