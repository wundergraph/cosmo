package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"time"

	otelmetric "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/wundergraph/cosmo/router/internal/admission"
	rErrors "github.com/wundergraph/cosmo/router/internal/errors"
	"github.com/wundergraph/cosmo/router/pkg/config"
	rmetric "github.com/wundergraph/cosmo/router/pkg/metric"
	rotel "github.com/wundergraph/cosmo/router/pkg/otel"
	"github.com/wundergraph/cosmo/router/pkg/pubsub/datasource"
	"github.com/wundergraph/cosmo/router/pkg/statistics"
	rtrace "github.com/wundergraph/cosmo/router/pkg/trace"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/caching"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/graphql_datasource/subscriptionclient/transport"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/graphqlerrors"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

var (
	errCouldNotResolveResponse  = errors.New("could not resolve response")
	errInternalServer           = errors.New("internal server error")
	errCouldNotFlushResponse    = errors.New("could not flush response")
	errOperationPlanUnsupported = errors.New("unsupported operation plan")
)

const (
	ExecutionPlanCacheHeader          = "X-WG-Execution-Plan-Cache"
	PersistedOperationCacheHeader     = "X-WG-Persisted-Operation-Cache"
	NormalizationCacheHeader          = "X-WG-Normalization-Cache"
	VariablesNormalizationCacheHeader = "X-WG-Variables-Normalization-Cache"
	VariablesRemappingCacheHeader     = "X-WG-Variables-Remapping-Cache"
	CostEstimatedHeader               = "X-WG-Cost-Estimated"
	CostActualHeader                  = "X-WG-Cost-Actual"
)

type ReportError interface {
	error
	Report() *operationreport.Report
}

type reportError struct {
	report *operationreport.Report
}

func (e *reportError) Error() string {
	if len(e.report.InternalErrors) > 0 {
		return errors.Join(e.report.InternalErrors...).Error()
	}
	messages := make([]string, len(e.report.ExternalErrors))
	for i, e := range e.report.ExternalErrors {
		messages[i] = e.Message
	}
	return strings.Join(messages, ", ")
}

func (e *reportError) Report() *operationreport.Report {
	return e.report
}

type HandlerOptions struct {
	Executor       *Executor
	Log            *zap.Logger
	EngineStats    statistics.EngineStatistics
	MetricStore    rmetric.Store
	TracerProvider trace.TracerProvider
	Authorizer     *CosmoAuthorizer
	RateLimiter    *CosmoRateLimiter

	RateLimitConfig          *config.RateLimitConfiguration
	SubgraphErrorPropagation config.SubgraphErrorPropagationConfiguration
	EngineLoaderHooks        resolve.LoaderHooks
	// SubscriptionOnEndHandlers are called once for each subscription that ends.
	SubscriptionOnEndHandlers []func(ctx SubscriptionOnEndHandlerContext)

	EnableCacheResponseHeaders      bool
	EnableResponseHeaderPropagation bool
	EnableCostResponseHeaders       bool

	ApolloSubscriptionMultipartPrintBoundary bool
	SSEServerWriteTimeout                    time.Duration
	HeaderPropagation                        *HeaderPropagation

	ResponseCache             caching.Cache
	ResponseCacheMetrics      rmetric.ResponseCacheMetricStore
	ResponseCacheInvalidation config.ResponseCacheInvalidationConfig
	ResponseCacheTagHeader    config.ResponseCacheTagHeaderConfig
	ResponseCacheSettings     *ResponseCacheSettings
}

func NewGraphQLHandler(opts HandlerOptions) *GraphQLHandler {
	tracer := opts.TracerProvider.Tracer(
		"wundergraph/cosmo/router/graphql_handler",
		trace.WithInstrumentationVersion("0.0.1"))
	graphQLHandler := &GraphQLHandler{
		log:                                      opts.Log,
		executor:                                 opts.Executor,
		enableCacheResponseHeaders:               opts.EnableCacheResponseHeaders,
		enableResponseHeaderPropagation:          opts.EnableResponseHeaderPropagation,
		enableCostResponseHeaders:                opts.EnableCostResponseHeaders,
		engineStats:                              opts.EngineStats,
		metricStore:                              opts.MetricStore,
		tracer:                                   tracer,
		authorizer:                               opts.Authorizer,
		rateLimiter:                              opts.RateLimiter,
		rateLimitConfig:                          opts.RateLimitConfig,
		subgraphErrorPropagation:                 opts.SubgraphErrorPropagation,
		engineLoaderHooks:                        opts.EngineLoaderHooks,
		subscriptionOnEndHandlers:                opts.SubscriptionOnEndHandlers,
		apolloSubscriptionMultipartPrintBoundary: opts.ApolloSubscriptionMultipartPrintBoundary,
		sseServerWriteTimeout:                    opts.SSEServerWriteTimeout,
		headerPropagation:                        opts.HeaderPropagation,
		responseCacheStore:                       opts.ResponseCache,
		responseCacheInvalidation:                opts.ResponseCacheInvalidation,
		responseCacheTagHeader:                   newCacheTagHeader(opts.ResponseCacheTagHeader, opts.ResponseCacheMetrics),
		responseCacheSettings:                    opts.ResponseCacheSettings,
		responseCacheErrorHandler:                newResponseCacheErrorHandler(opts.Log, opts.ResponseCacheMetrics),
	}
	return graphQLHandler
}

