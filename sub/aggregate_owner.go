package sub

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"strconv"
	"strings"
	"time"

	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/database/model"
	"github.com/CatMsg/NovaPanel/service"
	"github.com/gin-gonic/gin"
)

// AggregateTag attributes a shared feed. It never filters the feed or changes
// authorization for the existing untagged URL.
func AggregateTag(id uint) string {
	var settings service.SettingService
	if id == 0 {
		return ""
	}
	if mode, err := settings.GetSubMode(); err != nil || mode != "master" {
		return ""
	}
	var user model.Client
	if err := database.GetDB().Select("id", "name", "volume", "up", "down", "expiry").Where("id=? AND enable=1", id).Take(&user).Error; err != nil {
		return ""
	}
	if (user.Volume > 0 && user.Up+user.Down >= user.Volume) || (user.Expiry > 0 && user.Expiry <= time.Now().Unix()) {
		return ""
	}
	key, err := settings.GetSecret()
	if err != nil || len(key) < 16 {
		return ""
	}
	prefix := strconv.FormatUint(uint64(id), 10) + "."
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("novapanel/aggregate-owner/v1\x00" + prefix + user.Name))
	return prefix + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func taggedAggregate(next gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		tag := c.Param("tag")
		raw, _, ok := strings.Cut(tag, ".")
		id, err := strconv.ParseUint(raw, 10, 63)
		if !ok || err != nil || id == 0 || !hmac.Equal([]byte(tag), []byte(AggregateTag(uint(id)))) {
			c.AbortWithStatus(404)
			return
		}
		c.Set("aggregateOwner", uint(id))
		next(c)
	}
}
