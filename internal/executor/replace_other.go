//go:build !unix && !windows

package executor

import "os"

func replaceJournalFile(source, target string) error {
	return os.Rename(source, target)
}
