package service

import (
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/CatMsg/NovaPanel/core"
	"github.com/CatMsg/NovaPanel/database"
)

func TestTrafficBudgetUsageModesAndCounterReset(t *testing.T) {
	if got := trafficBudgetUsage(TrafficBudgetModeTX, 40, 60); got != 60 {
		t.Fatalf("tx usage = %d, want 60", got)
	}
	if got := trafficBudgetUsage(TrafficBudgetModeBoth, 40, 60); got != 100 {
		t.Fatalf("rx+tx usage = %d, want 100", got)
	}
	if got := trafficBudgetUsage(TrafficBudgetModeMax, 40, 60); got != 60 {
		t.Fatalf("max usage = %d, want 60", got)
	}
	if got, err := counterDelta(1000, 1200); err != nil || got != 200 {
		t.Fatalf("regular counter delta = %d, want 200", got)
	}
	if _, err := counterDelta(1000, 75); err == nil {
		t.Fatal("decreased counter should be treated as unaccountable, not as a reset delta")
	}
}

func TestLinuxDefaultRouteInterfaceRequiresOneSharedDualStackInterface(t *testing.T) {
	tests := []struct {
		name    string
		ipv4    string
		ipv6    string
		want    string
		wantErr bool
	}{
		{name: "same dual-stack interface", ipv4: "eth0", ipv6: "eth0", want: "eth0"},
		{name: "IPv4 only", ipv4: "ens3", want: "ens3"},
		{name: "IPv6 only", ipv6: "enp1s0", want: "enp1s0"},
		{name: "split dual-stack interfaces", ipv4: "eth0", ipv6: "eth1", wantErr: true},
		{name: "no default route", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := selectLinuxDefaultRouteInterface(tt.ipv4, tt.ipv6)
			if (err != nil) != tt.wantErr {
				t.Fatalf("selectLinuxDefaultRouteInterface(%q, %q) error = %v, wantErr %v", tt.ipv4, tt.ipv6, err, tt.wantErr)
			}
			if got != tt.want {
				t.Fatalf("selectLinuxDefaultRouteInterface(%q, %q) = %q, want %q", tt.ipv4, tt.ipv6, got, tt.want)
			}
		})
	}
}

func TestLinuxDefaultRouteParsersChooseLowestMetric(t *testing.T) {
	ipv4Routes := "Iface Destination Gateway Flags RefCnt Use Metric Mask MTU Window IRTT\n" +
		"eth1 00000000 0100000A 0003 0 0 200 00000000 0 0 0\n" +
		"eth0 00000000 0100000A 0003 0 0 100 00000000 0 0 0\n"
	ipv4, err := parseLinuxIPv4DefaultRouteInterface(strings.NewReader(ipv4Routes))
	if err != nil || ipv4 != "eth0" {
		t.Fatalf("IPv4 default interface = %q, err=%v; want eth0", ipv4, err)
	}

	const zero = "00000000000000000000000000000000"
	ipv6Routes := strings.Join([]string{
		zero + " 00 " + zero + " 00 " + zero + " 000000c8 00000000 00000000 00000001 eth1",
		zero + " 00 " + zero + " 00 " + zero + " 00000064 00000000 00000000 00000001 eth0",
	}, "\n")
	ipv6, err := parseLinuxIPv6DefaultRouteInterface(strings.NewReader(ipv6Routes))
	if err != nil || ipv6 != "eth0" {
		t.Fatalf("IPv6 default interface = %q, err=%v; want eth0", ipv6, err)
	}
}

func TestLinuxDefaultRouteParsersRejectEqualCostMultiInterfaceRoutes(t *testing.T) {
	ipv4Routes := "Iface Destination Gateway Flags RefCnt Use Metric Mask MTU Window IRTT\n" +
		"eth0 00000000 0100000A 0003 0 0 100 00000000 0 0 0\n" +
		"eth1 00000000 0100000A 0003 0 0 100 00000000 0 0 0\n"
	if iface, err := parseLinuxIPv4DefaultRouteInterface(strings.NewReader(ipv4Routes)); err == nil || iface != "" {
		t.Fatalf("ambiguous IPv4 routes returned iface=%q err=%v", iface, err)
	}

	const zero = "00000000000000000000000000000000"
	ipv6Routes := strings.Join([]string{
		zero + " 00 " + zero + " 00 " + zero + " 00000064 00000000 00000000 00000001 eth0",
		zero + " 00 " + zero + " 00 " + zero + " 00000064 00000000 00000000 00000001 eth1",
	}, "\n")
	if iface, err := parseLinuxIPv6DefaultRouteInterface(strings.NewReader(ipv6Routes)); err == nil || iface != "" {
		t.Fatalf("ambiguous IPv6 routes returned iface=%q err=%v", iface, err)
	}

	sameInterface := strings.Replace(ipv4Routes, "eth1 00000000", "eth0 00000000", 1)
	if iface, err := parseLinuxIPv4DefaultRouteInterface(strings.NewReader(sameInterface)); err != nil || iface != "eth0" {
		t.Fatalf("duplicate equal-cost routes on one NIC returned iface=%q err=%v, want eth0", iface, err)
	}
}

