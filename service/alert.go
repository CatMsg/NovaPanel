package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"
)

type AlertSettings struct {
	Enabled            bool   `json:"enabled"`
	TelegramToken      string `json:"telegramToken,omitempty"`
	TelegramTokenSet   bool   `json:"telegramTokenSet"`
	TelegramChatID     string `json:"telegramChatId"`
	IntervalMinutes    int    `json:"intervalMinutes"`
	CooldownMinutes    int    `json:"cooldownMinutes"`
	Language           string `json:"language"`
	ClearTelegramToken bool   `json:"clearTelegramToken,omitempty"`
}

const (
	maxAlertTelegramTokenBytes  = 256
	maxAlertTelegramChatIDBytes = 128
)

type AlertService struct {
	SettingService
	HealthService
}

var (
	alertRunMu     sync.Mutex
	lastAlertCheck time.Time
)

func (s *AlertService) GetAlertSettings() (*AlertSettings, error) {
	values, err := s.alertSettingValues()
	if err != nil {
		return nil, err
	}
	interval, _ := strconv.Atoi(values["alertIntervalMinutes"])
	cooldown, _ := strconv.Atoi(values["alertCooldownMinutes"])
	return &AlertSettings{
		Enabled:          values["alertEnabled"] == "true",
		TelegramTokenSet: strings.TrimSpace(values["alertTelegramToken"]) != "",
		TelegramChatID:   values["alertTelegramChatID"],
		IntervalMinutes:  interval,
		CooldownMinutes:  cooldown,
		Language:         normalizeAlertLanguage(values["alertLanguage"]),
	}, nil
}

