package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/database/model"
)

func TestApplyManagedForwardPlanRetriesTransientFailure(t *testing.T) {
	plan := &managedForwardPlan{entries: []managedForwardPlanEntry{{
		scope: "入站",
		spec: managedForwardSpec{
			tag: "retry-test", listenPort: 4100, ports: []int{4100},
			protocols: []string{"tcp"}, removeProtocols: []string{"tcp", "udp"}, active: true,
		},
	}}}
	var calls []string
	applyAttempts := 0
	execute := func(action, tag string, listenPort int, ranges []managedPortRange, protocols []string) error {
		calls = append(calls, action+":"+tag)
		if action == "apply" {
			applyAttempts++
			if applyAttempts == 1 {
				return errors.New("temporary firewall command failure")
			}
		}
		return nil
	}

	if err := applyManagedForwardPlanWithExecutor(plan, execute); err != nil {
		t.Fatalf("transient failure should recover on retry: %v", err)
	}
	want := []string{"apply:retry-test", "apply:retry-test"}
	if len(calls) != len(want) {
		t.Fatalf("unexpected executor calls: got %v, want %v", calls, want)
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Fatalf("unexpected executor calls: got %v, want %v", calls, want)
		}
	}
}

func TestApplyManagedForwardPlanReportsPersistentFailure(t *testing.T) {
	plan := &managedForwardPlan{entries: []managedForwardPlanEntry{{
		scope: "入站",
		spec: managedForwardSpec{
			tag: "persistent-failure", listenPort: 4101, ports: []int{4101},
			protocols: []string{"tcp"}, removeProtocols: []string{"tcp", "udp"}, active: true,
		},
	}}}
	applyAttempts := 0
	removeAttempts := 0
	execute := func(action, tag string, listenPort int, ranges []managedPortRange, protocols []string) error {
		switch action {
		case "apply":
			applyAttempts++
			return errors.New("persistent apply failure")
		case "remove":
			removeAttempts++
			return nil
		default:
			return errors.New("unexpected action")
		}
	}

	err := applyManagedForwardPlanWithExecutor(plan, execute)
	if err == nil || !strings.Contains(err.Error(), "重试应用入站 persistent-failure") || !strings.Contains(err.Error(), "已停止应用后续规则") {
		t.Fatalf("expected persistent apply failure and stop warning, got %v", err)
	}
	if applyAttempts != 2 || removeAttempts != 0 {
		t.Fatalf("unexpected recovery attempts: apply=%d remove=%d", applyAttempts, removeAttempts)
	}
}

func TestApplyManagedForwardPlanStopsBeforeLaterEntriesAfterPersistentFailure(t *testing.T) {
	entry := func(tag string) managedForwardPlanEntry {
		return managedForwardPlanEntry{scope: "入站", spec: managedForwardSpec{
			tag: tag, listenPort: 4100, ports: []int{4100},
			protocols: []string{"tcp"}, removeProtocols: []string{"tcp", "udp"}, active: true,
		}}
	}
	plan := &managedForwardPlan{entries: []managedForwardPlanEntry{entry("first"), entry("failed"), entry("later")}}
	var calls []string
	applyErr := errors.New("firewall backend unavailable")
	execute := func(action, tag string, _ int, _ []managedPortRange, _ []string) error {
		calls = append(calls, action+":"+tag)
		if tag == "failed" {
			return applyErr
		}
		return nil
	}
	pruned := false
	err := reconcileManagedForwardPlan(plan, func() error {
		return applyManagedForwardPlanWithExecutor(plan, execute)
	}, func(*managedForwardPlan) error {
		pruned = true
		return nil
	})
	if !errors.Is(err, applyErr) {
		t.Fatalf("expected persistent backend failure, got %v", err)
	}
	if want := []string{"apply:first", "apply:failed", "apply:failed"}; !reflect.DeepEqual(calls, want) {
		t.Fatalf("failure must stop subsequent changes and avoid cross-backend removal: got %v, want %v", calls, want)
	}
	if pruned {
		t.Fatal("failed plan must not prune other existing rules")
	}
}

func TestApplyManagedForwardPlanContinuesAfterImmediateRecovery(t *testing.T) {
	entry := func(tag string) managedForwardPlanEntry {
		return managedForwardPlanEntry{scope: "入站", spec: managedForwardSpec{
			tag: tag, listenPort: 4100, ports: []int{4100}, protocols: []string{"tcp"}, active: true,
		}}
	}
	plan := &managedForwardPlan{entries: []managedForwardPlanEntry{entry("first"), entry("later")}}
	var calls []string
	execute := func(action, tag string, _ int, _ []managedPortRange, _ []string) error {
		calls = append(calls, action+":"+tag)
		if len(calls) == 1 {
			return errors.New("temporary failure")
		}
		return nil
	}
	if err := applyManagedForwardPlanWithExecutor(plan, execute); err != nil {
		t.Fatalf("recovered plan should apply remaining entries: %v", err)
	}
	if want := []string{"apply:first", "apply:first", "apply:later"}; !reflect.DeepEqual(calls, want) {
		t.Fatalf("retry must precede later entries: got %v, want %v", calls, want)
	}
}

