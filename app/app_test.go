package app

import (
	"encoding/json"
	"net"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/CatMsg/NovaPanel/core"
	"github.com/CatMsg/NovaPanel/cronjob"
	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/database/model"
	"github.com/CatMsg/NovaPanel/service"
	"github.com/CatMsg/NovaPanel/sub"
	"github.com/CatMsg/NovaPanel/web"
)

func TestDevelopmentSafeModeDoesNotStartImportedProxyListenersOrJobs(t *testing.T) {
	t.Setenv("NOVAS_DEVELOPMENT_DEFAULT_ADMIN", "1")
	t.Setenv("NOVAS_DEVELOPMENT_ENABLE_DATA_PLANE", "")
	if err := database.InitDB(filepath.Join(t.TempDir(), "development-safe-mode.db")); err != nil {
		t.Fatalf("initialize database: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })

	settings := &service.SettingService{}
	if _, err := settings.GetAllSetting(); err != nil {
		t.Fatalf("initialize settings: %v", err)
	}
	webPort := reserveLoopbackPort(t)
	subPort := reserveLoopbackPort(t)
	inboundPort := reserveLoopbackPort(t)
	if err := settings.SetPort(webPort); err != nil {
		t.Fatalf("set panel port: %v", err)
	}
	if err := settings.SetSubPort(subPort); err != nil {
		t.Fatalf("set subscription port: %v", err)
	}
	inboundOptions, err := json.Marshal(map[string]any{"listen": "::", "listen_port": inboundPort})
	if err != nil {
		t.Fatalf("marshal imported inbound: %v", err)
	}
	if err := database.GetDB().Create(&model.Inbound{
		Type:    "vless",
		Tag:     "imported-vps-inbound",
		Options: inboundOptions,
		OutJson: json.RawMessage(`{}`),
	}).Error; err != nil {
		t.Fatalf("seed imported inbound: %v", err)
	}

	application := NewApp()
	application.SettingService = *settings
	application.core = core.NewCore()
	application.configService = service.NewConfigService(application.core)
	application.cronJob = cronjob.NewCronJob()
	application.webServer = web.NewServer()
	application.subServer = sub.NewServer()
	t.Cleanup(application.Stop)

	if err := application.Start(); err != nil {
		t.Fatalf("start local development panel: %v", err)
	}
	if application.core.IsRunning() {
		t.Fatal("local development safe mode started the imported proxy core")
	}
	if _, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(inboundPort)), 100*time.Millisecond); err == nil {
		t.Fatal("imported VPS inbound is listening in local development safe mode")
	}
	if err := application.configService.StartCore(); err == nil {
		t.Fatal("an explicit core start bypassed local development safe mode")
	}
}

func reserveLoopbackPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve loopback port: %v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatalf("release loopback port: %v", err)
	}
	return port
}

func TestStopWaitsForBackgroundStartupTask(t *testing.T) {
	application := NewApp()
	started := make(chan struct{})
	release := make(chan struct{})
	application.launchBackgroundStartup(func() {
		close(started)
		<-release
	})
	<-started

	stopped := make(chan struct{})
	go func() {
		application.Stop()
		close(stopped)
	}()

	select {
	case <-stopped:
		close(release)
		t.Fatal("Stop returned before background startup completed")
	case <-time.After(50 * time.Millisecond):
	}

	close(release)
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("Stop did not finish after background startup completed")
	}
}

