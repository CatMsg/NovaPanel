package service

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"

	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/database/model"
	"github.com/CatMsg/NovaPanel/logger"
	"github.com/CatMsg/NovaPanel/util"
	"github.com/CatMsg/NovaPanel/util/common"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type ClientService struct{}

type ClientUsageSnapshot struct {
	ID   uint  `json:"id"`
	Up   int64 `json:"up"`
	Down int64 `json:"down"`
}

const (
	clientWriteBatchSize      = 25
	smallRecordWriteBatchSize = 100
	changeWriteBatchSize      = smallRecordWriteBatchSize
)

func upsertClientsInBatches(tx *gorm.DB, clients []*model.Client) error {
	if len(clients) == 0 {
		return nil
	}
	return tx.Clauses(clause.OnConflict{UpdateAll: true}).CreateInBatches(clients, clientWriteBatchSize).Error
}

func (s *ClientService) GetByName(name string) (*model.Client, error) {
	db := database.GetDB()
	client := &model.Client{}
	if err := db.Model(model.Client{}).Where("name = ?", name).Order("enable DESC, id ASC").First(client).Error; err != nil {
		return nil, err
	}
	return client, nil
}

func decodeClientInboundIDs(raw json.RawMessage) ([]uint, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var inboundIDs []uint
	if err := json.Unmarshal(raw, &inboundIDs); err != nil {
		return nil, err
	}
	return inboundIDs, nil
}

func decodeClientLinks(raw json.RawMessage) ([]map[string]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var links []map[string]string
	if err := json.Unmarshal(raw, &links); err != nil {
		return nil, err
	}
	return links, nil
}

func encodeClientInboundIDs(inboundIDs []uint) (json.RawMessage, error) {
	if len(inboundIDs) == 0 {
		return json.RawMessage("[]"), nil
	}
	data, err := json.MarshalIndent(inboundIDs, "", "  ")
	if err != nil {
		return nil, err
	}
	return data, nil
}

func encodeClientLinks(links []map[string]string) (json.RawMessage, error) {
	if len(links) == 0 {
		return json.RawMessage("[]"), nil
	}
	data, err := json.MarshalIndent(links, "", "  ")
	if err != nil {
		return nil, err
	}
	return data, nil
}

func filterClientLinks(links []map[string]string, keep func(map[string]string) bool) []map[string]string {
	if len(links) == 0 {
		return nil
	}
	filtered := make([]map[string]string, 0, len(links))
	for _, link := range links {
		if keep(link) {
			filtered = append(filtered, link)
		}
	}
	return filtered
}

func (s *ClientService) collectClientIDsByInboundID(tx *gorm.DB, inboundID uint) ([]uint, error) {
	var clientIDs []uint
	err := tx.Raw("SELECT clients.id FROM clients, json_each(clients.inbounds) AS je WHERE je.value = ?", inboundID).Scan(&clientIDs).Error
	if err != nil {
		return nil, err
	}
	return clientIDs, nil
}

func (s *ClientService) Get(id string) (*[]model.Client, error) {
	if id == "" {
		return s.GetAll()
	}
	return s.getById(id)
}

func (s *ClientService) getById(id string) (*[]model.Client, error) {
	db := database.GetDB()
	var client []model.Client
	err := db.Model(model.Client{}).Where("id in ?", strings.Split(id, ",")).Scan(&client).Error
	if err != nil {
		return nil, err
	}
	if len(client) == 0 {
		return &client, nil
	}

	needsResetLocation := false
	for i := range client {
		if client[i].AutoReset && !client[i].DelayStart {
			needsResetLocation = true
			break
		}
	}
	if !needsResetLocation {
		return &client, nil
	}

	resetLocation, err := (&SettingService{}).GetTimeLocation()
	if err != nil {
		return nil, err
	}
	for i := range client {
		if !client[i].AutoReset || client[i].DelayStart ||
			(client[i].NextReset > 0 && isClientMonthlyReset(client[i].NextReset, resetLocation)) {
			continue
		}
		// Older panels could persist an enabled monthly reset with a missing or
		// malformed date. Repair only the edit response; GET must not write data.
		if err := normalizeClientResetSchedule(&client[i], time.Now().Unix(), resetLocation); err != nil {
			return nil, err
		}
	}

	return &client, nil
}

