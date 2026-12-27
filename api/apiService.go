package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/CatMsg/NovaPanel/core"
	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/logger"
	"github.com/CatMsg/NovaPanel/service"
	"github.com/CatMsg/NovaPanel/util"
	"github.com/CatMsg/NovaPanel/util/common"

	"github.com/gin-gonic/gin"
)

const databaseUploadMultipartOverhead int64 = 1 << 20
const maxDatabaseUploadBodySize = database.MaxDatabaseBackupSize + databaseUploadMultipartOverhead
const databaseUploadReadIdleTimeout = 60 * time.Second
const databaseUploadMaxDuration = 2 * time.Hour

var databaseUploadGate sync.Mutex

func (a *ApiService) GetRuleSetHealth(c *gin.Context) {
	health, err := a.ConfigService.GetRuleSetHealth()
	jsonObj(c, health, err)
}

func (a *ApiService) SearchRuleCatalog(c *gin.Context) {
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("pageSize", "48"))
	result, err := service.SearchRuleCatalog(c.Request.Context(), c.Query("q"), c.DefaultQuery("kind", "all"), page, pageSize)
	jsonObj(c, result, err)
}

func (a *ApiService) ExplainRoute(c *gin.Context) {
	var input core.RouteExplainInput
	if err := c.ShouldBindJSON(&input); err != nil {
		jsonMsg(c, "failed", err)
		return
	}
	result, err := a.ConfigService.ExplainRoute(input)
	jsonObj(c, result, err)
}

func (a *ApiService) GetFailoverStatus(c *gin.Context) {
	failover, err := service.GetFailoverService()
	if err != nil {
		jsonObj(c, nil, err)
		return
	}
	statuses, err := failover.Statuses()
	jsonObj(c, statuses, err)
}

func (a *ApiService) GetOutboundHealth(c *gin.Context) {
	tags := make([]string, 0)
	outbounds, err := a.OutboundService.GetAll()
	if err != nil {
		jsonObj(c, nil, err)
		return
	}
	for _, outbound := range *outbounds {
		if tag, ok := outbound["tag"].(string); ok && tag != "" {
			tags = append(tags, tag)
		}
	}
	failover, failoverErr := service.GetFailoverService()
	if failoverErr == nil {
		policies, policiesErr := failover.GetPolicies()
		if policiesErr != nil {
			jsonObj(c, nil, policiesErr)
			return
		}
		for _, policy := range policies {
			tags = append(tags, policy.Members...)
		}
	}
	jsonObj(c, service.OutboundHealthSnapshots(tags), nil)
}

func (a *ApiService) SaveFailoverPolicy(c *gin.Context) {
	var policy service.FailoverPolicy
	if err := c.ShouldBindJSON(&policy); err != nil {
		jsonMsg(c, "failed", err)
		return
	}
	failover, err := service.GetFailoverService()
	if err == nil {
		err = failover.SavePolicy(policy)
	}
	jsonMsg(c, "save", err)
}

