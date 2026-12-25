package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"go.uber.org/zap"

	nodev1 "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/node/v1"
	"github.com/wundergraph/cosmo/router/pkg/cors"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
)

const (
	// DefaultPath is the path of an MCP server that does not set one.
	DefaultPath = "/mcp"

	// metadataPathPrefix is the RFC 9728 well-known prefix of the OAuth 2.0
	// Protected Resource Metadata. The path of the resource follows it.
	metadataPathPrefix = "/.well-known/oauth-protected-resource"
)

// metadataPath returns the RFC 9728 metadata path of the server on path.
func metadataPath(path string) string {
	return metadataPathPrefix + path
}

// resourceURL joins the external origin of the listener and a path on it.
func resourceURL(baseURL, path string) string {
	return strings.TrimRight(baseURL, "/") + path
}

// Host owns the MCP listener. It serves each mounted server on its own path.
// All servers share the CORS configuration of the Host.
type Host struct {
	listenAddr string
	logger     *zap.Logger
	middleware func(http.Handler) http.Handler
	servers    map[string]*GraphQLSchemaServer
	httpServer *http.Server
}

// NewHost creates a Host with no servers.
func NewHost(listenAddr string, corsCfg cors.Config, logger *zap.Logger) *Host {
	// Force specific CORS settings for MCP servers
	corsCfg.AllowOrigins = []string{"*"}
	corsCfg.AllowMethods = []string{"GET", "PUT", "POST", "DELETE", "OPTIONS"}
	corsCfg.AllowHeaders = append(corsCfg.AllowHeaders, "Content-Type", "Accept", "Authorization", "Last-Event-ID", "Mcp-Protocol-Version", "Mcp-Session-Id")
	corsCfg.ExposeHeaders = append(corsCfg.ExposeHeaders, "Mcp-Session-Id", "WWW-Authenticate")
	if corsCfg.MaxAge <= 0 {
		corsCfg.MaxAge = 24 * time.Hour
	}

	return &Host{
		listenAddr: listenAddr,
		logger:     logger,
		middleware: cors.New(corsCfg),
		servers:    make(map[string]*GraphQLSchemaServer),
	}
}

// Mount adds a server to the Host on the path of the server. Call it before Start.
func (h *Host) Mount(s *GraphQLSchemaServer) {
	h.servers[s.path] = s
}

// handler routes each request to the server on the path of the request.
func (h *Host) handler() http.Handler {
	mux := http.NewServeMux()
	for _, s := range h.servers {
		s.registerRoutes(mux, h.middleware)
	}
	return mux
}

// Start serves all mounted servers on the listener.
func (h *Host) Start() {
	h.httpServer = &http.Server{
		Addr:         h.listenAddr,
		Handler:      h.handler(),
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	h.logger.Info("MCP listener started", zap.String("listen_addr", h.listenAddr))

	go func() {
		defer h.logger.Info("MCP listener stopped")

		err := h.httpServer.ListenAndServe()
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			h.logger.Error("failed to start HTTP server", zap.Error(err))
		}
	}()
}

// Reload reloads the operations and the schema of all mounted servers. A server
// that fails keeps its last accepted tools and does not stop the other servers.
func (h *Host) Reload(schema *ast.Document, fieldConfigs []*nodev1.FieldConfiguration, schemaVersionID string) {
	for path, s := range h.servers {
		if err := s.Reload(schema, fieldConfigs, schemaVersionID); err != nil {
			h.logger.Error("Failed to reload MCP server. It keeps its last accepted tools.",
				zap.String("path", path), zap.Error(err))
		}
	}
}

// Stop stops the background work of all mounted servers and gracefully shuts
// down the listener.
func (h *Host) Stop(ctx context.Context) error {
	h.logger.Debug("shutting down MCP listener")

	for _, s := range h.servers {
		s.close()
	}

	if h.httpServer == nil {
		return nil
	}

	// net/http waits more than 5 seconds for the first request of a new connection.
	shutdownCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	if err := h.httpServer.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("failed to gracefully shutdown MCP listener: %w", err)
	}

	return nil
}
