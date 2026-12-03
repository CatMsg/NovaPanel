package api

import (
	"crypto/rand"
	"encoding/gob"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/database/model"

	"github.com/gin-contrib/sessions"
	"github.com/gin-gonic/gin"
)

const (
	loginUser           = "LOGIN_USER"
	loginSessionEpoch   = "LOGIN_SESSION_EPOCH"
	loginSessionID      = "LOGIN_SESSION_ID"
	loginSessionExpires = "LOGIN_SESSION_EXPIRES"
	initialSessionEpoch = uint64(1)
	SessionCookieName   = "novas"
)

func init() {
	gob.Register(model.User{})
}

func sessionOptions(c *gin.Context) sessions.Options {
	secure := c.Request.TLS != nil
	if scheme, ok := c.Get(requestSchemeContextKey); ok {
		secure = scheme == "https"
	}

	return sessions.Options{
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	}
}

func SetLoginUser(c *gin.Context, userName string, maxAge int, epoch uint64) error {
	var id [32]byte
	if _, err := rand.Read(id[:]); err != nil {
		return err
	}
	options := sessionOptions(c)
	if maxAge > 0 {
		maxInt := int(^uint(0) >> 1)
		if maxAge > maxInt/60 {
			options.MaxAge = maxInt
		} else {
			options.MaxAge = maxAge * 60
		}
	}
	expiresAt := sessionExpiryUnix(maxAge, time.Now())

	s := sessions.Default(c)
	s.Set(loginUser, userName)
	s.Set(loginSessionEpoch, strconv.FormatUint(epoch, 10))
	s.Set(loginSessionID, hex.EncodeToString(id[:]))
	s.Set(loginSessionExpires, strconv.FormatInt(expiresAt, 10))
	s.Options(options)

	return s.Save()
}

func sessionExpiryUnix(maxAgeMinutes int, now time.Time) int64 {
	maxInt64 := int64(^uint64(0) >> 1)
	nowUnix := now.Unix()
	lifetime := database.DefaultSessionLifetimeSeconds
	if maxAgeMinutes > 0 {
		minutes := int64(maxAgeMinutes)
		if minutes > (maxInt64-nowUnix)/60 {
			return maxInt64
		}
		lifetime = minutes * 60
	}
	if lifetime > maxInt64-nowUnix {
		return maxInt64
	}
	return nowUnix + lifetime
}

func getLoginSessionEpoch(c *gin.Context) (uint64, bool) {
	value := sessions.Default(c).Get(loginSessionEpoch)
	if value == nil {
		return initialSessionEpoch, true
	}
	encoded, ok := value.(string)
	if !ok {
		return 0, false
	}
	epoch, err := strconv.ParseUint(encoded, 10, 64)
	return epoch, err == nil && epoch > 0
}

func SetMaxAge(c *gin.Context) error {
	s := sessions.Default(c)
	s.Options(sessionOptions(c))
	return s.Save()
}

func GetLoginUser(c *gin.Context) string {
	s := sessions.Default(c)
	obj := s.Get(loginUser)
	if obj == nil {
		return ""
	}
	objStr, ok := obj.(string)
	if !ok {
		return ""
	}
	return objStr
}

func IsLogin(c *gin.Context) bool {
	return GetLoginUser(c) != ""
}

func sessionIdentity(c *gin.Context) (string, error) {
	value := sessions.Default(c).Get(loginSessionID)
	if value != nil {
		id, ok := value.(string)
		decoded, err := hex.DecodeString(id)
		if !ok || err != nil || len(decoded) != 32 {
			return "", errors.New("invalid session identity")
		}
		return "id:" + id, nil
	}
	cookie, err := c.Request.Cookie(SessionCookieName)
	if err != nil || cookie.Value == "" {
		return "", errors.New("legacy session cookie unavailable")
	}
	return "legacy:" + cookie.Value, nil
}

func SessionActive(c *gin.Context) (bool, error) {
	if !IsLogin(c) {
		return false, nil
	}
	expiresAt, valid := getLoginSessionExpiry(c)
	if !valid || time.Now().Unix() >= expiresAt {
		return false, nil
	}
	sessionEpoch, valid := getLoginSessionEpoch(c)
	if !valid {
		return false, nil
	}
	identity, err := sessionIdentity(c)
	if err != nil {
		return false, err
	}
	epoch, revoked, err := database.ReadSessionState(database.GetDB(), identity)
	return sessionEpoch == epoch && !revoked, err
}

func RevokeCurrentSession(c *gin.Context) error {
	identity, err := sessionIdentity(c)
	if err != nil {
		return err
	}
	expiresAt, valid := getLoginSessionExpiry(c)
	if !valid {
		expiresAt = sessionExpiryUnix(0, time.Now())
	}
	return database.RevokeSessionUntil(database.GetDB(), identity, expiresAt)
}

func getLoginSessionExpiry(c *gin.Context) (int64, bool) {
	value, ok := sessions.Default(c).Get(loginSessionExpires).(string)
	if !ok {
		return 0, false
	}
	expiresAt, err := strconv.ParseInt(value, 10, 64)
	return expiresAt, err == nil && expiresAt > 0
}

func ClearSession(c *gin.Context) error {
	s := sessions.Default(c)
	s.Clear()
	options := sessionOptions(c)
	options.MaxAge = -1
	s.Options(options)
	return s.Save()
}
