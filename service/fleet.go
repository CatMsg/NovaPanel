package service

import (
	"crypto/aes"
	"crypto/cipher"
	crand "crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/CatMsg/NovaPanel/config"
	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/database/model"
	"github.com/CatMsg/NovaPanel/util/common"
	"gorm.io/gorm"
)

const (
	fleetSettingKey          = "fleetServers"
	fleetLastKnownSettingKey = "fleetLastKnown"
	maxFleetServerIDBytes    = 128
	maxFleetServerNameBytes  = 256
	maxFleetServerURLBytes   = 2048
	maxFleetServerTokenBytes = 4096
)

type FleetServer struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	URL      string `json:"url"`
	TokenEnc string `json:"tokenEnc"`
	Enabled  bool   `json:"enabled"`
}

type FleetServerInput struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	URL     string `json:"url"`
	Token   string `json:"token"`
	Enabled bool   `json:"enabled"`
}

type FleetServerView struct {
	ID                 string                 `json:"id"`
	Name               string                 `json:"name"`
	URL                string                 `json:"url"`
	Enabled            bool                   `json:"enabled"`
	TokenSet           bool                   `json:"tokenSet"`
	Reachable          bool                   `json:"reachable"`
	LatencyMs          int64                  `json:"latencyMs"`
	CheckedAt          time.Time              `json:"checkedAt"`
	Error              string                 `json:"error,omitempty"`
	LastKnown          bool                   `json:"lastKnown,omitempty"`
	LastSuccessAt      string                 `json:"lastSuccessAt,omitempty"`
	System             map[string]interface{} `json:"system,omitempty"`
	Core               map[string]interface{} `json:"core,omitempty"`
	PublicIP           string                 `json:"publicIp,omitempty"`
	PublicIPv4         string                 `json:"publicIpv4,omitempty"`
	PublicIPv6         string                 `json:"publicIpv6,omitempty"`
	Uptime             int64                  `json:"uptime,omitempty"`
	CPUPercent         float64                `json:"cpuPercent"`
	MemoryUsed         int64                  `json:"memoryUsed"`
	MemoryTotal        int64                  `json:"memoryTotal"`
	NetworkSent        int64                  `json:"networkSent"`
	NetworkReceived    int64                  `json:"networkReceived"`
	NetworkTotalsReady bool                   `json:"networkTotalsReady"`
	ResourcesReady     bool                   `json:"resourcesReady"`
	TrafficBudget      *TrafficBudgetStatus   `json:"trafficBudget,omitempty"`
	OnlineUsers        int                    `json:"onlineUsers,omitempty"`
	OnlineInbounds     int                    `json:"onlineInbounds,omitempty"`
	OnlineOutbounds    int                    `json:"onlineOutbounds,omitempty"`
	Clients            int                    `json:"clients,omitempty"`
	Inbounds           int                    `json:"inbounds,omitempty"`
	Outbounds          int                    `json:"outbounds,omitempty"`
	Endpoints          int                    `json:"endpoints,omitempty"`
	MasqueTotal        int                    `json:"masqueTotal,omitempty"`
	MasqueRunning      int                    `json:"masqueRunning,omitempty"`
	MieruTotal         int                    `json:"mieruTotal,omitempty"`
	MieruRunning       int                    `json:"mieruRunning,omitempty"`
	PortBackend        string                 `json:"portBackend,omitempty"`
	Listeners          int                    `json:"listeners,omitempty"`
	NatRules           int                    `json:"natRules,omitempty"`
	Configuration      *FleetConfigProfile    `json:"configuration,omitempty"`
	Drift              []FleetConfigDrift     `json:"drift,omitempty"`
	DriftCount         int                    `json:"driftCount,omitempty"`
}

type FleetSnapshot struct {
	Servers    []FleetServerView `json:"servers"`
	CheckedAt  time.Time         `json:"checkedAt"`
	BaselineID string            `json:"baselineId"`
}

