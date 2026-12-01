//go:build unix

package engine

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestReadHashFIFO: a FIFO a test stat'ed or opened is not opened to hash
// it (a read would block with no writer): its kind counts.
func TestReadHashFIFO(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "fifo"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := &engine{root: dir, snap: newSnapshot(), next: newSnapshot()}
	if e.readHash("stat:fifo") == "missing" || e.readHash("file:fifo") == "missing" {
		t.Error("a FIFO")
	}
}

// TestFileHashFIFO: a FIFO among the files hashed (in testdata) is hashed
// by its kind, not read: a read blocks until someone writes.
func TestFileHashFIFO(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(path, 0o644); err != nil {
		t.Fatal(err)
	}
	e := &engine{root: dir, snap: newSnapshot(), next: newSnapshot()}
	done := make(chan error, 1)
	go func() {
		_, err := e.fileHash(path)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("fileHash blocked on a FIFO")
	}
}
