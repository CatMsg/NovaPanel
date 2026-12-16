package database

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/CatMsg/NovaPanel/database/model"
	"github.com/CatMsg/NovaPanel/internal/safefile"
	"github.com/CatMsg/NovaPanel/logger"
	"gorm.io/gorm"
)

func cleanupRestoredInboundConflicts() error {
	sshPorts, err := detectSSHListenPortsForRestore()
	return cleanupInboundConflictsWithDetectedSSHPorts(sshPorts, err)
}

func cleanupRestoredEndpointConflicts() error {
	sshPorts, err := detectSSHListenPortsForRestore()
	return cleanupEndpointConflictsWithDetectedSSHPorts(sshPorts, err)
}

func cleanupInboundConflictsWithDetectedSSHPorts(sshPorts []int, detectErr error) error {
	sshPorts, err := requireDetectedSSHPortsForRestore(sshPorts, detectErr)
	if err != nil {
		return err
	}
	return pruneInboundConflictsBySSHPorts(sshPorts)
}

func cleanupEndpointConflictsWithDetectedSSHPorts(sshPorts []int, detectErr error) error {
	sshPorts, err := requireDetectedSSHPortsForRestore(sshPorts, detectErr)
	if err != nil {
		return err
	}
	return pruneEndpointConflictsBySSHPorts(sshPorts)
}

func requireDetectedSSHPortsForRestore(sshPorts []int, detectErr error) ([]int, error) {
	if detectErr != nil {
		return nil, fmt.Errorf("cannot determine SSH listen ports; skipped restore conflict cleanup: %w", detectErr)
	}
	if len(sshPorts) == 0 {
		return nil, fmt.Errorf("cannot determine SSH listen ports; skipped restore conflict cleanup")
	}
	return sshPorts, nil
}

func pruneInboundConflictsBySSHPorts(sshPorts []int) error {
	_, err := pruneInboundConflictsBySSHPortsInDB(GetDB(), sshPorts)
	return err
}

type restorePortConflict struct {
	Resource string `json:"resource"`
	Tag      string `json:"tag"`
	Ports    []int  `json:"ports"`
}

func cleanupRestorePortConflictsInDB(db *gorm.DB, sshPorts []int) ([]restorePortConflict, error) {
	if len(sshPorts) == 0 || db == nil {
		return []restorePortConflict{}, nil
	}
	conflicts := make([]restorePortConflict, 0)
	inboundConflicts, err := pruneInboundConflictsBySSHPortsInDB(db, sshPorts)
	if err != nil {
		return nil, err
	}
	conflicts = append(conflicts, inboundConflicts...)
	endpointConflicts, err := pruneEndpointConflictsBySSHPortsInDB(db, sshPorts)
	if err != nil {
		return nil, err
	}
	conflicts = append(conflicts, endpointConflicts...)
	return conflicts, nil
}

func sshPortSet(sshPorts []int) map[int]struct{} {
	sshSet := make(map[int]struct{}, len(sshPorts))
	for _, port := range sshPorts {
		if port >= 1 && port <= 65535 {
			sshSet[port] = struct{}{}
		}
	}
	return sshSet
}

func conflictingSSHPorts(ranges []restorePortRange, sshPorts []int) []int {
	sshSet := sshPortSet(sshPorts)
	var conflicts []int
	for port := range sshSet {
		for _, item := range ranges {
			if port >= item.start && port <= item.end {
				conflicts = append(conflicts, port)
				break
			}
		}
	}
	sort.Ints(conflicts)
	return conflicts
}

