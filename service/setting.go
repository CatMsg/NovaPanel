package service

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/CatMsg/NovaPanel/config"
	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/database/model"
	"github.com/CatMsg/NovaPanel/util/common"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var defaultConfig = `{
  "log": {
    "level": "info"
  },
  "http_clients": [
    {
      "tag": "novapanel-default"
    }
  ],
  "dns": {
    "servers": [],
    "rules": []
  },
  "route": {
    "default_http_client": "novapanel-default",
    "rules": [
		  {
        "action": "sniff"
      },
      {
        "protocol": [
          "dns"
        ],
        "action": "hijack-dns"
      }
    ]
  },
  "experimental": {}
}`

var defaultValueMap = map[string]string{
	"maintenanceMode":              "false",
	"remoteBackupConfig":           "",
	"remoteBackupOwner":            "",
	"remoteBackupState":            "",
	"webListen":                    "",
	"webDomain":                    "",
	"webPort":                      "2095",
	"secret":                       common.Random(32),
	"webCertFile":                  "",
	"webKeyFile":                   "",
	"webPath":                      "/app/",
	"webURI":                       "",
	"sessionMaxAge":                "0",
	"loginTrustedProxies":          "",
	"loginBanAllowlist":            "",
	"timeLocation":                 "Asia/Shanghai",
	"trafficBudgetEnabled":         "false",
	"trafficBudgetLimitBytes":      "0",
	"trafficBudgetReserveBytes":    "0",
	"trafficBudgetOffsetBytes":     "0",
	"trafficBudgetAccountingMode":  "tx",
	"trafficBudgetInterface":       "auto",
	"trafficBudgetCycleDay":        "1",
	"trafficBudgetCycleHour":       "0",
	"trafficBudgetWarningPercent":  "80",
	"trafficBudgetCriticalPercent": "90",
	"trafficBudgetPeriodStart":     "0",
	"trafficBudgetAccumulatedRx":   "0",
	"trafficBudgetAccumulatedTx":   "0",
	"trafficBudgetLastRx":          "0",
	"trafficBudgetLastTx":          "0",
	"trafficBudgetLastInterface":   "",
	"subListen":                    "",
	"subPort":                      "2096",
	"subPath":                      "/sub/",
	"subDomain":                    "",
	"subCertFile":                  "",
	"subKeyFile":                   "",
	"subUpdates":                   "12",
	"subEncode":                    "true",
	"subShowInfo":                  "true",
	"subURI":                       "",
	"subMode":                      "slave",
	"subMasterSources":             "",
	"outboundFailover":             "[]",
	"alertEnabled":                 "false",
	"alertTelegramToken":           "",
	"alertTelegramChatID":          "",
	"alertIntervalMinutes":         "5",
	"alertCooldownMinutes":         "60",
	"alertLanguage":                "zhHans",
	"alertLastFingerprint":         "",
	"alertLastSentAt":              "0",
	"alertTrafficLastLevel":        "",
	"alertTrafficLastSentAt":       "0",
	"subJsonExt":                   "",
	"subClashExt":                  "",
	"config":                       defaultConfig,
	"version":                      config.GetVersion(),
}

type SettingService struct {
}

type settingPortChange struct {
	oldWebPort     int
	oldSubPort     int
	newWebPort     int
	newSubPort     int
	webPortChanged bool
	subPortChanged bool
}