func TestTrafficBudgetDoesNotReadOrPersistVPSCountersInDevelopmentSafeMode(t *testing.T) {
	t.Setenv("NOVAS_DEVELOPMENT_DEFAULT_ADMIN", "1")
	t.Setenv("NOVAS_DEVELOPMENT_ENABLE_DATA_PLANE", "")
	previousReader := trafficBudgetCounterReader
	trafficBudgetCounterReader = func(string) (string, uint64, uint64, error) {
		t.Fatal("development safe mode read host traffic counters")
		return "", 0, 0, nil
	}
	t.Cleanup(func() { trafficBudgetCounterReader = previousReader })

	if err := GetTrafficBudgetService().CheckAndEnforce(); err != nil {
		t.Fatalf("check budget in development safe mode: %v", err)
	}
	status := GetTrafficBudgetService().GetStatusSnapshot()
	if status.Level != "disabled" || status.Enabled || status.Supported {
		t.Fatalf("unexpected development traffic-budget status: %+v", status)
	}
}

func TestTrafficBudgetPeriodClampsMonthEnd(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*3600)
	now := time.Date(2026, time.March, 1, 0, 30, 0, 0, loc)
	start, end := trafficBudgetPeriod(now, 31, 0, loc)
	wantStart := time.Date(2026, time.February, 28, 0, 0, 0, 0, loc)
	wantEnd := time.Date(2026, time.March, 31, 0, 0, 0, 0, loc)
	if !start.Equal(wantStart) || !end.Equal(wantEnd) {
		t.Fatalf("period = %v -> %v, want %v -> %v", start, end, wantStart, wantEnd)
	}

	january := time.Date(2026, time.January, 31, 12, 0, 0, 0, loc)
	start, end = trafficBudgetPeriod(january, 31, 0, loc)
	wantStart = time.Date(2026, time.January, 31, 0, 0, 0, 0, loc)
	wantEnd = time.Date(2026, time.February, 28, 0, 0, 0, 0, loc)
	if !start.Equal(wantStart) || !end.Equal(wantEnd) {
		t.Fatalf("January period = %v -> %v, want %v -> %v", start, end, wantStart, wantEnd)
	}
}