func pruneInboundConflictsBySSHPortsInDB(db *gorm.DB, sshPorts []int) ([]restorePortConflict, error) {
	if len(sshPorts) == 0 || db == nil {
		return []restorePortConflict{}, nil
	}
	sshSet := sshPortSet(sshPorts)
	if len(sshSet) == 0 {
		return []restorePortConflict{}, nil
	}

	var conflicts []restorePortConflict
	err := RetryOnLocked(5, 150*time.Millisecond, func() error {
		return db.Transaction(func(tx *gorm.DB) error {
			var inbounds []model.Inbound
			if err := tx.Model(model.Inbound{}).Find(&inbounds).Error; err != nil {
				return err
			}
			for _, inbound := range inbounds {
				ranges, ok, err := collectInboundPortRangesForRestore(&inbound)
				if err != nil {
					logger.Warning("skip inbound restore conflict check failed: ", err)
					continue
				}
				ports := conflictingSSHPorts(ranges, sshPorts)
				if !ok || len(ports) == 0 {
					continue
				}
				if err := removeInboundFromRestoreTx(tx, &inbound); err != nil {
					return err
				}
				conflicts = append(conflicts, restorePortConflict{Resource: "inbound", Tag: inbound.Tag, Ports: ports})
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	if len(conflicts) > 0 {
		tags := make([]string, 0, len(conflicts))
		for _, item := range conflicts {
			tags = append(tags, item.Tag)
		}
		logger.Info("removed conflicted inbounds during restore: ", strings.Join(tags, ","))
	}
	return conflicts, nil
}

func pruneEndpointConflictsBySSHPortsInDB(db *gorm.DB, sshPorts []int) ([]restorePortConflict, error) {
	if len(sshPorts) == 0 || db == nil {
		return []restorePortConflict{}, nil
	}
	sshSet := sshPortSet(sshPorts)
	if len(sshSet) == 0 {
		return []restorePortConflict{}, nil
	}

	var conflicts []restorePortConflict
	err := RetryOnLocked(5, 150*time.Millisecond, func() error {
		return db.Transaction(func(tx *gorm.DB) error {
			var endpoints []model.Endpoint
			if err := tx.Model(model.Endpoint{}).Find(&endpoints).Error; err != nil {
				return err
			}
			for _, endpoint := range endpoints {
				ranges, ok, err := collectEndpointPortRangesForRestore(&endpoint)
				if err != nil {
					logger.Warning("skip endpoint restore conflict check failed: ", err)
					continue
				}
				ports := conflictingSSHPorts(ranges, sshPorts)
				if !ok || len(ports) == 0 {
					continue
				}
				if err := removeEndpointFromRestoreTx(tx, &endpoint); err != nil {
					return err
				}
				conflicts = append(conflicts, restorePortConflict{Resource: "endpoint", Tag: endpoint.Tag, Ports: ports})
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	if len(conflicts) > 0 {
		tags := make([]string, 0, len(conflicts))
		for _, item := range conflicts {
			tags = append(tags, item.Tag)
		}
		logger.Info("removed conflicted endpoints during restore: ", strings.Join(tags, ","))
	}
	return conflicts, nil
}

func pruneEndpointConflictsBySSHPorts(sshPorts []int) error {
	_, err := pruneEndpointConflictsBySSHPortsInDB(GetDB(), sshPorts)
	return err
}

type restorePortRange struct {
	start int
	end   int
}

func collectInboundPortRangesForRestore(inbound *model.Inbound) ([]restorePortRange, bool, error) {
	full, err := inbound.MarshalFull()
	if err != nil {
		return nil, false, err
	}

	rawPort, ok := (*full)["listen_port"]
	if !ok || rawPort == nil {
		return nil, false, nil
	}

	listenPort, err := normalizeInboundPort(rawPort)
	if err != nil {
		return nil, false, err
	}

	ranges := []restorePortRange{{start: listenPort, end: listenPort}}
	if inbound.Type == "hysteria2" {
		extraRanges, err := parseRestoreHy2ServerPortRanges(inbound.OutJson)
		if err != nil {
			return nil, false, err
		}
		ranges = normalizeRestorePortRanges(append(ranges, extraRanges...))
	}
	return normalizeRestorePortRanges(ranges), true, nil
}

func collectEndpointPortRangesForRestore(endpoint *model.Endpoint) ([]restorePortRange, bool, error) {
	full, err := endpoint.MarshalJSON()
	if err != nil {
		return nil, false, err
	}

	var payload map[string]interface{}
	if err := json.Unmarshal(full, &payload); err != nil {
		return nil, false, err
	}
	portKey := model.EndpointPortKey(endpoint.Type)
	rawPort, ok := payload[portKey]
	if !ok || rawPort == nil {
		return nil, false, nil
	}

	listenPort, err := normalizeRestorePort(rawPort)
	if err != nil {
		return nil, false, err
	}
	return []restorePortRange{{start: listenPort, end: listenPort}}, true, nil
}

func normalizeInboundPort(raw interface{}) (int, error) {
	switch v := raw.(type) {
	case float64:
		if v < 1 || v > 65535 || math.Trunc(v) != v {
			return 0, fmt.Errorf("invalid listen_port: %v", v)
		}
		return int(v), nil
	case json.Number:
		port, err := v.Int64()
		if err != nil {
			return 0, err
		}
		if port < 1 || port > 65535 {
			return 0, fmt.Errorf("invalid listen_port: %d", port)
		}
		return int(port), nil
	default:
		port, err := strconv.Atoi(fmt.Sprint(raw))
		if err != nil {
			return 0, err
		}
		if port < 1 || port > 65535 {
			return 0, fmt.Errorf("invalid listen_port: %d", port)
		}
		return port, nil
	}
}

func normalizeRestorePort(raw interface{}) (int, error) {
	switch v := raw.(type) {
	case float64:
		if v < 1 || v > 65535 || math.Trunc(v) != v {
			return 0, fmt.Errorf("invalid listen_port: %v", v)
		}
		return int(v), nil
	case json.Number:
		port, err := v.Int64()
		if err != nil {
			return 0, err
		}
		if port < 1 || port > 65535 {
			return 0, fmt.Errorf("invalid listen_port: %d", port)
		}
		return int(port), nil
	default:
		port, err := strconv.Atoi(fmt.Sprint(raw))
		if err != nil {
			return 0, err
		}
		if port < 1 || port > 65535 {
			return 0, fmt.Errorf("invalid listen_port: %d", port)
		}
		return port, nil
	}
}

func parseRestoreHy2ServerPortRanges(outJson json.RawMessage) ([]restorePortRange, error) {
	if len(outJson) == 0 {
		return nil, nil
	}

	var payload map[string]interface{}
	if err := json.Unmarshal(outJson, &payload); err != nil {
		return nil, err
	}

	rawPorts, ok := payload["server_ports"]
	if !ok || rawPorts == nil {
		return nil, nil
	}

	ranges := make([]restorePortRange, 0)
	appendToken := func(raw string) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return
		}
		if strings.Count(raw, "-") == 1 {
			start, end, err := parseRestorePortRange(raw)
			if err != nil {
				return
			}
			ranges = append(ranges, restorePortRange{start: start, end: end})
			return
		}
		port, err := strconv.Atoi(raw)
		if err != nil {
			return
		}
		if port >= 1 && port <= 65535 {
			ranges = append(ranges, restorePortRange{start: port, end: port})
		}
	}

	switch typed := rawPorts.(type) {
	case []interface{}:
		for _, item := range typed {
			if item == nil {
				continue
			}
			appendToken(fmt.Sprint(item))
		}
	case []string:
		for _, item := range typed {
			appendToken(item)
		}
	case string:
		for _, item := range strings.Split(typed, ",") {
			appendToken(item)
		}
	default:
		return nil, fmt.Errorf("unsupported server_ports format")
	}

	return normalizeRestorePortRanges(ranges), nil
}

func parseRestorePortRange(raw string) (int, int, error) {
	parts := strings.SplitN(raw, "-", 2)
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("invalid server_ports token: %s", raw)
	}
	start, err := strconv.Atoi(strings.TrimSpace(parts[0]))
	if err != nil {
		return 0, 0, fmt.Errorf("invalid server_ports token: %s", raw)
	}
	end, err := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err != nil {
		return 0, 0, fmt.Errorf("invalid server_ports token: %s", raw)
	}
	if start < 1 || start > 65535 || end < 1 || end > 65535 {
		return 0, 0, fmt.Errorf("invalid server_ports token: %s", raw)
	}
	if start > end {
		return 0, 0, fmt.Errorf("invalid server_ports range: %s", raw)
	}
	return start, end, nil
}

func normalizeRestorePortRanges(ranges []restorePortRange) []restorePortRange {
	normalized := make([]restorePortRange, 0, len(ranges))
	for _, item := range ranges {
		if item.start < 1 || item.end > 65535 || item.start > item.end {
			continue
		}
		normalized = append(normalized, item)
	}
	sort.Slice(normalized, func(i, j int) bool {
		if normalized[i].start != normalized[j].start {
			return normalized[i].start < normalized[j].start
		}
		return normalized[i].end < normalized[j].end
	})
	if len(normalized) == 0 {
		return nil
	}
	merged := normalized[:1]
	for _, item := range normalized[1:] {
		last := &merged[len(merged)-1]
		if item.start <= last.end+1 {
			if item.end > last.end {
				last.end = item.end
			}
			continue
		}
		merged = append(merged, item)
	}
	return merged
}

func hasPortRangeConflict(ranges []restorePortRange, sshSet map[int]struct{}) bool {
	for port := range sshSet {
		for _, item := range ranges {
			if port >= item.start && port <= item.end {
				return true
			}
		}
	}
	return false
}

func removeInboundFromRestoreTx(tx *gorm.DB, inbound *model.Inbound) error {
	var clientIds []uint
	if err := tx.Raw("SELECT clients.id FROM clients, json_each(clients.inbounds) AS je WHERE je.value = ?", inbound.Id).Scan(&clientIds).Error; err != nil {
		return err
	}

	if len(clientIds) > 0 {
		var clients []model.Client
		if err := tx.Model(model.Client{}).Where("id IN ?", clientIds).Find(&clients).Error; err != nil {
			return err
		}
		for _, client := range clients {
			if err := pruneInboundFromClient(&client, inbound.Id, inbound.Tag); err != nil {
				return err
			}
			if err := tx.Save(&client).Error; err != nil {
				return err
			}
		}
	}

	if err := tx.Where("tag = ?", inbound.Tag).Delete(model.Inbound{}).Error; err != nil {
		return err
	}
	return tx.Where("scope = ? AND owner_id = ?", "inbound", inbound.Id).Delete(&model.ManagedPortEntry{}).Error
}

func pruneInboundFromClient(client *model.Client, inboundID uint, inboundTag string) error {
	var clientInbounds []uint
	if len(client.Inbounds) > 0 {
		if err := json.Unmarshal(client.Inbounds, &clientInbounds); err != nil {
			return err
		}
	}
	newClientInbounds := make([]uint, 0, len(clientInbounds))
	for _, id := range clientInbounds {
		if id != inboundID {
			newClientInbounds = append(newClientInbounds, id)
		}
	}
	client.Inbounds, _ = json.MarshalIndent(newClientInbounds, "", "  ")

	var clientLinks []map[string]string
	if len(client.Links) > 0 {
		if err := json.Unmarshal(client.Links, &clientLinks); err != nil {
			return err
		}
	}
	newClientLinks := make([]map[string]string, 0, len(clientLinks))
	for _, link := range clientLinks {
		if link["remark"] != inboundTag {
			newClientLinks = append(newClientLinks, link)
		}
	}
	client.Links, _ = json.MarshalIndent(newClientLinks, "", "  ")
	return nil
}

func detectSSHListenPortsForRestore() ([]int, error) {
	if ports, err := detectSSHPortsFromSSHD(); err == nil && len(ports) > 0 {
		return ports, nil
	}
	if ports, err := detectSSHPortsFromSS(); err == nil && len(ports) > 0 {
		return ports, nil
	}
	if ports, err := detectSSHPortsFromConfigFile(); err == nil && len(ports) > 0 {
		return ports, nil
	}
	return nil, fmt.Errorf("no ssh port detected")
}

func removeEndpointFromRestoreTx(tx *gorm.DB, endpoint *model.Endpoint) error {
	if err := tx.Where("tag = ?", endpoint.Tag).Delete(model.Endpoint{}).Error; err != nil {
		return err
	}
	return tx.Where("scope = ? AND owner_id = ?", "endpoint", endpoint.Id).Delete(&model.ManagedPortEntry{}).Error
}

func detectSSHPortsFromSSHD() ([]int, error) {
	bin, err := exec.LookPath("sshd")
	if err != nil {
		return nil, err
	}
	output, err := runRestoreCommand(6*time.Second, bin, "-T")
	if err != nil {
		return nil, err
	}
	return parseSSHPortLines(string(output)), nil
}

func detectSSHPortsFromSS() ([]int, error) {
	bin, err := exec.LookPath("ss")
	if err != nil {
		return nil, err
	}
	output, err := runRestoreCommand(6*time.Second, bin, "-H", "-ltnp")
	if err != nil {
		return nil, err
	}
	return parseSSHListenPorts(string(output)), nil
}

func runRestoreCommand(timeout time.Duration, name string, args ...string) ([]byte, error) {
	if timeout <= 0 {
		timeout = 6 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, name, args...)
	output := &restoreCommandOutputWriter{limit: restoreCommandOutputLimit, onLimit: cancel}
	cmd.Stdout = output
	cmd.Stderr = output
	err := cmd.Run()
	if output.isExceeded() {
		return output.bytes(), fmt.Errorf("%s: command output exceeded %d bytes", strings.Join(append([]string{name}, args...), " "), output.limit)
	}
	if err == nil {
		return output.bytes(), nil
	}

	trimmed := strings.TrimSpace(string(output.bytes()))
	if len(trimmed) > 4096 {
		trimmed = trimmed[:4096] + "..."
	}
	command := strings.TrimSpace(strings.Join(append([]string{name}, args...), " "))
	reason := "failed"
	if ctx.Err() == context.DeadlineExceeded {
		reason = "timed out"
	}
	return output.bytes(), fmt.Errorf("%s: %s: %w: %s", command, reason, err, trimmed)
}

const restoreCommandOutputLimit = 1 << 20

type restoreCommandOutputWriter struct {
	mu       sync.Mutex
	buffer   bytes.Buffer
	limit    int
	exceeded bool
	onLimit  func()
}

func (w *restoreCommandOutputWriter) Write(p []byte) (int, error) {
	w.mu.Lock()

	remaining := w.limit - w.buffer.Len()
	if remaining > 0 {
		if len(p) > remaining {
			_, _ = w.buffer.Write(p[:remaining])
		} else {
			_, _ = w.buffer.Write(p)
		}
	}
	var onLimit func()
	if len(p) > remaining && !w.exceeded {
		w.exceeded = true
		onLimit = w.onLimit
	}
	w.mu.Unlock()
	if onLimit != nil {
		onLimit()
	}
	// Keep draining child pipes after the cap so the child cannot block on a full pipe.
	return len(p), nil
}

func (w *restoreCommandOutputWriter) bytes() []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]byte(nil), w.buffer.Bytes()...)
}

func (w *restoreCommandOutputWriter) isExceeded() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.exceeded
}

func detectSSHPortsFromConfigFile() ([]int, error) {
	candidates := []string{"/etc/ssh/sshd_config", "/usr/local/etc/ssh/sshd_config"}
	ports := make([]int, 0)
	seen := map[int]struct{}{}
	for _, file := range candidates {
		data, err := safefile.ReadRegularFile(file, 1<<20)
		if err != nil {
			continue
		}
		for _, port := range parseSSHPortLines(string(data)) {
			if _, exists := seen[port]; exists {
				continue
			}
			seen[port] = struct{}{}
			ports = append(ports, port)
		}
	}
	if len(ports) == 0 {
		return nil, fmt.Errorf("no ssh port found in config")
	}
	return ports, nil
}

var sshPortLineRe = regexp.MustCompile(`(?mi)^\s*port\s+(\d+)\s*$`)

func parseSSHPortLines(raw string) []int {
	matches := sshPortLineRe.FindAllStringSubmatch(raw, -1)
	ports := make([]int, 0)
	seen := map[int]struct{}{}
	for _, match := range matches {
		if len(match) < 2 {
			continue
		}
		port, err := strconv.Atoi(match[1])
		if err != nil || port < 1 || port > 65535 {
			continue
		}
		if _, exists := seen[port]; exists {
			continue
		}
		seen[port] = struct{}{}
		ports = append(ports, port)
	}
	sort.Ints(ports)
	return ports
}

func parseSSHListenPorts(raw string) []int {
	lines := strings.Split(raw, "\n")
	ports := make([]int, 0)
	seen := map[int]struct{}{}
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || !strings.Contains(line, "sshd") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		local := fields[3]
		idx := strings.LastIndex(local, ":")
		if idx < 0 || idx == len(local)-1 {
			continue
		}
		port, err := strconv.Atoi(strings.TrimSpace(local[idx+1:]))
		if err != nil || port < 1 || port > 65535 {
			continue
		}
		if _, exists := seen[port]; exists {
			continue
		}
		seen[port] = struct{}{}
		ports = append(ports, port)
	}
	sort.Ints(ports)
	return ports
}
