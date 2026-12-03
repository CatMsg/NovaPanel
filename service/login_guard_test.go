package service

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestNormalizeNetworkList(t *testing.T) {
	got, err := normalizeNetworkList("192.0.2.10, 10.2.3.4/8\n2001:db8::1 192.0.2.10")
	if err != nil {
		t.Fatal(err)
	}
	if got != "192.0.2.10 10.0.0.0/8 2001:db8::1" {
		t.Fatalf("unexpected normalized list: %q", got)
	}
	if _, err := normalizeNetworkList("192.0.2.1;action=allow"); err == nil {
		t.Fatal("expected invalid network list to fail")
	}
}

func TestParseFail2banBannedIPs(t *testing.T) {
	output := "Status for the jail: novapanel\n`- Actions\n   |- Currently banned:\t2\n   `- Banned IP list:\t192.0.2.8 2001:db8::9\n"
	want := []string{"192.0.2.8", "2001:db8::9"}
	if got := parseFail2banBannedIPs(output); !reflect.DeepEqual(got, want) {
		t.Fatalf("parse = %#v, want %#v", got, want)
	}
}

func TestParseLoginBanDuration(t *testing.T) {
	for _, test := range []struct {
		name  string
		input string
		want  int
		bad   bool
	}{
		{name: "finite duration", input: "3600\n", want: 3600},
		{name: "legacy indefinite duration", input: "-1", want: -1},
		{name: "invalid output", input: "bantime: unknown", bad: true},
		{name: "empty output", input: " \n", bad: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := parseLoginBanDuration(test.input)
			if test.bad {
				if err == nil {
					t.Fatalf("parseLoginBanDuration(%q) unexpectedly succeeded with %d", test.input, got)
				}
				return
			}
			if err != nil || got != test.want {
				t.Fatalf("parseLoginBanDuration(%q) = %d, %v; want %d", test.input, got, err, test.want)
			}
		})
	}
}

