package database

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/CatMsg/NovaPanel/database/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const SessionRevocationPrefix = "auth-revoked:"

const DefaultSessionLifetimeSeconds = int64(30 * 24 * 60 * 60)

const (
	sessionRevocationExpiryPrefix = "expires:"
	sessionCookieMaxAgeSeconds    = DefaultSessionLifetimeSeconds
	sessionRevocationGraceSeconds = int64(24 * 60 * 60)
)

func sessionRevocationKey(identity string) string {
	sum := sha256.Sum256([]byte(identity))
	return SessionRevocationPrefix + hex.EncodeToString(sum[:])
}

func RevokeSession(db *gorm.DB, identity string) error {
	return RevokeSessionUntil(db, identity, time.Now().Unix()+sessionCookieMaxAgeSeconds)
}

func RevokeSessionUntil(db *gorm.DB, identity string, sessionExpiresAt int64) error {
	if db == nil || identity == "" {
		return errors.New("session revocation unavailable")
	}
	now := time.Now().Unix()
	if sessionExpiresAt < now {
		sessionExpiresAt = now
	}
	maxInt64 := int64(^uint64(0) >> 1)
	expires := maxInt64
	if sessionExpiresAt <= maxInt64-sessionRevocationGraceSeconds {
		expires = sessionExpiresAt + sessionRevocationGraceSeconds
	}
	return db.Transaction(func(tx *gorm.DB) error {
		if err := pruneExpiredSessionRevocations(tx, now); err != nil {
			return err
		}
		return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&model.Setting{
			Key:   sessionRevocationKey(identity),
			Value: sessionRevocationExpiryPrefix + strconv.FormatInt(expires, 10),
		}).Error
	})
}

func IsSessionRevoked(db *gorm.DB, identity string) (bool, error) {
	if db == nil || identity == "" {
		return false, errors.New("session revocation unavailable")
	}
	var setting model.Setting
	err := db.Model(&model.Setting{}).Where("key = ?", sessionRevocationKey(identity)).First(&setting).Error
	if IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return sessionRevocationValueActive(setting.Value, time.Now().Unix()), nil
}

// ReadSessionState uses one database snapshot for both security decisions.
func ReadSessionState(db *gorm.DB, identity string) (uint64, bool, error) {
	if db == nil || identity == "" {
		return 0, false, errors.New("session validation unavailable")
	}
	var state struct {
		Epoch      sql.NullString
		Revocation sql.NullString
	}
	err := db.Raw(`SELECT (SELECT value FROM settings WHERE key = ?) AS epoch,
		(SELECT value FROM settings WHERE key = ?) AS revocation`, AuthSessionEpochSettingKey, sessionRevocationKey(identity)).Scan(&state).Error
	if err != nil {
		return 0, false, err
	}
	if !state.Epoch.Valid {
		return InitialAuthSessionEpoch, state.Revocation.Valid && sessionRevocationValueActive(state.Revocation.String, time.Now().Unix()), nil
	}
	epoch, err := strconv.ParseUint(state.Epoch.String, 10, 64)
	if err != nil || epoch == 0 {
		return 0, false, errors.New("invalid authentication session epoch")
	}
	return epoch, state.Revocation.Valid && sessionRevocationValueActive(state.Revocation.String, time.Now().Unix()), nil
}

func sessionRevocationValueActive(value string, now int64) bool {
	if !strings.HasPrefix(value, sessionRevocationExpiryPrefix) {
		// Legacy and malformed records remain revoked rather than failing open.
		return true
	}
	expires, err := strconv.ParseInt(strings.TrimPrefix(value, sessionRevocationExpiryPrefix), 10, 64)
	if err != nil {
		return true
	}
	return expires > now
}

func pruneExpiredSessionRevocations(db *gorm.DB, now int64) error {
	if db == nil {
		return errors.New("session revocation unavailable")
	}
	return db.Where(`key LIKE ? AND value LIKE ? AND length(substr(value, 9)) BETWEEN 10 AND 19
		AND substr(value, 9) NOT GLOB '*[^0-9]*' AND CAST(substr(value, 9) AS INTEGER) <= ?`,
		SessionRevocationPrefix+"%", sessionRevocationExpiryPrefix+"%", now).
		Delete(&model.Setting{}).Error
}
