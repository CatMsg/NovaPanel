package sub

import (
	"context"
	"testing"

	"github.com/CatMsg/NovaPanel/service"
)

func TestAggregateObservationIgnoresStaleAndCanceledRequests(t *testing.T) {
	version := service.CurrentDataVersion()
	older, finishOlder := beginAggregateObservation(context.Background(), version, "json", nil)
	newer, finishNewer := beginAggregateObservation(context.Background(), version, "clash", nil)
	skipAggregateSource(older, 0, "invalid")
	skipAggregateSource(newer, 1, "unavailable")
	finishNewer()
	finishOlder()
	status := GetAggregateSourceStatus()
	if status == nil || status.Format != "clash" || len(status.Skipped) != 1 || status.Skipped[0].Index != 2 {
		t.Fatalf("older request overwrote newer observation: %+v", status)
	}
	status.Skipped[0].Index = 99
	if got := GetAggregateSourceStatus(); got.Skipped[0].Index != 2 {
		t.Fatalf("caller modified stored observation: %+v", got)
	}

	parent, cancel := context.WithCancel(context.Background())
	canceled, finishCanceled := beginAggregateObservation(parent, version, "json", nil)
	skipAggregateSource(canceled, 2, "empty")
	cancel()
	finishCanceled()
	stale, finishStale := beginAggregateObservation(context.Background(), version-1, "json", nil)
	skipAggregateSource(stale, 3, "invalid")
	finishStale()
	if got := GetAggregateSourceStatus(); got == nil || got.Format != "clash" || got.Skipped[0].Index != 2 {
		t.Fatalf("canceled or stale request overwrote observation: %+v", got)
	}
}