// newResponseCacheErrorHandler builds what the engine calls when it has swallowed
// a cache failure in order to keep a request alive. The request was served
// either way; this only decides whether anyone finds out that the cache is no
// longer doing anything.

func newResponseCacheErrorHandler(log *zap.Logger, metrics rmetric.ResponseCacheMetricStore) func(error) {
	if log == nil && metrics == nil {
		return nil
	}

	sampled := zap.NewNop()
	if log != nil {
		sampled = log.WithOptions(zap.WrapCore(func(core zapcore.Core) zapcore.Core {
			return zapcore.NewSamplerWithOptions(core, time.Second, 1, 0)
		}))
	}

	return func(err error) {
		if metrics != nil {
			measureResponseCacheEngineError(metrics, err)
		}
		sampled.Warn("Response cache degraded, serving from the subgraph instead", zap.Error(err))
	}
}

// measureResponseCacheEngineError counts a failure of the engine around the store.
// A failure of the store itself was counted where it happened.
func measureResponseCacheEngineError(metrics rmetric.ResponseCacheMetricStore, err error) {
	var cacheErr *resolve.ResponseCacheError
	if !errors.As(err, &cacheErr) {
		metrics.MeasureEngineError(context.Background(), "", rmetric.ResponseCacheErrorOther)
		return
	}

	switch cacheErr.Operation {
	case resolve.ResponseCacheOperationLookup, resolve.ResponseCacheOperationWrite:
	case resolve.ResponseCacheOperationRead:
		metrics.MeasureEngineError(context.Background(), cacheErr.Subgraph, rmetric.ResponseCacheErrorInvalidEntry)
	case resolve.ResponseCacheOperationCollect:
		metrics.MeasureEngineError(context.Background(), cacheErr.Subgraph, rmetric.ResponseCacheErrorInvalidResponse)
	default:
		metrics.MeasureEngineError(context.Background(), cacheErr.Subgraph, rmetric.ResponseCacheErrorOther)
	}
}

// Error and Status Code handling
//
// When a server receives a well-formed GraphQL-over-HTTP request, it must return a
// well‐formed GraphQL response. The server's response describes the result of validating
// and executing the requested operation if successful, and describes any errors encountered
// during the request. This means working errors should be returned as part of the response body.
// That also implies parsing or validation errors. They should be returned as part of the response body.
// Only in cases where the request is malformed or invalid GraphQL should the server return an HTTP 4xx or 5xx error code.
// https://github.com/graphql/graphql-over-http/blob/main/spec/GraphQLOverHTTP.md#response

type GraphQLHandler struct {
	log         *zap.Logger
	executor    *Executor
	engineStats statistics.EngineStatistics
	metricStore rmetric.Store
	tracer      trace.Tracer
	authorizer  *CosmoAuthorizer
	rateLimiter *CosmoRateLimiter

	rateLimitConfig           *config.RateLimitConfiguration
	subgraphErrorPropagation  config.SubgraphErrorPropagationConfiguration
	engineLoaderHooks         resolve.LoaderHooks
	subscriptionOnEndHandlers []func(ctx SubscriptionOnEndHandlerContext)
	headerPropagation         *HeaderPropagation
	responseCacheStore        caching.Cache
	responseCacheErrorHandler func(error)
	responseCacheInvalidation config.ResponseCacheInvalidationConfig
	responseCacheTagHeader    cacheTagHeader
	responseCacheSettings     *ResponseCacheSettings

	enableCacheResponseHeaders      bool
	enableResponseHeaderPropagation bool
	enableCostResponseHeaders       bool

	apolloSubscriptionMultipartPrintBoundary bool
	sseServerWriteTimeout                    time.Duration
}