func (s *ClientService) GetAll() (*[]model.Client, error) {
	db := database.GetDB()
	var clients []model.Client
	err := db.Model(model.Client{}).
		Select("`id`, `enable`, `name`, `desc`, `group`, `inbounds`, `up`, `down`, `volume`, `expiry`, `upload_limit`, `download_limit`").
		Scan(&clients).Error
	if err != nil {
		return nil, err
	}
	return &clients, nil
}

func (s *ClientService) GetUsageSnapshot() ([]ClientUsageSnapshot, error) {
	var usage []ClientUsageSnapshot
	err := database.GetDB().Model(&model.Client{}).
		Select("id", "up", "down").
		Order("id ASC").
		Find(&usage).Error
	if usage == nil {
		usage = []ClientUsageSnapshot{}
	}
	return usage, err
}

func (s *ClientService) GetAllEnabledWithLinks() ([]model.Client, error) {
	db := database.GetDB()
	var clients []model.Client
	err := db.Model(model.Client{}).
		Where("enable = true").
		Find(&clients).Error
	if err != nil {
		return nil, err
	}
	return clients, nil
}

func (s *ClientService) Save(tx *gorm.DB, act string, data json.RawMessage, hostname string) ([]uint, error) {
	var err error
	var inboundIds []uint

	switch act {
	case "new", "edit":
		var client model.Client
		err = json.Unmarshal(data, &client)
		if err != nil {
			return nil, err
		}
		if err = validateClientRateLimits(&client); err != nil {
			return nil, err
		}
		if act == "edit" {
			if client.ResetScheduleChanged != nil && !*client.ResetScheduleChanged {
				if err = s.preserveClientResetSchedule(tx, &client); err != nil {
					return nil, err
				}
			}
			if err = s.preserveClientTrafficCounters(tx, &client); err != nil {
				return nil, err
			}
			if err = s.preserveClientDisableState(tx, &client); err != nil {
				return nil, err
			}
			err = s.preserveClientHistory(tx, &client)
			if err != nil {
				return nil, err
			}
		}
		resetLocation, locationErr := (&SettingService{}).getTimeLocationTx(tx)
		if locationErr != nil {
			return nil, locationErr
		}
		if err = normalizeClientResetSchedule(&client, time.Now().Unix(), resetLocation); err != nil {
			return nil, err
		}
		if act == "new" {
			client.ManualDisabled = !client.Enable
		}
		err = s.updateLinksWithFixedInbounds(tx, []*model.Client{&client}, hostname)
		if err != nil {
			return nil, err
		}
		if act == "edit" {
			// Find changed inbounds
			inboundIds, err = s.findInboundsChanges(tx, &client, false)
			if err != nil {
				return nil, err
			}
		} else {
			err = json.Unmarshal(client.Inbounds, &inboundIds)
			if err != nil {
				return nil, err
			}
		}
		err = tx.Save(&client).Error
		if err != nil {
			return nil, err
		}
	case "addbulk":
		var clients []*model.Client
		err = json.Unmarshal(data, &clients)
		if err != nil {
			return nil, err
		}
		if len(clients) == 0 {
			return nil, common.NewError("at least one client is required")
		}
		resetLocation, locationErr := (&SettingService{}).getTimeLocationTx(tx)
		if locationErr != nil {
			return nil, locationErr
		}
		for _, client := range clients {
			if err = validateClientRateLimits(client); err != nil {
				return nil, err
			}
			if err = normalizeClientResetSchedule(client, time.Now().Unix(), resetLocation); err != nil {
				return nil, err
			}
			client.ManualDisabled = !client.Enable
		}
		err = json.Unmarshal(clients[0].Inbounds, &inboundIds)
		if err != nil {
			return nil, err
		}
		err = s.updateLinksWithFixedInbounds(tx, clients, hostname)
		if err != nil {
			return nil, err
		}
		err = upsertClientsInBatches(tx, clients)
		if err != nil {
			return nil, err
		}
	case "editbulk":
		var edits []struct {
			*model.Client
			EnableIfEligible *bool `json:"enableIfEligible"`
		}
		err = json.Unmarshal(data, &edits)
		if err != nil {
			return nil, err
		}
		clients := make([]*model.Client, 0, len(edits))
		now := time.Now().Unix()
		for _, edit := range edits {
			client := edit.Client
			if err = validateClientRateLimits(client); err != nil {
				return nil, err
			}
			if err = s.preserveBulkClientState(tx, client, edit.EnableIfEligible, now); err != nil {
				return nil, err
			}
			clients = append(clients, client)
			err = s.preserveClientHistory(tx, client)
			if err != nil {
				return nil, err
			}
			changedInboundIds, err := s.findInboundsChanges(tx, client, true)
			if err != nil {
				return nil, err
			}
			if len(changedInboundIds) > 0 {
				inboundIds = common.UnionUintArray(inboundIds, changedInboundIds)
			}
		}
		if len(inboundIds) > 0 {
			err = s.updateLinksWithFixedInbounds(tx, clients, hostname)
			if err != nil {
				return nil, err
			}
		}
		err = upsertClientsInBatches(tx, clients)
		if err != nil {
			return nil, err
		}
	case "delbulk":
		var ids []uint
		err = json.Unmarshal(data, &ids)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			var client model.Client
			err = tx.Where("id = ?", id).First(&client).Error
			if err != nil {
				return nil, err
			}
			var clientInbounds []uint
			err = json.Unmarshal(client.Inbounds, &clientInbounds)
			if err != nil {
				return nil, err
			}
			inboundIds = common.UnionUintArray(inboundIds, clientInbounds)
		}
		err = tx.Where("id in ?", ids).Delete(model.Client{}).Error
		if err != nil {
			return nil, err
		}
	case "del":
		var id uint
		err = json.Unmarshal(data, &id)
		if err != nil {
			return nil, err
		}
		var client model.Client
		err = tx.Where("id = ?", id).First(&client).Error
		if err != nil {
			return nil, err
		}
		err = json.Unmarshal(client.Inbounds, &inboundIds)
		if err != nil {
			return nil, err
		}
		err = tx.Where("id = ?", id).Delete(model.Client{}).Error
		if err != nil {
			return nil, err
		}
	default:
		return nil, common.NewErrorf("unknown action: %s", act)
	}

	if act != "del" && act != "delbulk" {
		if err := validateSavedMasqueGrants(tx, inboundIds); err != nil {
			return nil, err
		}
	}
	return inboundIds, nil
}

