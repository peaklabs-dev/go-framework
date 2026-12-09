package cache

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"go.laravel.com/internal/scope"
)

// FileStore stores each cache entry and lock in a file beneath a directory,
// such as storage/framework/cache/data, implementing [PruningStore]. Every
// process on a server that uses the directory shares its values and locks;
// use [DatabaseStore] or Redis to share them across servers.
//
// A key's file is named after the key's SHA-256 hash, two directory levels
// down, and holds the entry's expiration followed by its value. Writes
// replace files atomically, so a read never sees half a value, and an
// expired file reads as missing and is deleted when read or pruned. Writers
// take turns through an operating system lock on the directory's .lock
// file, so increments, compare-and-swaps, and locks stay atomic across
// processes. All methods on FileStore are safe for concurrent use.
type FileStore struct {
	dir string
	// mu orders this process's writers, which then take the file lock
	// that orders them with other processes.
	mu sync.Mutex
}

// NewFileStore creates a [FileStore] that keeps its files beneath dir,
// creating dir on the first write.
func NewFileStore(dir string) *FileStore {
	return &FileStore{dir: dir}
}

// Get returns the raw bytes stored under key, or nil if the key is missing or
// has expired.
func (f *FileStore) Get(ctx context.Context, key string) ([]byte, error) {
	path := f.valuePath(key)
	e, found, err := readEntry(path)
	if err != nil || !found {
		return nil, err
	}
	if now := scope.Now(ctx); !e.live(now) {
		// The value is missing either way, so a failed delete is left
		// for the next read or prune.
		_ = f.locked(func() error { return removeExpired(path, now) })
		return nil, nil
	}

	return e.value, nil
}

// Put stores value under key for ttl.
func (f *FileStore) Put(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	return f.locked(func() error {
		return writeEntry(f.valuePath(key), entry{value: value, expires: scope.Now(ctx).Add(ttl)})
	})
}

// CompareAndSwap atomically replaces key with value for ttl if the current
// unexpired bytes match old, or if old is nil and key is absent or expired. It
// reports whether the swap succeeded.
func (f *FileStore) CompareAndSwap(ctx context.Context, key string, old, value []byte, ttl time.Duration) (bool, error) {
	var swapped bool
	err := f.locked(func() error {
		path := f.valuePath(key)
		current, found, err := readEntry(path)
		if err != nil {
			return err
		}
		now := scope.Now(ctx)
		found = found && current.live(now)
		if old == nil && found || old != nil && (!found || !bytes.Equal(current.value, old)) {
			return nil
		}
		swapped = true

		return writeEntry(path, entry{value: value, expires: now.Add(ttl)})
	})

	return swapped, err
}

// Increment atomically adds by to an existing unexpired integer entry and
// returns the new total and true. If key is absent or expired, Increment
// returns 0, false, nil. If the stored value is not an integer, Increment
// returns [ErrNotInteger].
func (f *FileStore) Increment(ctx context.Context, key string, by int64) (int64, bool, error) {
	var total int64
	var found bool
	err := f.locked(func() error {
		path := f.valuePath(key)
		current, ok, err := readEntry(path)
		if err != nil || !ok || !current.live(scope.Now(ctx)) {
			return err
		}
		value, n, err := incremented(current.value, by)
		if err != nil {
			return err
		}
		total, found = n, true

		return writeEntry(path, entry{value: value, expires: current.expires})
	})

	return total, found, err
}

// Forget deletes the file for key.
func (f *FileStore) Forget(_ context.Context, key string) error {
	return f.locked(func() error { return remove(f.valuePath(key)) })
}

// Flush deletes every cached value in the directory, leaving locks held.
func (f *FileStore) Flush(context.Context) error {
	return f.locked(func() error {
		entries, err := os.ReadDir(f.dir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if e.Name() == "locks" || e.Name() == ".lock" {
				continue
			}
			if err := os.RemoveAll(filepath.Join(f.dir, e.Name())); err != nil {
				return err
			}
		}

		return nil
	})
}