func TestReconcileManagedForwardPlanKeepsExistingRulesWhenApplyFails(t *testing.T) {
	plan := &managedForwardPlan{issues: []error{errors.New("SSH port conflict")}}
	pruned := false
	applyErr := errors.New("apply failed")

	err := reconcileManagedForwardPlan(plan, func() error { return applyErr }, func(*managedForwardPlan) error {
		pruned = true
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "未清理其余现有规则") || !errors.Is(err, applyErr) {
		t.Fatalf("expected apply failure and preservation warning, got %v", err)
	}
	if !strings.Contains(err.Error(), "SSH port conflict") {
		t.Fatalf("plan issues should be reported with the apply error, got %v", err)
	}
	if pruned {
		t.Fatal("stale rules must not be pruned after an apply failure")
	}
}

func TestReconcileManagedForwardPlanPrunesAfterSuccessfulApply(t *testing.T) {
	plan := &managedForwardPlan{issues: []error{errors.New("SSH port conflict")}}
	pruned := false
	err := reconcileManagedForwardPlan(plan, func() error { return nil }, func(got *managedForwardPlan) error {
		pruned = true
		if got != plan {
			t.Fatal("prune received a different desired-state plan")
		}
		return nil
	})
	if !pruned {
		t.Fatal("stale rules should be pruned after successful apply")
	}
	if err == nil || !strings.Contains(err.Error(), "SSH port conflict") {
		t.Fatalf("expected non-fatal plan issue to be reported after prune, got %v", err)
	}
}

func TestReconcileManagedForwardPlanRestoresPreviousPlanAfterApplyFailure(t *testing.T) {
	desired := &managedForwardPlan{entries: []managedForwardPlanEntry{{scope: "入站", spec: managedForwardSpec{tag: "new", listenPort: 4101, ports: []int{4101}, protocols: []string{"tcp"}, active: true}}}}
	previous := &managedForwardPlan{entries: []managedForwardPlanEntry{{scope: "入站", spec: managedForwardSpec{tag: "old", listenPort: 4100, ports: []int{4100}, protocols: []string{"tcp"}, active: true}}}}
	applyErr := errors.New("new firewall entry failed")
	var applied []*managedForwardPlan
	var pruned []*managedForwardPlan
	err, committed := reconcileManagedForwardPlanWithRollback(desired, previous, func(plan *managedForwardPlan) error {
		applied = append(applied, plan)
		if plan == desired {
			return applyErr
		}
		return nil
	}, func(plan *managedForwardPlan) error {
		pruned = append(pruned, plan)
		return nil
	})
	if committed {
		t.Fatal("failed desired plan must not be committed")
	}
	if !errors.Is(err, applyErr) || !strings.Contains(err.Error(), "开始恢复上次成功计划") {
		t.Fatalf("expected desired failure and rollback context, got %v", err)
	}
	if len(applied) != 2 || applied[0] != desired || len(applied[1].entries) != 1 || applied[1].entries[0].spec.tag != "old" {
		t.Fatalf("expected desired apply followed by prior-plan restore, got %#v", applied)
	}
	if len(pruned) != 1 || len(pruned[0].entries) != 1 || pruned[0].entries[0].spec.tag != "old" {
		t.Fatalf("expected only prior plan to be pruned after rollback, got %#v", pruned)
	}
}

func TestReconcileManagedForwardPlanRestoresPreviousPlanAfterPruneFailure(t *testing.T) {
	desired := &managedForwardPlan{entries: []managedForwardPlanEntry{{scope: "入站", spec: managedForwardSpec{tag: "new", listenPort: 4101, ports: []int{4101}, protocols: []string{"tcp"}, active: true}}}}
	previous := &managedForwardPlan{entries: []managedForwardPlanEntry{{scope: "入站", spec: managedForwardSpec{tag: "old", listenPort: 4100, ports: []int{4100}, protocols: []string{"tcp"}, active: true}}}}
	pruneErr := errors.New("stale rule prune failed")
	var applied []*managedForwardPlan
	var pruned []*managedForwardPlan
	err, committed := reconcileManagedForwardPlanWithRollback(desired, previous, func(plan *managedForwardPlan) error {
		applied = append(applied, plan)
		return nil
	}, func(plan *managedForwardPlan) error {
		pruned = append(pruned, plan)
		if plan == desired {
			return pruneErr
		}
		return nil
	})
	if committed {
		t.Fatal("failed prune must not commit the desired plan")
	}
	if !errors.Is(err, pruneErr) || !strings.Contains(err.Error(), "清理过期受管防火墙规则失败") {
		t.Fatalf("expected prune failure and rollback context, got %v", err)
	}
	if len(applied) != 2 || applied[0] != desired || len(applied[1].entries) != 1 || applied[1].entries[0].spec.tag != "old" {
		t.Fatalf("expected desired apply followed by prior-plan restore, got %#v", applied)
	}
	if len(pruned) != 2 || pruned[0] != desired || len(pruned[1].entries) != 1 || pruned[1].entries[0].spec.tag != "old" {
		t.Fatalf("expected desired prune failure followed by prior-plan prune, got %#v", pruned)
	}
}

func TestReconcileManagedForwardPlanReportsRollbackFailure(t *testing.T) {
	desired := &managedForwardPlan{}
	previous := &managedForwardPlan{}
	applyErr := errors.New("desired apply failed")
	rollbackErr := errors.New("previous plan restore failed")
	calls := 0
	err, committed := reconcileManagedForwardPlanWithRollback(desired, previous, func(*managedForwardPlan) error {
		calls++
		if calls == 1 {
			return applyErr
		}
		return rollbackErr
	}, func(*managedForwardPlan) error { return nil })
	if committed || !errors.Is(err, applyErr) || !errors.Is(err, rollbackErr) {
		t.Fatalf("expected original and rollback failures to be preserved, committed=%v err=%v", committed, err)
	}
}

func TestSyncManagedForwardSpecsAppliesNewTagBeforeRemovingOldTag(t *testing.T) {
	oldSpec := managedForwardSpec{tag: "old-tag", listenPort: 4100, ports: []int{4100}, protocols: []string{"tcp"}, active: true}
	newSpec := managedForwardSpec{tag: "new-tag", listenPort: 4101, ports: []int{4101}, protocols: []string{"tcp"}, active: true}
	var calls []string
	err := syncManagedForwardSpecsWithExecutor(oldSpec, newSpec, func(action, tag string, _ int, _ []managedPortRange, _ []string) error {
		calls = append(calls, action+":"+tag)
		return nil
	})
	if err != nil {
		t.Fatalf("sync managed forwarding: %v", err)
	}
	if want := []string{"apply:new-tag", "remove:old-tag"}; !reflect.DeepEqual(calls, want) {
		t.Fatalf("new rule must be live before the old one is removed: got %v want %v", calls, want)
	}
}

func TestSyncManagedForwardSpecsRestoresOldTagWhenCleanupFails(t *testing.T) {
	oldSpec := managedForwardSpec{tag: "old-tag", listenPort: 4100, ports: []int{4100}, protocols: []string{"tcp"}, active: true}
	newSpec := managedForwardSpec{tag: "new-tag", listenPort: 4101, ports: []int{4101}, protocols: []string{"tcp"}, active: true}
	removeErr := errors.New("old managed rule could not be removed")
	var calls []string
	err := syncManagedForwardSpecsWithExecutor(oldSpec, newSpec, func(action, tag string, _ int, _ []managedPortRange, _ []string) error {
		calls = append(calls, action+":"+tag)
		if action == "remove" && tag == "old-tag" {
			return removeErr
		}
		return nil
	})
	if !errors.Is(err, removeErr) {
		t.Fatalf("expected old-rule cleanup failure to be returned, got %v", err)
	}
	if want := []string{"apply:new-tag", "remove:old-tag", "remove:new-tag", "apply:old-tag"}; !reflect.DeepEqual(calls, want) {
		t.Fatalf("cleanup failure must remove the new rule and restore the old one: got %v want %v", calls, want)
	}
}

func TestSyncManagedForwardSpecsRestoresOldTagWhenNewApplyFails(t *testing.T) {
	oldSpec := managedForwardSpec{tag: "old-tag", listenPort: 4100, ports: []int{4100}, protocols: []string{"tcp"}, active: true}
	newSpec := managedForwardSpec{tag: "new-tag", listenPort: 4101, ports: []int{4101}, protocols: []string{"tcp"}, active: true}
	applyErr := errors.New("new managed rule could not be applied")
	var calls []string
	err := syncManagedForwardSpecsWithExecutor(oldSpec, newSpec, func(action, tag string, _ int, _ []managedPortRange, _ []string) error {
		calls = append(calls, action+":"+tag)
		if action == "apply" && tag == "new-tag" {
			return applyErr
		}
		return nil
	})
	if !errors.Is(err, applyErr) {
		t.Fatalf("expected new-rule apply failure to be returned, got %v", err)
	}
	if want := []string{"apply:new-tag", "remove:new-tag", "apply:old-tag"}; !reflect.DeepEqual(calls, want) {
		t.Fatalf("failed new rule must be followed by restoring the old rule: got %v want %v", calls, want)
	}
}

func TestSyncManagedForwardSpecsRestoresSameTagWhenCleanupFails(t *testing.T) {
	oldSpec := managedForwardSpec{tag: "same-tag", listenPort: 4100, ports: []int{4100}, protocols: []string{"tcp"}, active: true}
	newSpec := managedForwardSpec{tag: "same-tag", listenPort: 4101, ports: []int{4101}, protocols: []string{"tcp"}, active: true}
	removeErr := errors.New("old same-tag rules could not be cleared")
	var calls []string
	err := syncManagedForwardSpecsWithExecutor(oldSpec, newSpec, func(action, tag string, port int, _ []managedPortRange, _ []string) error {
		calls = append(calls, fmt.Sprintf("%s:%s:%d", action, tag, port))
		if action == "remove" {
			return removeErr
		}
		return nil
	})
	if !errors.Is(err, removeErr) {
		t.Fatalf("expected cleanup failure, got %v", err)
	}
	if want := []string{"remove:same-tag:4100", "apply:same-tag:4100"}; !reflect.DeepEqual(calls, want) {
		t.Fatalf("cleanup failure must restore the previous same-tag rule: got %v want %v", calls, want)
	}
}

func TestSyncManagedForwardSpecsRestoresSameTagWhenNewApplyFails(t *testing.T) {
	oldSpec := managedForwardSpec{tag: "same-tag", listenPort: 4100, ports: []int{4100}, protocols: []string{"tcp"}, active: true}
	newSpec := managedForwardSpec{tag: "same-tag", listenPort: 4101, ports: []int{4101}, protocols: []string{"tcp"}, active: true}
	applyErr := errors.New("new same-tag rule could not be applied")
	var calls []string
	err := syncManagedForwardSpecsWithExecutor(oldSpec, newSpec, func(action, tag string, port int, _ []managedPortRange, _ []string) error {
		calls = append(calls, fmt.Sprintf("%s:%s:%d", action, tag, port))
		if action == "apply" && port == newSpec.listenPort {
			return applyErr
		}
		return nil
	})
	if !errors.Is(err, applyErr) {
		t.Fatalf("expected new apply failure, got %v", err)
	}
	if want := []string{"remove:same-tag:4100", "apply:same-tag:4101", "apply:same-tag:4100"}; !reflect.DeepEqual(calls, want) {
		t.Fatalf("failed same-tag replacement must restore the previous rule: got %v want %v", calls, want)
	}
}

func TestValidateManagedPanelPorts(t *testing.T) {
	originalPorts := getSSHListenPorts()
	t.Cleanup(func() {
		_ = storeSSHListenPorts(originalPorts, nil)
	})

	if err := ValidateManagedPanelPorts(2095, 2096); err != nil {
		t.Fatalf("unexpected validation error: %v", err)
	}

	if err := ValidateManagedPanelPorts(2095, 2095); err == nil {
		t.Fatal("expected duplicate panel ports to be rejected")
	}

	if err := storeSSHListenPorts([]int{2095}, nil); err != nil {
		t.Fatalf("store ssh listen ports: %v", err)
	}
	if err := ValidateManagedPanelPorts(2095, 2096); err == nil {
		t.Fatal("expected ssh conflict to be rejected")
	}
}

func TestBuildManagedForwardPlanRejectsInvalidLegacyConfigBeforePurge(t *testing.T) {
	originalPorts := getSSHListenPorts()
	t.Cleanup(func() {
		_ = storeSSHListenPorts(originalPorts, nil)
	})
	if err := database.InitDB(filepath.Join(t.TempDir(), "managed-forward-plan.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}
	settingService := &SettingService{}
	if _, err := settingService.GetAllSetting(); err != nil {
		t.Fatalf("initialize settings: %v", err)
	}
	if err := storeSSHListenPorts(nil, nil); err != nil {
		t.Fatalf("clear SSH ports: %v", err)
	}
	inbound := model.Inbound{
		Type:    "mixed",
		Tag:     "legacy-invalid-port",
		Options: json.RawMessage(`{"listen_port":70000}`),
	}
	if err := database.GetDB().Create(&inbound).Error; err != nil {
		t.Fatalf("create invalid legacy inbound: %v", err)
	}

	plan, err := buildManagedForwardPlan(settingService, &InboundService{}, &EndpointService{})
	if err == nil || !strings.Contains(err.Error(), inbound.Tag) {
		t.Fatalf("expected preflight to reject invalid inbound %q, got %v", inbound.Tag, err)
	}
	if plan != nil {
		t.Fatalf("invalid desired state must not produce an applicable plan: %#v", plan)
	}
}

func TestBuildManagedForwardPlanSkipsAndReportsSSHConflicts(t *testing.T) {
	originalPorts := getSSHListenPorts()
	t.Cleanup(func() {
		_ = storeSSHListenPorts(originalPorts, nil)
	})
	if err := storeSSHListenPorts([]int{2222}, nil); err != nil {
		t.Fatalf("set test SSH port: %v", err)
	}
	if err := database.InitDB(filepath.Join(t.TempDir(), "managed-forward-ssh-conflict.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}
	settingService := &SettingService{}
	if _, err := settingService.GetAllSetting(); err != nil {
		t.Fatalf("initialize settings: %v", err)
	}
	inbound := model.Inbound{
		Type:    "mixed",
		Tag:     "legacy-ssh-conflict",
		Options: json.RawMessage(`{"listen_port":2222}`),
	}
	if err := database.GetDB().Create(&inbound).Error; err != nil {
		t.Fatalf("create SSH-conflicting inbound: %v", err)
	}

	plan, err := buildManagedForwardPlan(settingService, &InboundService{}, nil)
	if err != nil {
		t.Fatalf("SSH conflict should be reported as a skipped entry, not block the whole plan: %v", err)
	}
	if len(plan.issues) != 1 || !strings.Contains(plan.issues[0].Error(), inbound.Tag) {
		t.Fatalf("expected one tagged SSH conflict issue, got %#v", plan.issues)
	}
	if len(plan.entries) != 2 {
		t.Fatalf("panel forwarding should remain in the plan while the conflicting inbound is skipped: got %d entries", len(plan.entries))
	}
}

func TestManagedPortForwardingReadWaitsForBatchLock(t *testing.T) {
	portForwardingBatchMu.Lock()
	locked := true
	t.Cleanup(func() {
		if locked {
			portForwardingBatchMu.Unlock()
		}
	})
	started := make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		close(started)
		finished <- withManagedPortForwardingReadLock(func() error { return nil })
	}()
	<-started
	select {
	case err := <-finished:
		t.Fatalf("read operation passed through an exclusive rebuild lock: %v", err)
	case <-time.After(25 * time.Millisecond):
	}

	portForwardingBatchMu.Unlock()
	locked = false
	select {
	case err := <-finished:
		if err != nil {
			t.Fatalf("read operation failed after rebuild lock released: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("read operation did not resume after rebuild lock released")
	}
}

func TestManagedPortForwardingReplaceHoldsReadLockUntilApplyFinishes(t *testing.T) {
	originalPorts := getSSHListenPorts()
	if err := storeSSHListenPorts(nil, nil); err != nil {
		t.Fatalf("clear SSH ports: %v", err)
	}
	t.Cleanup(func() { _ = storeSSHListenPorts(originalPorts, nil) })

	oldSpec := managedForwardSpec{
		tag: "replace-lock-test", listenPort: 31001, ports: []int{31001},
		protocols: []string{"tcp"}, active: true,
	}
	newSpec := managedForwardSpec{
		tag: "replace-lock-test", listenPort: 31002, ports: []int{31002},
		protocols: []string{"tcp"}, active: true,
	}
	removeStarted := make(chan struct{})
	applyStarted := make(chan struct{})
	releaseRemove := make(chan struct{})
	releaseApply := make(chan struct{})
	var releaseRemoveOnce, releaseApplyOnce sync.Once
	releaseRemoveGate := func() { releaseRemoveOnce.Do(func() { close(releaseRemove) }) }
	releaseApplyGate := func() { releaseApplyOnce.Do(func() { close(releaseApply) }) }
	defer func() {
		releaseRemoveGate()
		releaseApplyGate()
	}()

	execute := func(action, _ string, _ int, _ []managedPortRange, _ []string) error {
		switch action {
		case "remove":
			close(removeStarted)
			<-releaseRemove
		case "apply":
			close(applyStarted)
			<-releaseApply
		default:
			t.Errorf("unexpected forwarding action %q", action)
		}
		return nil
	}
	mutationDone := make(chan error, 1)
	go func() { mutationDone <- syncManagedForwardSpecsWithExecutor(oldSpec, newSpec, execute) }()
	select {
	case <-removeStarted:
	case <-time.After(time.Second):
		t.Fatal("replace did not begin clearing previous backend rules")
	}

	rebuildAcquired := make(chan struct{})
	go func() {
		portForwardingBatchMu.Lock()
		close(rebuildAcquired)
		portForwardingBatchMu.Unlock()
	}()
	assertRebuildBlocked := func(stage string) {
		t.Helper()
		select {
		case <-rebuildAcquired:
			t.Fatalf("rebuild interleaved with port replacement during %s", stage)
		case <-time.After(25 * time.Millisecond):
		}
	}
	assertRebuildBlocked("legacy-rule cleanup")
	releaseRemoveGate()
	select {
	case <-applyStarted:
	case <-time.After(time.Second):
		t.Fatal("replace did not continue to applying the new rule")
	}
	assertRebuildBlocked("new-rule application")
	releaseApplyGate()
	select {
	case err := <-mutationDone:
		if err != nil {
			t.Fatalf("replace failed: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("replace did not finish after its commands were released")
	}
	select {
	case <-rebuildAcquired:
	case <-time.After(time.Second):
		t.Fatal("rebuild did not resume after the replacement completed")
	}
}

func TestManagedPortForwardingReplacementsAreSerialized(t *testing.T) {
	originalPorts := getSSHListenPorts()
	if err := storeSSHListenPorts(nil, nil); err != nil {
		t.Fatalf("clear SSH ports: %v", err)
	}
	t.Cleanup(func() { _ = storeSSHListenPorts(originalPorts, nil) })

	firstOld := managedForwardSpec{tag: "serial-replace-test", listenPort: 31101, ports: []int{31101}, protocols: []string{"tcp"}, active: true}
	firstNew := managedForwardSpec{tag: "serial-replace-test", listenPort: 31102, ports: []int{31102}, protocols: []string{"tcp"}, active: true}
	secondOld := firstNew
	secondNew := managedForwardSpec{tag: "serial-replace-test", listenPort: 31103, ports: []int{31103}, protocols: []string{"tcp"}, active: true}
	firstRemoveStarted := make(chan struct{})
	firstApplyStarted := make(chan struct{})
	secondCommandStarted := make(chan struct{})
	releaseFirstRemove := make(chan struct{})
	releaseFirstApply := make(chan struct{})
	var releaseRemoveOnce, releaseApplyOnce, secondCommandOnce sync.Once
	releaseRemove := func() { releaseRemoveOnce.Do(func() { close(releaseFirstRemove) }) }
	releaseApply := func() { releaseApplyOnce.Do(func() { close(releaseFirstApply) }) }
	defer func() {
		releaseRemove()
		releaseApply()
	}()

	firstExecutor := func(action, _ string, _ int, _ []managedPortRange, _ []string) error {
		switch action {
		case "remove":
			close(firstRemoveStarted)
			<-releaseFirstRemove
		case "apply":
			close(firstApplyStarted)
			<-releaseFirstApply
		}
		return nil
	}
	secondExecutor := func(string, string, int, []managedPortRange, []string) error {
		secondCommandOnce.Do(func() { close(secondCommandStarted) })
		return nil
	}
	firstDone := make(chan error, 1)
	go func() { firstDone <- syncManagedForwardSpecsWithExecutor(firstOld, firstNew, firstExecutor) }()
	select {
	case <-firstRemoveStarted:
	case <-time.After(time.Second):
		t.Fatal("first replacement did not start clearing old backend rules")
	}
	secondCallStarted := make(chan struct{})
	secondDone := make(chan error, 1)
	go func() {
		close(secondCallStarted)
		secondDone <- syncManagedForwardSpecsWithExecutor(secondOld, secondNew, secondExecutor)
	}()
	<-secondCallStarted
	select {
	case <-secondCommandStarted:
		t.Fatal("second replacement interleaved before the first cleared its old rule")
	case <-time.After(50 * time.Millisecond):
	}
	releaseRemove()
	select {
	case <-firstApplyStarted:
	case <-time.After(time.Second):
		t.Fatal("first replacement did not start applying the replacement rule")
	}
	select {
	case <-secondCommandStarted:
		t.Fatal("second replacement interleaved before the first applied its new rule")
	case <-time.After(50 * time.Millisecond):
	}

	releaseApply()
	select {
	case err := <-firstDone:
		if err != nil {
			t.Fatalf("first replacement failed: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("first replacement did not finish")
	}
	select {
	case <-secondCommandStarted:
	case <-time.After(time.Second):
		t.Fatal("second replacement did not begin after the first completed")
	}
	select {
	case err := <-secondDone:
		if err != nil {
			t.Fatalf("second replacement failed: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("second replacement did not finish")
	}
}

func TestManagedPanelPortForwardingKeepsOneBatchLockAcrossBothPorts(t *testing.T) {
	originalPorts := getSSHListenPorts()
	if err := storeSSHListenPorts(nil, nil); err != nil {
		t.Fatalf("clear SSH ports: %v", err)
	}
	t.Cleanup(func() { _ = storeSSHListenPorts(originalPorts, nil) })

	webApplyStarted := make(chan struct{})
	subApplyStarted := make(chan struct{})
	releaseWebApply := make(chan struct{})
	releaseSubApply := make(chan struct{})
	var releaseWebOnce, releaseSubOnce sync.Once
	releaseWeb := func() { releaseWebOnce.Do(func() { close(releaseWebApply) }) }
	releaseSub := func() { releaseSubOnce.Do(func() { close(releaseSubApply) }) }
	defer func() {
		releaseWeb()
		releaseSub()
	}()

	execute := func(action, tag string, _ int, _ []managedPortRange, _ []string) error {
		if action != "apply" {
			return nil
		}
		switch tag {
		case managedWebPortForwardTag:
			close(webApplyStarted)
			<-releaseWebApply
		case managedSubPortForwardTag:
			close(subApplyStarted)
			<-releaseSubApply
		}
		return nil
	}
	transactionDone := make(chan error, 1)
	go func() {
		transactionDone <- syncManagedPanelPortForwardingTransaction(2095, 3000, 2096, 3001, execute, nil)
	}()
	select {
	case <-webApplyStarted:
	case <-time.After(time.Second):
		t.Fatal("panel transaction did not apply the web port first")
	}

	rebuildAcquired := make(chan struct{})
	go func() {
		portForwardingBatchMu.Lock()
		close(rebuildAcquired)
		portForwardingBatchMu.Unlock()
	}()
	assertRebuildBlocked := func(stage string) {
		t.Helper()
		select {
		case <-rebuildAcquired:
			t.Fatalf("rebuild interleaved with panel port transaction during %s", stage)
		case <-time.After(25 * time.Millisecond):
		}
	}
	assertRebuildBlocked("web-port apply")

	releaseWeb()
	select {
	case <-subApplyStarted:
	case <-time.After(time.Second):
		t.Fatal("panel transaction did not proceed to the subscription port")
	}
	assertRebuildBlocked("subscription-port apply")
	releaseSub()
	select {
	case err := <-transactionDone:
		if err != nil {
			t.Fatalf("panel port transaction failed: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("panel port transaction did not finish")
	}
	select {
	case <-rebuildAcquired:
	case <-time.After(time.Second):
		t.Fatal("rebuild did not resume after panel port transaction")
	}
}

func TestResolveHY2ForwardScriptUsesExecutableDirectory(t *testing.T) {
	installDir := t.TempDir()
	scriptPath := filepath.Join(installDir, "scripts", "hy2-forward.sh")
	if err := os.MkdirAll(filepath.Dir(scriptPath), 0o755); err != nil {
		t.Fatalf("create scripts directory: %v", err)
	}
	if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write forwarding script: %v", err)
	}

	got := resolveHY2ForwardScript(filepath.Join(installDir, "novas"))
	if got != scriptPath {
		t.Fatalf("resolved forwarding script %q, want %q", got, scriptPath)
	}
}

func TestCollectMieruInboundForwardPortsUsesConfiguredTransport(t *testing.T) {
	inbound := &model.Inbound{
		Type: "mieru",
		Tag:  "mieru-single-port",
		Options: json.RawMessage(`{
			"listen_port":24000,
			"transport":"UDP"
		}`),
	}

	spec, err := collectInboundForwardSpec(inbound)
	if err != nil {
		t.Fatalf("collect Mieru ports: %v", err)
	}
	if !spec.active || spec.listenPort != 24000 {
		t.Fatalf("unexpected Mieru forwarding state: active=%v listen=%d", spec.active, spec.listenPort)
	}
	if got := len(spec.portRanges); got != 1 ||
		spec.portRanges[0] != (managedPortRange{start: 24000, end: 24000}) {
		t.Fatalf("unexpected Mieru port ranges: %#v", spec.portRanges)
	}
	if len(spec.protocols) != 1 || spec.protocols[0] != "udp" {
		t.Fatalf("unexpected Mieru protocols: %#v", spec.protocols)
	}
}

func TestCollectMasqueInboundForwardPortIsUDPOnly(t *testing.T) {
	inbound := &model.Inbound{
		Type:    "masque",
		Tag:     "masque-inbound",
		Options: json.RawMessage(`{"listen_port":8443}`),
	}

	spec, err := collectInboundForwardSpec(inbound)
	if err != nil {
		t.Fatalf("collect MASQUE port: %v", err)
	}
	if !spec.active || spec.listenPort != 8443 || len(spec.portRanges) != 1 || spec.portRanges[0].start != 8443 {
		t.Fatalf("unexpected MASQUE forwarding state: %#v", spec)
	}
	if len(spec.protocols) != 1 || spec.protocols[0] != "udp" {
		t.Fatalf("unexpected MASQUE protocols: %#v", spec.protocols)
	}
}

func TestCollectHysteria2InboundForwardPortsAreUDPOnly(t *testing.T) {
	inbound := &model.Inbound{
		Type:    "hysteria2",
		Tag:     "hy2-range",
		Options: json.RawMessage(`{"listen_port":443}`),
		OutJson: json.RawMessage(`{"server_ports":["443-445"]}`),
	}

	spec, err := collectInboundForwardSpec(inbound)
	if err != nil {
		t.Fatalf("collect Hysteria2 ports: %v", err)
	}
	if !spec.active || spec.listenPort != 443 || len(spec.portRanges) != 1 || spec.portRanges[0] != (managedPortRange{start: 443, end: 445}) {
		t.Fatalf("unexpected Hysteria2 forwarding state: %#v", spec)
	}
	if len(spec.protocols) != 1 || spec.protocols[0] != "udp" {
		t.Fatalf("unexpected Hysteria2 protocols: %#v", spec.protocols)
	}
}

func TestCollectInboundForwardProtocolsMatchesListenerTransport(t *testing.T) {
	tests := []struct {
		name     string
		typeName string
		options  string
		want     []string
		tls      bool
	}{
		{name: "mixed", typeName: "mixed", want: []string{"tcp"}},
		{name: "socks ignores proxy network", typeName: "socks", options: `,"network":"udp"`, want: []string{"tcp"}},
		{name: "http1 uses TCP", typeName: "http", options: `,"version":1`, want: []string{"tcp"}},
		{name: "http2 uses TCP", typeName: "http", options: `,"version":2`, want: []string{"tcp"}, tls: true},
		{name: "http3 uses UDP", typeName: "http", options: `,"version":3`, want: []string{"udp"}, tls: true},
		{name: "legacy default HTTP versions use TCP", typeName: "http", want: []string{"tcp"}},
		{name: "legacy HTTP version list opens each transport", typeName: "http", options: `,"version":[1,3]`, want: []string{"tcp", "udp"}, tls: true},
		{name: "shadowsocks default", typeName: "shadowsocks", want: []string{"tcp", "udp"}},
		{name: "shadowsocks tcp", typeName: "shadowsocks", options: `,"network":"tcp"`, want: []string{"tcp"}},
		{name: "shadowsocks udp array", typeName: "shadowsocks", options: `,"network":["udp"]`, want: []string{"udp"}},
		{name: "vmess", typeName: "vmess", want: []string{"tcp"}},
		{name: "vmess quic transport", typeName: "vmess", options: `,"transport":{"type":"quic"}`, want: []string{"udp"}},
		{name: "trojan", typeName: "trojan", want: []string{"tcp"}},
		{name: "trojan quic transport", typeName: "trojan", options: `,"transport":{"type":"quic"}`, want: []string{"udp"}},
		{name: "naive default", typeName: "naive", want: []string{"tcp", "udp"}},
		{name: "naive udp", typeName: "naive", options: `,"network":"udp"`, want: []string{"udp"}},
		{name: "hysteria", typeName: "hysteria", want: []string{"udp"}},
		{name: "shadowtls", typeName: "shadowtls", want: []string{"tcp"}},
		{name: "tuic", typeName: "tuic", want: []string{"udp"}},
		{name: "hysteria2", typeName: "hysteria2", want: []string{"udp"}},
		{name: "vless", typeName: "vless", want: []string{"tcp"}},
		{name: "vless quic transport", typeName: "vless", options: `,"transport":{"type":"quic"}`, want: []string{"udp"}},
		{name: "anytls", typeName: "anytls", want: []string{"tcp"}},
		{name: "masque", typeName: "masque", want: []string{"udp"}},
		{name: "mieru tcp", typeName: "mieru", options: `,"transport":"TCP"`, want: []string{"tcp"}},
		{name: "mieru udp", typeName: "mieru", options: `,"transport":"UDP"`, want: []string{"udp"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inbound := &model.Inbound{
				Type:    tt.typeName,
				Tag:     tt.name,
				Options: json.RawMessage(`{"listen_port":24000` + tt.options + `}`),
			}
			if tt.tls {
				inbound.TlsId = 1
				inbound.Tls = &model.Tls{Server: json.RawMessage(`{"enabled":true}`)}
			}
			got, err := collectInboundForwardProtocols(inbound)
			if err != nil {
				t.Fatalf("collect protocols: %v", err)
			}
			if strings.Join(got, ",") != strings.Join(tt.want, ",") {
				t.Fatalf("protocols = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestCollectHTTPInboundForwardProtocolsRejectsInvalidVersion(t *testing.T) {
	inbound := &model.Inbound{
		Type:    "http",
		Tag:     "invalid-http-version",
		Options: json.RawMessage(`{"listen_port":24000,"version":[1,4]}`),
	}
	if _, err := collectInboundForwardProtocols(inbound); err == nil {
		t.Fatal("expected invalid HTTP inbound version to be rejected")
	}
}

func TestCollectInboundForwardProtocolsRejectsInvalidDynamicNetwork(t *testing.T) {
	inbound := &model.Inbound{
		Type:    "shadowsocks",
		Tag:     "invalid-network",
		Options: json.RawMessage(`{"listen_port":24000,"network":"icmp"}`),
	}
	if _, err := collectInboundForwardProtocols(inbound); err == nil {
		t.Fatal("expected invalid network to be rejected")
	}
}

func TestCollectWireGuardEndpointForwardPortIsUDPOnly(t *testing.T) {
	endpoint := &model.Endpoint{
		Type:    "wireguard",
		Tag:     "wireguard-endpoint",
		Options: json.RawMessage(`{"listen_port":505}`),
	}

	spec, err := collectEndpointForwardSpec(endpoint)
	if err != nil {
		t.Fatalf("collect WireGuard port: %v", err)
	}
	if !spec.active || spec.listenPort != 505 || len(spec.portRanges) != 1 || spec.portRanges[0].start != 505 {
		t.Fatalf("unexpected WireGuard forwarding state: %#v", spec)
	}
	if len(spec.protocols) != 1 || spec.protocols[0] != "udp" {
		t.Fatalf("unexpected WireGuard protocols: %#v", spec.protocols)
	}
}

func TestManagedPortRangesMergeWithoutExpansion(t *testing.T) {
	ranges := normalizeManagedPortRanges([]managedPortRange{
		{start: 500, end: 500},
		{start: 900, end: 900},
		{start: 1000, end: 1400},
		{start: 1200, end: 1600},
		{start: 901, end: 999},
	})
	if len(ranges) != 2 || ranges[0] != (managedPortRange{start: 500, end: 500}) || ranges[1] != (managedPortRange{start: 900, end: 1600}) {
		t.Fatalf("unexpected merged ranges: %#v", ranges)
	}
	if got := joinManagedPortRanges(ranges); got != "500,900-1600" {
		t.Fatalf("unexpected compact script argument %q", got)
	}
	if got := managedPortRangeCount(ranges); got != 702 {
		t.Fatalf("unexpected covered port count %d", got)
	}
}

func TestSyncManagedPanelPortForwardingInvokesScript(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("panel port forwarding is only exercised on linux")
	}
	installInactiveUFWMock(t)

	originalPorts := getSSHListenPorts()
	t.Cleanup(func() {
		_ = storeSSHListenPorts(originalPorts, nil)
	})
	if err := storeSSHListenPorts([]int{2222}, nil); err != nil {
		t.Fatalf("store ssh listen ports: %v", err)
	}

	workDir := t.TempDir()
	scriptsDir := filepath.Join(workDir, "scripts")
	if err := os.MkdirAll(scriptsDir, 0o755); err != nil {
		t.Fatalf("mkdir scripts dir: %v", err)
	}

	logFile := filepath.Join(workDir, "panel-forward.log")
	script := `#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "${HY2_MOCK_LOG:?}"
`
	if err := os.WriteFile(filepath.Join(scriptsDir, "hy2-forward.sh"), []byte(script), 0o755); err != nil {
		t.Fatalf("write script: %v", err)
	}

	oldWd, err := os.Getwd()
	if err != nil {
		t.Fatalf("get wd: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWd) })
	if err := os.Chdir(workDir); err != nil {
		t.Fatalf("chdir workdir: %v", err)
	}

	t.Setenv("HY2_MOCK_LOG", logFile)

	svc := &SettingService{}
	if err := svc.SyncManagedPanelPortForwarding(2095, 3000, 2096, 3001); err != nil {
		t.Fatalf("sync managed panel ports failed: %v", err)
	}

	data, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	log := string(data)
	if !strings.Contains(log, "apply panel-web-port 3000 3000 tcp") {
		t.Fatalf("web port forwarding was not applied:\n%s", log)
	}
	if strings.Contains(log, "apply panel-web-port 3000 3000 udp") {
		t.Fatalf("panel web port forwarding unexpectedly included udp apply rule:\n%s", log)
	}
	if !strings.Contains(log, "apply panel-sub-port 3001 3001 tcp") {
		t.Fatalf("sub port forwarding was not applied:\n%s", log)
	}
	if strings.Contains(log, "apply panel-sub-port 3001 3001 udp") {
		t.Fatalf("panel sub port forwarding unexpectedly included udp apply rule:\n%s", log)
	}
}

func TestSyncManagedPanelPortForwardingSkipsUnchangedPorts(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("panel port forwarding is only exercised on linux")
	}
	installInactiveUFWMock(t)

	originalPorts := getSSHListenPorts()
	t.Cleanup(func() {
		_ = storeSSHListenPorts(originalPorts, nil)
	})
	if err := storeSSHListenPorts([]int{2222}, nil); err != nil {
		t.Fatalf("store ssh listen ports: %v", err)
	}

	workDir := t.TempDir()
	scriptsDir := filepath.Join(workDir, "scripts")
	if err := os.MkdirAll(scriptsDir, 0o755); err != nil {
		t.Fatalf("mkdir scripts dir: %v", err)
	}

	logFile := filepath.Join(workDir, "panel-forward-noop.log")
	script := `#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "${HY2_MOCK_LOG:?}"
`
	if err := os.WriteFile(filepath.Join(scriptsDir, "hy2-forward.sh"), []byte(script), 0o755); err != nil {
		t.Fatalf("write script: %v", err)
	}

	oldWd, err := os.Getwd()
	if err != nil {
		t.Fatalf("get wd: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWd) })
	if err := os.Chdir(workDir); err != nil {
		t.Fatalf("chdir workdir: %v", err)
	}

	t.Setenv("HY2_MOCK_LOG", logFile)

	svc := &SettingService{}
	if err := svc.SyncManagedPanelPortForwarding(2095, 2095, 2096, 2096); err != nil {
		t.Fatalf("sync unchanged managed panel ports failed: %v", err)
	}

	data, err := os.ReadFile(logFile)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read log file: %v", err)
	}
	if len(strings.TrimSpace(string(data))) > 0 {
		t.Fatalf("unchanged panel ports should not invoke forwarding script:\n%s", string(data))
	}
}

func TestSyncManagedPanelPortForwardingRemovesLegacyUDPOnChange(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("panel port forwarding is only exercised on linux")
	}
	installInactiveUFWMock(t)

	originalPorts := getSSHListenPorts()
	t.Cleanup(func() {
		_ = storeSSHListenPorts(originalPorts, nil)
	})
	if err := storeSSHListenPorts([]int{2222}, nil); err != nil {
		t.Fatalf("store ssh listen ports: %v", err)
	}

	workDir := t.TempDir()
	scriptsDir := filepath.Join(workDir, "scripts")
	if err := os.MkdirAll(scriptsDir, 0o755); err != nil {
		t.Fatalf("mkdir scripts dir: %v", err)
	}

	logFile := filepath.Join(workDir, "panel-forward-cleanup.log")
	script := `#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "${HY2_MOCK_LOG:?}"
`
	if err := os.WriteFile(filepath.Join(scriptsDir, "hy2-forward.sh"), []byte(script), 0o755); err != nil {
		t.Fatalf("write script: %v", err)
	}

	oldWd, err := os.Getwd()
	if err != nil {
		t.Fatalf("get wd: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWd) })
	if err := os.Chdir(workDir); err != nil {
		t.Fatalf("chdir workdir: %v", err)
	}

	t.Setenv("HY2_MOCK_LOG", logFile)

	svc := &SettingService{}
	if err := svc.SyncManagedPanelPortForwarding(2095, 3000, 2096, 3001); err != nil {
		t.Fatalf("sync managed panel ports failed: %v", err)
	}

	data, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	log := string(data)
	if !strings.Contains(log, "remove panel-web-port 2095 2095 tcp,udp") {
		t.Fatalf("panel web port cleanup did not include udp residue removal:\n%s", log)
	}
	if !strings.Contains(log, "remove panel-sub-port 2096 2096 tcp,udp") {
		t.Fatalf("panel sub port cleanup did not include udp residue removal:\n%s", log)
	}
}

func TestSyncManagedEndpointPortForwardingInvokesScript(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("endpoint port forwarding is only exercised on linux")
	}
	installInactiveUFWMock(t)

	originalPorts := getSSHListenPorts()
	t.Cleanup(func() {
		_ = storeSSHListenPorts(originalPorts, nil)
	})
	if err := storeSSHListenPorts([]int{2222}, nil); err != nil {
		t.Fatalf("store ssh listen ports: %v", err)
	}

	workDir := t.TempDir()
	scriptsDir := filepath.Join(workDir, "scripts")
	if err := os.MkdirAll(scriptsDir, 0o755); err != nil {
		t.Fatalf("mkdir scripts dir: %v", err)
	}

	logFile := filepath.Join(workDir, "endpoint-forward.log")
	script := `#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "${HY2_MOCK_LOG:?}"
`
	if err := os.WriteFile(filepath.Join(scriptsDir, "hy2-forward.sh"), []byte(script), 0o755); err != nil {
		t.Fatalf("write script: %v", err)
	}

	oldWd, err := os.Getwd()
	if err != nil {
		t.Fatalf("get wd: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWd) })
	if err := os.Chdir(workDir); err != nil {
		t.Fatalf("chdir workdir: %v", err)
	}

	t.Setenv("HY2_MOCK_LOG", logFile)

	oldEndpoint := &model.Endpoint{
		Type: "wireguard",
		Tag:  "endpoint-old",
		Options: json.RawMessage(`{
			"listen_port": 3000
		}`),
	}
	newEndpoint := &model.Endpoint{
		Type: "wireguard",
		Tag:  "endpoint-new",
		Options: json.RawMessage(`{
			"listen_port": 3001
		}`),
	}

	if err := syncManagedEndpointPortForwarding(oldEndpoint, newEndpoint); err != nil {
		t.Fatalf("sync managed endpoint ports failed: %v", err)
	}

	data, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	log := string(data)
	if !strings.Contains(log, "remove endpoint-old 3000 3000") {
		t.Fatalf("old endpoint port forwarding was not removed:\n%s", log)
	}
	if !strings.Contains(log, "apply endpoint-new 3001 3001") {
		t.Fatalf("new endpoint port forwarding was not applied:\n%s", log)
	}
}

func TestSyncManagedMasqueEndpointPortForwardingInvokesScript(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("endpoint port forwarding is only exercised on linux")
	}
	installInactiveUFWMock(t)

	originalPorts := getSSHListenPorts()
	t.Cleanup(func() {
		_ = storeSSHListenPorts(originalPorts, nil)
	})
	if err := storeSSHListenPorts([]int{2222}, nil); err != nil {
		t.Fatalf("store ssh listen ports: %v", err)
	}

	workDir := t.TempDir()
	scriptsDir := filepath.Join(workDir, "scripts")
	if err := os.MkdirAll(scriptsDir, 0o755); err != nil {
		t.Fatalf("mkdir scripts dir: %v", err)
	}

	logFile := filepath.Join(workDir, "masque-forward.log")
	script := `#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "${HY2_MOCK_LOG:?}"
`
	if err := os.WriteFile(filepath.Join(scriptsDir, "hy2-forward.sh"), []byte(script), 0o755); err != nil {
		t.Fatalf("write script: %v", err)
	}

	oldWd, err := os.Getwd()
	if err != nil {
		t.Fatalf("get wd: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWd) })
	if err := os.Chdir(workDir); err != nil {
		t.Fatalf("chdir workdir: %v", err)
	}

	t.Setenv("HY2_MOCK_LOG", logFile)

	oldEndpoint := &model.Endpoint{
		Type: "masque",
		Tag:  "masque-old",
		Options: json.RawMessage(`{
			"port": 443,
			"server": "tk.mile.news"
		}`),
	}
	newEndpoint := &model.Endpoint{
		Type: "masque",
		Tag:  "masque-new",
		Options: json.RawMessage(`{
			"port": 8444,
			"server": "tk.mile.news"
		}`),
	}

	if err := syncManagedEndpointPortForwarding(oldEndpoint, newEndpoint); err != nil {
		t.Fatalf("sync managed masque endpoint ports failed: %v", err)
	}

	data, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	log := string(data)
	if !strings.Contains(log, "remove masque-old 443 443 udp") {
		t.Fatalf("old masque port forwarding was not removed:\n%s", log)
	}
	if !strings.Contains(log, "apply masque-new 8444 8444 udp") {
		t.Fatalf("new masque port forwarding was not applied:\n%s", log)
	}
	if strings.Contains(log, "tcp") {
		t.Fatalf("masque port forwarding unexpectedly included tcp:\n%s", log)
	}
}

func TestSyncManagedTailscaleEndpointPortForwardingInvokesScript(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("endpoint port forwarding is only exercised on linux")
	}
	installInactiveUFWMock(t)

	originalPorts := getSSHListenPorts()
	t.Cleanup(func() {
		_ = storeSSHListenPorts(originalPorts, nil)
	})
	if err := storeSSHListenPorts([]int{2222}, nil); err != nil {
		t.Fatalf("store ssh listen ports: %v", err)
	}

	workDir := t.TempDir()
	scriptsDir := filepath.Join(workDir, "scripts")
	if err := os.MkdirAll(scriptsDir, 0o755); err != nil {
		t.Fatalf("mkdir scripts dir: %v", err)
	}

	logFile := filepath.Join(workDir, "tailscale-forward.log")
	script := `#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "${HY2_MOCK_LOG:?}"
`
	if err := os.WriteFile(filepath.Join(scriptsDir, "hy2-forward.sh"), []byte(script), 0o755); err != nil {
		t.Fatalf("write script: %v", err)
	}

	oldWd, err := os.Getwd()
	if err != nil {
		t.Fatalf("get wd: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWd) })
	if err := os.Chdir(workDir); err != nil {
		t.Fatalf("chdir workdir: %v", err)
	}

	t.Setenv("HY2_MOCK_LOG", logFile)

	oldEndpoint := &model.Endpoint{
		Type: "tailscale",
		Tag:  "tailscale-old",
		Options: json.RawMessage(`{
			"relay_server_port": 41641
		}`),
	}
	newEndpoint := &model.Endpoint{
		Type: "tailscale",
		Tag:  "tailscale-new",
		Options: json.RawMessage(`{
			"relay_server_port": 41642
		}`),
	}

	if err := syncManagedEndpointPortForwarding(oldEndpoint, newEndpoint); err != nil {
		t.Fatalf("sync managed tailscale endpoint ports failed: %v", err)
	}

	data, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	log := string(data)
	if !strings.Contains(log, "remove tailscale-old 41641 41641") {
		t.Fatalf("old tailscale port forwarding was not removed:\n%s", log)
	}
	if !strings.Contains(log, "apply tailscale-new 41642 41642") {
		t.Fatalf("new tailscale port forwarding was not applied:\n%s", log)
	}
}

func installInactiveUFWMock(t *testing.T) {
	t.Helper()
	binDir := t.TempDir()
	mock := "#!/bin/sh\nprintf 'Status: inactive\\n'\n"
	if err := os.WriteFile(filepath.Join(binDir, "ufw"), []byte(mock), 0o755); err != nil {
		t.Fatalf("write inactive UFW mock: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestRebuildAllManagedPortForwardingAppliesBeforePrune(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("managed port forwarding is only exercised on linux")
	}

	originalPorts := getSSHListenPorts()
	t.Cleanup(func() {
		_ = storeSSHListenPorts(originalPorts, nil)
	})
	if err := storeSSHListenPorts([]int{2222}, nil); err != nil {
		t.Fatalf("store ssh listen ports: %v", err)
	}

	workDir := t.TempDir()
	if err := database.InitDB(filepath.Join(workDir, "managed-ports.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}

	scriptsDir := filepath.Join(workDir, "scripts")
	if err := os.MkdirAll(scriptsDir, 0o755); err != nil {
		t.Fatalf("mkdir scripts dir: %v", err)
	}

	logFile := filepath.Join(workDir, "rebuild-all.log")
	keepFile := filepath.Join(workDir, "rebuild-all.keep")
	script := `#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "${HY2_MOCK_LOG:?}"
if [[ "${1:-}" == "prune" ]]; then
  cat "${3:?}" > "${HY2_MOCK_KEEP_LOG:?}"
fi
`
	if err := os.WriteFile(filepath.Join(scriptsDir, "hy2-forward.sh"), []byte(script), 0o755); err != nil {
		t.Fatalf("write script: %v", err)
	}

	binDir := filepath.Join(workDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin dir: %v", err)
	}
	writeExecutable(t, filepath.Join(binDir, "iptables"), "#!/bin/sh\nexit 0\n")
	writeExecutable(t, filepath.Join(binDir, "ufw"), "#!/bin/sh\nprintf 'Status: inactive\\n'\n")

	oldWd, err := os.Getwd()
	if err != nil {
		t.Fatalf("get wd: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWd) })
	if err := os.Chdir(workDir); err != nil {
		t.Fatalf("chdir workdir: %v", err)
	}

	t.Setenv("HY2_MOCK_LOG", logFile)
	t.Setenv("HY2_MOCK_KEEP_LOG", keepFile)
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

	db := database.GetDB()
	inbound := model.Inbound{
		Type: "vless",
		Tag:  "inbound-a",
		Options: json.RawMessage(`{
			"listen_port": 4100
		}`),
	}
	if err := db.Create(&inbound).Error; err != nil {
		t.Fatalf("create inbound: %v", err)
	}

	endpoint := model.Endpoint{
		Type: "wireguard",
		Tag:  "endpoint-a",
		Options: json.RawMessage(`{
			"listen_port": 4200
		}`),
	}
	if err := db.Create(&endpoint).Error; err != nil {
		t.Fatalf("create endpoint: %v", err)
	}

	settingSvc := &SettingService{}
	inboundSvc := &InboundService{}
	endpointSvc := &EndpointService{}
	if err := settingSvc.RebuildAllManagedPortForwarding(inboundSvc, endpointSvc); err != nil {
		t.Fatalf("rebuild all managed port forwarding failed: %v", err)
	}

	data, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) < 1 || lines[0] == "purge" {
		t.Fatalf("rebuild must not globally purge rules before applying, got %q", string(data))
	}

	log := string(data)
	if !strings.Contains(log, "apply panel-web-port 2095 2095 tcp") {
		t.Fatalf("panel web port forwarding was not rebuilt:\n%s", log)
	}
	if !strings.Contains(log, "apply panel-sub-port 2096 2096 tcp") {
		t.Fatalf("panel sub port forwarding was not rebuilt:\n%s", log)
	}
	if !strings.Contains(log, "apply inbound-a 4100 4100 tcp") {
		t.Fatalf("inbound port forwarding was not rebuilt:\n%s", log)
	}
	if !strings.Contains(log, "apply endpoint-a 4200 4200 udp") {
		t.Fatalf("endpoint port forwarding was not rebuilt:\n%s", log)
	}
	pruneIndex := -1
	for i, line := range lines {
		if strings.HasPrefix(line, "prune iptables ") {
			pruneIndex = i
			break
		}
	}
	if pruneIndex < 0 {
		t.Fatalf("rebuild did not prune stale rules after apply:\n%s", log)
	}
	for i, line := range lines {
		if strings.HasPrefix(line, "apply ") && i > pruneIndex {
			t.Fatalf("apply must complete before prune: %q", log)
		}
	}
	keepData, err := os.ReadFile(keepFile)
	if err != nil {
		t.Fatalf("read prune keep list: %v", err)
	}
	wantKeep := []string{
		managedForwardChainName(managedWebPortForwardTag),
		managedForwardChainName(managedSubPortForwardTag),
		managedForwardChainName("inbound-a"),
		managedForwardChainName("endpoint-a"),
	}
	if got := strings.Split(strings.TrimSpace(string(keepData)), "\n"); !reflect.DeepEqual(got, wantKeep) {
		t.Fatalf("prune keep list mismatch: got %v want %v", got, wantKeep)
	}
}
