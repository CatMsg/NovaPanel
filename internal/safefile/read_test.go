package safefile

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestReadRegularFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(path, []byte("value"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadRegularFile(path, 5)
	if err != nil || string(got) != "value" {
		t.Fatalf("read regular file = %q, %v; want value", got, err)
	}
}

func TestReadRegularFileFollowsSymlink(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target")
	link := filepath.Join(root, "link")
	if err := os.WriteFile(target, []byte("value"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	got, err := ReadRegularFile(link, 5)
	if err != nil || string(got) != "value" {
		t.Fatalf("read symlink = %q, %v; want value", got, err)
	}
}

func TestReadRegularFileRejectsOversizeAndDirectory(t *testing.T) {
	root := t.TempDir()
	large := filepath.Join(root, "large")
	if err := os.WriteFile(large, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(large, 6); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadRegularFile(large, 5); err == nil || !strings.Contains(err.Error(), "exceeds 5 bytes") {
		t.Fatalf("oversized file error = %v", err)
	}
	if _, err := ReadRegularFile(root, 5); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("directory error = %v", err)
	}
}

func TestReadRegularFileRejectsFIFOWithoutBlocking(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.fifo")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		_, err := ReadRegularFile(path, 1024)
		result <- err
	}()
	select {
	case err := <-result:
		if err == nil || !strings.Contains(err.Error(), "regular file") {
			t.Fatalf("FIFO should be rejected as a special file, got %v", err)
		}
	case <-time.After(2 * time.Second):
		writer, openErr := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if openErr == nil {
			_ = writer.Close()
		}
		t.Fatal("reading FIFO blocked instead of rejecting it")
	}
}
