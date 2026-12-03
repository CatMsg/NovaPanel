package service

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/database/model"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/CatMsg/NovaPanel/config"
	"github.com/CatMsg/NovaPanel/logger"
	"gorm.io/gorm"
)

const (
	managedWebPortForwardTag = "panel-web-port"
	managedSubPortForwardTag = "panel-sub-port"
)

var portForwardingMu sync.Mutex
var portForwardingBatchMu sync.RWMutex
var portForwardingMutationMu sync.Mutex

const portForwardCommandTimeout = 2 * time.Minute

var managedPanelApplyProtocols = []string{"tcp"}
var managedPanelCleanupProtocols = []string{"tcp", "udp"}
var managedForwardProtocols = []string{"tcp", "udp"}

type managedForwardSpec struct {
	tag             string
	listenPort      int
	ports           []int
	portRanges      []managedPortRange
	protocols       []string
	removeProtocols []string
	active          bool
}

type managedForwardPlanEntry struct {
	scope string
	spec  managedForwardSpec
}

type managedForwardPlan struct {
	entries []managedForwardPlanEntry
	issues  []error
}

func (plan *managedForwardPlan) add(scope string, spec managedForwardSpec, reportSSHConflicts bool) error {
	spec = spec.normalized()
	if !spec.active {
		return nil
	}
	if strings.TrimSpace(spec.tag) == "" {
		return fmt.Errorf("%s 缺少端口转发标签", scope)
	}
	if err := validateManagedForwardSpecPorts(spec); err != nil {
		var conflict *sshPortConflictError
		if reportSSHConflicts && errors.As(err, &conflict) {
			plan.issues = append(plan.issues, fmt.Errorf("%s %s: %w", scope, spec.tag, err))
			return nil
		}
		return fmt.Errorf("%s %s: %w", scope, spec.tag, err)
	}
	for _, existing := range plan.entries {
		if existing.spec.tag == spec.tag {
			return fmt.Errorf("受管端口转发标签重复 %q（%s 与 %s）", spec.tag, existing.scope, scope)
		}
	}
	plan.entries = append(plan.entries, managedForwardPlanEntry{scope: scope, spec: spec})
	return nil
}

func buildManagedForwardPlan(settingService *SettingService, inboundService *InboundService, endpointService *EndpointService) (*managedForwardPlan, error) {
	if settingService == nil {
		settingService = &SettingService{}
	}
	plan := &managedForwardPlan{entries: make([]managedForwardPlanEntry, 0)}
	webPort, err := settingService.GetPort()
	if err != nil {
		return nil, fmt.Errorf("读取面板端口失败: %w", err)
	}
	subPort, err := settingService.GetSubPort()
	if err != nil {
		return nil, fmt.Errorf("读取订阅端口失败: %w", err)
	}
	if err := ValidateManagedPanelPorts(webPort, subPort); err != nil {
		return nil, err
	}
	panelSpecs := []managedForwardSpec{
		{
			tag: managedWebPortForwardTag, listenPort: webPort, ports: []int{webPort},
			protocols: managedPanelApplyProtocols, removeProtocols: managedPanelCleanupProtocols, active: true,
		},
		{
			tag: managedSubPortForwardTag, listenPort: subPort, ports: []int{subPort},
			protocols: managedPanelApplyProtocols, removeProtocols: managedPanelCleanupProtocols, active: true,
		},
	}
	for _, spec := range panelSpecs {
		if err := plan.add("面板", spec, false); err != nil {
			return nil, err
		}
	}

	db := database.GetDB()
	if (inboundService != nil || endpointService != nil) && db == nil {
		return nil, fmt.Errorf("数据库尚未初始化，无法读取受管端口配置")
	}
	if inboundService != nil {
		var inbounds []model.Inbound
		if err := db.Model(model.Inbound{}).Find(&inbounds).Error; err != nil {
			return nil, fmt.Errorf("读取入站端口配置失败: %w", err)
		}
		for i := range inbounds {
			spec, err := collectInboundForwardSpec(&inbounds[i])
			if err != nil {
				return nil, fmt.Errorf("校验入站 %s 的端口配置失败: %w", inbounds[i].Tag, err)
			}
			if err := plan.add("入站", spec, true); err != nil {
				return nil, err
			}
		}
	}
	if endpointService != nil {
		var endpoints []model.Endpoint
		if err := db.Model(model.Endpoint{}).Find(&endpoints).Error; err != nil {
			return nil, fmt.Errorf("读取节点端口配置失败: %w", err)
		}
		for i := range endpoints {
			spec, err := collectEndpointForwardSpec(&endpoints[i])
			if err != nil {
				return nil, fmt.Errorf("校验节点 %s 的端口配置失败: %w", endpoints[i].Tag, err)
			}
			if err := plan.add("节点", spec, true); err != nil {
				return nil, err
			}
		}
	}
	return plan, nil
}