func (s *SettingService) GetAllSetting() (*map[string]string, error) {
	db := database.GetDB()
	if err := s.ensureDefaultSettings(db); err != nil {
		return nil, err
	}
	settings := make([]*model.Setting, 0)
	err := db.Model(model.Setting{}).Where("key NOT LIKE ?", database.SessionRevocationPrefix+"%").Find(&settings).Error
	if err != nil {
		return nil, err
	}
	allSetting := map[string]string{}

	for _, setting := range settings {
		allSetting[setting.Key] = setting.Value
	}

	s.fillSubCertFiles(allSetting)

	// Due to security principles
	delete(allSetting, "secret")
	delete(allSetting, authSessionEpochKey)
	delete(allSetting, "config")
	delete(allSetting, "version")
	for key := range allSetting {
		if strings.HasPrefix(key, "remoteBackup") || strings.HasPrefix(key, database.SessionRevocationPrefix) {
			delete(allSetting, key)
		}
	}
	delete(allSetting, "alertTelegramToken")
	delete(allSetting, "alertWebhookURL")
	delete(allSetting, "alertLastFingerprint")
	delete(allSetting, "alertLastSentAt")
	delete(allSetting, "alertTrafficLastLevel")
	delete(allSetting, "alertTrafficLastSentAt")
	delete(allSetting, "outboundFailover")
	delete(allSetting, fleetSettingKey)
	delete(allSetting, "fleetTemplates") // Retired snapshots may contain credentials.
	delete(allSetting, fleetLastKnownSettingKey)
	for key := range allSetting {
		if isTrafficBudgetRuntimeStateSetting(key) {
			delete(allSetting, key)
		}
	}

	return &allSetting, nil
}

func (s *SettingService) ensureDefaultSettings(db *gorm.DB) error {
	return database.RetryOnLocked(3, 50*time.Millisecond, func() error {
		return db.Transaction(ensureDefaultSettingsTx)
	})
}

func ensureDefaultSettingsTx(tx *gorm.DB) error {
	var count int64
	visibleSettings := tx.Model(&model.Setting{}).Where("key <> ? AND key NOT LIKE ?", database.AuthSessionEpochSettingKey, database.SessionRevocationPrefix+"%")
	if err := visibleSettings.Count(&count).Error; err != nil {
		return err
	}
	if count == 0 {
		keys := make([]string, 0, len(defaultValueMap))
		for key := range defaultValueMap {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		settings := make([]model.Setting, 0, len(keys))
		for _, key := range keys {
			settings = append(settings, model.Setting{Key: key, Value: defaultValueMap[key]})
		}
		return tx.Create(&settings).Error
	}

	var keys []string
	if err := visibleSettings.Pluck("key", &keys).Error; err != nil {
		return err
	}
	present := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		present[key] = struct{}{}
	}
	missing := make([]string, 0)
	for key := range defaultValueMap {
		if _, ok := present[key]; !ok {
			missing = append(missing, key)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf("settings are incomplete; missing keys: %s", strings.Join(missing, ", "))
	}
	return nil
}

func (s *SettingService) fillSubCertFiles(allSetting map[string]string) {
	if allSetting == nil {
		return
	}
	if strings.TrimSpace(allSetting["subMode"]) != "master" {
		return
	}
	currentCert := strings.TrimSpace(allSetting["subCertFile"])
	currentKey := strings.TrimSpace(allSetting["subKeyFile"])
	domain := strings.TrimSpace(allSetting["subDomain"])
	if domain == "" {
		return
	}
	currentMatches := func(domain string) bool {
		domain = strings.TrimSpace(domain)
		if domain == "" || currentCert == "" || currentKey == "" {
			return false
		}
		if err := fileMustExist(currentCert); err != nil {
			return false
		}
		if err := fileMustExist(currentKey); err != nil {
			return false
		}
		return certificateMatchesDomain(currentCert, domain)
	}

	if currentMatches(domain) {
		return
	}

	certFile, keyFile, ok := resolveAcmeCertFiles(domain)
	if !ok {
		return
	}

	allSetting["subCertFile"] = certFile
	allSetting["subKeyFile"] = keyFile
}

func (s *SettingService) ResetSettings() error {
	return retryWrite(func(db *gorm.DB) error {
		return db.Where("key <> ? AND key NOT LIKE ?", database.AuthSessionEpochSettingKey, database.SessionRevocationPrefix+"%").Delete(model.Setting{}).Error
	})
}

var panelRestartSettingKeys = []string{
	"webListen", "webPort", "webPath", "webDomain", "webCertFile", "webKeyFile",
	"subListen", "subPort", "subPath", "subDomain", "subCertFile", "subKeyFile",
	"timeLocation",
}

// GetPanelRestartSettings reads the persisted settings needed to restart the
// panel listeners and scheduled jobs without applying UI-only defaults.
func (s *SettingService) GetPanelRestartSettings() (map[string]string, error) {
	db := database.GetDB()
	if db == nil {
		return nil, errors.New("database is not initialized")
	}
	if err := s.ensureDefaultSettings(db); err != nil {
		return nil, err
	}
	var rows []model.Setting
	if err := db.Model(&model.Setting{}).Where("key IN ?", panelRestartSettingKeys).Find(&rows).Error; err != nil {
		return nil, err
	}
	settings := make(map[string]string, len(rows))
	for _, row := range rows {
		settings[row.Key] = row.Value
	}
	return settings, nil
}

// RestorePanelRestartSettingsIfUnchanged compensates a failed process restart
// without overwriting newer edits to the same listener settings.
func (s *SettingService) RestorePanelRestartSettingsIfUnchanged(expected, previous map[string]string) error {
	changed := false
	err := retryWriteTx(func(tx *gorm.DB) error {
		for _, key := range panelRestartSettingKeys {
			oldValue, hasOldValue := previous[key]
			expectedValue, hasExpectedValue := expected[key]
			if !hasOldValue || !hasExpectedValue || oldValue == expectedValue {
				continue
			}
			currentValue, err := s.getStringTx(tx, key)
			if err != nil {
				return err
			}
			if currentValue != expectedValue {
				continue
			}
			if err := s.saveSettingTx(tx, key, oldValue); err != nil {
				return err
			}
			changed = true
		}
		return nil
	})
	if err == nil && changed {
		markDataUpdated()
	}
	return err
}

func (s *SettingService) getSetting(key string) (*model.Setting, error) {
	db := database.GetDB()
	setting := &model.Setting{}
	err := db.Model(model.Setting{}).Where("key = ?", key).First(setting).Error
	if err != nil {
		return nil, err
	}
	return setting, nil
}

func (s *SettingService) getString(key string) (string, error) {
	if err := s.ensureDefaultSettings(database.GetDB()); err != nil {
		return "", err
	}
	setting, err := s.getSetting(key)
	if err != nil {
		return "", err
	}
	return setting.Value, nil
}

func (s *SettingService) getStringTx(tx *gorm.DB, key string) (string, error) {
	if err := ensureDefaultSettingsTx(tx); err != nil {
		return "", err
	}
	setting := &model.Setting{}
	err := tx.Model(model.Setting{}).Where("key = ?", key).First(setting).Error
	if err != nil {
		return "", err
	}
	return setting.Value, nil
}

func (s *SettingService) saveSetting(key string, value string) error {
	return retryWriteTx(func(tx *gorm.DB) error {
		return s.saveSettingTx(tx, key, value)
	})
}

func (s *SettingService) setString(key string, value string) error {
	return s.saveSetting(key, value)
}

func (s *SettingService) saveSettingTx(tx *gorm.DB, key string, value string) error {
	return tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "key"}},
		DoUpdates: clause.AssignmentColumns([]string{"value"}),
	}).Create(&model.Setting{
		Key:   key,
		Value: value,
	}).Error
}

