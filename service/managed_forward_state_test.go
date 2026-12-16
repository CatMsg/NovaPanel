package service

import (
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/CatMsg/NovaPanel/database/model"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func openManagedForwardStateTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "managed-forward-state.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	if err := db.Migrator().CreateTable(&model.ManagedForwardPlanState{}); err != nil {
		t.Fatalf("create test recovery-state table: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get test database handle: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	return db
}

func sampleManagedForwardPlan() *managedForwardPlan {
	return &managedForwardPlan{entries: []managedForwardPlanEntry{{
		scope: "入站",
		spec: managedForwardSpec{
			tag: "inbound-a", listenPort: 4100, portRanges: []managedPortRange{{start: 4100, end: 4100}, {start: 4200, end: 4200}},
			protocols: []string{"tcp", "udp"}, removeProtocols: []string{"tcp", "udp"}, active: true,
		},
	}}}
}

func TestManagedForwardPlanStateRoundTripAndHostBinding(t *testing.T) {
	db := openManagedForwardStateTestDB(t)
	want := sampleManagedForwardPlan()
	if err := saveManagedForwardPlanState(db, "host-a", want); err != nil {
		t.Fatalf("save recovery state: %v", err)
	}
	got, exists, err := loadManagedForwardPlanState(db, "host-a")
	if err != nil || !exists {
		t.Fatalf("load recovery state: exists=%v err=%v", exists, err)
	}
	if !reflect.DeepEqual(got.entries, want.entries) {
		t.Fatalf("recovery state mismatch: got %#v want %#v", got.entries, want.entries)
	}
	if _, exists, err := loadManagedForwardPlanState(db, "host-b"); err != nil || exists {
		t.Fatalf("a different host must not load this recovery plan: exists=%v err=%v", exists, err)
	}
}

func TestManagedForwardPlanStateRejectsCorruptAndInvalidEntries(t *testing.T) {
	db := openManagedForwardStateTestDB(t)
	if err := saveManagedForwardPlanState(db, "host-a", sampleManagedForwardPlan()); err != nil {
		t.Fatalf("save recovery state: %v", err)
	}
	if err := db.Model(&model.ManagedForwardPlanState{}).Where("id = ?", managedForwardPlanStateID).Update("plan_json", []byte("{")).Error; err != nil {
		t.Fatalf("write corrupt recovery state: %v", err)
	}
	if _, _, err := loadManagedForwardPlanState(db, "host-a"); err == nil {
		t.Fatal("corrupt JSON must be rejected")
	}
	invalid := []byte(`{"entries":[{"scope":"入站","tag":"bad","listen_port":4100,"port_ranges":[{"start":0,"end":4100}],"protocols":["tcp"]}]}`)
	if err := db.Model(&model.ManagedForwardPlanState{}).Where("id = ?", managedForwardPlanStateID).Update("plan_json", invalid).Error; err != nil {
		t.Fatalf("write invalid recovery state: %v", err)
	}
	if _, _, err := loadManagedForwardPlanState(db, "host-a"); err == nil {
		t.Fatal("invalid port ranges must be rejected")
	}
}

func TestUpdateManagedForwardPlanStateInReplacesAndRemovesEntries(t *testing.T) {
	db := openManagedForwardStateTestDB(t)
	plan := sampleManagedForwardPlan()
	plan.entries = append(plan.entries, managedForwardPlanEntry{scope: "面板", spec: managedForwardSpec{
		tag: "panel", listenPort: 2095, ports: []int{2095}, protocols: []string{"tcp"}, active: true,
	}})
	if err := saveManagedForwardPlanState(db, "host-a", plan); err != nil {
		t.Fatalf("save initial recovery state: %v", err)
	}
	oldSpec := managedForwardSpec{tag: "inbound-a", listenPort: 4100, ports: []int{4100, 4200}, protocols: []string{"tcp", "udp"}, active: true}
	newSpec := managedForwardSpec{tag: "inbound-a", listenPort: 4300, ports: []int{4300}, protocols: []string{"tcp"}, active: true}
	if err := db.Transaction(func(tx *gorm.DB) error {
		updated, err := updateManagedForwardPlanStateIn(tx, "host-a", oldSpec, newSpec)
		if !updated && err == nil {
			return errors.New("existing checkpoint was not updated")
		}
		return err
	}); err != nil {
		t.Fatalf("replace recovery-state entry: %v", err)
	}
	removeSpec := newSpec
	removeSpec.active = false
	if err := db.Transaction(func(tx *gorm.DB) error {
		updated, err := updateManagedForwardPlanStateIn(tx, "host-a", newSpec, removeSpec)
		if !updated && err == nil {
			return errors.New("existing checkpoint was not updated")
		}
		return err
	}); err != nil {
		t.Fatalf("remove recovery-state entry: %v", err)
	}
	got, exists, err := loadManagedForwardPlanState(db, "host-a")
	if err != nil || !exists {
		t.Fatalf("load updated recovery state: exists=%v err=%v", exists, err)
	}
	if len(got.entries) != 1 || got.entries[0].spec.tag != "panel" {
		t.Fatalf("expected only untouched panel entry after replace and remove, got %#v", got.entries)
	}
}

func TestUpdateManagedForwardPlanStateInRequiresExistingCheckpoint(t *testing.T) {
	db := openManagedForwardStateTestDB(t)
	updated, err := updateManagedForwardPlanStateIn(db, "host-a", managedForwardSpec{}, managedForwardSpec{})
	if err != nil || updated {
		t.Fatalf("incremental changes without a full checkpoint must be skipped: updated=%v err=%v", updated, err)
	}
}
