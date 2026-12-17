package service

import (
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/database/model"
	"github.com/CatMsg/NovaPanel/logger"
	"github.com/op/go-logging"
)

func TestValidateClientRateLimits(t *testing.T) {
	if err := validateClientRateLimits(&model.Client{UploadLimit: 125_000, DownloadLimit: 250_000}); err != nil {
		t.Fatalf("valid rate limits were rejected: %v", err)
	}
	if err := validateClientRateLimits(&model.Client{UploadLimit: -1}); err == nil {
		t.Fatal("negative upload limit was accepted")
	}
	if err := validateClientRateLimits(&model.Client{DownloadLimit: -1}); err == nil {
		t.Fatal("negative download limit was accepted")
	}
}

func TestNormalizeClientResetSchedule(t *testing.T) {
	location, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("load reset timezone: %v", err)
	}
	now := time.Date(2026, time.September, 18, 12, 0, 0, 0, location).Unix()

	client := model.Client{AutoReset: true, ResetDays: 30}
	if err := normalizeClientResetSchedule(&client, now, location); err != nil {
		t.Fatalf("normalize schedule: %v", err)
	}
	if want := time.Date(2026, time.October, 1, 0, 0, 0, 0, location).Unix(); client.NextReset != want {
		t.Fatalf("next reset = %d, want %d", client.NextReset, want)
	}

	client.DelayStart = true
	if err := normalizeClientResetSchedule(&client, now, location); err != nil {
		t.Fatalf("normalize delayed schedule: %v", err)
	}
	if client.NextReset != 0 {
		t.Fatalf("delayed client next reset = %d, want 0", client.NextReset)
	}

	client.DelayStart = false
	client.ResetDays = maxClientResetDays + 1
	if err := normalizeClientResetSchedule(&client, now, location); err != nil {
		t.Fatalf("legacy reset-days value should not affect monthly reset: %v", err)
	}
	if want := time.Date(2026, time.October, 1, 0, 0, 0, 0, location).Unix(); client.NextReset != want {
		t.Fatalf("legacy schedule = %d, want %d", client.NextReset, want)
	}

	client = model.Client{DelayStart: true, ResetDays: maxClientResetDays + 1}
	if err := normalizeClientResetSchedule(&client, now, location); err == nil {
		t.Fatal("excessive delayed-expiry period was accepted")
	}

	changed := true
	client = model.Client{Id: 1, AutoReset: true, NextReset: 0, ResetScheduleChanged: &changed}
	if err := normalizeClientResetSchedule(&client, now, location); err != nil {
		t.Fatalf("explicitly recalculating an existing schedule failed: %v", err)
	}
	if want := time.Date(2026, time.October, 1, 0, 0, 0, 0, location).Unix(); client.NextReset != want {
		t.Fatalf("recalculated next reset = %d, want %d", client.NextReset, want)
	}

	unchanged := false
	client = model.Client{Id: 1, AutoReset: true, NextReset: 0, ResetScheduleChanged: &unchanged}
	if err := normalizeClientResetSchedule(&client, now, location); err != nil {
		t.Fatalf("a missing existing schedule should be repaired: %v", err)
	}
	if want := time.Date(2026, time.October, 1, 0, 0, 0, 0, location).Unix(); client.NextReset != want {
		t.Fatalf("missing schedule recalculated to %d, want %d", client.NextReset, want)
	}

	client = model.Client{Id: 1, AutoReset: true, NextReset: now, ResetScheduleChanged: &unchanged}
	if err := normalizeClientResetSchedule(&client, now, location); err != nil {
		t.Fatalf("a nonzero legacy schedule should be repaired on save: %v", err)
	}
	if want := time.Date(2026, time.October, 1, 0, 0, 0, 0, location).Unix(); client.NextReset != want {
		t.Fatalf("legacy schedule recalculated to %d, want %d", client.NextReset, want)
	}
}

func TestNextClientMonthlyResetFollowsCalendarAndTimezone(t *testing.T) {
	location, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Fatalf("load reset timezone: %v", err)
	}
	tests := []struct {
		name string
		now  time.Time
		want time.Time
	}{
		{
			name: "mid month",
			now:  time.Date(2026, time.October, 14, 9, 30, 0, 0, location),
			want: time.Date(2026, time.November, 1, 0, 0, 0, 0, location),
		},
		{
			name: "exact reset boundary advances to next month",
			now:  time.Date(2026, time.November, 1, 0, 0, 0, 0, location),
			want: time.Date(2026, time.December, 1, 0, 0, 0, 0, location),
		},
		{
			name: "month end",
			now:  time.Date(2026, time.December, 31, 23, 59, 59, 0, location),
			want: time.Date(2027, time.January, 1, 0, 0, 0, 0, location),
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := nextClientMonthlyReset(test.now.Unix(), location)
			if got != test.want.Unix() {
				t.Fatalf("next reset = %s, want %s", time.Unix(got, 0).In(location), test.want)
			}
		})
	}
}

func TestResetClientsSkipsInvalidScheduleAndResetsDueUsage(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "client-reset.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}

	db := database.GetDB()
	now := int64(1_800_000_000)
	client := model.Client{
		Enable: true, Name: "reset-test", Config: json.RawMessage(`{}`), Inbounds: json.RawMessage(`[]`),
		Links: json.RawMessage(`[]`), AutoReset: true, ResetDays: 30,
		Up: 50, Down: 75, TotalUp: 100, TotalDown: 125,
	}
	if err := db.Create(&client).Error; err != nil {
		t.Fatalf("create client: %v", err)
	}

	svc := &ClientService{}
	if _, changed, err := svc.ResetClients(db, now); err != nil || changed {
		t.Fatalf("missing monthly schedule should be skipped, changed=%v err=%v", changed, err)
	}
	var stored model.Client
	if err := db.First(&stored, client.Id).Error; err != nil {
		t.Fatalf("load unchanged client: %v", err)
	}
	location, err := (&SettingService{}).getTimeLocationTx(db)
	if err != nil {
		t.Fatalf("get reset timezone: %v", err)
	}
	if stored.NextReset != 0 || stored.Up != 50 || stored.Down != 75 || stored.TotalUp != 100 || stored.TotalDown != 125 {
		t.Fatalf("invalid schedule handling changed client data: %+v", stored)
	}

	dueAt := nextClientMonthlyReset(now, location)
	if err := db.Model(&stored).Update("next_reset", dueAt).Error; err != nil {
		t.Fatalf("set valid reset schedule: %v", err)
	}
	if _, changed, err := svc.ResetClients(db, dueAt); err != nil || !changed {
		t.Fatalf("reset at due time: changed=%v err=%v", changed, err)
	}
	if err := db.First(&stored, client.Id).Error; err != nil {
		t.Fatalf("load reset client: %v", err)
	}
	if stored.Up != 0 || stored.Down != 0 || stored.TotalUp != 150 || stored.TotalDown != 200 {
		t.Fatalf("due reset did not roll usage into lifetime totals: up/down=%d/%d totals=%d/%d", stored.Up, stored.Down, stored.TotalUp, stored.TotalDown)
	}
	if stored.NextReset != nextClientMonthlyReset(dueAt, location) {
		t.Fatalf("following reset = %d, want next calendar month", stored.NextReset)
	}
}

