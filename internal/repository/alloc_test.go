package repository

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// allocated returns the bytes fn allocates (garbage included).
func allocated(fn func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	fn()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// TestReadArtifact_TextReadAllocatesItsSize (#80): capturing a text file's
// source allocates about the file's size once, not a growing buffer plus a
// string copy (about 3 times the size).
func TestReadArtifact_TextReadAllocatesItsSize(t *testing.T) {
	const size = 64 << 20
	p := filepath.Join(t.TempDir(), "data.csv")
	if err := os.WriteFile(p, []byte(strings.Repeat("abcdefghij,0123456789\n", size/22)), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	var art struct{ n int }
	got := allocated(func() {
		a, err := readArtifact(p, info, "data.csv", true)
		if err != nil {
			t.Fatal(err)
		}
		art.n = len(a.Source)
	})
	if art.n != int(info.Size()) {
		t.Fatalf("source has %d bytes, want %d", art.n, info.Size())
	}
	if limit := uint64(float64(info.Size()) * 1.25); got > limit {
		t.Errorf("text read allocated %d MB for a %d MB file; want at most %d MB (one copy)", got>>20, info.Size()>>20, limit>>20)
	}
}

// TestDiscover_ReusesTheCopyBuffer (#79): discovery of many small files does
// not allocate a new 32 KB copy buffer for each file.
func TestDiscover_ReusesTheCopyBuffer(t *testing.T) {
	root := t.TempDir()
	const files = 500
	for i := range files {
		if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("f%03d.txt", i)), []byte("small file\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := allocated(func() {
		if _, err := Discover(root, Options{}); err != nil {
			t.Fatal(err)
		}
	})
	if limit := uint64(files * 32 << 10 / 4); got > limit {
		t.Errorf("discovery of %d small files allocated %d KB; want under %d KB (no 32 KB buffer per file)", files, got>>10, limit>>10)
	}
}

// TestReadText_ChangedDuringReadIsRefused: the text read hashes what it reads.
// If that is not what the first pass hashed, the file changed in between and
// its text is not captured.
func TestReadText_ChangedDuringReadIsRefused(t *testing.T) {
	first := sha256.Sum256([]byte("port: 8080\n"))
	if _, err := readText(strings.NewReader("port: 9090\n"), 11, first[:], nil); err == nil {
		t.Error("a file that changed between the hash and the text read was captured")
	}
	text, err := readText(strings.NewReader("port: 8080\n"), 11, first[:], nil)
	if err != nil || text != "port: 8080\n" {
		t.Errorf("unchanged file: text %q, err %v", text, err)
	}
}
