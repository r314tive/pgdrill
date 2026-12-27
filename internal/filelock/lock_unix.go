//go:build unix

package filelock

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func TryLock(file *os.File, mode Mode) (bool, error) {
	flag := unix.LOCK_SH
	if mode == Exclusive {
		flag = unix.LOCK_EX
	}
	err := unix.Flock(int(file.Fd()), flag|unix.LOCK_NB)
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EAGAIN) {
		return false, err
	}
	return false, nil
}

func Unlock(file *os.File) error {
	return unix.Flock(int(file.Fd()), unix.LOCK_UN)
}
