package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestGoTestPackagesFailsWhenPackageEnumerationPartiallyFails(t *testing.T) {
	workDir := t.TempDir()
	binDir := filepath.Join(workDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	callLog := filepath.Join(workDir, "go-calls.log")
	mockGo := `#!/bin/sh
printf '%s\n' "$*" >> "$GO_CALL_LOG"
case "$*" in
  'list ./...')
    printf '%s\n' 'github.com/CatMsg/NovaPanel/partial'
    exit 17
    ;;
  *)
    echo "unexpected go invocation after failed package enumeration: $*" >&2
    exit 99
    ;;
esac
`
	if err := os.WriteFile(filepath.Join(binDir, "go"), []byte(mockGo), 0o755); err != nil {
		t.Fatal(err)
	}

	command := exec.Command("bash", "go-test-packages.sh")
	command.Env = append(os.Environ(), "PATH="+binDir+":"+os.Getenv("PATH"), "GO_CALL_LOG="+callLog)
	output, err := command.CombinedOutput()
	if err == nil {
		t.Fatalf("package test runner accepted a partial go list result: %s", output)
	}
	exitErr, ok := err.(*exec.ExitError)
	if !ok || exitErr.ExitCode() != 17 {
		t.Fatalf("go list failure was not preserved (exit %v): %s", err, output)
	}
	calls, err := os.ReadFile(callLog)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(calls)) != "list ./..." {
		t.Fatalf("test runner continued after partial package enumeration: %q", calls)
	}
}
