package core

import (
	"testing"

	"github.com/CatMsg/NovaPanel/database/model"
)

func TestStatsSnapshotRetainsCountersUntilCommit(t *testing.T) {
	tracker := NewStatsTracker()
	read, write := tracker.getReadCounters("inbound-test", "outbound-test", "user-test")
	for index := range read {
		read[index].Add(int64((index + 1) * 100))
		write[index].Add(int64((index + 1) * 1000))
	}

	snapshot := tracker.SnapshotStats()
	if got := snapshot.Records(); len(got) != 6 {
		t.Fatalf("snapshot records = %d, want 6", len(got))
	}
	if got := tracker.SnapshotStats().Records(); len(got) != 6 {
		t.Fatalf("uncommitted snapshot records = %d, want retained 6", len(got))
	}

	// Bytes arriving during the database transaction must remain after commit.
	read[0].Add(17)
	write[0].Add(23)
	snapshot.Commit()
	snapshot.Commit()

	remaining := statsByKey(tracker.SnapshotStats().Records())
	if remaining["inbound/inbound-test/up"] != 17 || remaining["inbound/inbound-test/down"] != 23 {
		t.Fatalf("post-commit counters = %#v, want only concurrent increments", remaining)
	}
	if _, exists := remaining["outbound/outbound-test/up"]; exists {
		t.Fatalf("committed outbound counter was not cleared: %#v", remaining)
	}
}

func TestStatsSnapshotCommitAfterTrackerResetIsSafe(t *testing.T) {
	tracker := NewStatsTracker()
	read, _ := tracker.getReadCounters("inbound-test", "", "")
	read[0].Add(1)
	snapshot := tracker.SnapshotStats()
	tracker.Reset()
	snapshot.Commit()
	if got := tracker.SnapshotStats().Records(); len(got) != 0 {
		t.Fatalf("reset tracker contains unexpected records: %#v", got)
	}
}

func TestStatsSnapshotRefreshesFinalCountersAfterTrackerReset(t *testing.T) {
	tracker := NewStatsTracker()
	read, write := tracker.getReadCounters("inbound-test", "", "")
	read[0].Add(100)
	write[0].Add(1000)
	snapshot := tracker.SnapshotStats()
	if records := snapshot.Records(); len(records) != 2 {
		t.Fatalf("initial snapshot records = %d, want 2", len(records))
	}

	// The pending database write can fail while traffic continues. Core.Close
	// then resets the tracker maps, but the snapshot must still retain counters.
	read[0].Add(17)
	write[0].Add(23)
	tracker.Reset()
	refreshed := statsByKey(snapshot.Records())
	if refreshed["inbound/inbound-test/up"] != 117 || refreshed["inbound/inbound-test/down"] != 1023 {
		t.Fatalf("refreshed counters after reset = %#v, want up=117 down=1023", refreshed)
	}

	snapshot.Commit()
	if records := snapshot.Records(); len(records) != 0 {
		t.Fatalf("committed snapshot still reports traffic: %#v", records)
	}
}

func statsByKey(records []model.Stats) map[string]int64 {
	result := make(map[string]int64, len(records))
	for _, record := range records {
		direction := "down"
		if record.Direction {
			direction = "up"
		}
		result[record.Resource+"/"+record.Tag+"/"+direction] = record.Traffic
	}
	return result
}
