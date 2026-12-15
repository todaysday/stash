//go:build !unix

package envfile

import (
	"errors"
	"os"
)

var errPlatform = errors.New("ENV mode requires a Unix host")

func openInput(*os.Root, string) (*os.File, error) { return nil, errPlatform }
func openLock(string) (*os.File, error)            { return nil, errPlatform }
func tryLock(*os.File) error                       { return errPlatform }
func fileIDs(os.FileInfo) (int, int, bool)         { return 0, 0, false }

func singleLink(os.FileInfo) bool { return false }