func applyManagedForwardPlan(plan *managedForwardPlan) error {
	return applyManagedForwardPlanWithExecutor(plan, executePortForwardRangeScript)
}

func applyManagedForwardPlanWithExecutor(plan *managedForwardPlan, execute managedForwardScriptExecutor) error {
	if plan == nil {
		return fmt.Errorf("端口转发计划为空")
	}
	if execute == nil {
		return fmt.Errorf("端口转发执行器为空")
	}
	errs := append([]error(nil), plan.issues...)
	type failedEntry struct {
		entry      managedForwardPlanEntry
		applyErr   error
		cleanupErr error
	}
	var failed []failedEntry
	for _, entry := range plan.entries {
		spec := entry.spec.normalized()
		if err := execute("apply", spec.tag, spec.listenPort, spec.portRanges, spec.protocols); err != nil {
			wrapped := fmt.Errorf("应用%s %s端口转发失败: %w", entry.scope, spec.tag, err)
			logger.Warning(wrapped)
			var cleanupErr error
			if err := execute("remove", spec.tag, spec.listenPort, spec.portRanges, spec.removeProtocols); err != nil {
				cleanupErr = fmt.Errorf("清理失败的%s %s端口转发规则失败: %w", entry.scope, spec.tag, err)
			}
			failed = append(failed, failedEntry{entry: entry, applyErr: wrapped, cleanupErr: cleanupErr})
		}
	}

	for _, failure := range failed {
		spec := failure.entry.spec.normalized()
		if err := execute("apply", spec.tag, spec.listenPort, spec.portRanges, spec.protocols); err != nil {
			retryErr := fmt.Errorf("重试应用%s %s端口转发失败: %w", failure.entry.scope, spec.tag, err)
			logger.Warning(retryErr)
			errs = append(errs, errors.Join(failure.applyErr, failure.cleanupErr, retryErr))
			if cleanupErr := execute("remove", spec.tag, spec.listenPort, spec.portRanges, spec.removeProtocols); cleanupErr != nil {
				errs = append(errs, fmt.Errorf("清理重试失败的%s %s端口转发规则失败: %w", failure.entry.scope, spec.tag, cleanupErr))
			}
			continue
		}
		logger.Warning("managed port forwarding recovered on retry: ", failure.entry.scope, " ", spec.tag)
	}
	return errors.Join(errs...)
}

func reconcileManagedForwardPlan(plan *managedForwardPlan, apply func() error, prune func(*managedForwardPlan) error) error {
	if plan == nil {
		return fmt.Errorf("端口转发计划为空")
	}
	if apply == nil || prune == nil {
		return fmt.Errorf("端口转发重建操作不完整")
	}
	if err := apply(); err != nil {
		return errors.Join(errors.Join(plan.issues...), fmt.Errorf("目标端口规则应用失败，未清理其余现有规则: %w", err))
	}
	return errors.Join(errors.Join(plan.issues...), prune(plan))
}

func managedForwardChainName(tag string) string {
	sum := sha256.Sum256([]byte(tag))
	return "NPHY2_" + fmt.Sprintf("%x", sum[:6])
}

func (s managedForwardSpec) normalized() managedForwardSpec {
	s.ports = normalizeManagedPorts(s.ports)
	s.portRanges = normalizeManagedPortRanges(append(s.portRanges, managedPortRangesFromPorts(s.ports)...))
	s.protocols = normalizeManagedProtocols(s.protocols)
	s.removeProtocols = normalizeManagedProtocols(s.removeProtocols)
	if len(s.removeProtocols) == 0 {
		s.removeProtocols = append([]string(nil), s.protocols...)
	}
	if s.listenPort < 1 || s.listenPort > 65535 || len(s.portRanges) == 0 || len(s.protocols) == 0 {
		s.active = false
	}
	return s
}