func (a *ApiService) DeleteFailoverPolicy(c *gin.Context) {
	var input struct {
		Tag string `json:"tag"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		jsonMsg(c, "failed", err)
		return
	}
	failover, err := service.GetFailoverService()
	if err == nil {
		err = failover.DeletePolicy(input.Tag)
	}
	jsonMsg(c, "del", err)
}

type ApiService struct {
	service.SettingService
	service.UserService
	service.ConfigService
	service.ClientService
	service.TlsService
	service.InboundService
	service.OutboundService
	service.EndpointService
	service.FleetService
	service.ServicesService
	service.PanelService
	service.StatsService
	service.ServerService
	service.HealthService
	service.AlertService
	service.LoginGuardService
	service.TrafficBudgetService
}

func (a *ApiService) LoadData(c *gin.Context) {
	data, err := a.getData(c)
	if err != nil {
		jsonMsg(c, "", err)
		return
	}
	jsonObj(c, data, nil)
}

func (a *ApiService) getData(c *gin.Context) (interface{}, error) {
	return a.ConfigService.ReadDataSnapshot(func() (interface{}, error) {
		return a.getDataSnapshot(c)
	})
}

func (a *ApiService) getDataSnapshot(c *gin.Context) (interface{}, error) {
	// Keep the cursor conservative if the data version advances during this read.
	readVersion := service.CurrentDataVersion()
	data := map[string]interface{}{"lastUpdate": readVersion}
	lu := c.Query("lu")
	isUpdated, err := a.ConfigService.CheckChanges(lu)
	if err != nil {
		return "", err
	}
	onlines, err := a.StatsService.GetOnlines()

	sysInfo := a.ServerService.GetSingboxInfo()
	if sysInfo["running"] == false {
		// lastLog is displayed as an error, not as a general shutdown log.
		logs := a.ServerService.GetLogs("1", "error")
		if len(logs) > 0 {
			data["lastLog"] = logs[0]
		}
	}

	if err != nil {
		return "", err
	}
	if isUpdated {
		cacheKey := "load:" + getHostname(c)
		if cached, ok := getCachedLoadData(cacheKey); ok {
			cached["onlines"] = onlines
			delete(cached, "lastLog")
			if _, ok := data["lastLog"]; ok {
				cached["lastLog"] = data["lastLog"]
			}
			return cached, nil
		}

		config, err := a.SettingService.GetConfig()
		if err != nil {
			return "", err
		}
		clients, err := a.ClientService.GetAll()
		if err != nil {
			return "", err
		}
		tlsConfigs, err := a.TlsService.GetAll()
		if err != nil {
			return "", err
		}
		inbounds, err := a.InboundService.GetAll()
		if err != nil {
			return "", err
		}
		outbounds, err := a.OutboundService.GetAll()
		if err != nil {
			return "", err
		}
		endpoints, err := a.EndpointService.GetAll()
		if err != nil {
			return "", err
		}
		services, err := a.ServicesService.GetAll()
		if err != nil {
			return "", err
		}
		subURI, err := a.SettingService.GetFinalSubURI(getHostname(c))
		if err != nil {
			return "", err
		}
		subMode, err := a.SettingService.GetSubMode()
		if err != nil {
			return "", err
		}
		data["config"] = json.RawMessage(config)
		data["clients"] = clients
		data["tls"] = tlsConfigs
		data["inbounds"] = inbounds
		data["outbounds"] = outbounds
		data["endpoints"] = endpoints
		data["services"] = services
		data["subURI"] = subURI
		data["subMode"] = subMode
		if subMode == "master" {
			data["subAggregateURI"] = util.AppendURLPathSegment(subURI, "aggregate")
		}
		data["enableTraffic"] = true
		data["onlines"] = onlines
		if err := storeCachedLoadData(cacheKey, data, readVersion); err != nil {
			logger.Warning("store load cache failed:", err)
		}
	} else {
		data["onlines"] = onlines
	}
	return data, nil
}

func (a *ApiService) LoadPartialData(c *gin.Context, objs []string) error {
	data, err := a.ConfigService.ReadDataSnapshot(func() (interface{}, error) {
		return a.getPartialDataSnapshot(c, objs)
	})
	if err != nil {
		return err
	}
	jsonObj(c, data, nil)
	return nil
}

func (a *ApiService) getPartialDataSnapshot(c *gin.Context, objs []string) (interface{}, error) {
	// Partial objects must not certify or advance the full-load cursor.
	data := make(map[string]interface{}, 0)
	id := c.Query("id")

	for _, obj := range objs {
		switch obj {
		case "inbounds":
			inbounds, err := a.InboundService.Get(id)
			if err != nil {
				return nil, err
			}
			data[obj] = inbounds
		case "outbounds":
			outbounds, err := a.OutboundService.GetAll()
			if err != nil {
				return nil, err
			}
			data[obj] = outbounds
		case "endpoints":
			endpoints, err := a.EndpointService.GetAll()
			if err != nil {
				return nil, err
			}
			data[obj] = endpoints
		case "services":
			services, err := a.ServicesService.GetAll()
			if err != nil {
				return nil, err
			}
			data[obj] = services
		case "tls":
			tlsConfigs, err := a.TlsService.GetAll()
			if err != nil {
				return nil, err
			}
			data[obj] = tlsConfigs
		case "clients":
			clients, err := a.ClientService.Get(id)
			if err != nil {
				return nil, err
			}
			data[obj] = clients
		case "config":
			config, err := a.SettingService.GetConfig()
			if err != nil {
				return nil, err
			}
			data[obj] = json.RawMessage(config)
		case "settings":
			settings, err := a.SettingService.GetAllSetting()
			if err != nil {
				return nil, err
			}
			data[obj] = settings
		}
	}

	return data, nil
}

func (a *ApiService) GetUsers(c *gin.Context) {
	users, err := a.UserService.GetUsers()
	if err != nil {
		jsonMsg(c, "", err)
		return
	}
	jsonObj(c, *users, nil)
}

func (a *ApiService) GetSettings(c *gin.Context) {
	data, err := a.ConfigService.ReadDataSnapshot(func() (interface{}, error) {
		return a.SettingService.GetAllSetting()
	})
	if err != nil {
		jsonMsg(c, "", err)
		return
	}
	settings := data.(*map[string]string)
	c.Header("X-Nova-Aggregate-Sources-Fingerprint", service.AggregateSourceFingerprintFromSetting((*settings)["subMasterSources"]))
	jsonObj(c, data, err)
}

func (a *ApiService) GetStats(c *gin.Context) {
	resource := c.Query("resource")
	tag := c.Query("tag")
	limit, err := strconv.Atoi(c.Query("limit"))
	if err != nil || limit < 1 {
		limit = 100
	} else if limit > 8760 {
		limit = 8760
	}
	data, err := a.StatsService.GetStats(resource, tag, limit)
	if err != nil {
		jsonMsg(c, "", err)
		return
	}
	jsonObj(c, data, err)
}

func (a *ApiService) GetStatus(c *gin.Context) {
	request := c.Query("r")
	result := a.ServerService.GetStatus(request)
	jsonObj(c, result, nil)
}

func (a *ApiService) GetPublicIP(c *gin.Context) {
	ip := a.ServerService.GetPublicIP()
	jsonObj(c, ip, nil)
}

func (a *ApiService) GetHealth(c *gin.Context) {
	force := c.Query("force") == "1" || strings.EqualFold(c.Query("force"), "true")
	report := a.HealthService.GetHealthReport(force)
	jsonObj(c, service.LocalizeHealthReport(report, c.Query("lang")), nil)
}

func (a *ApiService) GetTrafficBudget(c *gin.Context) {
	jsonObj(c, a.TrafficBudgetService.GetStatus(), nil)
}

func (a *ApiService) GetTrafficBudgetHistory(c *gin.Context) {
	history, err := a.TrafficBudgetService.GetHistory()
	jsonObj(c, history, err)
}

func (a *ApiService) GetFleetTrafficBudgetHistory(c *gin.Context) {
	history, err := a.FleetService.GetFleetTrafficBudgetHistory(c.Query("id"))
	jsonObj(c, history, err)
}

func (a *ApiService) GetAlertSettings(c *gin.Context) {
	settings, err := a.AlertService.GetAlertSettings()
	jsonObj(c, settings, err)
}

func (a *ApiService) SaveAlertSettings(c *gin.Context) {
	var settings service.AlertSettings
	if err := json.Unmarshal([]byte(c.Request.FormValue("data")), &settings); err != nil {
		jsonMsg(c, "save", err)
		return
	}
	jsonMsg(c, "save", a.AlertService.SaveAlertSettings(settings))
}

func (a *ApiService) TestAlert(c *gin.Context) {
	jsonMsg(c, "save", a.AlertService.TestAlert())
}

func (a *ApiService) GetLoginProtection(c *gin.Context) {
	jsonObj(c, a.LoginGuardService.GetLoginProtectionStatus(), nil)
}

func (a *ApiService) UnbanLoginIP(c *gin.Context) {
	ip := c.Request.FormValue("ip")
	err := a.LoginGuardService.UnbanLoginIP(ip)
	if err == nil {
		clearLoginFailures(strings.TrimSpace(ip))
	}
	jsonMsg(c, "unban", err)
}

func (a *ApiService) PreflightSave(c *gin.Context) {
	obj := c.Request.FormValue("object")
	act := c.Request.FormValue("action")
	data := json.RawMessage(c.Request.FormValue("data"))
	initUsers := c.Request.FormValue("initUsers")
	report, err := a.ConfigService.PreflightSave(obj, act, data, initUsers, getHostname(c))
	jsonObj(c, report, err)
}

func (a *ApiService) GetPorts(c *gin.Context) {
	result := a.ServerService.GetPortStatus()
	jsonObj(c, result, nil)
}

func (a *ApiService) GetFleetStatus(c *gin.Context) {
	result := a.FleetService.GetFleetStatus()
	jsonObj(c, result, nil)
}

func (a *ApiService) GetSessions(c *gin.Context) {
	jsonObj(c, service.GetLocalSessions(), nil)
}

func (a *ApiService) GetFleetSessions(c *gin.Context) {
	result, err := a.FleetService.GetFleetSessions()
	jsonObj(c, result, err)
}

func (a *ApiService) CloseSession(c *gin.Context) {
	serverID := strings.TrimSpace(c.Request.FormValue("serverId"))
	sessionID := strings.TrimSpace(c.Request.FormValue("id"))
	err := a.FleetService.CloseFleetSession(serverID, sessionID)
	jsonMsg(c, "close", err)
}

func (a *ApiService) CloseLocalSession(c *gin.Context) {
	err := service.CloseLocalSession(strings.TrimSpace(c.Request.FormValue("id")))
	jsonMsg(c, "close", err)
}

func (a *ApiService) GetMasqueStatus(c *gin.Context) {
	tag := c.Query("tag")
	masqueService := service.GetMasqueService()
	if masqueService == nil {
		jsonMsg(c, "", common.NewError("masque service not initialized"))
		return
	}
	result, err := masqueService.GetStatus(tag)
	if err != nil {
		jsonMsg(c, "", err)
		return
	}
	jsonObj(c, result, nil)
}

func (a *ApiService) GetMieruStatus(c *gin.Context) {
	tag := c.Query("tag")
	mieruService := service.GetMieruService()
	if mieruService == nil {
		jsonMsg(c, "", common.NewError("mieru service not initialized"))
		return
	}
	result, err := mieruService.GetStatus(tag)
	if err != nil {
		jsonMsg(c, "", err)
		return
	}
	jsonObj(c, result, nil)
}

func (a *ApiService) EnableMieruDebug(c *gin.Context) {
	mieruService := service.GetMieruService()
	if mieruService == nil {
		jsonMsg(c, "", common.NewError("mieru service not initialized"))
		return
	}
	deadline, err := mieruService.EnableTemporaryDebug()
	if err != nil {
		jsonMsg(c, "", err)
		return
	}
	jsonObj(c, map[string]interface{}{
		"debug_until": deadline.Format(time.RFC3339),
	}, nil)
}

func (a *ApiService) GetFleet(c *gin.Context) {
	result, err := a.FleetService.GetFleet()
	jsonObj(c, result, err)
}

func (a *ApiService) SaveFleet(c *gin.Context) {
	var inputs []service.FleetServerInput
	data := c.Request.FormValue("data")
	if err := json.Unmarshal([]byte(data), &inputs); err != nil {
		jsonMsg(c, "save", err)
		return
	}
	if err := a.FleetService.SaveFleet(inputs); err != nil {
		jsonMsg(c, "save", err)
		return
	}
	jsonMsg(c, "save", nil)
}

func (a *ApiService) FleetAction(c *gin.Context) {
	id := strings.TrimSpace(c.Request.FormValue("id"))
	action := strings.TrimSpace(c.Request.FormValue("action"))
	obj, err := a.FleetService.FleetAction(id, action)
	jsonObj(c, obj, err)
}

func (a *ApiService) FleetRefresh(c *gin.Context) {
	id := strings.TrimSpace(c.Request.FormValue("id"))
	server, err := a.FleetService.GetFleetServer(id)
	jsonObj(c, server, err)
}

func (a *ApiService) GetFleetInboundTargets(c *gin.Context) {
	var targets []string
	if err := json.Unmarshal([]byte(c.Query("targets")), &targets); err != nil {
		jsonMsg(c, "targets", err)
		return
	}
	jsonObj(c, a.FleetService.GetFleetInboundTargetInfo(targets), nil)
}

func (a *ApiService) PreviewFleetInboundCreate(c *gin.Context) {
	var plan service.FleetInboundCreatePlan
	if err := json.Unmarshal([]byte(c.Request.FormValue("plan")), &plan); err != nil {
		jsonMsg(c, "preview", err)
		return
	}
	result, err := a.FleetService.PreviewFleetInboundCreate(plan)
	jsonObj(c, result, err)
}

func (a *ApiService) CreateFleetInbound(c *gin.Context) {
	var plan service.FleetInboundCreatePlan
	if err := json.Unmarshal([]byte(c.Request.FormValue("plan")), &plan); err != nil {
		jsonMsg(c, "create", err)
		return
	}
	result, err := a.FleetService.CreateFleetInbound(plan)
	jsonObj(c, result, err)
}

func (a *ApiService) DeleteFleetInbound(c *gin.Context) {
	var request service.FleetInboundDeleteRequest
	if err := json.Unmarshal([]byte(c.Request.FormValue("target")), &request); err != nil {
		jsonMsg(c, "delete", err)
		return
	}
	jsonMsg(c, "delete", a.FleetService.DeleteFleetInbound(request))
}

func (a *ApiService) DeleteLocalFleetInbound(c *gin.Context, username string) {
	var request service.FleetInboundDeleteRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		jsonMsg(c, "delete", err)
		return
	}
	jsonMsg(c, "delete", service.FleetInboundRemoteDelete(request, username, getHostname(c)))
}

func (a *ApiService) GetLocalFleetInboundCapabilities(c *gin.Context) {
	result, err := a.FleetService.LocalFleetInboundCapabilities(getHostname(c))
	jsonObj(c, result, err)
}

func (a *ApiService) PreflightFleetInboundCreate(c *gin.Context) {
	var request service.FleetInboundRemoteRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		jsonMsg(c, "preflight", err)
		return
	}
	data, err := json.Marshal(request)
	if err != nil {
		jsonMsg(c, "preflight", err)
		return
	}
	result, err := service.FleetInboundRemotePreflight(data, getHostname(c))
	jsonObj(c, result, err)
}

func (a *ApiService) CreateLocalFleetInbound(c *gin.Context, username string) {
	var request service.FleetInboundRemoteRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		jsonMsg(c, "create", err)
		return
	}
	data, err := json.Marshal(request)
	if err != nil {
		jsonMsg(c, "create", err)
		return
	}
	result, err := service.FleetInboundRemoteCreate(data, username, getHostname(c))
	jsonObj(c, result, err)
}

func (a *ApiService) GetUpdateStatus(c *gin.Context) {
	status, err := service.GetUpdateStatus()
	jsonObj(c, status, err)
}

func (a *ApiService) ReconcilePorts(c *gin.Context) {
	err := a.ConfigService.SettingService.RebuildAllManagedPortForwarding(&a.ConfigService.InboundService, &a.ConfigService.EndpointService)
	jsonMsg(c, "reconcilePorts", err)
}

func (a *ApiService) RepairPortIssue(c *gin.Context) {
	err := service.RepairPortDriftIssue(c.Request.FormValue("issueId"))
	jsonMsg(c, "repairPortIssue", err)
}

func (a *ApiService) GetOnlines(c *gin.Context) {
	onlines, err := a.StatsService.GetOnlines()
	jsonObj(c, onlines, err)
}

func (a *ApiService) GetClientUsage(c *gin.Context) {
	usage, err := a.ClientService.GetUsageSnapshot()
	jsonObj(c, usage, err)
}

func (a *ApiService) GetLogs(c *gin.Context) {
	count := c.Query("c")
	level := c.Query("l")
	logs := a.ServerService.GetLogs(count, level)
	jsonObj(c, logs, nil)
}

func (a *ApiService) CheckChanges(c *gin.Context) {
	actor := c.Query("a")
	chngKey := c.Query("k")
	count := c.Query("c")
	changes := a.ConfigService.GetChanges(actor, chngKey, count)
	jsonObj(c, changes, nil)
}

func (a *ApiService) GetKeypairs(c *gin.Context) {
	kType := c.Query("k")
	options := c.Query("o")
	keypair := a.ServerService.GenKeypair(kType, options)
	jsonObj(c, keypair, nil)
}

func (a *ApiService) GetDb(c *gin.Context) {
	exclude := c.Query("exclude")
	dbPath, cleanup, err := database.CreateDBBackup(exclude)
	if err != nil {
		logger.Error("create database backup failed:", err)
		c.AbortWithStatusJSON(http.StatusInternalServerError, Msg{Success: false, Msg: "failed to create database backup"})
		return
	}
	defer cleanup()
	c.Header("Cache-Control", "private, no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Type", "application/octet-stream")
	c.FileAttachment(dbPath, "novas_"+time.Now().Format("20060102-150405")+".db")
}

func (a *ApiService) Login(c *gin.Context) {
	started := time.Now()
	releaseVerification, admitted := loginVerificationGate.tryAcquire()
	if !admitted {
		rejectOverloadedLogin(c)
		return
	}
	defer releaseVerification()

	respondInvalidLogin := func() {
		if remaining := 400*time.Millisecond - time.Since(started); remaining > 0 {
			time.Sleep(remaining)
		}
		pureJsonMsg(c, false, "wrong user or password")
	}
	trustedProxies, err := a.SettingService.GetLoginTrustedProxies()
	if err != nil {
		logger.Warning("read trusted proxies failed: ", err)
		trustedProxies = ""
	}
	remoteIP := getRemoteIPWithTrustedProxies(c, trustedProxies)
	var payload struct {
		User string `form:"user" json:"user"`
		Pass string `form:"pass" json:"pass"`
	}
	if err := bindLoginPayload(c, &payload); err != nil {
		recordLoginFailure(remoteIP, &a.AlertService)
		respondInvalidLogin()
		return
	}

	loginUser, sessionEpoch, err := a.UserService.LoginWithSessionEpoch(payload.User, payload.Pass, remoteIP)
	if err != nil {
		if errors.Is(err, service.ErrInvalidCredentials) {
			recordLoginFailure(remoteIP, &a.AlertService)
		} else {
			logger.Warning("login authentication failed: ", err)
		}
		respondInvalidLogin()
		return
	}
	sessionMaxAge, err := a.SettingService.GetSessionMaxAge()
	if err != nil {
		logger.Infof("Unable to get session's max age from DB")
	}

	credentialStatus, err := a.UserService.GetCredentialChangeStatus(loginUser)
	if err != nil {
		logger.Warning("check administrator credential status after login failed: ", err)
		pureJsonMsg(c, false, "login temporarily unavailable")
		return
	}
	completeLoginWithCredentialStatus(c, loginUser, sessionMaxAge, sessionEpoch, credentialStatus)
}

func completeLogin(c *gin.Context, loginUser string, sessionMaxAge int, sessionEpoch uint64) {
	completeLoginWithCredentialStatus(c, loginUser, sessionMaxAge, sessionEpoch, service.CredentialChangeStatus{})
}

func completeLoginWithCredentialStatus(c *gin.Context, loginUser string, sessionMaxAge int, sessionEpoch uint64, credentialStatus service.CredentialChangeStatus) {
	if err := SetLoginUser(c, loginUser, sessionMaxAge, sessionEpoch); err != nil {
		logger.Warning("login session creation failed: ", err)
		pureJsonMsg(c, false, "login temporarily unavailable")
		return
	}

	logger.Info("user ", loginUser, " login success")
	if credentialStatus.Required {
		jsonObj(c, credentialStatus, nil)
		return
	}
	jsonMsg(c, "", nil)
}

func (a *ApiService) GetLoginStatus(c *gin.Context) {
	status, err := a.UserService.GetCredentialChangeStatus(GetLoginUser(c))
	jsonObj(c, status, err)
}

func rejectOverloadedLogin(c *gin.Context) {
	c.Header("Retry-After", "1")
	c.AbortWithStatusJSON(http.StatusTooManyRequests, Msg{Success: false, Msg: "login temporarily unavailable"})
}

const maxLoginRequestBodyBytes = 16 << 10

func bindLoginPayload(c *gin.Context, payload any) error {
	originalBody := c.Request.Body
	defer originalBody.Close()
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, originalBody, maxLoginRequestBodyBytes))
	if err != nil {
		return err
	}
	c.Request.Body = io.NopCloser(bytes.NewReader(body))
	return c.ShouldBind(payload)
}

func (a *ApiService) ChangePass(c *gin.Context) {
	id := c.Request.FormValue("id")
	oldPass := c.Request.FormValue("oldPass")
	newUsername := c.Request.FormValue("newUsername")
	newPass := c.Request.FormValue("newPass")
	if value, ok := c.Get(credentialRotationContextKey); ok {
		status, ok := value.(service.CredentialChangeStatus)
		requestedID, err := strconv.ParseUint(id, 10, 0)
		if !ok || err != nil || uint(requestedID) != status.UserID {
			jsonMsg(c, "", common.NewError("only the default administrator account can be changed"))
			return
		}
	}
	err := a.UserService.ChangePass(id, oldPass, newUsername, newPass)
	if err == nil {
		logger.Info("change user credentials success")
		jsonMsg(c, "save", nil)
	} else {
		logger.Warning("change user credentials failed:", err)
		jsonMsg(c, "", err)
	}
}

func (a *ApiService) Save(c *gin.Context, loginUser string) {
	hostname := getHostname(c)
	obj := c.Request.FormValue("object")
	act := c.Request.FormValue("action")
	data := c.Request.FormValue("data")
	initUsers := c.Request.FormValue("initUsers")
	objs, changed, err := a.ConfigService.Save(obj, act, json.RawMessage(data), initUsers, loginUser, hostname)
	if err != nil {
		jsonMsg(c, "save", err)
		return
	}
	if obj == "settings" && changed {
		if restartErr := a.PanelService.RestartPanel(3 * time.Second); restartErr != nil {
			logger.Warning("schedule panel restart failed:", restartErr)
		}
	}
	err = a.LoadPartialData(c, objs)
	if err != nil {
		jsonMsg(c, obj, err)
	}
}

func (a *ApiService) RestartApp(c *gin.Context) {
	err := a.PanelService.RestartPanel(3 * time.Second)
	jsonMsg(c, "restartApp", err)
}

func (a *ApiService) RestartSb(c *gin.Context) {
	if service.IsMaintenanceMode() {
		jsonMsg(c, "restartSb", common.NewError("maintenance mode is active; resume the proxy data plane before restarting sing-box"))
		return
	}
	err := a.ConfigService.RestartCore()
	jsonMsg(c, "restartSb", err)
}

func (a *ApiService) LinkConvert(c *gin.Context) {
	link := c.Request.FormValue("link")
	result, _, err := util.GetOutbound(link, 0)
	jsonObj(c, result, err)
}

func (a *ApiService) SubConvert(c *gin.Context) {
	link := c.Request.FormValue("link")
	result, err := util.GetExternalSub(link)
	jsonObj(c, result, err)
}

func (a *ApiService) ImportDb(c *gin.Context) {
	clearReadDeadline, ok := limitDatabaseUploadRequest(c)
	if !ok {
		return
	}
	defer clearReadDeadline()
	releaseUpload, err := acquireDatabaseUpload()
	if err != nil {
		jsonMsg(c, "", err)
		return
	}
	defer releaseUpload()
	releaseBackupGuard, err := service.AcquireRemoteBackupRestoreGuard()
	if err != nil {
		jsonMsg(c, "", err)
		return
	}
	defer releaseBackupGuard()
	file, _, err := c.Request.FormFile("db")
	if err != nil {
		jsonMsg(c, "", err)
		return
	}
	defer file.Close()
	// The lifecycle service serializes import against saves/resume and carries
	// any active pause into the replacement DB before swapping it into service.
	err = service.GetMaintenanceService().ImportDatabase(file)
	jsonMsg(c, "", err)
}

func (a *ApiService) ValidateDb(c *gin.Context) {
	clearReadDeadline, ok := limitDatabaseUploadRequest(c)
	if !ok {
		return
	}
	defer clearReadDeadline()
	releaseUpload, err := acquireDatabaseUpload()
	if err != nil {
		jsonMsg(c, "", err)
		return
	}
	defer releaseUpload()
	file, _, err := c.Request.FormFile("db")
	if err != nil {
		jsonMsg(c, "", err)
		return
	}
	defer file.Close()
	report, err := database.ValidateDBWithConfigValidator(
		file,
		database.RestoreSnapshotConfigValidator(service.ValidateRestoreSnapshotConfig),
	)
	jsonObj(c, report, err)
}

func limitDatabaseUploadRequest(c *gin.Context) (func(), bool) {
	if c.Request.ContentLength > maxDatabaseUploadBodySize {
		jsonMsg(c, "", common.NewError("database upload exceeds the 1 GiB limit"))
		return nil, false
	}
	controller := http.NewResponseController(c.Writer)
	body := &databaseUploadReadTimeoutBody{
		ReadCloser: c.Request.Body,
		controller: controller,
		startedAt:  time.Now(),
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, body, maxDatabaseUploadBodySize)
	return func() { _ = controller.SetReadDeadline(time.Time{}) }, true
}

func limitRequestBody(c *gin.Context, maxBytes int64) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBytes)
}

func acquireDatabaseUpload() (func(), error) {
	if !databaseUploadGate.TryLock() {
		return nil, common.NewError("another database upload or validation is in progress")
	}
	return databaseUploadGate.Unlock, nil
}

type databaseUploadReadTimeoutBody struct {
	io.ReadCloser
	controller *http.ResponseController
	startedAt  time.Time
}

func (b *databaseUploadReadTimeoutBody) Read(p []byte) (int, error) {
	deadline := databaseUploadReadDeadline(b.startedAt, time.Now())
	if err := b.controller.SetReadDeadline(deadline); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return 0, err
	}
	return b.ReadCloser.Read(p)
}

func databaseUploadReadDeadline(startedAt, now time.Time) time.Time {
	deadline := now.Add(databaseUploadReadIdleTimeout)
	if maxDeadline := startedAt.Add(databaseUploadMaxDuration); deadline.After(maxDeadline) {
		return maxDeadline
	}
	return deadline
}

func (a *ApiService) Logout(c *gin.Context) {
	loginUser := GetLoginUser(c)
	if loginUser != "" {
		if err := RevokeCurrentSession(c); err != nil {
			jsonMsg(c, "", err)
			return
		}
		logger.Infof("user %s logout", loginUser)
	}
	jsonMsg(c, "", ClearSession(c))
}

func (a *ApiService) LoadTokens() ([]byte, error) {
	return a.UserService.LoadTokens()
}

func (a *ApiService) LoadTokenSnapshot() ([]byte, uint64, error) {
	return a.UserService.LoadTokenSnapshot()
}

func (a *ApiService) GetTokens(c *gin.Context) {
	loginUser := GetLoginUser(c)
	tokens, err := a.UserService.GetUserTokens(loginUser)
	jsonObj(c, tokens, err)
}

func (a *ApiService) AddToken(c *gin.Context) {
	loginUser := GetLoginUser(c)
	expiry := c.Request.FormValue("expiry")
	expiryInt, err := strconv.ParseInt(expiry, 10, 64)
	if err != nil {
		jsonMsg(c, "", err)
		return
	}
	desc := c.Request.FormValue("desc")
	token, err := a.UserService.AddToken(loginUser, expiryInt, desc)
	jsonObj(c, token, err)
}

func (a *ApiService) DeleteToken(c *gin.Context) {
	loginUser := GetLoginUser(c)
	tokenId := c.Request.FormValue("id")
	err := a.UserService.DeleteToken(tokenId, loginUser)
	jsonMsg(c, "", err)
}

func (a *ApiService) GetSingboxConfig(c *gin.Context) {
	rawConfig, err := a.ConfigService.GetConfig("")
	if err != nil {
		c.Status(400)
		_, _ = c.Writer.WriteString(err.Error())
		return
	}
	c.Header("Content-Type", "application/json")
	c.Header("Content-Disposition", "attachment; filename=config_"+time.Now().Format("20060102-150405")+".json")
	if _, err := c.Writer.Write(*rawConfig); err != nil {
		logger.Warning("write config download failed: ", err)
	}
}

func (a *ApiService) GetCheckOutbound(c *gin.Context) {
	tag := c.Query("tag")
	if strings.TrimSpace(c.Query("link")) != "" {
		jsonObj(c, nil, errors.New("custom outbound test URLs are not supported"))
		return
	}
	result := a.ConfigService.CheckOutbound(tag, "")
	jsonObj(c, result, nil)
}

func (a *ApiService) ActivityRecording(c *gin.Context) {
	id, err := strconv.ParseUint(c.PostForm("id"), 10, 32)
	enabled, flagErr := strconv.ParseBool(c.PostForm("enabled"))
	if err != nil || flagErr != nil || id == 0 {
		jsonMsg(c, "failed", errors.New("invalid activity settings"))
		return
	}
	jsonObj(c, enabled, service.ConfigureActivity(uint(id), enabled))
}

func (a *ApiService) ActivityHistory(c *gin.Context, fleet bool) {
	days, _ := strconv.Atoi(c.DefaultQuery("days", "1"))
	if fleet {
		r, err := a.FleetService.GetFleetActivity(days)
		jsonObj(c, r, err)
	} else {
		r, err := service.LocalActivity(days)
		jsonObj(c, r, err)
	}
}