func (h *GraphQLHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reqCtx := getRequestContext(r.Context())

	executionContext, graphqlExecutionSpan := rtrace.StartSpan(r.Context(), h.tracer, "Operation - Execute", trace.SpanKindInternal, nil)
	graphqlExecutionSpan.SetAttributes(reqCtx.telemetry.traceAttrs...)
	defer graphqlExecutionSpan.End()
	defer func() {
		if cacheStatus, ok := reqCtx.responseCacheStatus(); ok {
			graphqlExecutionSpan.SetAttributes(rotel.WgOperationResponseCacheStatus.String(cacheStatus.String()))
		}
	}()

	resolveCtx := resolve.NewContext(executionContext)
	resolveCtx.Variables = reqCtx.operation.variables
	resolveCtx.RemapVariables = reqCtx.operation.remapVariables
	resolveCtx.VariablesHash = reqCtx.operation.variablesHash
	resolveCtx.Files = reqCtx.operation.files
	resolveCtx.Request = resolve.Request{
		Header: r.Header,
		ID:     reqCtx.operation.internalHash,
	}
	resolveCtx.RenameTypeNames = h.executor.RenameTypeNames
	resolveCtx.TracingOptions = reqCtx.operation.traceOptions
	resolveCtx.InitialPayload = reqCtx.operation.initialPayload
	resolveCtx.Extensions = reqCtx.operation.extensions
	resolveCtx.InlineArguments = reqCtx.operation.inlineArguments
	resolveCtx.ExecutionOptions = reqCtx.operation.executionOptions
	resolveCtx.Conditions = reqCtx.operation.conditionMask
	resolveCtx.ConditionsEvaluated = reqCtx.operation.conditionsEvaluated
	resolveCtx.DeferStates = reqCtx.operation.deferStates

	if h.headerPropagation != nil {
		resolveCtx.SubgraphHeadersBuilder = SubgraphHeadersBuilder(
			reqCtx,
			h.headerPropagation,
			reqCtx.operation.preparedPlan.preparedPlan)
	}

	if h.authorizer != nil {
		resolveCtx = WithAuthorizationExtension(resolveCtx)
		resolveCtx.SetAuthorizer(h.authorizer)
		if h.authorizer.IsPreFetchFieldAuthorizationEnabled() {
			resolveCtx.SetPreFetchFieldAuthorizer(h.authorizer)
		}
	}
	if h.engineLoaderHooks != nil {
		resolveCtx.SetEngineLoaderHooks(h.engineLoaderHooks)
	}
	resolveCtx = h.configureRateLimiting(resolveCtx, reqCtx.operation.opType)

	h.configureResponseCache(resolveCtx, reqCtx)

	if reqCtx.customFieldValueRenderer != nil {
		resolveCtx.SetFieldValueRenderer(reqCtx.customFieldValueRenderer)
	}

	switch p := reqCtx.operation.preparedPlan.preparedPlan.(type) {
	case *plan.SynchronousResponsePlan:
		setJSONResponseContentType(w, acceptsGraphQLResponseJSON(r))
		h.setDebugCacheHeaders(w, reqCtx.operation)

		if h.enableResponseHeaderPropagation {
			resolveCtx = WithResponseHeaderPropagation(resolveCtx)
			resolve.SetDeduplicationCallbacks(resolveCtx,
				func(ctx context.Context) http.Header {
					propagation := getResponseHeaderPropagation(ctx)
					if propagation == nil {
						return nil
					}
					propagation.m.Lock()
					defer propagation.m.Unlock()
					return propagation.header.Clone()
				},
				func(ctx context.Context, headers http.Header) {
					propagation := getResponseHeaderPropagation(ctx)
					if propagation == nil {
						return
					}
					propagation.m.Lock()
					defer propagation.m.Unlock()
					maps.Copy(propagation.header, headers)
				},
			)
		}

		defer propagateSubgraphErrors(resolveCtx)

		// Write contents of buf to the header propagation writer
		hpw := HeaderPropagationWriter(w, resolveCtx, true)

		// Attach router response header rules to the writer so they are applied
		// at write time, after the resolve has completed (giving access to request.error etc.)
		if pw, ok := hpw.(*headerPropagationWriter); ok {
			if h.headerPropagation != nil {
				pw.routerHeaderPropagation = h.headerPropagation
				pw.reqCtx = reqCtx
			}
			if h.enableCostResponseHeaders && reqCtx.operation.costEstimatedSet {
				// ArrayStats is populated by the resolver after resolution completes,
				// and we need to set headers before actual write happens in the same resolver.
				pw.costHeaderSetter = func(typeStats map[string]resolve.TypeNameStats) {
					pw.writer.Header().Set(CostEstimatedHeader, strconv.Itoa(reqCtx.operation.costEstimated))
					if typeStats != nil {
						if costCalc := reqCtx.operation.preparedPlan.preparedPlan.GetCostCalculator(); costCalc != nil {
							var actual int
							if reqCtx.operation.conditionsEvaluated {
								actual = costCalc.ActualCostWithConditions(resolveCtx.VariablesView(), typeStats, resolveCtx.Conditions)
							} else {
								actual = costCalc.ActualCost(resolveCtx.VariablesView(), typeStats)
							}
							reqCtx.operation.costActual = actual
							reqCtx.operation.costActualSet = true
							pw.writer.Header().Set(CostActualHeader, strconv.Itoa(actual))
						}
					}
				}
			}
			if h.responseCacheStore != nil && h.responseCacheTagHeader.Enabled {
				pw.cacheTagHeader = &h.responseCacheTagHeader
			}
			if h.responseCacheStore != nil && h.enableCacheResponseHeaders {
				pw.responseCacheStatusFor = reqCtx
			}
		}

		info, err := h.executor.Resolver.ArenaResolveGraphQLResponse(resolveCtx, p.Response, hpw)
		reqCtx.dataSourceNames = getSubgraphNames(p.Response.DataSources)
		if err != nil {
			trackFinalResponseError(resolveCtx.Context(), err)
			h.WriteError(resolveCtx, err, p.Response, w)
			return
		}

		// Compute actual cost for metrics/telemetry if not already set by the header callback
		if !reqCtx.operation.costActualSet && resolveCtx.TypeNameStats != nil &&
			reqCtx.operation.preparedPlan != nil && reqCtx.operation.preparedPlan.preparedPlan != nil {
			if costCalc := reqCtx.operation.preparedPlan.preparedPlan.GetCostCalculator(); costCalc != nil {
				if reqCtx.operation.conditionsEvaluated {
					reqCtx.operation.costActual = costCalc.ActualCostWithConditions(resolveCtx.VariablesView(), resolveCtx.TypeNameStats, resolveCtx.Conditions)
				} else {
					reqCtx.operation.costActual = costCalc.ActualCost(resolveCtx.VariablesView(), resolveCtx.TypeNameStats)
				}
				reqCtx.operation.costActualSet = true
			}
		}

		graphqlExecutionSpan.SetAttributes(rotel.WgAcquireResolverWaitTimeMs.Int64(info.ResolveAcquireWaitTime.Milliseconds()))
		graphqlExecutionSpan.SetAttributes(rotel.WgResolverDeduplicatedRequest.Bool(info.ResolveDeduplicated))

		reqCtx.expressionContext.Request.Operation.ResolverAcquireDuration = info.ResolveAcquireWaitTime

		if h.metricStore != nil {
			h.metricStore.MeasureResolverAcquireDuration(
				resolveCtx.Context(),
				info.ResolveAcquireWaitTime,
				reqCtx.telemetry.metricSliceAttrs,
				otelmetric.WithAttributes(reqCtx.telemetry.metricAttrs...),
			)
		}
	case *plan.SubscriptionResponsePlan:
		h.setDebugCacheHeaders(w, reqCtx.operation)
		admission.Release(r.Context())

		defer propagateSubgraphErrors(resolveCtx)
		resolveCtx, writer, writerErr := GetSubscriptionResponseWriter(resolveCtx, r, w, h.apolloSubscriptionMultipartPrintBoundary, h.sseServerWriteTimeout)
		if writerErr != nil {
			reqCtx.logger.Error("unable to get subscription response writer", zap.Error(writerErr))
			trackFinalResponseError(r.Context(), writerErr)
			if errors.Is(writerErr, errCouldNotFlushResponse) {
				writeRequestErrors(writeRequestErrorsParams{
					request:           r,
					writer:            w,
					statusCode:        http.StatusInternalServerError,
					requestErrors:     graphqlerrors.RequestErrorsFromError(errCouldNotFlushResponse),
					logger:            reqCtx.logger,
					headerPropagation: h.headerPropagation,
				})
			}
			return
		}

		if !resolveCtx.ExecutionOptions.SkipLoader {
			h.engineStats.ConnectionsInc()
			defer h.engineStats.ConnectionsDec()
		}

		onSubscriptionEnd := newSubscriptionOnEndHook(h.subscriptionOnEndHandlers, reqCtx)

		err := h.executor.Resolver.ResolveGraphQLSubscription(resolveCtx, p.Response, writer, onSubscriptionEnd)
		reqCtx.dataSourceNames = getSubgraphNames(p.Response.Response.DataSources)

		if err != nil {
			switch {
			case errors.Is(err, context.Canceled):
				reqCtx.logger.Debug("context canceled: unable to resolve subscription response", zap.Error(err))
				trackFinalResponseError(r.Context(), err)
			case errors.Is(err, ErrUnauthorized):
				trackFinalResponseError(resolveCtx.Context(), err)
				writeRequestErrors(writeRequestErrorsParams{
					request:           r,
					writer:            w,
					statusCode:        http.StatusUnauthorized,
					requestErrors:     graphqlerrors.RequestErrorsFromError(err),
					logger:            reqCtx.logger,
					headerPropagation: h.headerPropagation,
				})
			case getErrorType(err) == errorTypeDeliveryGuarantee:
				// The subscription was rejected before it started, e.g. because the client asked
				// for a guarantee this field can't serve or presented a cursor that no longer
				// resumes. The reason, including its code, belongs in the response.
				trackFinalResponseError(resolveCtx.Context(), err)
				h.WriteTerminalError(resolveCtx, err, p.Response.Response, writer)
			default:
				reqCtx.logger.Error("unable to resolve subscription response", zap.Error(err))
				trackFinalResponseError(resolveCtx.Context(), err)
				writeRequestErrors(writeRequestErrorsParams{
					request:           r,
					writer:            w,
					statusCode:        http.StatusInternalServerError,
					requestErrors:     graphqlerrors.RequestErrorsFromError(errCouldNotResolveResponse),
					logger:            reqCtx.logger,
					headerPropagation: h.headerPropagation,
				})
			}
			return
		}
	case *plan.DeferResponsePlan:
		// When conditional-planning mode evaluated all @defer fragments as
		// inactive/promoted (hasActiveDefers == false), execute synchronously
		// and return a normal JSON response instead of multipart/mixed!
		if reqCtx.operation.conditionsEvaluated && !reqCtx.operation.hasActiveDefers {
			setJSONResponseContentType(w, acceptsGraphQLResponseJSON(r))
			h.setDebugCacheHeaders(w, reqCtx.operation)

			if h.enableResponseHeaderPropagation {
				resolveCtx = WithResponseHeaderPropagation(resolveCtx)
			}

			defer propagateSubgraphErrors(resolveCtx)

			hpw := HeaderPropagationWriter(w, resolveCtx, true)
			if pw, ok := hpw.(*headerPropagationWriter); ok {
				if h.headerPropagation != nil {
					pw.routerHeaderPropagation = h.headerPropagation
					pw.reqCtx = reqCtx
				}
				if h.enableCostResponseHeaders && reqCtx.operation.costEstimatedSet {
					pw.costHeaderSetter = func(typeStats map[string]resolve.TypeNameStats) {
						pw.writer.Header().Set(CostEstimatedHeader, strconv.Itoa(reqCtx.operation.costEstimated))
						if typeStats != nil {
							if costCalc := reqCtx.operation.preparedPlan.preparedPlan.GetCostCalculator(); costCalc != nil {
								actual := costCalc.ActualCostWithConditions(resolveCtx.VariablesView(), typeStats, resolveCtx.Conditions)
								reqCtx.operation.costActual = actual
								reqCtx.operation.costActualSet = true
								pw.writer.Header().Set(CostActualHeader, strconv.Itoa(actual))
							}
						}
					}
				}
				if h.responseCacheStore != nil && h.responseCacheTagHeader.Enabled {
					pw.cacheTagHeader = &h.responseCacheTagHeader
				}
				if h.responseCacheStore != nil && h.enableCacheResponseHeaders {
					pw.responseCacheStatusFor = reqCtx
				}
			}

			info, err := h.executor.Resolver.ResolveGraphQLDeferResponseSynchronous(resolveCtx, p.Response, hpw)
			reqCtx.dataSourceNames = getSubgraphNames(p.Response.Response.DataSources)
			if err != nil {
				trackFinalResponseError(resolveCtx.Context(), err)
				h.WriteError(resolveCtx, err, p.Response.Response, w)
				return
			}

			if !reqCtx.operation.costActualSet && resolveCtx.TypeNameStats != nil &&
				reqCtx.operation.preparedPlan != nil && reqCtx.operation.preparedPlan.preparedPlan != nil {
				if costCalc := reqCtx.operation.preparedPlan.preparedPlan.GetCostCalculator(); costCalc != nil {
					reqCtx.operation.costActual = costCalc.ActualCostWithConditions(resolveCtx.VariablesView(), resolveCtx.TypeNameStats, resolveCtx.Conditions)
					reqCtx.operation.costActualSet = true
				}
			}

			if info != nil {
				graphqlExecutionSpan.SetAttributes(rotel.WgAcquireResolverWaitTimeMs.Int64(info.ResolveAcquireWaitTime.Milliseconds()))
				graphqlExecutionSpan.SetAttributes(rotel.WgResolverDeduplicatedRequest.Bool(info.ResolveDeduplicated))
				reqCtx.expressionContext.Request.Operation.ResolverAcquireDuration = info.ResolveAcquireWaitTime
				if h.metricStore != nil {
					h.metricStore.MeasureResolverAcquireDuration(
						resolveCtx.Context(),
						info.ResolveAcquireWaitTime,
						reqCtx.telemetry.metricSliceAttrs,
						otelmetric.WithAttributes(reqCtx.telemetry.metricAttrs...),
					)
				}
			}
			return
		}

		var (
			writer resolve.DeferResponseWriter
			ok     bool
		)
		h.setDebugCacheHeaders(w, reqCtx.operation)

		defer propagateSubgraphErrors(resolveCtx)
		resolveCtx, writer, ok = GetDeferResponseWriter(resolveCtx, r, w)
		if !ok {
			reqCtx.logger.Error("unable to get defer response writer", zap.Error(errCouldNotFlushResponse))
			trackFinalResponseError(r.Context(), errCouldNotFlushResponse)
			writeRequestErrors(writeRequestErrorsParams{
				request:           r,
				writer:            w,
				statusCode:        http.StatusInternalServerError,
				requestErrors:     graphqlerrors.RequestErrorsFromError(errCouldNotFlushResponse),
				logger:            reqCtx.logger,
				headerPropagation: h.headerPropagation,
			})
			return
		}

		if !resolveCtx.ExecutionOptions.SkipLoader {
			h.engineStats.ConnectionsInc()
			defer h.engineStats.ConnectionsDec()
		}

		_, err := h.executor.Resolver.ResolveGraphQLDeferResponse(resolveCtx, p.Response, writer)
		reqCtx.dataSourceNames = getSubgraphNames(p.Response.Response.DataSources)

		if err != nil {
			if errors.Is(err, context.Canceled) {
				reqCtx.logger.Debug("context canceled: unable to resolve defer response", zap.Error(err))
				trackFinalResponseError(r.Context(), err)
				return
			}
			// Once a part is on the wire, an error response would land inside the
			// multipart stream. Leave it unterminated so the client sees it as incomplete.
			if dw, ok := writer.(*HttpDeferWriter); ok && dw.Committed() {
				reqCtx.logger.Error("unable to resolve defer response after streaming started", zap.Error(err))
				trackFinalResponseError(resolveCtx.Context(), err)
				return
			}
			if errors.Is(err, ErrUnauthorized) {
				trackFinalResponseError(resolveCtx.Context(), err)
				writeRequestErrors(writeRequestErrorsParams{
					request:           r,
					writer:            w,
					statusCode:        http.StatusUnauthorized,
					requestErrors:     graphqlerrors.RequestErrorsFromError(err),
					logger:            reqCtx.logger,
					headerPropagation: h.headerPropagation,
				})
				return
			}

			reqCtx.logger.Error("unable to resolve defer response", zap.Error(err))
			trackFinalResponseError(resolveCtx.Context(), err)
			writeRequestErrors(writeRequestErrorsParams{
				request:           r,
				writer:            w,
				statusCode:        http.StatusInternalServerError,
				requestErrors:     graphqlerrors.RequestErrorsFromError(errCouldNotResolveResponse),
				logger:            reqCtx.logger,
				headerPropagation: h.headerPropagation,
			})
			return
		}
	default:
		reqCtx.logger.Error("unsupported plan kind")
		trackFinalResponseError(resolveCtx.Context(), errOperationPlanUnsupported)
		writeRequestErrors(writeRequestErrorsParams{
			request:           r,
			writer:            w,
			statusCode:        http.StatusInternalServerError,
			requestErrors:     graphqlerrors.RequestErrorsFromError(errOperationPlanUnsupported),
			logger:            reqCtx.logger,
			headerPropagation: h.headerPropagation,
		})
	}
}

