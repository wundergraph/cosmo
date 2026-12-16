package metric

import (
	"sync"
	"sync/atomic"

	"github.com/wundergraph/cosmo/router/pkg/otel"
	otelmetric "go.opentelemetry.io/otel/metric"
)

// ConnectionPoolStats tracks active connections per subgraph host. One instance
// is shared by every subgraph transport of a router, so all state is guarded.
type ConnectionPoolStats struct {
	mu           sync.RWMutex
	connsPerHost map[SubgraphHostKey]*atomic.Int64
	active       []activeConnection
}

type activeConnection struct {
	count  *atomic.Int64
	labels otelmetric.ObserveOption
}

type SubgraphHostKey struct {
	Subgraph string
	Host     string
}

func NewConnectionPoolStats() *ConnectionPoolStats {
	return &ConnectionPoolStats{
		connsPerHost: make(map[SubgraphHostKey]*atomic.Int64),
	}
}

func (t *ConnectionPoolStats) GetCounter(key SubgraphHostKey) *atomic.Int64 {
	// Try a read lock first
	t.mu.RLock()
	counter, ok := t.connsPerHost[key]
	t.mu.RUnlock()
	if ok {
		return counter
	}

	// Create new counter, if this is the first host call
	t.mu.Lock()
	defer t.mu.Unlock()
	// Double-check because another goroutine may have still created the key
	if counter, ok = t.connsPerHost[key]; ok {
		return counter
	}
	attrs := otel.GetServerAttributes(key.Host)
	if key.Subgraph != "" {
		attrs = append(attrs, otel.WgSubgraphName.String(key.Subgraph))
	}
	counter = new(atomic.Int64)
	t.connsPerHost[key] = counter
	t.active = append(t.active, activeConnection{counter, otelmetric.WithAttributes(attrs...)})
	return counter
}

// Entries are append-only and their counters are atomic. A collection can
// iterate this prefix without holding the dialer's lock or copying the map.
func (t *ConnectionPoolStats) activeConnections() []activeConnection {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.active[:len(t.active):len(t.active)]
}
