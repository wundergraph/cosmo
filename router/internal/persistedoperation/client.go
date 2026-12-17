package persistedoperation

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/wundergraph/cosmo/router/internal/operationmanifest"
	"github.com/wundergraph/cosmo/router/internal/persistedoperation/apq"
	"github.com/wundergraph/cosmo/router/internal/persistedoperation/operationstorage"
	"go.uber.org/zap"
)

type PersistedOperation struct {
	Version int    `json:"version"`
	Body    string `json:"body"`
}

type PersistentOperationNotFoundError struct {
	ClientName string
	Sha256Hash string
}

func (e PersistentOperationNotFoundError) Error() string {
	return fmt.Sprintf("operation '%s' for client '%s' not found", e.Sha256Hash, e.ClientName)
}

// OperationIDMismatchError is returned for a stored operation whose ID looks like a
// SHA256 hash but is not the SHA256 of its body.
type OperationIDMismatchError struct {
	Sha256Hash string
}

func (e *OperationIDMismatchError) Error() string {
	return fmt.Sprintf("persisted operation '%s' is invalid: an ID that looks like a SHA256 hash must be the SHA256 of its body", e.Sha256Hash)
}

type StorageClient interface {
	PersistedOperation(ctx context.Context, clientName string, sha256Hash string) ([]byte, error)
	Close()
}

type Options struct {
	// CacheSize indicates the in-memory cache size, in bytes. If 0, no in-memory
	// cache is used.
	CacheSize uint64
	Logger    *zap.Logger

	ProviderClient StorageClient
	APQStore       apq.Store
	PQLStore       *operationmanifest.Store

	// AllowMismatchedSHA256IDs serves stored operations whose ID looks like a
	// SHA256 hash but isn't the SHA256 of their body, instead of returning an
	// OperationIDMismatchError.
	AllowMismatchedSHA256IDs bool
}

type Client struct {
	cacheOnce sync.Once
	cacheSize int64
	cache     *operationstorage.OperationsCache
	cacheErr  error

	providerClient StorageClient
	apqStore       apq.Store
	pqlStore       *operationmanifest.Store

	allowMismatchedSHA256IDs bool
}

func NewClient(opts *Options) (*Client, error) {
	cacheSize := int64(opts.CacheSize)

	if err := operationstorage.ValidateCacheSize(cacheSize); err != nil {
		return nil, errors.Join(err, fmt.Errorf("initializing CDN cache"))
	}

	return &Client{
		providerClient: opts.ProviderClient,
		cacheSize:      cacheSize,
		apqStore:       opts.APQStore,
		pqlStore:       opts.PQLStore,

		allowMismatchedSHA256IDs: opts.AllowMismatchedSHA256IDs,
	}, nil
}

func (c *Client) PersistedOperation(ctx context.Context, clientName string, sha256Hash string) ([]byte, bool, error) {
	return c.PersistedOperationWithManifest(ctx, clientName, sha256Hash, c.ManifestSnapshot())
}

// ManifestSnapshot captures the manifest used for cache identity and body lookup.
func (c *Client) ManifestSnapshot() *operationmanifest.Manifest {
	if c == nil || c.pqlStore == nil {
		return nil
	}
	return c.pqlStore.Snapshot()
}

func (c *Client) initCache() {
	if c.cacheSize <= 0 {
		return
	}

	c.cache, c.cacheErr = operationstorage.NewOperationsCache(c.cacheSize)
	if c.cacheErr != nil {
		// ValidateCacheSize rules out all current failures. Remember any
		// initialization error for subsequent provider lookups.
		c.cacheErr = errors.Join(c.cacheErr, fmt.Errorf("initializing CDN cache"))
	}
}

