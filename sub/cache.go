package sub

import (
	"fmt"
	"sync"
	"time"

	"github.com/CatMsg/NovaPanel/service"
)

const (
	subCacheTTL           = 8 * time.Second
	subCacheMaxEntryBytes = 4 << 20
	subCacheMaxBytes      = 32 << 20
	subCacheMaxEntries    = 128
)

type cachedResult struct {
	expiresAt time.Time
	version   int64
	size      int
	body      string
	headers   []string
}

type subscriptionResultCache struct {
	mu      sync.Mutex
	entries map[string]cachedResult
	bytes   int
}

func newSubscriptionResultCache() *subscriptionResultCache {
	return &subscriptionResultCache{entries: make(map[string]cachedResult)}
}

var subResultCache = newSubscriptionResultCache()

type subscriptionSnapshot[T any] struct {
	Version int64
	Data    T
}

func readSubscriptionSnapshot[T any](read func() (T, error)) (subscriptionSnapshot[T], error) {
	value, err := (&service.ConfigService{}).ReadDataSnapshot(func() (interface{}, error) {
		data, err := read()
		if err != nil {
			return nil, err
		}
		return subscriptionSnapshot[T]{Version: service.CurrentDataVersion(), Data: data}, nil
	})
	if err != nil {
		return subscriptionSnapshot[T]{}, err
	}
	snapshot, ok := value.(subscriptionSnapshot[T])
	if !ok {
		return subscriptionSnapshot[T]{}, fmt.Errorf("subscription read snapshot returned an unexpected value")
	}
	return snapshot, nil
}

func getCachedSubResultAtVersion(key string, version int64) (*string, []string, bool) {
	return subResultCache.get(key, version, time.Now(), true)
}

func (cache *subscriptionResultCache) get(key string, version int64, now time.Time, enforceTTL bool) (*string, []string, bool) {
	cache.mu.Lock()
	entry, ok := cache.entries[key]
	if !ok {
		cache.mu.Unlock()
		return nil, nil, false
	}
	if entry.version != version {
		if entry.version < version {
			cache.deleteLocked(key)
		}
		cache.mu.Unlock()
		return nil, nil, false
	}
	if enforceTTL && !now.Before(entry.expiresAt) {
		cache.deleteLocked(key)
		cache.mu.Unlock()
		return nil, nil, false
	}
	body := entry.body
	headers := append([]string(nil), entry.headers...)
	cache.mu.Unlock()
	return &body, headers, true
}

func storeCachedSubResultAtVersion(key string, body string, headers []string, version int64) {
	if service.CurrentDataVersion() != version {
		return
	}
	subResultCache.store(key, body, headers, version, time.Now())
	if service.CurrentDataVersion() != version {
		subResultCache.deleteVersion(key, version)
	}
}

func (cache *subscriptionResultCache) store(key, body string, headers []string, version int64, now time.Time) {
	size := len(key) + len(body)
	for _, header := range headers {
		size += len(header)
	}
	if key == "" || size > subCacheMaxEntryBytes {
		return
	}

	cache.mu.Lock()
	defer cache.mu.Unlock()
	if existing, ok := cache.entries[key]; ok && existing.version > version {
		return
	}
	for existingKey, entry := range cache.entries {
		if entry.version < version || !now.Before(entry.expiresAt) {
			cache.deleteLocked(existingKey)
		}
	}
	cache.deleteLocked(key)

	for len(cache.entries) >= subCacheMaxEntries || cache.bytes+size > subCacheMaxBytes {
		oldestKey := ""
		var oldestExpiry time.Time
		for existingKey, entry := range cache.entries {
			if oldestKey == "" || entry.expiresAt.Before(oldestExpiry) {
				oldestKey, oldestExpiry = existingKey, entry.expiresAt
			}
		}
		if oldestKey == "" {
			return
		}
		cache.deleteLocked(oldestKey)
	}

	cache.entries[key] = cachedResult{
		expiresAt: now.Add(subCacheTTL),
		version:   version,
		size:      size,
		body:      body,
		headers:   append([]string(nil), headers...),
	}
	cache.bytes += size
}

func (cache *subscriptionResultCache) deleteLocked(key string) {
	if entry, ok := cache.entries[key]; ok {
		cache.bytes -= entry.size
		delete(cache.entries, key)
	}
}

func (cache *subscriptionResultCache) deleteVersion(key string, version int64) {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if entry, ok := cache.entries[key]; ok && entry.version == version {
		cache.deleteLocked(key)
	}
}
