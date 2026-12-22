// Package work creates the temporary directories of lean-media. A directory
// stays locked while its process uses it, so the next start can remove what
// an ended process left behind without touching the directories of another.
package work

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// minAge protects a directory between its creation and its lock.
const minAge = time.Minute

// Dir is a locked temporary directory.
type Dir struct {
	lock *os.File
	Path string
}

// New creates a directory with a unique name below parent, os.TempDir() if
// empty, and locks it.
func New(parent, prefix string) (*Dir, error) {
	if parent == "" {
		parent = os.TempDir()
	}
	if err := os.MkdirAll(parent, 0o750); err != nil {
		return nil, fmt.Errorf("work: %w", err)
	}
	path, err := os.MkdirTemp(parent, prefix)
	if err != nil {
		return nil, fmt.Errorf("work: %w", err)
	}
	lock, err := os.Open(filepath.Clean(path))
	if err == nil {
		err = flock(lock, syscall.LOCK_EX|syscall.LOCK_NB)
		if err != nil {
			_ = lock.Close()
		}
	}
	if err != nil {
		_ = os.RemoveAll(path)
		return nil, fmt.Errorf("work: %w", err)
	}

	return &Dir{Path: path, lock: lock}, nil
}

// Close removes the directory, if it still exists, and releases its lock.
func (d *Dir) Close() error {
	err := os.RemoveAll(d.Path)
	if closeErr := d.lock.Close(); err == nil {
		err = closeErr
	}

	return err
}

// Sweep removes the directories below parent whose names start with prefix
// and that no process holds, and returns how many it removed.
func Sweep(parent, prefix string) (int, error) {
	entries, err := os.ReadDir(parent)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("work: %w", err)
	}
	removed := 0
	for _, e := range entries {
		info, infoErr := e.Info()
		if !e.IsDir() || !strings.HasPrefix(e.Name(), prefix) || infoErr != nil || time.Since(info.ModTime()) < minAge {
			continue
		}
		path := filepath.Join(parent, e.Name())
		dir, openErr := os.Open(filepath.Clean(path))
		if openErr != nil {
			continue
		}
		if flock(dir, syscall.LOCK_EX|syscall.LOCK_NB) == nil && os.RemoveAll(path) == nil {
			removed++
		}
		_ = dir.Close()
	}

	return removed, nil
}

// flock locks a file with the advisory lock of the operating system.
func flock(f *os.File, how int) error {
	conn, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var lockErr error
	if err := conn.Control(func(fd uintptr) { lockErr = syscall.Flock(int(fd), how) }); err != nil {
		return err
	}

	return lockErr
}
