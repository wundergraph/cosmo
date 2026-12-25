package arena

import (
	"runtime"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewArenaPool(t *testing.T) {
	pool := NewArenaPool()

	require.NotNil(t, pool, "NewArenaPool returned nil")
	assert.Len(t, pool.pool, 0, "expected empty pool")
}

func TestArenaPool_Acquire_EmptyPool(t *testing.T) {
	pool := NewArenaPool()

	item := pool.Acquire(1)

	require.NotNil(t, item, "Acquire returned nil")
	assert.NotNil(t, item.Arena, "Arena is nil")

	// Verify we can use the arena
	buf := NewArenaBuffer(item.Arena)
	_, err := buf.WriteString("test")
	assert.NoError(t, err)

	assert.Len(t, pool.pool, 0, "pool should still be empty")
}

func TestArenaPool_ReleaseAndAcquire(t *testing.T) {
	pool := NewArenaPool()

	// Acquire first arena
	item1 := pool.Acquire(1)

	// Use the arena
	buf := NewArenaBuffer(item1.Arena)
	_, err := buf.WriteString("test data")
	assert.NoError(t, err)

	// Release it
	pool.Release(item1)

	// Pool should have one item
	assert.Len(t, pool.pool, 1, "expected pool to have 1 item")

	// Acquire from pool
	item2 := pool.Acquire(1)

	require.NotNil(t, item2, "Acquire returned nil")

	// Pool should be empty again
	assert.Len(t, pool.pool, 0, "expected empty pool after acquire")

	// The acquired arena should be reset and usable
	buf2 := NewArenaBuffer(item2.Arena)
	_, err = buf2.WriteString("new data")
	assert.NoError(t, err)

	assert.Equal(t, "new data", buf2.String())
}

func TestArenaPool_Acquire_ProvesBugFix(t *testing.T) {
	// This test specifically proves the bug fix works
	// Creates multiple items, clears some references, then acquires
	// to ensure all items are checked without skipping
	pool := NewArenaPool()

	numItems := 10
	items := make([]*PoolItem, numItems)

	// Acquire all items
	for i := 0; i < numItems; i++ {
		items[i] = pool.Acquire(1)
		buf := NewArenaBuffer(items[i].Arena)
		_, err := buf.WriteString("item data")
		assert.NoError(t, err)
	}

	// Release all while keeping strong references
	for i := 0; i < numItems; i++ {
		pool.Release(items[i])
	}

	// Pool should have all items
	assert.Len(t, pool.pool, numItems, "expected items in pool")

	// Clear every other item to simulate partial GC
	for i := 0; i < numItems; i += 2 {
		items[i] = nil
	}

	// Force GC
	runtime.GC()
	runtime.GC()

	// Acquire items - should process ALL items without skipping
	processed := 0
	acquired := 0

	for len(pool.pool) > 0 && processed < numItems*2 {
		poolSizeBefore := len(pool.pool)
		item := pool.Acquire(1)
		poolSizeAfter := len(pool.pool)
		processed++

		assert.Less(t, poolSizeAfter, poolSizeBefore, "Pool size did not decrease - item not removed properly!")

		if item != nil {
			acquired++
		}
	}

	// Pool should be empty
	assert.Len(t, pool.pool, 0, "expected empty pool")
}

func TestArenaPool_MultipleItemsInPool(t *testing.T) {
	pool := NewArenaPool()

	// Acquire multiple distinct items
	numItems := 3
	items := make([]*PoolItem, numItems)

	for i := 0; i < numItems; i++ {
		items[i] = pool.Acquire(1)
		buf := NewArenaBuffer(items[i].Arena)
		_, err := buf.WriteString("data")
		assert.NoError(t, err)
	}

	// Release all while keeping references
	for i := 0; i < numItems; i++ {
		pool.Release(items[i])
	}

	// Should have all items in pool
	assert.Len(t, pool.pool, numItems, "expected items in pool")

	// Acquire all back
	acquired := 0
	for len(pool.pool) > 0 {
		item := pool.Acquire(1)
		if item != nil {
			acquired++
		}
	}

	assert.Equal(t, numItems, acquired, "expected to acquire all items")
}

type countingHeld struct{ released int }

func (h *countingHeld) Release() { h.released++ }

func TestArenaReturnsItsLargeBlocks(t *testing.T) {
	pool := NewArenaPool()
	held := &countingHeld{}
	item := pool.Acquire(1)
	a := item.Arena.(*monotonicArena)
	require.Equal(t, firstBlockSize, a.Cap())

	for range 100 {
		b := unsafe.Slice((*byte)(a.Alloc(50_000, 1)), 50_000)
		require.Equal(t, make([]byte, 50_000), b, "blocks of other requests are clear")
		for i := range b {
			b[i] = 1
		}
	}
	a.Hold(held)
	pool.Release(item)
	require.Equal(t, 1, held.released)
	require.Equal(t, firstBlockSize, a.Cap())
	require.Zero(t, a.Len())
	require.Same(t, item, pool.Acquire(1))
	for range 100 {
		b := unsafe.Slice((*byte)(a.Alloc(50_000, 1)), 50_000)
		require.Equal(t, make([]byte, 50_000), b, "reused blocks are clear")
	}
}

func TestPooledArenaGrowsWithItsSize(t *testing.T) {
	a := NewArenaPool().Acquire(1).Arena.(*monotonicArena)
	for a.Len() < 20<<20 {
		a.Alloc(1000, 1)
	}
	a.Alloc(5<<20, 1)
	var blocks []int
	for _, b := range a.buffers {
		blocks = append(blocks, int(b.size)>>10)
	}
	require.Equal(t, []int{31, 64, 64, 64, 64, 128, 128, 256, 256, 512, 512, 1024, 1024, 2048, 2048, 4096, 4096, 4096, 5120}, blocks)
}

type heldFunc func()

func (f heldFunc) Release() { f() }

func TestHeldMemoryIsReleasedBeforeBlocksAreShared(t *testing.T) {
	pool := NewArenaPool()
	items := []*PoolItem{pool.Acquire(1), pool.Acquire(1)}
	blocks := make([]unsafe.Pointer, 2)
	for i, item := range items {
		blocks[i] = item.Arena.Alloc(50_000, 1)
	}
	calls := 0
	for _, item := range items {
		item.Arena.(*monotonicArena).Hold(heldFunc(func() {
			calls++
			for range 4 {
				require.NotContains(t, blocks, pool.Acquire(1).Arena.Alloc(50_000, 1))
			}
		}))
	}
	pool.ReleaseMany(items)
	require.Equal(t, 2, calls)
}

func TestHeldMemoryOfOneArenaMayUseTheOthers(t *testing.T) {
	pool := NewArenaPool()
	foreign := &PoolItem{Arena: NewConcurrentArena(NewMonotonicArena())}
	first, last := pool.Acquire(1), pool.Acquire(1)
	number := Allocate[int](foreign.Arena)
	*number = 42
	block := first.Arena.Alloc(50_000, 1)
	calls := 0
	last.Arena.(*monotonicArena).Hold(heldFunc(func() {
		calls++
		require.Equal(t, 42, *number)
		first.Arena.(*monotonicArena).Hold(heldFunc(func() {
			calls++
			for range 4 {
				require.NotEqual(t, block, pool.Acquire(1).Arena.Alloc(50_000, 1))
			}
		}))
	}))
	pool.ReleaseMany([]*PoolItem{foreign, first, last})
	require.Equal(t, 2, calls)
}

func TestPoolKeepsBlocksOfForeignArenasToItself(t *testing.T) {
	pool := NewArenaPool()
	for name, a := range map[string]Arena{
		"other block size": NewMonotonicArena(WithMinBufferSize(40_000), WithInitialBufferCount(2)),
		"no blocks":        NewMonotonicArena(WithInitialBufferCount(0)),
		"concurrent":       NewConcurrentArena(NewMonotonicArena()),
	} {
		t.Run(name, func(t *testing.T) {
			a.Alloc(30_000, 1)
			a.Alloc(30_000, 1)
			size := a.Cap()
			item := &PoolItem{Arena: a}
			pool.Release(item)
			require.Equal(t, size, a.Cap())
			require.Zero(t, a.Len())
			require.Same(t, item, pool.Acquire(1))
			for range 4 {
				require.NotNil(t, NewArenaPool().Acquire(1).Arena.Alloc(50_000, 1))
			}
		})
	}
}
