package service

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/CatMsg/NovaPanel/logger"
	"github.com/op/go-logging"
)

func TestStartMieruRuntimeWaitsForRunningStatus(t *testing.T) {
	workDir := t.TempDir()
	binary := filepath.Join(workDir, "mita")
	script := `#!/usr/bin/env bash
set -euo pipefail
case "${1:-}" in
  run)
    touch "${MITA_UDS_PATH}.ready"
    trap 'rm -f "${MITA_UDS_PATH}.ready"; exit 0' TERM INT
    while :; do sleep 1; done
    ;;
  status)
    [[ -f "${MITA_UDS_PATH}.ready" ]]
    printf 'RUNNING\n'
    ;;
esac
`
	if err := os.WriteFile(binary, []byte(script), 0755); err != nil {
		t.Fatalf("write fake mita: %v", err)
	}

	configPath := filepath.Join(workDir, "server.json")
	socketPath := filepath.Join(workDir, "mita.sock")
	runtimeState, err := startMieruRuntime(binary, configPath, socketPath, nil)
	if err != nil {
		t.Fatalf("start fake mita: %v", err)
	}
	if !runtimeState.running.Load() {
		t.Fatal("fake mita was not marked running after readiness check")
	}
	stopMieruRuntime(runtimeState)
	if runtimeState.running.Load() {
		t.Fatal("fake mita was still running after stop")
	}
}

func TestMieruSyncAndWatchdogAreDisabledInDevelopmentSafeMode(t *testing.T) {
	t.Setenv("NOVAS_DEVELOPMENT_DEFAULT_ADMIN", "1")
	t.Setenv("NOVAS_DEVELOPMENT_ENABLE_DATA_PLANE", "")
	service := NewMieruService()
	if err := service.SyncFromDB(); err != nil {
		t.Fatalf("sync Mieru in development safe mode: %v", err)
	}
	service.StartWatchdog()
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.active != nil || service.watchCancel != nil {
		t.Fatal("development safe mode started a Mieru runtime or watchdog")
	}
}

func TestWriteMitaServerConfigPayloadDoesNotFollowPredictableTempSymlink(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "mieru")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "server.json")
	targetPath := filepath.Join(dir, "sensitive-target")
	tempPath := configPath + ".tmp"
	originalTarget := []byte("do not overwrite")
	payload := []byte(`{"users":[{"name":"client","hashedPassword":"hash"}]}`)
	if err := os.WriteFile(targetPath, originalTarget, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(targetPath, tempPath); err != nil {
		t.Fatal(err)
	}

	if err := writeMitaServerConfigPayload(configPath, payload); err != nil {
		t.Fatalf("write config payload: %v", err)
	}

	gotTarget, err := os.ReadFile(targetPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotTarget) != string(originalTarget) {
		t.Fatalf("symlink target was overwritten: %q", gotTarget)
	}
	info, err := os.Lstat(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		t.Fatal("config path was replaced by a symlink")
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("config mode = %04o, want 0600", info.Mode().Perm())
	}
	directoryInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if directoryInfo.Mode().Perm() != 0o700 {
		t.Fatalf("config directory mode = %04o, want 0700", directoryInfo.Mode().Perm())
	}
	gotConfig, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotConfig) != string(payload) {
		t.Fatalf("config payload = %q, want %q", gotConfig, payload)
	}
}

