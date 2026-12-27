package api

import (
	"encoding/json"
	"sync"
	"time"

	"github.com/CatMsg/NovaPanel/logger"
	"github.com/CatMsg/NovaPanel/security"
	"github.com/CatMsg/NovaPanel/util/common"

	"github.com/gin-gonic/gin"
)

type TokenInMemory struct {
	Token    string
	Expiry   int64
	Username string
}

type APIv2Handler struct {
	ApiService
	tokensMu        sync.Mutex
	tokens          []TokenInMemory
	tokenEpoch      uint64
	checkTokenEpoch bool
}

const apiV2UsernameContextKey = "novapanel_api_v2_username"

func NewAPIv2Handler(g *gin.RouterGroup) *APIv2Handler {
	a := &APIv2Handler{checkTokenEpoch: true}
	a.ReloadTokens()
	a.initRouter(g)
	return a
}

func (a *APIv2Handler) initRouter(g *gin.RouterGroup) {
	g.Use(noStoreAPIResponses())
	g.Use(apiRequestConcurrencyLimit())
	g.Use(func(c *gin.Context) {
		a.checkToken(c)
	})
	g.Use(apiRequestBodyLimit())
	g.POST("/:postAction", a.postHandler)
	g.GET("/:getAction", a.getHandler)
}

func (a *APIv2Handler) postHandler(c *gin.Context) {
	username, _ := c.Get(apiV2UsernameContextKey)
	loginUser, _ := username.(string)
	action := c.Param("postAction")

	switch action {
	case "save":
		a.ApiService.Save(c, loginUser)
	case "preflight":
		a.ApiService.PreflightSave(c)
	case "restartApp":
		a.ApiService.RestartApp(c)
	case "fleet-action":
		a.ApiService.FleetAction(c)
	case "fleet-inbound-preflight":
		a.ApiService.PreflightFleetInboundCreate(c)
	case "fleet-inbound-create":
		a.ApiService.CreateLocalFleetInbound(c, loginUser)
	case "fleet-inbound-delete":
		a.ApiService.DeleteLocalFleetInbound(c, loginUser)
	case "alertSave":
		a.ApiService.SaveAlertSettings(c)
	case "alertTest":
		a.ApiService.TestAlert(c)
	case "loginUnban":
		a.ApiService.UnbanLoginIP(c)
	case "mieruDebug":
		a.ApiService.EnableMieruDebug(c)
	case "routeExplain":
		a.ApiService.ExplainRoute(c)
	case "failoverSave":
		a.ApiService.SaveFailoverPolicy(c)
	case "failoverDelete":
		a.ApiService.DeleteFailoverPolicy(c)
	case "repairPortIssue":
		a.ApiService.RepairPortIssue(c)
	case "restartSb":
		a.ApiService.RestartSb(c)
	case "linkConvert":
		a.ApiService.LinkConvert(c)
	case "subConvert":
		a.ApiService.SubConvert(c)
	case "session-close":
		a.ApiService.CloseLocalSession(c)
	default:
		jsonMsg(c, "failed", common.NewError("unknown action: ", action))
	}
}

func (a *APIv2Handler) getHandler(c *gin.Context) {
	action := c.Param("getAction")

	switch action {
	case "load":
		a.ApiService.LoadData(c)
	case "inbounds", "outbounds", "endpoints", "services", "tls", "clients", "config":
		err := a.ApiService.LoadPartialData(c, []string{action})
		if err != nil {
			jsonMsg(c, action, err)
		}
		return
	case "users":
		a.ApiService.GetUsers(c)
	case "settings":
		a.ApiService.GetSettings(c)
	case "stats":
		a.ApiService.GetStats(c)
	case "status":
		a.ApiService.GetStatus(c)
	case "public-ip":
		a.ApiService.GetPublicIP(c)
	case "health":
		a.ApiService.GetHealth(c)
	case "traffic-budget":
		a.ApiService.GetTrafficBudget(c)
	case "traffic-budget-history":
		a.ApiService.GetTrafficBudgetHistory(c)
	case "alert-settings":
		a.ApiService.GetAlertSettings(c)
	case "login-security":
		a.ApiService.GetLoginProtection(c)
	case "rule-catalog":
		a.ApiService.SearchRuleCatalog(c)
	case "ports":
		a.ApiService.GetPorts(c)
	case "fleet-status":
		a.ApiService.GetFleetStatus(c)
	case "fleet-inbound-capabilities":
		a.ApiService.GetLocalFleetInboundCapabilities(c)
	case "update-status":
		a.ApiService.GetUpdateStatus(c)
	case "masque-status":
		a.ApiService.GetMasqueStatus(c)
	case "mieru-status":
		a.ApiService.GetMieruStatus(c)
	case "onlines":
		a.ApiService.GetOnlines(c)
	case "logs":
		a.ApiService.GetLogs(c)
	case "changes":
		a.ApiService.CheckChanges(c)
	case "keypairs":
		a.ApiService.GetKeypairs(c)
	case "checkOutbound":
		a.ApiService.GetCheckOutbound(c)
	case "ruleset-health":
		a.ApiService.GetRuleSetHealth(c)
	case "failover-status":
		a.ApiService.GetFailoverStatus(c)
	case "outbound-health":
		a.ApiService.GetOutboundHealth(c)
	case "network-activity":
		a.ApiService.ActivityHistory(c, false)
	case "sessions":
		a.ApiService.GetSessions(c)
	default:
		jsonMsg(c, "failed", common.NewError("unknown action: ", action))
	}
}

