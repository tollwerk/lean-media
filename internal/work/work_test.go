package work_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"code.tollwerk.net/joschi-kuphal/lean-media/internal/work"
)

func age(t *testing.T, path string) {
	t.Helper()
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
}

func TestCloseRemovesTheDirectory(t *testing.T) {
	d, err := work.New(t.TempDir(), "job-")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d.Path, "file"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(d.Path); !os.IsNotExist(err) {
		t.Fatalf("directory still there: %v", err)
	}
}

func TestSweepRemovesOnlyDirectoriesNoProcessHolds(t *testing.T) {
	parent := t.TempDir()
	held, err := work.New(parent, "job-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	left := filepath.Join(parent, "job-left")
	young := filepath.Join(parent, "job-young")
	other := filepath.Join(parent, "other")
	for _, dir := range []string{left, young, other} {
		if mkErr := os.Mkdir(dir, 0o750); mkErr != nil {
			t.Fatal(mkErr)
		}
	}
	for _, dir := range []string{held.Path, left, other} {
		age(t, dir)
	}
	removed, err := work.Sweep(parent, "job-")
	if err != nil || removed != 1 {
		t.Fatalf("removed %d, %v", removed, err)
	}
	for dir, want := range map[string]bool{held.Path: true, left: false, young: true, other: true} {
		if _, err := os.Stat(dir); (err == nil) != want {
			t.Fatalf("%s: exists %v, want %v", dir, err == nil, want)
		}
	}
	if n, err := work.Sweep(filepath.Join(parent, "missing"), ""); n != 0 || err != nil {
		t.Fatalf("missing parent: %d, %v", n, err)
	}
}

func TestNewFailsWithoutAParent(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := work.New(file, ""); err == nil {
		t.Fatal("no error below a file")
	}
}