func managedForwardSpecsEqual(a, b managedForwardSpec) bool {
	a = a.normalized()
	b = b.normalized()
	if a.active != b.active || a.tag != b.tag || a.listenPort != b.listenPort {
		return false
	}
	if len(a.portRanges) != len(b.portRanges) || len(a.protocols) != len(b.protocols) {
		return false
	}
	for i := range a.portRanges {
		if a.portRanges[i] != b.portRanges[i] {
			return false
		}
	}
	for i := range a.protocols {
		if a.protocols[i] != b.protocols[i] {
			return false
		}
	}
	return true
}

func normalizeManagedProtocols(protocols []string) []string {
	if len(protocols) == 0 {
		return nil
	}

	seen := make(map[string]struct{}, len(protocols))
	normalized := make([]string, 0, len(protocols))
	for _, protocol := range protocols {
		protocol = strings.ToLower(strings.TrimSpace(protocol))
		if protocol == "" {
			continue
		}
		switch protocol {
		case "tcp", "udp":
		default:
			continue
		}
		if _, ok := seen[protocol]; ok {
			continue
		}
		seen[protocol] = struct{}{}
		normalized = append(normalized, protocol)
	}
	return normalized
}

func validateManagedForwardSpecPorts(spec managedForwardSpec) error {
	spec = spec.normalized()
	if !spec.active {
		return nil
	}
	return validateInboundPortRangesAgainstSSHProtocols(nil, spec.portRanges, spec.protocols)
}

func applyManagedForwardSpec(spec managedForwardSpec) error {
	spec = spec.normalized()
	if !spec.active {
		return nil
	}
	return runPortForwardRangeScript("apply", spec.tag, spec.listenPort, spec.portRanges, spec.protocols)
}

func syncManagedForwardSpecs(oldSpec, newSpec managedForwardSpec) error {
	return syncManagedForwardSpecsWithExecutor(oldSpec, newSpec, executePortForwardRangeScript)
}

type managedForwardScriptExecutor func(action, tag string, listenPort int, ranges []managedPortRange, protocols []string) error

func syncManagedForwardSpecsWithExecutor(oldSpec, newSpec managedForwardSpec, execute managedForwardScriptExecutor) error {
	// Keep remove/apply/rollback indivisible relative to exclusive rebuilds.
	return withManagedPortForwardingMutation(func() error {
		return syncManagedForwardSpecsUnderReadLock(oldSpec, newSpec, execute)
	})
}

func syncManagedForwardSpecsUnderReadLock(oldSpec, newSpec managedForwardSpec, execute managedForwardScriptExecutor) error {
	oldSpec = oldSpec.normalized()
	newSpec = newSpec.normalized()

	if execute == nil {
		return fmt.Errorf("managed port forwarding executor is nil")
	}
	if err := validateManagedForwardSpecPorts(newSpec); err != nil {
		return err
	}
	if managedForwardSpecsEqual(oldSpec, newSpec) {
		return nil
	}

	if oldSpec.active {
		if err := execute("remove", oldSpec.tag, oldSpec.listenPort, oldSpec.portRanges, oldSpec.removeProtocols); err != nil {
			return err
		}
	}

	if !newSpec.active {
		return nil
	}

	if err := execute("apply", newSpec.tag, newSpec.listenPort, newSpec.portRanges, newSpec.protocols); err != nil {
		if oldSpec.active {
			rollbackErr := execute("apply", oldSpec.tag, oldSpec.listenPort, oldSpec.portRanges, oldSpec.protocols)
			if rollbackErr != nil {
				return errors.Join(err, fmt.Errorf("rollback managed port forwarding for %s failed: %w", newSpec.tag, rollbackErr))
			}
		} else {
			rollbackErr := execute("remove", newSpec.tag, newSpec.listenPort, newSpec.portRanges, newSpec.removeProtocols)
			if rollbackErr != nil {
				return errors.Join(err, fmt.Errorf("cleanup managed port forwarding for %s failed: %w", newSpec.tag, rollbackErr))
			}
		}
		return err
	}

	return nil
}

