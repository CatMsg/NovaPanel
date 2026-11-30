package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strconv"
	"strings"

	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/database/model"
	"github.com/CatMsg/NovaPanel/logger"
	"github.com/CatMsg/NovaPanel/util"
	"github.com/CatMsg/NovaPanel/util/common"

	"gorm.io/gorm"
)

type InboundService struct {
	ClientService
}

func (s *InboundService) rollbackInboundCoreState(act string, oldInbound, newInbound *model.Inbound, oldConfig []byte) error {
	if corePtr == nil || !corePtr.IsRunning() {
		return nil
	}
	// Remove the replacement too: an edited inbound may have a different tag.
	if (act == "new" || act == "edit") && newInbound != nil && newInbound.Type != "masque" {
		if err := corePtr.RemoveInbound(newInbound.Tag); err != nil && !errors.Is(err, os.ErrInvalid) {
			return err
		}
	}
	// Use the before-image, not users/links from the already committed database.
	if (act == "edit" || act == "del") && oldInbound != nil && len(oldConfig) > 0 {
		return corePtr.AddInbound(oldConfig)
	}
	return nil
}

func (s *InboundService) Get(ids string) (*[]map[string]interface{}, error) {
	if ids == "" {
		return s.GetAll()
	}
	return s.getById(ids)
}

func (s *InboundService) getById(ids string) (*[]map[string]interface{}, error) {
	var inbound []model.Inbound
	var result []map[string]interface{}
	db := database.GetDB()
	err := db.Model(model.Inbound{}).Where("id in ?", strings.Split(ids, ",")).Scan(&inbound).Error
	if err != nil {
		return nil, err
	}
	for _, inb := range inbound {
		if err := ensureSnellModeOption(&inb); err != nil {
			return nil, err
		}
		inbData, err := inb.MarshalFull()
		if err != nil {
			return nil, err
		}
		result = append(result, *inbData)
	}
	return &result, nil
}

func (s *InboundService) GetAll() (*[]map[string]interface{}, error) {
	db := database.GetDB()
	inbounds := []model.Inbound{}
	err := db.Model(model.Inbound{}).Scan(&inbounds).Error
	if err != nil {
		return nil, err
	}
	inboundUsers, err := loadInboundUsersMap(db)
	if err != nil {
		return nil, err
	}
	var data []map[string]interface{}
	for _, inbound := range inbounds {
		if err := ensureSnellModeOption(&inbound); err != nil {
			return nil, err
		}
		var shadowtls_version uint
		var snell_version int
		var snell_mode string
		var snell_user_mode string
		ss_managed := false
		inbData := map[string]interface{}{
			"id":               inbound.Id,
			"type":             inbound.Type,
			"tag":              inbound.Tag,
			"tls_id":           inbound.TlsId,
			"exclude_from_sub": inbound.ExcludeFromSub,
		}
		if inbound.Options != nil {
			var restFields map[string]json.RawMessage
			if err := json.Unmarshal(inbound.Options, &restFields); err != nil {
				return nil, err
			}
			inbData["listen"] = restFields["listen"]
			inbData["listen_port"] = restFields["listen_port"]
			if inbound.Type == "mieru" {
				inbData["transport"] = restFields["transport"]
			}
			if inbound.Type == "masque" {
				inbData["mihomo_compatible"] = restFields["mihomo_compatible"]
			}
			if inbound.Type == "shadowtls" {
				if raw, ok := restFields["version"]; ok && len(raw) > 0 {
					if err := json.Unmarshal(raw, &shadowtls_version); err != nil {
						return nil, err
					}
				}
			}
			if inbound.Type == "http" {
				if raw, ok := restFields["version"]; ok && len(raw) > 0 {
					var version int
					if err := json.Unmarshal(raw, &version); err != nil {
						return nil, err
					}
					inbData["version"] = version
				}
			}
			if inbound.Type == "snell" {
				if raw, ok := restFields["version"]; ok && len(raw) > 0 {
					if err := json.Unmarshal(raw, &snell_version); err != nil {
						return nil, err
					}
				}
				if raw, ok := restFields["mode"]; ok && len(raw) > 0 {
					if err := json.Unmarshal(raw, &snell_mode); err != nil {
						return nil, err
					}
				}
				if raw, ok := restFields["user_mode"]; ok && len(raw) > 0 {
					if err := json.Unmarshal(raw, &snell_user_mode); err != nil {
						return nil, err
					}
				}
			}
			if inbound.Type == "shadowsocks" {
				if raw, ok := restFields["managed"]; ok && len(raw) > 0 {
					if err := json.Unmarshal(raw, &ss_managed); err != nil {
						return nil, err
					}
				}
			}
		}
		if inbound.Type == "snell" {
			if snell_mode == "" {
				snell_mode = snellV6ModeDefault
			}
			inbData["version"] = snell_version
			inbData["mode"] = snell_mode
			if snell_user_mode == "" {
				snell_user_mode = snellUserModeShared
			}
			inbData["user_mode"] = snell_user_mode
		}
		if s.hasUser(inbound.Type) &&
			!(inbound.Type == "shadowtls" && shadowtls_version < 3) &&
			!(inbound.Type == "shadowsocks" && ss_managed) {
			inbData["users"] = append([]string{}, inboundUsers[inbound.Id]...)
		}

		data = append(data, inbData)
	}
	return &data, nil
}