func validateClientRateLimits(client *model.Client) error {
	if client == nil {
		return common.NewError("client is required")
	}
	if client.UploadLimit < 0 || client.DownloadLimit < 0 {
		return common.NewError("upload and download limits cannot be negative")
	}
	return nil
}

const maxClientResetDays = 36500

func normalizeClientResetSchedule(client *model.Client, now int64, location *time.Location) error {
	if client == nil {
		return nil
	}
	if !client.AutoReset {
		client.NextReset = 0
		if client.DelayStart {
			if client.ResetDays < 1 {
				client.ResetDays = 1
			}
			if client.ResetDays > maxClientResetDays {
				return common.NewErrorf("首次使用后的有效天数不能超过 %d 天", maxClientResetDays)
			}
		}
		return nil
	}
	if client.DelayStart {
		client.NextReset = 0
		return nil
	}
	if location == nil {
		location = time.UTC
	}
	if client.NextReset <= 0 || !isClientMonthlyReset(client.NextReset, location) {
		// Normalize legacy or timezone-stale schedules on save. A reset date is
		// always derived from the panel timezone; repairing it must not reset usage.
		client.NextReset = nextClientMonthlyReset(now, location)
	}
	return nil
}

func nextClientMonthlyReset(timestamp int64, location *time.Location) int64 {
	if location == nil {
		location = time.UTC
	}
	now := time.Unix(timestamp, 0).In(location)
	next := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, location)
	if !next.After(now) {
		next = next.AddDate(0, 1, 0)
	}
	return next.Unix()
}

func isClientMonthlyReset(timestamp int64, location *time.Location) bool {
	if timestamp <= 0 {
		return false
	}
	if location == nil {
		location = time.UTC
	}
	local := time.Unix(timestamp, 0).In(location)
	return local.Day() == 1 && local.Hour() == 0 && local.Minute() == 0 && local.Second() == 0
}