func TestMonthlyResetDoesNotReenableManuallyDisabledClients(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "client-reset-manual-disable.db")); err != nil {
		t.Fatal(err)
	}
	db := database.GetDB()
	now := int64(1_800_000_000)
	location, err := (&SettingService{}).getTimeLocationTx(db)
	if err != nil {
		t.Fatal(err)
	}
	dueAt := nextClientMonthlyReset(now, location)
	manual := model.Client{
		Enable: false, ManualDisabled: true, Name: "manual-disable",
		Config: json.RawMessage(`{}`), Inbounds: json.RawMessage(`[41]`), Links: json.RawMessage(`[]`),
		AutoReset: true, NextReset: dueAt, Up: 12, Down: 18, TotalUp: 30, TotalDown: 40,
	}
	automaticallyDisabled := model.Client{
		Enable: false, Name: "quota-disable",
		Config: json.RawMessage(`{}`), Inbounds: json.RawMessage(`[42]`), Links: json.RawMessage(`[]`),
		AutoReset: true, NextReset: dueAt, Up: 13, Down: 17, TotalUp: 31, TotalDown: 41,
	}
	if err := db.Create(&[]model.Client{manual, automaticallyDisabled}).Error; err != nil {
		t.Fatal(err)
	}
	var reenabledInboundIDs []uint
	if reenabledInboundIDs, _, err = (&ClientService{}).ResetClients(db, dueAt); err != nil {
		t.Fatalf("reset due clients: %v", err)
	}
	if len(reenabledInboundIDs) != 1 || reenabledInboundIDs[0] != 42 {
		t.Fatalf("re-enabled client inbound IDs = %v, want only quota-disabled client [42]", reenabledInboundIDs)
	}
	var savedManual, savedAutomatic model.Client
	if err := db.Where("name = ?", manual.Name).First(&savedManual).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Where("name = ?", automaticallyDisabled.Name).First(&savedAutomatic).Error; err != nil {
		t.Fatal(err)
	}
	if savedManual.Enable || !savedManual.ManualDisabled {
		t.Fatalf("monthly reset changed manual disable state: enable=%v manual=%v", savedManual.Enable, savedManual.ManualDisabled)
	}
	if savedManual.Up != 0 || savedManual.Down != 0 || savedManual.TotalUp != 42 || savedManual.TotalDown != 58 {
		t.Fatalf("manual client's usage was not reset and archived: up/down=%d/%d total=%d/%d", savedManual.Up, savedManual.Down, savedManual.TotalUp, savedManual.TotalDown)
	}
	if !savedAutomatic.Enable || savedAutomatic.ManualDisabled || savedAutomatic.Up != 0 || savedAutomatic.Down != 0 {
		t.Fatalf("quota-disabled client was not restored normally: %+v", savedAutomatic)
	}
}

func TestClientSaveTracksManualDisableTransitions(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "client-save-manual-disable.db")); err != nil {
		t.Fatal(err)
	}
	db := database.GetDB()
	client := model.Client{
		Enable: true, Name: "manual-toggle", Config: json.RawMessage(`{}`),
		Inbounds: json.RawMessage(`[]`), Links: json.RawMessage(`[]`),
		AutoReset: true, NextReset: nextClientMonthlyReset(time.Now().Unix(), time.UTC),
	}
	if err := db.Create(&client).Error; err != nil {
		t.Fatal(err)
	}
	save := func(client model.Client) error {
		data, err := json.Marshal(client)
		if err != nil {
			return err
		}
		_, err = (&ClientService{}).Save(db, "edit", data, "")
		return err
	}
	client.Enable = false
	if err := save(client); err != nil {
		t.Fatalf("manually disable client: %v", err)
	}
	var saved model.Client
	if err := db.First(&saved, client.Id).Error; err != nil {
		t.Fatal(err)
	}
	if !saved.ManualDisabled {
		t.Fatal("manual disable was not recorded")
	}
	saved.Desc = "edited while disabled"
	if err := save(saved); err != nil {
		t.Fatalf("edit disabled client: %v", err)
	}
	if err := db.First(&saved, client.Id).Error; err != nil {
		t.Fatal(err)
	}
	if !saved.ManualDisabled {
		t.Fatal("unrelated edit cleared the manual disable state")
	}
	saved.Enable = true
	if err := save(saved); err != nil {
		t.Fatalf("manually re-enable client: %v", err)
	}
	if err := db.First(&saved, client.Id).Error; err != nil {
		t.Fatal(err)
	}
	if saved.ManualDisabled {
		t.Fatal("manual disable state remained after the client was re-enabled")
	}
}

func TestDepleteClientsAtExactQuotaAndExpiry(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "client-depletion-boundary.db")); err != nil {
		t.Fatal(err)
	}
	db := database.GetDB()
	const now = int64(1_800_000_000)
	clients := []model.Client{
		{Name: "at-quota", Volume: 100, Up: 40, Down: 60, Inbounds: json.RawMessage(`[11]`)},
		{Name: "at-expiry", Expiry: now, Inbounds: json.RawMessage(`[12]`)},
		{Name: "below-quota", Volume: 100, Up: 40, Down: 59, Expiry: now + 1},
		{Name: "unlimited", Up: 100},
	}
	for i := range clients {
		clients[i].Enable = true
	}
	if err := db.Create(&clients).Error; err != nil {
		t.Fatal(err)
	}
	svc := &ClientService{}
	ids, err := svc.depleteClientsAt(now)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 2 || !((ids[0] == 11 && ids[1] == 12) || (ids[0] == 12 && ids[1] == 11)) {
		t.Fatalf("inbounds to restart = %v, want 11 and 12", ids)
	}
	for _, client := range clients {
		var saved model.Client
		if err := db.First(&saved, client.Id).Error; err != nil {
			t.Fatal(err)
		}
		wantEnabled := client.Name == "below-quota" || client.Name == "unlimited"
		if saved.Enable != wantEnabled || saved.ManualDisabled {
			t.Errorf("%s: enable = %v, manual = %v, want %v and false", client.Name, saved.Enable, saved.ManualDisabled, wantEnabled)
		}
	}
	if ids, err := svc.depleteClientsAt(now); err != nil || len(ids) != 0 {
		t.Fatalf("repeated check: ids = %v, err = %v", ids, err)
	}
}