type inboundUserRef struct {
	Name      string `gorm:"column:name"`
	InboundID uint   `gorm:"column:inbound_id"`
}

func loadInboundUsersMap(db *gorm.DB) (map[uint][]string, error) {
	rows := make([]inboundUserRef, 0)
	err := db.Raw(`
		SELECT clients.name AS name, CAST(je.value AS INTEGER) AS inbound_id
		FROM clients, json_each(clients.inbounds) AS je
	`).Scan(&rows).Error
	if err != nil {
		return nil, err
	}

	usersByInbound := make(map[uint][]string)
	for _, row := range rows {
		usersByInbound[row.InboundID] = append(usersByInbound[row.InboundID], row.Name)
	}
	return usersByInbound, nil
}

func (s *InboundService) FromIds(ids []uint) ([]*model.Inbound, error) {
	db := database.GetDB()
	inbounds := []*model.Inbound{}
	err := db.Model(model.Inbound{}).Where("id in ?", ids).Scan(&inbounds).Error
	if err != nil {
		return nil, err
	}
	return inbounds, nil
}

func (s *InboundService) Save(tx *gorm.DB, act string, data json.RawMessage, initUserIds string, hostname string) (func() error, error) {
	var err error
	var postCommit func() error

	switch act {
	case "new", "edit":
		var inbound model.Inbound
		err = inbound.UnmarshalJSON(data)
		if err != nil {
			return nil, err
		}
		inbound.Options, err = migrateDeprecatedHysteriaProtocolOptions("inbounds", inbound.Type, inbound.Options)
		if err != nil {
			return nil, err
		}
		if inbound.TlsId > 0 {
			err = tx.Model(model.Tls{}).Where("id = ?", inbound.TlsId).Find(&inbound.Tls).Error
			if err != nil {
				return nil, err
			}
		}
		var oldInbound *model.Inbound
		var oldConfig []byte
		if act == "edit" {
			oldInbound = &model.Inbound{}
			err = tx.Model(model.Inbound{}).Preload("Tls").Where("id = ?", inbound.Id).First(oldInbound).Error
			if err != nil {
				return nil, err
			}
			if inboundSubscriptionMetadataOnly(oldInbound, &inbound) {
				err := tx.Model(&model.Inbound{}).Where("id = ?", inbound.Id).
					Update("exclude_from_sub", inbound.ExcludeFromSub).Error
				return nil, err
			}
			if corePtr != nil && corePtr.IsRunning() {
				oldConfig, err = s.buildInboundCoreConfig(tx, oldInbound)
				if err != nil {
					return nil, err
				}
			}
		}
		if err = validateHTTPInboundWrite(&inbound, act); err != nil {
			return nil, err
		}
		if err = validateVLESSInboundFlow(&inbound); err != nil {
			return nil, err
		}
		if inbound.Type == "masque" {
			if err := prepareMasqueInbound(tx, &inbound, oldInbound, hostname); err != nil {
				return nil, err
			}
		}
		if inbound.Type == "snell" {
			if err := prepareSnellInbound(&inbound, oldInbound); err != nil {
				return nil, err
			}
		}
		if inbound.Type == "mieru" {
			if _, err := parseMieruInbound(&inbound); err != nil {
				return nil, err
			}
			var count int64
			if err := tx.Model(&model.Inbound{}).
				Where("type = ? AND id <> ?", "mieru", inbound.Id).
				Count(&count).Error; err != nil {
				return nil, err
			}
			if count > 0 {
				return nil, common.NewError("每台服务器只能创建一个 Mieru 入站")
			}
		}

		if spec, err := collectInboundForwardSpec(&inbound); err == nil {
			if err := validateInboundPortRangesAgainstSSHProtocols(&inbound, spec.portRanges, spec.protocols); err != nil {
				return nil, err
			}
			if err := validateManagedPortRangeProtocolConflicts(tx, "入站", inbound.Tag, inbound.Id, 0, spec.portRanges, spec.protocols); err != nil {
				return nil, err
			}
		} else if err != nil {
			return nil, err
		}

		if inbound.Type == "masque" {
			inbound.OutJson, err = buildMasqueClientTemplate(&inbound)
		} else {
			err = util.FillOutJson(&inbound, hostname)
		}
		if err != nil {
			return nil, err
		}
		if act == "edit" && oldInbound != nil &&
			oldInbound.Type == inbound.Type &&
			oldInbound.Tag == inbound.Tag &&
			oldInbound.TlsId == inbound.TlsId &&
			oldInbound.ExcludeFromSub == inbound.ExcludeFromSub &&
			equalJSONBytes(oldInbound.Addrs, inbound.Addrs) &&
			equalJSONBytes(oldInbound.OutJson, inbound.OutJson) &&
			equalJSONBytes(oldInbound.Options, inbound.Options) {
			return nil, ErrNoChanges
		}

		err = tx.Save(&inbound).Error
		if err != nil {
			return nil, err
		}
		if err := syncManagedPortEntriesForInboundTx(tx, &inbound); err != nil {
			return nil, err
		}
		switch act {
		case "new":
			err = s.ClientService.UpdateClientsOnInboundAdd(tx, initUserIds, inbound.Id, hostname)
		case "edit":
			err = s.ClientService.UpdateLinksByInboundChange(tx, &[]model.Inbound{inbound}, hostname, oldInbound.Tag)
		}
		if err != nil {
			return nil, err
		}

		var inboundConfig []byte
		if corePtr.IsRunning() && inbound.Type != "masque" {
			if inbound.Type == "mieru" {
				inboundConfig, err = buildMieruBridgeInboundFromDB(tx, &inbound)
			} else {
				inboundConfig, err = inbound.MarshalJSON()
				if err == nil {
					if act == "edit" {
						inboundConfig, err = s.addUsers(tx, inboundConfig, inbound.Id, inbound.Type)
					} else {
						inboundConfig, err = s.initUsers(tx, inboundConfig, initUserIds, inbound.Type)
					}
				}
			}
			if err != nil {
				return nil, err
			}
			inboundConfig, err = filterInboundCoreConfig(&inbound, inboundConfig)
			if err != nil {
				return nil, err
			}
		}

		inboundSnapshot := inbound
		oldSnapshot := oldInbound
		inboundConfigSnapshot := append([]byte(nil), inboundConfig...)
		postCommit = func() error {
			coreChanged := false
			mieruSyncedBeforeApply := false
			masqueSyncedBeforeApply := false
			if oldSnapshot != nil && oldSnapshot.Type == "mieru" && inboundSnapshot.Type != "mieru" {
				if mieruPtr == nil {
					return errors.New("cannot replace a Mieru inbound while its service is unavailable")
				}
				if err := mieruPtr.SyncFromDB(); err != nil {
					return fmt.Errorf("release Mieru listener before replacing inbound: %w", err)
				}
				mieruSyncedBeforeApply = true
			}
			if corePtr.IsRunning() &&
				oldSnapshot != nil && oldSnapshot.Type == "masque" &&
				inboundSnapshot.Type != "masque" {
				if masquePtr == nil {
					return errors.New("cannot replace a MASQUE inbound while its service is unavailable")
				}
				if err := masquePtr.SyncFromDB(); err != nil {
					return fmt.Errorf("release MASQUE listener before replacing inbound: %w", err)
				}
				masqueSyncedBeforeApply = true
			}
			if corePtr.IsRunning() {
				if act == "edit" && oldSnapshot != nil && oldSnapshot.Type != "masque" {
					if err := corePtr.RemoveInbound(oldSnapshot.Tag); err != nil && err != os.ErrInvalid {
						return err
					}
					coreChanged = true
				}

				if len(inboundConfigSnapshot) > 0 {
					if err := corePtr.AddInbound(inboundConfigSnapshot); err != nil {
						rollbackErr := s.rollbackInboundCoreState(act, oldSnapshot, &inboundSnapshot, oldConfig)
						return errors.Join(err, rollbackErr)
					}
					coreChanged = true
				}
			}
			if err := s.syncInboundPortForwarding(oldSnapshot, &inboundSnapshot); err != nil {
				if coreChanged {
					return errors.Join(err, s.rollbackInboundCoreState(act, oldSnapshot, &inboundSnapshot, oldConfig))
				}
				return err
			}
			if mieruPtr != nil && !mieruSyncedBeforeApply && (inboundSnapshot.Type == "mieru" || (oldSnapshot != nil && oldSnapshot.Type == "mieru")) {
				if err := mieruPtr.SyncFromDB(); err != nil {
					return err
				}
			}
			if masquePtr != nil && (inboundSnapshot.Type == "masque" || (oldSnapshot != nil && oldSnapshot.Type == "masque")) {
				if !masqueSyncedBeforeApply {
					if err := masquePtr.SyncFromDB(); err != nil {
						return err
					}
				}
			}
			return nil
		}
	case "del":
		var tag string
		var expectedID uint
		if err = json.Unmarshal(data, &tag); err != nil {
			var target struct {
				ID  uint   `json:"id"`
				Tag string `json:"tag"`
			}
			if err = json.Unmarshal(data, &target); err != nil || target.ID == 0 || strings.TrimSpace(target.Tag) == "" {
				return nil, common.NewError("入站 ID 和名称不能为空")
			}
			tag, expectedID = target.Tag, target.ID
		}
		oldInbound := &model.Inbound{}
		query := tx.Model(model.Inbound{}).Preload("Tls").Where("tag = ?", tag)
		if expectedID != 0 {
			query = query.Where("id = ?", expectedID)
		}
		err = query.First(oldInbound).Error
		if err != nil {
			return nil, err
		}
		var oldConfig []byte
		if corePtr != nil && corePtr.IsRunning() {
			oldConfig, err = s.buildInboundCoreConfig(tx, oldInbound)
			if err != nil {
				return nil, err
			}
		}
		var id uint
		err = tx.Model(model.Inbound{}).Select("id").Where("tag = ?", tag).Scan(&id).Error
		if err != nil {
			return nil, err
		}
		err = s.ClientService.UpdateClientsOnInboundDelete(tx, id, tag)
		if err != nil {
			return nil, err
		}
		err = tx.Where("tag = ?", tag).Delete(model.Inbound{}).Error
		if err != nil {
			return nil, err
		}
		if err := deleteManagedPortEntriesForInboundTx(tx, id); err != nil {
			return nil, err
		}
		oldSnapshot := oldInbound
		postCommit = func() error {
			coreChanged := false
			if corePtr.IsRunning() && oldSnapshot.Type != "masque" {
				if err := corePtr.RemoveInbound(tag); err != nil && err != os.ErrInvalid {
					return err
				}
				coreChanged = true
			}
			if err := s.syncInboundPortForwarding(oldSnapshot, nil); err != nil {
				if coreChanged {
					return errors.Join(err, s.rollbackInboundCoreState(act, oldSnapshot, nil, oldConfig))
				}
				return err
			}
			if mieruPtr != nil && oldSnapshot.Type == "mieru" {
				if err := mieruPtr.SyncFromDB(); err != nil {
					return err
				}
			}
			if masquePtr != nil && oldSnapshot.Type == "masque" {
				if err := masquePtr.SyncFromDB(); err != nil {
					return err
				}
			}
			return nil
		}
	default:
		return nil, common.NewErrorf("unknown action: %s", act)
	}
	return postCommit, nil
}