func (s *SettingService) getBool(key string) (bool, error) {
	str, err := s.getString(key)
	if err != nil {
		return false, err
	}
	return strconv.ParseBool(str)
}

// func (s *SettingService) setBool(key string, value bool) error {
// 	return s.setString(key, strconv.FormatBool(value))
// }

func (s *SettingService) getInt(key string) (int, error) {
	str, err := s.getString(key)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(str)
}

func (s *SettingService) setInt(key string, value int) error {
	return s.setString(key, strconv.Itoa(value))
}
func (s *SettingService) GetListen() (string, error) {
	listen, err := s.getString("webListen")
	if err != nil {
		return "", err
	}
	return effectivePanelListenAddress(listen), nil
}

func effectivePanelListenAddress(listen string) string {
	if config.IsDevelopmentMode() {
		return "127.0.0.1"
	}
	return listen
}

func (s *SettingService) GetWebDomain() (string, error) {
	return s.getString("webDomain")
}

func (s *SettingService) SetWebDomain(domain string) error {
	return s.setString("webDomain", strings.TrimSpace(domain))
}

func (s *SettingService) GetPort() (int, error) {
	return s.getInt("webPort")
}

func (s *SettingService) SetPort(port int) error {
	return s.setInt("webPort", port)
}

func (s *SettingService) GetCertFile() (string, error) {
	return s.getString("webCertFile")
}

