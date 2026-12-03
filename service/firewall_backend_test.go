package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDetectFirewallBackendPriority(t *testing.T) {
	binDir := t.TempDir()
	writeExecutable(t, filepath.Join(binDir, "ufw"), "#!/bin/sh\necho 'Status: inactive'\n")
	writeExecutable(t, filepath.Join(binDir, "iptables"), "#!/bin/sh\nexit 0\n")
	writeExecutable(t, filepath.Join(binDir, "nft"), "#!/bin/sh\nexit 0\n")
	t.Setenv("PATH", binDir)

	if got := detectFirewallBackend(); got != "iptables" {
		t.Fatalf("inactive UFW should fall back to iptables before nftables: got %s", got)
	}

	writeExecutable(t, filepath.Join(binDir, "ufw"), "#!/bin/sh\necho 'Status: active'\n")
	if got := detectFirewallBackend(); got != "UFW" {
		t.Fatalf("active UFW should have highest priority: got %s", got)
	}
}

func TestDetectFirewallBackendFailsClosedWhenUFWStatusCannotBeRead(t *testing.T) {
	binDir := t.TempDir()
	writeExecutable(t, filepath.Join(binDir, "ufw"), "#!/bin/sh\necho 'permission denied' >&2\nexit 1\n")
	writeExecutable(t, filepath.Join(binDir, "iptables"), "#!/bin/sh\nexit 0\n")
	t.Setenv("PATH", binDir)

	backend, err := detectFirewallBackendDetailed()
	if err == nil || !strings.Contains(err.Error(), "read UFW status") {
		t.Fatalf("expected UFW status read error, got backend=%q err=%v", backend, err)
	}
	if got := detectFirewallBackend(); got != "unknown" {
		t.Fatalf("failed UFW inspection must not silently fall back, got %s", got)
	}
}

func TestDetectFirewallBackendFailsClosedOnUnknownUFWStatus(t *testing.T) {
	binDir := t.TempDir()
	writeExecutable(t, filepath.Join(binDir, "ufw"), "#!/bin/sh\necho 'Firewall status unavailable'\n")
	writeExecutable(t, filepath.Join(binDir, "iptables"), "#!/bin/sh\nexit 0\n")
	t.Setenv("PATH", binDir)

	backend, err := detectFirewallBackendDetailed()
	if err == nil || !strings.Contains(err.Error(), "unable to determine UFW status") {
		t.Fatalf("expected unknown UFW status error, got backend=%q err=%v", backend, err)
	}
}

func TestDetectFirewallBackendUsesNetfilterWhenUFWIsAbsent(t *testing.T) {
	binDir := t.TempDir()
	writeExecutable(t, filepath.Join(binDir, "iptables"), "#!/bin/sh\nexit 0\n")
	t.Setenv("PATH", binDir)

	backend, err := detectFirewallBackendDetailed()
	if err != nil || backend != "iptables" {
		t.Fatalf("expected iptables when UFW is absent, got backend=%q err=%v", backend, err)
	}
}

func TestParseUFWStatus(t *testing.T) {
	tests := []struct {
		name   string
		output string
		want   string
	}{
		{name: "active", output: "Status: active\nLogging: on", want: "active"},
		{name: "inactive", output: "  Status: inactive\n", want: "inactive"},
		{name: "unknown", output: "Status: disabled\n", want: "unknown"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := parseUFWStatus(test.output); got != test.want {
				t.Fatalf("parseUFWStatus(%q) = %q, want %q", test.output, got, test.want)
			}
		})
	}
}

func writeExecutable(t *testing.T, path string, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatalf("write executable %s: %v", path, err)
	}
}
