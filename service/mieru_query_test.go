package service

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestRunMitaQueryCapsCombinedOutput(t *testing.T) {
	output, err := runMitaQueryWithContext(
		context.Background(),
		5*time.Second,
		"head",
		"unused.sock",
		nil,
		"-c",
		fmt.Sprint(mieruQueryOutputLimit+1),
		"/dev/zero",
	)
	if err == nil || !strings.Contains(err.Error(), "mita output exceeded") {
		t.Fatalf("oversized Mieru query error = %v, want output-limit error", err)
	}
	if len(output) != mieruQueryOutputLimit {
		t.Fatalf("captured output length = %d, want %d", len(output), mieruQueryOutputLimit)
	}
}

func TestRunMitaQueryCombinesStdoutAndStderr(t *testing.T) {
	output, err := runMitaQueryWithContext(
		context.Background(),
		5*time.Second,
		"sh",
		"unused.sock",
		nil,
		"-c",
		"printf response; printf warning >&2",
	)
	if err != nil {
		t.Fatalf("run query: %v", err)
	}
	if string(output) != "responsewarning" {
		t.Fatalf("combined output = %q, want stdout and stderr", output)
	}
}

func TestRunMitaQueryHonorsTimeout(t *testing.T) {
	started := time.Now()
	_, err := runMitaQueryWithContext(
		context.Background(),
		100*time.Millisecond,
		"sh",
		"unused.sock",
		nil,
		"-c",
		"sleep 5",
	)
	if err == nil || !strings.Contains(err.Error(), "deadline exceeded") {
		t.Fatalf("query error = %v, want timeout", err)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("query took %s after timeout", elapsed)
	}
}
