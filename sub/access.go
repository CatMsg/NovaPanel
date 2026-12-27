package sub

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/CatMsg/NovaPanel/database"
	"github.com/gin-gonic/gin"
)

type AccessSummary struct {
	Country string `json:"-"`
	Geo     string `json:"geo" gorm:"-"`
	OS      string `json:"os"`
	ViaCF   bool   `json:"viaCF" gorm:"column:via_cf"`
	App     string `json:"app"`
	Version string `json:"version"`
	IP      string `json:"ip"`
	Format  string `json:"format"`
	FirstAt int64  `json:"firstAt"`
	LastAt  int64  `json:"lastAt"`
	Pulls   int64  `json:"pulls"`
}

// Keep the set of database keys finite and never store arbitrary User-Agent text.
var agentProduct = regexp.MustCompile(`(?i)\b(shadowrocket|mihomo|openclash|clash[ -]?verge(?:-rev)?|clash[ .-]?meta|clash|stash|sing-box|surge|quantumult[ -]?x|loon|curl|go-http-client)\b(?:[/ ]v?([0-9]{1,6}(?:\.[0-9]{1,6}){0,4})\b)?`)
var productNames = map[string]string{"shadowrocket": "Shadowrocket", "mihomo": "Mihomo", "openclash": "OpenClash", "clashverge": "Clash Verge", "clashvergerev": "Clash Verge Rev", "clashmeta": "Clash.Meta", "clash": "Clash", "stash": "Stash", "singbox": "sing-box", "surge": "Surge", "quantumultx": "Quantumult X", "loon": "Loon", "curl": "curl", "gohttpclient": "Go HTTP"}

func accessProduct(ua string) (string, string) {
	if len(ua) > 512 {
		ua = ua[:512]
	}
	m := agentProduct.FindStringSubmatch(ua)
	if m == nil {
		return "unknown", ""
	}
	k := strings.NewReplacer("-", "", " ", "", ".", "").Replace(strings.ToLower(m[1]))
	return productNames[k], m[2]
}

func recordPull(c *gin.Context, name, format string, aggregate bool) {
	if c.Writer.Status() != 200 || c.Writer.Size() <= 0 || len(c.Errors) > 0 || c.Request.Context().Err() != nil {
		return
	}
	db := database.GetDB()
	if db == nil {
		return
	}
	ip, viaCF := subscriptionIP(c.Request)
	osName := accessOS(c.Request.UserAgent())
	app, version := accessProduct(c.Request.UserAgent())
	if format != "clash" && format != "json" {
		format = "raw"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	now := time.Now().Unix()
	ownerID := c.GetUint("aggregateOwner")
	// Select the owner and increment atomically. Never insert a missing client as aggregate.
	_ = db.WithContext(ctx).Exec(`INSERT INTO subscription_events(client_id,app,version,ip,format,os,via_cf,at,country)
 SELECT owner,?,?,?,?,?,?,?,? FROM (
 SELECT 0 AS owner WHERE ? UNION ALL SELECT id FROM clients WHERE id>0 AND enable=1 AND ((? AND id=?) OR (NOT ? AND name=?)) ORDER BY owner LIMIT 1
 )`, app, version, ip, format, osName, viaCF, now, cfCountry(c.Request, viaCF), aggregate && ownerID == 0, aggregate, ownerID, aggregate, name).Error
}

func SubscriptionAccess(id uint) ([]AccessSummary, error) {
	rows := []AccessSummary{}
	db := database.GetDB()
	if db == nil {
		return nil, fmt.Errorf("database unavailable")
	}
	cutoff := time.Now().Add(-database.SubscriptionRetention).Unix()
	err := db.Raw(`SELECT s.app,s.first_at,s.last_at,s.pulls,s.format,
 CASE WHEN s.last_at>=? THEN s.ip ELSE '' END AS ip,
 CASE WHEN s.last_at>=? THEN s.version ELSE '' END AS version,
 COALESCE(e.country,'') AS country,COALESCE(e.os,'') AS os,COALESCE(e.via_cf,0) AS via_cf
 FROM subscription_access s LEFT JOIN subscription_events e ON e.id=(
 SELECT id FROM subscription_events WHERE client_id=s.client_id AND app=s.app AND at>=? ORDER BY id DESC LIMIT 1)
 WHERE s.client_id=? ORDER BY s.last_at DESC,s.app`, cutoff, cutoff, cutoff, id).Scan(&rows).Error
	return rows, err
}