func (s *ClientService) preserveBulkClientState(tx *gorm.DB, client *model.Client, enableIfEligible *bool, now int64) error {
	if client == nil || client.Id == 0 {
		return nil
	}
	var current model.Client
	if err := tx.Model(model.Client{}).
		Select("up", "down", "total_up", "total_down", "delay_start", "auto_reset", "reset_days", "next_reset", "enable", "manual_disabled").
		Where("id = ?", client.Id).
		First(&current).Error; err != nil {
		return err
	}
	client.Up = current.Up
	client.Down = current.Down
	client.TotalUp = current.TotalUp
	client.TotalDown = current.TotalDown
	client.DelayStart = current.DelayStart
	client.AutoReset = current.AutoReset
	client.ResetDays = current.ResetDays
	client.NextReset = current.NextReset
	if enableIfEligible == nil {
		// Older API clients specify the desired enable state directly.
		applyClientDisableTransition(client, current.Enable, current.ManualDisabled)
		return nil
	}
	// The list in an open bulk editor can predate a manual suspension or a
	// quota update. Use the saved state and counters, not the browser snapshot.
	client.Enable = current.Enable
	client.ManualDisabled = current.ManualDisabled
	if (client.Volume > 0 && client.Up+client.Down >= client.Volume) || (client.Expiry > 0 && client.Expiry <= now) {
		// Applying a stricter limit is automatic depletion, not a manual ban.
		client.Enable = false
	} else if *enableIfEligible {
		client.Enable = true
		client.ManualDisabled = false
	}
	return nil
}

func (s *ClientService) preserveClientDisableState(tx *gorm.DB, client *model.Client) error {
	if client == nil || client.Id == 0 {
		return nil
	}
	var current struct {
		Enable         bool
		ManualDisabled bool
	}
	if err := tx.Table("clients").Select("enable", "manual_disabled").Where("id = ?", client.Id).First(&current).Error; err != nil {
		return err
	}
	applyClientDisableTransition(client, current.Enable, current.ManualDisabled)
	return nil
}

func applyClientDisableTransition(client *model.Client, wasEnabled, wasManuallyDisabled bool) {
	switch {
	case wasEnabled && !client.Enable:
		client.ManualDisabled = true
	case !wasEnabled && client.Enable:
		client.ManualDisabled = false
	default:
		client.ManualDisabled = wasManuallyDisabled
	}
}

func (s *ClientService) preserveClientResetSchedule(tx *gorm.DB, client *model.Client) error {
	if client == nil || client.Id == 0 {
		return nil
	}
	var current model.Client
	if err := tx.Model(model.Client{}).
		Select("delay_start", "auto_reset", "reset_days", "next_reset").
		Where("id = ?", client.Id).
		First(&current).Error; err != nil {
		return err
	}
	client.DelayStart = current.DelayStart
	client.AutoReset = current.AutoReset
	client.ResetDays = current.ResetDays
	client.NextReset = current.NextReset
	return nil
}

func (s *ClientService) preserveClientTrafficCounters(tx *gorm.DB, client *model.Client) error {
	if client == nil || client.Id == 0 {
		return nil
	}
	var current model.Client
	if err := tx.Model(model.Client{}).
		Select("up", "down", "total_up", "total_down").
		Where("id = ?", client.Id).
		First(&current).Error; err != nil {
		return err
	}
	if client.ResetUsage {
		client.Up = 0
		client.Down = 0
		client.TotalUp = current.TotalUp + current.Up
		client.TotalDown = current.TotalDown + current.Down
		return nil
	}
	client.Up = current.Up
	client.Down = current.Down
	client.TotalUp = current.TotalUp
	client.TotalDown = current.TotalDown
	return nil
}