func (s *SettingService) SetCertFile(certFile string) error {
	if certFile != "" {
		if err := s.fileExists(certFile); err != nil {
			return common.NewError(" -> ", certFile, " is not exists")
		}
	}
	return s.setString("webCertFile", certFile)
}

func (s *SettingService) GetKeyFile() (string, error) {
	return s.getString("webKeyFile")
}

func (s *SettingService) SetKeyFile(keyFile string) error {
	if keyFile != "" {
		if err := s.fileExists(keyFile); err != nil {
			return common.NewError(" -> ", keyFile, " is not exists")
		}
	}
	return s.setString("webKeyFile", keyFile)
}

func (s *SettingService) GetWebPath() (string, error) {
	webPath, err := s.getString("webPath")
	if err != nil {
		return "", err
	}
	webPath = normalizeRoutePathPrefix(webPath)
	if err := validateRoutePathPrefix(webPath); err != nil {
		return "", fmt.Errorf("invalid webPath: %w", err)
	}
	return webPath, nil
}

func (s *SettingService) SetWebPath(webPath string) error {
	webPath = normalizeRoutePathPrefix(webPath)
	if err := validateRoutePathPrefix(webPath); err != nil {
		return fmt.Errorf("invalid webPath: %w", err)
	}
	return s.setString("webPath", webPath)
}

func (s *SettingService) GetSecret() ([]byte, error) {
	secret, err := s.getString("secret")
	return []byte(secret), err
}

func (s *SettingService) GetSessionMaxAge() (int, error) {
	return s.getInt("sessionMaxAge")
}

func (s *SettingService) GetTimeLocation() (*time.Location, error) {
	l, err := s.getString("timeLocation")
	if err != nil {
		return nil, err
	}
	location, err := time.LoadLocation(l)
	if err != nil {
		return nil, fmt.Errorf("invalid time location %q: %w", l, err)
	}
	return location, nil
}

func (s *SettingService) getTimeLocationTx(tx *gorm.DB) (*time.Location, error) {
	l, err := s.getStringTx(tx, "timeLocation")
	if err != nil {
		return nil, err
	}
	location, err := time.LoadLocation(l)
	if err != nil {
		return nil, fmt.Errorf("invalid time location %q: %w", l, err)
	}
	return location, nil
}

func (s *SettingService) GetSubListen() (string, error) {
	listen, err := s.getString("subListen")
	if err != nil {
		return "", err
	}
	return effectivePanelListenAddress(listen), nil
}

func (s *SettingService) GetSubPort() (int, error) {
	return s.getInt("subPort")
}

func (s *SettingService) SetSubPort(subPort int) error {
	return s.setInt("subPort", subPort)
}

func (s *SettingService) GetSubPath() (string, error) {
	subPath, err := s.getString("subPath")
	if err != nil {
		return "", err
	}
	subPath = normalizeRoutePathPrefix(subPath)
	if err := validateRoutePathPrefix(subPath); err != nil {
		return "", fmt.Errorf("invalid subPath: %w", err)
	}
	return subPath, nil
}

func (s *SettingService) SetSubPath(subPath string) error {
	subPath = normalizeRoutePathPrefix(subPath)
	if err := validateRoutePathPrefix(subPath); err != nil {
		return fmt.Errorf("invalid subPath: %w", err)
	}
	return s.setString("subPath", subPath)
}

func (s *SettingService) GetSubDomain() (string, error) {
	return s.getString("subDomain")
}

func (s *SettingService) SetSubDomain(domain string) error {
	return s.setString("subDomain", strings.TrimSpace(domain))
}

func (s *SettingService) GetSubCertFile() (string, error) {
	return s.getString("subCertFile")
}

func (s *SettingService) SetSubCertFile(certFile string) error {
	if certFile != "" {
		if err := s.fileExists(certFile); err != nil {
			return common.NewError(" -> ", certFile, " is not exists")
		}
	}
	return s.setString("subCertFile", certFile)
}

func (s *SettingService) GetSubKeyFile() (string, error) {
	return s.getString("subKeyFile")
}

