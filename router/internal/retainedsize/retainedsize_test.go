package retainedsize

import (
	"bytes"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
)

// node takes 48 bytes: 16 for the string, 24 for the slice and 8 for the pointer.
type node struct {
	name   string
	values []int64
	next   *node
}

var followedPackages = []string{"github.com/wundergraph/"}

// lockedClient stands for a running component, like a network client, that changes its
// fields under a lock.
type lockedClient struct {
	lock        sync.Mutex
	connections map[int64]int64
}

func TestEstimate(t *testing.T) {
	t.Run("A pointer to a struct with a string and a slice counts the struct, the string bytes and the slice capacity", func(t *testing.T) {
		value := &node{name: strings.Repeat("a", 10), values: make([]int64, 2, 5)}

		assert.Equal(t, uint64(48+10+5*8), NewEstimator(followedPackages).Estimate(value))
	})

	t.Run("A struct reachable through two pointers is counted once", func(t *testing.T) {
		child := &node{}
		value := &struct{ left, right *node }{left: child, right: child}

		assert.Equal(t, uint64(16+48), NewEstimator(followedPackages).Estimate(value))
	})

	t.Run("A struct passed twice to the same estimate is counted once", func(t *testing.T) {
		value := &node{}

		assert.Equal(t, uint64(48), NewEstimator(followedPackages).Estimate(value, value))
	})

	t.Run("Two structs that point to each other are each counted once", func(t *testing.T) {
		first, second := &node{}, &node{}
		first.next, second.next = second, first

		assert.Equal(t, uint64(48+48), NewEstimator(followedPackages).Estimate(first))
	})

	t.Run("A slice of a byte buffer that is also reachable adds no bytes", func(t *testing.T) {
		buffer := make([]byte, 100)
		value := &struct{ buffer, part []byte }{buffer: buffer, part: buffer[10:20]}

		assert.Equal(t, uint64(48+100), NewEstimator(followedPackages).Estimate(value))
	})

	t.Run("A struct that a shared value points to is left out", func(t *testing.T) {
		shared := &node{name: strings.Repeat("a", 10)}
		value := &node{next: shared}

		assert.Equal(t, uint64(48), NewEstimator(followedPackages, shared).Estimate(value))
	})

	t.Run("A string cut from a shared string is left out", func(t *testing.T) {
		shared := &node{name: strings.Repeat("a", 10)}
		value := &node{name: shared.name[2:5]}

		assert.Equal(t, uint64(48), NewEstimator(followedPackages, shared).Estimate(value))
	})

	t.Run("A pointer to a struct of a package that is not followed counts only the pointer", func(t *testing.T) {
		value := &struct {
			buffer *bytes.Buffer
			values []int64
		}{buffer: bytes.NewBuffer(make([]byte, 1024)), values: make([]int64, 3)}

		assert.Equal(t, uint64(8+24+3*8), NewEstimator(followedPackages).Estimate(value))
	})

	t.Run("A struct stored in an interface counts its own size", func(t *testing.T) {
		value := &struct{ boxed any }{boxed: struct{ a, b int64 }{}}

		assert.Equal(t, uint64(16+16), NewEstimator(followedPackages).Estimate(value))
	})

	t.Run("A pointer stored in an interface counts the struct it points to", func(t *testing.T) {
		value := &struct{ boxed any }{boxed: &node{}}

		assert.Equal(t, uint64(16+48), NewEstimator(followedPackages).Estimate(value))
	})

	t.Run("A map with one entry counts its header and one group of eight slots", func(t *testing.T) {
		value := &struct{ entries map[int64]int64 }{entries: map[int64]int64{1: 1}}

		// Each slot holds an 8 byte key, an 8 byte value and 1 control byte.
		assert.Equal(t, uint64(8+48+8*(8+8+1)), NewEstimator(followedPackages).Estimate(value))
	})

	t.Run("A map counts the strings its values point to", func(t *testing.T) {
		value := &struct{ entries map[int64]string }{entries: map[int64]string{1: strings.Repeat("a", 10)}}

		assert.Equal(t, uint64(8+48+8*(8+16+1)+10), NewEstimator(followedPackages).Estimate(value))
	})

	t.Run("A pointer to a struct with a mutex counts only the pointer", func(t *testing.T) {
		value := &struct{ client *lockedClient }{client: &lockedClient{connections: map[int64]int64{1: 1}}}

		assert.Equal(t, uint64(8), NewEstimator(followedPackages).Estimate(value))
	})

	t.Run("A pointer to a struct with a pointer to a mutex counts only the pointer", func(t *testing.T) {
		type sharedLockClient struct {
			lock        *sync.Mutex
			connections map[int64]int64
		}
		value := &struct{ client *sharedLockClient }{client: &sharedLockClient{lock: &sync.Mutex{}, connections: map[int64]int64{1: 1}}}

		assert.Equal(t, uint64(8), NewEstimator(followedPackages).Estimate(value))
	})

	t.Run("A pointer to a struct with a channel counts only the pointer", func(t *testing.T) {
		value := &struct{ worker *struct{ done chan struct{} } }{worker: &struct{ done chan struct{} }{done: make(chan struct{})}}

		assert.Equal(t, uint64(8), NewEstimator(followedPackages).Estimate(value))
	})

	t.Run("A struct with a mutex can replace its map under the lock while a shared value that points to it is walked", func(t *testing.T) {
		// The race detector fails this test when the estimator reads the map.
		client := &lockedClient{connections: map[int64]int64{}}
		shared := &struct{ client *lockedClient }{client: client}

		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			for range 1000 {
				client.lock.Lock()
				client.connections = map[int64]int64{}
				client.lock.Unlock()
			}
		}()
		for range 1000 {
			NewEstimator(followedPackages, shared).Estimate(shared)
		}
		<-stopped
	})

	t.Run("A nil pointer counts nothing", func(t *testing.T) {
		var value *node

		assert.Zero(t, NewEstimator(followedPackages).Estimate(value))
	})
}