type FleetConfigProfile struct {
	AppVersion  string `json:"appVersion"`
	WebPort     int    `json:"webPort"`
	WebPath     string `json:"webPath"`
	WebTLS      string `json:"webTls"`
	WebDomain   string `json:"webDomain,omitempty"`
	SubPort     int    `json:"subPort"`
	SubPath     string `json:"subPath"`
	SubTLS      string `json:"subTls"`
	SubDomain   string `json:"subDomain,omitempty"`
	SubMode     string `json:"subMode"`
	SubEncode   bool   `json:"subEncode"`
	SubShowInfo bool   `json:"subShowInfo"`
}

type FleetConfigDrift struct {
	Field    string      `json:"field"`
	Label    string      `json:"label"`
	Expected interface{} `json:"expected"`
	Actual   interface{} `json:"actual"`
}

type fleetAPIResponse struct {
	Success bool        `json:"success"`
	Msg     string      `json:"msg"`
	Obj     interface{} `json:"obj"`
}

type FleetService struct {
	SettingService
}

var fleetLastKnown = struct {
	sync.RWMutex
	views map[string]FleetServerView
}{views: make(map[string]FleetServerView)}

var fleetLastKnownPersistence = struct {
	sync.Mutex
	lastWrite time.Time
}{}

func (s *FleetService) GetFleetStatus() map[string]interface{} {
	serverService := &ServerService{}
	status := serverService.GetStatus("sys,sbd,db,cpu,mem,net")
	ipv4, ipv6 := serverService.GetPublicIPs()
	publicIP := ipv4
	if publicIP == "" {
		publicIP = ipv6
	}
	result := map[string]interface{}{
		"system":   (*status)["sys"],
		"core":     (*status)["sbd"],
		"database": (*status)["db"],
		"resources": map[string]interface{}{
			"cpu":     (*status)["cpu"],
			"memory":  (*status)["mem"],
			"network": (*status)["net"],
		},
		"publicIp":      publicIP,
		"publicIpv4":    ipv4,
		"publicIpv6":    ipv6,
		"ports":         serverService.GetPortStatus(),
		"configuration": s.getFleetConfigProfile(),
		"trafficBudget": GetTrafficBudgetService().GetStatusSnapshot(),
	}

	online, err := (&StatsService{}).GetOnlines()
	if err == nil {
		result["online"] = map[string]interface{}{
			"users":     len(online.User),
			"inbounds":  len(online.Inbound),
			"outbounds": len(online.Outbound),
		}
	}
	if masque := GetMasqueService(); masque != nil {
		result["masque"] = masque.GetSummary()
	}
	if mieru := GetMieruService(); mieru != nil {
		result["mieru"] = mieru.GetSummary()
	}
	return result
}

func (s *FleetService) GetFleet() (*FleetSnapshot, error) {
	configs, err := s.loadFleetServers()
	if err != nil {
		return nil, err
	}

	servers := make([]FleetServerView, 0, len(configs)+1)
	servers = append(servers, s.localFleetView())
	remoteViews := make([]FleetServerView, len(configs))
	var waitGroup sync.WaitGroup
	for index, config := range configs {
		if !config.Enabled {
			remoteViews[index] = FleetServerView{
				ID:       config.ID,
				Name:     config.Name,
				URL:      config.URL,
				Enabled:  false,
				TokenSet: config.TokenEnc != "",
				Error:    "已停用",
			}
			continue
		}
		waitGroup.Add(1)
		go func(index int, config FleetServer) {
			defer waitGroup.Done()
			remoteViews[index] = s.fetchFleetServer(config)
		}(index, config)
	}
	waitGroup.Wait()
	s.persistFleetViews(remoteViews)
	servers = append(servers, remoteViews...)
	applyFleetConfigurationDrift(servers)

	return &FleetSnapshot{Servers: servers, CheckedAt: time.Now(), BaselineID: "local"}, nil
}

func (s *FleetService) GetFleetServer(id string) (*FleetServerView, error) {
	id = strings.TrimSpace(id)
	if id == "local" {
		view := s.localFleetView()
		return &view, nil
	}
	configs, err := s.loadFleetServers()
	if err != nil {
		return nil, err
	}
	for _, config := range configs {
		if config.ID == id {
			view := s.fetchFleetServer(config)
			pair := []FleetServerView{s.localFleetView(), view}
			applyFleetConfigurationDrift(pair)
			view = pair[1]
			return &view, nil
		}
	}
	return nil, fmt.Errorf("服务器不存在: %s", id)
}

