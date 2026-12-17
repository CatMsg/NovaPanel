package service

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/CatMsg/NovaPanel/config"
	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/database/model"
	"gorm.io/gorm"
)

const managedForwardPlanStateID = 1
const maxManagedForwardPlanStateBytes = 16 << 20

type managedForwardPlanStateDocument struct {
	Entries []managedForwardPlanStateEntry `json:"entries"`
}

type managedForwardPlanStateEntry struct {
	Scope           string                    `json:"scope"`
	Tag             string                    `json:"tag"`
	ListenPort      int                       `json:"listen_port"`
	PortRanges      []managedForwardPlanRange `json:"port_ranges"`
	Protocols       []string                  `json:"protocols"`
	RemoveProtocols []string                  `json:"remove_protocols,omitempty"`
}

type managedForwardPlanRange struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

// The firewall journal is stored in the app database but bound to the local
// machine identity. A copied database must never restore another host's rules.
func currentManagedForwardHostID() string {
	for _, path := range []string{"/etc/machine-id", "/var/lib/dbus/machine-id"} {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		value := strings.TrimSpace(string(data))
		if value == "" {
			continue
		}
		sum := sha256.Sum256([]byte(value))
		return hex.EncodeToString(sum[:])
	}
	return ""
}

func loadManagedForwardPlanState(tx *gorm.DB, hostID string) (*managedForwardPlan, bool, error) {
	if tx == nil || strings.TrimSpace(hostID) == "" {
		return nil, false, nil
	}
	var row model.ManagedForwardPlanState
	result := tx.Where("id = ?", managedForwardPlanStateID).Limit(1).Find(&row)
	if result.Error != nil {
		return nil, false, fmt.Errorf("read managed forwarding recovery state: %w", result.Error)
	}
	if result.RowsAffected == 0 {
		return nil, false, nil
	}
	if row.HostId != hostID {
		return nil, false, nil
	}
	if len(row.PlanJSON) == 0 || len(row.PlanJSON) > maxManagedForwardPlanStateBytes {
		return nil, false, fmt.Errorf("managed forwarding recovery state has invalid size: %d", len(row.PlanJSON))
	}
	var document managedForwardPlanStateDocument
	if err := json.Unmarshal(row.PlanJSON, &document); err != nil {
		return nil, false, fmt.Errorf("decode managed forwarding recovery state: %w", err)
	}
	if document.Entries == nil {
		return nil, false, errors.New("managed forwarding recovery state is missing its rule list")
	}
	plan := &managedForwardPlan{entries: make([]managedForwardPlanEntry, 0, len(document.Entries))}
	seen := make(map[string]struct{}, len(document.Entries))
	for _, entry := range document.Entries {
		if strings.TrimSpace(entry.Scope) == "" || strings.TrimSpace(entry.Tag) == "" {
			return nil, false, errors.New("managed forwarding recovery state has an empty scope or tag")
		}
		if entry.ListenPort < 1 || entry.ListenPort > 65535 {
			return nil, false, fmt.Errorf("managed forwarding recovery state has invalid listen port %d for %s", entry.ListenPort, entry.Tag)
		}
		if len(entry.PortRanges) == 0 || len(entry.PortRanges) > maxManagedPortRangeSegments {
			return nil, false, fmt.Errorf("managed forwarding recovery state has invalid range count %d for %s", len(entry.PortRanges), entry.Tag)
		}
		ranges := make([]managedPortRange, 0, len(entry.PortRanges))
		for _, item := range entry.PortRanges {
			if item.Start < 1 || item.End > 65535 || item.Start > item.End {
				return nil, false, fmt.Errorf("managed forwarding recovery state has invalid port range %d-%d for %s", item.Start, item.End, entry.Tag)
			}
			ranges = append(ranges, managedPortRange{start: item.Start, end: item.End})
		}
		protocols := normalizeManagedProtocols(entry.Protocols)
		if len(protocols) == 0 || len(protocols) != len(entry.Protocols) {
			return nil, false, fmt.Errorf("managed forwarding recovery state has invalid protocols for %s", entry.Tag)
		}
		removeProtocols := normalizeManagedProtocols(entry.RemoveProtocols)
		if len(entry.RemoveProtocols) > 0 && len(removeProtocols) != len(entry.RemoveProtocols) {
			return nil, false, fmt.Errorf("managed forwarding recovery state has invalid removal protocols for %s", entry.Tag)
		}
		spec := managedForwardSpec{
			tag: entry.Tag, listenPort: entry.ListenPort,
			portRanges: ranges, protocols: protocols,
			removeProtocols: removeProtocols, active: true,
		}.normalized()
		if !spec.active {
			return nil, false, fmt.Errorf("managed forwarding recovery state has an inactive rule for %s", entry.Tag)
		}
		if _, duplicate := seen[spec.tag]; duplicate {
			return nil, false, fmt.Errorf("managed forwarding recovery state repeats tag %q", spec.tag)
		}
		seen[spec.tag] = struct{}{}
		plan.entries = append(plan.entries, managedForwardPlanEntry{scope: entry.Scope, spec: spec})
	}
	return plan, true, nil
}