func TestTrafficBudgetAccountsAutoInterfaceSwitchAndFailsClosedIfOldCounterIsLost(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "traffic-budget-interface-switch.db")); err != nil {
		t.Fatal(err)
	}
	if _, err := (&SettingService{}).GetAllSetting(); err != nil {
		t.Fatal(err)
	}
	sqlDB, err := database.GetDB().DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	oldSupported, oldReader := trafficBudgetRuntimeSupported, trafficBudgetCounterReader
	oldStop, oldRestore := trafficBudgetStopDataPlane, trafficBudgetRestoreDataPlane
	oldCore, oldMieru, oldMasque := corePtr, mieruPtr, masquePtr
	oldBlocked, oldRuntimeState := trafficBudgetBlocked.Load(), trafficBudgetRuntimeState.Load()
	trafficBudgetStatusMu.RLock()
	oldStatus := trafficBudgetLastStatus
	trafficBudgetStatusMu.RUnlock()
	trafficBudgetRuntimeSupported = func() bool { return true }
	corePtr, mieruPtr, masquePtr = nil, nil, nil
	trafficBudgetBlocked.Store(false)
	trafficBudgetRuntimeState.Store(0)

	type counters struct {
		name   string
		rx, tx uint64
	}
	active := counters{name: "eth0", rx: 100, tx: 200}
	interfaces := map[string]counters{"eth0": active}
	trafficBudgetCounterReader = func(requested string) (string, uint64, uint64, error) {
		if requested == "" || requested == "auto" {
			return active.name, active.rx, active.tx, nil
		}
		value, ok := interfaces[requested]
		if !ok {
			return "", 0, 0, errors.New("interface counter unavailable")
		}
		return value.name, value.rx, value.tx, nil
	}
	stopCalls := 0
	trafficBudgetStopDataPlane = func() error { stopCalls++; return nil }
	trafficBudgetRestoreDataPlane = func() error { return nil }
	t.Cleanup(func() {
		trafficBudgetRuntimeSupported, trafficBudgetCounterReader = oldSupported, oldReader
		trafficBudgetStopDataPlane, trafficBudgetRestoreDataPlane = oldStop, oldRestore
		corePtr, mieruPtr, masquePtr = oldCore, oldMieru, oldMasque
		trafficBudgetBlocked.Store(oldBlocked)
		trafficBudgetRuntimeState.Store(oldRuntimeState)
		trafficBudgetStatusMu.Lock()
		trafficBudgetLastStatus = oldStatus
		trafficBudgetStatusMu.Unlock()
	})

	settings := &SettingService{}
	for key, value := range map[string]string{
		"trafficBudgetEnabled": "true", "trafficBudgetLimitBytes": "1000000000",
		"trafficBudgetReserveBytes": "0", "trafficBudgetOffsetBytes": "0",
		"trafficBudgetAccountingMode": TrafficBudgetModeBoth, "trafficBudgetInterface": "auto",
		"trafficBudgetCycleDay": "1", "trafficBudgetCycleHour": "0",
		"trafficBudgetWarningPercent": "80", "trafficBudgetCriticalPercent": "90",
	} {
		if err := settings.saveSetting(key, value); err != nil {
			t.Fatal(err)
		}
	}
	budget := GetTrafficBudgetService()
	if err := budget.CheckAndEnforce(); err != nil {
		t.Fatal(err)
	}

	active.rx, active.tx = 150, 270
	interfaces["eth0"] = active
	if err := budget.CheckAndEnforce(); err != nil {
		t.Fatal(err)
	}
	interfaces["eth0"] = counters{name: "eth0", rx: 180, tx: 310}
	active = counters{name: "eth1", rx: 1000, tx: 2000}
	interfaces["eth1"] = active
	if err := budget.CheckAndEnforce(); err != nil {
		t.Fatal(err)
	}
	status := budget.GetStatusSnapshot()
	if status.MeteredRxBytes != 80 || status.MeteredTxBytes != 110 || status.UsedBytes != 190 {
		t.Fatalf("interface switch lost old-interface traffic: %+v", status)
	}

	active.rx, active.tx = 1025, 2050
	interfaces["eth1"] = active
	if err := budget.CheckAndEnforce(); err != nil {
		t.Fatal(err)
	}
	status = budget.GetStatusSnapshot()
	if status.MeteredRxBytes != 105 || status.MeteredTxBytes != 160 || status.UsedBytes != 265 {
		t.Fatalf("new-interface traffic was not accumulated: %+v", status)
	}

	delete(interfaces, "eth1")
	active = counters{name: "eth2", rx: 500, tx: 900}
	if err := budget.CheckAndEnforce(); err == nil {
		t.Fatal("lost previous-interface counters did not fail closed")
	}
	status = budget.GetStatusSnapshot()
	if !status.Blocked || status.Level != "error" || !IsTrafficBudgetBlocked() || stopCalls != 1 {
		t.Fatalf("unaccountable interface switch did not stop proxy data plane: status=%+v blocked=%v stops=%d", status, IsTrafficBudgetBlocked(), stopCalls)
	}
}