func TestDepleteClientsBatchesTwoThousandMonthlyResetsAndDisables(t *testing.T) {
	logger.InitLogger(logging.ERROR)
	if err := database.InitDB(filepath.Join(t.TempDir(), "client-reset-large-batch.db")); err != nil {
		t.Fatal(err)
	}
	db := database.GetDB()
	location, err := (&SettingService{}).getTimeLocationTx(db)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	dueAt := nextClientMonthlyReset(time.Now().AddDate(0, -2, 0).Unix(), location)
	if dueAt >= now {
		t.Fatalf("fixture monthly reset %d is not due before %d", dueAt, now)
	}
	monthly := make([]model.Client, 2000)
	depleted := make([]model.Client, 2000)
	for i := range monthly {
		monthly[i] = model.Client{
			Enable: true, Name: "monthly-" + strconv.Itoa(i), Config: json.RawMessage(`{}`),
			Inbounds: json.RawMessage(`[]`), Links: json.RawMessage(`[]`),
			AutoReset: true, NextReset: dueAt, Up: 2, TotalUp: 3,
		}
		depleted[i] = model.Client{
			Enable: true, Name: "depleted-" + strconv.Itoa(i), Config: json.RawMessage(`{}`),
			Inbounds: json.RawMessage(`[]`), Links: json.RawMessage(`[]`),
			Volume: 1, Up: 2,
		}
	}
	if err := db.CreateInBatches(&monthly, clientWriteBatchSize).Error; err != nil {
		t.Fatalf("create monthly clients: %v", err)
	}
	if err := db.CreateInBatches(&depleted, clientWriteBatchSize).Error; err != nil {
		t.Fatalf("create over-quota clients: %v", err)
	}
	if _, err := (&ClientService{}).DepleteClients(); err != nil {
		t.Fatalf("run reset and depletion jobs: %v", err)
	}
	var monthlyCount, depletedCount int64
	if err := db.Model(&model.Client{}).Where("name LIKE ? AND enable = true AND up = 0 AND next_reset > ?", "monthly-%", now).Count(&monthlyCount).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Client{}).Where("name LIKE ? AND enable = false", "depleted-%").Count(&depletedCount).Error; err != nil {
		t.Fatal(err)
	}
	if monthlyCount != int64(len(monthly)) || depletedCount != int64(len(depleted)) {
		t.Fatalf("large batch result: reset=%d/%d depleted=%d/%d", monthlyCount, len(monthly), depletedCount, len(depleted))
	}
	var disableChanges int64
	if err := db.Model(&model.Changes{}).Where("actor = ? AND action = ?", "DepleteJob", "disable").Count(&disableChanges).Error; err != nil {
		t.Fatal(err)
	}
	if disableChanges != int64(len(depleted)) {
		t.Fatalf("large batch depletion change records = %d, want %d", disableChanges, len(depleted))
	}
}

func TestInvalidMonthlyScheduleDoesNotBlockOtherQuotaEnforcement(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "invalid-schedule-quota.db")); err != nil {
		t.Fatal(err)
	}
	db := database.GetDB()
	invalid := model.Client{Enable: true, Name: "invalid", Config: json.RawMessage(`{}`), Inbounds: json.RawMessage(`[]`), Links: json.RawMessage(`[]`), AutoReset: true, NextReset: 0, Up: 20}
	exceeded := model.Client{Enable: true, Name: "exceeded", Config: json.RawMessage(`{}`), Inbounds: json.RawMessage(`[]`), Links: json.RawMessage(`[]`), Volume: 100, Up: 101}
	location, err := (&SettingService{}).getTimeLocationTx(db)
	if err != nil {
		t.Fatal(err)
	}
	due := model.Client{Enable: true, Name: "due", Config: json.RawMessage(`{}`), Inbounds: json.RawMessage(`[]`), Links: json.RawMessage(`[]`), AutoReset: true, NextReset: nextClientMonthlyReset(time.Now().AddDate(0, -2, 0).Unix(), location), Up: 30}
	if err := db.Create(&invalid).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&exceeded).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&due).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := (&ClientService{}).DepleteClients(); err != nil {
		t.Fatalf("quota enforcement blocked: %v", err)
	}
	if err := db.First(&invalid, invalid.Id).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&exceeded, exceeded.Id).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&due, due.Id).Error; err != nil {
		t.Fatal(err)
	}
	if invalid.Up != 20 || !invalid.Enable {
		t.Fatalf("invalid schedule was modified: %+v", invalid)
	}
	if exceeded.Enable {
		t.Fatal("over-quota user remained enabled")
	}
	if due.Up != 0 || due.TotalUp != 30 || due.NextReset <= time.Now().Unix() {
		t.Fatalf("due user did not reset correctly: %+v", due)
	}
}

