package service

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/CatMsg/NovaPanel/database"
)

func TestSaveAlertSettingsRequiresTelegramAndPreservesToken(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "alerts.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}

	svc := &AlertService{}
	if err := svc.SaveAlertSettings(AlertSettings{
		Enabled:         true,
		IntervalMinutes: 5,
		CooldownMinutes: 60,
	}); err == nil {
		t.Fatal("expected enabled alerts without Telegram settings to fail")
	}

	if err := svc.SaveAlertSettings(AlertSettings{
		Enabled:         true,
		TelegramToken:   "test-token",
		TelegramChatID:  "123456",
		IntervalMinutes: 5,
		Language:        "en",
		CooldownMinutes: 60,
	}); err != nil {
		t.Fatalf("save Telegram settings: %v", err)
	}

	if err := svc.SaveAlertSettings(AlertSettings{
		Enabled:         true,
		TelegramChatID:  "654321",
		IntervalMinutes: 10,
		CooldownMinutes: 30,
	}); err != nil {
		t.Fatalf("preserve existing Telegram token: %v", err)
	}

	settings, err := svc.GetAlertSettings()
	if err != nil {
		t.Fatalf("read Telegram settings: %v", err)
	}
	if !settings.Enabled || !settings.TelegramTokenSet || settings.TelegramChatID != "654321" || settings.Language != "en" {
		t.Fatalf("unexpected Telegram settings: %#v", settings)
	}
}

func TestSaveAlertSettingsRejectsOversizedCredentialsWithoutReplacingExistingValues(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "alerts-size-limit.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}
	svc := &AlertService{}
	if err := svc.SaveAlertSettings(AlertSettings{
		Enabled: true, TelegramToken: "valid-token", TelegramChatID: "123456",
		IntervalMinutes: 5, CooldownMinutes: 60,
	}); err != nil {
		t.Fatalf("save baseline settings: %v", err)
	}

	for _, test := range []struct {
		name     string
		settings AlertSettings
	}{
		{
			name: "token",
			settings: AlertSettings{
				Enabled: true, TelegramToken: strings.Repeat("t", maxAlertTelegramTokenBytes+1), TelegramChatID: "654321",
				IntervalMinutes: 5, CooldownMinutes: 60,
			},
		},
		{
			name: "chat ID",
			settings: AlertSettings{
				Enabled: true, TelegramChatID: strings.Repeat("c", maxAlertTelegramChatIDBytes+1),
				IntervalMinutes: 5, CooldownMinutes: 60,
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := svc.SaveAlertSettings(test.settings); err == nil {
				t.Fatal("oversized credential was accepted")
			}
			storedToken, err := svc.getString("alertTelegramToken")
			if err != nil {
				t.Fatalf("read stored token: %v", err)
			}
			storedChatID, err := svc.getString("alertTelegramChatID")
			if err != nil {
				t.Fatalf("read stored chat ID: %v", err)
			}
			if storedToken != "valid-token" || storedChatID != "123456" {
				t.Fatalf("rejected update changed stored values: token=%q chatID=%q", storedToken, storedChatID)
			}
		})
	}
}

func TestPostAlertJSON(t *testing.T) {
	var payload map[string]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Fatalf("unexpected method: %s", r.Method)
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatalf("decode payload: %v", err)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	if err := postAlertJSON(server.URL, map[string]string{"title": "NovaPanel", "message": "test"}); err != nil {
		t.Fatalf("post alert: %v", err)
	}
	if payload["message"] != "test" {
		t.Fatalf("unexpected payload: %#v", payload)
	}
}

func TestPostAlertJSONRejectsFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "botSyntheticSecret was denied", http.StatusForbidden)
	}))
	defer server.Close()

	err := postAlertJSONWithClient(alertHTTPClient(), server.URL+"/botSyntheticSecret/sendMessage", map[string]string{"message": "test"})
	if err == nil {
		t.Fatal("expected HTTP failure")
	}
	if strings.Contains(err.Error(), "botSyntheticSecret") || strings.Contains(err.Error(), "denied") {
		t.Fatalf("alert error leaked URL credentials or response body: %v", err)
	}
}

