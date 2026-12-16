package service

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/database/model"
)

func TestStatsBatchAcknowledgesOnlyAfterTransactionCommit(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "stats-persist.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })

	if err := database.GetDB().Exec(`CREATE TRIGGER reject_stats BEFORE INSERT ON stats BEGIN SELECT RAISE(ABORT, 'injected stats write failure'); END`).Error; err != nil {
		t.Fatal(err)
	}
	batch := []model.Stats{{Resource: "user", Tag: "alice", Direction: true, Traffic: 42}}
	acknowledged := false
	if err := persistStatsBatch(batch, true, func() { acknowledged = true }); err == nil {
		t.Fatal("batch persistence succeeded despite the injected database failure")
	}
	if acknowledged {
		t.Fatal("failed transaction acknowledged the traffic snapshot")
	}

	if err := database.GetDB().Exec("DROP TRIGGER reject_stats").Error; err != nil {
		t.Fatal(err)
	}
	if err := persistStatsBatch(batch, true, func() { acknowledged = true }); err != nil {
		t.Fatalf("persist retained batch after recovery: %v", err)
	}
	if !acknowledged {
		t.Fatal("successful transaction did not acknowledge the traffic snapshot")
	}
	var count int64
	if err := database.GetDB().Model(&model.Stats{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("persisted stats rows = %d, want 1", count)
	}
}

func TestPersistStatsBatchChunksLargeInsert(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "stats-large-batch.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })

	const recordCount = 6600
	records := make([]model.Stats, recordCount)
	for i := range records {
		records[i] = model.Stats{
			DateTime: int64(i + 1), Resource: "inbound", Tag: "large-batch", Direction: true, Traffic: 1,
		}
	}
	acknowledged := false
	if err := persistStatsBatch(records, true, func() { acknowledged = true }); err != nil {
		t.Fatalf("persist large stats batch: %v", err)
	}
	if !acknowledged {
		t.Fatal("successful chunked stats transaction was not acknowledged")
	}
	var count int64
	if err := database.GetDB().Model(&model.Stats{}).Where("tag = ?", "large-batch").Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != recordCount {
		t.Fatalf("persisted stats rows = %d, want %d", count, recordCount)
	}
}

func TestPendingStatsBatchSurvivesWriteFailureAndRetriesOnce(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "stats-pending.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })

	statsSaveMu.Lock()
	previousPending := pendingStats
	previousOnlines := *onlineResources
	pendingStats = nil
	statsSaveMu.Unlock()
	t.Cleanup(func() {
		statsSaveMu.Lock()
		pendingStats = previousPending
		statsSaveMu.Unlock()
		onlineResourcesMu.Lock()
		*onlineResources = previousOnlines
		onlineResourcesMu.Unlock()
	})

	client := model.Client{Name: "alice"}
	if err := database.GetDB().Create(&client).Error; err != nil {
		t.Fatal(err)
	}
	if err := database.GetDB().Exec(`CREATE TRIGGER reject_stats BEFORE INSERT ON stats BEGIN SELECT RAISE(ABORT, 'injected stats write failure'); END`).Error; err != nil {
		t.Fatal(err)
	}
	acknowledged := 0
	refreshCalls := 0
	batch := &pendingStatsBatch{
		refresh: func() []model.Stats {
			refreshCalls++
			return []model.Stats{{Resource: "user", Tag: "alice", Direction: true, Traffic: int64(41 + refreshCalls)}}
		},
		onlines:       onlines{User: []string{"alice"}},
		enableTraffic: true,
		acknowledge:   func() { acknowledged++ },
	}

	statsSaveMu.Lock()
	pendingStats = batch
	statsSaveMu.Unlock()
	firstErr := (&StatsService{}).SaveStats(false)
	statsSaveMu.Lock()
	retained := pendingStats
	statsSaveMu.Unlock()
	if firstErr == nil {
		t.Fatal("pending batch persisted despite the injected database failure")
	}
	if retained != batch || acknowledged != 0 {
		t.Fatalf("failed write state: retained=%v acknowledged=%d", retained == batch, acknowledged)
	}
	var stored model.Client
	if err := database.GetDB().First(&stored, client.Id).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Up != 0 {
		t.Fatalf("failed transaction partially changed user traffic: up=%d", stored.Up)
	}
	var count int64
	if err := database.GetDB().Model(&model.Stats{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("failed transaction created %d history rows", count)
	}

	if err := database.GetDB().Exec("DROP TRIGGER reject_stats").Error; err != nil {
		t.Fatal(err)
	}
	secondErr := (&StatsService{}).SaveStats(false)
	statsSaveMu.Lock()
	cleared := pendingStats == nil
	statsSaveMu.Unlock()
	if secondErr != nil {
		t.Fatalf("retry retained batch after database recovery: %v", secondErr)
	}
	if !cleared || acknowledged != 1 {
		t.Fatalf("successful retry state: cleared=%v acknowledged=%d", cleared, acknowledged)
	}
	if err := database.GetDB().First(&stored, client.Id).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Up != 43 {
		t.Fatalf("retried user traffic = %d, want refreshed value 43", stored.Up)
	}
	if err := database.GetDB().Model(&model.Stats{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("retried history rows = %d, want exactly 1", count)
	}
	if refreshCalls != 2 {
		t.Fatalf("pending snapshot refresh calls = %d, want 2", refreshCalls)
	}
	if acknowledged != 1 {
		t.Fatalf("batch acknowledged more than once: %d", acknowledged)
	}
	onlineResourcesMu.RLock()
	defer onlineResourcesMu.RUnlock()
	if len(onlineResources.User) != 1 || onlineResources.User[0] != "alice" {
		t.Fatalf("successful retry did not publish sampled online users: %+v", *onlineResources)
	}
}

func TestGetStatsDownsamplesInDatabase(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "stats.db")); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	stats := make([]model.Stats, 0, 240)
	for index := 0; index < 120; index++ {
		for _, direction := range []bool{false, true} {
			stats = append(stats, model.Stats{
				DateTime:  now - int64(120-index),
				Resource:  "inbound",
				Tag:       "test-inbound",
				Direction: direction,
				Traffic:   int64(index + 1),
			})
		}
	}
	if err := database.GetDB().Create(&stats).Error; err != nil {
		t.Fatal(err)
	}

	result, err := (&StatsService{}).GetStats("inbound", "test-inbound", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(result) == 0 || len(result) > 60 {
		t.Fatalf("downsampled rows = %d, want 1..60", len(result))
	}
	for index, stat := range result {
		if stat.Traffic <= 0 {
			t.Fatalf("row %d traffic = %d, want positive average", index, stat.Traffic)
		}
		if index > 0 && stat.DateTime < result[index-1].DateTime {
			t.Fatalf("rows are not ordered at index %d", index)
		}
	}
}

func TestGetStatsReturnsSmallResultWithoutAggregation(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "small-stats.db")); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	stats := []model.Stats{
		{DateTime: now - 1, Resource: "user", Tag: "alice", Traffic: 7},
		{DateTime: now - 2, Resource: "user", Tag: "alice", Traffic: 3},
	}
	if err := database.GetDB().Create(&stats).Error; err != nil {
		t.Fatal(err)
	}

	result, err := (&StatsService{}).GetStats("user", "alice", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(result) != 2 || result[0].Traffic != 3 || result[1].Traffic != 7 {
		t.Fatalf("unexpected small result: %#v", result)
	}
}
