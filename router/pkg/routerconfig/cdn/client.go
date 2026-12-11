package cdn

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/wundergraph/cosmo/router/internal/httpclient"
	"github.com/wundergraph/cosmo/router/internal/jwt"
	"github.com/wundergraph/cosmo/router/pkg/errs"
	"github.com/wundergraph/cosmo/router/pkg/routerconfig"

	"github.com/wundergraph/cosmo/router/pkg/execution_config"
	"go.uber.org/zap"
)

const (
	sigResponseHeaderName = "X-Signature-SHA256"
)

type Options struct {
	Logger                     *zap.Logger
	SignatureKey               string
	RouterCompatibilityVersion int
	// FetchRetryMaxAttempts, FetchRetryInterval and FetchRetryMaxDuration control how the
	// SplitFetcher refetches a file whose response body was truncated, using exponential
	// backoff with jitter. Zero values fall back to the defaults.
	FetchRetryMaxAttempts int
	FetchRetryInterval    time.Duration
	FetchRetryMaxDuration time.Duration
}

type Client struct {
	cdnURL              *url.URL
	authenticationToken string
	// federatedGraphID is the ID of the federated graph that was obtained
	// from the token, already url-escaped
	federatedGraphID string
	// organizationID is the ID of the organization for this graph that was obtained
	// from the token, already url-escaped
	organizationID             string
	httpClient                 *http.Client
	logger                     *zap.Logger
	hash                       hash.Hash
	routerCompatibilityVersion int
}

type getRouterConfigRequestBody struct {
	Version string `json:"version"`
}

// NewClient creates a new CDN client. URL is the URL of the CDN.
// Token is the token used to authenticate with the CDN, the same as the GRAPH_API_TOKEN
func NewClient(endpoint string, token string, opts *Options) (routerconfig.Client, error) {
	if token == "" {
		return nil, errors.New("token is required for CDN config provider")
	}

	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, fmt.Errorf("invalid CDN URL %q: %w", endpoint, err)
	}

	if opts.Logger == nil {
		opts.Logger = zap.NewNop()
	}

	claims, err := jwt.ExtractFederatedGraphTokenClaims(token)
	if err != nil {
		return nil, err
	}

	logger := opts.Logger.With(zap.String("component", "router_config_client"))

	c := &Client{
		cdnURL:                     u,
		authenticationToken:        token,
		federatedGraphID:           url.PathEscape(claims.FederatedGraphID),
		organizationID:             url.PathEscape(claims.OrganizationID),
		httpClient:                 httpclient.NewRetryableHTTPClient(logger),
		logger:                     opts.Logger,
		routerCompatibilityVersion: opts.RouterCompatibilityVersion,
	}

	if opts.SignatureKey != "" {
		c.hash = hmac.New(sha256.New, []byte(opts.SignatureKey))
	}

	return c, nil
}

// getRouterConfig requests the config of the router's compatibility version and falls back to
// lower versions while the object is missing, so a router upgraded before the producer
// publishes the new version keeps loading the version 1 config.
func (cdn *Client) getRouterConfig(ctx context.Context, version string, _ time.Time) ([]byte, error) {
	var (
		body []byte
		err  error
	)
	for v := max(cdn.routerCompatibilityVersion, 1); v >= 1; v-- {
		body, err = cdn.getRouterConfigVersion(ctx, version, v)
		if !errors.Is(err, errs.ErrRouterConfigNotFound) {
			break
		}
	}
	return body, err
}