func (h *GraphQLHandler) configureRateLimiting(ctx *resolve.Context, opType OperationType) *resolve.Context {
	if h.rateLimiter == nil {
		return ctx
	}
	if h.rateLimitConfig == nil {
		return ctx
	}
	if !h.rateLimitConfig.Enabled {
		return ctx
	}
	if h.rateLimitConfig.Strategy != "simple" {
		return ctx
	}
	if h.rateLimitConfig.ExcludeSubscriptions && opType == OperationTypeSubscription {
		return ctx
	}
	ctx.SetRateLimiter(h.rateLimiter)
	ctx.RateLimitOptions = resolve.RateLimitOptions{
		Enable:                          true,
		IncludeStatsInResponseExtension: !h.rateLimitConfig.SimpleStrategy.HideStatsFromResponseExtension,
		Rate:                            h.rateLimitConfig.SimpleStrategy.Rate,
		Burst:                           h.rateLimitConfig.SimpleStrategy.Burst,
		Period:                          h.rateLimitConfig.SimpleStrategy.Period,
		RateLimitKey:                    h.rateLimitConfig.Storage.KeyPrefix,
		RejectExceedingRequests:         h.rateLimitConfig.SimpleStrategy.RejectExceedingRequests,
		ErrorExtensionCode: resolve.RateLimitErrorExtensionCode{
			Enabled: h.rateLimitConfig.ErrorExtensionCode.Enabled,
			Code:    h.rateLimitConfig.ErrorExtensionCode.Code,
		},
	}
	return WithRateLimiterStats(ctx)
}

