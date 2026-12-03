package core

import (
	"context"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/CatMsg/NovaPanel/database/model"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-tun"
	"github.com/sagernet/sing/common/bufio"
	"github.com/sagernet/sing/common/network"
)

type Counter struct {
	read  *atomic.Int64
	write *atomic.Int64
}

type StatsTracker struct {
	access    sync.Mutex
	inbounds  map[string]Counter
	outbounds map[string]Counter
	users     map[string]Counter
}

type statsSnapshotDelta struct {
	counter *atomic.Int64
	traffic int64
}

type statsSnapshotCounter struct {
	resource string
	tag      string
	counter  Counter
}

type StatsSnapshot struct {
	mu        sync.Mutex
	counters  []statsSnapshotCounter
	records   []model.Stats
	deltas    []statsSnapshotDelta
	committed bool
}

func NewStatsTracker() *StatsTracker {
	return &StatsTracker{
		inbounds:  make(map[string]Counter),
		outbounds: make(map[string]Counter),
		users:     make(map[string]Counter),
	}
}

func (c *StatsTracker) Reset() {
	c.access.Lock()
	defer c.access.Unlock()
	c.inbounds = make(map[string]Counter)
	c.outbounds = make(map[string]Counter)
	c.users = make(map[string]Counter)
}

func (c *StatsTracker) getReadCounters(inbound string, outbound string, user string) ([]*atomic.Int64, []*atomic.Int64) {
	var readCounter []*atomic.Int64
	var writeCounter []*atomic.Int64
	c.access.Lock()
	defer c.access.Unlock()

	if inbound != "" {
		readCounter = append(readCounter, c.loadOrCreateCounter(&c.inbounds, inbound).read)
		writeCounter = append(writeCounter, c.inbounds[inbound].write)
	}
	if outbound != "" {
		readCounter = append(readCounter, c.loadOrCreateCounter(&c.outbounds, outbound).read)
		writeCounter = append(writeCounter, c.outbounds[outbound].write)
	}
	if user != "" {
		readCounter = append(readCounter, c.loadOrCreateCounter(&c.users, user).read)
		writeCounter = append(writeCounter, c.users[user].write)
	}
	return readCounter, writeCounter
}

func (c *StatsTracker) loadOrCreateCounter(obj *map[string]Counter, name string) Counter {
	counter, loaded := (*obj)[name]
	if loaded {
		return counter
	}
	counter = Counter{read: &atomic.Int64{}, write: &atomic.Int64{}}
	(*obj)[name] = counter
	return counter
}

func (c *StatsTracker) RoutedConnection(ctx context.Context, conn net.Conn, metadata adapter.InboundContext, matchedRule adapter.Rule, matchOutbound adapter.Outbound) net.Conn {
	readCounter, writeCounter := c.getReadCounters(metadata.Inbound, matchOutbound.Tag(), metadata.User)
	return bufio.NewInt64CounterConn(conn, readCounter, writeCounter)
}

func (c *StatsTracker) RoutedPacketConnection(ctx context.Context, conn network.PacketConn, metadata adapter.InboundContext, matchedRule adapter.Rule, matchOutbound adapter.Outbound) network.PacketConn {
	readCounter, writeCounter := c.getReadCounters(metadata.Inbound, matchOutbound.Tag(), metadata.User)
	return bufio.NewInt64CounterPacketConn(conn, readCounter, nil, writeCounter, nil)
}

func (c *StatsTracker) RoutedFlow(context.Context, adapter.InboundContext, adapter.Rule, adapter.Outbound) tun.FlowTracker {
	return nil
}

func (c *StatsTracker) SnapshotStats() *StatsSnapshot {
	c.access.Lock()
	defer c.access.Unlock()

	snapshot := &StatsSnapshot{}
	for tag, counter := range c.inbounds {
		snapshot.add("inbound", tag, counter)
	}
	for tag, counter := range c.outbounds {
		snapshot.add("outbound", tag, counter)
	}
	for tag, counter := range c.users {
		snapshot.add("user", tag, counter)
	}
	return snapshot
}

func (s *StatsSnapshot) add(resource, tag string, counter Counter) {
	if counter.read == nil || counter.write == nil {
		return
	}
	s.counters = append(s.counters, statsSnapshotCounter{resource: resource, tag: tag, counter: counter})
}

func (s *StatsSnapshot) Records() []model.Stats {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.committed {
		return nil
	}
	s.records = s.records[:0]
	s.deltas = s.deltas[:0]
	timestamp := time.Now().Unix()
	for _, item := range s.counters {
		up := item.counter.read.Load()
		down := item.counter.write.Load()
		if up <= 0 && down <= 0 {
			continue
		}
		s.records = append(s.records,
			model.Stats{DateTime: timestamp, Resource: item.resource, Tag: item.tag, Traffic: down},
			model.Stats{DateTime: timestamp, Resource: item.resource, Tag: item.tag, Direction: true, Traffic: up},
		)
		s.deltas = append(s.deltas,
			statsSnapshotDelta{counter: item.counter.write, traffic: down},
			statsSnapshotDelta{counter: item.counter.read, traffic: up},
		)
	}
	return append([]model.Stats(nil), s.records...)
}

func (s *StatsSnapshot) Commit() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.committed {
		return
	}
	for _, delta := range s.deltas {
		if delta.traffic > 0 {
			delta.counter.Add(-delta.traffic)
		}
	}
	s.committed = true
}

func (c *StatsTracker) GetStats() *[]model.Stats {
	snapshot := c.SnapshotStats()
	stats := snapshot.Records()
	snapshot.Commit()
	return &stats
}
