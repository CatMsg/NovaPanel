package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CatMsg/NovaPanel/database/model"
)

func TestGetHy2ServerPorts(t *testing.T) {
	ranges, err := getHy2ServerPortRanges(json.RawMessage(`{"server_ports":[443," 8443 ",443,"500-502",12345]}`))
	if err != nil {
		t.Fatalf("getHy2ServerPortRanges returned error: %v", err)
	}

	got := fmt.Sprint(ranges)
	want := "[{443 443} {500 502} {8443 8443} {12345 12345}]"
	if got != want {
		t.Fatalf("unexpected ranges: got %s want %s", got, want)
	}

	if joinManagedPortRanges(ranges) != "443,500-502,8443,12345" {
		t.Fatalf("unexpected compact ranges: %s", joinManagedPortRanges(ranges))
	}
}

func TestGetHy2ServerPortsRejectsDirtyValues(t *testing.T) {
	_, err := getHy2ServerPortRanges(json.RawMessage(`{"server_ports":["500","bad","1000-1400"]}`))
	if err == nil {
		t.Fatal("expected getHy2ServerPortRanges to reject invalid token")
	}
	if _, err := getHy2ServerPortRanges(json.RawMessage(`{"server_ports":[70000]}`)); err == nil {
		t.Fatal("expected out-of-range port to be rejected")
	}
}

func TestGetHy2ServerPortsRejectsExcessiveFragments(t *testing.T) {
	values := make([]string, 0, maxManagedPortRangeSegments+1)
	for port := 1000; len(values) <= maxManagedPortRangeSegments; port += 2 {
		values = append(values, fmt.Sprintf("%d", port))
	}
	payload, err := json.Marshal(map[string]interface{}{"server_ports": values})
	if err != nil {
		t.Fatalf("marshal fragmented ports: %v", err)
	}
	if _, err := getHy2ServerPortRanges(payload); err == nil {
		t.Fatal("expected excessive fragmented ranges to be rejected")
	}
}

func TestCollectInboundForwardProtocolsRejectsUnknownType(t *testing.T) {
	_, err := collectInboundForwardProtocols(&model.Inbound{Type: "unregistered", Tag: "unknown"})
	if err == nil || !strings.Contains(err.Error(), "unsupported inbound type") {
		t.Fatalf("unknown inbound type must not silently open both protocols: %v", err)
	}
}

func TestHy2ForwardScriptAllowsPurgeWithoutTag(t *testing.T) {
	workDir := t.TempDir()
	binDir := filepath.Join(workDir, "bin")
	etcDir := filepath.Join(workDir, "etc", "ufw")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	if err := os.MkdirAll(etcDir, 0o755); err != nil {
		t.Fatalf("mkdir ufw dir: %v", err)
	}

	script, err := os.ReadFile(filepath.Join(mustRepoRoot(t), "scripts", "hy2-forward.sh"))
	if err != nil {
		t.Fatalf("read script: %v", err)
	}
	script = []byte(strings.NewReplacer(
		"/etc/ufw/before.rules", filepath.Join(etcDir, "before.rules"),
		"/etc/ufw/before6.rules", filepath.Join(etcDir, "before6.rules"),
		"/etc/ufw/user.rules", filepath.Join(etcDir, "user.rules"),
		"/etc/ufw/user6.rules", filepath.Join(etcDir, "user6.rules"),
	).Replace(string(script)))
	scriptPath := filepath.Join(workDir, "hy2-forward.sh")
	if err := os.WriteFile(scriptPath, script, 0o755); err != nil {
		t.Fatalf("write script: %v", err)
	}

	cmd := exec.Command("bash", scriptPath, "purge")
	cmd.Env = append(os.Environ(), "PATH="+binDir)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("purge without tag failed: %v\n%s", err, output)
	}
}

func TestHy2ForwardScriptFailsClosedWhenUFWStatusCannotBeRead(t *testing.T) {
	repoRoot := mustRepoRoot(t)
	workDir := t.TempDir()
	binDir := filepath.Join(workDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	installFirewallTestTools(t, binDir)
	logFile := filepath.Join(workDir, "iptables.log")
	for _, name := range []string{"iptables", "ip6tables"} {
		script := `#!/bin/sh
printf '%s\n' "$*" >> "$HY2_MOCK_LOG"
`
		if err := os.WriteFile(filepath.Join(binDir, name), []byte(script), 0o755); err != nil {
			t.Fatalf("write mock %s: %v", name, err)
		}
	}
	ufw := `#!/bin/sh
echo 'simulated status permission failure' >&2
exit 7
`
	if err := os.WriteFile(filepath.Join(binDir, "ufw"), []byte(ufw), 0o755); err != nil {
		t.Fatalf("write failing UFW mock: %v", err)
	}
	env := append(os.Environ(),
		"PATH="+binDir+":"+os.Getenv("PATH"),
		"HY2_FORWARD_BACKEND=auto",
		"HY2_MOCK_LOG="+logFile,
	)
	err := runHy2ForwardScriptWithEnv(repoRoot, env, "apply", "ufw-status-failure", 12345, []int{443})
	if err == nil || !strings.Contains(err.Error(), "failed to inspect UFW status (exit 7)") {
		t.Fatalf("expected an explicit UFW status error instead of backend fallback, got %v", err)
	}
	if _, err := os.Stat(logFile); !os.IsNotExist(err) {
		t.Fatalf("iptables was touched after UFW status failed: %v", err)
	}
}

func TestReadUFWStateRequiresAnExactStatusLine(t *testing.T) {
	script, err := os.ReadFile(filepath.Join(mustRepoRoot(t), "scripts", "hy2-forward.sh"))
	if err != nil {
		t.Fatalf("read forwarding script: %v", err)
	}
	text := string(script)
	start := strings.Index(text, "read_ufw_state() {")
	if start < 0 {
		t.Fatal("read_ufw_state function not found")
	}
	relativeEnd := strings.Index(text[start:], "\n}\n")
	if relativeEnd < 0 {
		t.Fatal("read_ufw_state function is not terminated")
	}
	function := text[start : start+relativeEnd+3]

	tests := []struct {
		name    string
		status  string
		want    string
		wantErr bool
	}{
		{name: "active", status: "Status: active", want: "active"},
		{name: "inactive", status: "Status: inactive", want: "inactive"},
		{name: "trimmed case-insensitive active", status: "  status: ACTIVE  ", want: "active"},
		{name: "active prefix is not a valid state", status: "Status: actively enabled", wantErr: true},
		{name: "unknown state", status: "Status: disabled", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cmd := exec.Command("bash", "-c", "ufw() { printf '%s\\n' \"${UFW_TEST_STATUS}\"; }\n"+function+"\nread_ufw_state")
			cmd.Env = append(os.Environ(), "UFW_TEST_STATUS="+test.status)
			output, err := cmd.CombinedOutput()
			if test.wantErr {
				if err == nil || !strings.Contains(string(output), "failed to determine UFW status") {
					t.Fatalf("expected unknown UFW state to fail closed, err=%v output=%q", err, output)
				}
				return
			}
			if err != nil || string(output) != test.want {
				t.Fatalf("read_ufw_state() = %q, %v; want %q", output, err, test.want)
			}
		})
	}
}