// WriteError writes the error to the response writer. This function must be concurrency-safe.
// @TODO This function should be refactored to be a helper function for websocket and http error writing
// WriteError is used by the resolver's AsyncErrorWriter and by request-scoped
// handlers. For subscription writers it emits a non-terminal error frame
// (inlined into a next/data frame) so the subscription stays alive - the
// per-update contract in the resolver. Terminal subscription failures should
// call WriteTerminalError instead.
func (h *GraphQLHandler) WriteError(ctx *resolve.Context, err error, res *resolve.GraphQLResponse, w io.Writer) {
	if writer, ok := w.(interface{ Reset() }); ok {
		// The writer may hold partial, unflushed JSON. Clear it before writing the error response.
		writer.Reset()
	}
	h.writeError(ctx, err, res, w, false)
}

// WriteTerminalError delivers a terminal error to a subscription writer. The
// writer emits a protocol-level error frame (and, for subscriptions-transport-ws,
// a following complete) so the client stops the subscription. For
// non-subscription writers this behaves identically to WriteError.
func (h *GraphQLHandler) WriteTerminalError(ctx *resolve.Context, err error, res *resolve.GraphQLResponse, w io.Writer) {
	h.writeError(ctx, err, res, w, true)
}

func (h *GraphQLHandler) writeError(ctx *resolve.Context, err error, res *resolve.GraphQLResponse, w io.Writer, terminal bool) {
	reqContext := getRequestContext(ctx.Context())

	if reqContext == nil {
		h.log.Error("unable to get request context")
		return
	}

	requestLogger := reqContext.logger

	httpWriter, isHttpResponseWriter := w.(http.ResponseWriter)
	response := GraphQLErrorResponse{
		Errors: make([]graphqlError, 1),
		Data:   nil,
	}

	switch getErrorType(err) {
	case errorTypeMergeResult:
		var errMerge resolve.ErrMergeResult
		if !errors.As(err, &errMerge) {
			response.Errors[0].Message = "Internal server error"
			return
		}
		response.Errors[0].Message = errMerge.Error()
	case errorTypeRateLimit:
		response.Errors[0].Message = "Rate limit exceeded"
		if h.rateLimitConfig.ErrorExtensionCode.Enabled {
			response.Errors[0].Extensions = &Extensions{
				Code: h.rateLimitConfig.ErrorExtensionCode.Code,
			}
		}
		if !h.rateLimitConfig.SimpleStrategy.HideStatsFromResponseExtension {
			buf := bytes.NewBuffer(make([]byte, 0, 1024))
			err = h.rateLimiter.RenderResponseExtension(ctx, buf)
			if err != nil {
				requestLogger.Error("unable to render rate limit stats", zap.Error(err))
				if isHttpResponseWriter {
					httpWriter.WriteHeader(http.StatusInternalServerError)
				}
				return
			}
			response.Extensions = &Extensions{
				RateLimit: buf.Bytes(),
			}
		}
		if isHttpResponseWriter {
			httpWriter.WriteHeader(h.rateLimiter.RejectStatusCode())
		}
	case errorTypeUnauthorized:
		response.Errors[0].Message = "Unauthorized"
		// A hook can return ErrUnauthorized even when the schema has no authorizer.
		if h.authorizer != nil && h.authorizer.HasResponseExtensionData(ctx) {
			buf := bytes.NewBuffer(make([]byte, 0, 1024))
			err = h.authorizer.RenderResponseExtension(ctx, buf)
			if err != nil {
				requestLogger.Error("unable to render authorization extension", zap.Error(err))
				if isHttpResponseWriter {
					httpWriter.WriteHeader(http.StatusInternalServerError)
				}
				return
			}
			response.Extensions = &Extensions{
				Authorization: buf.Bytes(),
			}
		}
		if isHttpResponseWriter {
			httpWriter.WriteHeader(http.StatusOK) // Always return 200 OK when we return a well-formed response
		}
	case errorTypeDeliveryGuarantee:
		guaranteeErr, ok := errors.AsType[*datasource.DeliveryGuaranteeError](err)
		if !ok {
			response.Errors[0].Message = "Internal server error"
			break
		}
		supported := make([]string, 0, len(guaranteeErr.Supported))
		for _, g := range guaranteeErr.Supported {
			supported = append(supported, string(g))
		}
		response.Errors[0].Message = guaranteeErr.Message
		response.Errors[0].Extensions = &Extensions{
			Code:        guaranteeErr.Code,
			CosmoCursor: &CosmoCursorExtension{Supported: supported},
		}
		if isHttpResponseWriter {
			httpWriter.WriteHeader(http.StatusOK) // Always return 200 OK when we return a well-formed response
		}
	case errorTypeContextCanceled:
		response.Errors[0].Message = "Client disconnected"
		if isHttpResponseWriter {
			httpWriter.WriteHeader(http.StatusRequestTimeout)
		}
	case errorTypeContextTimeout:
		response.Errors[0].Message = "Server timeout"
		if isHttpResponseWriter {
			httpWriter.WriteHeader(http.StatusRequestTimeout)
		}
	case errorTypeUnknown:
		response.Errors[0].Message = "Internal server error"
		if isHttpResponseWriter {
			httpWriter.WriteHeader(http.StatusInternalServerError)
		}
	case errorTypeSubscriptionConnectionFailed:
		var connectionErr transport.ErrFailedSubscriptionConnection
		if h.subgraphErrorPropagation.PropagateStatusCodes && errors.As(err, &connectionErr) && connectionErr.StatusCode != 0 {
			response.Errors[0].Extensions = &Extensions{
				StatusCode: connectionErr.StatusCode,
			}
			if subgraph := reqContext.subgraphResolver.BySubgraphURL(connectionErr.URL); subgraph != nil {
				response.Errors[0].Message = fmt.Sprintf("Subscription connection request failed for Subgraph '%s'.", subgraph.Name)
			} else {
				response.Errors[0].Message = "Subscription connection request failed"
			}
		} else {
			response.Errors[0].Message = "Subscription connection request failed"
		}
		if isHttpResponseWriter {
			httpWriter.WriteHeader(http.StatusOK)
		}
	case errorTypeEDFS:
		response.Errors[0].Message = fmt.Sprintf("EDFS error: %s", err.Error())
		if isHttpResponseWriter {
			httpWriter.WriteHeader(http.StatusInternalServerError)
		}
	case errorTypeStreamsHandlerError:
		var errStreamHandlerError *StreamHandlerError
		if !errors.As(err, &errStreamHandlerError) {
			response.Errors[0].Message = "Internal server error"
			if isHttpResponseWriter {
				httpWriter.WriteHeader(http.StatusInternalServerError)
			}
		} else {
			response.Errors[0].Message = errStreamHandlerError.Message
			if isHttpResponseWriter {
				httpWriter.WriteHeader(http.StatusOK)
			}
		}
	case errorTypeInvalidWsSubprotocol:
		response.Errors[0].Message = fmt.Sprintf("Invalid Subprotocol error: %s or configure the subprotocol to be used using `wgc subgraph update` command.", err.Error())
		if isHttpResponseWriter {
			httpWriter.WriteHeader(http.StatusInternalServerError)
		}
	case errorTypeEDFSInvalidMessage:
		response.Errors[0].Message = "Invalid message received"
		if isHttpResponseWriter {
			httpWriter.WriteHeader(http.StatusInternalServerError)
		}
	}

	if ctx.TracingOptions.Enable && ctx.TracingOptions.IncludeTraceOutputInResponseExtensions {
		traceNode := resolve.GetTrace(ctx.Context(), res.Fetches)
		if response.Extensions == nil {
			response.Extensions = &Extensions{}
		}
		response.Extensions.Trace, err = json.Marshal(traceNode)
		if err != nil {
			requestLogger.Error("Unable to marshal trace node", zap.Error(err))
		}
	}

	if sub, ok := w.(resolve.SubscriptionResponseWriter); ok {
		data, encErr := json.Marshal(response)
		if encErr != nil {
			requestLogger.Error("Unable to marshal error response", zap.Error(encErr))
			return
		}
		if terminal || isTerminalSubscriptionError(err) {
			sub.Error(data)
			return
		}
		if _, wErr := sub.Write(data); wErr != nil {
			requestLogger.Debug("Unable to write error response", zap.Error(wErr))
			return
		}
		if flushErr := sub.Flush(); flushErr != nil {
			requestLogger.Debug("Unable to flush error response", zap.Error(flushErr))
		}
		return
	}

	err = json.NewEncoder(w).Encode(response)
	if err != nil {
		if rErrors.IsBrokenPipe(err) {
			requestLogger.Warn("Broken pipe, unable to write error response", zap.Error(err))
		} else {
			requestLogger.Error("Unable to write error response", zap.Error(err))
		}
	}
}