// A subscription-visibility edit must not restart listeners or regenerate links.
func inboundSubscriptionMetadataOnly(oldInbound, inbound *model.Inbound) bool {
	if oldInbound.ExcludeFromSub == inbound.ExcludeFromSub {
		return false
	}
	oldFields, err := oldInbound.MarshalFull()
	if err != nil {
		return false
	}
	newFields, err := inbound.MarshalFull()
	if err != nil {
		return false
	}
	delete(*oldFields, "exclude_from_sub")
	delete(*newFields, "exclude_from_sub")
	// Decode RawMessages too, so harmless JSON formatting does not turn a
	// visibility-only edit into a runtime mutation.
	var oldValue, newValue any
	oldJSON, err := json.Marshal(oldFields)
	if err != nil || json.Unmarshal(oldJSON, &oldValue) != nil {
		return false
	}
	newJSON, err := json.Marshal(newFields)
	if err != nil || json.Unmarshal(newJSON, &newValue) != nil {
		return false
	}
	return reflect.DeepEqual(oldValue, newValue)
}

func (s *InboundService) removeInboundByTag(tag string) error {
	return retryWriteTx(func(tx *gorm.DB) error {
		oldInbound := &model.Inbound{}
		err := tx.Model(model.Inbound{}).Select("id", "tag", "type").Where("tag = ?", tag).First(oldInbound).Error
		if err != nil {
			return err
		}

		if corePtr.IsRunning() && oldInbound.Type != "masque" {
			err = corePtr.RemoveInbound(tag)
			if err != nil && err != os.ErrInvalid {
				return err
			}
		}

		if err := s.ClientService.UpdateClientsOnInboundDelete(tx, oldInbound.Id, tag); err != nil {
			return err
		}
		if err := deleteManagedPortEntriesForInboundTx(tx, oldInbound.Id); err != nil {
			return err
		}

		if err := tx.Where("tag = ?", tag).Delete(model.Inbound{}).Error; err != nil {
			return err
		}
		return nil
	})
}