func (s *SettingService) SetSubKeyFile(keyFile string) error {
	if keyFile != "" {
		if err := s.fileExists(keyFile); err != nil {
			return common.NewError(" -> ", keyFile, " is not exists")
		}
	}
	return s.setString("subKeyFile", keyFile)
}

func (s *SettingService) GetSubUpdates() (int, error) {
	return s.getInt("subUpdates")
}

func (s *SettingService) GetSubEncode() (bool, error) {
	return s.getBool("subEncode")
}

func (s *SettingService) GetSubShowInfo() (bool, error) {
	return s.getBool("subShowInfo")
}

func (s *SettingService) GetSubURI() (string, error) {
	return s.getString("subURI")
}

func (s *SettingService) GetSubMode() (string, error) {
	return s.getMode("subMode")
}

func (s *SettingService) getMode(key string) (string, error) {
	mode, err := s.getString(key)
	if err != nil {
		return "", err
	}
	switch mode {
	case "master", "slave":
		return mode, nil
	default:
		return "", fmt.Errorf("invalid %s %q; expected master or slave", key, mode)
	}
}

func (s *SettingService) GetSubMasterSources() ([]string, error) {
	rawSources, err := s.getString("subMasterSources")
	if err != nil {
		return nil, err
	}
	return parseSettingSources(rawSources), nil
}

func parseSettingSources(rawSources string) []string {
	rawSources = strings.ReplaceAll(rawSources, "\r\n", "\n")
	rawSources = strings.ReplaceAll(rawSources, "\r", "\n")

	sources := make([]string, 0)
	for _, line := range strings.Split(rawSources, "\n") {
		source := strings.TrimSpace(line)
		if source == "" || strings.HasPrefix(source, "#") {
			continue
		}
		sources = append(sources, source)
	}
	return sources
}

// AggregateSourceFingerprint identifies the ordered, normalized source list
// without exposing source URLs or their credentials.
func AggregateSourceFingerprint(sources []string) string {
	sum := sha256.Sum256([]byte(strings.Join(sources, "\n")))
	return fmt.Sprintf("%x", sum[:])
}

func AggregateSourceFingerprintFromSetting(raw string) string {
	return AggregateSourceFingerprint(parseSettingSources(raw))
}

func (s *SettingService) GetFinalSubURI(host string) (string, error) {
	allSetting, err := s.GetAllSetting()
	if err != nil {
		return "", err
	}
	subPath := normalizeRoutePathPrefix((*allSetting)["subPath"])
	if err := validateRoutePathPrefix(subPath); err != nil {
		return "", fmt.Errorf("invalid subPath: %w", err)
	}
	SubURI := (*allSetting)["subURI"]
	if SubURI != "" {
		return SubURI, nil
	}
	protocol := "http"
	if (*allSetting)["subKeyFile"] != "" && (*allSetting)["subCertFile"] != "" {
		protocol = "https"
	}
	if (*allSetting)["subDomain"] != "" {
		host = (*allSetting)["subDomain"]
	}
	port := ":" + (*allSetting)["subPort"]
	if (port == "80" && protocol == "http") || (port == "443" && protocol == "https") {
		port = ""
	}
	return protocol + "://" + host + port + subPath, nil
}

func (s *SettingService) GetConfig() (string, error) {
	config, err := s.getString("config")
	if err != nil {
		return "", err
	}
	normalized, err := ValidateSingBoxConfig([]byte(config))
	if err != nil {
		return "", err
	}
	return string(normalized), nil
}

func (s *SettingService) SetConfig(config string) error {
	normalized, err := ValidateSingBoxConfig([]byte(config))
	if err != nil {
		return err
	}
	return s.setString("config", string(normalized))
}

func (s *SettingService) SaveConfig(tx *gorm.DB, config json.RawMessage) error {
	configs, err := ValidateSingBoxConfig(config)
	if err != nil {
		return err
	}
	current, err := s.getStringTx(tx, "config")
	if err != nil {
		return err
	}
	if equalTrimmedString(current, string(configs)) {
		return ErrNoChanges
	}
	return s.saveSettingTx(tx, "config", string(configs))
}

