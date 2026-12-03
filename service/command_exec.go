package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const (
	externalCommandTimeout        = 12 * time.Second
	maxExternalCommandOutputBytes = 1 << 20
)

type limitedCommandOutput struct {
	mu        sync.Mutex
	buffer    bytes.Buffer
	limit     int
	onLimit   func()
	truncated bool
}

func (o *limitedCommandOutput) Write(p []byte) (int, error) {
	o.mu.Lock()

	n := len(p)
	limit := o.limit
	if limit <= 0 {
		limit = maxExternalCommandOutputBytes
	}
	remaining := limit - o.buffer.Len()
	writeSize := n
	if writeSize > remaining {
		writeSize = remaining
	}
	if writeSize > 0 {
		_, _ = o.buffer.Write(p[:writeSize])
	}
	var onLimit func()
	if writeSize < n && !o.truncated {
		o.truncated = true
		onLimit = o.onLimit
	}
	o.mu.Unlock()
	if onLimit != nil {
		onLimit()
	}
	return n, nil
}

func (o *limitedCommandOutput) snapshot() ([]byte, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]byte(nil), o.buffer.Bytes()...), o.truncated
}

type externalCommandError struct {
	Command string
	Reason  string
	Output  string
	Cause   error
}

func (e *externalCommandError) Error() string {
	parts := []string{e.Command}
	if e.Reason != "" {
		parts = append(parts, e.Reason)
	}
	if e.Output != "" {
		parts = append(parts, e.Output)
	}
	return strings.Join(parts, ": ")
}

func (e *externalCommandError) Unwrap() error {
	return e.Cause
}

func runCommandOutput(timeout time.Duration, name string, args ...string) ([]byte, error) {
	if timeout <= 0 {
		timeout = externalCommandTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, name, args...)
	configureCommandCancellation(cmd)
	outputBuffer := &limitedCommandOutput{onLimit: cancel}
	cmd.Stdout = outputBuffer
	cmd.Stderr = outputBuffer
	err := cmd.Run()
	output, truncated := outputBuffer.snapshot()
	if err == nil && !truncated {
		return output, nil
	}

	trimmed := strings.TrimSpace(string(output))
	command := strings.TrimSpace(strings.Join(append([]string{name}, args...), " "))

	reason := "failed"
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		reason = "timed out"
	case errors.Is(err, exec.ErrNotFound):
		reason = "command not found"
	}
	if truncated {
		if errors.Is(ctx.Err(), context.Canceled) || err == nil {
			if err == nil {
				err = errors.New("command output exceeded capture limit")
			}
			reason = fmt.Sprintf("output exceeded %d-byte limit", maxExternalCommandOutputBytes)
		} else {
			reason += fmt.Sprintf(" (output truncated at %d bytes)", maxExternalCommandOutputBytes)
		}
	}

	return output, &externalCommandError{
		Command: command,
		Reason:  reason,
		Output:  trimmed,
		Cause:   err,
	}
}

func formatExternalCommandError(prefix string, err error) error {
	if err == nil {
		return nil
	}
	var cmdErr *externalCommandError
	if errors.As(err, &cmdErr) {
		return fmt.Errorf("%s: %w", prefix, cmdErr)
	}
	return fmt.Errorf("%s: %w", prefix, err)
}
