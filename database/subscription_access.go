package database

import (
	"gorm.io/gorm"
	"time"
)

// Optional in older backups. Zero is reserved for the shared aggregate URL.
func ensureSubscriptionAccess(tx *gorm.DB) error {
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS activity_disabled(client_id INTEGER PRIMARY KEY)`,
		`CREATE TRIGGER IF NOT EXISTS clear_activity_disabled AFTER DELETE ON clients BEGIN DELETE FROM activity_disabled WHERE client_id=OLD.id; END`,
		`CREATE TABLE IF NOT EXISTS network_activity(id INTEGER PRIMARY KEY AUTOINCREMENT, client_id INTEGER NOT NULL,ended INTEGER NOT NULL,payload TEXT NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_activity_ended ON network_activity(ended)`,
		`CREATE INDEX IF NOT EXISTS idx_activity_client ON network_activity(client_id,id)`,
		`CREATE TRIGGER IF NOT EXISTS clear_network_activity AFTER DELETE ON clients BEGIN DELETE FROM network_activity WHERE client_id=OLD.id; END`,
		`CREATE TABLE IF NOT EXISTS subscription_geo_cache (key TEXT PRIMARY KEY,payload TEXT NOT NULL,expires INTEGER NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS subscription_access (
 client_id INTEGER NOT NULL, app TEXT NOT NULL, version TEXT NOT NULL,
 ip TEXT NOT NULL, format TEXT NOT NULL, first_at INTEGER NOT NULL,
 last_at INTEGER NOT NULL, pulls INTEGER NOT NULL,
 PRIMARY KEY(client_id,app))`,
		`CREATE TABLE IF NOT EXISTS subscription_events (
 id INTEGER PRIMARY KEY AUTOINCREMENT, client_id INTEGER NOT NULL, app TEXT NOT NULL,
 version TEXT NOT NULL, ip TEXT NOT NULL, format TEXT NOT NULL, os TEXT NOT NULL,
 via_cf INTEGER NOT NULL, at INTEGER NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_sub_events_owner ON subscription_events(client_id,id)`,
		`CREATE INDEX IF NOT EXISTS idx_sub_events_time ON subscription_events(at)`,
		`CREATE INDEX IF NOT EXISTS idx_sub_events_app ON subscription_events(client_id,app,id)`,
		`CREATE TRIGGER IF NOT EXISTS clear_subscription_access
 AFTER DELETE ON clients WHEN OLD.id > 0 BEGIN
 DELETE FROM subscription_access WHERE client_id = OLD.id;
 END`,
		`CREATE TRIGGER IF NOT EXISTS clear_subscription_events
 AFTER DELETE ON clients WHEN OLD.id > 0 BEGIN
 DELETE FROM subscription_events WHERE client_id = OLD.id;
 END`,
		`CREATE TRIGGER IF NOT EXISTS count_subscription_events AFTER INSERT ON subscription_events BEGIN
 INSERT INTO subscription_access(client_id,app,version,ip,format,first_at,last_at,pulls)
 VALUES(NEW.client_id,NEW.app,NEW.version,NEW.ip,NEW.format,NEW.at,NEW.at,1)
 ON CONFLICT(client_id,app) DO UPDATE SET version=NEW.version,ip=NEW.ip,format=NEW.format,
 last_at=NEW.at,pulls=pulls+1;
 END`,
	} {
		if err := tx.Exec(q).Error; err != nil {
			return err
		}
	}
	if !tx.Migrator().HasColumn("subscription_events", "country") {
		if err := tx.Exec("ALTER TABLE subscription_events ADD COLUMN country TEXT NOT NULL DEFAULT ''").Error; err != nil {
			return err
		}
	}
	return pruneSubscriptionEvents(tx, time.Now())
}

const SubscriptionRetention = 30 * 24 * time.Hour

func pruneSubscriptionEvents(tx *gorm.DB, now time.Time) error {
	if err := tx.Exec("DELETE FROM subscription_geo_cache WHERE expires<=?", now.Unix()).Error; err != nil {
		return err
	}
	cutoff := now.Add(-SubscriptionRetention).Unix()
	if err := tx.Exec("DELETE FROM network_activity WHERE id <= (SELECT id FROM network_activity ORDER BY id DESC LIMIT 1 OFFSET 20000)").Error; err != nil {
		return err
	}
	if err := tx.Exec("DELETE FROM network_activity WHERE ended < ?", cutoff).Error; err != nil {
		return err
	}
	if err := tx.Exec("DELETE FROM subscription_events WHERE at < ?", cutoff).Error; err != nil {
		return err
	}
	return tx.Exec("UPDATE subscription_access SET ip='',version='' WHERE last_at < ? AND (ip<>'' OR version<>'')", cutoff).Error
}

func PruneSubscriptionEvents() {
	if db := GetDB(); db != nil {
		_ = pruneSubscriptionEvents(db, time.Now())
	}
}
