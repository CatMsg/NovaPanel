package sub

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/CatMsg/NovaPanel/logger"
	"github.com/CatMsg/NovaPanel/service"
)

// AggregateSourceFailure identifies a configured source without exposing its URL.
// Index is one-based and counts nonempty, non-comment source lines.
type AggregateSourceFailure struct {
	Index  int    `json:"index"`
	Reason string `json:"reason"`
}

type AggregateSourceStatus struct {
	CheckedAt         time.Time                `json:"checkedAt"`
	Format            string                   `json:"format"`
	Skipped           []AggregateSourceFailure `json:"skipped"`
	SourceFingerprint string                   `json:"sourceFingerprint"`
}

type aggregateObservation struct {
	version  int64
	sequence uint64
	status   AggregateSourceStatus
}

type aggregateObservationKey struct{}

var aggregateObservations struct {
	sync.Mutex
	sequence atomic.Uint64
	latest   *aggregateObservation
}

func beginAggregateObservation(ctx context.Context, version int64, format string, sources []string) (context.Context, func()) {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "json":
		format = "json"
	case "clash":
		format = "clash"
	default:
		format = "raw"
	}
	observation := &aggregateObservation{
		version: version, sequence: aggregateObservations.sequence.Add(1),
		status: AggregateSourceStatus{Format: format, Skipped: []AggregateSourceFailure{}, SourceFingerprint: service.AggregateSourceFingerprint(sources)},
	}
	return context.WithValue(ctx, aggregateObservationKey{}, observation), func() {
		// An interrupted request cannot establish the status of all sources.
		if ctx.Err() != nil || service.CurrentDataVersion() != version {
			return
		}
		observation.status.CheckedAt = time.Now().UTC()
		aggregateObservations.Lock()
		defer aggregateObservations.Unlock()
		if service.CurrentDataVersion() != version || (aggregateObservations.latest != nil && aggregateObservations.latest.sequence > observation.sequence) {
			return
		}
		aggregateObservations.latest = observation
	}
}

func skipAggregateSource(ctx context.Context, sourceIndex int, reason string) {
	logger.Warning("aggregate: skipped upstream source ", sourceIndex+1, ": ", reason)
	if observation, ok := ctx.Value(aggregateObservationKey{}).(*aggregateObservation); ok {
		observation.status.Skipped = append(observation.status.Skipped, AggregateSourceFailure{Index: sourceIndex + 1, Reason: reason})
	}
}

// GetAggregateSourceStatus returns only observations for the current settings.
func GetAggregateSourceStatus() *AggregateSourceStatus {
	aggregateObservations.Lock()
	defer aggregateObservations.Unlock()
	observation := aggregateObservations.latest
	if observation == nil || observation.version != service.CurrentDataVersion() {
		return nil
	}
	status := observation.status
	status.Skipped = append([]AggregateSourceFailure{}, status.Skipped...)
	return &status
}