// PersistedOperationWithManifest resolves against the captured manifest, even if it has since reloaded.
// A nil snapshot uses the storage provider, as before the initial manifest load.
func (c *Client) PersistedOperationWithManifest(
	ctx context.Context, clientName, sha256Hash string, manifest *operationmanifest.Manifest,
) ([]byte, bool, error) {
	if c.APQEnabled() {
		resp, apqErr := c.apqStore.Get(ctx, sha256Hash)
		if len(resp) > 0 || apqErr != nil {
			return resp, true, apqErr
		}
	}

	// A loaded manifest takes precedence over cached storage-provider responses.
	if manifest != nil {
		if body, found := manifest.Operations[sha256Hash]; found {
			if !c.allowMismatchedSHA256IDs && !OperationIDMatchesBody(sha256Hash, body) {
				return nil, false, &OperationIDMismatchError{Sha256Hash: sha256Hash}
			}
			return []byte(body), false, nil
		}
		// Manifest is authoritative — operation not found
		if c.APQEnabled() {
			return nil, true, nil
		}
		return nil, false, &PersistentOperationNotFoundError{
			ClientName: clientName, Sha256Hash: sha256Hash,
		}
	}

	if c.providerClient == nil {
		// This can happen if we are using APQ client without any persisted operation client,
		// or if the PQL manifest is enabled but hasn't loaded yet (e.g. initial fetch failed).
		return nil, c.APQEnabled(), nil
	}

	c.cacheOnce.Do(c.initCache)
	if c.cacheErr != nil {
		return nil, false, c.cacheErr
	}
	if c.cache != nil {
		if data := c.cache.Get(clientName, sha256Hash); data != nil {
			return data, false, nil
		}
	}

	var poNotFound *PersistentOperationNotFoundError

	content, err := c.providerClient.PersistedOperation(ctx, clientName, sha256Hash)
	if err == nil && !c.allowMismatchedSHA256IDs && !OperationIDMatchesBody(sha256Hash, string(content)) {
		return nil, false, &OperationIDMismatchError{Sha256Hash: sha256Hash}
	}
	if errors.As(err, &poNotFound) && c.APQEnabled() {
		// This could well be the first time a client is requesting an APQ operation and the query is attached to the request. Return without error here, and we'll verify the operation later.
		return content, true, nil
	}
	if err != nil {
		return nil, false, err
	}

	if c.cache != nil {
		c.cache.Set(clientName, sha256Hash, content, 0)
	}

	return content, false, nil
}

func (c *Client) SaveOperation(ctx context.Context, sha256Hash, operationBody string) error {
	if c.APQEnabled() {
		// For in-memory APQ, skip saving operations the manifest already has —
		// the manifest is the authoritative source and avoids redundant cache entries.
		// For distributed APQ (Redis), always save so all router instances can resolve the operation.
		if !c.apqStore.IsDistributed() && c.ManifestEnabled() {
			if _, found := c.pqlStore.LookupByHash(sha256Hash); found {
				return nil
			}
		}
		return c.apqStore.Set(ctx, sha256Hash, []byte(operationBody))
	}

	return nil
}

func (c *Client) RenewOperation(ctx context.Context, sha256Hash string) error {
	if !c.APQEnabled() {
		return nil
	}

	return c.apqStore.Renew(ctx, sha256Hash)
}

func (c *Client) APQEnabled() bool {
	return c.apqStore != nil
}

// ManifestEnabled returns whether a PQL manifest is configured and loaded.
func (c *Client) ManifestEnabled() bool {
	return c.pqlStore != nil && c.pqlStore.IsLoaded()
}

// PQLStore returns the PQL manifest store, or nil if no manifest is configured.
func (c *Client) PQLStore() *operationmanifest.Store {
	return c.pqlStore
}

// AllowsMismatchedSHA256IDs reports whether the client serves operations whose
// ID looks like a SHA256 hash but isn't the SHA256 of their body.
func (c *Client) AllowsMismatchedSHA256IDs() bool {
	return c.allowMismatchedSHA256IDs
}

func (c *Client) Close() error {
	if c.providerClient != nil {
		c.providerClient.Close()
	}

	// Wait for an in-flight initialization or prevent a later lookup from starting one.
	c.cacheOnce.Do(func() {})
	if c.cache != nil {
		c.cache.Close()
	}

	if c.APQEnabled() {
		if err := c.apqStore.Close(); err != nil {
			return err
		}
	}

	return nil
}
