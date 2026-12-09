//go:build !unix && !windows

package cache

import "os"

// lockFile does nothing where the operating system has no file locks, so
// only [FileStore]'s mutex orders writers, within one process.
func lockFile(*os.File) error {
	return nil
}
