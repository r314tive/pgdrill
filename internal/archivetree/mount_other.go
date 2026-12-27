//go:build !linux

package archivetree

import (
	"errors"
	"os"
)

func checkMount(*os.File) error {
	return errors.New("archive content proof requires read-only Linux mounts")
}