func (a *APIv2Handler) findUsername(c *gin.Context) string {
	token := c.Request.Header.Get("Token")
	username := a.cachedUsername(token)
	if username == "" || !a.checkTokenEpoch {
		return username
	}
	if !a.refreshTokensForCurrentEpoch() {
		return ""
	}
	return a.cachedUsername(token)
}

func (a *APIv2Handler) cachedUsername(token string) string {
	a.tokensMu.Lock()
	defer a.tokensMu.Unlock()
	for index := 0; index < len(a.tokens); {
		t := a.tokens[index]
		if tokenExpired(t.Expiry, time.Now().Unix()) {
			a.tokens = append(a.tokens[:index], a.tokens[index+1:]...)
			continue
		}
		if apiTokenMatches(t.Token, token) {
			return t.Username
		}
		index++
	}
	return ""
}

func apiTokenMatches(stored, candidate string) bool {
	return security.VerifyAPIToken(stored, candidate)
}

func tokenExpired(expiry, now int64) bool {
	return expiry > 0 && expiry <= now
}

func (a *APIv2Handler) checkToken(c *gin.Context) {
	username := a.findUsername(c)
	if username != "" {
		c.Set(apiV2UsernameContextKey, username)
		c.Next()
		return
	}
	jsonMsg(c, "", common.NewError("invalid token"))
	c.Abort()
}

func (a *APIv2Handler) ReloadTokens() {
	tokens, epoch, err := a.ApiService.LoadTokenSnapshot()
	if err != nil {
		a.replaceTokenSnapshot(nil, 0)
		logger.Error("unable to load tokens: ", err)
		return
	}
	if !a.replaceTokenData(tokens, epoch) {
		logger.Error("unable to parse loaded API tokens")
	}
}

func (a *APIv2Handler) reloadTokens(load func() ([]byte, error)) {
	tokens, err := load()
	if err == nil {
		var newTokens []TokenInMemory
		err = json.Unmarshal(tokens, &newTokens)
		if err != nil {
			a.replaceTokenCache(nil)
			logger.Error("unable to load tokens: ", err)
			return
		}
		a.replaceTokenCache(newTokens)
		return
	}
	a.replaceTokenCache(nil)
	logger.Error("unable to load tokens: ", err)
}

func (a *APIv2Handler) refreshTokensForCurrentEpoch() bool {
	epoch, err := a.ApiService.GetAuthSessionEpoch()
	if err != nil {
		a.replaceTokenSnapshot(nil, 0)
		logger.Warning("unable to validate API token epoch: ", err)
		return false
	}

	a.tokensMu.Lock()
	cachedEpoch := a.tokenEpoch
	a.tokensMu.Unlock()
	if cachedEpoch == epoch {
		return true
	}

	tokens, loadedEpoch, err := a.ApiService.LoadTokenSnapshot()
	if err != nil {
		a.replaceTokenSnapshot(nil, 0)
		logger.Warning("unable to refresh API tokens: ", err)
		return false
	}
	if loadedEpoch < epoch {
		a.replaceTokenSnapshot(nil, 0)
		logger.Warning("API token snapshot is older than the current authentication epoch")
		return false
	}
	if !a.replaceTokenData(tokens, loadedEpoch) {
		a.replaceTokenSnapshot(nil, 0)
		logger.Warning("unable to parse refreshed API tokens")
		return false
	}
	return true
}

func (a *APIv2Handler) replaceTokenData(data []byte, epoch uint64) bool {
	var tokens []TokenInMemory
	if err := json.Unmarshal(data, &tokens); err != nil {
		a.replaceTokenSnapshot(nil, 0)
		return false
	}
	a.tokensMu.Lock()
	a.tokens = tokens
	a.tokenEpoch = epoch
	a.tokensMu.Unlock()
	return true
}

func (a *APIv2Handler) replaceTokenSnapshot(tokens []TokenInMemory, epoch uint64) {
	a.tokensMu.Lock()
	a.tokens = tokens
	a.tokenEpoch = epoch
	a.tokensMu.Unlock()
}

func (a *APIv2Handler) replaceTokenCache(tokens []TokenInMemory) {
	a.replaceTokenSnapshot(tokens, 0)
}