func TestBulkClientEditRequiresExplicitReactivationAndLiveEligibility(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "client-bulk-enable.db")); err != nil {
		t.Fatal(err)
	}
	db := database.GetDB()
	clients := []model.Client{
		{Name: "manual", ManualDisabled: true},
		{Name: "exhausted", Volume: 100, Up: 40, Down: 60},
		{Name: "expired", Expiry: 1},
		{Name: "active", Enable: true},
		{Name: "reduced-quota", Enable: true, Volume: 200, Up: 40, Down: 60},
	}
	for i := range clients {
		clients[i].Inbounds = json.RawMessage(`[]`)
		clients[i].Config = json.RawMessage(`{}`)
		clients[i].Links = json.RawMessage(`[]`)
	}
	if err := db.Create(&clients).Error; err != nil {
		t.Fatal(err)
	}
	svc := &ClientService{}
	for _, reactivate := range []bool{false, true} {
		var edits []map[string]any
		for _, client := range clients {
			// Stale list values must not undo a suspension or the latest usage.
			volume := client.Volume
			if client.Name == "reduced-quota" {
				volume = 100
			}
			edits = append(edits, map[string]any{
				"id": client.Id, "name": client.Name, "inbounds": []uint{},
				"volume": volume, "expiry": client.Expiry, "uploadLimit": 125000,
				"enable": !client.Enable, "up": 0, "down": 0, "enableIfEligible": reactivate,
			})
		}
		data, err := json.Marshal(edits)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Save(db, "editbulk", data, ""); err != nil {
			t.Fatal(err)
		}
		for _, client := range clients {
			var saved model.Client
			if err := db.First(&saved, client.Id).Error; err != nil {
				t.Fatal(err)
			}
			wantEnabled := client.Name == "active" || (client.Name == "manual" && reactivate)
			wantManual := client.ManualDisabled && !reactivate
			if saved.Enable != wantEnabled || saved.ManualDisabled != wantManual || saved.UploadLimit != 125000 ||
				saved.Up != client.Up || saved.Down != client.Down {
				t.Errorf("%s with reactivate=%v: enable=%v manual=%v limit=%d usage=%d/%d", saved.Name, reactivate, saved.Enable, saved.ManualDisabled, saved.UploadLimit, saved.Up, saved.Down)
			}
		}
	}
}

func TestBulkClientEditPreservesTrafficAndResetState(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "client-editbulk.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}

	db := database.GetDB()
	client := model.Client{
		Enable: true, Name: "bulk-test", Config: json.RawMessage(`{}`), Inbounds: json.RawMessage(`[]`),
		Links: json.RawMessage(`[]`), AutoReset: true, ResetDays: 30, NextReset: 1_800_000_000,
		Up: 10, Down: 20, TotalUp: 30, TotalDown: 40,
	}
	if err := db.Create(&client).Error; err != nil {
		t.Fatalf("create client: %v", err)
	}

	svc := &ClientService{}
	clients, err := svc.GetAll()
	if err != nil || len(*clients) != 1 {
		t.Fatalf("load clients: count=%d err=%v", len(*clients), err)
	}
	(*clients)[0].Desc = "bulk edit applied"
	if err := db.Model(&model.Client{}).Where("id = ?", client.Id).Updates(map[string]interface{}{
		"up": 111, "down": 222, "total_up": 333, "total_down": 444,
		"auto_reset": true, "reset_days": 45, "next_reset": 1_900_000_000,
	}).Error; err != nil {
		t.Fatalf("update live counters and schedule: %v", err)
	}

	data, err := json.Marshal(*clients)
	if err != nil {
		t.Fatalf("marshal bulk clients: %v", err)
	}
	if _, err := svc.Save(db, "editbulk", data, ""); err != nil {
		t.Fatalf("bulk save: %v", err)
	}

	var stored model.Client
	if err := db.First(&stored, client.Id).Error; err != nil {
		t.Fatalf("load saved client: %v", err)
	}
	if stored.Desc != "bulk edit applied" {
		t.Fatalf("bulk edit did not apply description: %q", stored.Desc)
	}
	if stored.Up != 111 || stored.Down != 222 || stored.TotalUp != 333 || stored.TotalDown != 444 {
		t.Fatalf("bulk edit lost latest traffic counters: up/down=%d/%d totals=%d/%d", stored.Up, stored.Down, stored.TotalUp, stored.TotalDown)
	}
	if !stored.AutoReset || stored.ResetDays != 45 || stored.NextReset != 1_900_000_000 {
		t.Fatalf("bulk edit lost reset schedule: auto=%v days=%d next=%d", stored.AutoReset, stored.ResetDays, stored.NextReset)
	}
}

func TestClientEditPreservesLiveCountersAndUnchangedResetSchedule(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "client-edit-live.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}

	db := database.GetDB()
	resetLocation, err := (&SettingService{}).getTimeLocationTx(db)
	if err != nil {
		t.Fatalf("get reset timezone: %v", err)
	}
	nextReset := nextClientMonthlyReset(time.Now().Unix(), resetLocation)
	client := model.Client{
		Enable: true, Name: "edit-live-test", Config: json.RawMessage(`{}`), Inbounds: json.RawMessage(`[]`),
		Links: json.RawMessage(`[]`), AutoReset: true, ResetDays: 30, NextReset: nextReset,
		Up: 10, Down: 20, TotalUp: 30, TotalDown: 40,
	}
	if err := db.Create(&client).Error; err != nil {
		t.Fatalf("create client: %v", err)
	}
	var stale model.Client
	if err := db.First(&stale, client.Id).Error; err != nil {
		t.Fatalf("load edit snapshot: %v", err)
	}
	stale.Desc = "description updated"
	unchanged := false
	stale.ResetScheduleChanged = &unchanged
	if err := db.Model(&model.Client{}).Where("id = ?", client.Id).Updates(map[string]interface{}{
		"up": 111, "down": 222, "total_up": 333, "total_down": 444,
		"reset_days": 45, "next_reset": nextClientMonthlyReset(time.Unix(nextReset, 0).AddDate(0, 1, 0).Unix(), resetLocation),
	}).Error; err != nil {
		t.Fatalf("update live state: %v", err)
	}

	data, err := json.Marshal(stale)
	if err != nil {
		t.Fatalf("marshal client: %v", err)
	}
	if _, err := (&ClientService{}).Save(db, "edit", data, ""); err != nil {
		t.Fatalf("save client: %v", err)
	}

	var saved model.Client
	if err := db.First(&saved, client.Id).Error; err != nil {
		t.Fatalf("load saved client: %v", err)
	}
	if saved.Desc != "description updated" {
		t.Fatalf("edit did not update description: %q", saved.Desc)
	}
	if saved.Up != 111 || saved.Down != 222 || saved.TotalUp != 333 || saved.TotalDown != 444 {
		t.Fatalf("edit overwrote live counters: up/down=%d/%d totals=%d/%d", saved.Up, saved.Down, saved.TotalUp, saved.TotalDown)
	}
	wantNextReset := nextClientMonthlyReset(time.Unix(nextReset, 0).AddDate(0, 1, 0).Unix(), resetLocation)
	if saved.ResetDays != 45 || saved.NextReset != wantNextReset {
		t.Fatalf("edit did not preserve the current monthly schedule: days=%d next=%d want=%d", saved.ResetDays, saved.NextReset, wantNextReset)
	}
}