func TestTrafficBudgetAccountsFinalUsageWhenExplicitInterfaceChanges(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "traffic-budget-explicit-interface-switch.db")); err != nil {
		t.Fatal(err)
	}
	settings := &SettingService{}
	if _, err := settings.GetAllSetting(); err != nil {
		t.Fatal(err)
	}
	oldSupported, oldReader := trafficBudgetRuntimeSupported, trafficBudgetCounterReader
	oldStop, oldRestore := trafficBudgetStopDataPlane, trafficBudgetRestoreDataPlane
	oldBlocked, oldRuntimeState := trafficBudgetBlocked.Load(), trafficBudgetRuntimeState.Load()
	trafficBudgetStatusMu.RLock()
	oldStatus := trafficBudgetLastStatus
	trafficBudgetStatusMu.RUnlock()
	trafficBudgetRuntimeSupported = func() bool { return true }
	active := "eth0"
	interfaces := map[string][2]uint64{"eth0": {100, 200}}
	trafficBudgetCounterReader = func(requested string) (string, uint64, uint64, error) {
		name := requested
		if name == "" || name == "auto" {
			name = active
		}
		counters, ok := interfaces[name]
		if !ok {
			return "", 0, 0, errors.New("interface counter unavailable")
		}
		return name, counters[0], counters[1], nil
	}
	stopCalls, restoreCalls := 0, 0
	trafficBudgetStopDataPlane = func() error { stopCalls++; return nil }
	trafficBudgetRestoreDataPlane = func() error { restoreCalls++; return nil }
	trafficBudgetBlocked.Store(false)
	trafficBudgetRuntimeState.Store(0)
	t.Cleanup(func() {
		trafficBudgetRuntimeSupported, trafficBudgetCounterReader = oldSupported, oldReader
		trafficBudgetStopDataPlane, trafficBudgetRestoreDataPlane = oldStop, oldRestore
		trafficBudgetBlocked.Store(oldBlocked)
		trafficBudgetRuntimeState.Store(oldRuntimeState)
		trafficBudgetStatusMu.Lock()
		trafficBudgetLastStatus = oldStatus
		trafficBudgetStatusMu.Unlock()
	})

	for key, value := range map[string]string{
		"trafficBudgetEnabled": "true", "trafficBudgetLimitBytes": "100",
		"trafficBudgetReserveBytes": "0", "trafficBudgetOffsetBytes": "80",
		"trafficBudgetAccountingMode": TrafficBudgetModeTX, "trafficBudgetInterface": "eth0",
		"trafficBudgetCycleDay": "1", "trafficBudgetCycleHour": "0",
		"trafficBudgetWarningPercent": "80", "trafficBudgetCriticalPercent": "90",
	} {
		if err := settings.saveSetting(key, value); err != nil {
			t.Fatalf("save %s: %v", key, err)
		}
	}
	budget := GetTrafficBudgetService()
	if err := budget.CheckAndEnforce(); err != nil {
		t.Fatal(err)
	}
	interfaces["eth0"] = [2]uint64{120, 250}
	active = "eth1"
	interfaces["eth1"] = [2]uint64{1000, 2000}
	if err := settings.saveSetting("trafficBudgetInterface", "eth1"); err != nil {
		t.Fatal(err)
	}
	if err := budget.CheckAndEnforce(); err != nil {
		t.Fatal(err)
	}
	status := budget.GetStatusSnapshot()
	if status.MeteredTxBytes != 50 || status.UsedBytes != 130 || !status.Blocked || stopCalls != 1 || restoreCalls != 0 {
		t.Fatalf("explicit interface switch lost usage or missed the hard stop: status=%+v stop=%d restore=%d", status, stopCalls, restoreCalls)
	}
	delete(interfaces, "eth1")
	active = "eth2"
	interfaces["eth2"] = [2]uint64{5000, 6000}
	if err := settings.saveSetting("trafficBudgetInterface", "eth2"); err != nil {
		t.Fatal(err)
	}
	if err := budget.CheckAndEnforce(); err == nil {
		t.Fatal("missing previous-interface counters should fail closed")
	}
	status = budget.GetStatusSnapshot()
	if status.Level != "error" || !status.Blocked || restoreCalls != 0 {
		t.Fatalf("missing previous-interface counters cleared protection: status=%+v restores=%d", status, restoreCalls)
	}
}

func TestTrafficBudgetHardStopAtClientPool(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "traffic-budget.db")); err != nil {
		t.Fatal(err)
	}
	if _, err := (&SettingService{}).GetAllSetting(); err != nil {
		t.Fatal(err)
	}

	oldSupported := trafficBudgetRuntimeSupported
	oldReader := trafficBudgetCounterReader
	oldCore, oldMieru, oldMasque := corePtr, mieruPtr, masquePtr
	trafficBudgetRuntimeSupported = func() bool { return true }
	var rx, tx uint64 = 500, 1000
	trafficBudgetCounterReader = func(string) (string, uint64, uint64, error) {
		return "eth0", rx, tx, nil
	}
	corePtr = (*core.Core)(nil)
	mieruPtr, masquePtr = nil, nil
	trafficBudgetBlocked.Store(false)
	trafficBudgetRuntimeState.Store(0)
	t.Cleanup(func() {
		trafficBudgetRuntimeSupported = oldSupported
		trafficBudgetCounterReader = oldReader
		corePtr, mieruPtr, masquePtr = oldCore, oldMieru, oldMasque
		trafficBudgetBlocked.Store(false)
		trafficBudgetRuntimeState.Store(0)
	})

	settings := &SettingService{}
	values := map[string]string{
		"trafficBudgetEnabled":         "true",
		"trafficBudgetLimitBytes":      "500000000000",
		"trafficBudgetReserveBytes":    "50000000000",
		"trafficBudgetOffsetBytes":     "100000000000",
		"trafficBudgetAccountingMode":  "tx",
		"trafficBudgetInterface":       "eth0",
		"trafficBudgetCycleDay":        "1",
		"trafficBudgetCycleHour":       "0",
		"trafficBudgetWarningPercent":  "80",
		"trafficBudgetCriticalPercent": "90",
	}
	for key, value := range values {
		if err := settings.saveSetting(key, value); err != nil {
			t.Fatal(err)
		}
	}

	budget := GetTrafficBudgetService()
	if err := budget.CheckAndEnforce(); err != nil {
		t.Fatal(err)
	}
	status := budget.GetStatus()
	if status.Blocked || status.UsedBytes != 100000000000 || status.ClientPoolBytes != 450000000000 {
		t.Fatalf("unexpected initial status: %#v", status)
	}

	tx += 350000000000
	if err := budget.CheckAndEnforce(); err != nil {
		t.Fatal(err)
	}
	status = budget.GetStatus()
	if !status.Blocked || status.Level != "blocked" || status.UsedBytes != 450000000000 {
		t.Fatalf("hard stop not triggered at pool boundary: %#v", status)
	}
	if !IsTrafficBudgetBlocked() {
		t.Fatal("global traffic budget guard is not blocked")
	}

	if err := settings.saveSetting("trafficBudgetPeriodStart", "1"); err != nil {
		t.Fatal(err)
	}
	if err := budget.CheckAndEnforce(); err != nil {
		t.Fatal(err)
	}
	status = budget.GetStatus()
	if status.Blocked || status.UsedBytes != 0 || status.OffsetBytes != 0 {
		t.Fatalf("new billing period did not clear hard stop: %#v", status)
	}
	if IsTrafficBudgetBlocked() {
		t.Fatal("global traffic budget guard remained blocked after period reset")
	}
}