func (s *FleetService) SaveFleet(inputs []FleetServerInput) error {
	if len(inputs) > database.MaxFleetServers {
		return common.NewErrorf("服务器数量不能超过 %d 台", database.MaxFleetServers)
	}

	old, err := s.loadFleetServers()
	if err != nil {
		return err
	}
	oldByID := make(map[string]FleetServer, len(old))
	for _, item := range old {
		oldByID[item.ID] = item
	}

	result := make([]FleetServer, 0, len(inputs))
	seen := make(map[string]struct{}, len(inputs))
	for _, input := range inputs {
		name := strings.TrimSpace(input.Name)
		if name == "" {
			return common.NewError("服务器名称不能为空")
		}
		if len(name) > maxFleetServerNameBytes || len(input.ID) > maxFleetServerIDBytes || len(input.URL) > maxFleetServerURLBytes || len(input.Token) > maxFleetServerTokenBytes {
			return common.NewError("服务器名称、ID、地址或令牌超出长度限制")
		}
		baseURL, err := normalizeFleetURL(input.URL)
		if err != nil {
			return err
		}
		id := strings.TrimSpace(input.ID)
		if id == "" {
			id = common.Random(16)
		}
		if _, ok := seen[id]; ok {
			return common.NewError("服务器 ID 重复")
		}
		seen[id] = struct{}{}

		item := FleetServer{ID: id, Name: name, URL: baseURL, Enabled: input.Enabled}
		previous := oldByID[id]
		if strings.TrimSpace(input.Token) != "" {
			item.TokenEnc, err = s.encryptFleetToken(strings.TrimSpace(input.Token))
			if err != nil {
				return err
			}
		} else {
			item.TokenEnc = previous.TokenEnc
		}
		if item.TokenEnc == "" {
			return fmt.Errorf("服务器 %q 尚未填写 API 令牌", name)
		}
		result = append(result, item)
	}

	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	if len(raw) > database.MaxFleetConfigBytes {
		return common.NewError("服务器集合配置超出大小限制")
	}
	if err := database.WithRetryTx(5, 100*time.Millisecond, func(tx *gorm.DB) error {
		return tx.Where("key = ?", fleetSettingKey).Assign(model.Setting{Key: fleetSettingKey, Value: string(raw)}).FirstOrCreate(&model.Setting{}).Error
	}); err != nil {
		return err
	}

	// Endpoints, URLs, or credentials may have changed. Never reuse status
	// snapshots collected with the previous configuration.
	fleetLastKnown.Lock()
	fleetLastKnown.views = make(map[string]FleetServerView)
	fleetLastKnown.Unlock()
	return nil
}

func (s *FleetService) loadFleetServers() ([]FleetServer, error) {
	db := database.GetDB()
	if db == nil {
		return nil, errors.New("database is not initialized")
	}
	var storedBytes sql.NullInt64
	err := db.Raw("SELECT length(CAST(value AS BLOB)) FROM settings WHERE key = ?", fleetSettingKey).Row().Scan(&storedBytes)
	if database.IsNotFound(err) || errors.Is(err, sql.ErrNoRows) {
		return []FleetServer{}, nil
	}
	if err != nil {
		return nil, err
	}
	if !storedBytes.Valid {
		return nil, errors.New("服务器集合配置无效")
	}
	if storedBytes.Int64 > database.MaxFleetConfigBytes {
		return nil, fmt.Errorf("服务器集合配置超过 %d 字节限制", database.MaxFleetConfigBytes)
	}

	var setting model.Setting
	err = db.Where("key = ?", fleetSettingKey).First(&setting).Error
	if database.IsNotFound(err) {
		return []FleetServer{}, nil
	}
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(setting.Value) == "" {
		return []FleetServer{}, nil
	}
	if len(setting.Value) > database.MaxFleetConfigBytes {
		return nil, fmt.Errorf("服务器集合配置超过 %d 字节限制", database.MaxFleetConfigBytes)
	}
	var result []FleetServer
	if err := json.Unmarshal([]byte(setting.Value), &result); err != nil {
		return nil, fmt.Errorf("服务器集合配置损坏: %w", err)
	}
	if result == nil {
		return nil, errors.New("服务器集合配置必须是数组")
	}
	if len(result) > database.MaxFleetServers {
		return nil, fmt.Errorf("服务器集合配置超过 %d 台限制", database.MaxFleetServers)
	}
	return result, nil
}