func TestStartFailureStopsPreviouslyStartedServers(t *testing.T) {
	t.Setenv("NOVAS_DEVELOPMENT_DEFAULT_ADMIN", "1")
	if err := database.InitDB(filepath.Join(t.TempDir(), "partial-start.db")); err != nil {
		t.Fatalf("initialize database: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })

	settings := &service.SettingService{}
	if _, err := settings.GetAllSetting(); err != nil {
		t.Fatalf("initialize settings: %v", err)
	}
	webPortListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve panel port: %v", err)
	}
	webPort := webPortListener.Addr().(*net.TCPAddr).Port
	if err := webPortListener.Close(); err != nil {
		t.Fatalf("release panel port: %v", err)
	}
	blockedSubListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve subscription port: %v", err)
	}
	t.Cleanup(func() { _ = blockedSubListener.Close() })
	blockedSubPort := blockedSubListener.Addr().(*net.TCPAddr).Port
	if err := settings.SetPort(webPort); err != nil {
		t.Fatalf("set panel port: %v", err)
	}
	if err := settings.SetSubPort(blockedSubPort); err != nil {
		t.Fatalf("set subscription port: %v", err)
	}
	if err := database.GetDB().Model(&model.Setting{}).Where("key = ?", "subListen").Update("value", "127.0.0.1").Error; err != nil {
		t.Fatalf("set subscription listen address: %v", err)
	}

	application := NewApp()
	application.SettingService = *settings
	application.cronJob = cronjob.NewCronJob()
	application.webServer = web.NewServer()
	application.subServer = sub.NewServer()
	t.Cleanup(application.Stop)

	if err := application.Start(); err == nil {
		t.Fatal("Start succeeded even though the subscription port was occupied")
	}
	connection, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(webPort)), 250*time.Millisecond)
	if err == nil {
		_ = connection.Close()
		t.Fatal("panel listener remained active after a partial startup failure")
	}
}

func TestRestartAppRestoresPreviousListenersAfterBindFailure(t *testing.T) {
	t.Setenv("NOVAS_DEVELOPMENT_DEFAULT_ADMIN", "1")
	t.Setenv("NOVAS_DEVELOPMENT_ENABLE_DATA_PLANE", "")
	dir := t.TempDir()
	if err := database.InitDB(filepath.Join(dir, "restart-rollback.db")); err != nil {
		t.Fatalf("initialize database: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })
	settings := &service.SettingService{}
	if _, err := settings.GetAllSetting(); err != nil {
		t.Fatal(err)
	}
	webPort, oldSubPort := reserveLoopbackPort(t), reserveLoopbackPort(t)
	if err := settings.SetPort(webPort); err != nil {
		t.Fatal(err)
	}
	if err := settings.SetSubPort(oldSubPort); err != nil {
		t.Fatal(err)
	}
	if err := database.GetDB().Model(&model.Setting{}).Where("key = ?", "webListen").Update("value", "127.0.0.1").Error; err != nil {
		t.Fatal(err)
	}
	if err := database.GetDB().Model(&model.Setting{}).Where("key = ?", "subListen").Update("value", "127.0.0.1").Error; err != nil {
		t.Fatal(err)
	}

	application := NewApp()
	application.SettingService = *settings
	application.core = core.NewCore()
	application.configService = service.NewConfigService(application.core)
	application.cronJob = cronjob.NewCronJob()
	application.webServer = web.NewServer()
	application.subServer = sub.NewServer()
	t.Cleanup(application.Stop)
	if err := application.Start(); err != nil {
		t.Fatalf("start initial panel: %v", err)
	}

	occupiedListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = occupiedListener.Close() })
	newSubPort := occupiedListener.Addr().(*net.TCPAddr).Port
	if newSubPort == oldSubPort {
		t.Fatal("occupied port unexpectedly matched the current subscription port")
	}
	if err := database.GetDB().Model(&model.Setting{}).Where("key = ?", "subPort").Update("value", strconv.Itoa(newSubPort)).Error; err != nil {
		t.Fatal(err)
	}

	if err := application.RestartApp(); err == nil {
		t.Fatal("restart unexpectedly succeeded on an occupied subscription port")
	}
	currentSubPort, err := settings.GetSubPort()
	if err != nil || currentSubPort != oldSubPort {
		t.Fatalf("previous subscription port was not restored: port=%d err=%v", currentSubPort, err)
	}
	for _, port := range []int{webPort, oldSubPort} {
		connection, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 500*time.Millisecond)
		if err != nil {
			t.Errorf("listener on previous port %d was not restored: %v", port, err)
			continue
		}
		_ = connection.Close()
	}
}