func TestClientEditCanExplicitlyRecalculateInvalidMonthlyReset(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "client-edit-recalculate-reset.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}
	db := database.GetDB()
	client := model.Client{
		Enable: true, Name: "edit-recalculate-reset-test", Config: json.RawMessage(`{}`), Inbounds: json.RawMessage(`[]`),
		Links: json.RawMessage(`[]`), AutoReset: true, ResetDays: 30, NextReset: 1_800_000_000,
		Up: 123, Down: 456, TotalUp: 789, TotalDown: 987,
	}
	if err := db.Create(&client).Error; err != nil {
		t.Fatalf("create client: %v", err)
	}
	if err := db.Model(&model.Client{}).Where("id = ?", client.Id).Update("next_reset", 0).Error; err != nil {
		t.Fatalf("mark reset schedule invalid: %v", err)
	}
	var edited model.Client
	if err := db.First(&edited, client.Id).Error; err != nil {
		t.Fatalf("load client: %v", err)
	}
	changed := true
	edited.ResetScheduleChanged = &changed
	data, err := json.Marshal(edited)
	if err != nil {
		t.Fatalf("marshal client: %v", err)
	}
	if _, err := (&ClientService{}).Save(db, "edit", data, ""); err != nil {
		t.Fatalf("save recalculated schedule: %v", err)
	}
	var saved model.Client
	if err := db.First(&saved, client.Id).Error; err != nil {
		t.Fatalf("load saved client: %v", err)
	}
	location, err := (&SettingService{}).getTimeLocationTx(db)
	if err != nil {
		t.Fatalf("get panel timezone: %v", err)
	}
	if saved.NextReset <= time.Now().Unix() || !isClientMonthlyReset(saved.NextReset, location) {
		t.Fatalf("recalculated reset is invalid or not in the future: %d", saved.NextReset)
	}
	if saved.Up != 123 || saved.Down != 456 || saved.TotalUp != 789 || saved.TotalDown != 987 {
		t.Fatalf("schedule repair changed traffic counters: up/down=%d/%d totals=%d/%d", saved.Up, saved.Down, saved.TotalUp, saved.TotalDown)
	}
}

func TestNewAutoResetClientCanBeEditedAfterMissingResetDate(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "client-new-reset-edit.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}
	db := database.GetDB()
	service := &ClientService{}
	client := model.Client{
		Enable: true, Name: "new-auto-reset-edit-test", Config: json.RawMessage(`{}`), Inbounds: json.RawMessage(`[]`),
		Links: json.RawMessage(`[]`), AutoReset: true, ResetDays: 30, Up: 123, Down: 456,
		TotalUp: 789, TotalDown: 987,
	}
	data, err := json.Marshal(client)
	if err != nil {
		t.Fatalf("marshal new client: %v", err)
	}
	if _, err := service.Save(db, "new", data, ""); err != nil {
		t.Fatalf("create auto-reset client: %v", err)
	}
	var created model.Client
	if err := db.Where("name = ?", client.Name).First(&created).Error; err != nil {
		t.Fatalf("load created client: %v", err)
	}
	location, err := (&SettingService{}).getTimeLocationTx(db)
	if err != nil {
		t.Fatalf("load panel timezone: %v", err)
	}
	if !isClientMonthlyReset(created.NextReset, location) || created.NextReset <= time.Now().Unix() {
		t.Fatalf("new client has invalid next reset: %d", created.NextReset)
	}

	// Reproduce a zero schedule left by an older create flow or imported record.
	if err := db.Model(&model.Client{}).Where("id = ?", created.Id).Update("next_reset", 0).Error; err != nil {
		t.Fatalf("clear next reset for regression: %v", err)
	}
	var edited model.Client
	if err := db.First(&edited, created.Id).Error; err != nil {
		t.Fatalf("load edit form data: %v", err)
	}
	unchanged := false
	edited.ResetScheduleChanged = &unchanged
	edited.Desc = "updated after creation"
	data, err = json.Marshal(edited)
	if err != nil {
		t.Fatalf("marshal edited client: %v", err)
	}
	if _, err := service.Save(db, "edit", data, ""); err != nil {
		t.Fatalf("edit auto-reset client with missing next reset: %v", err)
	}
	var saved model.Client
	if err := db.First(&saved, created.Id).Error; err != nil {
		t.Fatalf("load saved client: %v", err)
	}
	if !isClientMonthlyReset(saved.NextReset, location) || saved.NextReset <= time.Now().Unix() {
		t.Fatalf("edited client still has invalid next reset: %d", saved.NextReset)
	}
	if saved.Desc != "updated after creation" {
		t.Fatalf("edit was not saved: desc=%q", saved.Desc)
	}
	if saved.Up != 123 || saved.Down != 456 || saved.TotalUp != 789 || saved.TotalDown != 987 {
		t.Fatalf("repair changed usage counters: up/down=%d/%d total=%d/%d", saved.Up, saved.Down, saved.TotalUp, saved.TotalDown)
	}
}

func TestClientEditRepairsNonzeroResetDateAfterTimezoneChange(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "client-edit-timezone-reset.db")); err != nil {
		t.Fatal(err)
	}
	db := database.GetDB()
	service := &ClientService{}
	client := model.Client{
		Enable: true, Name: "timezone-reset-edit-test", Config: json.RawMessage(`{}`), Inbounds: json.RawMessage(`[]`),
		Links: json.RawMessage(`[]`), AutoReset: true, NextReset: time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC).Unix(),
		Up: 123, Down: 456, TotalUp: 789, TotalDown: 987,
	}
	if err := db.Create(&client).Error; err != nil {
		t.Fatalf("create client: %v", err)
	}
	var edited model.Client
	if err := db.First(&edited, client.Id).Error; err != nil {
		t.Fatalf("load client for edit: %v", err)
	}
	unchanged := false
	edited.ResetScheduleChanged = &unchanged
	edited.Desc = "edited after timezone change"
	data, err := json.Marshal(edited)
	if err != nil {
		t.Fatalf("marshal client: %v", err)
	}
	if _, err := service.Save(db, "edit", data, ""); err != nil {
		t.Fatalf("edit client with stale reset date: %v", err)
	}
	var saved model.Client
	if err := db.First(&saved, client.Id).Error; err != nil {
		t.Fatalf("load saved client: %v", err)
	}
	location, err := (&SettingService{}).getTimeLocationTx(db)
	if err != nil {
		t.Fatalf("load panel timezone: %v", err)
	}
	if !isClientMonthlyReset(saved.NextReset, location) || saved.NextReset <= time.Now().Unix() {
		t.Fatalf("saved reset is not the next panel-month boundary: %d", saved.NextReset)
	}
	if saved.Desc != "edited after timezone change" {
		t.Fatalf("edit was not persisted: desc=%q", saved.Desc)
	}
	if saved.Up != 123 || saved.Down != 456 || saved.TotalUp != 789 || saved.TotalDown != 987 {
		t.Fatalf("schedule repair changed traffic counters: up/down=%d/%d totals=%d/%d", saved.Up, saved.Down, saved.TotalUp, saved.TotalDown)
	}
}