func TestTrafficBudgetScheduleChangePreservesUsageAndDoesNotUnblock(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "traffic-budget-cycle-change.db")); err != nil {
		t.Fatal(err)
	}
	settings := &SettingService{}
	if _, err := settings.GetAllSetting(); err != nil {
		t.Fatal(err)
	}
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	periodStart, _ := trafficBudgetPeriod(time.Now(), 1, 0, loc)

	oldSupported, oldReader := trafficBudgetRuntimeSupported, trafficBudgetCounterReader
	oldStop, oldRestore := trafficBudgetStopDataPlane, trafficBudgetRestoreDataPlane
	oldBlocked, oldRuntimeState := trafficBudgetBlocked.Load(), trafficBudgetRuntimeState.Load()
	trafficBudgetStatusMu.RLock()
	oldStatus := trafficBudgetLastStatus
	trafficBudgetStatusMu.RUnlock()
	trafficBudgetRuntimeSupported = func() bool { return true }
	trafficBudgetCounterReader = func(string) (string, uint64, uint64, error) {
		return "eth0", 1100, 2200, nil
	}
	stopCalls, restoreCalls := 0, 0
	trafficBudgetStopDataPlane = func() error { stopCalls++; return nil }
	trafficBudgetRestoreDataPlane = func() error { restoreCalls++; return nil }
	trafficBudgetBlocked.Store(true)
	trafficBudgetRuntimeState.Store(1)
	t.Cleanup(func() {
		trafficBudgetRuntimeSupported, trafficBudgetCounterReader = oldSupported, oldReader
		trafficBudgetStopDataPlane, trafficBudgetRestoreDataPlane = oldStop, oldRestore
		trafficBudgetBlocked.Store(oldBlocked)
		trafficBudgetRuntimeState.Store(oldRuntimeState)
		trafficBudgetStatusMu.Lock()
		trafficBudgetLastStatus = oldStatus
		trafficBudgetStatusMu.Unlock()
	})

	for key, value := range map[string]string{
		"trafficBudgetEnabled": "true", "trafficBudgetLimitBytes": "300",
		"trafficBudgetReserveBytes": "0", "trafficBudgetOffsetBytes": "100",
		"trafficBudgetAccountingMode": TrafficBudgetModeTX, "trafficBudgetInterface": "eth0",
		"trafficBudgetCycleDay": "1", "trafficBudgetCycleHour": "0",
		"trafficBudgetWarningPercent": "80", "trafficBudgetCriticalPercent": "90",
		"trafficBudgetPeriodStart":   strconv.FormatInt(periodStart.Unix(), 10),
		"trafficBudgetAccumulatedRx": "40", "trafficBudgetAccumulatedTx": "80",
		"trafficBudgetLastRx": "1000", "trafficBudgetLastTx": "2000",
		"trafficBudgetLastInterface":  "eth0",
		trafficBudgetCycleIdentityKey: trafficBudgetCycleIdentity(trafficBudgetConfig{CycleDay: 1, CycleHour: 0, Location: loc}),
	} {
		if err := settings.saveSetting(key, value); err != nil {
			t.Fatalf("save %s: %v", key, err)
		}
	}
	if err := settings.saveSetting("trafficBudgetCycleDay", "2"); err != nil {
		t.Fatalf("change cycle day: %v", err)
	}

	if err := GetTrafficBudgetService().CheckAndEnforce(); err != nil {
		t.Fatalf("reconcile after cycle change: %v", err)
	}
	status := GetTrafficBudgetService().GetStatusSnapshot()
	if status.UsedBytes != 380 || !status.Blocked || restoreCalls != 0 {
		t.Fatalf("cycle edit discarded usage or unblocked the proxy: used=%d blocked=%v restores=%d status=%+v", status.UsedBytes, status.Blocked, restoreCalls, status)
	}
	if err := settings.saveSetting(trafficBudgetCycleIdentityKey, ""); err != nil {
		t.Fatal(err)
	}
	if err := settings.saveSetting("trafficBudgetCycleDay", "3"); err != nil {
		t.Fatalf("simulate upgrade with a legacy cycle state: %v", err)
	}
	if err := GetTrafficBudgetService().CheckAndEnforce(); err != nil {
		t.Fatalf("reconcile legacy cycle state: %v", err)
	}
	status = GetTrafficBudgetService().GetStatusSnapshot()
	if status.UsedBytes != 380 || !status.Blocked || restoreCalls != 0 {
		t.Fatalf("legacy state migration discarded usage or unblocked the proxy: used=%d blocked=%v restores=%d status=%+v", status.UsedBytes, status.Blocked, restoreCalls, status)
	}
}