func TestRequiresMitaRestartOnlyForNonReloadableFields(t *testing.T) {
	base := []byte(`{"portBindings":[{"port":20000,"protocol":"TCP"}],"users":[{"name":"one","hashedPassword":"abc"}],"loggingLevel":"INFO","mtu":1400,"dns":{"dualStack":"PREFER_IPv4"}}`)
	reloadable := []byte(`{"portBindings":[{"port":20000,"protocol":"TCP"}],"users":[{"name":"one","hashedPassword":"abc"},{"name":"two","hashedPassword":"def"}],"loggingLevel":"DEBUG","mtu":1400,"dns":{"dualStack":"PREFER_IPv4"}}`)
	if requiresMitaRestart(base, reloadable) {
		t.Fatal("reloadable Mieru changes unexpectedly require restart")
	}
	credentialChanged := []byte(`{"portBindings":[{"port":20001,"protocol":"TCP"}],"users":[{"name":"one","hashedPassword":"def"}],"loggingLevel":"INFO","mtu":1400,"dns":{"dualStack":"PREFER_IPv4"}}`)
	if !requiresMitaRestart(base, credentialChanged) {
		t.Fatal("Mieru credential changes should restart the service to close existing sessions")
	}
	userRemoved := []byte(`{"portBindings":[{"port":20001,"protocol":"TCP"}],"users":[],"loggingLevel":"INFO","mtu":1400,"dns":{"dualStack":"PREFER_IPv4"}}`)
	if !requiresMitaRestart(base, userRemoved) {
		t.Fatal("removing a Mieru user should restart the service to enforce access immediately")
	}
	trafficPattern := []byte(`{"portBindings":[{"port":20001,"protocol":"TCP"}],"users":[{"name":"one","hashedPassword":"def"}],"loggingLevel":"INFO","trafficPattern":{"seed":1031},"mtu":1400,"dns":{"dualStack":"PREFER_IPv4"}}`)
	if !requiresMitaRestart(base, trafficPattern) {
		t.Fatal("Mieru traffic pattern change should require restart")
	}
	portChanged := []byte(`{"portBindings":[{"port":20001,"protocol":"TCP"}],"users":[{"name":"one","hashedPassword":"abc"}],"loggingLevel":"INFO","mtu":1400,"dns":{"dualStack":"PREFER_IPv4"}}`)
	if !requiresMitaRestart(base, portChanged) {
		t.Fatal("Mieru listen port change should require restart")
	}
	mtuChanged := []byte(`{"portBindings":[{"port":20000,"protocol":"TCP"}],"users":[{"name":"one","hashedPassword":"abc"}],"loggingLevel":"INFO","mtu":1380,"dns":{"dualStack":"PREFER_IPv4"}}`)
	if !requiresMitaRestart(base, mtuChanged) {
		t.Fatal("Mieru MTU change should require restart")
	}
	egressChanged := []byte(`{"portBindings":[{"port":20000,"protocol":"TCP"}],"users":[{"name":"one","hashedPassword":"abc"}],"loggingLevel":"INFO","mtu":1400,"dns":{"dualStack":"PREFER_IPv4"},"egress":{"proxies":[{"name":"novapanel","protocol":"SOCKS5_PROXY_PROTOCOL","host":"127.0.0.1","port":39000}],"rules":[{"ipRanges":["*"],"domainNames":["*"],"action":"PROXY","proxyNames":["novapanel"]}]}}`)
	if !requiresMitaRestart(base, egressChanged) {
		t.Fatal("Mieru egress bridge change should require restart")
	}
}

func TestParseMieruConnectionSourceIPs(t *testing.T) {
	payload := []byte(`{"items":[{"userName":"alice","remoteAddr":"203.0.113.8:41000","state":"ESTABLISHED"},{"userName":"alice","remoteAddr":"203.0.113.8:42000","state":"ESTABLISHED"},{"userName":"alice","remoteAddr":"[2001:db8::8]:43000","state":"ESTABLISHED"},{"userName":"alice","remoteAddr":"198.51.100.4:44000","state":"CLOSED"},{"userName":"Alice","remoteAddr":"192.0.2.6:46000","state":"ESTABLISHED"},{"userName":"bob","remoteAddr":"example.com:45000","state":"ESTABLISHED"}]}`)

	got, err := parseMieruConnectionSourceIPs(payload)
	if err != nil {
		t.Fatalf("parse Mieru connections: %v", err)
	}
	want := []string{"2001:db8::8", "203.0.113.8"}
	if !reflect.DeepEqual(got["alice"], want) {
		t.Fatalf("alice source IPs = %#v, want %#v", got["alice"], want)
	}
	if !reflect.DeepEqual(got["Alice"], []string{"192.0.2.6"}) {
		t.Fatalf("case-sensitive Alice source IPs = %#v", got["Alice"])
	}
	if _, exists := got["bob"]; exists {
		t.Fatalf("invalid or unauthenticated source unexpectedly included: %#v", got["bob"])
	}
}