func (s *ClientService) updateLinksWithFixedInbounds(tx *gorm.DB, clients []*model.Client, hostname string) error {
	if len(clients) == 0 {
		return nil
	}
	for _, client := range clients {
		if err := normalizeMieruClientConfig(client); err != nil {
			return err
		}
	}

	inboundIDSet := make(map[uint]struct{})
	clientInboundIDs := make([][]uint, len(clients))
	for index, client := range clients {
		inboundIDs, err := decodeClientInboundIDs(client.Inbounds)
		if err != nil {
			return err
		}
		clientInboundIDs[index] = inboundIDs
		for _, inboundID := range inboundIDs {
			inboundIDSet[inboundID] = struct{}{}
		}
	}

	inboundIDs := make([]uint, 0, len(inboundIDSet))
	for inboundID := range inboundIDSet {
		inboundIDs = append(inboundIDs, inboundID)
	}

	inboundIndex := make(map[uint]*model.Inbound, len(inboundIDs))
	if len(inboundIDs) > 0 {
		var inbounds []model.Inbound
		clientConfigInboundTypes := append(append([]string(nil), util.InboundTypeWithLink...), "snell")
		if err := tx.Model(model.Inbound{}).Preload("Tls").Where("id in ? and type in ?", inboundIDs, clientConfigInboundTypes).Find(&inbounds).Error; err != nil {
			return err
		}
		for index := range inbounds {
			inbound := inbounds[index]
			inboundIndex[inbound.Id] = &inbound
		}
	}
	if err := normalizeMasqueClientConfigs(tx, clients); err != nil {
		return err
	}
	for index, client := range clients {
		for _, inboundID := range clientInboundIDs[index] {
			inbound := inboundIndex[inboundID]
			if inbound == nil || !SnellUsesPerUserAuth(inbound) {
				continue
			}
			if _, _, err := ensureSnellClientUserKey(client, false); err != nil {
				return err
			}
		}
	}

	for index, client := range clients {
		clientLinks, err := decodeClientLinks(client.Links)
		if err != nil {
			return err
		}

		newClientLinks := make([]map[string]string, 0)
		for _, inboundID := range clientInboundIDs[index] {
			inbound := inboundIndex[inboundID]
			if inbound == nil {
				continue
			}
			if inbound.Type == "http" {
				if _, err := util.HTTPInboundURICompatible(client.Config, inbound); err != nil {
					return err
				}
			}
			newLinks := util.LinkGenerator(client.Config, inbound, hostname)
			for _, newLink := range newLinks {
				newClientLinks = append(newClientLinks, map[string]string{
					"remark": inbound.Tag,
					"type":   "local",
					"uri":    newLink,
				})
			}
		}

		for _, clientLink := range clientLinks {
			if clientLink["type"] != "local" {
				newClientLinks = append(newClientLinks, clientLink)
			}
		}

		clients[index].Links, err = encodeClientLinks(newClientLinks)
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *ClientService) UpdateClientsOnInboundAdd(tx *gorm.DB, initIds string, inboundId uint, hostname string) error {
	clientIds := strings.Split(initIds, ",")
	var clients []model.Client
	err := tx.Model(model.Client{}).Where("id in ?", clientIds).Find(&clients).Error
	if err != nil {
		return err
	}
	for index := range clients {
		clientInbounds, err := decodeClientInboundIDs(clients[index].Inbounds)
		if err != nil {
			return err
		}
		clientInbounds = append(clientInbounds, inboundId)
		clients[index].Inbounds, err = encodeClientInboundIDs(clientInbounds)
		if err != nil {
			return err
		}
	}
	if err := s.updateLinksWithFixedInbounds(tx, sliceClientPointers(clients), hostname); err != nil {
		return err
	}
	for index := range clients {
		err = tx.Save(&clients[index]).Error
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *ClientService) UpdateClientsOnInboundDelete(tx *gorm.DB, id uint, tag string) error {
	clientIds, err := s.collectClientIDsByInboundID(tx, id)
	if err != nil {
		return err
	}
	if len(clientIds) == 0 {
		return nil
	}
	var clients []model.Client
	err = tx.Model(model.Client{}).Where("id IN ?", clientIds).Find(&clients).Error
	if err != nil {
		return err
	}
	for index := range clients {
		clientInbounds, err := decodeClientInboundIDs(clients[index].Inbounds)
		if err != nil {
			return err
		}
		newClientInbounds := make([]uint, 0, len(clientInbounds))
		for _, clientInbound := range clientInbounds {
			if clientInbound != id {
				newClientInbounds = append(newClientInbounds, clientInbound)
			}
		}
		clients[index].Inbounds, err = encodeClientInboundIDs(newClientInbounds)
		if err != nil {
			return err
		}
	}
	for index := range clients {
		clientLinks, err := decodeClientLinks(clients[index].Links)
		if err != nil {
			return err
		}
		clients[index].Links, err = encodeClientLinks(filterClientLinks(clientLinks, func(link map[string]string) bool {
			return link["type"] != "local" || link["remark"] != tag
		}))
		if err != nil {
			return err
		}
	}
	if err := normalizeMasqueClientConfigs(tx, sliceClientPointers(clients)); err != nil {
		return err
	}
	for index := range clients {
		err = tx.Save(&clients[index]).Error
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *ClientService) UpdateLinksByInboundChange(tx *gorm.DB, inbounds *[]model.Inbound, hostname string, oldTag string) error {
	for _, inbound := range *inbounds {
		clientIds, err := s.collectClientIDsByInboundID(tx, inbound.Id)
		if err != nil {
			return err
		}
		if len(clientIds) == 0 {
			continue
		}
		var clients []model.Client
		err = tx.Model(model.Client{}).Where("id IN ?", clientIds).Find(&clients).Error
		if err != nil {
			return err
		}
		if err := s.updateLinksWithFixedInbounds(tx, sliceClientPointers(clients), hostname); err != nil {
			return err
		}
		for index := range clients {
			err = tx.Save(&clients[index]).Error
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func sliceClientPointers(clients []model.Client) []*model.Client {
	if len(clients) == 0 {
		return nil
	}
	items := make([]*model.Client, 0, len(clients))
	for index := range clients {
		items = append(items, &clients[index])
	}
	return items
}

func (s *ClientService) DepleteClients() ([]uint, error) {
	return s.depleteClientsAt(time.Now().Unix())
}

func (s *ClientService) depleteClientsAt(dt int64) ([]uint, error) {
	const depleted = "enable = true AND ((volume > 0 AND up + down >= volume) OR (expiry > 0 AND expiry <= ?))"
	var inboundIds []uint
	var changed bool

	err := retryWriteTx(func(tx *gorm.DB) error {
		var err error
		var clients []model.Client
		var changes []model.Changes
		var resetChanged bool

		// Reset clients
		inboundIds, resetChanged, err = s.ResetClients(tx, dt)
		if err != nil {
			return err
		}

		// Deplete clients
		err = tx.Model(model.Client{}).Where(depleted, dt).Scan(&clients).Error
		if err != nil {
			return err
		}

		for _, client := range clients {
			logger.Debug("Client ", client.Name, " is going to be disabled")
			userInbounds, err := decodeClientInboundIDs(client.Inbounds)
			if err != nil {
				return err
			}
			inboundIds = common.UnionUintArray(inboundIds, userInbounds)
			changes = append(changes, model.Changes{
				DateTime: dt,
				Actor:    "DepleteJob",
				Key:      "clients",
				Action:   "disable",
				Obj:      json.RawMessage("\"" + client.Name + "\""),
			})
		}

		if len(changes) > 0 {
			err = tx.Model(model.Client{}).Where(depleted, dt).Update("enable", false).Error
			if err != nil {
				return err
			}
			err = tx.Model(model.Changes{}).CreateInBatches(&changes, changeWriteBatchSize).Error
			if err != nil {
				return err
			}
		}

		changed = resetChanged || len(changes) > 0
		return nil
	})
	if err != nil {
		return nil, err
	}
	if changed {
		markDataUpdated()
	}

	if err := retryWrite(func(db *gorm.DB) error {
		return db.Exec("PRAGMA wal_checkpoint(FULL)").Error
	}); err != nil {
		logger.Error("Error checkpointing WAL: ", err.Error())
	}

	return inboundIds, nil
}

func (s *ClientService) ResetClients(tx *gorm.DB, dt int64) ([]uint, bool, error) {
	var err error
	var resetClients, allClients []*model.Client
	var changes []model.Changes
	var inboundIds []uint
	resetLocation, err := (&SettingService{}).getTimeLocationTx(tx)
	if err != nil {
		return nil, false, err
	}
	// Set delay start without periodic reset
	err = tx.Model(model.Client{}).
		Where("enable = true AND delay_start = true AND auto_reset = false AND (Up + Down) > 0").Find(&resetClients).Error
	if err != nil {
		return nil, false, err
	}
	for _, client := range resetClients {
		client.Expiry = dt + (int64(client.ResetDays) * 86400)
		client.DelayStart = false
		changes = append(changes, model.Changes{
			DateTime: dt,
			Actor:    "ResetJob",
			Key:      "clients",
			Action:   "reset",
			Obj:      json.RawMessage("\"" + client.Name + "\""),
		})
	}
	allClients = append(allClients, resetClients...)

	// Set delay start with periodic reset
	err = tx.Model(model.Client{}).
		Where("enable = true AND delay_start = true AND auto_reset = true AND (Up + Down) > 0").Find(&resetClients).Error
	if err != nil {
		return nil, false, err
	}
	for _, client := range resetClients {
		client.NextReset = nextClientMonthlyReset(dt, resetLocation)
		client.DelayStart = false
		changes = append(changes, model.Changes{
			DateTime: dt,
			Actor:    "ResetJob",
			Key:      "clients",
			Action:   "reset",
			Obj:      json.RawMessage("\"" + client.Name + "\""),
		})
	}
	allClients = append(allClients, resetClients...)

	resetClients = nil
	err = tx.Model(model.Client{}).
		Where("delay_start = false AND auto_reset = true").Find(&resetClients).Error
	if err != nil {
		return nil, false, err
	}
	for _, client := range resetClients {
		if client.NextReset <= 0 || !isClientMonthlyReset(client.NextReset, resetLocation) {
			logger.Warningf("skip monthly reset for user %q: invalid reset time; review and save the schedule", client.Name)
			continue
		}
		if client.NextReset > dt {
			continue
		}
		client.NextReset = nextClientMonthlyReset(dt, resetLocation)
		client.TotalUp += client.Up
		client.TotalDown += client.Down
		client.Up = 0
		client.Down = 0
		if !client.Enable && !client.ManualDisabled {
			client.Enable = true
			clientInboundIds, err := decodeClientInboundIDs(client.Inbounds)
			if err != nil {
				return nil, false, err
			}
			inboundIds = common.UnionUintArray(inboundIds, clientInboundIds)
		}
		allClients = append(allClients, client)
	}

	// Save clients
	if len(allClients) > 0 {
		err = upsertClientsInBatches(tx, allClients)
		if err != nil {
			return nil, false, err
		}
	}

	// Save changes
	if len(changes) > 0 {
		err = tx.Model(model.Changes{}).CreateInBatches(&changes, changeWriteBatchSize).Error
		if err != nil {
			return nil, false, err
		}
	}
	return inboundIds, len(allClients) > 0 || len(changes) > 0, nil
}

func (s *ClientService) findInboundsChanges(tx *gorm.DB, client *model.Client, fillOmitted bool) ([]uint, error) {
	var err error
	var oldClient model.Client
	var oldInboundIds, newInboundIds []uint
	err = tx.Model(model.Client{}).Where("id = ?", client.Id).First(&oldClient).Error
	if err != nil {
		return nil, err
	}
	if fillOmitted {
		client.Links = oldClient.Links
		client.Config = oldClient.Config
	}
	err = json.Unmarshal(oldClient.Inbounds, &oldInboundIds)
	if err != nil {
		return nil, err
	}
	err = json.Unmarshal(client.Inbounds, &newInboundIds)
	if err != nil {
		return nil, err
	}

	// Check client.Config changes
	if !bytes.Equal(oldClient.Config, client.Config) ||
		oldClient.Name != client.Name ||
		oldClient.Enable != client.Enable {
		return common.UnionUintArray(oldInboundIds, newInboundIds), nil
	}

	// Check client.Inbounds changes
	diffInbounds := common.DiffUintArray(oldInboundIds, newInboundIds)

	return diffInbounds, nil
}

func (s *ClientService) preserveClientHistory(tx *gorm.DB, client *model.Client) error {
	if client == nil || client.Id == 0 {
		return nil
	}

	var oldClient model.Client
	err := tx.Model(model.Client{}).Select("history").Where("id = ?", client.Id).First(&oldClient).Error
	if err != nil {
		return err
	}
	client.History = oldClient.History
	return nil
}