func TestRunHy2ForwardScriptIptables(t *testing.T) {
	repoRoot := mustRepoRoot(t)
	oldWd, _ := os.Getwd()
	t.Cleanup(func() { _ = os.Chdir(oldWd) })
	if err := os.Chdir(repoRoot); err != nil {
		t.Fatalf("chdir repo root: %v", err)
	}

	workDir := t.TempDir()
	binDir := filepath.Join(workDir, "bin")
	stateDir := filepath.Join(workDir, "state")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatalf("mkdir state: %v", err)
	}
	installFirewallTestTools(t, binDir)

	logFile := filepath.Join(workDir, "iptables.log")
	mockIptables := mockIptablesScript(t)
	if err := os.WriteFile(filepath.Join(binDir, "iptables"), []byte(mockIptables), 0o755); err != nil {
		t.Fatalf("write mock iptables: %v", err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "ip6tables"), []byte(mockIptables), 0o755); err != nil {
		t.Fatalf("write mock ip6tables: %v", err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "ufw"), []byte("#!/usr/bin/env bash\nprintf 'Status: inactive\\n'\n"), 0o755); err != nil {
		t.Fatalf("write inactive ufw mock: %v", err)
	}

	env := append(os.Environ(),
		"PATH="+binDir+":"+os.Getenv("PATH"),
		"HY2_FORWARD_BACKEND=iptables",
		"HY2_MOCK_LOG="+logFile,
		"HY2_MOCK_STATE_DIR="+stateDir,
	)

	tag := "hy2-demo"
	ports := []int{443, 8443, 443}
	wantChain := hy2ChainName(tag)

	if err := runHy2ForwardScriptWithEnv(repoRoot, env, "apply", tag, 12345, ports); err != nil {
		t.Fatalf("apply failed: %v", err)
	}

	if _, err := os.Stat(filepath.Join(stateDir, "iptables.jump")); err != nil {
		t.Fatalf("iptables jump rule not created: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(stateDir, "iptables.chain_name")); err != nil {
		t.Fatalf("read chain name: %v", err)
	} else if strings.TrimSpace(string(data)) != wantChain {
		t.Fatalf("unexpected chain name: %s", strings.TrimSpace(string(data)))
	}

	logData, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	if !bytes.Contains(logData, []byte("-p tcp --dport 443")) || !bytes.Contains(logData, []byte("-p udp --dport 8443")) {
		t.Fatalf("iptables apply did not emit expected redirect rules:\n%s", string(logData))
	}

	if err := runHy2ForwardScriptWithEnv(repoRoot, env, "remove", tag, 0, nil); err != nil {
		t.Fatalf("remove failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "iptables.jump")); !os.IsNotExist(err) {
		t.Fatalf("iptables jump rule still exists after remove: %v", err)
	}

	if err := runHy2ForwardScriptWithEnv(repoRoot, env, "purge", "", 0, nil); err != nil {
		t.Fatalf("purge failed: %v", err)
	}
}

func TestManagedForwardPlanRetriesPartiallyAppliedIPTablesWithoutRemove(t *testing.T) {
	repoRoot := mustRepoRoot(t)
	workDir := t.TempDir()
	binDir := filepath.Join(workDir, "bin")
	stateDir := filepath.Join(workDir, "state")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	installFirewallTestTools(t, binDir)
	for _, name := range []string{"iptables", "ip6tables"} {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte(mockIptablesScript(t)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	env := append(os.Environ(),
		"PATH="+binDir+":"+os.Getenv("PATH"),
		"HY2_FORWARD_BACKEND=iptables",
		"HY2_MOCK_LOG="+filepath.Join(workDir, "iptables.log"),
		"HY2_MOCK_STATE_DIR="+stateDir,
	)
	plan := &managedForwardPlan{entries: []managedForwardPlanEntry{{scope: "入站", spec: managedForwardSpec{
		tag: "retry-partial", listenPort: 12345, ports: []int{443, 8443}, protocols: []string{"tcp", "udp"}, active: true,
	}}}}
	attempts := 0
	execute := func(action, tag string, listenPort int, _ []managedPortRange, _ []string) error {
		if action != "apply" {
			t.Fatalf("retry must not invoke the cross-backend remove action: %s", action)
		}
		attempts++
		failFlush := "0"
		if attempts == 1 {
			// The first call creates its IPv4 chain and fails before installing
			// the rules, simulating a partially completed real command.
			failFlush = "1"
		}
		return runHy2ForwardScriptWithEnv(repoRoot, append(env, "HY2_MOCK_FAIL_FLUSH="+failFlush), action, tag, listenPort, []int{443, 8443})
	}
	if err := applyManagedForwardPlanWithExecutor(plan, execute); err != nil {
		t.Fatalf("retry should complete the partially applied plan: %v", err)
	}
	if attempts != 2 {
		t.Fatalf("got %d attempts, want the failing apply and one retry", attempts)
	}
	for _, family := range []string{"iptables", "ip6tables"} {
		rules, err := os.ReadFile(filepath.Join(stateDir, family+".rules"))
		if err != nil {
			t.Fatalf("read %s rules: %v", family, err)
		}
		for _, item := range []string{"-p tcp --dport 443", "-p udp --dport 443", "-p tcp --dport 8443", "-p udp --dport 8443"} {
			if bytes.Count(rules, []byte(item)) != 1 {
				t.Fatalf("%s: expected exactly one %q after retry, got:\n%s", family, item, rules)
			}
		}
	}
}

func TestRunHy2ForwardScriptIptablesSurfacesChainSetupFailures(t *testing.T) {
	repoRoot := mustRepoRoot(t)
	workDir := t.TempDir()
	binDir := filepath.Join(workDir, "bin")
	stateDir := filepath.Join(workDir, "state")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatalf("mkdir state: %v", err)
	}
	installFirewallTestTools(t, binDir)
	for _, bin := range []string{"iptables", "ip6tables"} {
		if err := os.WriteFile(filepath.Join(binDir, bin), []byte(mockIptablesScript(t)), 0o755); err != nil {
			t.Fatalf("write mock %s: %v", bin, err)
		}
	}
	if err := os.WriteFile(filepath.Join(binDir, "ufw"), []byte("#!/usr/bin/env bash\nprintf 'Status: inactive\\n'\n"), 0o755); err != nil {
		t.Fatalf("write inactive ufw mock: %v", err)
	}

	baseEnv := append(os.Environ(),
		"PATH="+binDir+":"+os.Getenv("PATH"),
		"HY2_FORWARD_BACKEND=iptables",
		"HY2_MOCK_LOG="+filepath.Join(workDir, "iptables.log"),
		"HY2_MOCK_STATE_DIR="+stateDir,
	)
	createFailureEnv := append(append([]string(nil), baseEnv...), "HY2_MOCK_FAIL_CREATE=1")
	if err := runHy2ForwardScriptWithEnv(repoRoot, createFailureEnv, "apply", "iptables-create-failure", 12345, []int{443}); err == nil || !strings.Contains(err.Error(), "failed to create managed firewall chain") {
		t.Fatalf("expected chain-create failure to be surfaced, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "iptables.chain_name")); !os.IsNotExist(err) {
		t.Fatalf("failed chain creation unexpectedly left state: %v", err)
	}

	if err := runHy2ForwardScriptWithEnv(repoRoot, baseEnv, "apply", "iptables-flush-failure", 12345, []int{443}); err != nil {
		t.Fatalf("seed existing chain: %v", err)
	}
	flushFailureEnv := append(append([]string(nil), baseEnv...), "HY2_MOCK_FAIL_FLUSH=1")
	if err := runHy2ForwardScriptWithEnv(repoRoot, flushFailureEnv, "apply", "iptables-flush-failure", 12345, []int{8443}); err == nil || !strings.Contains(err.Error(), "failed to flush managed firewall chain") {
		t.Fatalf("expected chain-flush failure to be surfaced, got %v", err)
	}
}

func TestHy2ForwardRemoveHandlesIptablesNFTMissingTarget(t *testing.T) {
	for _, tc := range []struct {
		name, check, listFailure string
		chainExists              bool
		wantError                string
	}{
		{name: "missing managed chain", check: "missing"},
		{name: "table inspection fails", check: "missing", listFailure: "1", wantError: "failed to inspect firewall table"},
		{name: "chain still exists", check: "missing", chainExists: true, wantError: "failed to inspect firewall rule"},
		{name: "different check error", check: "permission", wantError: "failed to inspect firewall rule"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workDir := t.TempDir()
			binDir, stateDir := filepath.Join(workDir, "bin"), filepath.Join(workDir, "state")
			for _, dir := range []string{binDir, stateDir} {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			installFirewallTestTools(t, binDir)
			for _, bin := range []string{"iptables", "ip6tables"} {
				if err := os.WriteFile(filepath.Join(binDir, bin), []byte(mockIptablesScript(t)), 0o755); err != nil {
					t.Fatal(err)
				}
				if tc.chainExists {
					if err := os.WriteFile(filepath.Join(stateDir, bin+".chain_name"), []byte(hy2ChainName("kr-naive")), 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := os.WriteFile(filepath.Join(binDir, "ufw"), []byte("#!/usr/bin/env bash\nprintf 'Status: inactive\\n'\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			env := append(os.Environ(), "PATH="+binDir+":"+os.Getenv("PATH"), "HY2_FORWARD_BACKEND=iptables",
				"HY2_MOCK_LOG="+filepath.Join(workDir, "iptables.log"), "HY2_MOCK_STATE_DIR="+stateDir,
				"HY2_MOCK_NFT_CHECK="+tc.check, "HY2_MOCK_FAIL_LIST="+tc.listFailure)
			err := runHy2ForwardScriptWithEnv(mustRepoRoot(t), env, "remove", "kr-naive", 8855, []int{8855})
			if tc.wantError == "" && err != nil {
				t.Fatalf("missing chain should be an idempotent removal: %v", err)
			}
			if tc.wantError != "" && (err == nil || !strings.Contains(err.Error(), tc.wantError)) {
				t.Fatalf("expected error %q, got %v", tc.wantError, err)
			}
		})
	}
}

func TestHy2ForwardPurgeFailsPromptlyWhenIptablesDeleteFails(t *testing.T) {
	repoRoot := mustRepoRoot(t)
	workDir := t.TempDir()
	binDir := filepath.Join(workDir, "bin")
	stateDir := filepath.Join(workDir, "state")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatalf("mkdir state: %v", err)
	}
	installFirewallTestTools(t, binDir)
	for _, bin := range []string{"iptables", "ip6tables"} {
		if err := os.WriteFile(filepath.Join(binDir, bin), []byte(mockIptablesScript(t)), 0o755); err != nil {
			t.Fatalf("write mock %s: %v", bin, err)
		}
	}
	if err := os.WriteFile(filepath.Join(binDir, "ufw"), []byte("#!/usr/bin/env bash\nprintf 'Status: inactive\\n'\n"), 0o755); err != nil {
		t.Fatalf("write inactive ufw mock: %v", err)
	}
	env := append(os.Environ(),
		"PATH="+binDir+":"+os.Getenv("PATH"),
		"HY2_FORWARD_BACKEND=iptables",
		"HY2_MOCK_LOG="+filepath.Join(workDir, "iptables.log"),
		"HY2_MOCK_STATE_DIR="+stateDir,
	)
	if err := runHy2ForwardScriptWithEnv(repoRoot, env, "apply", "purge-failure", 12345, []int{443}); err != nil {
		t.Fatalf("seed managed firewall rules: %v", err)
	}

	scriptPath := writeHy2ForwardScriptCopy(t, repoRoot, workDir)
	// Allow for a busy test host while still bounding a broken deletion loop.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", scriptPath, "purge")
	cmd.WaitDelay = 3 * time.Second
	cmd.Env = append(env, "HY2_MOCK_FAIL_DELETE=1")
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("purge unexpectedly succeeded despite failed iptables deletion: %s", output)
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("purge hung after iptables deletion failed: %s", output)
	}
	if !strings.Contains(string(output), "failed to remove firewall rule") {
		t.Fatalf("purge did not report the failed deletion: %v\n%s", err, output)
	}
}

func TestHy2ForwardPurgeFailsWhenIptablesChainInspectionFails(t *testing.T) {
	repoRoot := mustRepoRoot(t)
	workDir := t.TempDir()
	binDir := filepath.Join(workDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	installFirewallTestTools(t, binDir)
	for _, name := range []string{"iptables", "ip6tables"} {
		mock := "#!/bin/sh\necho 'mocked chain listing failure' >&2\nexit 7\n"
		if err := os.WriteFile(filepath.Join(binDir, name), []byte(mock), 0o755); err != nil {
			t.Fatalf("write mock %s: %v", name, err)
		}
	}

	scriptPath := writeHy2ForwardScriptCopy(t, repoRoot, workDir)
	cmd := exec.Command("bash", scriptPath, "purge")
	cmd.Env = append(os.Environ(), "PATH="+binDir+":"+os.Getenv("PATH"))
	output, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(output), "failed to inspect managed iptables chains before purge (exit 7)") {
		t.Fatalf("purge must report chain-list failure rather than treating it as empty: err=%v output=%q", err, output)
	}
}

func TestHy2ForwardPurgeAllowsMissingIptablesNatTable(t *testing.T) {
	repoRoot := mustRepoRoot(t)
	workDir := t.TempDir()
	binDir := filepath.Join(workDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	installFirewallTestTools(t, binDir)
	for _, name := range []string{"iptables", "ip6tables"} {
		mock := "#!/bin/sh\necho \"iptables v1.8.9 (nf_tables): table 'nat' does not exist\" >&2\nexit 3\n"
		if err := os.WriteFile(filepath.Join(binDir, name), []byte(mock), 0o755); err != nil {
			t.Fatalf("write mock %s: %v", name, err)
		}
	}

	scriptPath := writeHy2ForwardScriptCopy(t, repoRoot, workDir)
	cmd := exec.Command("bash", scriptPath, "purge")
	cmd.Env = append(os.Environ(), "PATH="+binDir+":"+os.Getenv("PATH"))
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("purge should treat a missing NAT table as empty, got %v: %s", err, output)
	}
}

func TestRunHy2ForwardScriptNftables(t *testing.T) {
	repoRoot := mustRepoRoot(t)
	oldWd, _ := os.Getwd()
	t.Cleanup(func() { _ = os.Chdir(oldWd) })
	if err := os.Chdir(repoRoot); err != nil {
		t.Fatalf("chdir repo root: %v", err)
	}

	workDir := t.TempDir()
	binDir := filepath.Join(workDir, "bin")
	stateDir := filepath.Join(workDir, "state")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatalf("mkdir state: %v", err)
	}
	installFirewallTestTools(t, binDir)

	logFile := filepath.Join(workDir, "nft.log")
	mockNft := mockNftScript(t)
	if err := os.WriteFile(filepath.Join(binDir, "nft"), []byte(mockNft), 0o755); err != nil {
		t.Fatalf("write mock nft: %v", err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "ufw"), []byte("#!/usr/bin/env bash\nprintf 'Status: inactive\\n'\n"), 0o755); err != nil {
		t.Fatalf("write inactive ufw mock: %v", err)
	}

	env := append(os.Environ(),
		"PATH="+binDir+":"+os.Getenv("PATH"),
		"HY2_FORWARD_BACKEND=nftables",
		"HY2_MOCK_LOG="+logFile,
		"HY2_MOCK_STATE_DIR="+stateDir,
	)

	tag := "hy2-demo-nft"
	ports := []int{80, 443}

	if err := runHy2ForwardScriptWithEnv(repoRoot, env, "apply", tag, 12345, ports); err != nil {
		t.Fatalf("apply failed: %v", err)
	}

	logData, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	if !bytes.Contains(logData, []byte("add chain ip nat")) || !bytes.Contains(logData, []byte("tcp dport")) || !bytes.Contains(logData, []byte("udp dport")) || !bytes.Contains(logData, []byte("redirect to :12345")) {
		t.Fatalf("nft apply did not emit expected commands:\n%s", string(logData))
	}

	if err := runHy2ForwardScriptWithEnv(repoRoot, env, "remove", tag, 0, nil); err != nil {
		t.Fatalf("remove failed: %v", err)
	}
}

func TestManagedForwardPlanRetriesPartialNFTablesWithoutRemove(t *testing.T) {
	repoRoot := mustRepoRoot(t)
	workDir := t.TempDir()
	binDir := filepath.Join(workDir, "bin")
	stateDir := filepath.Join(workDir, "state")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	installFirewallTestTools(t, binDir)
	if err := os.WriteFile(filepath.Join(binDir, "nft"), []byte(mockNftScript(t)), 0o755); err != nil {
		t.Fatal(err)
	}
	// IPv4 can be applied before IPv6 table creation fails.
	if err := os.WriteFile(filepath.Join(stateDir, "ip.table"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(),
		"PATH="+binDir+":"+os.Getenv("PATH"),
		"HY2_FORWARD_BACKEND=nftables",
		"HY2_MOCK_LOG="+filepath.Join(workDir, "nft.log"),
		"HY2_MOCK_STATE_DIR="+stateDir,
	)
	plan := &managedForwardPlan{entries: []managedForwardPlanEntry{{scope: "入站", spec: managedForwardSpec{
		tag: "retry-nft", listenPort: 12345, ports: []int{443}, protocols: []string{"tcp", "udp"}, active: true,
	}}}}
	attempts := 0
	execute := func(action, tag string, listenPort int, _ []managedPortRange, _ []string) error {
		if action != "apply" {
			t.Fatalf("retry must not invoke the cross-backend remove action: %s", action)
		}
		attempts++
		failTable := "0"
		if attempts == 1 {
			failTable = "1"
		}
		return runHy2ForwardScriptWithEnv(repoRoot, append(env, "HY2_MOCK_FAIL_NFT_ADD_TABLE="+failTable), action, tag, listenPort, []int{443})
	}
	if err := applyManagedForwardPlanWithExecutor(plan, execute); err != nil {
		t.Fatalf("retry should recover after the IPv6 table creation failure: %v", err)
	}
	if attempts != 2 {
		t.Fatalf("got %d attempts, want two", attempts)
	}
	for _, family := range []string{"ip", "ip6"} {
		rules, err := os.ReadFile(filepath.Join(stateDir, family+".rules"))
		if err != nil {
			t.Fatalf("read %s rules: %v", family, err)
		}
		for _, item := range []string{"tcp dport 443 redirect to :12345", "udp dport 443 redirect to :12345"} {
			if bytes.Count(rules, []byte(item)) != 1 {
				t.Fatalf("%s: expected exactly one %q after retry, got:\n%s", family, item, rules)
			}
		}
	}
}

func TestRunHy2ForwardScriptNftablesSurfacesSetupFailures(t *testing.T) {
	repoRoot := mustRepoRoot(t)
	workDir := t.TempDir()
	binDir := filepath.Join(workDir, "bin")
	stateDir := filepath.Join(workDir, "state")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatalf("mkdir state: %v", err)
	}
	installFirewallTestTools(t, binDir)
	if err := os.WriteFile(filepath.Join(binDir, "nft"), []byte(mockNftScript(t)), 0o755); err != nil {
		t.Fatalf("write mock nft: %v", err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "ufw"), []byte("#!/usr/bin/env bash\nprintf 'Status: inactive\\n'\n"), 0o755); err != nil {
		t.Fatalf("write inactive ufw mock: %v", err)
	}

	baseEnv := append(os.Environ(),
		"PATH="+binDir+":"+os.Getenv("PATH"),
		"HY2_FORWARD_BACKEND=nftables",
		"HY2_MOCK_LOG="+filepath.Join(workDir, "nft.log"),
		"HY2_MOCK_STATE_DIR="+stateDir,
	)
	tableFailureEnv := append(append([]string(nil), baseEnv...), "HY2_MOCK_FAIL_NFT_ADD_TABLE=1")
	if err := runHy2ForwardScriptWithEnv(repoRoot, tableFailureEnv, "apply", "nft-table-failure", 12345, []int{443}); err == nil || !strings.Contains(err.Error(), "failed to create nftables ip nat table") {
		t.Fatalf("expected nft table-create failure to be surfaced, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "ip.table")); !os.IsNotExist(err) {
		t.Fatalf("failed nft table creation unexpectedly left state: %v", err)
	}

	if err := runHy2ForwardScriptWithEnv(repoRoot, baseEnv, "apply", "nft-chain-failure", 12345, []int{443}); err != nil {
		t.Fatalf("seed nft table and chain: %v", err)
	}
	deleteFailureEnv := append(append([]string(nil), baseEnv...), "HY2_MOCK_FAIL_NFT_DELETE=1")
	if err := runHy2ForwardScriptWithEnv(repoRoot, deleteFailureEnv, "apply", "nft-chain-failure", 12345, []int{8443}); err == nil || !strings.Contains(err.Error(), "failed to replace nftables ip nat chain") {
		t.Fatalf("expected nft chain-replacement failure to be surfaced, got %v", err)
	}
}

func TestRunHy2ForwardScriptNftablesSurfacesRemoveFailure(t *testing.T) {
	repoRoot := mustRepoRoot(t)
	workDir := t.TempDir()
	binDir := filepath.Join(workDir, "bin")
	stateDir := filepath.Join(workDir, "state")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatalf("mkdir state: %v", err)
	}
	installFirewallTestTools(t, binDir)
	if err := os.WriteFile(filepath.Join(binDir, "nft"), []byte(mockNftScript(t)), 0o755); err != nil {
		t.Fatalf("write mock nft: %v", err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "ufw"), []byte("#!/usr/bin/env bash\nprintf 'Status: inactive\\n'\n"), 0o755); err != nil {
		t.Fatalf("write inactive ufw mock: %v", err)
	}
	baseEnv := append(os.Environ(),
		"PATH="+binDir+":"+os.Getenv("PATH"),
		"HY2_FORWARD_BACKEND=nftables",
		"HY2_MOCK_LOG="+filepath.Join(workDir, "nft.log"),
		"HY2_MOCK_STATE_DIR="+stateDir,
	)
	if err := runHy2ForwardScriptWithEnv(repoRoot, baseEnv, "apply", "nft-remove-failure", 12345, []int{443}); err != nil {
		t.Fatalf("seed nft table and chain: %v", err)
	}
	deleteFailureEnv := append(append([]string(nil), baseEnv...), "HY2_MOCK_FAIL_NFT_DELETE=1")
	if err := runHy2ForwardScriptWithEnv(repoRoot, deleteFailureEnv, "remove", "nft-remove-failure", 12345, []int{443}); err == nil || !strings.Contains(err.Error(), "failed to delete nftables ip nat chain") || !strings.Contains(err.Error(), "(exit 2)") {
		t.Fatalf("expected nft chain-remove failure to be surfaced, got %v", err)
	}
}

func TestRunHy2ForwardScriptUFW(t *testing.T) {
	workDir := t.TempDir()
	binDir := filepath.Join(workDir, "bin")
	etcDir := filepath.Join(workDir, "etc", "ufw")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	if err := os.MkdirAll(etcDir, 0o755); err != nil {
		t.Fatalf("mkdir ufw dir: %v", err)
	}
	installFirewallTestTools(t, binDir)

	mockUfw := mockUfwScript(t)
	if err := os.WriteFile(filepath.Join(binDir, "ufw"), []byte(mockUfw), 0o755); err != nil {
		t.Fatalf("write mock ufw: %v", err)
	}
	fail2banClient := `#!/usr/bin/env bash
printf 'fail2ban-client %s\n' "$*" >> "${HY2_MOCK_LOG:?}"
exit 0
`
	if err := os.WriteFile(filepath.Join(binDir, "fail2ban-client"), []byte(fail2banClient), 0o755); err != nil {
		t.Fatalf("write mock fail2ban-client: %v", err)
	}
	for _, name := range []string{"chmod", "chown"} {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte("#!/usr/bin/env bash\nexit 0\n"), 0o755); err != nil {
			t.Fatalf("write mock %s: %v", name, err)
		}
	}

	scriptCopy, err := os.ReadFile(filepath.Join(mustRepoRoot(t), "scripts", "hy2-forward.sh"))
	if err != nil {
		t.Fatalf("read script: %v", err)
	}
	replaced := strings.NewReplacer(
		"/etc/ufw/before.rules", filepath.Join(etcDir, "before.rules"),
		"/etc/ufw/before6.rules", filepath.Join(etcDir, "before6.rules"),
		"/etc/ufw/user.rules", filepath.Join(etcDir, "user.rules"),
		"/etc/ufw/user6.rules", filepath.Join(etcDir, "user6.rules"),
	).Replace(string(scriptCopy))
	scriptPath := filepath.Join(workDir, "hy2-forward.sh")
	if err := os.WriteFile(scriptPath, []byte(replaced), 0o755); err != nil {
		t.Fatalf("write script copy: %v", err)
	}

	env := append(os.Environ(),
		"PATH="+binDir+":"+os.Getenv("PATH"),
		"HY2_MOCK_LOG="+filepath.Join(workDir, "ufw.log"),
	)

	cmd := exec.Command("bash", scriptPath, "apply", "hy2-demo-ufw", "12345", "443,444,445,8443,20000-49999")
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("apply failed: %v\n%s", err, string(out))
	}

	beforeRules, err := os.ReadFile(filepath.Join(etcDir, "before.rules"))
	if err != nil {
		t.Fatalf("read before.rules: %v", err)
	}
	if !bytes.Contains(beforeRules, []byte("NOVAPANEL HY2 BEGIN")) || !bytes.Contains(beforeRules, []byte("-p tcp --dport 443:445")) || !bytes.Contains(beforeRules, []byte("-p udp --dport 8443")) || !bytes.Contains(beforeRules, []byte("-p udp --dport 20000:49999")) || !bytes.Contains(beforeRules, []byte("REDIRECT --to-ports 12345")) {
		t.Fatalf("ufw apply did not write expected NAT block:\n%s", string(beforeRules))
	}
	ufwLog, err := os.ReadFile(filepath.Join(workDir, "ufw.log"))
	if err != nil {
		t.Fatalf("read ufw log: %v", err)
	}
	if !bytes.Contains(ufwLog, []byte("ufw allow 443:445/tcp comment NovaPanel ")) ||
		!bytes.Contains(ufwLog, []byte("ufw allow 443:445/udp comment NovaPanel ")) ||
		!bytes.Contains(ufwLog, []byte("ufw allow 8443/tcp comment NovaPanel ")) ||
		!bytes.Contains(ufwLog, []byte("ufw allow 8443/udp comment NovaPanel ")) ||
		bytes.Count(ufwLog, []byte("ufw allow 20000:49999/udp comment NovaPanel ")) != 1 {
		t.Fatalf("ufw apply did not add allow rules:\n%s", string(ufwLog))
	}
	if !bytes.Contains(ufwLog, []byte("fail2ban-client reload --restart --if-exists novapanel")) {
		t.Fatalf("ufw reload did not restore the NovaPanel jail:\n%s", string(ufwLog))
	}

	markerHex := fmt.Sprintf("%x", []byte("NovaPanel "+hy2ChainName("hy2-demo-ufw")))
	userRulesPath := filepath.Join(etcDir, "user.rules")
	userRules := fmt.Sprintf(`*filter
### RULES ###

### tuple ### allow udp 443 0.0.0.0/0 any 0.0.0.0/0 in comment=%s
-A ufw-user-input -p udp --dport 443 -j ACCEPT
### tuple ### allow tcp 9527 0.0.0.0/0 any 0.0.0.0/0 in
-A ufw-user-input -p tcp --dport 9527 -j ACCEPT

### END RULES ###
COMMIT
`, markerHex)
	if err := os.WriteFile(userRulesPath, []byte(userRules), 0o644); err != nil {
		t.Fatalf("seed UFW user rules: %v", err)
	}

	cmd = exec.Command("bash", scriptPath, "remove", "hy2-demo-ufw", "12345", "443,444,445,8443,20000-49999")
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("remove failed: %v\n%s", err, string(out))
	}

	beforeRules, err = os.ReadFile(filepath.Join(etcDir, "before.rules"))
	if err != nil {
		t.Fatalf("read before.rules after remove: %v", err)
	}
	if bytes.Contains(beforeRules, []byte("NOVAPANEL HY2 BEGIN")) || bytes.Contains(beforeRules, []byte("REDIRECT --to-ports 12345")) {
		t.Fatalf("ufw remove did not clear NAT block:\n%s", string(beforeRules))
	}
	cleanedUserRules, err := os.ReadFile(userRulesPath)
	if err != nil {
		t.Fatalf("read UFW user rules after remove: %v", err)
	}
	if bytes.Contains(cleanedUserRules, []byte(markerHex)) || !bytes.Contains(cleanedUserRules, []byte("--dport 9527")) {
		t.Fatalf("ufw remove did not selectively clean managed allow rules:\n%s", string(cleanedUserRules))
	}
}

func TestManagedForwardPlanRetriesPartialUFWWithoutRemovingOtherRules(t *testing.T) {
	workDir := t.TempDir()
	binDir := filepath.Join(workDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	installFirewallTestTools(t, binDir)
	if err := os.WriteFile(filepath.Join(binDir, "ufw"), []byte(mockUfwScript(t)), 0o755); err != nil {
		t.Fatal(err)
	}
	scriptPath := writeHy2ForwardScriptCopy(t, mustRepoRoot(t), workDir)
	beforePath := filepath.Join(workDir, "etc", "ufw", "before.rules")
	const unrelatedNAT = "-A PREROUTING -p tcp --dport 9527 -j ACCEPT"
	if err := os.WriteFile(beforePath, []byte("*nat\n:PREROUTING ACCEPT [0:0]\n"+unrelatedNAT+"\nCOMMIT\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(workDir, "ufw.log")
	if err := os.WriteFile(logFile+".state", []byte("9527/tcp|ManualSSH\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(), "PATH="+binDir+":"+os.Getenv("PATH"), "HY2_FORWARD_BACKEND=ufw", "HY2_MOCK_LOG="+logFile)
	plan := &managedForwardPlan{entries: []managedForwardPlanEntry{{scope: "入站", spec: managedForwardSpec{
		tag: "retry-ufw", listenPort: 12345, ports: []int{443}, protocols: []string{"tcp", "udp"}, active: true,
	}}}}
	attempts := 0
	execute := func(action, tag string, listenPort int, _ []managedPortRange, _ []string) error {
		if action != "apply" {
			t.Fatalf("retry must not invoke the cross-backend remove action: %s", action)
		}
		attempts++
		failReload := "0"
		if attempts == 1 {
			// Rules have already been written when the first reload fails.
			failReload = "1"
		}
		cmd := exec.Command("bash", scriptPath, action, tag, fmt.Sprint(listenPort), "443")
		cmd.Env = append(env, "HY2_MOCK_FAIL_UFW_RELOAD="+failReload)
		output, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("%w: %s", err, output)
		}
		return nil
	}
	if err := applyManagedForwardPlanWithExecutor(plan, execute); err != nil {
		t.Fatalf("retry should recover after UFW reload failure: %v", err)
	}
	if attempts != 2 {
		t.Fatalf("got %d attempts, want two", attempts)
	}
	rules, err := os.ReadFile(beforePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(rules, []byte(unrelatedNAT)) || bytes.Count(rules, []byte("# NOVAPANEL HY2 BEGIN "+hy2ChainName("retry-ufw"))) != 1 {
		t.Fatalf("UFW retry should preserve unrelated NAT and one managed block:\n%s", rules)
	}
	state, err := os.ReadFile(logFile + ".state")
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []string{"9527/tcp|ManualSSH", "443/tcp|NovaPanel " + hy2ChainName("retry-ufw"), "443/udp|NovaPanel " + hy2ChainName("retry-ufw")} {
		if bytes.Count(state, []byte(item)) != 1 {
			t.Fatalf("expected exactly one %q after UFW retry, got:\n%s", item, state)
		}
	}
}

func TestHy2ForwardPrunePreservesCurrentAndUnmanagedUFWRules(t *testing.T) {
	repoRoot := mustRepoRoot(t)
	workDir := t.TempDir()
	binDir := filepath.Join(workDir, "bin")
	etcDir := filepath.Join(workDir, "etc", "ufw")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	if err := os.MkdirAll(etcDir, 0o755); err != nil {
		t.Fatalf("mkdir ufw: %v", err)
	}

	logFile := filepath.Join(workDir, "ufw-prune.log")
	for name, content := range map[string]string{
		"ufw":       mockUfwScript(t),
		"iptables":  "#!/bin/sh\nexit 0\n",
		"ip6tables": "#!/bin/sh\nexit 0\n",
		"nft":       "#!/bin/sh\necho 'No such file or directory' >&2\nexit 1\n",
		"chmod":     "#!/bin/sh\nexit 0\n",
		"chown":     "#!/bin/sh\nexit 0\n",
	} {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte(content), 0o755); err != nil {
			t.Fatalf("write mock %s: %v", name, err)
		}
	}

	stale := hy2ChainName("prune-stale")
	kept := hy2ChainName("prune-kept")
	unknown := "NPHY2_not-a-hash"
	state := strings.Join([]string{
		"443/tcp|NovaPanel " + stale,
		"8443/tcp|NovaPanel " + kept,
		"9443/tcp|NovaPanel " + unknown,
	}, "\n") + "\n"
	if err := os.WriteFile(logFile+".state", []byte(state), 0o600); err != nil {
		t.Fatalf("seed UFW rule state: %v", err)
	}

	beforeRules := strings.Join([]string{
		"*nat",
		":PREROUTING ACCEPT [0:0]",
		"# NOVAPANEL HY2 BEGIN " + stale,
		"-A PREROUTING -p tcp --dport 443 -j REDIRECT --to-ports 8443",
		"# NOVAPANEL HY2 END " + stale,
		"# NOVAPANEL HY2 BEGIN " + kept,
		"-A PREROUTING -p tcp --dport 8443 -j REDIRECT --to-ports 8443",
		"# NOVAPANEL HY2 END " + kept,
		"# NOVAPANEL HY2 BEGIN " + unknown,
		"-A PREROUTING -p tcp --dport 9443 -j REDIRECT --to-ports 8443",
		"# NOVAPANEL HY2 END " + unknown,
		"-A PREROUTING -p tcp --dport 22 -j ACCEPT # administrator rule",
		"COMMIT",
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(etcDir, "before.rules"), []byte(beforeRules), 0o644); err != nil {
		t.Fatalf("seed UFW before.rules: %v", err)
	}

	scriptCopy, err := os.ReadFile(filepath.Join(repoRoot, "scripts", "hy2-forward.sh"))
	if err != nil {
		t.Fatalf("read firewall script: %v", err)
	}
	replaced := strings.NewReplacer(
		"/etc/ufw/before.rules", filepath.Join(etcDir, "before.rules"),
		"/etc/ufw/before6.rules", filepath.Join(etcDir, "before6.rules"),
		"/etc/ufw/user.rules", filepath.Join(etcDir, "user.rules"),
		"/etc/ufw/user6.rules", filepath.Join(etcDir, "user6.rules"),
	).Replace(string(scriptCopy))
	scriptPath := filepath.Join(workDir, "hy2-forward.sh")
	if err := os.WriteFile(scriptPath, []byte(replaced), 0o755); err != nil {
		t.Fatalf("write firewall script copy: %v", err)
	}
	keepPath := filepath.Join(workDir, "keep.list")
	if err := os.WriteFile(keepPath, []byte(kept+"\n"), 0o600); err != nil {
		t.Fatalf("write keep list: %v", err)
	}

	cmd := exec.Command("bash", scriptPath, "prune", "ufw", keepPath)
	cmd.Dir = repoRoot
	cmd.Env = append(os.Environ(),
		"PATH="+binDir+":/usr/bin:/bin",
		"HY2_MOCK_LOG="+logFile,
		"HY2_FORWARD_BACKEND=auto",
	)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("prune UFW failed: %v\n%s", err, output)
	}

	cleaned, err := os.ReadFile(filepath.Join(etcDir, "before.rules"))
	if err != nil {
		t.Fatalf("read pruned UFW rules: %v", err)
	}
	content := string(cleaned)
	if strings.Contains(content, "BEGIN "+stale) || !strings.Contains(content, "BEGIN "+kept) || !strings.Contains(content, "BEGIN "+unknown) || !strings.Contains(content, "administrator rule") {
		t.Fatalf("prune did not preserve only desired and unmanaged UFW blocks:\n%s", content)
	}

	cleanedState, err := os.ReadFile(logFile + ".state")
	if err != nil {
		t.Fatalf("read pruned UFW allow rules: %v", err)
	}
	if strings.Contains(string(cleanedState), stale) || !strings.Contains(string(cleanedState), kept) || !strings.Contains(string(cleanedState), unknown) {
		t.Fatalf("prune changed the wrong UFW allow rules:\n%s", cleanedState)
	}
}

func TestHy2ForwardPurgeSurfacesUFWDeleteFailures(t *testing.T) {
	workDir := t.TempDir()
	binDir := filepath.Join(workDir, "bin")
	etcDir := filepath.Join(workDir, "etc", "ufw")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	if err := os.MkdirAll(etcDir, 0o755); err != nil {
		t.Fatalf("mkdir ufw: %v", err)
	}
	logFile := filepath.Join(workDir, "ufw.log")
	if err := os.WriteFile(filepath.Join(binDir, "ufw"), []byte(mockUfwScript(t)), 0o755); err != nil {
		t.Fatalf("write mock ufw: %v", err)
	}
	scriptCopy, err := os.ReadFile(filepath.Join(mustRepoRoot(t), "scripts", "hy2-forward.sh"))
	if err != nil {
		t.Fatalf("read script: %v", err)
	}
	replaced := strings.NewReplacer(
		"/etc/ufw/before.rules", filepath.Join(etcDir, "before.rules"),
		"/etc/ufw/before6.rules", filepath.Join(etcDir, "before6.rules"),
		"/etc/ufw/user.rules", filepath.Join(etcDir, "user.rules"),
		"/etc/ufw/user6.rules", filepath.Join(etcDir, "user6.rules"),
	).Replace(string(scriptCopy))
	scriptPath := filepath.Join(workDir, "hy2-forward.sh")
	if err := os.WriteFile(scriptPath, []byte(replaced), 0o755); err != nil {
		t.Fatalf("write script copy: %v", err)
	}
	if err := os.WriteFile(logFile+".state", []byte("443/tcp|NovaPanel NPHY2_deadbeef\n"), 0o644); err != nil {
		t.Fatalf("seed UFW state: %v", err)
	}

	cmd := exec.Command("bash", scriptPath, "purge")
	cmd.Env = append(os.Environ(), "PATH="+binDir+":"+os.Getenv("PATH"), "HY2_MOCK_LOG="+logFile, "HY2_MOCK_FAIL_UFW_DELETE=1")
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("purge unexpectedly succeeded despite failed UFW deletion: %s", output)
	}
	if !strings.Contains(string(output), "failed to delete managed UFW rule") {
		t.Fatalf("purge did not report the failed UFW deletion: %v\n%s", err, output)
	}
}

func TestHy2ForwardPurgeSurfacesNftablesDeleteFailures(t *testing.T) {
	repoRoot := mustRepoRoot(t)
	workDir := t.TempDir()
	binDir := filepath.Join(workDir, "bin")
	stateDir := filepath.Join(workDir, "state")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatalf("mkdir state: %v", err)
	}
	installFirewallTestTools(t, binDir)
	if err := os.WriteFile(filepath.Join(binDir, "nft"), []byte(mockNftScript(t)), 0o755); err != nil {
		t.Fatalf("write mock nft: %v", err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "ufw"), []byte("#!/usr/bin/env bash\nprintf 'Status: inactive\\n'\n"), 0o755); err != nil {
		t.Fatalf("write inactive ufw mock: %v", err)
	}
	env := append(os.Environ(), "PATH="+binDir+":"+os.Getenv("PATH"), "HY2_FORWARD_BACKEND=nftables", "HY2_MOCK_LOG="+filepath.Join(workDir, "nft.log"), "HY2_MOCK_STATE_DIR="+stateDir)
	if err := runHy2ForwardScriptWithEnv(repoRoot, env, "apply", "nft-purge-failure", 12345, []int{443}); err != nil {
		t.Fatalf("seed nftables chain: %v", err)
	}

	scriptPath := writeHy2ForwardScriptCopy(t, repoRoot, workDir)
	cmd := exec.Command("bash", scriptPath, "purge")
	cmd.Env = append(env, "HY2_MOCK_FAIL_NFT_DELETE=1")
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("purge unexpectedly succeeded despite failed nftables deletion: %s", output)
	}
	if !strings.Contains(string(output), "failed to delete NovaPanel nftables chain") {
		t.Fatalf("purge did not report the failed nftables deletion: %v\n%s", err, output)
	}
}

func TestRunHy2ForwardScriptPurgeRemovesUfwLiveRedirects(t *testing.T) {
	workDir := t.TempDir()
	binDir := filepath.Join(workDir, "bin")
	etcDir := filepath.Join(workDir, "etc", "ufw")
	stateDir := filepath.Join(workDir, "state")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	if err := os.MkdirAll(etcDir, 0o755); err != nil {
		t.Fatalf("mkdir ufw dir: %v", err)
	}
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatalf("mkdir state dir: %v", err)
	}
	installFirewallTestTools(t, binDir)

	if err := os.WriteFile(filepath.Join(binDir, "ufw"), []byte(mockUfwScript(t)), 0o755); err != nil {
		t.Fatalf("write mock ufw: %v", err)
	}
	for _, name := range []string{"chmod", "chown"} {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte("#!/usr/bin/env bash\nexit 0\n"), 0o755); err != nil {
			t.Fatalf("write mock %s: %v", name, err)
		}
	}
	mockIptables := mockDirectRedirectIptablesScript(t)
	if err := os.WriteFile(filepath.Join(binDir, "iptables"), []byte(mockIptables), 0o755); err != nil {
		t.Fatalf("write mock iptables: %v", err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "ip6tables"), []byte(mockIptables), 0o755); err != nil {
		t.Fatalf("write mock ip6tables: %v", err)
	}

	beforeRules := `*nat
:PREROUTING ACCEPT [0:0]
# NOVAPANEL HY2 BEGIN NPHY2_demo ip
-A PREROUTING -p tcp --dport 443 -j REDIRECT --to-ports 443
-A PREROUTING -p udp --dport 443 -j REDIRECT --to-ports 443
# NOVAPANEL HY2 END NPHY2_demo ip
COMMIT
`
	before6Rules := strings.ReplaceAll(beforeRules, " ip", " ip6")
	if err := os.WriteFile(filepath.Join(etcDir, "before.rules"), []byte(beforeRules), 0o644); err != nil {
		t.Fatalf("write before.rules: %v", err)
	}
	if err := os.WriteFile(filepath.Join(etcDir, "before6.rules"), []byte(before6Rules), 0o644); err != nil {
		t.Fatalf("write before6.rules: %v", err)
	}
	managedMarkerHex := fmt.Sprintf("%x", []byte("NovaPanel NPHY2_orphan"))
	userRules := fmt.Sprintf(`*filter
### RULES ###

### tuple ### allow udp 443 0.0.0.0/0 any 0.0.0.0/0 in comment=%s
-A ufw-user-input -p udp --dport 443 -j ACCEPT
### tuple ### allow tcp 2222 0.0.0.0/0 any 0.0.0.0/0 in
-A ufw-user-input -p tcp --dport 2222 -j ACCEPT

### END RULES ###
COMMIT
`, managedMarkerHex)
	if err := os.WriteFile(filepath.Join(etcDir, "user.rules"), []byte(userRules), 0o644); err != nil {
		t.Fatalf("write user.rules: %v", err)
	}

	for _, bin := range []string{"iptables", "ip6tables"} {
		for _, protocol := range []string{"tcp", "udp"} {
			key := filepath.Join(stateDir, fmt.Sprintf("%s.%s.443.443.count", bin, protocol))
			if err := os.WriteFile(key, []byte("3"), 0o644); err != nil {
				t.Fatalf("seed live redirect count: %v", err)
			}
		}
	}

	scriptCopy, err := os.ReadFile(filepath.Join(mustRepoRoot(t), "scripts", "hy2-forward.sh"))
	if err != nil {
		t.Fatalf("read script: %v", err)
	}
	replaced := strings.NewReplacer(
		"/etc/ufw/before.rules", filepath.Join(etcDir, "before.rules"),
		"/etc/ufw/before6.rules", filepath.Join(etcDir, "before6.rules"),
		"/etc/ufw/user.rules", filepath.Join(etcDir, "user.rules"),
		"/etc/ufw/user6.rules", filepath.Join(etcDir, "user6.rules"),
	).Replace(string(scriptCopy))
	scriptPath := filepath.Join(workDir, "hy2-forward.sh")
	if err := os.WriteFile(scriptPath, []byte(replaced), 0o755); err != nil {
		t.Fatalf("write script copy: %v", err)
	}

	env := append(os.Environ(),
		"PATH="+binDir+":"+os.Getenv("PATH"),
		"HY2_MOCK_STATE_DIR="+stateDir,
		"HY2_MOCK_LOG="+filepath.Join(workDir, "purge.log"),
	)
	cmd := exec.Command("bash", scriptPath, "purge")
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("purge failed: %v\n%s", err, string(out))
	}

	for _, bin := range []string{"iptables", "ip6tables"} {
		for _, protocol := range []string{"tcp", "udp"} {
			key := filepath.Join(stateDir, fmt.Sprintf("%s.%s.443.443.count", bin, protocol))
			data, err := os.ReadFile(key)
			if err != nil {
				t.Fatalf("read live redirect count: %v", err)
			}
			if strings.TrimSpace(string(data)) != "0" {
				t.Fatalf("%s %s live redirect count was not cleared: %s", bin, protocol, string(data))
			}
		}
	}

	afterRules, err := os.ReadFile(filepath.Join(etcDir, "before.rules"))
	if err != nil {
		t.Fatalf("read before.rules after purge: %v", err)
	}
	after6Rules, err := os.ReadFile(filepath.Join(etcDir, "before6.rules"))
	if err != nil {
		t.Fatalf("read before6.rules after purge: %v", err)
	}
	if bytes.Contains(afterRules, []byte("NOVAPANEL HY2 BEGIN")) || bytes.Contains(after6Rules, []byte("NOVAPANEL HY2 BEGIN")) {
		t.Fatalf("purge did not strip UFW marker blocks:\n%s\n%s", string(afterRules), string(after6Rules))
	}
	cleanedUserRules, err := os.ReadFile(filepath.Join(etcDir, "user.rules"))
	if err != nil {
		t.Fatalf("read user.rules after purge: %v", err)
	}
	if bytes.Contains(cleanedUserRules, []byte(managedMarkerHex)) || !bytes.Contains(cleanedUserRules, []byte("--dport 2222")) {
		t.Fatalf("purge did not selectively remove NovaPanel UFW allow rules:\n%s", string(cleanedUserRules))
	}
}

func mustRepoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("get wd: %v", err)
	}
	return filepath.Clean(filepath.Join(wd, ".."))
}

func installFirewallTestTools(t *testing.T, binDir string) {
	t.Helper()
	if _, err := exec.LookPath("sha256sum"); err != nil {
		shasumPath, err := exec.LookPath("shasum")
		if err != nil {
			t.Fatalf("neither sha256sum nor shasum is available for the mocked firewall test: %v", err)
		}
		shim := fmt.Sprintf("#!/bin/sh\nexec %q -a 256 \"$@\"\n", shasumPath)
		if err := os.WriteFile(filepath.Join(binDir, "sha256sum"), []byte(shim), 0o755); err != nil {
			t.Fatalf("write sha256sum compatibility shim: %v", err)
		}
	}
	stubs := map[string]string{
		"iptables":  "#!/bin/sh\n[ \"$1\" = -t ] && shift 2\ncase \"$1\" in -C) exit 1 ;; -S) exit 0 ;; esac\nexit 0\n",
		"ip6tables": "#!/bin/sh\n[ \"$1\" = -t ] && shift 2\ncase \"$1\" in -C) exit 1 ;; -S) exit 0 ;; esac\nexit 0\n",
		"nft":       "#!/bin/sh\nif [ \"$1\" = -a ] && [ \"$2\" = list ]; then echo 'Error: No such file or directory' >&2; exit 1; fi\nexit 0\n",
		"ufw":       "#!/bin/sh\ncase \"$1\" in status) echo 'Status: inactive'; exit 0 ;; esac\nexit 0\n",
	}
	for name, body := range stubs {
		path := filepath.Join(binDir, name)
		if _, err := os.Stat(path); err == nil {
			continue
		} else if !os.IsNotExist(err) {
			t.Fatalf("inspect firewall mock %s: %v", name, err)
		}
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatalf("write firewall mock %s: %v", name, err)
		}
	}
}

