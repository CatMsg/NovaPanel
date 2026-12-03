package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestSetSettingPassesUserValuesAsSingleArguments(t *testing.T) {
	source, err := os.ReadFile("../novas.sh")
	if err != nil {
		t.Fatal(err)
	}
	function := regexp.MustCompile(`(?ms)^set_setting\(\) \{\n.*?^\}`).Find(source)
	if len(function) == 0 {
		t.Fatal("could not find set_setting function")
	}
	function = bytes.Replace(function, []byte("/usr/local/novas/novas setting"), []byte("mock_novas setting"), 1)
	if !bytes.Contains(function, []byte(`"${params[@]}"`)) {
		t.Fatal("setting arguments must be passed as a quoted Bash array")
	}

	capture := filepath.Join(t.TempDir(), "arguments")
	harness := `#!/bin/bash
set -e
mock_novas() { printf '%s\0' "$@" > "$CAPTURE"; }
restart() { :; }
before_show_menu() { :; }
LOGE() { printf '%s\n' "$*" >&2; }
` + string(function) + `
set_setting
`
	command := exec.Command("bash", "-c", harness)
	command.Env = append(os.Environ(), "CAPTURE="+capture)
	command.Stdin = strings.NewReader("2095 -reset\n/panel path\n3100\n/sub path\n")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("run extracted setting menu: %v\n%s", err, output)
	}

	arguments, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSuffix(string(arguments), "\x00"), "\x00")
	want := []string{"setting", "-port", "2095 -reset", "-path", "/panel path", "-subPort", "3100", "-subPath", "/sub path"}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("setting CLI args = %#v, want %#v", got, want)
	}
}

