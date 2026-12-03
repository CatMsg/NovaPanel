package sub

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"time"

	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/database/model"
	"github.com/CatMsg/NovaPanel/service"
)

type SubService struct {
	service.SettingService
	LinkService
}

type plainSubscriptionSnapshot struct {
	client         *model.Client
	visibilityKey  string
	showInfo       bool
	encode         bool
	updateInterval int
}

func (s *SubService) GetSubs(subId string) (*string, []string, error) {
	return s.GetSubsContext(context.Background(), subId)
}

func (s *SubService) GetSubsContext(ctx context.Context, subId string) (*string, []string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	snapshot, err := readSubscriptionSnapshot(func() (plainSubscriptionSnapshot, error) {
		client, err := s.getClientBySubId(subId)
		if err != nil {
			return plainSubscriptionSnapshot{}, err
		}
		if err := filterExcludedInboundLinks(client); err != nil {
			return plainSubscriptionSnapshot{}, err
		}
		visibilityKey, err := subscriptionVisibilityCacheKey(client)
		if err != nil {
			return plainSubscriptionSnapshot{}, err
		}
		showInfo, err := s.SettingService.GetSubShowInfo()
		if err != nil {
			return plainSubscriptionSnapshot{}, err
		}
		encode, err := s.SettingService.GetSubEncode()
		if err != nil {
			return plainSubscriptionSnapshot{}, err
		}
		updateInterval, err := s.SettingService.GetSubUpdates()
		if err != nil {
			return plainSubscriptionSnapshot{}, err
		}
		return plainSubscriptionSnapshot{
			client: client, visibilityKey: visibilityKey, showInfo: showInfo,
			encode: encode, updateInterval: updateInterval,
		}, nil
	})
	if err != nil {
		return nil, nil, err
	}
	client := snapshot.Data.client
	cacheKey := "plain:" + strings.TrimSpace(subId) + ":" + snapshot.Data.visibilityKey
	if body, headers, ok := getCachedSubResultAtVersion(cacheKey, snapshot.Version); ok {
		return body, headers, nil
	}

	clientInfo := ""
	if snapshot.Data.showInfo {
		clientInfo = s.getClientInfo(client)
	}

	linksArray, err := s.LinkService.GetLinksContext(ctx, &client.Links, "all", clientInfo)
	if err != nil {
		return nil, nil, err
	}
	result := strings.Join(linksArray, "\n")

	headers := getClientSubscriptionHeaders(client, snapshot.Data.updateInterval)

	if snapshot.Data.encode {
		result = base64.StdEncoding.EncodeToString([]byte(result))
	}

	storeCachedSubResultAtVersion(cacheKey, result, headers, snapshot.Version)
	return &result, headers, nil
}

func (j *SubService) getClientBySubId(subId string) (*model.Client, error) {
	db := database.GetDB()
	client := &model.Client{}
	err := db.Model(model.Client{}).Where("enable = true and name = ?", subId).First(client).Error
	if err != nil {
		return nil, err
	}
	return client, nil
}

func (s *SubService) getClientHeaders(client *model.Client) []string {
	updateInterval, _ := s.SettingService.GetSubUpdates()
	return getClientSubscriptionHeaders(client, updateInterval)
}

func (s *SubService) getClientInfo(c *model.Client) string {
	now := time.Now().Unix()

	var result []string
	usage := resolveClientSubscriptionUsage(c)
	if c.Volume > 0 || usage.inherited {
		result = append(result, fmt.Sprintf("%s%s", s.formatTraffic(usage.remaining), "📊"))
	}
	if c.Expiry > 0 {
		result = append(result, fmt.Sprintf("%d%s⏳", (c.Expiry-now)/86400, "Days"))
	}
	if len(result) > 0 {
		return " " + strings.Join(result, " ")
	} else {
		return " ♾"
	}
}

func (s *SubService) formatTraffic(trafficBytes int64) string {
	if trafficBytes < 1024 {
		return fmt.Sprintf("%.2fB", float64(trafficBytes)/float64(1))
	} else if trafficBytes < (1024 * 1024) {
		return fmt.Sprintf("%.2fKB", float64(trafficBytes)/float64(1024))
	} else if trafficBytes < (1024 * 1024 * 1024) {
		return fmt.Sprintf("%.2fMB", float64(trafficBytes)/float64(1024*1024))
	} else if trafficBytes < (1024 * 1024 * 1024 * 1024) {
		return fmt.Sprintf("%.2fGB", float64(trafficBytes)/float64(1024*1024*1024))
	} else if trafficBytes < (1024 * 1024 * 1024 * 1024 * 1024) {
		return fmt.Sprintf("%.2fTB", float64(trafficBytes)/float64(1024*1024*1024*1024))
	} else {
		return fmt.Sprintf("%.2fEB", float64(trafficBytes)/float64(1024*1024*1024*1024*1024))
	}
}
