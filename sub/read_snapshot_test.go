package sub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/database/model"
	"github.com/CatMsg/NovaPanel/internal/testutil"
	"github.com/CatMsg/NovaPanel/service"
)

func TestUserSubscriptionWaitsForFailedSaveCompensation(t *testing.T) {
	hostCommands := testutil.NewManagedPortSandbox(t)
	if err := database.InitDB(filepath.Join(t.TempDir(), "subscription-save-snapshot.db")); err != nil {
		t.Fatalf("initialize temporary database: %v", err)
	}
	db := database.GetDB()
	if sqlDB, err := db.DB(); err == nil {
		t.Cleanup(func() { _ = sqlDB.Close() })
	}
	seedSubscriptionTestSettings(t,
		model.Setting{Key: "subEncode", Value: "false"},
		model.Setting{Key: "subShowInfo", Value: "false"},
		model.Setting{Key: "subUpdates", Value: "24"},
		model.Setting{Key: "subJsonExt", Value: "{}"},
		model.Setting{Key: "subClashExt", Value: ""},
	)
	client := model.Client{
		Enable:   true,
		Name:     "snapshot-user",
		Config:   json.RawMessage(`{}`),
		Inbounds: json.RawMessage(`[]`),
		Links:    json.RawMessage(`[{"type":"local","uri":"socks://user:pass@example.com:1080#snapshot-node"}]`),
	}
	if err := db.Create(&client).Error; err != nil {
		t.Fatalf("create test client: %v", err)
	}

	committed := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	var restartCalls int
	allowRollback := func() { releaseOnce.Do(func() { close(release) }) }
	service.SetSubServerRestartFunc(func() error {
		restartCalls++
		if restartCalls > 1 {
			return nil
		}
		close(committed)
		<-release
		return errors.New("forced post-commit failure")
	})
	t.Cleanup(func() {
		allowRollback()
		service.SetSubServerRestartFunc(nil)
	})

	saveDone := make(chan error, 1)
	go func() {
		_, _, err := (&service.ConfigService{}).Save(
			"settings", "edit",
			json.RawMessage(`{"subDomain":"temporary.example","subShowInfo":"true","subUpdates":"48","subJsonExt":"{\"log\":{\"level\":\"debug\"}}","subClashExt":"external-controller: 127.0.0.1:19090\n"}`),
			"", "test", "example.com",
		)
		saveDone <- err
	}()
	select {
	case <-committed:
	case <-time.After(5 * time.Second):
		t.Fatal("settings save did not reach its post-commit hook")
	}

	type subscriptionResult struct {
		body string
		err  error
	}
	reads := []struct {
		name   string
		marker string
		get    func() (string, error)
	}{
		{
			name:   "plain",
			marker: "♾",
			get: func() (string, error) {
				body, _, err := (&SubService{}).GetSubsContext(t.Context(), client.Name)
				if body == nil {
					return "", err
				}
				return *body, err
			},
		},
		{
			name:   "sing-box JSON",
			marker: "debug",
			get: func() (string, error) {
				body, _, err := (&JsonService{}).GetJsonContext(t.Context(), client.Name, "json")
				if body == nil {
					return "", err
				}
				return *body, err
			},
		},
		{
			name:   "Clash",
			marker: "19090",
			get: func() (string, error) {
				body, _, err := (&ClashService{}).GetClashContext(t.Context(), client.Name, "panel.example")
				if body == nil {
					return "", err
				}
				return *body, err
			},
		},
		{
			name:   "user center",
			marker: "48",
			get: func() (string, error) {
				_, headers, err := (&UserCenterService{}).Build(client.Name, time.Now())
				if len(headers) < 2 {
					return "", err
				}
				return headers[1], err
			},
		},
	}
	readDone := make(chan struct {
		name   string
		result subscriptionResult
	}, len(reads))
	for _, test := range reads {
		test := test
		go func() {
			body, err := test.get()
			readDone <- struct {
				name   string
				result subscriptionResult
			}{test.name, subscriptionResult{body: body, err: err}}
		}()
	}
	select {
	case result := <-readDone:
		allowRollback()
		<-saveDone
		if result.result.err != nil {
			t.Fatalf("%s subscription read failed: %v", result.name, result.result.err)
		}
		t.Fatalf("%s read escaped the pending save/rollback gate with temporary settings: %q", result.name, result.result.body)
	case <-time.After(50 * time.Millisecond):
	}

	allowRollback()
	select {
	case err := <-saveDone:
		if err == nil || !strings.Contains(err.Error(), "配置已自动回滚") {
			t.Fatalf("save error = %v, want compensated post-commit failure", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("failed save did not finish compensation")
	}
	for range reads {
		var response struct {
			name   string
			result subscriptionResult
		}
		select {
		case response = <-readDone:
		case <-time.After(5 * time.Second):
			t.Fatal("subscription read did not resume after save compensation")
		}
		if response.result.err != nil {
			t.Fatalf("%s subscription read after compensation: body=%v err=%v", response.name, response.result.body, response.result.err)
		}
		for _, test := range reads {
			if response.name == test.name && strings.Contains(response.result.body, test.marker) {
				t.Fatalf("%s read contains temporary setting after rollback: %q", response.name, response.result.body)
			}
		}
	}
	for _, test := range reads {
		second, err := test.get()
		if err != nil || strings.Contains(second, test.marker) {
			t.Fatalf("cached %s subscription did not reflect compensated settings: body=%v err=%v", test.name, second, err)
		}
	}
	assertSubscriptionCompensationCommands(t, hostCommands)
}

func TestAggregateSubscriptionWaitsForFailedSaveCompensation(t *testing.T) {
	hostCommands := testutil.NewManagedPortSandbox(t)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/temporary" {
			_, _ = writer.Write([]byte("vless://temporary-id@temporary.example:443#temporary-node\n"))
			return
		}
		_, _ = writer.Write([]byte("vless://baseline-id@baseline.example:443#baseline-node\n"))
	}))
	t.Cleanup(server.Close)
	if err := database.InitDB(filepath.Join(t.TempDir(), "aggregate-save-snapshot.db")); err != nil {
		t.Fatalf("initialize temporary database: %v", err)
	}
	if sqlDB, err := database.GetDB().DB(); err == nil {
		t.Cleanup(func() { _ = sqlDB.Close() })
	}
	seedSubscriptionTestSettings(t,
		model.Setting{Key: "subMode", Value: "master"},
		model.Setting{Key: "subMasterSources", Value: testInternalSourceURL(server.URL + "/baseline")},
		model.Setting{Key: "subURI", Value: "https://panel.example:2096/sub/"},
		model.Setting{Key: "subEncode", Value: "false"},
		model.Setting{Key: "subUpdates", Value: "24"},
	)

	committed := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	var restartCalls int
	allowRollback := func() { releaseOnce.Do(func() { close(release) }) }
	service.SetSubServerRestartFunc(func() error {
		restartCalls++
		if restartCalls > 1 {
			return nil
		}
		close(committed)
		<-release
		return errors.New("forced post-commit failure")
	})
	t.Cleanup(func() {
		allowRollback()
		service.SetSubServerRestartFunc(nil)
	})

	data, err := json.Marshal(map[string]string{
		"subDomain":        "temporary.example",
		"subMasterSources": testInternalSourceURL(server.URL + "/temporary"),
	})
	if err != nil {
		t.Fatal(err)
	}
	saveDone := make(chan error, 1)
	go func() {
		_, _, err := (&service.ConfigService{}).Save("settings", "edit", data, "", "test", "example.com")
		saveDone <- err
	}()
	select {
	case <-committed:
	case <-time.After(5 * time.Second):
		t.Fatal("settings save did not reach its post-commit hook")
	}

	type aggregateResult struct {
		body *string
		err  error
	}
	readDone := make(chan aggregateResult, 1)
	go func() {
		body, _, err := (&AggregateService{}).GetAggregateContext(context.Background(), "", "panel.example")
		readDone <- aggregateResult{body: body, err: err}
	}()
	select {
	case result := <-readDone:
		allowRollback()
		<-saveDone
		if result.err != nil {
			t.Fatalf("aggregate read failed: %v", result.err)
		}
		t.Fatalf("aggregate escaped the pending save/rollback gate with temporary source data: %q", *result.body)
	case <-time.After(50 * time.Millisecond):
	}

	allowRollback()
	select {
	case err := <-saveDone:
		if err == nil || !strings.Contains(err.Error(), "配置已自动回滚") {
			t.Fatalf("save error = %v, want compensated post-commit failure", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("failed save did not finish compensation")
	}
	select {
	case result := <-readDone:
		if result.err != nil || result.body == nil {
			t.Fatalf("aggregate read after compensation: body=%v err=%v", result.body, result.err)
		}
		if !strings.Contains(*result.body, "baseline-node") || strings.Contains(*result.body, "temporary-node") {
			t.Fatalf("aggregate did not use restored source list: %q", *result.body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("aggregate read did not resume after save compensation")
	}
	assertSubscriptionCompensationCommands(t, hostCommands)
}

func assertSubscriptionCompensationCommands(t *testing.T, hostCommands *testutil.HostCommandSandbox) {
	t.Helper()
	var wantCalls [][]string
	if runtime.GOOS == "linux" {
		wantCalls = testutil.ManagedPortRebuildCalls()
		if testutil.SystemdPresent() {
			wantCalls = append(wantCalls, []string{"bash", "scripts/login-guard.sh", "sync", "2095", ""})
		}
	}
	hostCommands.AssertCalls(t, wantCalls)
}