func TestLoginGuardScriptWritesIsolatedConfiguration(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	client := filepath.Join(bin, "fail2ban-client")
	systemctl := filepath.Join(bin, "systemctl")
	nft := filepath.Join(bin, "nft")
	for _, path := range []string{client, systemctl, nft} {
		if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(root, "etc/fail2ban/action.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc/fail2ban/action.d/nftables-multiport.conf"), []byte("[Definition]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(root, "etc/fail2ban/jail.d/other.local")
	if err := os.MkdirAll(filepath.Dir(sentinel), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sentinel, []byte("[other]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NOVAS_LOGIN_GUARD_ROOT", root)
	t.Setenv("NOVAS_FAIL2BAN_CLIENT", client)
	t.Setenv("NOVAS_SYSTEMCTL", systemctl)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if _, err := runCommandOutput(5e9, "bash", filepath.Join("..", loginGuardScript), "sync", "9999", "192.0.2.1 2001:db8::/64"); err != nil {
		t.Fatal(err)
	}
	filter, err := os.ReadFile(filepath.Join(root, "etc/fail2ban/filter.d/novapanel.conf"))
	if err != nil {
		t.Fatal(err)
	}
	jail, err := os.ReadFile(filepath.Join(root, "etc/fail2ban/jail.d/novapanel.local"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(filter), "NOVAS_LOGIN_FAILED remote_ip=<HOST>") {
		t.Fatalf("unexpected filter: %s", filter)
	}
	for _, expected := range []string{"port = 9999", "bantime = 3600", "maxretry = 3", "findtime = 10m", "usedns = no", "ignoreip = 127.0.0.1/8 ::1 192.0.2.1 2001:db8::/64", "banaction = nftables-multiport"} {
		if !strings.Contains(string(jail), expected) {
			t.Fatalf("jail missing %q: %s", expected, jail)
		}
	}
	if _, err := runCommandOutput(5e9, "bash", filepath.Join("..", loginGuardScript), "remove"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		filepath.Join(root, "etc/fail2ban/filter.d/novapanel.conf"),
		filepath.Join(root, "etc/fail2ban/jail.d/novapanel.local"),
	} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be removed, got %v", path, err)
		}
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Fatalf("unrelated jail was changed: %v", err)
	}
}

func TestLoginGuardScriptRollsBackConfigurationOnSyncFailure(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	tmpRoot := filepath.Join(root, "tmp")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(tmpRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	callLog := filepath.Join(root, "fail2ban.calls")
	systemctlLog := filepath.Join(root, "systemctl.calls")
	client := filepath.Join(bin, "fail2ban-client")
	systemctl := filepath.Join(bin, "systemctl")
	nft := filepath.Join(bin, "nft")
	for path, content := range map[string]string{
		client:    "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$CALL_LOG\"\ncase \"$*\" in\n  -t) [ \"$FAIL_STAGE\" = validate ] && exit 1 ;;\n  'status novapanel')\n    case \"$FAIL_STAGE\" in status|status-reload|status-reload-restart-fail) exit 1 ;; esac\n    ;;\n  reload)\n    case \"$FAIL_STAGE\" in status-reload|status-reload-restart-fail) count=$(grep -c '^reload$' \"$CALL_LOG\" || true); [ \"$count\" -gt 1 ] && exit 1 ;; esac\n    ;;\nesac\nexit 0\n",
		systemctl: "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$SYSTEMCTL_LOG\"\nif [ \"$*\" = 'restart fail2ban' ] && [ \"$FAIL_STAGE\" = status-reload-restart-fail ]; then exit 1; fi\nexit 0\n",
		nft:       "#!/bin/sh\nexit 0\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	filterDir := filepath.Join(root, "etc/fail2ban/filter.d")
	jailDir := filepath.Join(root, "etc/fail2ban/jail.d")
	if err := os.MkdirAll(filterDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(jailDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "etc/fail2ban/action.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc/fail2ban/action.d/nftables-multiport.conf"), []byte("[Definition]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	filterPath := filepath.Join(filterDir, "novapanel.conf")
	jailPath := filepath.Join(jailDir, "novapanel.local")
	oldFilter := "[Definition]\nold-filter=true\n"
	oldJail := "[novapanel]\nenabled = false\n"
	if err := os.WriteFile(filterPath, []byte(oldFilter), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jailPath, []byte(oldJail), 0o600); err != nil {
		t.Fatal(err)
	}
	original := map[string]struct {
		content string
		mode    os.FileMode
	}{
		filterPath: {content: oldFilter, mode: 0o640},
		jailPath:   {content: oldJail, mode: 0o600},
	}
	assertRestored := func(tb testing.TB, stage string) {
		tb.Helper()
		for path, want := range original {
			got, err := os.ReadFile(path)
			if err != nil {
				tb.Fatalf("read config after %s rollback %s: %v", stage, path, err)
			}
			if string(got) != want.content {
				tb.Errorf("config %s = %q after %s rollback, want %q", path, got, stage, want.content)
			}
			info, err := os.Stat(path)
			if err != nil {
				tb.Fatalf("stat config after %s rollback %s: %v", stage, path, err)
			}
			if gotMode := info.Mode().Perm(); gotMode != want.mode {
				tb.Errorf("config %s mode = %04o after %s rollback, want %04o", path, gotMode, stage, want.mode)
			}
		}
	}
	t.Setenv("NOVAS_LOGIN_GUARD_ROOT", root)
	t.Setenv("NOVAS_FAIL2BAN_CLIENT", client)
	t.Setenv("NOVAS_SYSTEMCTL", systemctl)
	t.Setenv("CALL_LOG", callLog)
	t.Setenv("SYSTEMCTL_LOG", systemctlLog)
	t.Setenv("FAIL_STAGE", "validate")
	t.Setenv("TMPDIR", tmpRoot)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	if _, err := runCommandOutput(loginGuardTimeout, "bash", filepath.Join("..", loginGuardScript), "sync", "9999", ""); err == nil {
		t.Fatal("expected invalid Fail2ban config to fail validation")
	}
	assertRestored(t, "validation")
	if _, err := os.Stat(systemctlLog); !os.IsNotExist(err) {
		t.Fatalf("systemd was touched before config validation succeeded: %v", err)
	}

	t.Setenv("FAIL_STAGE", "status")
	if _, err := runCommandOutput(loginGuardTimeout, "bash", filepath.Join("..", loginGuardScript), "sync", "9999", ""); err == nil {
		t.Fatal("expected failed jail status check to roll back")
	}
	assertRestored(t, "status")
	calls, err := os.ReadFile(callLog)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(calls), "\nreload\n"); got != 2 {
		t.Fatalf("Fail2ban reload calls = %d, want 2 (new config and restored config); calls: %s", got, calls)
	}
	for _, stage := range []struct {
		name          string
		wantRetained  bool
		wantRestarted bool
	}{
		{name: "status-reload", wantRestarted: true},
		{name: "status-reload-restart-fail", wantRestarted: true, wantRetained: true},
	} {
		t.Run(stage.name, func(t *testing.T) {
			if err := os.WriteFile(callLog, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(systemctlLog, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("FAIL_STAGE", stage.name)
			output, err := runCommandOutput(loginGuardTimeout, "bash", filepath.Join("..", loginGuardScript), "sync", "9999", "")
			if err == nil {
				t.Fatal("expected status validation failure")
			}
			assertRestored(t, stage.name)
			systemCalls, readErr := os.ReadFile(systemctlLog)
			if readErr != nil {
				t.Fatal(readErr)
			}
			restarted := strings.Contains(string(systemCalls), "restart fail2ban\n")
			if restarted != stage.wantRestarted {
				t.Errorf("systemd restart = %t, want %t; calls: %s", restarted, stage.wantRestarted, systemCalls)
			}
			snapshots, globErr := filepath.Glob(filepath.Join(tmpRoot, "novapanel-login-guard.*"))
			if globErr != nil {
				t.Fatal(globErr)
			}
			if (len(snapshots) == 1) != stage.wantRetained {
				t.Fatalf("retained snapshots = %v, want retained=%t; output=%s", snapshots, stage.wantRetained, output)
			}
			if stage.wantRetained {
				if !strings.Contains(string(output), "rollback snapshot retained at "+snapshots[0]) {
					t.Errorf("failure output does not report retained snapshot %s: %s", snapshots[0], output)
				}
				for snapshot, want := range map[string]string{
					filepath.Join(snapshots[0], "filter"): oldFilter,
					filepath.Join(snapshots[0], "jail"):   oldJail,
				} {
					got, readErr := os.ReadFile(snapshot)
					if readErr != nil || string(got) != want {
						t.Errorf("retained snapshot %s = %q, %v; want %q", snapshot, got, readErr, want)
					}
				}
				if err := os.RemoveAll(snapshots[0]); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
	if err := os.WriteFile(callLog, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(systemctlLog, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filterPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(jailPath); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAIL_STAGE", "validate")
	if _, err := runCommandOutput(loginGuardTimeout, "bash", filepath.Join("..", loginGuardScript), "sync", "9999", ""); err == nil {
		t.Fatal("expected initial config validation failure")
	}
	for _, path := range []string{filterPath, jailPath} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("new config %s remains after failed initial setup: %v", path, err)
		}
	}
}