func writeHy2ForwardScriptCopy(t *testing.T, repoRoot, workDir string) string {
	t.Helper()
	etcDir := filepath.Join(workDir, "etc", "ufw")
	if err := os.MkdirAll(etcDir, 0o755); err != nil {
		t.Fatalf("mkdir isolated ufw dir: %v", err)
	}
	script, err := os.ReadFile(filepath.Join(repoRoot, "scripts", "hy2-forward.sh"))
	if err != nil {
		t.Fatalf("read forwarding script: %v", err)
	}
	replaced := strings.NewReplacer(
		"/etc/ufw/before.rules", filepath.Join(etcDir, "before.rules"),
		"/etc/ufw/before6.rules", filepath.Join(etcDir, "before6.rules"),
		"/etc/ufw/user.rules", filepath.Join(etcDir, "user.rules"),
		"/etc/ufw/user6.rules", filepath.Join(etcDir, "user6.rules"),
	).Replace(string(script))
	scriptPath := filepath.Join(workDir, "hy2-forward.sh")
	if err := os.WriteFile(scriptPath, []byte(replaced), 0o755); err != nil {
		t.Fatalf("write isolated forwarding script: %v", err)
	}
	return scriptPath
}

func runHy2ForwardScriptWithEnv(repoRoot string, env []string, action string, tag string, listenPort int, ports []int) error {
	workDir, err := os.MkdirTemp("", "hy2-forward-test-*")
	if err != nil {
		return fmt.Errorf("mktemp script dir: %w", err)
	}
	defer os.RemoveAll(workDir)

	etcDir := filepath.Join(workDir, "etc", "ufw")
	if err := os.MkdirAll(filepath.Dir(etcDir), 0o755); err != nil {
		return fmt.Errorf("mkdir isolated etc dir: %w", err)
	}
	if err := os.MkdirAll(etcDir, 0o755); err != nil {
		return fmt.Errorf("mkdir ufw dir: %w", err)
	}
	scriptCopy, err := os.ReadFile(filepath.Join(repoRoot, "scripts", "hy2-forward.sh"))
	if err != nil {
		return fmt.Errorf("read script: %w", err)
	}
	replaced := strings.NewReplacer(
		"/etc/ufw/before.rules", filepath.Join(etcDir, "before.rules"),
		"/etc/ufw/before6.rules", filepath.Join(etcDir, "before6.rules"),
		"/etc/ufw/user.rules", filepath.Join(etcDir, "user.rules"),
		"/etc/ufw/user6.rules", filepath.Join(etcDir, "user6.rules"),
	).Replace(string(scriptCopy))
	scriptPath := filepath.Join(workDir, "hy2-forward.sh")
	if err := os.WriteFile(scriptPath, []byte(replaced), 0o755); err != nil {
		return fmt.Errorf("write script copy: %w", err)
	}

	args := []string{scriptPath, action, tag, fmt.Sprint(listenPort), joinPorts(ports)}
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Env = env
	cmd.Dir = repoRoot
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(output)))
	}
	return nil
}