func TestMieruSourceIPsForUserRequiresFreshMatchingRuntime(t *testing.T) {
	service := NewMieruService()
	runtimeState := &mieruRuntime{}
	runtimeState.running.Store(true)
	service.active = runtimeState
	service.inboundTag = "mieru-in"
	service.sourceIPs = map[string][]string{"Alice": {"203.0.113.8"}}
	service.sourceIPsUpdated = time.Now()

	got := service.SourceIPsForUser("mieru-in", "Alice")
	if !reflect.DeepEqual(got, []string{"203.0.113.8"}) {
		t.Fatalf("SourceIPsForUser() = %#v", got)
	}
	got[0] = "198.51.100.1"
	if service.SourceIPsForUser("mieru-in", "Alice")[0] != "203.0.113.8" {
		t.Fatal("caller mutated the cached IP list")
	}
	if service.SourceIPsForUser("other", "alice") != nil {
		t.Fatal("source IPs were returned for a different inbound")
	}
	service.sourceIPsUpdated = time.Now().Add(-mieruSourceIPMaxAge - time.Second)
	if service.SourceIPsForUser("mieru-in", "alice") != nil {
		t.Fatal("stale source IPs were returned")
	}
}

func TestMergeEnvironmentOverridesExistingKey(t *testing.T) {
	got := mergeEnvironment([]string{"A=old", "KEEP=yes"}, []string{"A=new", "B=value"})
	if !reflect.DeepEqual(got, []string{"KEEP=yes", "A=new", "B=value"}) {
		t.Fatalf("mergeEnvironment() = %#v", got)
	}
}

func TestMieruWatchdogRequiresConsecutiveFailures(t *testing.T) {
	logger.InitLogger(logging.ERROR)
	service := NewMieruService()
	runtimeState := &mieruRuntime{}
	runtimeState.running.Store(true)
	service.active = runtimeState
	service.total = 1

	for attempt := 1; attempt < mieruWatchThreshold; attempt++ {
		if service.recordWatchdogResult(runtimeState, errors.New("probe failed")) {
			t.Fatalf("watchdog requested restart after only %d failures", attempt)
		}
	}
	if !service.recordWatchdogResult(runtimeState, errors.New("probe failed")) {
		t.Fatal("watchdog did not request restart at the failure threshold")
	}
	if service.recordWatchdogResult(runtimeState, nil) {
		t.Fatal("successful probe requested a restart")
	}
	if service.watchFailures != 0 {
		t.Fatalf("successful probe left %d failures", service.watchFailures)
	}
}

