package service

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/CatMsg/NovaPanel/core"
	"github.com/CatMsg/NovaPanel/database"
)

func ActivityTracker() *core.ConnTracker {
	if corePtr == nil || !corePtr.IsRunning() {
		return nil
	}
	box := corePtr.GetInstance()
	if box == nil {
		return nil
	}
	return box.ConnTracker()
}
func ActivityEnabled(id uint, name string) bool {
	tracker := ActivityTracker()
	return tracker != nil && tracker.ActivityEnabled(id, name)
}
func ConfigureActivity(id uint, enabled bool) error {
	if id == 0 {
		return fmt.Errorf("invalid client id")
	}
	tracker := ActivityTracker()
	if tracker == nil {
		return fmt.Errorf("core is not running")
	}
	return tracker.ConfigureActivity(id, enabled)
}

func LocalActivity(days int) ([]SessionView, error) {
	if days != 1 && days != 7 && days != 30 {
		return nil, fmt.Errorf("invalid activity period")
	}
	var records []struct{ Payload string }
	if err := database.GetDB().Table("network_activity").Select("payload").Where("ended>=?", time.Now().Add(-time.Duration(days)*24*time.Hour).Unix()).Order("ended DESC,id DESC").Limit(500).Find(&records).Error; err != nil {
		return nil, err
	}
	result := make([]SessionView, 0, len(records))
	for _, record := range records {
		var s SessionView
		if err := json.Unmarshal([]byte(record.Payload), &s); err != nil {
			return nil, err
		}
		s.SourceIP = sourceIPFromSessionSource(s.Source)
		s.Kind = "sing-box"
		result = append(result, s)
	}
	return result, nil
}
func (s *FleetService) GetFleetActivity(days int) (*FleetSessions, error) {
	local, err := LocalActivity(days)
	if err != nil {
		return nil, err
	}
	return s.collectSessions(local, "network-activity", fmt.Sprintf("days=%d", days))
}
