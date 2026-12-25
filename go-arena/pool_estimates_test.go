package arena

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPoolLimitsItsSizeEstimatesAndKeepsThoseOfFrequentOperations(t *testing.T) {
	p := NewArenaPool()
	largest := 0
	for id := uint64(1); id <= 4*maxSizeEstimates; id++ {
		frequent := p.Acquire(0)
		frequent.Arena.Alloc(4096, 1)
		p.Release(frequent)
		once := p.Acquire(id)
		once.Arena.Alloc(1024, 1)
		p.ReleaseMany([]*PoolItem{once})
		largest = max(largest, len(p.sizes))
	}
	require.Equal(t, maxSizeEstimates, largest)
	require.Equal(t, 4096, p.getArenaSize(0))
	require.Equal(t, 128<<10, p.getArenaSize(1)) // The default.
}