func (s *FleetService) localFleetView() FleetServerView {
	view := FleetServerView{
		ID:        "local",
		Name:      "本机",
		URL:       "本机",
		Enabled:   true,
		TokenSet:  true,
		Reachable: true,
		LatencyMs: 0,
		CheckedAt: time.Now(),
	}
	s.applyFleetStatus(&view, s.GetFleetStatus())
	return view
}

func (s *FleetService) fetchFleetServer(config FleetServer) FleetServerView {
	view := FleetServerView{
		ID:        config.ID,
		Name:      config.Name,
		URL:       config.URL,
		Enabled:   config.Enabled,
		TokenSet:  config.TokenEnc != "",
		CheckedAt: time.Now(),
	}
	token, err := s.decryptFleetToken(config.TokenEnc)
	if err != nil {
		view.Error = "令牌解密失败"
		return view
	}

	started := time.Now()
	var status fleetAPIResponse
	var statusErr error
	for attempt := 0; attempt < 2; attempt++ {
		status, statusErr = s.fetchFleetAPI(config.URL, token, "fleet-status", "")
		if statusErr == nil {
			break
		}
		if attempt == 0 {
			time.Sleep(250 * time.Millisecond)
		}
	}
	if statusErr != nil {
		view.Error = statusErr.Error()
		view.LatencyMs = time.Since(started).Milliseconds()
		fleetLastKnown.RLock()
		previous, ok := fleetLastKnown.views[config.ID]
		fleetLastKnown.RUnlock()
		if !ok {
			previous, ok = s.loadPersistedFleetView(config.ID)
		}
		if ok {
			previous.ID = config.ID
			previous.Name = config.Name
			previous.URL = config.URL
			previous.Enabled = config.Enabled
			previous.TokenSet = config.TokenEnc != ""
			previous.Reachable = false
			previous.LastKnown = true
			previous.CheckedAt = view.CheckedAt
			previous.LatencyMs = view.LatencyMs
			previous.Error = view.Error
			return previous
		}
		return view
	}
	view.LatencyMs = time.Since(started).Milliseconds()
	view.Reachable = true
	view.LastSuccessAt = time.Now().Format(time.RFC3339)
	if payload, ok := status.Obj.(map[string]interface{}); ok {
		s.applyFleetStatus(&view, payload)
	}
	fleetLastKnown.Lock()
	fleetLastKnown.views[config.ID] = view
	fleetLastKnown.Unlock()
	return view
}

func (s *FleetService) loadPersistedFleetView(id string) (FleetServerView, bool) {
	var setting model.Setting
	if err := database.GetDB().Where("key = ?", fleetLastKnownSettingKey).First(&setting).Error; err != nil {
		return FleetServerView{}, false
	}
	views := make(map[string]FleetServerView)
	if err := json.Unmarshal([]byte(setting.Value), &views); err != nil {
		return FleetServerView{}, false
	}
	view, ok := views[id]
	return view, ok
}

func (s *FleetService) persistFleetViews(current []FleetServerView) {
	fleetLastKnownPersistence.Lock()
	defer fleetLastKnownPersistence.Unlock()
	if time.Since(fleetLastKnownPersistence.lastWrite) < 30*time.Second {
		return
	}
	views := make(map[string]FleetServerView)
	var setting model.Setting
	if err := database.GetDB().Where("key = ?", fleetLastKnownSettingKey).First(&setting).Error; err == nil {
		_ = json.Unmarshal([]byte(setting.Value), &views)
	}
	for _, view := range current {
		if !view.Reachable || view.ID == "" {
			continue
		}
		view.LastKnown = false
		views[view.ID] = view
	}
	raw, err := json.Marshal(views)
	if err != nil {
		return
	}
	if err := database.WithRetryTx(3, 100*time.Millisecond, func(tx *gorm.DB) error {
		return tx.Where("key = ?", fleetLastKnownSettingKey).
			Assign(model.Setting{Key: fleetLastKnownSettingKey, Value: string(raw)}).
			FirstOrCreate(&model.Setting{}).Error
	}); err == nil {
		fleetLastKnownPersistence.lastWrite = time.Now()
	}
}

