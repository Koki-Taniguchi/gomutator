//go:build unix

package engine

import (
	"path/filepath"
	"syscall"
	"testing"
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