func (s *AlertService) SaveAlertSettings(input AlertSettings) error {
	input.TelegramToken = strings.TrimSpace(input.TelegramToken)
	input.TelegramChatID = strings.TrimSpace(input.TelegramChatID)
	if len(input.TelegramToken) > maxAlertTelegramTokenBytes {
		return fmt.Errorf("机器人令牌（Telegram Bot Token）不能超过 %d 字节", maxAlertTelegramTokenBytes)
	}
	if len(input.TelegramChatID) > maxAlertTelegramChatIDBytes {
		return fmt.Errorf("聊天 ID（Telegram Chat ID）不能超过 %d 字节", maxAlertTelegramChatIDBytes)
	}
	if input.IntervalMinutes < 1 || input.IntervalMinutes > 1440 {
		return fmt.Errorf("检查间隔必须在 1 到 1440 分钟之间")
	}
	if input.CooldownMinutes < 1 || input.CooldownMinutes > 10080 {
		return fmt.Errorf("冷却时间必须在 1 到 10080 分钟之间")
	}
	return retryWriteTx(func(tx *gorm.DB) error {
		storedToken, err := s.getStringTx(tx, "alertTelegramToken")
		if err != nil {
			return err
		}
		storedLanguage, err := s.getStringTx(tx, "alertLanguage")
		if err != nil {
			return err
		}
		effectiveLanguage := strings.TrimSpace(input.Language)
		if effectiveLanguage == "" {
			effectiveLanguage = storedLanguage
		}
		effectiveLanguage = normalizeAlertLanguage(effectiveLanguage)
		effectiveToken := storedToken
		if input.ClearTelegramToken {
			effectiveToken = ""
		} else if input.TelegramToken != "" {
			effectiveToken = input.TelegramToken
		}
		if input.Enabled && (strings.TrimSpace(effectiveToken) == "" || input.TelegramChatID == "") {
			return fmt.Errorf("启用告警前必须配置 Telegram Bot Token 和 Chat ID")
		}
		values := map[string]string{
			"alertEnabled":         strconv.FormatBool(input.Enabled),
			"alertTelegramChatID":  input.TelegramChatID,
			"alertIntervalMinutes": strconv.Itoa(input.IntervalMinutes),
			"alertCooldownMinutes": strconv.Itoa(input.CooldownMinutes),
			"alertLanguage":        effectiveLanguage,
		}
		if input.ClearTelegramToken {
			values["alertTelegramToken"] = ""
		} else if input.TelegramToken != "" {
			values["alertTelegramToken"] = input.TelegramToken
		}
		for key, value := range values {
			if err := s.saveSettingTx(tx, key, value); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *AlertService) TestAlert() error {
	values, err := s.alertSettingValues()
	if err != nil {
		return err
	}
	return s.sendAlert(values, localizedAlertText(values["alertLanguage"], "test"))
}

func (s *AlertService) NotifyLoginBan(remoteIP string) error {
	values, err := s.alertSettingValues()
	if err != nil || values["alertEnabled"] != "true" {
		return err
	}
	return s.sendAlert(values, localizedAlertText(values["alertLanguage"], "login", remoteIP))
}

func (s *AlertService) EvaluateAndNotify() error {
	if !alertRunMu.TryLock() {
		return nil
	}
	defer alertRunMu.Unlock()

	values, err := s.alertSettingValues()
	if err != nil || values["alertEnabled"] != "true" {
		return err
	}
	interval, _ := strconv.Atoi(values["alertIntervalMinutes"])
	if interval > 0 && !lastAlertCheck.IsZero() && time.Since(lastAlertCheck) < time.Duration(interval)*time.Minute {
		return nil
	}
	lastAlertCheck = time.Now()
	lastSent, _ := strconv.ParseInt(values["alertLastSentAt"], 10, 64)

	report := s.GetHealthReport(false)
	now := time.Now()
	if err := s.evaluateTrafficAlert(values, report, now); err != nil {
		return err
	}
	localizedReport := LocalizeHealthReport(report, values["alertLanguage"])
	problems := make([]string, 0)
	problemStates := make([]string, 0)
	for _, check := range localizedReport.Checks {
		if check.ID == "traffic-budget" {
			continue
		}
		if check.Status == "error" || check.Status == "warning" {
			problems = append(problems, formatLocalizedAlertProblem(check, values["alertLanguage"]))
			problemStates = append(problemStates, alertProblemState(check, report.Diagnostics))
		}
	}
	lastFingerprint := strings.TrimSpace(values["alertLastFingerprint"])
	if len(problems) == 0 {
		if lastFingerprint == "" {
			return nil
		}
		if err := s.sendAlert(values, localizedAlertText(values["alertLanguage"], "recovery")); err != nil {
			return err
		}
		return s.persistAlertState("", now)
	}
	fingerprintBytes := sha256.Sum256([]byte(strings.Join(problemStates, "\n")))
	fingerprint := hex.EncodeToString(fingerprintBytes[:])
	cooldown, _ := strconv.Atoi(values["alertCooldownMinutes"])
	if fingerprint == lastFingerprint && cooldown > 0 && now.Sub(time.Unix(lastSent, 0)) < time.Duration(cooldown)*time.Minute {
		return nil
	}
	message := localizedAlertText(values["alertLanguage"], "health", strings.Join(problems, "\n"))
	if err := s.sendAlert(values, message); err != nil {
		return err
	}
	return s.persistAlertState(fingerprint, now)
}

func formatAlertProblem(check HealthCheck) string {
	if check.ID == "traffic-budget" {
		label := "流量预警"
		if check.Status == "error" {
			label = "流量严重"
		}
		return fmt.Sprintf("[%s] %s", label, check.Summary)
	}
	return fmt.Sprintf("[%s] %s: %s", check.Status, check.Title, check.Summary)
}

func formatLocalizedAlertProblem(check HealthCheck, language string) string {
	if normalizeAlertLanguage(language) == "zhHans" {
		label := map[string]string{"warning": "预警", "error": "异常"}[check.Status]
		if label == "" {
			label = check.Status
		}
		return fmt.Sprintf("[%s] %s: %s", label, check.Title, check.Summary)
	}
	label := healthPhrase(language, check.Status)
	if label == "" {
		label = check.Status
	}
	return fmt.Sprintf("[%s] %s: %s", label, check.Title, check.Summary)
}

func alertProblemState(check HealthCheck, diagnostics map[string]interface{}) string {
	if check.ID == "traffic-budget" {
		if status, ok := diagnostics["trafficBudget"].(TrafficBudgetStatus); ok && strings.TrimSpace(status.Level) != "" {
			return check.ID + ":" + status.Level
		}
	}
	return check.ID + ":" + check.Status
}

func (s *AlertService) persistAlertState(fingerprint string, sentAt time.Time) error {
	return retryWriteTx(func(tx *gorm.DB) error {
		if err := s.saveSettingTx(tx, "alertLastFingerprint", fingerprint); err != nil {
			return err
		}
		return s.saveSettingTx(tx, "alertLastSentAt", strconv.FormatInt(sentAt.Unix(), 10))
	})
}

func (s *AlertService) alertSettingValues() (map[string]string, error) {
	keys := []string{"alertEnabled", "alertTelegramToken", "alertTelegramChatID", "alertIntervalMinutes", "alertCooldownMinutes", "alertLanguage", "alertLastFingerprint", "alertLastSentAt", "alertTrafficLastLevel", "alertTrafficLastSentAt"}
	values := make(map[string]string, len(keys))
	for _, key := range keys {
		value, err := s.getString(key)
		if err != nil {
			return nil, err
		}
		values[key] = value
	}
	return values, nil
}

func (s *AlertService) sendAlert(values map[string]string, message string) error {
	token := strings.TrimSpace(values["alertTelegramToken"])
	chatID := strings.TrimSpace(values["alertTelegramChatID"])
	if token == "" || chatID == "" {
		return fmt.Errorf("未配置 Telegram Bot Token 或 Chat ID")
	}
	endpoint := "https://api.telegram.org/bot" + url.PathEscape(token) + "/sendMessage"
	if err := postAlertJSON(endpoint, map[string]string{"chat_id": chatID, "text": message}); err != nil {
		return fmt.Errorf("telegram: %w", err)
	}
	return nil
}

func postAlertJSON(endpoint string, payload interface{}) error {
	return postAlertJSONWithClient(alertHTTPClient(), endpoint, payload)
}

func alertHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func postAlertJSONWithClient(client *http.Client, endpoint string, payload interface{}) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return errors.New("cannot encode alert request")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return errors.New("invalid alert request")
	}
	req.Header.Set("Content-Type", "application/json")
	if client == nil {
		client = alertHTTPClient()
	}
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("alert transport failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("alert service returned HTTP %d", resp.StatusCode)
	}
	return nil
}