// FleetAction executes a safe operational action for a local or configured
// remote panel. Updates are delegated to the existing detached novas updater.
func (s *FleetService) FleetAction(id, action string) (interface{}, error) {
	id = strings.TrimSpace(id)
	action = strings.TrimSpace(action)
	if action != "logs" && action != "restart" && action != "update" && action != "update-status" {
		return nil, fmt.Errorf("不支持的服务器操作: %s", action)
	}
	if id == "local" {
		if action == "logs" {
			return (&ServerService{}).GetLogs("100", "info"), nil
		}
		if action == "update-status" {
			return GetUpdateStatus()
		}
		if action == "update" {
			started, runID, err := StartBackgroundUpdate()
			if err != nil {
				return nil, err
			}
			if !started {
				status, statusErr := GetUpdateStatus()
				if statusErr != nil {
					return nil, statusErr
				}
				status["scheduled"] = false
				status["message"] = "已有更新任务正在运行"
				return status, nil
			}
			return map[string]interface{}{"scheduled": true, "state": "queued", "runId": runID}, nil
		}
		if err := (&PanelService{}).RestartPanel(3 * time.Second); err != nil {
			return nil, err
		}
		return map[string]interface{}{"scheduled": true}, nil
	}
	configs, err := s.loadFleetServers()
	if err != nil {
		return nil, err
	}
	for _, config := range configs {
		if config.ID != id {
			continue
		}
		if !config.Enabled {
			return nil, fmt.Errorf("服务器已停用")
		}
		token, err := s.decryptFleetToken(config.TokenEnc)
		if err != nil {
			return nil, fmt.Errorf("令牌解密失败: %w", err)
		}
		if action == "logs" {
			result, err := s.fetchFleetAPI(config.URL, token, "logs", "c=100&l=info")
			return result.Obj, err
		}
		if action == "update-status" {
			result, err := s.fetchFleetAPI(config.URL, token, "update-status", "")
			return result.Obj, err
		}
		form := url.Values{}
		form.Set("id", "local")
		form.Set("action", "update")
		if action == "update" {
			result, err := s.fetchFleetAPIRequest(http.MethodPost, config.URL, token, "fleet-action", "", strings.NewReader(form.Encode()))
			if err != nil {
				return nil, err
			}
			status, ok := result.Obj.(map[string]interface{})
			if !ok {
				return nil, errors.New("远端未确认更新任务，可能已执行，请先检查更新状态再重试")
			}
			if _, ok := status["scheduled"].(bool); !ok {
				return nil, errors.New("远端未确认更新任务，可能已执行，请先检查更新状态再重试")
			}
			return status, nil
		}
		result, err := s.fetchFleetAPIRequest(http.MethodPost, config.URL, token, "restartApp", "", nil)
		if err != nil {
			return nil, err
		}
		return result.Obj, nil
	}
	return nil, fmt.Errorf("服务器不存在: %s", id)
}