func hy2ChainName(tag string) string {
	sum := sha256.Sum256([]byte(tag))
	return "NPHY2_" + fmt.Sprintf("%x", sum)[:12]
}

func mockIptablesScript(t *testing.T) string {
	t.Helper()
	return `#!/usr/bin/env bash
set -euo pipefail

state_dir="${HY2_MOCK_STATE_DIR:?}"
log_file="${HY2_MOCK_LOG:?}"
cmd="$(basename "$0")"
printf '%s %s\n' "$cmd" "$*" >> "$log_file"

chain_name_file="${state_dir}/${cmd}.chain_name"
jump_file="${state_dir}/${cmd}.jump"
rules_file="${state_dir}/${cmd}.rules"

if [[ "${1:-}" == "-t" ]]; then
  shift 2
fi

case "${1:-}" in
  -N)
    if [[ "${HY2_MOCK_FAIL_CREATE:-0}" == "1" ]]; then
      echo "mocked iptables chain-create failure" >&2
      exit 2
    fi
    if [[ -f "$chain_name_file" ]]; then
      echo "chain already exists" >&2
      exit 1
    fi
    printf '%s' "${2:-}" > "$chain_name_file"
    : > "$rules_file"
    ;;
  -F)
    if [[ "${HY2_MOCK_FAIL_FLUSH:-0}" == "1" ]]; then
      echo "mocked iptables chain-flush failure" >&2
      exit 2
    fi
    : > "$rules_file"
    ;;
  -X)
    rm -f "$chain_name_file" "$jump_file" "$rules_file"
    ;;
  -C)
    if [[ "${2:-}" == "PREROUTING" && "${5:-}" == "-j" && "${6:-}" == NPHY2_* ]]; then
      case "${HY2_MOCK_NFT_CHECK:-}" in
        missing) echo "iptables v1.8.11 (nf_tables): Chain '${6}' does not exist" >&2; exit 2 ;;
        permission) echo "iptables: Permission denied" >&2; exit 2 ;;
      esac
    fi
    [[ -f "$jump_file" ]]
    ;;
  -A)
    if [[ "${2:-}" == "PREROUTING" ]]; then
      touch "$jump_file"
    else
      printf '%s\n' "$*" >> "$rules_file"
    fi
    ;;
  -D)
    if [[ "${HY2_MOCK_FAIL_DELETE:-0}" == "1" ]]; then
      echo "mocked iptables delete failure" >&2
      exit 2
    fi
    rm -f "$jump_file"
    ;;
  -S)
    if [[ -z "${2:-}" && "${HY2_MOCK_FAIL_LIST:-0}" == "1" ]]; then
      echo "iptables: Permission denied" >&2
      exit 4
    fi
    if [[ -n "${2:-}" && ( ! -f "$chain_name_file" || "$(cat "$chain_name_file")" != "${2}" ) ]]; then
      echo "chain does not exist" >&2
      exit 1
    fi
    if [[ -f "$chain_name_file" ]]; then
      chain="$(cat "$chain_name_file")"
      printf ':%s - [0:0]\n' "$chain"
      if [[ -f "$jump_file" ]]; then
        printf -- '-A PREROUTING -p udp -j %s\n' "$chain"
      fi
      if [[ -f "$rules_file" ]]; then
        cat "$rules_file"
      fi
    fi
    ;;
esac
`
}

