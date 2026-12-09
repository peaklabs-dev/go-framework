package cache_test

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"go.laravel.com/cache"
)

func TestFileStoresOnOneDirectoryShareValuesAndCounters(t *testing.T) {
	dir := t.TempDir()
	ctx := t.Context()
	// Each store orders only its own writers, as each process would, so the
	// counter adds up only if the file lock orders the stores.
	stores := []*cache.Cache{cache.New(cache.NewFileStore(dir), "app_"), cache.New(cache.NewFileStore(dir), "app_")}

	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() {
			if _, err := stores[i%2].IncrementOrAdd(ctx, "hits", 1, time.Minute); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()

	if total, _, err := stores[0].Get[int](ctx, "hits"); total != 40 || err != nil {
		t.Errorf("the counter is %d (%v), want 40", total, err)
	}
	if ok, err := stores[0].Lock("report", time.Minute).Acquire(ctx); !ok || err != nil {
		t.Fatalf("acquiring the lock returned %v, %v", ok, err)
	}
	if ok, err := stores[1].Lock("report", time.Minute).Acquire(ctx); ok || err != nil {
		t.Errorf("the other store acquired a held lock (%v)", err)
	}
}

func TestTheFileStoreKeepsEachKeyInAHashedFile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		ctx := t.Context()
		store := cache.NewFileStore(dir)
		if err := store.Put(ctx, "app_theme", []byte(`"dark"`), time.Minute); err != nil {
			t.Fatal(err)
		}

		sum := sha256.Sum256([]byte("app_theme"))
		hash := hex.EncodeToString(sum[:])
		path := filepath.Join(dir, hash[:2], hash[2:4], hash)
		data, err := os.ReadFile(path)
		if want := time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano) + "\n\"dark\""; string(data) != want || err != nil {
			t.Fatalf("the file holds %q (%v), want %q", data, err, want)
		}

		time.Sleep(time.Hour)
		if value, err := store.Get(ctx, "app_theme"); value != nil || err != nil {
			t.Errorf("an expired value read %q (%v), want nil", value, err)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("reading an expired value left its file (%v)", err)
		}
	})
}

func TestFlushingTheFileStoreKeepsItsLocksAndPruneDeletesExpiredFiles(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		ctx := t.Context()
		c := cache.New(cache.NewFileStore(dir), "app_")
		if err := c.Put(ctx, "theme", "dark", time.Minute); err != nil {
			t.Fatal(err)
		}
		if ok, _ := c.Lock("report", time.Minute).Acquire(ctx); !ok {
			t.Fatal("the lock wasn't acquired")
		}

		if err := c.Flush(ctx); err != nil {
			t.Fatal(err)
		}
		if has, err := c.Has(ctx, "theme"); has || err != nil {
			t.Errorf("a flushed value is still cached (%v)", err)
		}
		if locked, err := c.Lock("report", time.Minute).IsLocked(ctx); !locked || err != nil {
			t.Errorf("flushing released the lock (%v)", err)
		}

		if err := c.Put(ctx, "stale", "old", time.Minute); err != nil {
			t.Fatal(err)
		}
		if err := c.Put(ctx, "fresh", "new", 2*time.Hour); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour)
		if prunes, err := c.Prune(ctx); !prunes || err != nil {
			t.Fatalf("pruning the file store reported %t, %v, want true, nil", prunes, err)
		}

		var files []string
		filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() && d.Name() != ".lock" {
				files = append(files, path)
			}
			return err
		})
		if len(files) != 1 {
			t.Errorf("after pruning, the directory holds %v, want only the fresh value", files)
		}
		if fresh, _, err := c.Get[string](ctx, "fresh"); fresh != "new" || err != nil {
			t.Errorf("the fresh value reads %q (%v), want new", fresh, err)
		}
	})
}
