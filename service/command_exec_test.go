package service

import (
	"strings"
	"testing"
	"time"
)

func TestRunCommandOutputCapsCombinedOutput(t *testing.T) {
	output, err := runCommandOutput(5*time.Second, "sh", "-c", "dd if=/dev/zero bs=2097152 count=1 2>/dev/null")
	if err == nil || !strings.Contains(err.Error(), "output exceeded 1048576-byte limit") {
		t.Fatalf("oversized command error = %v, want output-limit error", err)
	}
	if len(output) != maxExternalCommandOutputBytes {
		t.Fatalf("captured output length = %d, want %d", len(output), maxExternalCommandOutputBytes)
	}
}

func TestRunCommandOutputStopsProcessWhenOutputLimitIsExceeded(t *testing.T) {
	started := time.Now()
	output, err := runCommandOutput(5*time.Second, "sh", "-c", "while :; do printf 0123456789abcdef; done")
	if err == nil || !strings.Contains(err.Error(), "output exceeded 1048576-byte limit") {
		t.Fatalf("unbounded command output error = %v, want immediate output-limit error", err)
	}
	if elapsed := time.Since(started); elapsed >= 4*time.Second {
		t.Fatalf("command ran for %s after exceeding the output cap", elapsed)
	}
	if len(output) != maxExternalCommandOutputBytes {
		t.Fatalf("captured output length = %d, want %d", len(output), maxExternalCommandOutputBytes)
	}
}

func TestRunCommandOutputCombinesStdoutAndStderr(t *testing.T) {
	output, err := runCommandOutput(5*time.Second, "sh", "-c", "printf stdout; printf stderr >&2")
	if err != nil {
		t.Fatalf("run command: %v", err)
	}
	if !strings.Contains(string(output), "stdout") || !strings.Contains(string(output), "stderr") {
		t.Fatalf("combined output = %q, want stdout and stderr", output)
	}
}