func (s *InboundService) UpdateOutJsons(tx *gorm.DB, inboundIds []uint, hostname string) error {
	var inbounds []model.Inbound
	err := tx.Model(model.Inbound{}).Preload("Tls").Where("id in ?", inboundIds).Find(&inbounds).Error
	if err != nil {
		return err
	}
	for _, inbound := range inbounds {
		if inbound.Type == "masque" {
			config, parseErr := parseMasqueInbound(&inbound)
			if parseErr != nil {
				return parseErr
			}
			if inbound.MasqueTLSCertificate == "" || inbound.MasqueTLSKey == "" {
				return fmt.Errorf("MASQUE inbound %s has no dedicated ECDSA identity; save the inbound to initialize it", inbound.Tag)
			}
			if _, err = ensureMasqueTLSMaterial(&inbound, config.Host); err != nil {
				return err
			}
			inbound.TlsId, inbound.Tls = 0, nil
			inbound.OutJson, err = buildMasqueClientTemplate(&inbound)
		} else {
			err = util.FillOutJson(&inbound, hostname)
		}
		if err != nil {
			return err
		}
		updates := map[string]any{"out_json": inbound.OutJson}
		if inbound.Type == "masque" {
			updates["tls_id"] = 0
			updates["masque_tls_certificate"] = inbound.MasqueTLSCertificate
			updates["masque_tls_key"] = inbound.MasqueTLSKey
		}
		err = tx.Model(model.Inbound{}).Where("tag = ?", inbound.Tag).Updates(updates).Error
		if err != nil {
			return err
		}
	}

	return nil
}