func TestPostAlertJSONDoesNotFollowRedirects(t *testing.T) {
	var targetRequests atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		targetRequests.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer target.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer redirector.Close()

	err := postAlertJSONWithClient(alertHTTPClient(), redirector.URL+"/botSyntheticSecret/sendMessage", map[string]string{"message": "test"})
	if err == nil || targetRequests.Load() != 0 {
		t.Fatalf("redirect error=%v target requests=%d, want refusal without following", err, targetRequests.Load())
	}
	if strings.Contains(err.Error(), "botSyntheticSecret") {
		t.Fatalf("redirect error leaked URL credentials: %v", err)
	}
}

func TestPostAlertJSONSanitizesTransportError(t *testing.T) {
	client := &http.Client{Transport: alertRoundTripperFunc(func(request *http.Request) (*http.Response, error) {
		return nil, errors.New("dial failed")
	})}
	err := postAlertJSONWithClient(client, "https://api.telegram.org/botSyntheticSecret/sendMessage", map[string]string{"message": "test"})
	if err == nil || strings.Contains(err.Error(), "botSyntheticSecret") || strings.Contains(err.Error(), "api.telegram.org") {
		t.Fatalf("unexpected transport error: %v", err)
	}
}

type alertRoundTripperFunc func(*http.Request) (*http.Response, error)

func (f alertRoundTripperFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func TestFormatAlertProblemLabelsTrafficBudget(t *testing.T) {
	warning := formatAlertProblem(HealthCheck{ID: "traffic-budget", Status: "warning", Summary: "已使用 80%"})
	if warning != "[流量预警] 已使用 80%" {
		t.Fatalf("unexpected traffic warning: %q", warning)
	}
	critical := formatAlertProblem(HealthCheck{ID: "traffic-budget", Status: "error", Summary: "已使用 95%"})
	if critical != "[流量严重] 已使用 95%" {
		t.Fatalf("unexpected traffic critical alert: %q", critical)
	}
	generic := formatAlertProblem(HealthCheck{ID: "disk", Title: "系统磁盘", Status: "warning", Summary: "空间不足"})
	if generic != "[warning] 系统磁盘: 空间不足" {
		t.Fatalf("unexpected generic alert: %q", generic)
	}
}

func TestFormatLocalizedAlertProblemUsesSelectedLanguage(t *testing.T) {
	check := HealthCheck{ID: "disk", Title: "System disk", Status: "warning", Summary: "Used 91.2%"}
	got := formatLocalizedAlertProblem(check, "ru")
	if got != "[Требует внимания] System disk: Used 91.2%" {
		t.Fatalf("unexpected localized problem: %q", got)
	}
	chinese := HealthCheck{ID: "disk", Title: "系统磁盘", Status: "error", Summary: "磁盘空间即将耗尽"}
	if got := formatLocalizedAlertProblem(chinese, "zhHans"); got != "[异常] 系统磁盘: 磁盘空间即将耗尽" {
		t.Fatalf("unexpected Simplified Chinese problem: %q", got)
	}
}

func TestAlertProblemStateUsesStableTrafficLevel(t *testing.T) {
	diagnostics := map[string]interface{}{
		"trafficBudget": TrafficBudgetStatus{Level: "warning", UsedPercent: 82.5},
	}
	warning := HealthCheck{ID: "traffic-budget", Status: "warning", Summary: "已使用 82.5%"}
	if got := alertProblemState(warning, diagnostics); got != "traffic-budget:warning" {
		t.Fatalf("unexpected traffic warning state: %q", got)
	}
	diagnostics["trafficBudget"] = TrafficBudgetStatus{Level: "blocked", UsedPercent: 100}
	if got := alertProblemState(HealthCheck{ID: "traffic-budget", Status: "error"}, diagnostics); got != "traffic-budget:blocked" {
		t.Fatalf("unexpected traffic blocked state: %q", got)
	}
	if got := alertProblemState(HealthCheck{ID: "disk", Status: "warning"}, diagnostics); got != "disk:warning" {
		t.Fatalf("unexpected generic alert state: %q", got)
	}
}