func TestProbeMieruBridgePerformsSOCKSHandshake(t *testing.T) {
	const (
		username = "alice"
		password = "0123456789abcdef"
	)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer listener.Close()
	serverErr := make(chan error, 1)
	go func() {
		connection, err := listener.Accept()
		if err != nil {
			serverErr <- err
			return
		}
		defer connection.Close()
		_ = connection.SetDeadline(time.Now().Add(time.Second))
		hello := make([]byte, 3)
		if _, err := io.ReadFull(connection, hello); err != nil {
			serverErr <- err
			return
		}
		if string(hello) != string([]byte{0x05, 0x01, 0x02}) {
			serverErr <- errors.New("unexpected SOCKS5 greeting")
			return
		}
		if _, err = connection.Write([]byte{0x05, 0x02}); err != nil {
			serverErr <- err
			return
		}
		authHeader := make([]byte, 2)
		if _, err = io.ReadFull(connection, authHeader); err != nil {
			serverErr <- err
			return
		}
		if authHeader[0] != 0x01 || int(authHeader[1]) != len(username) {
			serverErr <- errors.New("unexpected SOCKS5 authentication header")
			return
		}
		authPayload := make([]byte, len(username)+1)
		if _, err = io.ReadFull(connection, authPayload); err != nil {
			serverErr <- err
			return
		}
		if string(authPayload[:len(username)]) != username || int(authPayload[len(username)]) != len(password) {
			serverErr <- errors.New("unexpected SOCKS5 username")
			return
		}
		passwordPayload := make([]byte, len(password))
		if _, err = io.ReadFull(connection, passwordPayload); err != nil {
			serverErr <- err
			return
		}
		if string(passwordPayload) != password {
			serverErr <- errors.New("unexpected SOCKS5 password")
			return
		}
		_, err = connection.Write([]byte{0x01, 0x00})
		serverErr <- err
	}()

	address := listener.Addr().(*net.TCPAddr)
	payload, err := json.Marshal(mitaServerConfig{Users: []mitaUser{{
		Name: username, HashedPassword: password,
	}}, Egress: mitaEgress{
		Proxies: []mitaEgressProxy{{
			Name:     mieruBridgeProxyName,
			Protocol: "SOCKS5_PROXY_PROTOCOL",
			Host:     address.IP.String(),
			Port:     address.Port,
		}},
	}})
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	if err := probeMieruBridge(payload); err != nil {
		t.Fatalf("probe bridge: %v", err)
	}
	if err := <-serverErr; err != nil {
		t.Fatalf("SOCKS server: %v", err)
	}
}

func TestProbeMieruBridgeRejectsUnavailableBridge(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	payload := []byte(`{"users":[{"name":"alice","hashedPassword":"hash"}],"egress":{"proxies":[{"name":"novapanel","protocol":"SOCKS5_PROXY_PROTOCOL","host":"127.0.0.1","port":` + strconv.Itoa(port) + `}]}}`)
	if err := probeMieruBridge(payload); err == nil {
		t.Fatal("unavailable bridge passed the watchdog probe")
	}
}

func TestProbeMieruBridgeRequiresProbeUser(t *testing.T) {
	payload := []byte(`{"egress":{"proxies":[{"name":"novapanel","protocol":"SOCKS5_PROXY_PROTOCOL","host":"127.0.0.1","port":1080}]}}`)
	if err := probeMieruBridge(payload); err == nil {
		t.Fatal("bridge probe passed without an authenticated user")
	}
}

func TestBuildMieruAuthRequestRejectsOversizedCredentials(t *testing.T) {
	if _, err := buildMieruAuthRequest(strings.Repeat("u", 256), "password"); err == nil {
		t.Fatal("oversized username was accepted")
	}
	if _, err := buildMieruAuthRequest("username", strings.Repeat("p", 256)); err == nil {
		t.Fatal("oversized password was accepted")
	}
	request, err := buildMieruAuthRequest("user", "pass")
	if err != nil {
		t.Fatalf("valid credentials were rejected: %v", err)
	}
	if string(request) != string([]byte{0x01, 0x04, 'u', 's', 'e', 'r', 0x04, 'p', 'a', 's', 's'}) {
		t.Fatalf("unexpected authentication request: %x", request)
	}
}