func saveManagedForwardPlanState(tx *gorm.DB, hostID string, plan *managedForwardPlan) error {
	if tx == nil {
		return errors.New("database is not initialized")
	}
	if strings.TrimSpace(hostID) == "" {
		return errors.New("local machine identity is unavailable")
	}
	if plan == nil {
		return errors.New("managed forwarding plan is nil")
	}
	document := managedForwardPlanStateDocument{Entries: make([]managedForwardPlanStateEntry, 0, len(plan.entries))}
	for _, entry := range plan.entries {
		spec := entry.spec.normalized()
		if !spec.active {
			continue
		}
		item := managedForwardPlanStateEntry{
			Scope: entry.scope, Tag: spec.tag, ListenPort: spec.listenPort,
			Protocols:       append([]string(nil), spec.protocols...),
			RemoveProtocols: append([]string(nil), spec.removeProtocols...),
			PortRanges:      make([]managedForwardPlanRange, 0, len(spec.portRanges)),
		}
		for _, portRange := range spec.portRanges {
			item.PortRanges = append(item.PortRanges, managedForwardPlanRange{Start: portRange.start, End: portRange.end})
		}
		document.Entries = append(document.Entries, item)
	}
	data, err := json.Marshal(document)
	if err != nil {
		return fmt.Errorf("encode managed forwarding recovery state: %w", err)
	}
	if len(data) > maxManagedForwardPlanStateBytes {
		return fmt.Errorf("managed forwarding recovery state exceeds %d bytes", maxManagedForwardPlanStateBytes)
	}
	row := model.ManagedForwardPlanState{
		Id: managedForwardPlanStateID, HostId: hostID, PlanJSON: data, UpdatedAt: time.Now().Unix(),
	}
	if err := tx.Save(&row).Error; err != nil {
		return fmt.Errorf("save managed forwarding recovery state: %w", err)
	}
	return nil
}

// Persist a live single-object change only after a full-plan checkpoint exists.
// Incremental updates before first startup reconciliation must not masquerade
// as a complete recovery plan.
func updateManagedForwardPlanState(changes ...managedForwardSpec) error {
	if config.IsDevelopmentSafeMode() {
		return nil
	}
	db := database.GetDB()
	hostID := currentManagedForwardHostID()
	if db == nil || hostID == "" {
		return nil
	}
	return db.Transaction(func(tx *gorm.DB) error {
		_, err := updateManagedForwardPlanStateIn(tx, hostID, changes...)
		return err
	})
}

func updateManagedForwardPlanStateIn(tx *gorm.DB, hostID string, changes ...managedForwardSpec) (bool, error) {
	plan, exists, err := loadManagedForwardPlanState(tx, hostID)
	if err != nil || !exists {
		return false, err
	}
	if len(changes)%2 != 0 {
		return false, errors.New("managed forwarding recovery update requires old and new specs")
	}
	for i := 0; i+1 < len(changes); i += 2 {
		oldSpec := changes[i].normalized()
		newSpec := changes[i+1].normalized()
		if oldSpec.active && strings.TrimSpace(oldSpec.tag) != "" {
			kept := plan.entries[:0]
			for _, entry := range plan.entries {
				if entry.spec.tag != oldSpec.tag {
					kept = append(kept, entry)
				}
			}
			plan.entries = kept
		}
		if !newSpec.active {
			continue
		}
		for _, entry := range plan.entries {
			if entry.spec.tag == newSpec.tag {
				return false, fmt.Errorf("managed forwarding recovery state already contains tag %q", newSpec.tag)
			}
		}
		plan.entries = append(plan.entries, managedForwardPlanEntry{scope: "增量更新", spec: newSpec})
	}
	if err := saveManagedForwardPlanState(tx, hostID, plan); err != nil {
		return false, err
	}
	return true, nil
}