func TestTrafficBudgetFailsClosedWhenBillingPeriodMovesBackward(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "traffic-budget-clock-rollback.db")); err != nil {
		t.Fatal(err)
	}
	settings := &SettingService{}
	if _, err := settings.GetAllSetting(); err != nil {
		t.Fatal(err)
	}
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	periodStart, _ := trafficBudgetPeriod(time.Now(), 1, 0, loc)
	futureStart := periodStart.AddDate(0, 1, 0)

	oldSupported, oldReader := trafficBudgetRuntimeSupported, trafficBudgetCounterReader
	oldStop, oldRestore := trafficBudgetStopDataPlane, trafficBudgetRestoreDataPlane
	oldBlocked, oldRuntimeState := trafficBudgetBlocked.Load(), trafficBudgetRuntimeState.Load()
	trafficBudgetStatusMu.RLock()
	oldStatus := trafficBudgetLastStatus
	trafficBudgetStatusMu.RUnlock()
	trafficBudgetRuntimeSupported = func() bool { return true }
	trafficBudgetCounterReader = func(string) (string, uint64, uint64, error) {
		return "eth0", 500, 600, nil
	}
	stopCalls, restoreCalls := 0, 0
	trafficBudgetStopDataPlane = func() error { stopCalls++; return nil }
	trafficBudgetRestoreDataPlane = func() error { restoreCalls++; return nil }
	trafficBudgetBlocked.Store(false)
	trafficBudgetRuntimeState.Store(0)
	t.Cleanup(func() {
		trafficBudgetRuntimeSupported, trafficBudgetCounterReader = oldSupported, oldReader
		trafficBudgetStopDataPlane, trafficBudgetRestoreDataPlane = oldStop, oldRestore
		trafficBudgetBlocked.Store(oldBlocked)
		trafficBudgetRuntimeState.Store(oldRuntimeState)
		trafficBudgetStatusMu.Lock()
		trafficBudgetLastStatus = oldStatus
		trafficBudgetStatusMu.Unlock()
	})

	identity := trafficBudgetCycleIdentity(trafficBudgetConfig{CycleDay: 1, CycleHour: 0, Location: loc})
	for key, value := range map[string]string{
		"trafficBudgetEnabled": "true", "trafficBudgetLimitBytes": "200",
		"trafficBudgetReserveBytes": "0", "trafficBudgetOffsetBytes": "0",
		"trafficBudgetAccountingMode": TrafficBudgetModeTX, "trafficBudgetInterface": "eth0",
		"trafficBudgetCycleDay": "1", "trafficBudgetCycleHour": "0",
		"trafficBudgetWarningPercent": "80", "trafficBudgetCriticalPercent": "90",
		"trafficBudgetPeriodStart":   strconv.FormatInt(futureStart.Unix(), 10),
		"trafficBudgetAccumulatedRx": "40", "trafficBudgetAccumulatedTx": "250",
		"trafficBudgetLastRx": "100", "trafficBudgetLastTx": "200",
		"trafficBudgetLastInterface":  "eth0",
		trafficBudgetCycleIdentityKey: identity,
	} {
		if err := settings.saveSetting(key, value); err != nil {
			t.Fatalf("save %s: %v", key, err)
		}
	}

	if err := GetTrafficBudgetService().CheckAndEnforce(); err == nil {
		t.Fatal("backward billing-period movement must fail closed")
	}
	status := GetTrafficBudgetService().GetStatusSnapshot()
	if status.Level != "error" || !status.Blocked || !IsTrafficBudgetBlocked() || stopCalls != 1 || restoreCalls != 0 {
		t.Fatalf("clock rollback did not keep the proxy stopped: status=%+v stop=%d restore=%d", status, stopCalls, restoreCalls)
	}
	var storedPeriod, storedUsage string
	if err := database.GetDB().Raw("SELECT value FROM settings WHERE key = ?", "trafficBudgetPeriodStart").Scan(&storedPeriod).Error; err != nil {
		t.Fatal(err)
	}
	if err := database.GetDB().Raw("SELECT value FROM settings WHERE key = ?", "trafficBudgetAccumulatedTx").Scan(&storedUsage).Error; err != nil {
		t.Fatal(err)
	}
	if storedPeriod != strconv.FormatInt(futureStart.Unix(), 10) || storedUsage != "250" {
		t.Fatalf("clock rollback rewrote the protected cycle state: period=%s usage=%s", storedPeriod, storedUsage)
	}
}