func TestMieruCaptureOutputTruncatesOversizedLines(t *testing.T) {
	runtimeState := &mieruRuntime{logs: make([]string, 0, mieruLogLimit)}
	line := strings.Repeat("界", mieruMaxLogLineBytes)
	runtimeState.captureOutput(strings.NewReader(line + "\n"))

	runtimeState.mu.Lock()
	defer runtimeState.mu.Unlock()
	if len(runtimeState.logs) != 1 {
		t.Fatalf("captured %d lines, want 1", len(runtimeState.logs))
	}
	got := runtimeState.logs[0]
	if len(got) > mieruMaxLogLineBytes {
		t.Fatalf("stored log line is %d bytes, max is %d", len(got), mieruMaxLogLineBytes)
	}
	if !utf8.ValidString(got) {
		t.Fatal("truncated log line is not valid UTF-8")
	}
	if !strings.HasSuffix(got, mieruLogTruncatedMark) {
		t.Fatalf("truncated log line lacks marker: %q", got[len(got)-len(mieruLogTruncatedMark):])
	}
}

func TestMieruCaptureOutputDrainsOversizedPipeAndContinues(t *testing.T) {
	runtimeState := &mieruRuntime{logs: make([]string, 0, mieruLogLimit)}
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	writeDone := make(chan error, 1)
	payload := strings.Repeat("x", (1<<20)+1) + "\nnext line\n"
	go func() {
		_, err := io.WriteString(writer, payload)
		_ = writer.CloseWithError(err)
		writeDone <- err
	}()

	runtimeState.captureOutput(reader)
	select {
	case err := <-writeDone:
		if err != nil {
			t.Fatalf("write child output: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reader stopped draining the child output pipe")
	}

	runtimeState.mu.Lock()
	defer runtimeState.mu.Unlock()
	if len(runtimeState.logs) != 2 {
		t.Fatalf("captured %d log lines, want 2: %#v", len(runtimeState.logs), runtimeState.logs)
	}
	first := runtimeState.logs[0]
	if len(first) > mieruMaxLogLineBytes || !utf8.ValidString(first) || !strings.HasSuffix(first, mieruLogTruncatedMark) {
		t.Fatalf("oversized line was not safely truncated: bytes=%d validUTF8=%v line=%q", len(first), utf8.ValidString(first), first)
	}
	if runtimeState.logs[1] != "next line" {
		t.Fatalf("log after oversized line = %q, want %q", runtimeState.logs[1], "next line")
	}
	if runtimeState.lastError != "" {
		t.Fatalf("oversized output set runtime error: %q", runtimeState.lastError)
	}
}

func TestMieruCaptureOutputMarksTruncatedInternalWhitespace(t *testing.T) {
	runtimeState := &mieruRuntime{logs: make([]string, 0, mieruLogLimit)}
	runtimeState.captureOutput(strings.NewReader("start" + strings.Repeat(" ", mieruMaxLogLineBytes*2) + "end\n"))

	runtimeState.mu.Lock()
	defer runtimeState.mu.Unlock()
	if len(runtimeState.logs) != 1 {
		t.Fatalf("captured %d log lines, want 1", len(runtimeState.logs))
	}
	got := runtimeState.logs[0]
	if len(got) != mieruMaxLogLineBytes || !strings.HasPrefix(got, "start") || !strings.HasSuffix(got, mieruLogTruncatedMark) {
		t.Fatalf("long internal whitespace was not truncated consistently: bytes=%d line=%q", len(got), got)
	}
}

func TestMieruCaptureOutputTrimsUnboundedOuterWhitespace(t *testing.T) {
	runtimeState := &mieruRuntime{logs: make([]string, 0, mieruLogLimit)}
	spaces := strings.Repeat(" ", mieruMaxLogLineBytes*2)
	runtimeState.captureOutput(strings.NewReader(spaces + "message" + spaces + "\n"))

	runtimeState.mu.Lock()
	defer runtimeState.mu.Unlock()
	if len(runtimeState.logs) != 1 || runtimeState.logs[0] != "message" {
		t.Fatalf("outer whitespace changed the captured log: %#v", runtimeState.logs)
	}
}

func TestMieruBinaryPathRejectsRelativeOverride(t *testing.T) {
	t.Setenv("NOVAS_MITA_BIN", "bin/mita")
	if _, err := mieruBinaryPath(); err == nil {
		t.Fatal("relative mita binary override was accepted")
	}
}