func ValidateManagedPanelPorts(webPort, subPort int) error {
	if webPort < 1 || webPort > 65535 {
		return fmt.Errorf("invalid panel port: %d", webPort)
	}
	if subPort < 1 || subPort > 65535 {
		return fmt.Errorf("invalid sub port: %d", subPort)
	}
	if webPort == subPort {
		return fmt.Errorf("panel port and sub port cannot be the same: %d", webPort)
	}
	return validateInboundPortsAgainstSSH(nil, []int{webPort, subPort})
}

func ValidateManagedPanelPortsWithConflicts(tx *gorm.DB, webPort, subPort int) error {
	if err := ValidateManagedPanelPorts(webPort, subPort); err != nil {
		return err
	}
	if tx == nil {
		return nil
	}
	return validateManagedPanelPortConflicts(tx, webPort, subPort)
}

func syncManagedPortForwarding(tag string, oldPort, newPort int) error {
	if runtime.GOOS != "linux" {
		return nil
	}
	return withManagedPortForwardingMutation(func() error {
		return syncManagedPortForwardingUnderMutationLock(tag, oldPort, newPort, executePortForwardRangeScript)
	})
}

func syncManagedPortForwardingUnderMutationLock(tag string, oldPort, newPort int, execute managedForwardScriptExecutor) error {
	if oldPort < 0 || oldPort > 65535 {
		return fmt.Errorf("invalid old port: %d", oldPort)
	}
	if newPort < 0 || newPort > 65535 {
		return fmt.Errorf("invalid port: %d", newPort)
	}
	oldSpec := managedForwardSpec{
		tag:             tag,
		listenPort:      oldPort,
		ports:           []int{oldPort},
		protocols:       managedPanelApplyProtocols,
		removeProtocols: managedPanelCleanupProtocols,
		active:          oldPort > 0,
	}
	newSpec := managedForwardSpec{
		tag:             tag,
		listenPort:      newPort,
		ports:           []int{newPort},
		protocols:       managedPanelApplyProtocols,
		removeProtocols: managedPanelCleanupProtocols,
		active:          newPort > 0,
	}
	return syncManagedForwardSpecsUnderReadLock(oldSpec, newSpec, execute)
}

func runPortForwardRangeScript(action string, tag string, listenPort int, ranges []managedPortRange, protocols []string) error {
	return withManagedPortForwardingReadLock(func() error {
		return executePortForwardRangeScript(action, tag, listenPort, ranges, protocols)
	})
}

func withManagedPortForwardingReadLock(action func() error) error {
	portForwardingBatchMu.RLock()
	defer portForwardingBatchMu.RUnlock()
	return action()
}

func withManagedPortForwardingMutation(action func() error) error {
	return withManagedPortForwardingReadLock(func() error {
		portForwardingMutationMu.Lock()
		defer portForwardingMutationMu.Unlock()
		return action()
	})
}

func executePortForwardRangeScript(action string, tag string, listenPort int, ranges []managedPortRange, protocols []string) error {
	if config.IsDevelopmentSafeMode() {
		return nil
	}
	if runtime.GOOS != "linux" {
		return nil
	}

	if action != "purge" && tag == "" {
		return nil
	}

	portForwardingMu.Lock()
	defer portForwardingMu.Unlock()

	args := []string{action}
	if action != "purge" {
		args = append(args, tag, strconv.Itoa(listenPort), joinManagedPortRanges(ranges))
		args = append(args, strings.Join(protocols, ","))
	}
	_, err := runCommandOutput(portForwardCommandTimeout, "bash", append([]string{hy2ForwardScriptPath()}, args...)...)
	if err != nil {
		wrapped := formatExternalCommandError("port forwarding sync failed", err)
		logger.Warning(wrapped)
		return wrapped
	}
	serverStatusCache.mu.Lock()
	delete(serverStatusCache.entries, "ports")
	delete(serverStatusCache.entries, "sys")
	serverStatusCache.mu.Unlock()

	return nil
}