func (s *SettingService) preparePortChange(tx *gorm.DB, settings map[string]string) (settingPortChange, error) {
	change := settingPortChange{}

	oldWebPortRaw, err := s.getStringTx(tx, "webPort")
	if err != nil {
		return change, err
	}
	oldWebPort, err := strconv.Atoi(oldWebPortRaw)
	if err != nil {
		return change, err
	}
	oldSubPortRaw, err := s.getStringTx(tx, "subPort")
	if err != nil {
		return change, err
	}
	oldSubPort, err := strconv.Atoi(oldSubPortRaw)
	if err != nil {
		return change, err
	}

	change.oldWebPort = oldWebPort
	change.oldSubPort = oldSubPort
	change.newWebPort = oldWebPort
	change.newSubPort = oldSubPort

	if rawWebPort, ok := settings["webPort"]; ok && rawWebPort != "" {
		change.newWebPort, err = strconv.Atoi(rawWebPort)
		if err != nil {
			return change, err
		}
		change.webPortChanged = change.newWebPort != change.oldWebPort
	}
	if rawSubPort, ok := settings["subPort"]; ok && rawSubPort != "" {
		change.newSubPort, err = strconv.Atoi(rawSubPort)
		if err != nil {
			return change, err
		}
		change.subPortChanged = change.newSubPort != change.oldSubPort
	}
	if change.webPortChanged || change.subPortChanged {
		if err := ValidateManagedPanelPortsWithConflicts(tx, change.newWebPort, change.newSubPort); err != nil {
			return change, err
		}
	}

	return change, nil
}

func (s *SettingService) normalizeSettingValue(key, value string) string {
	switch key {
	case "webPath", "subPath":
		value = normalizeRoutePathPrefix(value)
	case "timeLocation":
		value = strings.TrimSpace(value)
	case "loginTrustedProxies", "loginBanAllowlist":
		normalized, err := normalizeNetworkList(value)
		if err == nil {
			value = normalized
		}
	}
	return value
}

func (s *SettingService) validateSettingValue(key, value string) error {
	if key == "timeLocation" {
		value = strings.TrimSpace(value)
		if value == "" {
			return errors.New("timeLocation cannot be empty")
		}
		if _, err := time.LoadLocation(value); err != nil {
			return fmt.Errorf("invalid timeLocation %q: %w", value, err)
		}
	}
	if value == "" {
		return nil
	}
	switch key {
	case "webPath", "subPath":
		if err := validateRoutePathPrefix(value); err != nil {
			return fmt.Errorf("invalid %s: %w", key, err)
		}
		return nil
	case "sessionMaxAge":
		minutes, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("invalid sessionMaxAge: %w", err)
		}
		if minutes < 0 || minutes > int(^uint(0)>>1)/60 {
			return errors.New("sessionMaxAge must be non-negative and fit in cookie seconds")
		}
	case "webCertFile", "webKeyFile", "subCertFile", "subKeyFile":
		if err := s.fileExists(value); err != nil {
			return common.NewError(" -> ", value, " is not exists")
		}
	case "loginTrustedProxies", "loginBanAllowlist":
		if _, err := normalizeNetworkList(value); err != nil {
			return err
		}
	}
	return nil
}

func normalizeRoutePathPrefix(path string) string {
	return config.NormalizeRoutePathPrefix(path)
}

func validateRoutePathPrefix(path string) error {
	return config.ValidateRoutePathPrefix(path)
}

func (s *SettingService) buildSavePostCommit(change settingPortChange, changedSettings map[string]string) func() error {
	portsChanged := change.webPortChanged || change.subPortChanged
	needsRestart := requiresSubServerRestart(changedSettings)
	_, allowlistChanged := changedSettings["loginBanAllowlist"]
	needsLoginGuardSync := change.webPortChanged || allowlistChanged
	needsTrafficBudgetSync := hasTrafficBudgetSettingChange(changedSettings)
	if !portsChanged && !needsRestart && !needsLoginGuardSync && !needsTrafficBudgetSync {
		return nil
	}
	return func() error {
		if portsChanged {
			if err := s.SyncManagedPanelPortForwarding(change.oldWebPort, change.newWebPort, change.oldSubPort, change.newSubPort); err != nil {
				return err
			}
		}
		if needsLoginGuardSync {
			if err := (&LoginGuardService{}).SyncLoginProtection(); err != nil {
				return err
			}
		}
		if needsTrafficBudgetSync {
			if err := GetTrafficBudgetService().Reconcile(); err != nil {
				return err
			}
		}
		if !needsRestart {
			return nil
		}
		if err := restartSubServer(); err != nil {
			if portsChanged {
				rollbackErr := s.SyncManagedPanelPortForwarding(change.newWebPort, change.oldWebPort, change.newSubPort, change.oldSubPort)
				return errors.Join(err, rollbackErr)
			}
			return err
		}
		return nil
	}
}