func TestGetClientRepairsMissingAutoResetDateForEditWithoutWriting(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "client-reset-detail.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}

	db := database.GetDB()
	location, err := (&SettingService{}).GetTimeLocation()
	if err != nil {
		t.Fatalf("load panel timezone: %v", err)
	}
	clientsToSeed := []model.Client{
		{
			Enable: true, Name: "legacy-auto-reset-missing", Config: json.RawMessage(`{}`),
			Inbounds: json.RawMessage(`[]`), Links: json.RawMessage(`[]`),
			AutoReset: true, ResetDays: 30, NextReset: 0,
		},
		{
			Enable: true, Name: "legacy-auto-reset-malformed", Config: json.RawMessage(`{}`),
			Inbounds: json.RawMessage(`[]`), Links: json.RawMessage(`[]`),
			AutoReset: true, ResetDays: 30,
			NextReset: nextClientMonthlyReset(time.Now().Unix(), location) + int64((24 * time.Hour).Seconds()),
		},
	}
	for i := range clientsToSeed {
		if err := db.Create(&clientsToSeed[i]).Error; err != nil {
			t.Fatalf("create legacy client %d: %v", i, err)
		}
	}

	ids := []string{strconv.FormatUint(uint64(clientsToSeed[0].Id), 10), strconv.FormatUint(uint64(clientsToSeed[1].Id), 10)}
	clients, err := (&ClientService{}).Get(strings.Join(ids, ","))
	if err != nil {
		t.Fatalf("load clients for edit: %v", err)
	}
	if len(*clients) != len(clientsToSeed) {
		t.Fatalf("loaded %d clients, want %d", len(*clients), len(clientsToSeed))
	}
	for _, loaded := range *clients {
		resetAt := time.Unix(loaded.NextReset, 0).In(location)
		if loaded.NextReset <= time.Now().Unix() || resetAt.Day() != 1 || resetAt.Hour() != 0 || resetAt.Minute() != 0 || resetAt.Second() != 0 {
			t.Fatalf("edit response for %q has invalid next reset: %d (%s)", loaded.Name, loaded.NextReset, resetAt)
		}
	}

	for _, original := range clientsToSeed {
		var stored model.Client
		if err := db.First(&stored, original.Id).Error; err != nil {
			t.Fatalf("reload stored client %d: %v", original.Id, err)
		}
		if stored.NextReset != original.NextReset {
			t.Fatalf("GET changed client %q schedule: got %d, want %d", original.Name, stored.NextReset, original.NextReset)
		}
	}
}

func TestGetClientWithoutAutoResetDoesNotDependOnPanelTimezone(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "client-edit-invalid-timezone.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}
	db := database.GetDB()
	client := model.Client{
		Enable: true, Name: "no-reset-timezone-independent", Config: json.RawMessage(`{}`),
		Inbounds: json.RawMessage(`[]`), Links: json.RawMessage(`[]`), AutoReset: false,
	}
	if err := db.Create(&client).Error; err != nil {
		t.Fatalf("create client: %v", err)
	}
	if err := db.Create(&model.Setting{Key: "timeLocation", Value: "Not/A_Timezone"}).Error; err != nil {
		t.Fatalf("seed invalid timezone: %v", err)
	}
	clients, err := (&ClientService{}).Get(strconv.FormatUint(uint64(client.Id), 10))
	if err != nil {
		t.Fatalf("load client without auto reset: %v", err)
	}
	if len(*clients) != 1 || (*clients)[0].Id != client.Id {
		t.Fatalf("loaded clients = %#v, want the requested client", *clients)
	}
}

func TestNewClientCanEnableMonthlyResetDuringFirstEdit(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "client-enable-reset-first-edit.db")); err != nil {
		t.Fatal(err)
	}
	db := database.GetDB()
	service := &ClientService{}
	client := model.Client{
		Enable: true, Name: "enable-reset-first-edit-test", Config: json.RawMessage(`{}`), Inbounds: json.RawMessage(`[]`),
		Links: json.RawMessage(`[]`), Up: 23, Down: 45, TotalUp: 67, TotalDown: 89,
	}
	data, err := json.Marshal(client)
	if err != nil {
		t.Fatalf("marshal new client: %v", err)
	}
	if _, err := service.Save(db, "new", data, ""); err != nil {
		t.Fatalf("create client: %v", err)
	}
	var edited model.Client
	if err := db.Where("name = ?", client.Name).First(&edited).Error; err != nil {
		t.Fatalf("load client for first edit: %v", err)
	}
	enabled := true
	edited.AutoReset = true
	edited.ResetScheduleChanged = &enabled
	data, err = json.Marshal(edited)
	if err != nil {
		t.Fatalf("marshal edited client: %v", err)
	}
	if _, err := service.Save(db, "edit", data, ""); err != nil {
		t.Fatalf("enable monthly reset on first edit: %v", err)
	}
	var saved model.Client
	if err := db.First(&saved, edited.Id).Error; err != nil {
		t.Fatalf("load updated client: %v", err)
	}
	location, err := (&SettingService{}).getTimeLocationTx(db)
	if err != nil {
		t.Fatalf("load panel timezone: %v", err)
	}
	if saved.NextReset <= time.Now().Unix() || !isClientMonthlyReset(saved.NextReset, location) {
		t.Fatalf("monthly reset was not scheduled at the next month boundary: %d", saved.NextReset)
	}
	if saved.Up != 23 || saved.Down != 45 || saved.TotalUp != 67 || saved.TotalDown != 89 {
		t.Fatalf("enabling reset changed traffic counters: up/down=%d/%d totals=%d/%d", saved.Up, saved.Down, saved.TotalUp, saved.TotalDown)
	}
}