func TestTrafficBudgetFailsClosedWhenInterfaceCountersDecrease(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "traffic-budget-counter-decrease.db")); err != nil {
		t.Fatal(err)
	}
	settings := &SettingService{}
	if _, err := settings.GetAllSetting(); err != nil {
		t.Fatal(err)
	}
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	periodStart, _ := trafficBudgetPeriod(time.Now(), 1, 0, loc)

	oldSupported, oldReader := trafficBudgetRuntimeSupported, trafficBudgetCounterReader
	oldStop, oldRestore := trafficBudgetStopDataPlane, trafficBudgetRestoreDataPlane
	oldBlocked, oldRuntimeState := trafficBudgetBlocked.Load(), trafficBudgetRuntimeState.Load()
	trafficBudgetStatusMu.RLock()
	oldStatus := trafficBudgetLastStatus
	trafficBudgetStatusMu.RUnlock()
	trafficBudgetRuntimeSupported = func() bool { return true }
	trafficBudgetCounterReader = func(string) (string, uint64, uint64, error) {
		return "eth0", 75, 10, nil
	}
	stopCalls, restoreCalls := 0, 0
	trafficBudgetStopDataPlane = func() error { stopCalls++; return nil }
	trafficBudgetRestoreDataPlane = func() error { restoreCalls++; return nil }
	trafficBudgetBlocked.Store(false)
	trafficBudgetRuntimeState.Store(0)
	t.Cleanup(func() {
		trafficBudgetRuntimeSupported, trafficBudgetCounterReader = oldSupported, oldReader
		trafficBudgetStopDataPlane, trafficBudgetRestoreDataPlane = oldStop, oldRestore
		trafficBudgetBlocked.Store(oldBlocked)
		trafficBudgetRuntimeState.Store(oldRuntimeState)
		trafficBudgetStatusMu.Lock()
		trafficBudgetLastStatus = oldStatus
		trafficBudgetStatusMu.Unlock()
	})

	identity := trafficBudgetCycleIdentity(trafficBudgetConfig{CycleDay: 1, CycleHour: 0, Location: loc})
	for key, value := range map[string]string{
		"trafficBudgetEnabled": "true", "trafficBudgetLimitBytes": "100",
		"trafficBudgetReserveBytes": "0", "trafficBudgetOffsetBytes": "0",
		"trafficBudgetAccountingMode": TrafficBudgetModeTX, "trafficBudgetInterface": "eth0",
		"trafficBudgetCycleDay": "1", "trafficBudgetCycleHour": "0",
		"trafficBudgetWarningPercent": "80", "trafficBudgetCriticalPercent": "90",
		"trafficBudgetPeriodStart":   strconv.FormatInt(periodStart.Unix(), 10),
		"trafficBudgetAccumulatedRx": "20", "trafficBudgetAccumulatedTx": "50",
		"trafficBudgetLastRx": "1000", "trafficBudgetLastTx": "200",
		"trafficBudgetLastInterface":  "eth0",
		trafficBudgetCycleIdentityKey: identity,
	} {
		if err := settings.saveSetting(key, value); err != nil {
			t.Fatalf("save %s: %v", key, err)
		}
	}

	if err := GetTrafficBudgetService().CheckAndEnforce(); err == nil {
		t.Fatal("decreased counters must fail closed instead of undercounting usage")
	}
	status := GetTrafficBudgetService().GetStatusSnapshot()
	if status.Level != "error" || !status.Blocked || !IsTrafficBudgetBlocked() || stopCalls != 1 || restoreCalls != 0 {
		t.Fatalf("counter decrease did not keep the proxy stopped: status=%+v stop=%d restore=%d", status, stopCalls, restoreCalls)
	}
	var storedLastTx, storedUsage string
	if err := database.GetDB().Raw("SELECT value FROM settings WHERE key = ?", "trafficBudgetLastTx").Scan(&storedLastTx).Error; err != nil {
		t.Fatal(err)
	}
	if err := database.GetDB().Raw("SELECT value FROM settings WHERE key = ?", "trafficBudgetAccumulatedTx").Scan(&storedUsage).Error; err != nil {
		t.Fatal(err)
	}
	if storedLastTx != "200" || storedUsage != "50" {
		t.Fatalf("counter rollback rewrote the last known usage baseline: lastTx=%s usage=%s", storedLastTx, storedUsage)
	}
}

