//go:build unix

package cache

import (
	"errors"
	"os"
	"syscall"
)

// lockFile waits for an exclusive lock on file, which other processes'
// locks on the same file wait for until it's closed.
func lockFile(file *os.File) error {
	for {
		err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}