func (s *FleetService) applyFleetStatus(view *FleetServerView, payload map[string]interface{}) {
	if system, ok := payload["system"].(map[string]interface{}); ok {
		view.System = system
	}
	if core, ok := payload["core"].(map[string]interface{}); ok {
		view.Core = core
		if stats, ok := core["stats"].(map[string]interface{}); ok {
			view.Uptime = fleetInt64(stats["Uptime"])
		}
	}
	legacyPublicIP, _ := payload["publicIp"].(string)
	legacyPublicIP = strings.TrimSpace(legacyPublicIP)
	view.PublicIPv4, _ = payload["publicIpv4"].(string)
	view.PublicIPv6, _ = payload["publicIpv6"].(string)
	if legacyPublicIP != "" {
		view.PublicIP = legacyPublicIP
		if view.PublicIPv4 == "" && view.PublicIPv6 == "" {
			if address, err := netip.ParseAddr(legacyPublicIP); err == nil {
				if address.Unmap().Is4() {
					view.PublicIPv4 = legacyPublicIP
				} else if address.Is6() {
					view.PublicIPv6 = legacyPublicIP
				}
			}
		}
	}
	if view.PublicIP == "" {
		view.PublicIP = view.PublicIPv4
		if view.PublicIP == "" {
			view.PublicIP = view.PublicIPv6
		}
	}
	applyFleetResourceInfo(view, payload["resources"])
	view.TrafficBudget = fleetTrafficBudgetFromValue(payload["trafficBudget"])
	applyFleetDatabaseInfo(view, payload["database"])
	if online, ok := payload["online"].(map[string]interface{}); ok {
		view.OnlineUsers = fleetInt(online["users"])
		view.OnlineInbounds = fleetInt(online["inbounds"])
		view.OnlineOutbounds = fleetInt(online["outbounds"])
	}
	if masque, ok := payload["masque"].(map[string]interface{}); ok {
		view.MasqueTotal = fleetInt(masque["total"])
		view.MasqueRunning = fleetInt(masque["running"])
	}
	if mieru, ok := payload["mieru"].(map[string]interface{}); ok {
		view.MieruTotal = fleetInt(mieru["total"])
		view.MieruRunning = fleetInt(mieru["running"])
	}
	if ports, ok := payload["ports"].(map[string]interface{}); ok {
		view.PortBackend, _ = ports["backend"].(string)
		view.Listeners = fleetSliceLength(ports["listeners"])
		view.NatRules = fleetSliceLength(ports["nat_ipv4"]) + fleetSliceLength(ports["nat_ipv6"])
	}
	view.Configuration = fleetConfigProfileFromValue(payload["configuration"])
}

func applyFleetResourceInfo(view *FleetServerView, value interface{}) {
	resources, ok := value.(map[string]interface{})
	if !ok {
		return
	}
	view.ResourcesReady = true
	view.CPUPercent = fleetFloat64(resources["cpu"])
	if memory, ok := resources["memory"].(map[string]interface{}); ok {
		view.MemoryUsed = fleetInt64(memory["current"])
		view.MemoryTotal = fleetInt64(memory["total"])
	}
	if network, ok := resources["network"].(map[string]interface{}); ok {
		_, sentReady := network["sent"]
		_, receivedReady := network["recv"]
		view.NetworkTotalsReady = sentReady && receivedReady
		if view.NetworkTotalsReady {
			view.NetworkSent = fleetInt64(network["sent"])
			view.NetworkReceived = fleetInt64(network["recv"])
		}
	}
}

func fleetTrafficBudgetFromValue(value interface{}) *TrafficBudgetStatus {
	switch status := value.(type) {
	case TrafficBudgetStatus:
		copy := status
		return &copy
	case *TrafficBudgetStatus:
		if status == nil {
			return nil
		}
		copy := *status
		return &copy
	case map[string]interface{}:
		raw, err := json.Marshal(status)
		if err != nil {
			return nil
		}
		var result TrafficBudgetStatus
		if err := json.Unmarshal(raw, &result); err != nil {
			return nil
		}
		return &result
	default:
		return nil
	}
}

func (s *FleetService) getFleetConfigProfile() *FleetConfigProfile {
	profile := &FleetConfigProfile{AppVersion: config.GetVersion()}
	profile.WebPort, _ = s.GetPort()
	profile.WebPath, _ = s.GetWebPath()
	profile.WebDomain, _ = s.GetWebDomain()
	webCert, _ := s.GetCertFile()
	webKey, _ := s.GetKeyFile()
	profile.WebTLS = fleetTLSState(webCert, webKey)
	profile.SubPort, _ = s.GetSubPort()
	profile.SubPath, _ = s.GetSubPath()
	profile.SubDomain, _ = s.GetSubDomain()
	subCert, _ := s.GetSubCertFile()
	subKey, _ := s.GetSubKeyFile()
	profile.SubTLS = fleetTLSState(subCert, subKey)
	profile.SubMode, _ = s.GetSubMode()
	profile.SubEncode, _ = s.GetSubEncode()
	profile.SubShowInfo, _ = s.GetSubShowInfo()
	return profile
}

