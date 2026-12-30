package client

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Hooks and the hub replace small files that other processes may be reading.
func TestReplaceFileWhileItIsRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.json")
	if err := ReplaceFile(path, []byte("old")); err != nil {
		t.Fatal(err)
	}
	reader, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(50 * time.Millisecond)
		reader.Close()
	}()
	if err := ReplaceFile(path, []byte("new")); err != nil {
		t.Fatalf("while someone read it: %v", err)
	}
	if data, _ := os.ReadFile(path); string(data) != "new" {
		t.Fatalf("it holds %q", data)
	}
}
