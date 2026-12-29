package responsecaching

import (
	"context"
	"errors"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/caching"
)

// ErrNotConnected is returned until the backend connects. A failed lookup is a miss.
var ErrNotConnected = errors.New("response cache is not connected")

// Connection reports whether a store's backend has connected yet.
type Connection interface {
	IsConnected() bool
	Stop()
}

type connectedStore struct {
	Store
	conn Connection
}

// WhenConnected fails every call to inner with ErrNotConnected, without reaching
// its backend, until conn is connected. Closing the store stops conn.
func WhenConnected(inner Store, conn Connection) Store {
	return &connectedStore{Store: inner, conn: conn}
}

func (s *connectedStore) GetMany(ctx context.Context, keys []string) (map[string]caching.Item, error) {
	if !s.conn.IsConnected() {
		return nil, ErrNotConnected
	}
	return s.Store.GetMany(ctx, keys)
}

func (s *connectedStore) SetMany(ctx context.Context, items []caching.Item) error {
	if !s.conn.IsConnected() {
		return ErrNotConnected
	}
	return s.Store.SetMany(ctx, items)
}

func (s *connectedStore) InvalidateByTags(ctx context.Context, tags []string) (int, error) {
	if !s.conn.IsConnected() {
		return 0, ErrNotConnected
	}
	return s.Store.InvalidateByTags(ctx, tags)
}

func (s *connectedStore) Close() error {
	err := s.Store.Close()
	s.conn.Stop()
	return err
}