func fleetTLSState(certFile, keyFile string) string {
	certSet := strings.TrimSpace(certFile) != ""
	keySet := strings.TrimSpace(keyFile) != ""
	if certSet && keySet {
		return "enabled"
	}
	if certSet || keySet {
		return "partial"
	}
	return "disabled"
}

func fleetConfigProfileFromValue(value interface{}) *FleetConfigProfile {
	if value == nil {
		return nil
	}
	if profile, ok := value.(*FleetConfigProfile); ok {
		copy := *profile
		return &copy
	}
	if profile, ok := value.(FleetConfigProfile); ok {
		copy := profile
		return &copy
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	var profile FleetConfigProfile
	if err := json.Unmarshal(raw, &profile); err != nil {
		return nil
	}
	return &profile
}

func applyFleetConfigurationDrift(servers []FleetServerView) {
	if len(servers) == 0 || servers[0].Configuration == nil {
		return
	}
	baseline := servers[0].Configuration
	for index := range servers {
		servers[index].Drift = nil
		servers[index].DriftCount = 0
		if index == 0 || !servers[index].Reachable || servers[index].LastKnown || servers[index].Configuration == nil {
			continue
		}
		actual := servers[index].Configuration
		comparisons := []struct {
			field    string
			label    string
			expected interface{}
			actual   interface{}
		}{
			{"appVersion", "NovaPanel 版本", baseline.AppVersion, actual.AppVersion},
			{"webPort", "面板端口", baseline.WebPort, actual.WebPort},
			{"webPath", "面板路径", baseline.WebPath, actual.WebPath},
			{"webTls", "面板 TLS", baseline.WebTLS, actual.WebTLS},
			{"subPort", "订阅端口", baseline.SubPort, actual.SubPort},
			{"subPath", "订阅路径", baseline.SubPath, actual.SubPath},
			{"subTls", "订阅 TLS", baseline.SubTLS, actual.SubTLS},
			{"subEncode", "订阅 Base64", baseline.SubEncode, actual.SubEncode},
			{"subShowInfo", "订阅用户信息", baseline.SubShowInfo, actual.SubShowInfo},
		}
		for _, comparison := range comparisons {
			if fmt.Sprint(comparison.expected) == fmt.Sprint(comparison.actual) {
				continue
			}
			servers[index].Drift = append(servers[index].Drift, FleetConfigDrift{
				Field: comparison.field, Label: comparison.label,
				Expected: comparison.expected, Actual: comparison.actual,
			})
		}
		servers[index].DriftCount = len(servers[index].Drift)
	}
}

func applyFleetDatabaseInfo(view *FleetServerView, value interface{}) {
	switch databaseInfo := value.(type) {
	case map[string]interface{}:
		view.Clients = fleetInt(databaseInfo["clients"])
		view.Inbounds = fleetInt(databaseInfo["inbounds"])
		view.Outbounds = fleetInt(databaseInfo["outbounds"])
		view.Endpoints = fleetInt(databaseInfo["endpoints"])
	case map[string]int64:
		view.Clients = int(databaseInfo["clients"])
		view.Inbounds = int(databaseInfo["inbounds"])
		view.Outbounds = int(databaseInfo["outbounds"])
		view.Endpoints = int(databaseInfo["endpoints"])
	}
}

func (s *FleetService) fetchFleetAPI(baseURL, token, action, query string) (fleetAPIResponse, error) {
	return s.fetchFleetAPIRequest(http.MethodGet, baseURL, token, action, query, nil)
}

const fleetResponseLimit = 2 << 20

func readFleetResponse(body io.Reader) (fleetAPIResponse, error) {
	raw, err := io.ReadAll(io.LimitReader(body, fleetResponseLimit+1))
	if err != nil {
		return fleetAPIResponse{}, err
	}
	if len(raw) > fleetResponseLimit {
		return fleetAPIResponse{}, fmt.Errorf("远端接口响应超过 %d 字节", fleetResponseLimit)
	}
	var result fleetAPIResponse
	if err := json.Unmarshal(raw, &result); err != nil {
		return fleetAPIResponse{}, err
	}
	if !result.Success {
		if result.Msg == "" {
			result.Msg = "远端接口返回失败"
		}
		return fleetAPIResponse{}, errors.New(result.Msg)
	}
	return result, nil
}

func (s *FleetService) fetchFleetAPIRequest(method, baseURL, token, action, query string, requestBody io.Reader) (fleetAPIResponse, error) {
	var err error
	baseURL, err = normalizeFleetURL(baseURL)
	if err != nil {
		return fleetAPIResponse{}, err
	}
	endpoint := strings.TrimRight(baseURL, "/") + "/apiv2/" + action
	if query != "" {
		endpoint += "?" + query
	}
	req, err := http.NewRequest(method, endpoint, requestBody)
	if err != nil {
		return fleetAPIResponse{}, err
	}
	req.Header.Set("Token", token)
	req.Header.Set("Accept", "application/json")
	if requestBody != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	client := fleetHTTPClient(5 * time.Second)
	resp, err := client.Do(req)
	if err != nil {
		return fleetAPIResponse{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fleetAPIResponse{}, fleetHTTPStatusError(resp.StatusCode)
	}
	return readFleetResponse(resp.Body)
}

func (s *FleetService) encryptFleetToken(token string) (string, error) {
	block, err := s.fleetCipher()
	if err != nil {
		return "", err
	}
	nonce := make([]byte, block.NonceSize())
	if _, err := crand.Read(nonce); err != nil {
		return "", err
	}
	sealed := block.Seal(nonce, nonce, []byte(token), nil)
	return base64.RawURLEncoding.EncodeToString(sealed), nil
}

func (s *FleetService) decryptFleetToken(value string) (string, error) {
	block, err := s.fleetCipher()
	if err != nil {
		return "", err
	}
	sealed, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return "", err
	}
	nonceSize := block.NonceSize()
	if len(sealed) < nonceSize {
		return "", errors.New("invalid encrypted token")
	}
	plain, err := block.Open(nil, sealed[:nonceSize], sealed[nonceSize:], nil)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

func (s *FleetService) fleetCipher() (cipher.AEAD, error) {
	secret, err := s.GetSecret()
	if err != nil {
		return nil, err
	}
	key := sha256.Sum256(secret)
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func normalizeFleetURL(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return "", fmt.Errorf("服务器地址必须是 http 或 https URL")
	}
	if parsed.Scheme == "http" && !fleetLoopbackHost(parsed.Hostname()) {
		return "", errors.New("远端服务器地址必须使用 HTTPS；仅允许 localhost 或回环 IP 使用 HTTP")
	}
	if parsed.User != nil || parsed.Fragment != "" || parsed.RawQuery != "" {
		return "", fmt.Errorf("服务器地址不能包含账号、查询参数或片段")
	}
	return strings.TrimRight(value, "/"), nil
}

func fleetLoopbackHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func fleetSliceLength(value interface{}) int {
	switch typed := value.(type) {
	case []interface{}:
		return len(typed)
	case []map[string]interface{}:
		return len(typed)
	case []PortListenEntry:
		return len(typed)
	case []PortNatEntry:
		return len(typed)
	default:
		return 0
	}
}

func fleetInt(value interface{}) int {
	return int(fleetInt64(value))
}

func fleetInt64(value interface{}) int64 {
	switch typed := value.(type) {
	case int:
		return int64(typed)
	case int64:
		return typed
	case uint32:
		return int64(typed)
	case uint64:
		if typed > math.MaxInt64 {
			return math.MaxInt64
		}
		return int64(typed)
	case float64:
		return int64(typed)
	case json.Number:
		parsed, _ := typed.Int64()
		return parsed
	default:
		return 0
	}
}

func fleetFloat64(value interface{}) float64 {
	switch typed := value.(type) {
	case float32:
		return float64(typed)
	case float64:
		return typed
	case int:
		return float64(typed)
	case int64:
		return float64(typed)
	case uint64:
		return float64(typed)
	case json.Number:
		parsed, _ := typed.Float64()
		return parsed
	default:
		return 0
	}
}