func TestTrafficBudgetFailsClosedWhenCounterUnavailable(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "traffic-budget-counter-error.db")); err != nil {
		t.Fatal(err)
	}
	if _, err := (&SettingService{}).GetAllSetting(); err != nil {
		t.Fatal(err)
	}

	oldSupported := trafficBudgetRuntimeSupported
	oldReader := trafficBudgetCounterReader
	oldCore, oldMieru, oldMasque := corePtr, mieruPtr, masquePtr
	trafficBudgetRuntimeSupported = func() bool { return true }
	trafficBudgetCounterReader = func(string) (string, uint64, uint64, error) {
		return "", 0, 0, errors.New("counter unavailable")
	}
	corePtr = nil
	mieruPtr, masquePtr = nil, nil
	trafficBudgetBlocked.Store(false)
	trafficBudgetRuntimeState.Store(0)
	t.Cleanup(func() {
		trafficBudgetRuntimeSupported = oldSupported
		trafficBudgetCounterReader = oldReader
		corePtr, mieruPtr, masquePtr = oldCore, oldMieru, oldMasque
		trafficBudgetBlocked.Store(false)
		trafficBudgetRuntimeState.Store(0)
	})

	settings := &SettingService{}
	for key, value := range map[string]string{
		"trafficBudgetEnabled": "true", "trafficBudgetLimitBytes": "500000000000",
		"trafficBudgetReserveBytes": "50000000000", "trafficBudgetAccountingMode": "tx",
	} {
		if err := settings.saveSetting(key, value); err != nil {
			t.Fatal(err)
		}
	}

	status := GetTrafficBudgetService().GetStatus()
	if !status.Blocked || status.Level != "error" || !IsTrafficBudgetBlocked() {
		t.Fatalf("counter failure did not fail closed: %#v", status)
	}
}

func TestTrafficBudgetRetriesFailedTransitions(t *testing.T) {
	oldStop, oldRestore := trafficBudgetStopDataPlane, trafficBudgetRestoreDataPlane
	trafficBudgetBlocked.Store(false)
	trafficBudgetRuntimeState.Store(0)
	stopCalls, restoreCalls := 0, 0
	trafficBudgetStopDataPlane = func() error {
		stopCalls++
		if stopCalls == 1 {
			return errors.New("stop failed")
		}
		return nil
	}
	trafficBudgetRestoreDataPlane = func() error {
		restoreCalls++
		if restoreCalls == 1 {
			return errors.New("restore failed")
		}
		return nil
	}
	t.Cleanup(func() {
		trafficBudgetStopDataPlane, trafficBudgetRestoreDataPlane = oldStop, oldRestore
		trafficBudgetBlocked.Store(false)
		trafficBudgetRuntimeState.Store(0)
	})
	service := &TrafficBudgetService{}
	status := TrafficBudgetStatus{Enabled: true, Supported: true, Level: "blocked"}
	if err := service.finishTrafficBudgetStatus(status, true); err == nil {
		t.Fatal("expected first stop transition to fail")
	}
	if err := service.finishTrafficBudgetStatus(status, true); err != nil || stopCalls != 2 || trafficBudgetRuntimeState.Load() != 1 {
		t.Fatalf("blocked transition was not retried: err=%v calls=%d state=%d", err, stopCalls, trafficBudgetRuntimeState.Load())
	}

	status.Level = "normal"
	if err := service.finishTrafficBudgetStatus(status, false); err == nil {
		t.Fatal("expected first restore transition to fail")
	}
	if err := service.finishTrafficBudgetStatus(status, false); err != nil || restoreCalls != 2 || trafficBudgetRuntimeState.Load() != 0 {
		t.Fatalf("restore transition was not retried: err=%v calls=%d state=%d", err, restoreCalls, trafficBudgetRuntimeState.Load())
	}
}