func executePortForwardPruneScript(backend string, plan *managedForwardPlan) error {
	if plan == nil {
		return fmt.Errorf("端口转发计划为空")
	}
	if config.IsDevelopmentSafeMode() || runtime.GOOS != "linux" {
		return nil
	}
	backend = strings.ToLower(strings.TrimSpace(backend))
	if backend != "ufw" && backend != "iptables" && backend != "nftables" {
		return fmt.Errorf("unsupported firewall backend for managed-port prune: %q", backend)
	}

	keepFile, err := os.CreateTemp("", "novapanel-managed-ports-*.keep")
	if err != nil {
		return fmt.Errorf("create managed-port keep list: %w", err)
	}
	keepPath := keepFile.Name()
	defer os.Remove(keepPath)
	for _, entry := range plan.entries {
		if _, err := fmt.Fprintln(keepFile, managedForwardChainName(entry.spec.tag)); err != nil {
			_ = keepFile.Close()
			return fmt.Errorf("write managed-port keep list: %w", err)
		}
	}
	if err := keepFile.Close(); err != nil {
		return fmt.Errorf("close managed-port keep list: %w", err)
	}

	portForwardingMu.Lock()
	defer portForwardingMu.Unlock()
	_, err = runCommandOutput(portForwardCommandTimeout, "bash", hy2ForwardScriptPath(), "prune", backend, keepPath)
	if err != nil {
		wrapped := formatExternalCommandError("managed firewall prune failed", err)
		logger.Warning(wrapped)
		return wrapped
	}
	serverStatusCache.mu.Lock()
	delete(serverStatusCache.entries, "ports")
	delete(serverStatusCache.entries, "sys")
	serverStatusCache.mu.Unlock()
	return nil
}

func (s *SettingService) SyncManagedPortForwarding(tag string, oldPort, newPort int) error {
	return syncManagedPortForwarding(tag, oldPort, newPort)
}

func syncManagedPanelPortForwarding(oldWebPort, newWebPort, oldSubPort, newSubPort int) error {
	if runtime.GOOS != "linux" {
		return nil
	}
	if oldWebPort == newWebPort && oldSubPort == newSubPort {
		return nil
	}
	if err := ValidateManagedPanelPorts(newWebPort, newSubPort); err != nil {
		return err
	}
	if _, err := ensureFirewallBackend(); err != nil {
		return err
	}
	return syncManagedPanelPortForwardingTransaction(oldWebPort, newWebPort, oldSubPort, newSubPort, executePortForwardRangeScript)
}

func syncManagedPanelPortForwardingTransaction(oldWebPort, newWebPort, oldSubPort, newSubPort int, execute managedForwardScriptExecutor) error {
	changedWeb := oldWebPort != newWebPort
	changedSub := oldSubPort != newSubPort
	if !changedWeb && !changedSub {
		return nil
	}
	return withManagedPortForwardingMutation(func() error {
		if changedWeb {
			if err := syncManagedPortForwardingUnderMutationLock(managedWebPortForwardTag, oldWebPort, newWebPort, execute); err != nil {
				return err
			}
		}
		if changedSub {
			if err := syncManagedPortForwardingUnderMutationLock(managedSubPortForwardTag, oldSubPort, newSubPort, execute); err != nil {
				if changedWeb {
					rollbackErr := syncManagedPortForwardingUnderMutationLock(managedWebPortForwardTag, newWebPort, oldWebPort, execute)
					if rollbackErr != nil {
						return errors.Join(err, fmt.Errorf("rollback managed web port forwarding failed: %w", rollbackErr))
					}
				}
				return err
			}
		}
		return nil
	})
}

func (s *SettingService) SyncManagedPanelPortForwarding(oldWebPort, newWebPort, oldSubPort, newSubPort int) error {
	return syncManagedPanelPortForwarding(oldWebPort, newWebPort, oldSubPort, newSubPort)
}

func (s *SettingService) RebuildManagedPortForwarding() error {
	if runtime.GOOS != "linux" {
		return nil
	}

	backend, err := ensureFirewallBackend()
	if err != nil {
		return err
	}
	logger.Info("rebuilding managed port forwarding with backend: ", backend)
	portForwardingBatchMu.Lock()
	defer portForwardingBatchMu.Unlock()
	plan, err := buildManagedForwardPlan(s, nil, nil)
	if err != nil {
		return fmt.Errorf("managed port forwarding preflight failed: %w", err)
	}
	return applyManagedForwardPlan(plan)
}

