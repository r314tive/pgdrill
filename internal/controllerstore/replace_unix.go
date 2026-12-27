//go:build unix

package controllerstore

import "os"

func replaceDatabaseFile(source, target string) error {
	return os.Rename(source, target)
}