func mockNftScript(t *testing.T) string {
	t.Helper()
	return `#!/usr/bin/env bash
set -euo pipefail

state_dir="${HY2_MOCK_STATE_DIR:?}"
log_file="${HY2_MOCK_LOG:?}"
cmd="$(basename "$0")"
printf '%s %s\n' "$cmd" "$*" >> "$log_file"

family="${3:-}"
table_file="${state_dir}/${family}.table"
chain_name_file="${state_dir}/${family}.chain_name"
rules_file="${state_dir}/${family}.rules"

case "${1:-}" in
  list|-a)
    if [[ "${1:-}" == "-a" ]]; then
      shift
    fi
    if [[ "${1:-}" == "list" && "${2:-}" == "table" ]]; then
      family="${3:-}"
      table_file="${state_dir}/${family}.table"
      chain_name_file="${state_dir}/${family}.chain_name"
      if [[ ! -f "$table_file" ]]; then
        echo "Error: No such file or directory" >&2
        exit 1
      fi
      printf 'table %s nat {\n' "$family"
      if [[ -f "$chain_name_file" ]]; then
        printf 'chain %s {\n' "$(cat "$chain_name_file")"
      fi
    fi
    ;;
  add)
    case "${2:-}" in
      table)
        if [[ "${HY2_MOCK_FAIL_NFT_ADD_TABLE:-0}" == "1" ]]; then
          echo "mocked nft table-create failure" >&2
          exit 2
        fi
        : > "$table_file"
        ;;
      chain)
        printf '%s' "${5:-}" > "$chain_name_file"
        : > "$rules_file"
        ;;
      rule)
        printf '%s\n' "$*" >> "$rules_file"
        ;;
    esac
    ;;
  delete)
    if [[ "${HY2_MOCK_FAIL_NFT_DELETE:-0}" == "1" ]]; then
      echo "mocked nft delete failure" >&2
      exit 2
    fi
    rm -f "$chain_name_file" "$rules_file"
    ;;
  -a)
    if [[ "${2:-}" == "list" && "${3:-}" == "table" ]]; then
      family="${4:-}"
      chain_name_file="${state_dir}/${family}.chain_name"
      if [[ -f "$chain_name_file" ]]; then
        printf 'chain %s {\n' "$(cat "$chain_name_file")"
      fi
    fi
    ;;
esac
`
}