func hasTrafficBudgetSettingChange(changedSettings map[string]string) bool {
	for key := range changedSettings {
		if strings.HasPrefix(key, "trafficBudget") || key == "timeLocation" {
			return true
		}
	}
	return false
}

func requiresSubServerRestart(changedSettings map[string]string) bool {
	if len(changedSettings) == 0 {
		return false
	}
	for _, key := range []string{
		"subListen",
		"subPort",
		"subPath",
		"subDomain",
		"subCertFile",
		"subKeyFile",
	} {
		if _, ok := changedSettings[key]; ok {
			return true
		}
	}
	return false
}

func (s *SettingService) Save(tx *gorm.DB, data json.RawMessage) (func() error, error) {
	var settings map[string]string
	if err := json.Unmarshal(data, &settings); err != nil {
		return nil, err
	}
	s.fillSubCertFiles(settings)
	changedSettings, portChange, err := s.persistSettingsTx(tx, settings)
	if err != nil {
		return nil, err
	}
	return s.buildSavePostCommit(portChange, changedSettings), nil
}

// SaveValuesAtomic persists a partial settings update in one database transaction.
// The caller remains responsible for any runtime side effects after commit.
func (s *SettingService) SaveValuesAtomic(settings map[string]string) error {
	if len(settings) == 0 {
		return nil
	}
	return retryWriteTx(func(tx *gorm.DB) error {
		_, _, err := s.persistSettingsTx(tx, settings)
		if errors.Is(err, ErrNoChanges) {
			return nil
		}
		return err
	})
}

func (s *SettingService) persistSettingsTx(tx *gorm.DB, settings map[string]string) (map[string]string, settingPortChange, error) {
	var zeroChange settingPortChange
	changedSettings := make(map[string]string, len(settings))
	for key, value := range settings {
		// Meter samples are owned by TrafficBudgetService. Ignore these fields
		// so a stale settings page from an older build cannot replay its copy.
		if isTrafficBudgetRuntimeStateSetting(key) {
			continue
		}
		if key == database.AuthSessionEpochSettingKey || strings.HasPrefix(key, database.SessionRevocationPrefix) {
			return nil, zeroChange, errors.New("internal session security settings cannot be modified")
		}
		if strings.HasPrefix(key, "remoteBackup") {
			return nil, zeroChange, errors.New("use the dedicated remote backup settings API")
		}
		if key == "maintenanceMode" {
			current, err := s.getStringTx(tx, key)
			if err != nil {
				return nil, zeroChange, err
			}
			if current != value {
				return nil, zeroChange, errors.New("use the maintenance lifecycle API")
			}
			continue
		}
		value = s.normalizeSettingValue(key, value)
		if err := s.validateSettingValue(key, value); err != nil {
			return nil, zeroChange, err
		}

		current, err := s.getStringTx(tx, key)
		if err != nil {
			return nil, zeroChange, err
		}
		if current == value {
			continue
		}
		changedSettings[key] = value
	}

	if len(changedSettings) == 0 {
		return nil, zeroChange, ErrNoChanges
	}

	portChange, err := s.preparePortChange(tx, changedSettings)
	if err != nil {
		return nil, zeroChange, err
	}

	for key, value := range changedSettings {
		if err := s.saveSettingTx(tx, key, value); err != nil {
			return nil, zeroChange, err
		}
	}
	if timeLocation, ok := changedSettings["timeLocation"]; ok {
		location, err := time.LoadLocation(timeLocation)
		if err != nil {
			return nil, zeroChange, fmt.Errorf("load new panel time location: %w", err)
		}
		if err := rescheduleMonthlyClientResetsTx(tx, location, time.Now().Unix()); err != nil {
			return nil, zeroChange, fmt.Errorf("reschedule monthly client resets: %w", err)
		}
	}
	if hasTrafficBudgetSettingChange(changedSettings) {
		if err := validateTrafficBudgetSettingsTx(tx); err != nil {
			return nil, zeroChange, err
		}
	}
	if err := validateChangedPanelTLSKeyPairsTx(tx, changedSettings); err != nil {
		return nil, zeroChange, err
	}

	return changedSettings, portChange, nil
}