func TestManualUsageResetUsesLatestCountersAndAllowsScheduleChange(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "client-manual-reset.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}

	db := database.GetDB()
	resetLocation, err := (&SettingService{}).getTimeLocationTx(db)
	if err != nil {
		t.Fatalf("get reset timezone: %v", err)
	}
	initialNextReset := nextClientMonthlyReset(time.Now().Unix(), resetLocation)
	client := model.Client{
		Enable: true, Name: "manual-reset-test", Config: json.RawMessage(`{}`), Inbounds: json.RawMessage(`[]`),
		Links: json.RawMessage(`[]`), AutoReset: true, ResetDays: 30, NextReset: initialNextReset,
		Up: 10, Down: 20, TotalUp: 30, TotalDown: 40,
	}
	if err := db.Create(&client).Error; err != nil {
		t.Fatalf("create client: %v", err)
	}
	var edited model.Client
	if err := db.First(&edited, client.Id).Error; err != nil {
		t.Fatalf("load edit snapshot: %v", err)
	}
	edited.ResetDays = 35
	edited.NextReset = nextClientMonthlyReset(time.Unix(initialNextReset, 0).AddDate(0, 1, 0).Unix(), resetLocation)
	changed := true
	edited.ResetScheduleChanged = &changed
	edited.ResetUsage = true
	if err := db.Model(&model.Client{}).Where("id = ?", client.Id).Updates(map[string]interface{}{
		"up": 111, "down": 222, "total_up": 333, "total_down": 444,
	}).Error; err != nil {
		t.Fatalf("update live counters: %v", err)
	}

	data, err := json.Marshal(edited)
	if err != nil {
		t.Fatalf("marshal client: %v", err)
	}
	if _, err := (&ClientService{}).Save(db, "edit", data, ""); err != nil {
		t.Fatalf("save manual reset: %v", err)
	}

	var saved model.Client
	if err := db.First(&saved, client.Id).Error; err != nil {
		t.Fatalf("load saved client: %v", err)
	}
	if saved.Up != 0 || saved.Down != 0 || saved.TotalUp != 444 || saved.TotalDown != 666 {
		t.Fatalf("manual reset failed to archive current usage: up/down=%d/%d totals=%d/%d", saved.Up, saved.Down, saved.TotalUp, saved.TotalDown)
	}
	if saved.ResetDays != 35 || saved.NextReset != edited.NextReset {
		t.Fatalf("requested monthly schedule was not preserved: days=%d next=%d want=%d", saved.ResetDays, saved.NextReset, edited.NextReset)
	}
}