func mockUfwScript(t *testing.T) string {
	t.Helper()
	return `#!/usr/bin/env bash
set -euo pipefail

log_file="${HY2_MOCK_LOG:?}"
state_file="${log_file}.state"
printf '%s %s\n' "$(basename "$0")" "$*" >> "$log_file"

case "${1:-}" in
  status)
    printf 'Status: active\n'
    if [[ "${2:-}" == "numbered" && -f "$state_file" ]]; then
      number=0
      while IFS='|' read -r target marker; do
        [[ -n "$target" ]] || continue
        number=$((number + 1))
        printf '[ %d] %s ALLOW IN Anywhere # %s\n' "$number" "$target" "$marker"
      done < "$state_file"
    fi
    ;;
  allow)
    printf '%s|%s\n' "${2:-}" "${4:-}" >> "$state_file"
    ;;
  --force)
    if [[ "${HY2_MOCK_FAIL_UFW_DELETE:-0}" == "1" ]]; then
      echo "mocked UFW delete failure" >&2
      exit 2
    fi
    if [[ "${2:-}" == "delete" && "${3:-}" =~ ^[0-9]+$ && -f "$state_file" ]]; then
      awk -v number="${3}" 'NR != number' "$state_file" > "${state_file}.tmp"
      mv "${state_file}.tmp" "$state_file"
    fi
    ;;
  reload)
	if [[ "${HY2_MOCK_FAIL_UFW_RELOAD:-0}" == "1" ]]; then
	  echo "mocked UFW reload failure" >&2
	  exit 2
	fi
    :
    ;;
esac
`
}

