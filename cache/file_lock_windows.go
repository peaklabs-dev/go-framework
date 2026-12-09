//go:build windows

package cache

import (
	"os"

	"golang.org/x/sys/windows"
)

// lockFile waits for an exclusive lock on file, which other processes'
// locks on the same file wait for until it's closed.
func lockFile(file *os.File) error {
	return windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, new(windows.Overlapped))
}