func (s *InboundService) GetAllConfig(db *gorm.DB) ([]json.RawMessage, error) {
	var inboundsJson []json.RawMessage
	var inbounds []*model.Inbound
	err := db.Model(model.Inbound{}).Preload("Tls").Find(&inbounds).Error
	if err != nil {
		return nil, err
	}
	for _, inbound := range inbounds {
		inboundJson, err := s.buildInboundCoreConfig(db, inbound)
		if err != nil {
			return nil, err
		}
		if len(inboundJson) == 0 {
			continue
		}
		inboundsJson = append(inboundsJson, inboundJson)
	}
	return inboundsJson, nil
}

func (s *InboundService) buildInboundCoreConfig(db *gorm.DB, inbound *model.Inbound) ([]byte, error) {
	if inbound.Type == "masque" {
		return nil, nil
	}
	if inbound.Type == "mieru" {
		return buildMieruBridgeInboundFromDB(db, inbound)
	}
	config, err := inbound.MarshalJSON()
	if err != nil {
		return nil, err
	}
	config, err = s.addUsers(db, config, inbound.Id, inbound.Type)
	if err != nil {
		return nil, err
	}
	return filterInboundCoreConfig(inbound, config)
}

// An empty config means runtime absence, not deletion of the stored inbound.
func filterInboundCoreConfig(inbound *model.Inbound, config []byte) ([]byte, error) {
	if inbound.Type == "snell" {
		var options map[string]json.RawMessage
		if err := json.Unmarshal(config, &options); err != nil {
			return nil, err
		}
		if options == nil {
			options = make(map[string]json.RawMessage)
		}
		var mode string
		_ = json.Unmarshal(options["mode"], &mode)
		if strings.TrimSpace(mode) == "" {
			options["mode"] = mustMarshalRaw(snellV6ModeDefault)
		}
		delete(options, "user_mode")
		var users []json.RawMessage
		if rawUsers := options["users"]; len(rawUsers) > 0 {
			if err := json.Unmarshal(rawUsers, &users); err != nil {
				return nil, fmt.Errorf("解析 Snell 用户列表失败: %w", err)
			}
		}
		if len(users) == 0 {
			logger.Warningf("skip snell inbound %q: no enabled users assigned", inbound.Tag)
			return nil, nil
		}
		if SnellUsesPerUserAuth(inbound) {
			var userCredentials []struct {
				Name    string `json:"name"`
				UserKey string `json:"userkey"`
			}
			if err := json.Unmarshal(options["users"], &userCredentials); err != nil {
				return nil, fmt.Errorf("解析 Snell 用户列表失败: %w", err)
			}
			seenKeys := make(map[string]struct{}, len(userCredentials))
			for _, user := range userCredentials {
				if strings.TrimSpace(user.Name) == "" || strings.TrimSpace(user.UserKey) == "" {
					return nil, common.NewErrorf("Snell 入站 %q 的用户密钥不完整", inbound.Tag)
				}
				if _, exists := seenKeys[user.UserKey]; exists {
					return nil, common.NewErrorf("Snell 入站 %q 存在重复用户密钥", inbound.Tag)
				}
				seenKeys[user.UserKey] = struct{}{}
			}
			return json.Marshal(options)
		}
		delete(options, "users")
		return json.Marshal(options)
	}
	skip, err := shouldSkipInboundWithoutUsers(inbound.Type, config)
	if err != nil {
		return nil, err
	}
	if skip {
		logger.Warningf("skip %s inbound %q: no enabled users assigned", inbound.Type, inbound.Tag)
		return nil, nil
	}
	return filterInboundOptionalFields(inbound.Type, config)
}

