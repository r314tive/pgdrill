//go:build unix

package archivetree

import "syscall"

// A FIFO substituted after Lstat must not block opening the file.
const readFlags = syscall.O_NONBLOCK | syscall.O_NOFOLLOW
