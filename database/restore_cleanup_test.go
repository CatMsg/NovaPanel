package database

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/CatMsg/NovaPanel/database/model"
	"github.com/CatMsg/NovaPanel/logger"
	"github.com/op/go-logging"
)

func TestPruneInboundConflictsBySSHPorts(t *testing.T) {
	logger.InitLogger(logging.ERROR)

	dir := t.TempDir()
	if err := InitDB(filepath.Join(dir, "restore.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}

	bad := model.Inbound{
		Type: "vless",
		Tag:  "ssh-conflict",
		Options: json.RawMessage(`{
			"listen_port": 22
		}`),
	}
	good := model.Inbound{
		Type: "vless",
		Tag:  "safe",
		Options: json.RawMessage(`{
			"listen_port": 8080
		}`),
	}
	if err := db.Create(&bad).Error; err != nil {
		t.Fatalf("create bad inbound: %v", err)
	}
	if err := db.Create(&good).Error; err != nil {
		t.Fatalf("create good inbound: %v", err)
	}

	client := model.Client{
		Enable: true,
		Name:   "demo",
		Inbounds: json.RawMessage(fmt.Sprintf(
			"[%d,%d]",
			bad.Id,
			good.Id,
		)),
		Links: json.RawMessage(fmt.Sprintf(`[
			{"remark":"%s"},
			{"remark":"%s"}
		]`, bad.Tag, good.Tag)),
	}
	if err := db.Create(&client).Error; err != nil {
		t.Fatalf("create client: %v", err)
	}

	if err := pruneInboundConflictsBySSHPorts([]int{22}); err != nil {
		t.Fatalf("prune conflicted inbounds: %v", err)
	}

	var inbounds []model.Inbound
	if err := db.Find(&inbounds).Error; err != nil {
		t.Fatalf("load inbounds: %v", err)
	}
	if len(inbounds) != 1 || inbounds[0].Tag != good.Tag {
		t.Fatalf("unexpected inbounds after prune: %#v", inbounds)
	}

	var gotClient model.Client
	if err := db.First(&gotClient, client.Id).Error; err != nil {
		t.Fatalf("load client: %v", err)
	}

	var inboundIDs []uint
	if err := json.Unmarshal(gotClient.Inbounds, &inboundIDs); err != nil {
		t.Fatalf("decode client inbounds: %v", err)
	}
	if len(inboundIDs) != 1 || inboundIDs[0] != good.Id {
		t.Fatalf("unexpected client inbounds after prune: %v", inboundIDs)
	}

	var links []map[string]string
	if err := json.Unmarshal(gotClient.Links, &links); err != nil {
		t.Fatalf("decode client links: %v", err)
	}
	if len(links) != 1 || links[0]["remark"] != good.Tag {
		t.Fatalf("unexpected client links after prune: %#v", links)
	}
}

func TestRunRestoreCommandCapsCombinedOutput(t *testing.T) {
	command := "head -c 524288 /dev/zero; head -c 524288 /dev/zero >&2; head -c 1 /dev/zero"
	output, err := runRestoreCommand(6*time.Second, "/bin/sh", "-c", command)
	if err == nil || !strings.Contains(err.Error(), "command output exceeded") {
		t.Fatalf("oversized command output should fail, got %v", err)
	}
	if len(output) != restoreCommandOutputLimit {
		t.Fatalf("captured output length = %d, want %d", len(output), restoreCommandOutputLimit)
	}
}

func TestRunRestoreCommandStopsProcessWhenOutputLimitIsExceeded(t *testing.T) {
	started := time.Now()
	output, err := runRestoreCommand(5*time.Second, "/bin/sh", "-c", "while :; do printf 0123456789abcdef; done")
	if err == nil || !strings.Contains(err.Error(), "command output exceeded") {
		t.Fatalf("unbounded restore-command output error = %v, want output-limit error", err)
	}
	if elapsed := time.Since(started); elapsed >= 4*time.Second {
		t.Fatalf("restore command ran for %s after exceeding the output cap", elapsed)
	}
	if len(output) != restoreCommandOutputLimit {
		t.Fatalf("captured output length = %d, want %d", len(output), restoreCommandOutputLimit)
	}
}

func TestRunRestoreCommandReturnsOutput(t *testing.T) {
	output, err := runRestoreCommand(6*time.Second, "/bin/sh", "-c", "printf restore-ok")
	if err != nil {
		t.Fatalf("run restore command: %v", err)
	}
	if string(output) != "restore-ok" {
		t.Fatalf("command output = %q, want %q", output, "restore-ok")
	}
}

func TestRestorePortNormalizersRejectFractionalJSONNumbers(t *testing.T) {
	for _, normalize := range []struct {
		name string
		fn   func(interface{}) (int, error)
	}{
		{name: "inbound", fn: normalizeInboundPort},
		{name: "endpoint", fn: normalizeRestorePort},
	} {
		t.Run(normalize.name, func(t *testing.T) {
			if got, err := normalize.fn(float64(22)); err != nil || got != 22 {
				t.Fatalf("integer JSON port = %d, err=%v; want 22", got, err)
			}
			if got, err := normalize.fn(float64(22.5)); err == nil {
				t.Fatalf("fractional JSON port normalized to %d without an error", got)
			}
		})
	}
}

func TestParseSSHPortLines(t *testing.T) {
	raw := "port 2222\nPort 22\nport 2222\n#Port 2022\nport 0\nport 65536\n"
	if got, want := parseSSHPortLines(raw), []int{22, 2222}; !slices.Equal(got, want) {
		t.Fatalf("parsed sshd -T ports = %v, want %v", got, want)
	}
}

func TestParseSSHListenPorts(t *testing.T) {
	raw := "LISTEN 0 4096 0.0.0.0:2222 0.0.0.0:* users:((\"sshd\",pid=10,fd=3))\n" +
		"LISTEN 0 128 [::]:22 [::]:* users:((\"sshd\",pid=10,fd=4))\n" +
		"LISTEN 0 128 127.0.0.1:8080 0.0.0.0:* users:((\"novas\",pid=20,fd=5))\n" +
		"LISTEN 0 128 *:0 *:* users:((\"sshd\",pid=10,fd=6))\n" +
		"LISTEN 0 128 *:65536 *:* users:((\"sshd\",pid=10,fd=7))\n" +
		"malformed sshd line\n"
	if got, want := parseSSHListenPorts(raw), []int{22, 2222}; !slices.Equal(got, want) {
		t.Fatalf("parsed ss listen ports = %v, want %v", got, want)
	}
	if got := parseSSHListenPorts("LISTEN 0 128 0.0.0.0:22 0.0.0.0:* users:((\"nginx\",pid=10,fd=3))"); len(got) != 0 {
		t.Fatalf("non-SSH listener was reported as an SSH port: %v", got)
	}
}

func TestPruneInboundConflictsDoesNotTruncateFractionalPort(t *testing.T) {
	logger.InitLogger(logging.ERROR)
	if err := InitDB(filepath.Join(t.TempDir(), "restore-fractional-port.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}
	inbound := model.Inbound{
		Type:    "vless",
		Tag:     "fractional-port",
		Options: json.RawMessage(`{"listen_port":22.5}`),
	}
	if err := db.Create(&inbound).Error; err != nil {
		t.Fatalf("create fractional inbound: %v", err)
	}
	if err := pruneInboundConflictsBySSHPorts([]int{22}); err != nil {
		t.Fatalf("prune SSH conflicts: %v", err)
	}
	var count int64
	if err := db.Model(&model.Inbound{}).Where("tag = ?", inbound.Tag).Count(&count).Error; err != nil {
		t.Fatalf("check preserved inbound: %v", err)
	}
	if count != 1 {
		t.Fatalf("fractional port inbound count = %d, want it preserved rather than truncated/deleted", count)
	}
}

func TestPruneHy2InboundServerPortsConflictBySSHPorts(t *testing.T) {
	logger.InitLogger(logging.ERROR)

	dir := t.TempDir()
	if err := InitDB(filepath.Join(dir, "restore-hy2.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}

	bad := model.Inbound{
		Type: "hysteria2",
		Tag:  "hy2-ssh-conflict",
		Options: json.RawMessage(`{
			"listen_port": 8443
		}`),
		OutJson: json.RawMessage(`{
			"server_ports": "20-22,9000"
		}`),
	}
	good := model.Inbound{
		Type: "hysteria2",
		Tag:  "hy2-safe",
		Options: json.RawMessage(`{
			"listen_port": 9443
		}`),
		OutJson: json.RawMessage(`{
			"server_ports": "9444-9446"
		}`),
	}
	if err := db.Create(&bad).Error; err != nil {
		t.Fatalf("create bad inbound: %v", err)
	}
	if err := db.Create(&good).Error; err != nil {
		t.Fatalf("create good inbound: %v", err)
	}

	client := model.Client{
		Enable: true,
		Name:   "hy2-demo",
		Inbounds: json.RawMessage(fmt.Sprintf(
			"[%d,%d]",
			bad.Id,
			good.Id,
		)),
		Links: json.RawMessage(fmt.Sprintf(`[
			{"remark":"%s"},
			{"remark":"%s"}
		]`, bad.Tag, good.Tag)),
	}
	if err := db.Create(&client).Error; err != nil {
		t.Fatalf("create client: %v", err)
	}

	if err := pruneInboundConflictsBySSHPorts([]int{22}); err != nil {
		t.Fatalf("prune conflicted hy2 inbounds: %v", err)
	}

	var inbounds []model.Inbound
	if err := db.Find(&inbounds).Error; err != nil {
		t.Fatalf("load inbounds: %v", err)
	}
	if len(inbounds) != 1 || inbounds[0].Tag != good.Tag {
		t.Fatalf("unexpected hy2 inbounds after prune: %#v", inbounds)
	}

	var gotClient model.Client
	if err := db.First(&gotClient, client.Id).Error; err != nil {
		t.Fatalf("load client: %v", err)
	}

	var inboundIDs []uint
	if err := json.Unmarshal(gotClient.Inbounds, &inboundIDs); err != nil {
		t.Fatalf("decode client inbounds: %v", err)
	}
	if len(inboundIDs) != 1 || inboundIDs[0] != good.Id {
		t.Fatalf("unexpected client inbounds after hy2 prune: %v", inboundIDs)
	}
}

func TestCollectRestoreHy2LargeRangeStaysCompressed(t *testing.T) {
	inbound := model.Inbound{
		Type:    "hysteria2",
		Tag:     "hy2-large-range",
		Options: json.RawMessage(`{"listen_port":20000}`),
		OutJson: json.RawMessage(`{"server_ports":"20000-49999"}`),
	}

	ranges, active, err := collectInboundPortRangesForRestore(&inbound)
	if err != nil {
		t.Fatalf("collect restore ranges: %v", err)
	}
	if !active || len(ranges) != 1 || ranges[0] != (restorePortRange{start: 20000, end: 49999}) {
		t.Fatalf("large restore range was expanded or changed: %#v", ranges)
	}
	if hasPortRangeConflict(ranges, map[int]struct{}{2222: {}}) {
		t.Fatal("safe SSH port unexpectedly conflicts with large range")
	}
	if !hasPortRangeConflict(ranges, map[int]struct{}{30000: {}}) {
		t.Fatal("SSH port inside large range was not detected")
	}
}

func TestPruneHy2InboundServerPortsConflictDeduplicatesMixedTokens(t *testing.T) {
	logger.InitLogger(logging.ERROR)

	dir := t.TempDir()
	if err := InitDB(filepath.Join(dir, "restore-hy2-dedup.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}

	bad := model.Inbound{
		Type: "hysteria2",
		Tag:  "hy2-dup-conflict",
		Options: json.RawMessage(`{
			"listen_port": 2222
		}`),
		OutJson: json.RawMessage(`{
			"server_ports": "22,20-22,22,8443"
		}`),
	}
	good := model.Inbound{
		Type: "hysteria2",
		Tag:  "hy2-dup-safe",
		Options: json.RawMessage(`{
			"listen_port": 3333
		}`),
		OutJson: json.RawMessage(`{
			"server_ports": "3334,3335-3336"
		}`),
	}
	if err := db.Create(&bad).Error; err != nil {
		t.Fatalf("create bad inbound: %v", err)
	}
	if err := db.Create(&good).Error; err != nil {
		t.Fatalf("create good inbound: %v", err)
	}

	if err := pruneInboundConflictsBySSHPorts([]int{22}); err != nil {
		t.Fatalf("prune conflicted hy2 inbound with duplicate tokens: %v", err)
	}

	var inbounds []model.Inbound
	if err := db.Find(&inbounds).Error; err != nil {
		t.Fatalf("load inbounds: %v", err)
	}
	if len(inbounds) != 1 || inbounds[0].Tag != good.Tag {
		t.Fatalf("unexpected hy2 inbounds after duplicate-token prune: %#v", inbounds)
	}
}

func TestPruneHy2InboundServerPortsConflictIgnoresInvalidToken(t *testing.T) {
	logger.InitLogger(logging.ERROR)

	dir := t.TempDir()
	if err := InitDB(filepath.Join(dir, "restore-hy2-invalid-token.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}

	bad := model.Inbound{
		Type: "hysteria2",
		Tag:  "hy2-invalid-token-conflict",
		Options: json.RawMessage(`{
			"listen_port": 8443
		}`),
		OutJson: json.RawMessage(`{
			"server_ports": "abc,22,9443"
		}`),
	}
	good := model.Inbound{
		Type: "hysteria2",
		Tag:  "hy2-invalid-token-safe",
		Options: json.RawMessage(`{
			"listen_port": 9444
		}`),
		OutJson: json.RawMessage(`{
			"server_ports": "9445,9446"
		}`),
	}
	if err := db.Create(&bad).Error; err != nil {
		t.Fatalf("create bad inbound: %v", err)
	}
	if err := db.Create(&good).Error; err != nil {
		t.Fatalf("create good inbound: %v", err)
	}

	if err := pruneInboundConflictsBySSHPorts([]int{22}); err != nil {
		t.Fatalf("prune conflicted hy2 inbound with invalid token: %v", err)
	}

	var inbounds []model.Inbound
	if err := db.Find(&inbounds).Error; err != nil {
		t.Fatalf("load inbounds: %v", err)
	}
	if len(inbounds) != 1 || inbounds[0].Tag != good.Tag {
		t.Fatalf("unexpected hy2 inbounds after invalid-token prune: %#v", inbounds)
	}
}

func TestPruneHy2InboundServerPortsConflictIgnoresInvalidRange(t *testing.T) {
	logger.InitLogger(logging.ERROR)

	dir := t.TempDir()
	if err := InitDB(filepath.Join(dir, "restore-hy2-invalid-range.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}

	bad := model.Inbound{
		Type: "hysteria2",
		Tag:  "hy2-invalid-range-conflict",
		Options: json.RawMessage(`{
			"listen_port": 8555
		}`),
		OutJson: json.RawMessage(`{
			"server_ports": ["10-1", "22", "9555"]
		}`),
	}
	good := model.Inbound{
		Type: "hysteria2",
		Tag:  "hy2-invalid-range-safe",
		Options: json.RawMessage(`{
			"listen_port": 9556
		}`),
		OutJson: json.RawMessage(`{
			"server_ports": "9557-9558"
		}`),
	}
	if err := db.Create(&bad).Error; err != nil {
		t.Fatalf("create bad inbound: %v", err)
	}
	if err := db.Create(&good).Error; err != nil {
		t.Fatalf("create good inbound: %v", err)
	}

	if err := pruneInboundConflictsBySSHPorts([]int{22}); err != nil {
		t.Fatalf("prune conflicted hy2 inbound with invalid range: %v", err)
	}

	var inbounds []model.Inbound
	if err := db.Find(&inbounds).Error; err != nil {
		t.Fatalf("load inbounds: %v", err)
	}
	if len(inbounds) != 1 || inbounds[0].Tag != good.Tag {
		t.Fatalf("unexpected hy2 inbounds after invalid-range prune: %#v", inbounds)
	}
}

func TestPruneInboundAndEndpointConflictsBySSHPortsMixedScenario(t *testing.T) {
	logger.InitLogger(logging.ERROR)

	dir := t.TempDir()
	if err := InitDB(filepath.Join(dir, "restore-mixed.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}

	badInbound := model.Inbound{
		Type: "hysteria2",
		Tag:  "mixed-bad-inbound",
		Options: json.RawMessage(`{
			"listen_port": 8443
		}`),
		OutJson: json.RawMessage(`{
			"server_ports": "21-22"
		}`),
	}
	goodInbound := model.Inbound{
		Type: "vless",
		Tag:  "mixed-good-inbound",
		Options: json.RawMessage(`{
			"listen_port": 9443
		}`),
	}
	badEndpoint := model.Endpoint{
		Type: "masque",
		Tag:  "mixed-bad-endpoint",
		Options: json.RawMessage(`{
			"port": 22
		}`),
	}
	goodEndpoint := model.Endpoint{
		Type: "tailscale",
		Tag:  "mixed-good-endpoint",
		Options: json.RawMessage(`{
			"relay_server_port": 41641
		}`),
	}
	if err := db.Create(&badInbound).Error; err != nil {
		t.Fatalf("create bad inbound: %v", err)
	}
	if err := db.Create(&goodInbound).Error; err != nil {
		t.Fatalf("create good inbound: %v", err)
	}
	if err := db.Create(&badEndpoint).Error; err != nil {
		t.Fatalf("create bad endpoint: %v", err)
	}
	if err := db.Create(&goodEndpoint).Error; err != nil {
		t.Fatalf("create good endpoint: %v", err)
	}

	if err := pruneInboundConflictsBySSHPorts([]int{22}); err != nil {
		t.Fatalf("prune mixed inbound conflicts: %v", err)
	}
	if err := pruneEndpointConflictsBySSHPorts([]int{22}); err != nil {
		t.Fatalf("prune mixed endpoint conflicts: %v", err)
	}

	var inbounds []model.Inbound
	if err := db.Find(&inbounds).Error; err != nil {
		t.Fatalf("load inbounds: %v", err)
	}
	if len(inbounds) != 1 || inbounds[0].Tag != goodInbound.Tag {
		t.Fatalf("unexpected inbounds after mixed prune: %#v", inbounds)
	}

	var endpoints []model.Endpoint
	if err := db.Find(&endpoints).Error; err != nil {
		t.Fatalf("load endpoints: %v", err)
	}
	if len(endpoints) != 1 || endpoints[0].Tag != goodEndpoint.Tag {
		t.Fatalf("unexpected endpoints after mixed prune: %#v", endpoints)
	}
}

func TestPruneEndpointConflictsBySSHPorts(t *testing.T) {
	logger.InitLogger(logging.ERROR)

	dir := t.TempDir()
	if err := InitDB(filepath.Join(dir, "restore.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}

	bad := model.Endpoint{
		Type: "wireguard",
		Tag:  "ssh-conflict-endpoint",
		Options: json.RawMessage(`{
			"listen_port": 22
		}`),
	}
	good := model.Endpoint{
		Type: "wireguard",
		Tag:  "safe-endpoint",
		Options: json.RawMessage(`{
			"listen_port": 8080
		}`),
	}
	if err := db.Create(&bad).Error; err != nil {
		t.Fatalf("create bad endpoint: %v", err)
	}
	if err := db.Create(&good).Error; err != nil {
		t.Fatalf("create good endpoint: %v", err)
	}

	if err := pruneEndpointConflictsBySSHPorts([]int{22}); err != nil {
		t.Fatalf("prune conflicted endpoints: %v", err)
	}

	var endpoints []model.Endpoint
	if err := db.Find(&endpoints).Error; err != nil {
		t.Fatalf("load endpoints: %v", err)
	}
	if len(endpoints) != 1 || endpoints[0].Tag != good.Tag {
		t.Fatalf("unexpected endpoints after prune: %#v", endpoints)
	}
}

func TestRestoreConflictCleanupDoesNotAssumeSSHPort(t *testing.T) {
	logger.InitLogger(logging.ERROR)

	dir := t.TempDir()
	if err := InitDB(filepath.Join(dir, "restore-unknown-ssh.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}
	inbound := model.Inbound{
		Type:    "vless",
		Tag:     "preserve-inbound-on-unknown-ssh-port",
		Options: json.RawMessage(`{"listen_port":22}`),
	}
	endpoint := model.Endpoint{
		Type:    "wireguard",
		Tag:     "preserve-endpoint-on-unknown-ssh-port",
		Options: json.RawMessage(`{"listen_port":22}`),
	}
	if err := db.Create(&inbound).Error; err != nil {
		t.Fatalf("create inbound: %v", err)
	}
	if err := db.Create(&endpoint).Error; err != nil {
		t.Fatalf("create endpoint: %v", err)
	}

	detectErr := errors.New("ssh service and configuration unavailable")
	if err := cleanupInboundConflictsWithDetectedSSHPorts(nil, detectErr); err == nil {
		t.Fatal("expected unknown SSH port to skip inbound cleanup")
	}
	if err := cleanupEndpointConflictsWithDetectedSSHPorts(nil, detectErr); err == nil {
		t.Fatal("expected unknown SSH port to skip endpoint cleanup")
	}
	if err := cleanupInboundConflictsWithDetectedSSHPorts(nil, nil); err == nil {
		t.Fatal("expected empty SSH port result to skip inbound cleanup")
	}
	if err := cleanupEndpointConflictsWithDetectedSSHPorts(nil, nil); err == nil {
		t.Fatal("expected empty SSH port result to skip endpoint cleanup")
	}

	var inboundCount, endpointCount int64
	if err := db.Model(&model.Inbound{}).Where("tag = ?", inbound.Tag).Count(&inboundCount).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Endpoint{}).Where("tag = ?", endpoint.Tag).Count(&endpointCount).Error; err != nil {
		t.Fatal(err)
	}
	if inboundCount != 1 || endpointCount != 1 {
		t.Fatalf("unknown SSH port must preserve restored configs; inbound=%d endpoint=%d", inboundCount, endpointCount)
	}
}

func TestPruneMasqueEndpointConflictsBySSHPorts(t *testing.T) {
	logger.InitLogger(logging.ERROR)

	dir := t.TempDir()
	if err := InitDB(filepath.Join(dir, "restore-masque.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}

	bad := model.Endpoint{
		Type: "masque",
		Tag:  "ssh-conflict-masque",
		Options: json.RawMessage(`{
			"port": 22
		}`),
	}
	good := model.Endpoint{
		Type: "masque",
		Tag:  "safe-masque",
		Options: json.RawMessage(`{
			"port": 9443
		}`),
	}
	if err := db.Create(&bad).Error; err != nil {
		t.Fatalf("create bad endpoint: %v", err)
	}
	if err := db.Create(&good).Error; err != nil {
		t.Fatalf("create good endpoint: %v", err)
	}

	if err := pruneEndpointConflictsBySSHPorts([]int{22}); err != nil {
		t.Fatalf("prune conflicted masque endpoints: %v", err)
	}

	var endpoints []model.Endpoint
	if err := db.Find(&endpoints).Error; err != nil {
		t.Fatalf("load endpoints: %v", err)
	}
	if len(endpoints) != 1 || endpoints[0].Tag != good.Tag {
		t.Fatalf("unexpected masque endpoints after prune: %#v", endpoints)
	}
}

func TestPruneTailscaleEndpointConflictsBySSHPorts(t *testing.T) {
	logger.InitLogger(logging.ERROR)

	dir := t.TempDir()
	if err := InitDB(filepath.Join(dir, "restore-tailscale.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}

	bad := model.Endpoint{
		Type: "tailscale",
		Tag:  "ssh-conflict-tailscale",
		Options: json.RawMessage(`{
			"relay_server_port": 22
		}`),
	}
	good := model.Endpoint{
		Type: "tailscale",
		Tag:  "safe-tailscale",
		Options: json.RawMessage(`{
			"relay_server_port": 41641
		}`),
	}
	if err := db.Create(&bad).Error; err != nil {
		t.Fatalf("create bad endpoint: %v", err)
	}
	if err := db.Create(&good).Error; err != nil {
		t.Fatalf("create good endpoint: %v", err)
	}

	if err := pruneEndpointConflictsBySSHPorts([]int{22}); err != nil {
		t.Fatalf("prune conflicted tailscale endpoints: %v", err)
	}

	var endpoints []model.Endpoint
	if err := db.Find(&endpoints).Error; err != nil {
		t.Fatalf("load endpoints: %v", err)
	}
	if len(endpoints) != 1 || endpoints[0].Tag != good.Tag {
		t.Fatalf("unexpected tailscale endpoints after prune: %#v", endpoints)
	}
}