// AcquireLock acquires the named lock for owner for ttl unless another owner
// currently holds it, or extends it if owner already holds it. It reports
// whether owner now holds the lock.
func (f *FileStore) AcquireLock(ctx context.Context, name, owner string, ttl time.Duration) (bool, error) {
	var acquired bool
	err := f.locked(func() error {
		path := f.lockPath(name)
		held, found, err := readEntry(path)
		if err != nil {
			return err
		}
		now := scope.Now(ctx)
		if found && held.live(now) && string(held.value) != owner {
			return nil
		}
		acquired = true

		return writeEntry(path, entry{value: []byte(owner), expires: now.Add(ttl)})
	})

	return acquired, err
}

// ReleaseLock deletes the unexpired lock for name if owner holds it, or
// unconditionally when owner is empty. It reports whether a lock was removed.
func (f *FileStore) ReleaseLock(ctx context.Context, name, owner string) (bool, error) {
	var released bool
	err := f.locked(func() error {
		path := f.lockPath(name)
		held, found, err := readEntry(path)
		if err != nil || !found || !held.live(scope.Now(ctx)) || owner != "" && string(held.value) != owner {
			return err
		}
		released = true

		return remove(path)
	})

	return released, err
}

// LockOwner returns the current owner of the unexpired lock for name, or an
// empty string if the lock is not held.
func (f *FileStore) LockOwner(ctx context.Context, name string) (string, error) {
	held, found, err := readEntry(f.lockPath(name))
	if err != nil || !found || !held.live(scope.Now(ctx)) {
		return "", err
	}

	return string(held.value), nil
}

// Prune deletes the files of every expired value and lock.
func (f *FileStore) Prune(ctx context.Context) error {
	now := scope.Now(ctx)

	return f.locked(func() error {
		return filepath.WalkDir(f.dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || d.Name() == ".lock" {
				return err
			}

			return removeExpired(path, now)
		})
	})
}

// locked runs fn while this store holds the directory's file lock, which
// closing the lock file releases.
func (f *FileStore) locked(fn func() error) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if err := os.MkdirAll(f.dir, 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(filepath.Join(f.dir, ".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	if err := lockFile(file); err != nil {
		return err
	}

	return fn()
}

func (f *FileStore) valuePath(key string) string {
	return hashedPath(f.dir, key)
}

func (f *FileStore) lockPath(name string) string {
	return hashedPath(filepath.Join(f.dir, "locks"), name)
}

// hashedPath returns the file for name beneath dir, two directory levels
// down like Laravel's file store, so no directory holds too many files.
func hashedPath(dir, name string) string {
	sum := sha256.Sum256([]byte(name))
	hash := hex.EncodeToString(sum[:])

	return filepath.Join(dir, hash[:2], hash[2:4], hash)
}

// readEntry reads the entry in the file at path. A missing file, or one
// that isn't an entry, such as a write's temporary file, isn't found.
func readEntry(path string) (entry, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return entry{}, false, nil
	}
	if err != nil {
		return entry{}, false, err
	}
	stamp, value, ok := bytes.Cut(data, []byte("\n"))
	expires, err := time.Parse(time.RFC3339Nano, string(stamp))
	if !ok || err != nil {
		return entry{}, false, nil
	}

	return entry{value: value, expires: expires}, true, nil
}

// writeEntry writes e to a temporary file beside path and renames it over
// path, so readers see the old entry or the new one but never part of it.
func writeEntry(path string, e entry) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())

	data := append([]byte(e.expires.UTC().Format(time.RFC3339Nano)+"\n"), e.value...)
	if _, err := temp.Write(data); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}

	return os.Rename(temp.Name(), path)
}

// removeExpired deletes the file at path if it holds an expired entry. The
// caller holds the file lock, so a fresh entry can't replace the file
// between the check and the delete.
func removeExpired(path string, now time.Time) error {
	e, found, err := readEntry(path)
	if err != nil || !found || e.live(now) {
		return err
	}

	return remove(path)
}

func remove(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	return nil
}
