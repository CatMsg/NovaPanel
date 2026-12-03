package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func runNovasFunction(t *testing.T, name string) string {
	t.Helper()
	source, err := os.ReadFile("../runNovas.sh")
	if err != nil {
		t.Fatal(err)
	}
	pattern := regexp.MustCompile(`(?ms)^` + regexp.QuoteMeta(name) + `\(\) \{\n.*?^\}`)
	function := pattern.Find(source)
	if len(function) == 0 {
		t.Fatalf("could not find %s function in runNovas.sh", name)
	}
	return string(function)
}

func TestRunNovasBuildFailureDoesNotStopRunningPanel(t *testing.T) {
	root := t.TempDir()
	statePath := filepath.Join(root, "state")
	logPath := filepath.Join(root, ".runNovas.log")
	if err := os.WriteFile(logPath, []byte("previous panel log\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	build := "#!/bin/sh\nprintf 'build\\n' >> \"$STATE\"\nexit 17\n"
	if err := os.WriteFile(filepath.Join(root, "build.sh"), []byte(build), 0o700); err != nil {
		t.Fatal(err)
	}
	harness := `#!/bin/sh
set -e
SCRIPT_DIR="$TEST_ROOT"
LOG_FILE="$TEST_ROOT/.runNovas.log"
PID_FILE="$TEST_ROOT/.runNovas.pid"
stop_existing_novas() { printf 'stop\n' >> "$STATE"; }
archive_log() { printf 'archive\n' >> "$STATE"; }
` + runNovasFunction(t, "start_novas") + `
start_novas
`
	command := exec.Command("sh", "-c", harness)
	command.Env = append(os.Environ(), "TEST_ROOT="+root, "STATE="+statePath)
	output, err := command.CombinedOutput()
	if err == nil {
		t.Fatalf("failed build unexpectedly started; output=%s", output)
	}
	exitErr, ok := err.(*exec.ExitError)
	if !ok || exitErr.ExitCode() != 17 {
		t.Fatalf("build failure status = %v, output=%s", err, output)
	}
	state, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(state)) != "build" {
		t.Fatalf("startup actions after failed build = %q, want only build", state)
	}
	log, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(log) != "previous panel log\n" {
		t.Fatalf("failed startup changed previous log: %q", log)
	}
}

func TestRunNovasArchivesPreviousLogsWithoutOverwriting(t *testing.T) {
	root := t.TempDir()
	logPath := filepath.Join(root, ".runNovas.log")
	archive := runNovasFunction(t, "archive_log")
	archiveCurrentLog := func() {
		t.Helper()
		harness := `#!/bin/sh
set -e
SCRIPT_DIR="$TEST_ROOT"
LOG_FILE="$TEST_ROOT/.runNovas.log"
` + archive + `
archive_log
`
		command := exec.Command("sh", "-c", harness)
		command.Env = append(os.Environ(), "TEST_ROOT="+root)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("archive log: %v\n%s", err, output)
		}
	}

	for index, message := range []string{"first run log\n", "second run log\n"} {
		if err := os.WriteFile(logPath, []byte(message), 0o600); err != nil {
			t.Fatal(err)
		}
		archiveCurrentLog()
		current, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		if len(current) != 0 {
			t.Fatalf("current log after archive = %q, want empty", current)
		}
		archives, err := filepath.Glob(logPath + ".*")
		if err != nil {
			t.Fatal(err)
		}
		if len(archives) != index+1 {
			t.Fatalf("archives = %d, want %d", len(archives), index+1)
		}
		found := false
		for _, path := range archives {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			found = found || string(data) == message
		}
		if !found {
			t.Fatalf("archives do not retain %q", message)
		}
	}
}

func TestRunNovasHelpMatchesBuildBeforeStopBehavior(t *testing.T) {
	source, err := os.ReadFile("../runNovas.sh")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(source), "restart    build first, then stop the old process and start") {
		t.Fatal("restart help must describe build-before-stop behavior")
	}
	if !strings.Contains(string(source), "NOVAS_DEVELOPMENT_ENABLE_DATA_PLANE=1") {
		t.Fatal("help must document the explicit opt-in for development data-plane startup")
	}
}