func TestACMEDomainActionsValidateAndPassSingleArguments(t *testing.T) {
	source, err := os.ReadFile("../novas.sh")
	if err != nil {
		t.Fatal(err)
	}
	extract := func(name string) string {
		t.Helper()
		pattern := regexp.MustCompile(`(?ms)^` + regexp.QuoteMeta(name) + `\(\) \{\n.*?^\}`)
		function := pattern.Find(source)
		if len(function) == 0 {
			t.Fatalf("could not find %s function", name)
		}
		return string(function)
	}

	home := t.TempDir()
	acmeDir := filepath.Join(home, ".acme.sh")
	if err := os.MkdirAll(acmeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	capture := filepath.Join(t.TempDir(), "arguments")
	acme := filepath.Join(acmeDir, "acme.sh")
	if err := os.WriteFile(acme, []byte("#!/bin/bash\nprintf '%s\\0' \"$@\" > \"$CAPTURE\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	validate := extract("validate_cf_domain")
	action := extract("run_acme_domain_action")
	harness := "#!/bin/bash\n" +
		"LOGE() { printf '%s\\n' \"$*\" >&2; }\n" +
		validate + "\n" + action + "\n" +
		"run_acme_domain_action \"$1\" \"$2\"\n"

	for _, test := range []struct {
		name string
		args []string
	}{
		{name: "revoke", args: []string{"--revoke", "-d", "example.com"}},
		{name: "renew", args: []string{"--renew", "-d", "example.com", "--force"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			_ = os.Remove(capture)
			command := exec.Command("bash", "-c", harness, "fixture", test.name, "example.com")
			command.Env = append(os.Environ(), "HOME="+home, "CAPTURE="+capture)
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("run ACME action: %v\n%s", err, output)
			}
			gotBytes, err := os.ReadFile(capture)
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Split(strings.TrimSuffix(string(gotBytes), "\x00"), "\x00")
			if strings.Join(got, "\x00") != strings.Join(test.args, "\x00") {
				t.Fatalf("ACME args = %#v, want %#v", got, test.args)
			}
		})
	}

	_ = os.Remove(capture)
	command := exec.Command("bash", "-c", harness, "fixture", "renew", "example.com --force")
	command.Env = append(os.Environ(), "HOME="+home, "CAPTURE="+capture)
	if output, err := command.CombinedOutput(); err == nil {
		t.Fatalf("invalid domain was accepted: %s", output)
	}
	if _, err := os.Stat(capture); !os.IsNotExist(err) {
		t.Fatalf("ACME ran for invalid domain; capture stat error = %v", err)
	}
}

func TestACMEMenuDoesNotReportRevokeSuccessOnFailure(t *testing.T) {
	source, err := os.ReadFile("../novas.sh")
	if err != nil {
		t.Fatal(err)
	}
	extract := func(name string) string {
		t.Helper()
		pattern := regexp.MustCompile(`(?ms)^` + regexp.QuoteMeta(name) + `\(\) \{\n.*?^\}`)
		function := pattern.Find(source)
		if len(function) == 0 {
			t.Fatalf("could not find %s function", name)
		}
		return string(function)
	}

	home := t.TempDir()
	acmeDir := filepath.Join(home, ".acme.sh")
	if err := os.MkdirAll(acmeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	acme := filepath.Join(acmeDir, "acme.sh")
	if err := os.WriteFile(acme, []byte("#!/bin/bash\nexit 7\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	harness := "#!/bin/bash\n" +
		"green= plain=\nLOGI() { printf 'INFO:%s\\n' \"$*\"; }\nLOGE() { printf 'ERROR:%s\\n' \"$*\"; }\n" +
		extract("validate_cf_domain") + "\n" +
		extract("run_acme_domain_action") + "\n" +
		extract("ssl_cert_issue_main") + "\n" +
		"ssl_cert_issue_main\n"
	command := exec.Command("bash", "-c", harness)
	command.Env = append(os.Environ(), "HOME="+home)
	command.Stdin = strings.NewReader("2\nexample.com\n")
	output, err := command.CombinedOutput()
	if err == nil {
		t.Fatalf("menu reported success despite ACME failure:\n%s", output)
	}
	if bytes.Contains(output, []byte("证书已吊销")) {
		t.Fatalf("menu printed revoke success on failure:\n%s", output)
	}
}

func TestUpdateWorkerCleanupCannotDeleteNewerTaskState(t *testing.T) {
	ownerCheck := extractNovasFunction(t, "update_lock_owner_matches")
	cleanup := extractNovasFunction(t, "cleanup_update_worker")

	for _, test := range []struct {
		name       string
		token      string
		wantRemain bool
	}{
		{name: "older worker leaves newer task state intact", token: "old-owner", wantRemain: true},
		{name: "current worker removes its own pointers", token: "current-owner", wantRemain: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			lockDir := filepath.Join(root, "update.lock")
			if err := os.Mkdir(lockDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(lockDir, "owner"), []byte("current-owner\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			pidPath := filepath.Join(root, "update.pid")
			unitPath := filepath.Join(root, "update.unit")
			statusPath := filepath.Join(root, "update.status")
			logPath := filepath.Join(root, "update.log")
			for path, value := range map[string]string{
				pidPath: "new-worker-pid\n", unitPath: "novas-update\n",
				statusPath: "state=running\n", logPath: "new worker output\n",
			} {
				if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			harness := "#!/bin/bash\nset -euo pipefail\n" +
				"NOVAS_UPDATE_STATE_DIR=\"$TEST_ROOT\"\n" +
				"NOVAS_UPDATE_LOCK_DIR=\"$TEST_ROOT/update.lock\"\n" +
				"NOVAS_UPDATE_PID=\"$TEST_ROOT/update.pid\"\n" +
				"NOVAS_UPDATE_UNIT_FILE=\"$TEST_ROOT/update.unit\"\n" +
				"NOVAS_UPDATE_LOCK_TOKEN=\"$TOKEN\"\n" +
				"flock() { :; }\n" +
				ownerCheck + "\n" + cleanup + "\ncleanup_update_worker\n"
			command := exec.Command("bash", "-c", harness)
			command.Env = append(os.Environ(), "TEST_ROOT="+root, "TOKEN="+test.token)
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("cleanup worker state: %v\n%s", err, output)
			}

			_, lockErr := os.Stat(lockDir)
			_, pidErr := os.Stat(pidPath)
			_, unitErr := os.Stat(unitPath)
			if test.wantRemain {
				if lockErr != nil || pidErr != nil || unitErr != nil {
					t.Fatalf("old worker removed newer state: lock=%v pid=%v unit=%v", lockErr, pidErr, unitErr)
				}
			} else if !os.IsNotExist(lockErr) || !os.IsNotExist(pidErr) || !os.IsNotExist(unitErr) {
				t.Fatalf("current worker did not remove owned state: lock=%v pid=%v unit=%v", lockErr, pidErr, unitErr)
			}
			for path, want := range map[string]string{statusPath: "state=running\n", logPath: "new worker output\n"} {
				got, err := os.ReadFile(path)
				if err != nil || string(got) != want {
					t.Fatalf("worker changed durable status file %s: got=%q err=%v", path, got, err)
				}
			}
		})
	}
}

func TestUpdateWorkerRejectsMismatchedOwnerBeforeUpdating(t *testing.T) {
	ownerCheck := extractNovasFunction(t, "update_lock_owner_matches")
	worker := extractNovasFunction(t, "run_update_worker")
	root := t.TempDir()
	lockDir := filepath.Join(root, "update.lock")
	if err := os.Mkdir(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lockDir, "owner"), []byte("new-owner\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	updateMarker := filepath.Join(root, "update-ran")
	harness := "#!/bin/bash\n" +
		"NOVAS_UPDATE_STATE_DIR=\"$TEST_ROOT\"\nNOVAS_UPDATE_LOCK_DIR=\"$TEST_ROOT/update.lock\"\n" +
		"NOVAS_UPDATE_LOCK_TOKEN=old-owner\nNOVAS_UPDATE_LOG=\"$TEST_ROOT/update.log\"\n" +
		"LOGE() { printf '%s\\n' \"$*\" >&2; }\n" +
		"write_update_status() { :; }\n" +
		"update() { : > \"$UPDATE_MARKER\"; }\n" + ownerCheck + "\n" + worker + "\n" +
		"run_update_worker >/dev/null 2>&1; printf '%s' \"$?\"\n"
	command := exec.Command("bash", "-c", harness)
	command.Env = append(os.Environ(), "TEST_ROOT="+root, "UPDATE_MARKER="+updateMarker)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("run mismatched worker check: %v\n%s", err, output)
	}
	if strings.TrimSpace(string(output)) != "1" {
		t.Fatalf("mismatched worker status = %q, want 1", output)
	}
	if _, err := os.Stat(updateMarker); !os.IsNotExist(err) {
		t.Fatalf("worker ran despite stale ownership; stat error = %v", err)
	}
}

func TestBackgroundUpdatePassesGeneratedOwnerTokenToWorker(t *testing.T) {
	start := extractNovasFunction(t, "start_background_update")
	prepare := extractNovasFunction(t, "prepare_update_state_dir")
	root := t.TempDir()
	binDir := filepath.Join(root, "bin")
	if err := os.Mkdir(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	capture := filepath.Join(root, "systemd-run-args")
	systemdRun := filepath.Join(binDir, "systemd-run")
	if err := os.WriteFile(systemdRun, []byte("#!/bin/sh\nprintf '%s\\0' \"$@\" > \"$CAPTURE\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(root, "state")
	if err := os.Mkdir(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	harness := "#!/bin/bash\nset -euo pipefail\n" +
		"NOVAS_UPDATE_STATE_DIR=\"$STATE_DIR\"\n" +
		"NOVAS_UPDATE_LOG=\"$STATE_DIR/update.log\"\n" +
		"NOVAS_UPDATE_STATUS=\"$STATE_DIR/update.status\"\n" +
		"NOVAS_UPDATE_PID=\"$STATE_DIR/update.pid\"\n" +
		"NOVAS_UPDATE_LOCK_DIR=\"$STATE_DIR/update.lock\"\n" +
		"NOVAS_UPDATE_UNIT_FILE=\"$STATE_DIR/update.unit\"\n" +
		"NOVAS_UPDATE_RUN_ID=test-run-id\n" +
		"flock() { :; }\n" +
		"LOGI() { :; }\nLOGE() { printf '%s\\n' \"$*\" >&2; }\n" +
		"write_update_status() { printf 'state=%s\\nmessage=%s\\n' \"$1\" \"$2\" > \"$NOVAS_UPDATE_STATUS\"; }\n" +
		prepare + "\n" + start + "\nstart_background_update\n"
	command := exec.Command("bash", "-c", harness)
	command.Env = commandEnvWithPath(binDir+":"+os.Getenv("PATH"), "STATE_DIR="+stateDir, "CAPTURE="+capture)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("launch background update: %v\n%s", err, output)
	}

	ownerBytes, err := os.ReadFile(filepath.Join(stateDir, "update.lock", "owner"))
	if err != nil {
		t.Fatal(err)
	}
	owner := strings.TrimSpace(string(ownerBytes))
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(owner) {
		t.Fatalf("generated update owner token is invalid: %q", owner)
	}
	argsBytes, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSuffix(string(argsBytes), "\x00"), "\x00")
	wantTokenArg := "--setenv=NOVAS_UPDATE_LOCK_TOKEN=" + owner
	foundToken := false
	for _, arg := range args {
		if arg == wantTokenArg {
			foundToken = true
			break
		}
	}
	if !foundToken {
		t.Fatalf("systemd worker args do not include lock owner token %q: %#v", wantTokenArg, args)
	}
	pid, err := os.ReadFile(filepath.Join(stateDir, "update.pid"))
	if err != nil || string(pid) != "systemd:novas-update\n" {
		t.Fatalf("update PID record = %q, %v", pid, err)
	}
}

func TestBackgroundUpdateFallbackPassesOwnerAndClosesLaunchLockFD(t *testing.T) {
	start := extractNovasFunction(t, "start_background_update")
	prepare := extractNovasFunction(t, "prepare_update_state_dir")
	root := t.TempDir()
	binDir := filepath.Join(root, "bin")
	if err := os.Mkdir(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "systemd-run"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	capture := filepath.Join(root, "fallback-worker-env")
	stateDir := filepath.Join(root, "state")
	if err := os.Mkdir(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	harness := "#!/bin/bash\nset -euo pipefail\n" +
		"NOVAS_UPDATE_STATE_DIR=\"$STATE_DIR\"\n" +
		"NOVAS_UPDATE_LOG=\"$STATE_DIR/update.log\"\n" +
		"NOVAS_UPDATE_STATUS=\"$STATE_DIR/update.status\"\n" +
		"NOVAS_UPDATE_PID=\"$STATE_DIR/update.pid\"\n" +
		"NOVAS_UPDATE_LOCK_DIR=\"$STATE_DIR/update.lock\"\n" +
		"NOVAS_UPDATE_UNIT_FILE=\"$STATE_DIR/update.unit\"\n" +
		"flock() { :; }\n" +
		"nohup() { printf '%s\\n' \"$NOVAS_UPDATE_LOCK_TOKEN\" > \"$CAPTURE\"; if { : >&8; } 2>/dev/null; then printf 'fd8=open\\n' >> \"$CAPTURE\"; else printf 'fd8=closed\\n' >> \"$CAPTURE\"; fi; }\n" +
		"LOGI() { :; }\nLOGE() { printf '%s\\n' \"$*\" >&2; }\n" +
		"write_update_status() { :; }\n" + prepare + "\n" + start + "\nstart_background_update\nsleep 0.05\n"
	command := exec.Command("bash", "-c", harness)
	command.Env = commandEnvWithPath(binDir+":"+os.Getenv("PATH"), "STATE_DIR="+stateDir, "CAPTURE="+capture)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("launch fallback updater: %v\n%s", err, output)
	}
	ownerBytes, err := os.ReadFile(filepath.Join(stateDir, "update.lock", "owner"))
	if err != nil {
		t.Fatal(err)
	}
	captureBytes, err := os.ReadFile(capture)
	if err != nil {
		logBytes, _ := os.ReadFile(filepath.Join(stateDir, "update.log"))
		pidBytes, _ := os.ReadFile(filepath.Join(stateDir, "update.pid"))
		t.Fatalf("read fallback worker capture: %v; output=%q update log=%q pid=%q", err, output, logBytes, pidBytes)
	}
	parts := strings.Split(strings.TrimSpace(string(captureBytes)), "\n")
	if len(parts) != 2 || parts[0] != strings.TrimSpace(string(ownerBytes)) || parts[1] != "fd8=closed" {
		t.Fatalf("fallback environment/descriptor = %#v; owner=%q", parts, ownerBytes)
	}
	pid, err := os.ReadFile(filepath.Join(stateDir, "update.pid"))
	if err != nil || strings.TrimSpace(string(pid)) == "" {
		t.Fatalf("fallback PID record = %q, %v", pid, err)
	}
}

func TestPrepareUpdateStateDirEnforcesPrivateModes(t *testing.T) {
	prepare := extractNovasFunction(t, "prepare_update_state_dir")
	root := t.TempDir()
	stateDir := filepath.Join(root, "state")
	if err := os.Mkdir(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"update.status", "update.pid", "update.log", "update.unit", "update-launch.lock"} {
		file := filepath.Join(stateDir, name)
		if err := os.WriteFile(file, []byte("state\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	lockDir := filepath.Join(stateDir, "update.lock")
	if err := os.Mkdir(lockDir, 0o755); err != nil {
		t.Fatal(err)
	}
	owner := filepath.Join(lockDir, "owner")
	if err := os.WriteFile(owner, []byte("owner\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	harness := "#!/bin/bash\nset -euo pipefail\n" +
		"NOVAS_UPDATE_STATE_DIR=\"$STATE_DIR\"\n" +
		"NOVAS_UPDATE_STATUS=\"$STATE_DIR/update.status\"\n" +
		"NOVAS_UPDATE_PID=\"$STATE_DIR/update.pid\"\n" +
		"NOVAS_UPDATE_LOG=\"$STATE_DIR/update.log\"\n" +
		"NOVAS_UPDATE_UNIT_FILE=\"$STATE_DIR/update.unit\"\n" +
		"NOVAS_UPDATE_LOCK_DIR=\"$STATE_DIR/update.lock\"\n" + prepare + "\nprepare_update_state_dir\n"
	command := exec.Command("bash", "-c", harness)
	command.Env = append(os.Environ(), "STATE_DIR="+stateDir)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("secure update state: %v\n%s", err, output)
	}
	for _, path := range []string{stateDir, lockDir} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("directory permissions for %s = %v, %v; want 0700", path, info, err)
		}
	}
	for _, path := range []string{
		filepath.Join(stateDir, "update.status"), filepath.Join(stateDir, "update.pid"),
		filepath.Join(stateDir, "update.log"), filepath.Join(stateDir, "update.unit"),
		filepath.Join(stateDir, "update-launch.lock"), owner,
	} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("file permissions for %s = %v, %v; want 0600", path, info, err)
		}
	}
}

func TestPrepareUpdateStateDirRejectsSymlinkedStatusFiles(t *testing.T) {
	prepare := extractNovasFunction(t, "prepare_update_state_dir")
	root := t.TempDir()
	stateDir := filepath.Join(root, "state")
	if err := os.Mkdir(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "outside")
	if err := os.WriteFile(target, []byte("outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(stateDir, "update.status")); err != nil {
		t.Fatal(err)
	}
	harness := "#!/bin/bash\nset -euo pipefail\n" +
		"NOVAS_UPDATE_STATE_DIR=\"$STATE_DIR\"\n" +
		"NOVAS_UPDATE_STATUS=\"$STATE_DIR/update.status\"\n" +
		"NOVAS_UPDATE_PID=\"$STATE_DIR/update.pid\"\n" +
		"NOVAS_UPDATE_LOG=\"$STATE_DIR/update.log\"\n" +
		"NOVAS_UPDATE_UNIT_FILE=\"$STATE_DIR/update.unit\"\n" +
		"NOVAS_UPDATE_LOCK_DIR=\"$STATE_DIR/update.lock\"\n" + prepare + "\nprepare_update_state_dir\n"
	command := exec.Command("bash", "-c", harness)
	command.Env = append(os.Environ(), "STATE_DIR="+stateDir)
	if output, err := command.CombinedOutput(); err == nil {
		t.Fatalf("symlinked update status was accepted: %s", output)
	}
	info, err := os.Stat(target)
	if err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("symlink target permissions changed: %v, %v", info, err)
	}
}

func extractNovasFunction(t *testing.T, name string) string {
	t.Helper()
	source, err := os.ReadFile("../novas.sh")
	if err != nil {
		t.Fatal(err)
	}
	pattern := regexp.MustCompile(`(?ms)^` + regexp.QuoteMeta(name) + `\(\) \{\n.*?^\}`)
	function := pattern.Find(source)
	if len(function) == 0 {
		t.Fatalf("could not find %s function in novas.sh", name)
	}
	return string(function)
}

func commandEnvWithPath(path string, extra ...string) []string {
	env := make([]string, 0, len(os.Environ())+len(extra)+1)
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "PATH=") {
			env = append(env, entry)
		}
	}
	env = append(env, "PATH="+path)
	return append(env, extra...)
}