func filterInboundOptionalFields(inboundType string, config []byte) ([]byte, error) {
	var options map[string]json.RawMessage
	if err := json.Unmarshal(config, &options); err != nil {
		return nil, err
	}
	if options == nil {
		return config, nil
	}
	if inboundType == "vless" {
		delete(options, "flow")
	}
	if inboundType == "vless" || inboundType == "vmess" || inboundType == "trojan" {
		rawTransport, exists := options["transport"]
		if !exists {
			return json.Marshal(options)
		}
		var transport map[string]json.RawMessage
		if err := json.Unmarshal(rawTransport, &transport); err != nil {
			return nil, fmt.Errorf("解析 %s transport 失败: %w", inboundType, err)
		}
		if transport != nil {
			var maxEarlyData float64
			if raw := transport["max_early_data"]; len(raw) > 0 && json.Unmarshal(raw, &maxEarlyData) == nil && maxEarlyData <= 0 {
				delete(transport, "max_early_data")
			}
			var headerName string
			if raw := transport["early_data_header_name"]; len(raw) > 0 && json.Unmarshal(raw, &headerName) == nil && strings.TrimSpace(headerName) == "" {
				delete(transport, "early_data_header_name")
			}
			encodedTransport, err := json.Marshal(transport)
			if err != nil {
				return nil, err
			}
			options["transport"] = encodedTransport
		}
	}
	return json.Marshal(options)
}

func validateVLESSInboundFlow(inbound *model.Inbound) error {
	if inbound.Type != "vless" {
		return nil
	}
	if len(inbound.Options) == 0 {
		return nil
	}
	var options map[string]json.RawMessage
	if err := json.Unmarshal(inbound.Options, &options); err != nil {
		return err
	}
	rawFlow, exists := options["flow"]
	if !exists {
		return nil
	}
	var flow string
	if err := json.Unmarshal(rawFlow, &flow); err != nil {
		return common.NewError("VLESS flow must be a string")
	}
	if flow != "" && flow != "xtls-rprx-vision" {
		return common.NewError("unsupported VLESS flow")
	}
	return nil
}

func shouldSkipInboundWithoutUsers(inboundType string, inboundJSON []byte) (bool, error) {
	if inboundType != "naive" {
		return false, nil
	}
	var config struct {
		Users []json.RawMessage `json:"users"`
	}
	if err := json.Unmarshal(inboundJSON, &config); err != nil {
		return false, err
	}
	return len(config.Users) == 0, nil
}

func (s *InboundService) hasUser(inboundType string) bool {
	switch inboundType {
	case "mixed", "socks", "http", "shadowsocks", "vmess", "trojan", "naive", "hysteria", "shadowtls", "tuic", "hysteria2", "vless", "anytls", "mieru", "masque", "snell":
		return true
	}
	return false
}

