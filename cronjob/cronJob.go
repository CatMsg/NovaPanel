package cronjob

import (
	"time"

	"github.com/CatMsg/NovaPanel/database"
	"github.com/robfig/cron/v3"
)

type CronJob struct {
	cron *cron.Cron
}

// Keep chart history bounded without exposing its retention as a setting.
const trafficStatsRetentionDays = 30

func NewCronJob() *CronJob {
	return &CronJob{}
}

func newScheduler(loc *time.Location) *cron.Cron {
	return cron.New(
		cron.WithLocation(loc),
		cron.WithSeconds(),
		cron.WithChain(cron.SkipIfStillRunning(cron.DefaultLogger)),
	)
}

func (c *CronJob) Start(loc *time.Location) error {
	c.cron = newScheduler(loc)
	jobs := []struct {
		spec string
		job  cron.Job
	}{
		{"@every 10s", NewStatsJob(true)},
		{"@every 10s", NewTrafficBudgetJob()},
		{"@every 1m", NewDepleteJob()},
		{"@every 5s", NewCheckCoreJob()},
		{"@every 10m", NewWALCheckpointJob()},
		{"@every 1m", NewAlertJob()},
		{"@hourly", cron.FuncJob(database.PruneSubscriptionEvents)},
		{"@daily", NewDelStatsJob(trafficStatsRetentionDays)},
	}
	for _, scheduled := range jobs {
		if _, err := c.cron.AddJob(scheduled.spec, scheduled.job); err != nil {
			return err
		}
	}
	c.cron.Start()

	return nil
}

func (c *CronJob) Stop() {
	if c.cron != nil {
		ctx := c.cron.Stop()
		<-ctx.Done()
	}
}