func mockDirectRedirectIptablesScript(t *testing.T) string {
	t.Helper()
	return `#!/usr/bin/env bash
set -euo pipefail

state_dir="${HY2_MOCK_STATE_DIR:?}"
log_file="${HY2_MOCK_LOG:?}"
cmd="$(basename "$0")"
printf '%s %s\n' "$cmd" "$*" >> "$log_file"

if [[ "${1:-}" == "-t" ]]; then
  shift 2
fi

extract_arg() {
  local name="$1"
  shift
  while [[ "$#" -gt 0 ]]; do
    if [[ "$1" == "$name" && "$#" -gt 1 ]]; then
      printf '%s' "$2"
      return 0
    fi
    shift
  done
}

protocol="$(extract_arg "-p" "$@")"
port="$(extract_arg "--dport" "$@")"
target="$(extract_arg "--to-ports" "$@")"
count_file="${state_dir}/${cmd}.${protocol}.${port}.${target}.count"

case "${1:-}" in
  -C)
    count=0
    if [[ -f "$count_file" ]]; then
      count="$(cat "$count_file")"
    fi
    [[ "$count" -gt 0 ]]
    ;;
  -D)
    count=0
    if [[ -f "$count_file" ]]; then
      count="$(cat "$count_file")"
    fi
    if [[ "$count" -gt 0 ]]; then
      printf '%s' "$((count - 1))" > "$count_file"
    fi
    ;;
  -S)
    :
    ;;
esac
`
}