func (s *InboundService) fetchUsers(db *gorm.DB, inboundType string, condition string, args []interface{}, inbound map[string]interface{}) ([]json.RawMessage, error) {
	if inboundType == "shadowtls" {
		version, _ := inbound["version"].(float64)
		if int(version) < 3 {
			return nil, nil
		}
	}
	if inboundType == "shadowsocks" {
		method, _ := inbound["method"].(string)
		if method == "2022-blake3-aes-128-gcm" {
			inboundType = "shadowsocks16"
		}
	}

	if inboundType == "snell" {
		type snellClient struct {
			Id     uint   `gorm:"column:id"`
			Name   string `gorm:"column:name"`
			Config string `gorm:"column:config"`
		}
		var clients []snellClient
		err := db.Raw(
			fmt.Sprintf(`SELECT clients.id, clients.name, clients.config FROM clients WHERE enable = true AND %s ORDER BY clients.id`, condition), args...).Scan(&clients).Error
		if err != nil {
			return nil, err
		}
		usersJson := make([]json.RawMessage, 0, len(clients))
		userMode, _ := inbound["user_mode"].(string)
		perUser := strings.TrimSpace(userMode) == snellUserModePerUser
		seenKeys := make(map[string]struct{}, len(clients))
		for _, row := range clients {
			if !perUser {
				user, err := json.Marshal(map[string]string{"name": row.Name})
				if err != nil {
					return nil, err
				}
				usersJson = append(usersJson, user)
				continue
			}
			client := model.Client{Id: row.Id, Name: row.Name, Config: json.RawMessage(row.Config)}
			userKey, changed, err := ensureSnellClientUserKey(&client, false)
			if err != nil {
				return nil, err
			}
			if _, duplicate := seenKeys[userKey]; duplicate {
				userKey, changed, err = ensureSnellClientUserKey(&client, true)
				if err != nil {
					return nil, err
				}
				for {
					if _, duplicate = seenKeys[userKey]; !duplicate {
						break
					}
					userKey, changed, err = ensureSnellClientUserKey(&client, true)
					if err != nil {
						return nil, err
					}
				}
			}
			seenKeys[userKey] = struct{}{}
			if changed {
				if err := db.Model(&model.Client{}).Where("id = ?", client.Id).Update("config", client.Config).Error; err != nil {
					return nil, fmt.Errorf("保存用户 %q 的 Snell 密钥失败: %w", client.Name, err)
				}
			}
			user, err := json.Marshal(map[string]string{"name": client.Name, "userkey": userKey})
			if err != nil {
				return nil, err
			}
			usersJson = append(usersJson, user)
		}
		return usersJson, nil
	}

	var users []string

	err := db.Raw(
		fmt.Sprintf(`SELECT json_extract(clients.config, "$.%s")
			FROM clients WHERE enable = true AND %s`,
			inboundType, condition), args...).Scan(&users).Error
	if err != nil {
		return nil, err
	}
	var usersJson []json.RawMessage
	for _, user := range users {
		if inboundType == "vless" {
			user, err = applyVLESSInboundFlow(user, inbound)
			if err != nil {
				return nil, err
			}
		}
		usersJson = append(usersJson, json.RawMessage(user))
	}
	return usersJson, nil
}

