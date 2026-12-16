package app

import (
	"errors"
	"fmt"
	"log"
	"sync"

	"github.com/CatMsg/NovaPanel/config"
	"github.com/CatMsg/NovaPanel/core"
	"github.com/CatMsg/NovaPanel/cronjob"
	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/logger"
	"github.com/CatMsg/NovaPanel/service"
	"github.com/CatMsg/NovaPanel/sub"
	"github.com/CatMsg/NovaPanel/web"

	"github.com/op/go-logging"
)

type APP struct {
	service.SettingService
	deferredStartup sync.WaitGroup
	configService   *service.ConfigService
	masqueService   *service.MasqueService
	mieruService    *service.MieruService
	failoverService *service.FailoverService
	webServer       *web.Server
	subServer       *sub.Server
	cronJob         *cronjob.CronJob
	core            *core.Core
	runtimeSettings map[string]string
}

func NewApp() *APP {
	return &APP{}
}

func (a *APP) Init() error {
	log.Printf("%v %v", config.GetName(), config.GetVersion())

	a.initLog()

	err := database.InitDB(config.GetDBPath())
	if err != nil {
		return err
	}

	if err := service.InitSSHListenPorts(); err != nil {
		logger.Warning("init ssh listen ports failed:", err)
	}

	// Initialize defaults only when this is a new installation; partial settings are rejected.
	if _, err := a.SettingService.GetAllSetting(); err != nil {
		return err
	}
	if err := service.RebuildManagedPortEntries(); err != nil {
		return err
	}

	a.core = core.NewCore()
	a.masqueService = service.NewMasqueService()
	service.SetMasqueService(a.masqueService)
	a.mieruService = service.NewMieruService()
	service.SetMieruService(a.mieruService)
	core.SetMieruSourceIPsResolver(a.mieruService.SourceIPsForUser)

	a.cronJob = cronjob.NewCronJob()
	a.webServer = web.NewServer()
	a.subServer = sub.NewServer()

	a.configService = service.NewConfigService(a.core)
	a.failoverService = service.NewFailoverService(a.configService)
	service.SetSubServerRestartFunc(a.subServer.Restart)
	if err := service.GetMaintenanceService().Initialize(); err != nil {
		logger.Warning("load maintenance mode failed; keeping proxy data plane paused: ", err)
	}

	return nil
}

func (a *APP) Start() (startErr error) {
	var cleanup []func()
	developmentSafeMode := config.IsDevelopmentSafeMode()
	defer func() {
		if startErr == nil {
			a.recordRuntimeSettings()
			return
		}
		for i := len(cleanup) - 1; i >= 0; i-- {
			cleanup[i]()
		}
	}()

	if !developmentSafeMode {
		if err := service.GetTrafficBudgetService().Initialize(); err != nil {
			logger.Warning("initialize VPS traffic budget protection failed:", err)
		}
	}
	loc, err := a.SettingService.GetTimeLocation()
	if err != nil {
		return err
	}

	cleanup = append(cleanup, a.cronJob.Stop)
	if !developmentSafeMode {
		err = a.cronJob.Start(loc)
		if err != nil {
			return err
		}
	}

	cleanup = append(cleanup, func() {
		if err := a.webServer.Stop(); err != nil {
			logger.Warning("rollback Web Server start err:", err)
		}
	})
	err = a.webServer.Start()
	if err != nil {
		return err
	}

	cleanup = append(cleanup, func() {
		if err := a.subServer.Stop(); err != nil {
			logger.Warning("rollback Sub Server start err:", err)
		}
	})
	err = a.subServer.Start()
	if err != nil {
		return err
	}
	if developmentSafeMode {
		logger.Info("local development safe mode: proxy listeners, scheduled jobs, remote backups, and host firewall changes are disabled")
		cleanup = nil
		return nil
	}
	cleanup = append(cleanup, service.StopRemoteBackupScheduler)
	service.StartRemoteBackupScheduler()

	err = a.configService.StartCore()
	if err != nil {
		logger.Error(err)
	}

	a.launchBackgroundStartup(a.runDeferredStartupTasks)
	cleanup = nil

	return nil
}

