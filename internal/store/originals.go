package store

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// OriginalName is the name of every uploaded file: the store does not learn
// the name the file has at its project.
const OriginalName = "original"

// Original is an uploaded file with the time of its arrival.
type Original struct {
	Arrived time.Time
	SHA256  string
	Bytes   int64
}

// Project returns the store of a project, a directory of its own in this one.
// The caller has checked the name.
func (s Store) Project(name string) Store {
	return Store{Dir: filepath.Join(s.projectsDir(), name)}
}

func (s Store) projectsDir() string {
	return filepath.Join(s.Dir, "projects")
}

// Projects returns the names of the projects with a directory in the store.
func (s Store) Projects() ([]string, error) {
	entries, err := readDir(s.projectsDir())
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}

	return names, nil
}

// ValidHash is true for the SHA-256 of a medium as the store names it.
func ValidHash(sha string) bool {
	return hexName.MatchString(sha)
}

func (s Store) originalsDir() string {
	return filepath.Join(s.Dir, "originals")
}

// OriginalPath returns the path of an original, whether it exists or not.
func (s Store) OriginalPath(sha string) (string, error) {
	if !ValidHash(sha) {
		return "", fmt.Errorf("original %q: %w", sha, ErrNotFound)
	}

	return filepath.Join(s.originalsDir(), sha, OriginalName), nil
}

// HasOriginal is true if the original has arrived and not gone yet.
func (s Store) HasOriginal(sha string) bool {
	path, err := s.OriginalPath(sha)
	if err != nil {
		return false
	}
	_, err = os.Stat(path)

	return err == nil
}

// InstallOriginal moves the directory of a complete upload, which holds the
// file under OriginalName, into place. An original that is there already
// stays, and created is false.
func (s Store) InstallOriginal(sha, staged string, arrived time.Time) (created bool, err error) {
	path, err := s.OriginalPath(sha)
	if err != nil {
		return false, err
	}
	if chErr := os.Chtimes(filepath.Join(staged, OriginalName), arrived, arrived); chErr != nil {
		return false, fmt.Errorf("store: %w", chErr)
	}
	if mkErr := os.MkdirAll(s.originalsDir(), dirMode); mkErr != nil {
		return false, fmt.Errorf("store: %w", mkErr)
	}
	if s.HasOriginal(sha) {
		return false, nil
	}
	if err := os.Rename(staged, filepath.Dir(path)); err != nil {
		return false, fmt.Errorf("store: %w", err)
	}

	return true, nil
}

// RemoveOriginal removes an original; a missing one is fine.
func (s Store) RemoveOriginal(sha string) error {
	path, err := s.OriginalPath(sha)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(filepath.Dir(path)); err != nil {
		return fmt.Errorf("store: %w", err)
	}

	return nil
}

// Originals returns every original of the store.
func (s Store) Originals() ([]Original, error) {
	entries, err := readDir(s.originalsDir())
	if err != nil {
		return nil, err
	}
	originals := make([]Original, 0, len(entries))
	for _, e := range entries {
		info, statErr := os.Stat(filepath.Join(s.originalsDir(), e.Name(), OriginalName))
		if !ValidHash(e.Name()) || statErr != nil {
			continue
		}
		originals = append(originals, Original{SHA256: e.Name(), Bytes: info.Size(), Arrived: info.ModTime()})
	}

	return originals, nil
}

// ExpireAbandoned removes everything untouched since before from a store no
// service works on any more, its unfinished jobs and originals included.
func (s Store) ExpireAbandoned(before time.Time) error {
	originals, err := s.Originals()
	if err != nil {
		return err
	}
	for _, o := range originals {
		if o.Arrived.Before(before) {
			if removeErr := s.RemoveOriginal(o.SHA256); removeErr != nil {
				return removeErr
			}
		}
	}

	return s.expire(before, true)
}

// block is the space a file takes at least on common file systems.
const block = 4096

// ResultBytes returns the space that analyses and results take, each file
// rounded up to whole blocks.
func (s Store) ResultBytes() (int64, error) {
	var total int64
	err := filepath.WalkDir(filepath.Join(s.Dir, "media"), func(_ string, e fs.DirEntry, err error) error {
		if err == nil {
			var info fs.FileInfo
			if info, err = e.Info(); err == nil {
				total += (info.Size() + block - 1) / block * block
			}
		}
		if errors.Is(err, fs.ErrNotExist) {
			return nil // removed meanwhile
		}

		return err
	})
	if err != nil {
		return 0, fmt.Errorf("store: %w", err)
	}

	return total, nil
}

// readDir lists a directory; a missing one is empty.
func readDir(dir string) ([]os.DirEntry, error) {
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("store: %w", err)
	}

	return entries, nil
}