func applyVLESSInboundFlow(user string, inbound map[string]interface{}) (string, error) {
	var clientConfig map[string]json.RawMessage
	if err := json.Unmarshal([]byte(user), &clientConfig); err != nil {
		return "", err
	}
	if clientConfig == nil {
		clientConfig = make(map[string]json.RawMessage)
	}

	flow, selectedForInbound := inbound["flow"].(string)
	if selectedForInbound {
		if flow == "" || !inboundTLSEnabled(inbound) {
			delete(clientConfig, "flow")
		} else {
			encodedFlow, err := json.Marshal(flow)
			if err != nil {
				return "", err
			}
			clientConfig["flow"] = encodedFlow
		}
	} else if inbound["tls"] == nil {
		var legacyFlow string
		_ = json.Unmarshal(clientConfig["flow"], &legacyFlow)
		if legacyFlow == "xtls-rprx-vision" {
			delete(clientConfig, "flow")
		}
	}

	var effectiveFlow string
	if rawFlow := clientConfig["flow"]; len(rawFlow) > 0 {
		_ = json.Unmarshal(rawFlow, &effectiveFlow)
		if strings.TrimSpace(effectiveFlow) == "" {
			delete(clientConfig, "flow")
		}
	}
	encoded, err := json.Marshal(clientConfig)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

func inboundTLSEnabled(inbound map[string]interface{}) bool {
	tls, ok := inbound["tls"].(map[string]interface{})
	if !ok {
		return false
	}
	enabled, ok := tls["enabled"].(bool)
	return ok && enabled
}

func (s *InboundService) addUsers(db *gorm.DB, inboundJson []byte, inboundId uint, inboundType string) ([]byte, error) {
	if !s.hasUser(inboundType) {
		return inboundJson, nil
	}

	var inbound map[string]interface{}
	err := json.Unmarshal(inboundJson, &inbound)
	if err != nil {
		return nil, err
	}

	condition := "? IN (SELECT json_each.value FROM json_each(clients.inbounds))"
	inbound["users"], err = s.fetchUsers(db, inboundType, condition, []interface{}{inboundId}, inbound)
	if err != nil {
		return nil, err
	}

	return json.Marshal(inbound)
}

func (s *InboundService) initUsers(db *gorm.DB, inboundJson []byte, clientIds string, inboundType string) ([]byte, error) {
	clientIDList, err := parseClientIDs(clientIds)
	if err != nil {
		return nil, err
	}
	if len(clientIDList) == 0 {
		return inboundJson, nil
	}

	if !s.hasUser(inboundType) {
		return inboundJson, nil
	}

	var inbound map[string]interface{}
	err = json.Unmarshal(inboundJson, &inbound)
	if err != nil {
		return nil, err
	}

	condition := "id IN ?"
	if inboundType == "snell" {
		condition = "enable = true AND id IN ?"
	}
	inbound["users"], err = s.fetchUsers(db, inboundType, condition, []interface{}{clientIDList}, inbound)
	if err != nil {
		return nil, err
	}

	return json.Marshal(inbound)
}

func parseClientIDs(raw string) ([]uint, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	ids := make([]uint, 0, len(parts))
	for _, part := range parts {
		value, err := strconv.ParseUint(strings.TrimSpace(part), 10, 64)
		if err != nil || value == 0 {
			return nil, common.NewErrorf("invalid client id: %q", strings.TrimSpace(part))
		}
		ids = append(ids, uint(value))
	}
	return ids, nil
}

func (s *InboundService) BuildRestartInboundsAction(tx *gorm.DB, ids []uint) (func() error, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var inbounds []*model.Inbound
	err := tx.Model(model.Inbound{}).Preload("Tls").Where("id in ?", ids).Find(&inbounds).Error
	if err != nil {
		return nil, err
	}

	restartConfigs := make([]taggedConfig, 0, len(inbounds))
	mieruChanged := false
	masqueChanged := false
	for _, inbound := range inbounds {
		if inbound.Type == "mieru" {
			mieruChanged = true
			continue
		}
		if inbound.Type == "masque" {
			masqueChanged = true
			continue
		}
		if corePtr == nil || !corePtr.IsRunning() {
			continue
		}
		inboundConfig, err := s.buildInboundCoreConfig(tx, inbound)
		if err != nil {
			return nil, err
		}
		restartConfigs = append(restartConfigs, taggedConfig{
			tag:    inbound.Tag,
			config: inboundConfig,
		})
	}
	var coreAction func() error
	if len(restartConfigs) > 0 {
		snapshots := buildCoreReplaceSnapshots(restartConfigs, func(currentTag string) error {
			corePtr.GetInstance().ConnTracker().CloseConnByInbound(currentTag)
			return nil
		})
		coreAction = buildCoreReplaceAction(snapshots, corePtr.RemoveInbound, corePtr.AddInbound)
	}
	if coreAction == nil && !mieruChanged && !masqueChanged {
		return nil, nil
	}
	return func() error {
		if coreAction != nil {
			if err := coreAction(); err != nil {
				return err
			}
		}
		if mieruChanged && mieruPtr != nil {
			if err := mieruPtr.SyncFromDB(); err != nil {
				return err
			}
		}
		if masqueChanged && masquePtr != nil {
			if err := masquePtr.SyncFromDB(); err != nil {
				return err
			}
		}
		return nil
	}, nil
}

func (s *InboundService) RestartInbounds(tx *gorm.DB, ids []uint) error {
	action, err := s.BuildRestartInboundsAction(tx, ids)
	if err != nil {
		return err
	}
	if action == nil {
		return nil
	}
	return action()
}
