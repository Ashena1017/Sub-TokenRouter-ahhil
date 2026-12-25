package provider

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// image_local_store.go keeps completed gateway images in a private directory
// for each actor and local request. A numeric file name identifies one output
// in the response. Staging files remain invisible to readers until a complete
// write and close allow the store to publish the file by renaming it.
//
// The last write sets the lifetime of each image. Listing and opening check
// that timestamp independently, so restarting the process or delaying a sweep
// cannot extend access. The sweep also removes abandoned staging files.

const (
	imageLifetime = 12 * time.Hour
)

// LocalImageStore confines temporary image reads and writes to one data volume.
type LocalImageStore struct {
	root *os.Root
	now  func() time.Time
}

// NewLocalImageStore opens a private root shared by the gateway and usage handlers.
func NewLocalImageStore(dir string) (*LocalImageStore, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &LocalImageStore{root: root, now: time.Now}, nil
}

// Close releases the root after scheduled cleanup and HTTP requests stop.
func (store *LocalImageStore) Close() error {
	return store.root.Close()
}

// SaveImage publishes one complete output under its one-based response index.
// The caller supplies validated image bytes and retains ownership of the buffer.
func (store *LocalImageStore) SaveImage(userID int64, requestID string, index int, data []byte) error {
	if userID <= 0 || requestID == "" || index <= 0 || len(data) == 0 {
		return fs.ErrInvalid
	}
	dir := imageDirectory(userID, requestID)
	if err := store.root.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	part := filepath.Join(dir, rand.Text()+".part")
	file, err := store.root.OpenFile(part, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	err = errors.Join(writeErr, closeErr)
	if err == nil {
		err = store.root.Rename(part, filepath.Join(dir, strconv.Itoa(index)))
	}
	if err != nil {
		_ = store.root.Remove(part)
	}
	return err
}

// ImageExpirations returns deadlines for available outputs of one request.
// A missing file or directory leaves the corresponding download out of history.
func (store *LocalImageStore) ImageExpirations(userID int64, requestID string) map[int]time.Time {
	entries, err := fs.ReadDir(store.root.FS(), imageDirectory(userID, requestID))
	if err != nil {
		return nil
	}
	deadlines := make(map[int]time.Time, len(entries))
	now := store.now()
	for _, entry := range entries {
		index, err := strconv.Atoi(entry.Name())
		if err != nil || index <= 0 {
			continue
		}
		info, err := entry.Info()
		if err == nil && imageAvailable(info, now) {
			deadlines[index] = info.ModTime().UTC().Add(imageLifetime)
		}
	}
	return deadlines
}

// OpenImage checks the opened file's deadline even when a recent listing showed
// the image. The caller closes the reader after the download finishes.
func (store *LocalImageStore) OpenImage(userID int64, requestID string, index int) (io.ReadSeekCloser, error) {
	name := filepath.Join(imageDirectory(userID, requestID), strconv.Itoa(index))
	file, err := store.root.Open(name)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || !imageAvailable(info, store.now()) {
		_ = file.Close()
		return nil, fs.ErrNotExist
	}
	return file, nil
}

// Prune removes expired outputs and stale partial writes across restarts.
// A failure in one request directory leaves other directories eligible for cleanup.
func (store *LocalImageStore) Prune() error {
	dirs, err := fs.ReadDir(store.root.FS(), ".")
	if err != nil {
		return err
	}
	cutoff := store.now().Add(-imageLifetime)
	var firstErr error
	for _, dir := range dirs {
		if !dir.IsDir() {
			continue
		}
		if err := store.pruneDirectory(dir, cutoff); err != nil && !errors.Is(err, fs.ErrNotExist) && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// pruneDirectory keeps fresh files and directories that a writer just created.
func (store *LocalImageStore) pruneDirectory(dir fs.DirEntry, cutoff time.Time) error {
	entries, err := fs.ReadDir(store.root.FS(), dir.Name())
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		info, err := dir.Info()
		if err != nil || info.ModTime().After(cutoff) {
			return err
		}
	}
	keep := false
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.ModTime().After(cutoff) {
			keep = true
			continue
		}
		if err := store.root.Remove(filepath.Join(dir.Name(), entry.Name())); err != nil {
			return err
		}
	}
	if !keep {
		return store.root.Remove(dir.Name())
	}
	return nil
}

// imageDirectory turns the actor and request into a single safe path component.
func imageDirectory(userID int64, requestID string) string {
	key := strconv.FormatInt(userID, 10) + ":" + requestID
	return fmt.Sprintf("%x", sha256.Sum256([]byte(key)))
}

// imageAvailable excludes empty files and the exact expiration instant.
func imageAvailable(info fs.FileInfo, now time.Time) bool {
	return info.Mode().IsRegular() && info.Size() > 0 && now.Before(info.ModTime().Add(imageLifetime))
}