func TestUpdateLinksWithFixedInboundsUsesEachClientsOwnInbounds(t *testing.T) {
	workDir := t.TempDir()
	if err := database.InitDB(filepath.Join(workDir, "client-links.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}

	db := database.GetDB()
	inboundA := model.Inbound{
		Type:  "socks",
		Tag:   "socks-a",
		Addrs: json.RawMessage(`[]`),
		Options: json.RawMessage(`{
			"listen_port": 1080
		}`),
	}
	inboundB := model.Inbound{
		Type:  "socks",
		Tag:   "socks-b",
		Addrs: json.RawMessage(`[]`),
		Options: json.RawMessage(`{
			"listen_port": 2080
		}`),
	}
	if err := db.Create(&inboundA).Error; err != nil {
		t.Fatalf("create inboundA: %v", err)
	}
	if err := db.Create(&inboundB).Error; err != nil {
		t.Fatalf("create inboundB: %v", err)
	}

	clientA := &model.Client{
		Name: "client-a",
		Config: json.RawMessage(`{
			"socks": {
				"username": "user-a",
				"password": "pass-a"
			}
		}`),
		Inbounds: json.RawMessage(`[1]`),
		Links: json.RawMessage(`[
			{"remark":"remote-a","type":"remote","uri":"remote://a"}
		]`),
	}
	clientB := &model.Client{
		Name: "client-b",
		Config: json.RawMessage(`{
			"socks": {
				"username": "user-b",
				"password": "pass-b"
			}
		}`),
		Inbounds: json.RawMessage(`[2]`),
		Links: json.RawMessage(`[
			{"remark":"remote-b","type":"remote","uri":"remote://b"}
		]`),
	}

	svc := &ClientService{}
	if err := svc.updateLinksWithFixedInbounds(db, []*model.Client{clientA, clientB}, "panel.example.com"); err != nil {
		t.Fatalf("update links: %v", err)
	}

	linksA, err := decodeClientLinks(clientA.Links)
	if err != nil {
		t.Fatalf("decode linksA: %v", err)
	}
	linksB, err := decodeClientLinks(clientB.Links)
	if err != nil {
		t.Fatalf("decode linksB: %v", err)
	}

	if !hasLinkRemarkAndURI(linksA, "socks-a", "socks5://user-a:pass-a@panel.example.com:1080") {
		t.Fatalf("clientA missing local link for its own inbound: %#v", linksA)
	}
	if hasLinkRemark(linksA, "socks-b") {
		t.Fatalf("clientA should not get clientB inbound links: %#v", linksA)
	}
	if !hasLinkRemarkAndURI(linksB, "socks-b", "socks5://user-b:pass-b@panel.example.com:2080") {
		t.Fatalf("clientB missing local link for its own inbound: %#v", linksB)
	}
	if hasLinkRemark(linksB, "socks-a") {
		t.Fatalf("clientB should not get clientA inbound links: %#v", linksB)
	}
	if !hasLinkRemarkAndURI(linksA, "remote-a", "remote://a") || !hasLinkRemarkAndURI(linksB, "remote-b", "remote://b") {
		t.Fatalf("non-local links should be preserved: linksA=%#v linksB=%#v", linksA, linksB)
	}
}

func TestUpdateLinksWithFixedInboundsKeepsOnlyNonLocalWhenNoInbounds(t *testing.T) {
	workDir := t.TempDir()
	if err := database.InitDB(filepath.Join(workDir, "client-no-inbounds.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}

	client := &model.Client{
		Name:     "client-no-local",
		Config:   json.RawMessage(`{"socks":{"username":"user","password":"pass"}}`),
		Inbounds: json.RawMessage(`[]`),
		Links: json.RawMessage(`[
			{"remark":"local-old","type":"local","uri":"socks5://old"},
			{"remark":"remote-keep","type":"remote","uri":"remote://keep"}
		]`),
	}

	svc := &ClientService{}
	if err := svc.updateLinksWithFixedInbounds(database.GetDB(), []*model.Client{client}, "panel.example.com"); err != nil {
		t.Fatalf("update links: %v", err)
	}

	links, err := decodeClientLinks(client.Links)
	if err != nil {
		t.Fatalf("decode links: %v", err)
	}
	if len(links) != 1 || links[0]["remark"] != "remote-keep" || links[0]["uri"] != "remote://keep" {
		t.Fatalf("expected only non-local links to remain: %#v", links)
	}
}

func TestUpdateClientsOnInboundAddRebuildsAllLocalLinksPerClient(t *testing.T) {
	workDir := t.TempDir()
	if err := database.InitDB(filepath.Join(workDir, "client-inbound-add.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}

	db := database.GetDB()
	inboundA := model.Inbound{
		Type:  "socks",
		Tag:   "socks-a",
		Addrs: json.RawMessage(`[]`),
		Options: json.RawMessage(`{
			"listen_port": 1080
		}`),
	}
	inboundB := model.Inbound{
		Type:  "socks",
		Tag:   "socks-b",
		Addrs: json.RawMessage(`[]`),
		Options: json.RawMessage(`{
			"listen_port": 2080
		}`),
	}
	if err := db.Create(&inboundA).Error; err != nil {
		t.Fatalf("create inboundA: %v", err)
	}
	if err := db.Create(&inboundB).Error; err != nil {
		t.Fatalf("create inboundB: %v", err)
	}
	clientInboundIDs, err := encodeClientInboundIDs([]uint{inboundA.Id})
	if err != nil {
		t.Fatalf("encode client inbound ids: %v", err)
	}

	client := model.Client{
		Name: "client-a",
		Config: json.RawMessage(`{
			"socks": {
				"username": "user-a",
				"password": "pass-a"
			}
		}`),
		Inbounds: clientInboundIDs,
		Links: json.RawMessage(`[
			{"remark":"remote-a","type":"remote","uri":"remote://a"}
		]`),
	}
	if err := db.Create(&client).Error; err != nil {
		t.Fatalf("create client: %v", err)
	}

	svc := &ClientService{}
	if err := svc.UpdateClientsOnInboundAdd(db, "1", inboundB.Id, "panel.example.com"); err != nil {
		t.Fatalf("update clients on inbound add: %v", err)
	}

	var updated model.Client
	if err := db.First(&updated, client.Id).Error; err != nil {
		t.Fatalf("load updated client: %v", err)
	}
	links, err := decodeClientLinks(updated.Links)
	if err != nil {
		t.Fatalf("decode links: %v", err)
	}
	if !hasLinkRemark(links, "socks-a") || !hasLinkRemark(links, "socks-b") {
		t.Fatalf("expected both local links after inbound add: %#v", links)
	}
	if !hasLinkRemarkAndURI(links, "remote-a", "remote://a") {
		t.Fatalf("expected remote links preserved after inbound add: %#v", links)
	}
}

func TestUpdateClientsOnInboundDeleteRebuildsRemainingLocalLinks(t *testing.T) {
	workDir := t.TempDir()
	if err := database.InitDB(filepath.Join(workDir, "client-inbound-delete.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}

	db := database.GetDB()
	inboundA := model.Inbound{
		Type:  "socks",
		Tag:   "socks-a",
		Addrs: json.RawMessage(`[]`),
		Options: json.RawMessage(`{
			"listen_port": 1080
		}`),
	}
	inboundB := model.Inbound{
		Type:  "socks",
		Tag:   "socks-b",
		Addrs: json.RawMessage(`[]`),
		Options: json.RawMessage(`{
			"listen_port": 2080
		}`),
	}
	if err := db.Create(&inboundA).Error; err != nil {
		t.Fatalf("create inboundA: %v", err)
	}
	if err := db.Create(&inboundB).Error; err != nil {
		t.Fatalf("create inboundB: %v", err)
	}
	clientInboundIDs, err := encodeClientInboundIDs([]uint{inboundA.Id, inboundB.Id})
	if err != nil {
		t.Fatalf("encode client inbound ids: %v", err)
	}

	client := model.Client{
		Name: "client-a",
		Config: json.RawMessage(`{
			"socks": {
				"username": "user-a",
				"password": "pass-a"
			}
		}`),
		Inbounds: clientInboundIDs,
		Links: json.RawMessage(`[
			{"remark":"remote-a","type":"remote","uri":"remote://a"}
		]`),
	}
	if err := db.Create(&client).Error; err != nil {
		t.Fatalf("create client: %v", err)
	}
	if err := (&ClientService{}).updateLinksWithFixedInbounds(db, []*model.Client{&client}, "panel.example.com"); err != nil {
		t.Fatalf("prime local links: %v", err)
	}
	if err := db.Save(&client).Error; err != nil {
		t.Fatalf("persist primed client: %v", err)
	}

	svc := &ClientService{}
	if err := svc.UpdateClientsOnInboundDelete(db, inboundA.Id, inboundA.Tag); err != nil {
		t.Fatalf("update clients on inbound delete: %v", err)
	}

	var updated model.Client
	if err := db.First(&updated, client.Id).Error; err != nil {
		t.Fatalf("load updated client: %v", err)
	}
	links, err := decodeClientLinks(updated.Links)
	if err != nil {
		t.Fatalf("decode links: %v", err)
	}
	if hasLinkRemark(links, "socks-a") {
		t.Fatalf("expected deleted inbound local links removed: %#v", links)
	}
	if !hasLinkRemark(links, "socks-b") {
		t.Fatalf("expected remaining inbound local links preserved: %#v", links)
	}
	if !hasLinkRemarkAndURI(links, "remote-a", "remote://a") {
		t.Fatalf("expected remote links preserved after inbound delete: %#v", links)
	}
}

func hasLinkRemark(links []map[string]string, remark string) bool {
	for _, link := range links {
		if link["remark"] == remark {
			return true
		}
	}
	return false
}

func hasLinkRemarkAndURI(links []map[string]string, remark string, uriPrefix string) bool {
	for _, link := range links {
		if link["remark"] == remark && strings.HasPrefix(link["uri"], uriPrefix) {
			return true
		}
	}
	return false
}