func rescheduleMonthlyClientResetsTx(tx *gorm.DB, location *time.Location, now int64) error {
	if tx == nil || location == nil {
		return errors.New("database transaction and time location are required")
	}
	nextReset := nextClientMonthlyReset(now, location)
	return tx.Model(&model.Client{}).
		Where("auto_reset = ? AND delay_start = ?", true, false).
		Update("next_reset", nextReset).Error
}

func validateChangedPanelTLSKeyPairsTx(tx *gorm.DB, changedSettings map[string]string) error {
	for _, pair := range []struct {
		name       string
		certKey    string
		privateKey string
	}{
		{name: "panel", certKey: "webCertFile", privateKey: "webKeyFile"},
		{name: "subscription", certKey: "subCertFile", privateKey: "subKeyFile"},
	} {
		_, certChanged := changedSettings[pair.certKey]
		_, keyChanged := changedSettings[pair.privateKey]
		if !certChanged && !keyChanged {
			continue
		}
		certPath, err := (&SettingService{}).getStringTx(tx, pair.certKey)
		if err != nil {
			return err
		}
		keyPath, err := (&SettingService{}).getStringTx(tx, pair.privateKey)
		if err != nil {
			return err
		}
		if certPath == "" && keyPath == "" {
			continue
		}
		if certPath == "" || keyPath == "" {
			return fmt.Errorf("%s HTTPS requires both a certificate and private key", pair.name)
		}
		if _, err := LoadTLSKeyPair(certPath, keyPath); err != nil {
			return fmt.Errorf("%s HTTPS certificate and private key are invalid: %w", pair.name, err)
		}
	}
	return nil
}

func (s *SettingService) GetSubJsonExt() (string, error) {
	return s.getString("subJsonExt")
}

func (s *SettingService) GetSubClashExt() (string, error) {
	return s.getString("subClashExt")
}

func (s *SettingService) fileExists(path string) error {
	_, err := readTLSMaterial(path)
	return err
}

func resolveAcmeCertFiles(domain string) (string, string, bool) {
	homeDir, err := os.UserHomeDir()
	if err != nil || homeDir == "" {
		return "", "", false
	}
	return resolveAcmeCertFilesFromHome(homeDir, domain)
}

func resolveAcmeCertFilesFromHome(homeDir, domain string) (string, string, bool) {
	domain = strings.TrimSpace(domain)
	if domain == "" {
		return "", "", false
	}

	candidates := []string{
		filepath.Join(homeDir, ".acme.sh", domain+"_ecc"),
		filepath.Join(homeDir, ".acme.sh", domain),
	}

	for _, certDir := range candidates {
		certFile := filepath.Join(certDir, "fullchain.cer")
		keyFile := filepath.Join(certDir, domain+".key")
		if err := fileMustExist(certFile); err != nil {
			continue
		}
		if err := fileMustExist(keyFile); err != nil {
			continue
		}
		if !certificateMatchesDomain(certFile, domain) {
			continue
		}
		return certFile, keyFile, true
	}

	return "", "", false
}

func certificateMatchesDomain(certFile string, domain string) bool {
	domain = strings.TrimSpace(domain)
	if domain == "" {
		return false
	}

	data, err := readTLSMaterial(certFile)
	if err != nil {
		return false
	}

	for len(data) > 0 {
		var block *pem.Block
		block, data = pem.Decode(data)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			continue
		}
		if err := cert.VerifyHostname(domain); err == nil {
			return true
		}
	}
	return false
}

func fileMustExist(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.IsDir() || info.Size() <= 0 {
		return common.NewErrorf("%s is invalid", path)
	}
	return nil
}