func (cdn *Client) getRouterConfigVersion(ctx context.Context, version string, compatibilityVersion int) ([]byte, error) {
	routerConfigPath := fmt.Sprintf("/%s/%s/routerconfigs/%slatest.json",
		cdn.organizationID,
		cdn.federatedGraphID,
		routerconfig.VersionPath(compatibilityVersion),
	)
	routerConfigURL := cdn.cdnURL.ResolveReference(&url.URL{Path: routerConfigPath})

	body, err := json.Marshal(getRouterConfigRequestBody{
		Version: version,
	})
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, "POST", routerConfigURL.String(), bytes.NewBuffer(body))
	if err != nil {
		return nil, err
	}

	req.Header.Set("Content-Type", "application/json; charset=UTF-8")
	req.Header.Add("Authorization", "Bearer "+cdn.authenticationToken)
	req.Header.Set("Accept-Encoding", "gzip")

	resp, err := cdn.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = resp.Body.Close()
	}()

	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusNotFound {
			return nil, errs.ErrRouterConfigNotFound
		}
		if resp.StatusCode == http.StatusUnauthorized {
			return nil, errors.New("could not authenticate against CDN")
		}
		if resp.StatusCode == http.StatusBadRequest {
			return nil, errors.New("bad request")
		}
		if resp.StatusCode == http.StatusNotModified {
			return nil, errs.ErrConfigNotModified
		}

		return nil, fmt.Errorf("unexpected status code when loading router config, statusCode: %d", resp.StatusCode)
	}

	var reader io.Reader = resp.Body

	if resp.Header.Get("Content-Encoding") == "gzip" {
		r, err := gzip.NewReader(resp.Body)
		if err != nil {
			return nil, fmt.Errorf("could not create gzip reader: %w", err)
		}
		defer func() {
			_ = r.Close()
		}()
		reader = r
	}

	body, err = io.ReadAll(reader)
	if err != nil {
		return nil, fmt.Errorf("could not read the response body: %w", err)
	}

	if len(body) == 0 {
		return nil, errors.New("empty response body")
	}

	/**
	* If a signature key is set, we need to validate the signature of the received config
	 */

	if cdn.hash != nil {
		configSignature := resp.Header.Get(sigResponseHeaderName)
		if configSignature == "" {
			cdn.logger.Error(
				"Signature header not found in CDN response. Ensure that your Admission Controller was able to sign the config. Open the compositions page in the Studio to check the status of the last deployment",
				zap.Error(errs.ErrMissingSignatureHeader),
			)
			return nil, errs.ErrMissingSignatureHeader
		}

		// create a signature of the received config body
		if _, err := cdn.hash.Write(body); err != nil {
			return nil, fmt.Errorf("could not write config body to hmac: %w", err)
		}
		dataHmac := cdn.hash.Sum(nil)
		cdn.hash.Reset()

		// compare received signature with the one we calculated with the private signature key
		rawSignature, err := base64.StdEncoding.DecodeString(configSignature)
		if err != nil {
			return nil, fmt.Errorf("could not hex decode signature key: %w", err)
		}

		if subtle.ConstantTimeCompare(rawSignature, dataHmac) != 1 {
			cdn.logger.Error(
				"Invalid config signature, potential tampering detected. Ensure that your Admission Controller has signed the config correctly. Open the compositions page in the Studio to check the status of the last deployment",
				zap.Error(errs.ErrInvalidSignature),
			)
			return nil, errs.ErrInvalidSignature
		}

		cdn.logger.Info("Config signature validation successful",
			zap.String("federatedGraphID", cdn.federatedGraphID),
			zap.String("signature", configSignature),
		)
	}

	return body, nil
}

func (cdn *Client) RouterConfig(ctx context.Context, version string, modifiedSince time.Time) (*routerconfig.Response, error) {
	res := &routerconfig.Response{}

	body, err := cdn.getRouterConfig(ctx, version, modifiedSince)
	if err != nil && errors.Is(err, errs.ErrFileNotFound) {
		return nil, errs.ErrRouterConfigNotFound
	} else if err != nil {
		return nil, err
	}

	/*
	* Unmarshal the response body to a RouterConfig object
	 */

	res.Config, err = execution_config.UnmarshalConfig(body)
	if err != nil {
		return nil, fmt.Errorf("could not unmarshal router external router config from CDN: %w", err)
	}
	return res, nil
}