func (a *APP) launchBackgroundStartup(task func()) {
	a.deferredStartup.Add(1)
	go func() {
		defer a.deferredStartup.Done()
		task()
	}()
}

func (a *APP) runDeferredStartupTasks() {
	if a.failoverService != nil {
		a.failoverService.Start()
	}
	if err := (&service.LoginGuardService{}).SyncLoginProtection(); err != nil {
		logger.Warning("sync login protection failed:", err)
	}
	if a.masqueService != nil {
		if err := a.masqueService.SyncFromDB(); err != nil {
			logger.Warning("rebuild masque service failed:", err)
		}
	}
	if a.mieruService != nil {
		if err := a.mieruService.SyncFromDB(); err != nil {
			logger.Warning("rebuild mieru service failed:", err)
		}
		a.mieruService.StartWatchdog()
	}

	if err := a.SettingService.RebuildAllManagedPortForwarding(&a.configService.InboundService, &a.configService.EndpointService); err != nil {
		logger.Warning("rebuild all managed port forwarding failed:", err)
	}
}

func (a *APP) Stop() {
	a.deferredStartup.Wait()
	service.StopRemoteBackupScheduler()
	if a.failoverService != nil {
		a.failoverService.Stop()
	}
	if a.cronJob != nil {
		a.cronJob.Stop()
	}
	if a.subServer != nil {
		if err := a.subServer.Stop(); err != nil {
			logger.Warning("stop Sub Server err:", err)
		}
	}
	if a.webServer != nil {
		if err := a.webServer.Stop(); err != nil {
			logger.Warning("stop Web Server err:", err)
		}
	}
	if a.configService != nil {
		if err := a.configService.StopCore(); err != nil {
			logger.Warning("stop Core err:", err)
		}
	}
	if a.masqueService != nil {
		if err := a.masqueService.Stop(); err != nil {
			logger.Warning("stop Masque Service err:", err)
		}
	}
	if a.mieruService != nil {
		if err := a.mieruService.Stop(); err != nil {
			logger.Warning("stop Mieru Service err:", err)
		}
	}
}

func (a *APP) initLog() {
	switch config.GetLogLevel() {
	case config.Debug:
		logger.InitLogger(logging.DEBUG)
	case config.Info:
		logger.InitLogger(logging.INFO)
	case config.Warn:
		logger.InitLogger(logging.WARNING)
	case config.Error:
		logger.InitLogger(logging.ERROR)
	default:
		log.Fatal("unknown log level:", config.GetLogLevel())
	}
}

func (a *APP) RestartApp() error {
	previousSettings := cloneStringSettings(a.runtimeSettings)
	attemptedSettings, snapshotErr := a.SettingService.GetPanelRestartSettings()
	if snapshotErr != nil {
		logger.Warning("capture listener settings before restart failed:", snapshotErr)
	}
	a.Stop()
	if err := a.Start(); err == nil {
		return nil
	} else if snapshotErr != nil || len(previousSettings) == 0 || len(attemptedSettings) == 0 {
		return err
	} else {
		startErr := err
		if rollbackErr := a.SettingService.RestorePanelRestartSettingsIfUnchanged(attemptedSettings, previousSettings); rollbackErr != nil {
			return errors.Join(startErr, fmt.Errorf("restore previous listener settings: %w", rollbackErr))
		}
		if retryErr := a.Start(); retryErr != nil {
			return errors.Join(startErr, fmt.Errorf("restart after restoring previous listener settings: %w", retryErr))
		}
		return fmt.Errorf("restart with new settings failed; previous listener settings were restored and service restarted: %w", startErr)
	}
}

func (a *APP) recordRuntimeSettings() {
	settings, err := a.SettingService.GetPanelRestartSettings()
	if err != nil {
		logger.Warning("capture active listener settings failed:", err)
		return
	}
	a.runtimeSettings = settings
}

func cloneStringSettings(source map[string]string) map[string]string {
	if len(source) == 0 {
		return nil
	}
	copy := make(map[string]string, len(source))
	for key, value := range source {
		copy[key] = value
	}
	return copy
}

func (a *APP) GetCore() *core.Core {
	return a.core
}
