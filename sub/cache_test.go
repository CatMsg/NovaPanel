package sub

import (
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/service"
)

func TestSubscriptionResultCacheBoundsEntriesAndBytes(t *testing.T) {
	cache := newSubscriptionResultCache()
	base := time.Date(2026, time.December, 3, 12, 0, 0, 0, time.UTC)
	for i := 0; i < subCacheMaxEntries+10; i++ {
		cache.store("host-"+strings.Repeat("x", i%3)+strconv.Itoa(i), "small", nil, 1, base.Add(time.Duration(i)*time.Nanosecond))
	}
	if len(cache.entries) > subCacheMaxEntries || cache.bytes > subCacheMaxBytes {
		t.Fatalf("entry cap exceeded: entries=%d bytes=%d", len(cache.entries), cache.bytes)
	}
	if body, _, ok := cache.get("host-xx"+strconv.Itoa(subCacheMaxEntries+9), 1, base.Add(time.Second), true); !ok || *body != "small" {
		t.Fatal("most recent entry was not retained after entry-cap eviction")
	}

	cache = newSubscriptionResultCache()
	largeBody := strings.Repeat("x", 1<<20)
	for i := 0; i < 40; i++ {
		cache.store("entry-"+strconv.Itoa(i), largeBody, nil, 1, base.Add(time.Duration(i)*time.Nanosecond))
	}
	if len(cache.entries) > subCacheMaxEntries || cache.bytes > subCacheMaxBytes {
		t.Fatalf("byte cap exceeded: entries=%d bytes=%d", len(cache.entries), cache.bytes)
	}
	if _, _, ok := cache.get("entry-39", 1, base.Add(time.Second), true); !ok {
		t.Fatal("most recent entry was not retained after byte-cap eviction")
	}
}

func TestSubscriptionResultCacheSkipsOversizedEntriesAndPrunesStaleEntries(t *testing.T) {
	cache := newSubscriptionResultCache()
	now := time.Date(2026, time.December, 3, 12, 0, 0, 0, time.UTC)
	cache.store("old", "cached", nil, 1, now)
	cache.store("stale-version", "cached", nil, 1, now)
	cache.store("too-large", strings.Repeat("x", subCacheMaxEntryBytes), nil, 1, now)
	if _, _, ok := cache.get("too-large", 1, now, true); ok {
		t.Fatal("oversized subscription was cached")
	}
	if _, _, ok := cache.get("old", 2, now.Add(time.Second), true); ok {
		t.Fatal("entry from an old configuration version was returned")
	}
	if _, exists := cache.entries["old"]; exists {
		t.Fatal("stale entry was not removed on lookup")
	}
	if _, _, ok := cache.get("stale-version", 1, now.Add(subCacheTTL), true); ok {
		t.Fatal("expired entry was returned")
	}
	if _, exists := cache.entries["stale-version"]; exists {
		t.Fatal("expired entry was not removed on lookup")
	}
	if cache.bytes != 0 || len(cache.entries) != 0 {
		t.Fatalf("stale cache accounting did not return to zero: entries=%d bytes=%d", len(cache.entries), cache.bytes)
	}
}

func TestOlderSubscriptionReadDoesNotEvictNewerCacheEntry(t *testing.T) {
	cache := newSubscriptionResultCache()
	now := time.Date(2026, time.December, 3, 12, 0, 0, 0, time.UTC)
	cache.store("user", "new configuration", nil, 2, now)
	if _, _, ok := cache.get("user", 1, now, true); ok {
		t.Fatal("older request unexpectedly used a newer cache entry")
	}
	cache.store("user", "old configuration", nil, 1, now)
	if body, _, ok := cache.get("user", 2, now, true); !ok || *body != "new configuration" {
		t.Fatalf("older result replaced the newer entry: body=%v ok=%v", body, ok)
	}
}

func TestSubscriptionCacheRejectsResultGeneratedBeforeConfigSave(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "subscription-cache-version.db")); err != nil {
		t.Fatalf("initialize temporary database: %v", err)
	}
	if _, err := (&service.SettingService{}).GetAllSetting(); err != nil {
		t.Fatalf("initialize settings: %v", err)
	}
	readVersion := service.CurrentDataVersion()
	_, changed, err := (&service.ConfigService{}).Save(
		"settings", "edit", json.RawMessage(`{"subShowInfo":"false"}`), "", "test", "example.com",
	)
	if err != nil || !changed {
		t.Fatalf("save subscription setting: changed=%v err=%v", changed, err)
	}
	if service.CurrentDataVersion() == readVersion {
		t.Fatal("successful settings save did not advance the data version")
	}

	key := "plain:version-race-user:"
	storeCachedSubResultAtVersion(key, "stale subscription", nil, readVersion)
	if _, _, ok := getCachedSubResultAtVersion(key, service.CurrentDataVersion()); ok {
		t.Fatal("subscription generated against an old configuration was cached as current")
	}
}
