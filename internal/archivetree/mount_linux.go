package archivetree

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func checkMount(file *os.File) error {
	var st unix.Statfs_t
	if err := unix.Fstatfs(int(file.Fd()), &st); err != nil {
		return err
	}
	if st.Flags&unix.ST_RDONLY == 0 {
		return errors.New("archive content proof requires a read-only mount")
	}
	return nil
}