func collectEndpointForwardPorts(endpoint *model.Endpoint) (int, []int, []string, bool, error) {
	if endpoint == nil {
		return 0, nil, nil, false, nil
	}

	full, err := endpoint.MarshalJSON()
	if err != nil {
		return 0, nil, nil, false, err
	}

	var payload map[string]interface{}
	if err := json.Unmarshal(full, &payload); err != nil {
		return 0, nil, nil, false, err
	}

	portKey := model.EndpointPortKey(endpoint.Type)
	protocols := managedForwardProtocols
	if strings.EqualFold(endpoint.Type, "masque") || strings.EqualFold(endpoint.Type, "wireguard") {
		protocols = []string{"udp"}
	}
	if strings.EqualFold(endpoint.Type, "mieru") {
		return 0, nil, nil, false, nil
	}

	rawPort, ok := payload[portKey]
	if !ok || rawPort == nil {
		return 0, nil, nil, false, nil
	}

	listenPort, err := normalizeManagedPort(rawPort)
	if err != nil {
		return 0, nil, nil, false, fmt.Errorf("invalid %s for endpoint %s: %w", portKey, endpoint.Tag, err)
	}

	return listenPort, []int{listenPort}, protocols, true, nil
}

func collectEndpointForwardSpec(endpoint *model.Endpoint) (managedForwardSpec, error) {
	if endpoint == nil {
		return managedForwardSpec{}, nil
	}

	listenPort, ports, protocols, active, err := collectEndpointForwardPorts(endpoint)
	if err != nil {
		return managedForwardSpec{}, err
	}
	return managedForwardSpec{
		tag:             endpoint.Tag,
		listenPort:      listenPort,
		ports:           ports,
		protocols:       protocols,
		removeProtocols: protocols,
		active:          active,
	}.normalized(), nil
}

func normalizeManagedPort(raw interface{}) (int, error) {
	switch v := raw.(type) {
	case float64:
		if v < 1 || v > 65535 {
			return 0, fmt.Errorf("invalid port: %v", v)
		}
		return int(v), nil
	case json.Number:
		port, err := v.Int64()
		if err != nil {
			return 0, err
		}
		if port < 1 || port > 65535 {
			return 0, fmt.Errorf("invalid port: %d", port)
		}
		return int(port), nil
	default:
		port, err := strconv.Atoi(fmt.Sprint(raw))
		if err != nil {
			return 0, err
		}
		if port < 1 || port > 65535 {
			return 0, fmt.Errorf("invalid port: %d", port)
		}
		return port, nil
	}
}

func syncManagedEndpointPortForwarding(oldEndpoint, newEndpoint *model.Endpoint) error {
	if runtime.GOOS != "linux" {
		return nil
	}

	var oldSpec managedForwardSpec
	var err error
	if oldEndpoint != nil {
		oldSpec, err = collectEndpointForwardSpec(oldEndpoint)
		if err != nil {
			return err
		}
	}

	var newSpec managedForwardSpec
	if newEndpoint != nil {
		newSpec, err = collectEndpointForwardSpec(newEndpoint)
		if err != nil {
			return err
		}
	}

	return syncManagedForwardSpecs(oldSpec, newSpec)
}

func (s *EndpointService) SyncManagedEndpointPortForwarding(oldEndpoint, newEndpoint *model.Endpoint) error {
	return syncManagedEndpointPortForwarding(oldEndpoint, newEndpoint)
}

func (s *EndpointService) RebuildEndpointPortForwarding() error {
	if runtime.GOOS != "linux" {
		return nil
	}
	return (&SettingService{}).RebuildAllManagedPortForwarding(&InboundService{}, s)
}

func (s *SettingService) RebuildAllManagedPortForwarding(inboundService *InboundService, endpointService *EndpointService) error {
	if runtime.GOOS != "linux" {
		return nil
	}

	backend, err := ensureFirewallBackend()
	if err != nil {
		return err
	}
	logger.Info("rebuilding all managed port forwarding with backend: ", backend)
	if inboundService == nil {
		inboundService = &InboundService{}
	}
	if endpointService == nil {
		endpointService = &EndpointService{}
	}
	portForwardingBatchMu.Lock()
	defer portForwardingBatchMu.Unlock()

	plan, err := buildManagedForwardPlan(s, inboundService, endpointService)
	if err != nil {
		return fmt.Errorf("managed port forwarding preflight failed; existing rules were preserved: %w", err)
	}

	return reconcileManagedForwardPlan(plan, func() error {
		applyPlan := *plan
		applyPlan.issues = nil
		return applyManagedForwardPlan(&applyPlan)
	}, func(plan *managedForwardPlan) error {
		return executePortForwardPruneScript(backend, plan)
	})
}
