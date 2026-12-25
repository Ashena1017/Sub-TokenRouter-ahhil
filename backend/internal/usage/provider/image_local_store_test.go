package provider

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestLocalImageStoreRetention reopens a two-image request with staggered
// timestamps. Expiry blocks new reads at exactly twelve hours, even before a
// sweep removes the old output and interrupted write.
func TestLocalImageStoreRetention(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "usage-images")
	store, err := NewLocalImageStore(dir)
	require.NoError(t, err)
	const request = "../untrusted/path"
	require.NoError(t, store.SaveImage(7, request, 1, []byte("first")))
	require.NoError(t, store.SaveImage(7, request, 2, []byte("second")))
	require.NoError(t, store.Close())
	store, err = NewLocalImageStore(dir)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })

	parent := filepath.Join(dir, imageDirectory(7, request))
	first := filepath.Join(parent, "1")
	second := filepath.Join(parent, "2")
	partial := filepath.Join(parent, "interrupted.part")
	require.NoError(t, os.WriteFile(partial, []byte("partial"), 0o600))
	start := time.Now().UTC().Truncate(time.Second)
	for _, name := range []string{first, partial} {
		require.NoError(t, os.Chtimes(name, start, start))
	}
	require.NoError(t, os.Chtimes(second, start, start.Add(time.Minute)))
	deadline := start.Add(12 * time.Hour)
	now := deadline.Add(-time.Nanosecond)
	store.now = func() time.Time { return now }
	require.Equal(t, map[int]time.Time{1: deadline, 2: deadline.Add(time.Minute)}, store.ImageExpirations(7, request))
	require.Empty(t, store.ImageExpirations(8, request))
	_, err = store.OpenImage(8, request, 1)
	require.ErrorIs(t, err, fs.ErrNotExist)
	file, err := store.OpenImage(7, request, 1)
	require.NoError(t, err)
	data, err := io.ReadAll(file)
	require.NoError(t, err)
	require.NoError(t, file.Close())
	require.Equal(t, "first", string(data))
	now = deadline
	_, err = store.OpenImage(7, request, 1)
	require.ErrorIs(t, err, fs.ErrNotExist)
	require.Equal(t, map[int]time.Time{2: deadline.Add(time.Minute)}, store.ImageExpirations(7, request))
	require.FileExists(t, first)
	require.NoError(t, store.Prune())
	require.NoFileExists(t, first)
	require.NoFileExists(t, partial)
	require.FileExists(t, second)
	now = deadline.Add(time.Minute)
	require.NoError(t, store.Prune())
	require.NoDirExists(t, parent)
}

// TestLocalImageStoreRejectsIncompleteKeys checks that no output becomes
// visible when identity, the one-based index or the image itself is missing.
func TestLocalImageStoreRejectsIncompleteKeys(t *testing.T) {
	store, err := NewLocalImageStore(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	require.ErrorIs(t, store.SaveImage(0, "id", 1, []byte("out")), fs.ErrInvalid)
	require.ErrorIs(t, store.SaveImage(1, "", 1, []byte("out")), fs.ErrInvalid)
	require.ErrorIs(t, store.SaveImage(1, "id", 0, []byte("out")), fs.ErrInvalid)
	require.ErrorIs(t, store.SaveImage(1, "id", 1, nil), fs.ErrInvalid)
	require.Empty(t, store.ImageExpirations(1, "id"))
}
