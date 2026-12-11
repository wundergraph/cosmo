package cdn_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	nodev1 "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/node/v1"
	"github.com/wundergraph/cosmo/router/pkg/errs"
	"github.com/wundergraph/cosmo/router/pkg/routerconfig/cdn"
)

func TestClientRouterConfig_CompatibilityVersionFallback(t *testing.T) {
	basePath := "/" + testOrgID + "/" + testGraphID + "/routerconfigs/"
	body := marshalRouterConfig(t, &nodev1.RouterConfig{
		Version:              "v1",
		EngineConfig:         &nodev1.EngineConfiguration{DefaultFlushInterval: 500},
		CompatibilityVersion: "1",
	})

	tests := []struct {
		name          string
		existingPaths map[string]bool
		wantPaths     []string
		wantErr       error
	}{
		{
			name:          "requests the router version first",
			existingPaths: map[string]bool{basePath + "v2/latest.json": true, basePath + "latest.json": true},
			wantPaths:     []string{basePath + "v2/latest.json"},
		},
		{
			name:          "falls back to version 1 when the object is missing",
			existingPaths: map[string]bool{basePath + "latest.json": true},
			wantPaths:     []string{basePath + "v2/latest.json", basePath + "latest.json"},
		},
		{
			name:      "fails when no version exists",
			wantPaths: []string{basePath + "v2/latest.json", basePath + "latest.json"},
			wantErr:   errs.ErrRouterConfigNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotPaths []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPaths = append(gotPaths, r.URL.Path)
				if !tt.existingPaths[r.URL.Path] {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				_, _ = w.Write(body)
			}))
			defer srv.Close()

			c, err := cdn.NewClient(srv.URL, testToken, &cdn.Options{RouterCompatibilityVersion: 2})
			require.NoError(t, err)

			_, err = c.RouterConfig(context.Background(), "", time.Time{})
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tt.wantPaths, gotPaths)
		})
	}
}
