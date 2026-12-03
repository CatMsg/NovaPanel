package service

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

func TestTailLinesKeepsLatestEntries(t *testing.T) {
	lines := tailLines([]byte("one\ntwo\nthree\nfour\n"), 2)
	if got, want := strings.Join(lines, ","), "three,four"; got != want {
		t.Fatalf("tailLines() = %q, want %q", got, want)
	}
}

func TestTailLinesEmptyLimit(t *testing.T) {
	lines := tailLines([]byte("one\n"), 0)
	if len(lines) != 0 {
		t.Fatalf("tailLines() returned %d lines, want 0", len(lines))
	}
}

func TestTailLinesTruncatesLongUTF8Line(t *testing.T) {
	line := strings.Repeat("界", updateLogLineLimit)
	lines := tailLines([]byte(line), 1)
	if len(lines) != 1 {
		t.Fatalf("tailLines() returned %d lines, want 1", len(lines))
	}
	if len(lines[0]) > updateLogLineLimit {
		t.Fatalf("line length = %d, exceeds limit %d", len(lines[0]), updateLogLineLimit)
	}
	if !utf8.ValidString(lines[0]) {
		t.Fatal("truncated line is not valid UTF-8")
	}
	if !strings.HasSuffix(lines[0], "...[truncated]") {
		t.Fatalf("truncated line missing marker: %q", lines[0][len(lines[0])-32:])
	}
}

func TestReadUpdateLogTailReadsNewestBytes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "update.log")
	content := strings.Repeat("old\n", updateLogReadLimit/4+1) + "latest-one\nlatest-two\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	lines, err := readUpdateLogTail(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) < 2 {
		t.Fatalf("tail returned %d lines, want at least two", len(lines))
	}
	if got, want := strings.Join(lines[len(lines)-2:], ","), "latest-one,latest-two"; got != want {
		t.Fatalf("last log lines = %q, want %q", got, want)
	}
}

func TestReadUpdateLogTailCapsSingleLongLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "update.log")
	content := strings.Repeat("x", updateLogReadLimit+updateLogLineLimit) + "END"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	lines, err := readUpdateLogTail(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 1 || len(lines[0]) > updateLogLineLimit {
		t.Fatalf("tail returned %d lines; line length %d", len(lines), func() int {
			if len(lines) == 0 {
				return 0
			}
			return len(lines[0])
		}())
	}
	if !strings.HasPrefix(lines[0], updateLogTruncatedMarker) || !strings.HasSuffix(lines[0], "END") {
		t.Fatalf("long line should retain truncation marker and newest suffix: %q", lines[0])
	}
}

func TestReadUpdateStateFileBoundsAndRejectsNonRegularFiles(t *testing.T) {
	dir := t.TempDir()
	validPath := filepath.Join(dir, "update.status")
	if err := os.WriteFile(validPath, []byte("state=success\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := readUpdateStateFile(validPath, updateStatusReadLimit); err != nil || string(got) != "state=success\n" {
		t.Fatalf("read valid update state = %q, %v", got, err)
	}

	largePath := filepath.Join(dir, "large.status")
	if err := os.WriteFile(largePath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(largePath, updateStatusReadLimit+1); err != nil {
		t.Fatal(err)
	}
	if _, err := readUpdateStateFile(largePath, updateStatusReadLimit); err == nil {
		t.Fatal("oversized update state was accepted")
	}

	linkPath := filepath.Join(dir, "linked.status")
	if err := os.Symlink(validPath, linkPath); err != nil {
		t.Fatal(err)
	}
	if _, err := readUpdateStateFile(linkPath, updateStatusReadLimit); err == nil {
		t.Fatal("symlink update state was accepted")
	}

	fifoPath := filepath.Join(dir, "update.fifo")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatal(err)
	}
	readDone := make(chan error, 1)
	go func() {
		_, err := readUpdateStateFile(fifoPath, updateStatusReadLimit)
		readDone <- err
	}()
	select {
	case err := <-readDone:
		if err == nil {
			t.Fatal("FIFO update state was accepted")
		}
	case <-time.After(time.Second):
		t.Fatal("opening FIFO update state blocked")
	}
}

func TestReadUpdateLogTailRejectsFIFOWithoutBlocking(t *testing.T) {
	fifoPath := filepath.Join(t.TempDir(), "update.log.fifo")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatal(err)
	}
	readDone := make(chan error, 1)
	go func() {
		_, err := readUpdateLogTail(fifoPath)
		readDone <- err
	}()
	select {
	case err := <-readDone:
		if err == nil {
			t.Fatal("FIFO update log was accepted")
		}
	case <-time.After(time.Second):
		t.Fatal("opening FIFO update log blocked")
	}
}

func TestGetUpdateStatusRejectsOversizedStatusFile(t *testing.T) {
	statusPath := filepath.Join(t.TempDir(), "update.status")
	if err := os.WriteFile(statusPath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(statusPath, updateStatusReadLimit+1); err != nil {
		t.Fatal(err)
	}
	if _, err := getUpdateStatusFromFiles(statusPath, filepath.Join(t.TempDir(), "update.pid"), filepath.Join(t.TempDir(), "update.log")); err == nil {
		t.Fatal("oversized update status did not fail closed")
	}
}

func TestSystemdUnitActive(t *testing.T) {
	writeSystemctl := func(t *testing.T, body string) {
		t.Helper()
		dir := t.TempDir()
		path := filepath.Join(dir, "systemctl")
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatalf("write fake systemctl: %v", err)
		}
		t.Setenv("PATH", dir)
	}

	t.Run("active unit", func(t *testing.T) {
		writeSystemctl(t, `
[ "$1" = "is-active" ] && [ "$2" = "--quiet" ] && [ "$3" = "novas-update" ] || exit 2
exit 0
`)
		if !systemdUnitActive("novas-update", time.Second) {
			t.Fatal("expected active systemd unit")
		}
	})

	t.Run("inactive unit", func(t *testing.T) {
		writeSystemctl(t, `exit 3
`)
		if systemdUnitActive("novas-update", time.Second) {
			t.Fatal("inactive systemd unit reported as active")
		}
	})

	t.Run("hung systemctl is bounded", func(t *testing.T) {
		writeSystemctl(t, `exec /bin/sleep 5
`)
		started := time.Now()
		if systemdUnitActive("novas-update", 75*time.Millisecond) {
			t.Fatal("timed-out systemd probe reported as active")
		}
		if elapsed := time.Since(started); elapsed > time.Second {
			t.Fatalf("systemd probe exceeded timeout bound: %s", elapsed)
		}
	})

	t.Run("empty unit is rejected", func(t *testing.T) {
		if systemdUnitActive(" ", time.Second) {
			t.Fatal("empty unit reported as active")
		}
	})

	t.Run("unknown unit is rejected", func(t *testing.T) {
		if systemdUnitActive("--help", time.Second) {
			t.Fatal("unexpected unit reported as active")
		}
	})
}