func (h *GraphQLHandler) setDebugCacheHeaders(w http.ResponseWriter, opCtx *operationContext) {
	if h.enableCacheResponseHeaders {
		if opCtx.normalizationCacheHit {
			w.Header().Set(NormalizationCacheHeader, "HIT")
		} else {
			w.Header().Set(NormalizationCacheHeader, "MISS")
		}
		if opCtx.variablesNormalizationCacheHit {
			w.Header().Set(VariablesNormalizationCacheHeader, "HIT")
		} else {
			w.Header().Set(VariablesNormalizationCacheHeader, "MISS")
		}
		if opCtx.variablesRemappingCacheHit {
			w.Header().Set(VariablesRemappingCacheHeader, "HIT")
		} else {
			w.Header().Set(VariablesRemappingCacheHeader, "MISS")
		}
		if opCtx.persistedOperationCacheHit {
			w.Header().Set(PersistedOperationCacheHeader, "HIT")
		} else {
			w.Header().Set(PersistedOperationCacheHeader, "MISS")
		}
		if opCtx.planCacheHit {
			w.Header().Set(ExecutionPlanCacheHeader, "HIT")
		} else {
			w.Header().Set(ExecutionPlanCacheHeader, "MISS")
		}
	}
}

// configureResponseCache hands a request's resolve context the response cache,
// as the request's Cache-Control allows.
func (h *GraphQLHandler) configureResponseCache(resolveCtx *resolve.Context, reqCtx *requestContext) {
	cacheControl := reqCtx.cacheControl
	// The graph mux sets settings with the store, or fails to build.
	if h.responseCacheStore == nil {
		return
	}
	if store := selectCacheStore(h.responseCacheStore, cacheControl); store != nil {
		cacheOpts := h.responseCacheSettings.options(reqCtx.expressionContext, h.responseCacheErrorHandler)
		cacheOpts.Store = store
		cacheOpts.OnError = h.responseCacheErrorHandler
		cacheOpts.Invalidation = resolve.ResponseCacheTagIndexOptions{
			CacheTag: h.responseCacheInvalidation.CacheTag,
			Subgraph: h.responseCacheInvalidation.Subgraph,
			Type:     h.responseCacheInvalidation.Type,
		}
		cacheOpts.OnlyIfCached = requestOnlyIfCached(cacheControl)
		if resolveCtx.TracingOptions.Enable {
			_, synchronous := reqCtx.operation.preparedPlan.preparedPlan.(*plan.SynchronousResponsePlan)
			// Reads resolveCtx when called: header propagation below replaces it with a copy that collects the subgraph errors.
			cacheOpts.TraceDetails = h.responseCacheTraceDetailsFunc(func() bool {
				return synchronous && resolveCtx.SubgraphErrors() == nil
			})
		}
		resolveCtx.SetResponseCache(cacheOpts)
	}
	if requestRevalidates(cacheControl) || requestOnlyIfCached(cacheControl) {
		// The leader of a shared flight may answer from the cache, or refuse
		// to fetch, so such a request resolves on its own.
		resolveCtx.ExecutionOptions.DisableInboundRequestDeduplication = true
	}
}
